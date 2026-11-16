package gitws

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/execx"
)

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

func setup(t *testing.T) (origin, repo string) {
	t.Helper()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	root := t.TempDir()
	origin, repo = filepath.Join(root, "origin.git"), filepath.Join(root, "repo")
	sh(t, root, "init", "-q", "--bare", "-b", "main", origin)
	sh(t, root, "clone", "-q", origin, repo)
	os.WriteFile(filepath.Join(repo, "catalog.json"), []byte("{}"), 0o644)
	sh(t, repo, "add", "-A")
	sh(t, repo, "commit", "-q", "-m", "init")
	sh(t, repo, "push", "-q", "-u", "origin", "main")
	return origin, repo
}

func TestCheckoutNewBranchFromBase(t *testing.T) {
	_, repo := setup(t)
	w := &Worktrees{R: execx.OS{}, Repo: repo, Base: "main", Dir: t.TempDir()}
	dir, existing, cleanup, err := w.Checkout(context.Background(), "spec/A")
	if err != nil {
		t.Fatal(err)
	}
	if existing {
		t.Error("원격에 없는 브랜치인데 existing=true")
	}
	if got := sh(t, dir, "rev-parse", "--abbrev-ref", "HEAD"); got != "spec/A" {
		t.Errorf("브랜치=%s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "catalog.json")); err != nil {
		t.Errorf("base 내용이 없음: %v", err)
	}
	// 메인 작업 트리는 건드리지 않는다.
	if got := sh(t, repo, "rev-parse", "--abbrev-ref", "HEAD"); got != "main" {
		t.Errorf("메인 트리 브랜치가 바뀜: %s", got)
	}
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("cleanup 후에도 worktree가 남음")
	}
}

func TestCheckoutExistingRemoteBranchContinuesWork(t *testing.T) {
	_, repo := setup(t)
	ctx := context.Background()
	w := &Worktrees{R: execx.OS{}, Repo: repo, Base: "main", Dir: t.TempDir()}

	dir, _, cleanup, err := w.Checkout(ctx, "spec/A")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "work.md"), []byte("진행 중"), 0o644)
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-q", "-m", "wip")
	sh(t, dir, "push", "-q", "-u", "origin", "spec/A")
	cleanup()

	// 다음 사이클: 새 세션이 같은 브랜치의 작업을 이어받는다.
	dir2, existing, cleanup2, err := w.Checkout(ctx, "spec/A")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	if !existing {
		t.Error("원격에 있는 브랜치인데 existing=false")
	}
	b, err := os.ReadFile(filepath.Join(dir2, "work.md"))
	if err != nil || string(b) != "진행 중" {
		t.Errorf("이전 작업을 이어받지 못함: %v %q", err, b)
	}
}
