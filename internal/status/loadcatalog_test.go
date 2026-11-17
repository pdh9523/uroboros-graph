package status

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/execx"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func saveCatalog(t *testing.T, dir string, verified bool) {
	t.Helper()
	c := core.NewCatalog()
	if err := c.Register(core.Requirement{ID: "A", Title: "로그인"}, core.Upstream, core.Human); err != nil {
		t.Fatal(err)
	}
	if err := c.Transition("A", core.Confirmed, core.SpecDrive, core.Human); err != nil {
		t.Fatal(err)
	}
	if verified {
		if err := c.Transition("A", core.Verified, core.Verify, core.Auto); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Save(filepath.Join(dir, "catalog.json")); err != nil {
		t.Fatal(err)
	}
}

// 같은 순환에서 병합된 변경(verify의 승격 PR)이 현황에 빠지면 요구사항 상태가 한 틱씩 늦어진다.
// 실제 실행에서 로컬 클론의 confirmed를 보여 줬다(원격은 이미 verified).
func TestLoadCatalogReadsLatestRemoteEvenWhenLocalCloneIsBehind(t *testing.T) {
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	root := t.TempDir()
	origin, local, other := filepath.Join(root, "origin.git"), filepath.Join(root, "local"), filepath.Join(root, "other")
	git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	git(t, root, "clone", "-q", origin, local)
	saveCatalog(t, local, false)
	git(t, local, "add", "-A")
	git(t, local, "commit", "-q", "-m", "confirmed")
	git(t, local, "push", "-q", "-u", "origin", "main")

	// 다른 클론(= 같은 순환에서 승격 PR을 병합한 쪽)이 verified로 올린다. local은 뒤처진다.
	git(t, root, "clone", "-q", origin, other)
	saveCatalog(t, other, true)
	git(t, other, "add", "-A")
	git(t, other, "commit", "-q", "-m", "verified")
	git(t, other, "push", "-q", "origin", "main")

	c, err := LoadCatalog(context.Background(), execx.OS{}, local, "main")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := c.Get("A"); r.Status != core.Verified {
		t.Errorf("원격의 최신 카탈로그를 읽어야 함: %s", r.Status)
	}
	// 읽기 전용: 로컬 작업 트리와 브랜치는 그대로다.
	if b, _ := os.ReadFile(filepath.Join(local, "catalog.json")); !strings.Contains(string(b), `"confirmed"`) {
		t.Error("작업 트리를 바꾸면 안 됨")
	}
	if got := git(t, local, "status", "--porcelain"); got != "" {
		t.Errorf("작업 트리가 더러워짐: %q", got)
	}
}

func TestLoadCatalogFallsBackToWorkingTreeWithoutRemote(t *testing.T) {
	dir := t.TempDir()
	saveCatalog(t, dir, false) // git 저장소도 원격도 없다
	c, err := LoadCatalog(context.Background(), execx.OS{}, dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := c.Get("A"); r.Status != core.Confirmed {
		t.Errorf("원격을 읽을 수 없으면 작업 트리 파일: %s", r.Status)
	}
	if _, err := LoadCatalog(context.Background(), execx.OS{}, t.TempDir(), "main"); err == nil {
		t.Error("어디에도 카탈로그가 없으면 오류")
	}
}
