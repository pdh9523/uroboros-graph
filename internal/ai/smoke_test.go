//go:build smoke

// 실제 claude / git 을 사용하는 스모크 테스트. 비용이 들 수 있으므로 태그로 분리한다.
//
//	go test -tags smoke -v -run Smoke ./internal/ai
package ai

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

func TestSmokeClaudeCompleted(t *testing.T) {
	r := &Runner{R: execx.OS{}}
	res, err := r.Run(context.Background(), Session{
		Dir: t.TempDir(), Prompt: "한 단어로 ok 라고만 답하라", MaxTurns: 5, Timeout: 2 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("outcome=%s cost=%.4f session=%s\nraw=%.600s", res.Outcome, res.CostUSD, res.SessionID, res.Raw)
	if res.Outcome != Completed || res.CostUSD <= 0 || res.SessionID == "" {
		t.Errorf("정상 세션 판정/비용/세션ID 수집 실패: %+v", res)
	}
}

func TestSmokeClaudeTurnLimit(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("내용 "+f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := &Runner{R: execx.OS{}}
	res, err := r.Run(context.Background(), Session{
		Dir: dir, MaxTurns: 1, Timeout: 2 * time.Minute, AllowedTools: []string{"Read"},
		Prompt: "Read 도구로 a.txt, b.txt, c.txt를 하나씩 따로 읽고, 세 내용을 합쳐서 알려라.",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("outcome=%s cost=%.4f\nraw=%.1500s", res.Outcome, res.CostUSD, res.Raw)
	if res.Outcome != TurnLimit {
		t.Errorf("턴 한도를 판별하지 못함: %s (raw 확인 필요)", res.Outcome)
	}
}

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

type localPRs struct{ created int }

func (p *localPRs) FindOpenPR(context.Context, string) (*github.PR, error) { return nil, nil }
func (p *localPRs) CreateDraftPR(context.Context, string, string, string, string) (string, error) {
	p.created++
	return "local://draft", nil
}

// 로컬 bare 저장소를 origin으로 두고 진짜 git으로 draft 동기화를 검증한다(PR 생성만 fake).
func TestSmokeDraftSyncWithRealGit(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	root := t.TempDir()
	origin, work := filepath.Join(root, "origin.git"), filepath.Join(root, "work")
	sh(t, root, "init", "-q", "--bare", "-b", "main", origin)
	sh(t, root, "clone", "-q", origin, work)
	os.WriteFile(filepath.Join(work, "README"), []byte("x"), 0o644)
	sh(t, work, "add", "-A")
	sh(t, work, "commit", "-q", "-m", "init")
	sh(t, work, "push", "-q", "-u", "origin", "main")
	sh(t, work, "switch", "-q", "-c", "dev/A")

	prs := &localPRs{}
	d := &DraftSyncer{R: execx.OS{}, PRs: prs}
	spec := DraftSpec{Dir: work, Branch: "dev/A", Base: "main", Title: "t", Body: "b"}

	// 1) 세션 시작: 변경도 앞선 커밋도 없음 → 빈 커밋으로 브랜치를 올리고 draft를 연다.
	if _, err := d.Sync(context.Background(), spec); err != nil {
		t.Fatalf("시작 동기화: %v", err)
	}
	if n := sh(t, origin, "rev-list", "--count", "main..dev/A"); n != "1" {
		t.Errorf("시작 시 origin에 앞선 커밋 수=%s, 기대 1", n)
	}

	// 2) 세션 중단: 커밋 안 된 작업이 있음 → WIP 커밋으로 보존되어 origin에 올라간다.
	os.WriteFile(filepath.Join(work, "Feature.kt"), []byte("class F"), 0o644)
	if _, err := d.Sync(context.Background(), spec); err != nil {
		t.Fatalf("중단 동기화: %v", err)
	}
	if got := sh(t, origin, "show", "dev/A:Feature.kt"); got != "class F" {
		t.Errorf("미커밋 작업이 origin에 보존되지 않음: %q", got)
	}
	if n := sh(t, origin, "rev-list", "--count", "main..dev/A"); n != "2" {
		t.Errorf("중단 후 앞선 커밋 수=%s, 기대 2", n)
	}
	if prs.created != 2 { // 이 fake는 항상 '없음'을 돌려주므로 호출 때마다 생성 시도
		t.Logf("PR 생성 호출 수=%d (fake는 중복 판별 안 함)", prs.created)
	}
}
