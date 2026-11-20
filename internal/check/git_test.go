package check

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

// repo는 main 에 verified 요구사항 A(증거 있음)와 스펙 파일을 가진 실제 git 저장소다.
func repo(t *testing.T) string {
	t.Helper()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "specs/A/contract.md", "POST /a")
	write(t, dir, "specs/A/acceptance.md", "- 204")
	write(t, dir, "specs/A/e2e/a_test.go", "package e2e")
	write(t, dir, "specs/A/decisions.md", "| 경로 | /a |")
	saveCatalog(t, dir, cat(t, map[string]core.Status{"A": core.Verified}))
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	return dir
}

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func saveCatalog(t *testing.T, dir string, c *core.Catalog) {
	t.Helper()
	if err := c.Save(filepath.Join(dir, "catalog.json")); err != nil {
		t.Fatal(err)
	}
}

// pr은 main 에서 브랜치를 따 변경을 커밋하고 main 으로 돌아온다. 브랜치 이름을 돌려준다.
func pr(t *testing.T, dir string, change func()) string {
	t.Helper()
	git(t, dir, "checkout", "-q", "-b", "pr", "main")
	change()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "pr")
	git(t, dir, "checkout", "-q", "main")
	return "pr"
}

func run(t *testing.T, dir, base, head string) Result {
	t.Helper()
	res, err := FromGit(context.Background(), execx.OS{}, dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestFromGitE2EOnlyChangeOnVerifiedPasses(t *testing.T) {
	dir := repo(t)
	head := pr(t, dir, func() {
		write(t, dir, "specs/A/e2e/a_test.go", "package e2e // 보강")
		write(t, dir, "specs/A/decisions.md", "| 만료 | 401 |")
	})
	r := run(t, dir, "main", head)
	if !r.OK() || !strings.Contains(strings.Join(r.Notes, "\n"), "E2E 변경은 강등 없이 허용") {
		t.Errorf("PROFILE-1 #20 같은 PR은 통과: %+v", r)
	}
}

func TestFromGitContractChangeWithoutDemotionFails(t *testing.T) {
	dir := repo(t)
	head := pr(t, dir, func() { write(t, dir, "specs/A/contract.md", "POST /a (v2)") })
	r := run(t, dir, "main", head)
	if r.OK() || !strings.Contains(joined(r), "강등") {
		t.Errorf("계약 변경은 막혀야 함: %+v", r)
	}
	// 같은 PR에서 reconfirm 으로 강등하면 통과
	dir2 := repo(t)
	head = pr(t, dir2, func() {
		write(t, dir2, "specs/A/contract.md", "POST /a (v2)")
		saveCatalog(t, dir2, cat(t, map[string]core.Status{"A": core.Reconfirm}))
	})
	if r := run(t, dir2, "main", head); !r.OK() {
		t.Errorf("강등과 함께면 통과: %v", r.Violations)
	}
}

func TestFromGitRenameCountsAsDeleteAndAdd(t *testing.T) {
	dir := repo(t)
	head := pr(t, dir, func() { git(t, dir, "mv", "specs/A/acceptance.md", "specs/A/acceptance-v2.md") })
	if r := run(t, dir, "main", head); r.OK() {
		t.Errorf("계약 파일 이름 바꾸기도 계약 변경이다: %+v", r)
	}
}

// base 브랜치가 PR 분기 이후 앞서갔어도(다른 변경이 병합됨) PR이 하지 않은 변경을 PR 탓으로 돌리지 않는다.
func TestFromGitUsesMergeBase(t *testing.T) {
	dir := repo(t)
	head := pr(t, dir, func() { write(t, dir, "specs/A/e2e/a_test.go", "package e2e // PR") })
	// main 이 PR 분기 뒤에 앞서간다: 계약이 바뀌고 요구사항이 폐기됐다(예: 다른 PR이 병합됨).
	// 그 tip 의 카탈로그로 PR을 평가하면 deprecated → verified 부활로 오인해 PR 탓으로 돌리게 된다.
	write(t, dir, "specs/A/contract.md", "POST /a (main 에서 바뀜)")
	saveCatalog(t, dir, cat(t, map[string]core.Status{"A": core.Deprecated}))
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "main advanced")
	r := run(t, dir, "main", head)
	if !r.OK() {
		t.Errorf("main 이 앞서가도 PR 자체는 E2E 변경뿐이다: %v", r.Violations)
	}
}

func TestFromGitCatalogEdgeCases(t *testing.T) {
	// base 에 카탈로그가 없는 저장소(처음 등록하는 PR)
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "README.md", "x")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "init")
	head := pr(t, dir, func() {
		saveCatalog(t, dir, cat(t, map[string]core.Status{"N": core.Registered}))
		write(t, dir, "specs/N/contract.md", "x")
	})
	if r := run(t, dir, "main", head); !r.OK() {
		t.Errorf("카탈로그가 처음 생기는 PR: %v", r.Violations)
	}

	// 깨진 카탈로그는 오류가 아니라 위반이다(PR 검사 실패로 보이게).
	dir2 := repo(t)
	head2 := pr(t, dir2, func() { write(t, dir2, "catalog.json", "{깨짐") })
	r := run(t, dir2, "main", head2)
	if r.OK() || !strings.Contains(joined(r), "catalog.json") {
		t.Errorf("깨진 카탈로그: %+v", r)
	}

	// 증거를 verified 가 아닌 상태에 심은 카탈로그(손으로 고침)
	dir3 := repo(t)
	head3 := pr(t, dir3, func() {
		b, _ := os.ReadFile(filepath.Join(dir3, "catalog.json"))
		write(t, dir3, "catalog.json", strings.Replace(string(b), `"status": "verified"`, `"status": "confirmed"`, 1))
	})
	if r := run(t, dir3, "main", head3); r.OK() {
		t.Errorf("증거가 있는 confirmed 는 로드가 거부돼 실패해야 함: %+v", r)
	}
}

func TestFromGitErrorsWithoutHistory(t *testing.T) {
	dir := repo(t)
	if _, err := FromGit(context.Background(), execx.OS{}, dir, "없는-ref", "main"); err == nil || !strings.Contains(err.Error(), "fetch-depth") {
		t.Errorf("merge-base 를 못 구하면 오류와 안내: %v", err)
	}
}

func TestParseNameStatus(t *testing.T) {
	got, err := parseNameStatus("A\tspecs/A/x.md\nM\tcatalog.json\nD\tplan/a b.md\nT\tx\n\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{{"specs/A/x.md", "A"}, {"catalog.json", "M"}, {"plan/a b.md", "D"}, {"x", "M"}}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %v want %v", i, got[i], want[i])
		}
	}
	for _, line := range []string{"R100\told\tnew", "C75\ta\tb"} {
		if _, err := parseNameStatus(line); err == nil {
			t.Errorf("%q: 이름 바꾸기·복사 줄은 오류(경로 두 개를 한 경로로 오인하면 종류를 잘못 분류한다)", line)
		}
	}
	if _, err := parseNameStatus("깨진 줄"); err == nil {
		t.Error("탭이 없는 줄은 오류")
	}
}
