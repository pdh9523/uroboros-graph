package ai

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

// PRService는 draft PR 확보에 필요한 GitHub 기능이다(github.Client가 구현).
type PRService interface {
	FindOpenPR(ctx context.Context, head string) (*github.PR, error)
	CreateDraftPR(ctx context.Context, head, base, title, body string) (string, error)
}

type DraftSpec struct {
	Dir    string // 구현 브랜치가 체크아웃된 작업 디렉터리
	Branch string
	Base   string // 병합 대상(예: main)
	Title  string
	Body   string
	// CommitMessage는 커밋 안 된 변경을 커밋할 때의 메시지다. 비우면 세션 중단 복구용 WIP 메시지를 쓴다.
	// 세션이 아닌 코드가 만든 변경(승격 PR 등)은 의미 있는 메시지를 줘야 squash 병합 후 main 이력이 읽힌다.
	CommitMessage string
}

// DraftSyncer는 세션 시작·중단 시점에 작업물을 서버에 남긴다.
//   - 세션 시작: 빈 커밋으로 브랜치를 올리고 draft PR을 연다(턴 한도에 걸려도 PR이 남도록).
//   - 세션 중단: 커밋 안 된 변경을 WIP 커밋으로 보존하고 push, 열린 PR이 없으면 draft로 연다.
//
// 다음 사이클의 새 세션은 이 브랜치에서 이어서 작업한다.
type DraftSyncer struct {
	R   execx.Runner
	PRs PRService
	// RetryDelay는 ref 잠금 경합 뒤 다시 시도하기 전 대기 시간이다(0이면 3초).
	RetryDelay time.Duration
}

// Sync는 멱등이다. 여러 번 호출해도 PR이 중복 생성되지 않는다. 반환값은 PR URL이다.
func (d *DraftSyncer) Sync(ctx context.Context, s DraftSpec) (string, error) {
	git := func(args ...string) (execx.Result, error) {
		return execx.Ok(d.R.Run(ctx, execx.Cmd{Dir: s.Dir, Name: "git", Args: args}))
	}

	st, err := git("status", "--porcelain")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(st.Stdout) != "" {
		if _, err := git("add", "-A"); err != nil {
			return "", err
		}
		msg := s.CommitMessage
		if msg == "" {
			msg = "wip: 세션 중단 시점 자동 저장"
		}
		if _, err := git("commit", "-m", msg); err != nil {
			return "", err
		}
	}

	ahead, err := git("rev-list", "--count", "origin/"+s.Base+"..HEAD")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(ahead.Stdout) == "0" { // PR을 열려면 base보다 앞선 커밋이 최소 하나 필요하다
		if _, err := git("commit", "--allow-empty", "-m", "chore: 작업 시작 (draft)"); err != nil {
			return "", err
		}
	}

	if err := d.push(ctx, s, git); err != nil {
		return "", fmt.Errorf("브랜치 push 실패: %w", err)
	}

	if pr, err := d.PRs.FindOpenPR(ctx, s.Branch); err != nil {
		return "", err
	} else if pr != nil {
		return pr.URL, nil
	}
	return d.PRs.CreateDraftPR(ctx, s.Branch, s.Base, s.Title, s.Body)
}

// push는 브랜치를 올린다. 같은 브랜치를 다른 실행(예: 사람이 로컬에서 돌린 순환과 Actions 순환이 겹침)이
// 방금 만들었거나, 옛 브랜치를 지운 직후 같은 이름을 만들 때 GitHub가
// "cannot lock ref ... reference already exists" 로 거절할 수 있다. 이때
//   - 원격 브랜치가 이미 우리 HEAD와 같으면 올라간 것이므로 성공으로 본다.
//   - 아니면 잠시 뒤 한 번 더 시도한다.
//
// 그 밖의 실패(권한 등)는 그대로 돌려준다.
func (d *DraftSyncer) push(ctx context.Context, s DraftSpec, git func(args ...string) (execx.Result, error)) error {
	_, err := git("push", "-u", "origin", s.Branch)
	if err == nil || !strings.Contains(err.Error(), "reference already exists") {
		return err
	}
	if head, e := git("rev-parse", "HEAD"); e == nil {
		if remote, e := git("ls-remote", "origin", "refs/heads/"+s.Branch); e == nil {
			if h := strings.TrimSpace(head.Stdout); h != "" && strings.HasPrefix(strings.TrimSpace(remote.Stdout), h) {
				return nil
			}
		}
	}
	delay := d.RetryDelay
	if delay == 0 {
		delay = 3 * time.Second
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
	}
	_, err = git("push", "-u", "origin", s.Branch)
	return err
}
