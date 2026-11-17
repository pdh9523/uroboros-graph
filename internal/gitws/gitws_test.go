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

// 브랜치가 만들어진 뒤 Base가 앞서 나간 경우: 이어받을 때 최신 Base가 합쳐져 있어야 한다.
func TestCheckoutExistingBranchMergesAdvancedBase(t *testing.T) {
	_, repo := setup(t)
	ctx := context.Background()
	w := &Worktrees{R: execx.OS{}, Repo: repo, Base: "main", Dir: t.TempDir()}

	dir, _, cleanup, err := w.Checkout(ctx, "spec/B")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "b.md"), []byte("B 작업"), 0o644)
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-q", "-m", "B wip")
	sh(t, dir, "push", "-q", "-u", "origin", "spec/B")
	cleanup()

	// 다른 요구사항이 병합돼 main이 앞서 나간다(PR #1 병합과 같은 상황).
	os.WriteFile(filepath.Join(repo, "a-merged.md"), []byte("A 병합됨"), 0o644)
	sh(t, repo, "add", "-A")
	sh(t, repo, "commit", "-q", "-m", "A merged")
	sh(t, repo, "push", "-q", "origin", "main")

	dir2, existing, cleanup2, err := w.Checkout(ctx, "spec/B")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	if !existing {
		t.Error("existing=false")
	}
	if b, err := os.ReadFile(filepath.Join(dir2, "a-merged.md")); err != nil || string(b) != "A 병합됨" {
		t.Errorf("앞서 나간 base가 합쳐지지 않음: %v %q", err, b)
	}
	if b, err := os.ReadFile(filepath.Join(dir2, "b.md")); err != nil || string(b) != "B 작업" {
		t.Errorf("기존 작업이 사라짐: %v %q", err, b)
	}
}

// 충돌하면 오류로 보고하고, 반쯤 병합된 worktree를 남기지 않는다.
func TestCheckoutConflictingBaseFailsCleanly(t *testing.T) {
	_, repo := setup(t)
	ctx := context.Background()
	w := &Worktrees{R: execx.OS{}, Repo: repo, Base: "main", Dir: t.TempDir()}

	dir, _, cleanup, err := w.Checkout(ctx, "spec/C")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(`{"from":"branch"}`), 0o644)
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-q", "-m", "branch edit")
	sh(t, dir, "push", "-q", "-u", "origin", "spec/C")
	cleanup()

	os.WriteFile(filepath.Join(repo, "catalog.json"), []byte(`{"from":"main"}`), 0o644)
	sh(t, repo, "add", "-A")
	sh(t, repo, "commit", "-q", "-m", "main edit")
	sh(t, repo, "push", "-q", "origin", "main")

	if _, _, _, err := w.Checkout(ctx, "spec/C"); err == nil || !strings.Contains(err.Error(), "충돌") {
		t.Fatalf("충돌을 오류로 보고해야 함: %v", err)
	}
	// worktree가 남아 있지 않으므로 같은 브랜치를 다시 체크아웃 시도해도 '이미 사용 중' 오류가 아니다.
	if out := sh(t, repo, "worktree", "list"); strings.Contains(out, "spec_C") {
		t.Errorf("실패한 worktree가 남음:\n%s", out)
	}
}

func TestAncestry(t *testing.T) {
	_, repo := setup(t)
	c1 := sh(t, repo, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(repo, "x.md"), []byte("x"), 0o644)
	sh(t, repo, "add", "-A")
	sh(t, repo, "commit", "-q", "-m", "c2")
	c2 := sh(t, repo, "rev-parse", "HEAD")

	a := &Ancestry{R: execx.OS{}, Repo: repo}
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		anc, des string
		want     bool
	}{
		{"조상", c1, c2, true},
		{"같은 커밋", c2, c2, true}, // 구현 병합 커밋이 곧 배포 리비전인 경우
		{"후손은 조상이 아님", c2, c1, false},
	} {
		got, err := a.IsAncestor(ctx, tc.anc, tc.des)
		if err != nil || got != tc.want {
			t.Errorf("%s: got=%v err=%v want=%v", tc.name, got, err, tc.want)
		}
	}
	if _, err := a.IsAncestor(ctx, "0000000000000000000000000000000000000000", c2); err == nil {
		t.Error("없는 커밋은 false가 아니라 오류여야 함(배포 대기로 오인하면 영원히 검증이 안 된다)")
	}
}

