// Package gitws는 노드가 PR 브랜치를 격리된 worktree로 체크아웃하게 해 준다.
// 메인 작업 트리(상태 파일의 기준)와 작업 브랜치가 섞이지 않게 하는 것이 목적이다.
package gitws

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/execx"
)

type Worktrees struct {
	R execx.Runner
	// Repo는 원격이 설정된 메인 클론의 경로다.
	Repo string
	// Base는 새 브랜치를 딸 기준 브랜치(예: main).
	Base string
	// Dir은 worktree를 만들 상위 디렉터리다(비우면 임시 디렉터리).
	Dir string
}

func (w *Worktrees) git(ctx context.Context, dir string, args ...string) (execx.Result, error) {
	return execx.Ok(w.R.Run(ctx, execx.Cmd{Dir: dir, Name: "git", Args: args}))
}

// Checkout은 branch가 원격에 있으면 그 최신 상태로, 없으면 Base에서 새로 따서 worktree를 만든다.
// existing는 원격에 이미 있던 브랜치였는지다. cleanup은 worktree를 제거한다.
func (w *Worktrees) Checkout(ctx context.Context, branch string) (dir string, existing bool, cleanup func(), err error) {
	if _, err = w.git(ctx, w.Repo, "fetch", "--quiet", "origin"); err != nil {
		return "", false, nil, err
	}
	res, err := w.R.Run(ctx, execx.Cmd{Dir: w.Repo, Name: "git", Args: []string{"ls-remote", "--exit-code", "--heads", "origin", branch}})
	if err != nil {
		return "", false, nil, err
	}
	existing = res.ExitCode == 0

	parent, ownsParent := w.Dir, false
	if parent == "" {
		ownsParent = true
		if parent, err = os.MkdirTemp("", "uroboros-wt-"); err != nil {
			return "", false, nil, err
		}
	} else if err = os.MkdirAll(parent, 0o755); err != nil {
		return "", false, nil, err
	}
	dir = filepath.Join(parent, strings.ReplaceAll(branch, "/", "_"))

	if existing {
		_, err = w.git(ctx, w.Repo, "worktree", "add", "-B", branch, dir, "origin/"+branch)
	} else {
		_, err = w.git(ctx, w.Repo, "worktree", "add", "-B", branch, dir, "origin/"+w.Base)
	}
	if err != nil {
		return "", false, nil, err
	}
	cleanup = func() {
		_, _ = w.R.Run(context.Background(), execx.Cmd{Dir: w.Repo, Name: "git", Args: []string{"worktree", "remove", "--force", dir}})
		if ownsParent {
			_ = os.RemoveAll(parent) // 우리가 만든 임시 상위 디렉터리만 정리한다
		}
	}

	// 이어받는 브랜치는 만들어진 뒤 Base가 앞서 나갔을 수 있다(다른 요구사항 병합 등).
	// 그대로 두면 세션이 최신 스펙을 못 읽고, 병합 게이트도 카탈로그 불일치로 거부한다.
	if existing {
		if res, mergeErr := w.R.Run(ctx, execx.Cmd{Dir: dir, Name: "git", Args: []string{"merge", "--no-edit", "origin/" + w.Base}}); mergeErr != nil || res.ExitCode != 0 {
			_, _ = w.R.Run(context.Background(), execx.Cmd{Dir: dir, Name: "git", Args: []string{"merge", "--abort"}})
			cleanup()
			if mergeErr != nil {
				return "", false, nil, mergeErr
			}
			return "", false, nil, fmt.Errorf("%s 에 origin/%s 를 병합하지 못했다(충돌): %s", branch, w.Base, strings.TrimSpace(res.Stdout+res.Stderr))
		}
	}
	return dir, existing, cleanup, nil
}

// Ancestry는 커밋의 선후 관계를 묻는다(verify 노드의 배포 리비전 비교).
type Ancestry struct {
	R    execx.Runner
	Repo string
}

// IsAncestor는 ancestor가 descendant의 조상(또는 같은 커밋)이면 true다. 알 수 없는 커밋은 오류다.
func (a *Ancestry) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	res, err := a.R.Run(ctx, execx.Cmd{Dir: a.Repo, Name: "git", Args: []string{"merge-base", "--is-ancestor", ancestor, descendant}})
	if err != nil {
		return false, err
	}
	switch res.ExitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	}
	return false, fmt.Errorf("커밋 선후 확인 실패(%s, %s): %s", ancestor, descendant, strings.TrimSpace(res.Stderr))
}

// RemoteTip은 원격 브랜치의 끝 커밋이다. 원격에 없으면 빈 문자열이다.
func (w *Worktrees) RemoteTip(ctx context.Context, branch string) (string, error) {
	res, err := w.R.Run(ctx, execx.Cmd{Dir: w.Repo, Name: "git", Args: []string{"ls-remote", "--heads", "origin", branch}})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("원격 브랜치 조회 실패: %s", strings.TrimSpace(res.Stderr))
	}
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "refs/heads/"+branch {
			return f[0], nil
		}
	}
	return "", nil
}

// DeleteRemote는 원격 브랜치를 삭제한다. 병합이 끝난 PR의 남은 브랜치를 정리할 때만 쓴다.
func (w *Worktrees) DeleteRemote(ctx context.Context, branch string) error {
	_, err := execx.Ok(w.R.Run(ctx, execx.Cmd{Dir: w.Repo, Name: "git", Args: []string{"push", "origin", "--delete", branch}}))
	return err
}