func TestRemoteTipAndDeleteRemote(t *testing.T) {
	origin, repo := setup(t)
	w := &Worktrees{R: execx.OS{}, Repo: repo, Base: "main", Dir: t.TempDir()}
	ctx := context.Background()

	if tip, err := w.RemoteTip(ctx, "spec/A"); err != nil || tip != "" {
		t.Fatalf("없는 브랜치는 빈 문자열: %q %v", tip, err)
	}
	dir, _, cleanup, err := w.Checkout(ctx, "spec/A")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "a.md"), []byte("a"), 0o644)
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-q", "-m", "a")
	sh(t, dir, "push", "-q", "-u", "origin", "spec/A")
	want := sh(t, dir, "rev-parse", "HEAD")
	cleanup()

	if tip, err := w.RemoteTip(ctx, "spec/A"); err != nil || tip != want {
		t.Fatalf("원격 끝 커밋: %q %v, 기대 %q", tip, err, want)
	}
	// 접두가 같은 다른 브랜치와 혼동하지 않는다.
	if tip, _ := w.RemoteTip(ctx, "spec/"); tip != "" {
		t.Errorf("정확히 일치하는 브랜치만: %q", tip)
	}
	if err := w.DeleteRemote(ctx, "spec/A"); err != nil {
		t.Fatal(err)
	}
	if out := sh(t, origin, "branch", "--list", "spec/A"); out != "" {
		t.Errorf("원격 브랜치가 삭제되지 않음: %q", out)
	}
	if tip, _ := w.RemoteTip(ctx, "spec/A"); tip != "" {
		t.Error("삭제 후에도 조회됨")
	}
}

// 병합된 PR의 브랜치가 지워지지 않고 남아 있을 때, 정리 후 다시 체크아웃하면 옛 커밋이 아니라 최신 main에서 새로 시작한다.
func TestCheckoutAfterClearingLeftoverStartsFromBase(t *testing.T) {
	_, repo := setup(t)
	ctx := context.Background()
	w := &Worktrees{R: execx.OS{}, Repo: repo, Base: "main", Dir: t.TempDir()}

	dir, _, cleanup, err := w.Checkout(ctx, "spec/A")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(`{"옛":"작업"}`), 0o644)
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-q", "-m", "옛 작업")
	sh(t, dir, "push", "-q", "-u", "origin", "spec/A")
	cleanup()

	// main이 같은 파일을 다르게 바꾼다(옛 브랜치를 이어받으면 충돌하는 상황).
	os.WriteFile(filepath.Join(repo, "catalog.json"), []byte(`{"새":"main"}`), 0o644)
	sh(t, repo, "add", "-A")
	sh(t, repo, "commit", "-q", "-m", "main 변경")
	sh(t, repo, "push", "-q", "origin", "main")

	if _, _, _, err := w.Checkout(ctx, "spec/A"); err == nil {
		t.Fatal("정리하지 않으면 충돌해야 함(이 테스트의 전제)")
	}
	if err := w.DeleteRemote(ctx, "spec/A"); err != nil {
		t.Fatal(err)
	}
	dir2, existing, cleanup2, err := w.Checkout(ctx, "spec/A")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	if existing {
		t.Error("정리 후에는 새 브랜치여야 함")
	}
	if b, _ := os.ReadFile(filepath.Join(dir2, "catalog.json")); string(b) != `{"새":"main"}` {
		t.Errorf("최신 main에서 시작해야 함: %q", b)
	}
}
