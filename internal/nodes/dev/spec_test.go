package dev

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

func writeSpec(t *testing.T, root, id string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, "specs", id, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

var baseSpec = map[string]string{
	"contract.md":        "POST /auth/logout",
	"acceptance.md":      "- 204를 돌려준다",
	"e2e/logout_test.go": "package e2e",
}

func TestSpecHashIsStableAndSensitive(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	writeSpec(t, a, "X", baseSpec)
	writeSpec(t, b, "X", baseSpec) // 다른 경로, 같은 내용

	ha, err := SpecHash(a, "X")
	if err != nil {
		t.Fatal(err)
	}
	if hb, _ := SpecHash(b, "X"); ha != hb {
		t.Errorf("같은 내용인데 해시가 다름: %s %s", ha, hb)
	}
	if h2, _ := SpecHash(a, "X"); h2 != ha {
		t.Error("해시가 결정적이지 않음")
	}

	// 내용이 바뀌면 해시가 바뀐다.
	writeSpec(t, a, "X", map[string]string{"contract.md": "POST /auth/logout-v2"})
	if h3, _ := SpecHash(a, "X"); h3 == ha {
		t.Error("내용을 바꿨는데 해시가 같음")
	}
	// 파일이 추가돼도 바뀐다(E2E 추가 등).
	hBefore, _ := SpecHash(b, "X")
	writeSpec(t, b, "X", map[string]string{"e2e/more_test.go": "package e2e"})
	if h4, _ := SpecHash(b, "X"); h4 == hBefore {
		t.Error("파일을 추가했는데 해시가 같음")
	}
	// 같은 내용을 다른 파일명으로 옮겨도 바뀐다(경로가 해시에 반영된다).
	c := t.TempDir()
	writeSpec(t, c, "X", map[string]string{"contract.md": "POST /auth/logout", "acceptance.md": "- 204를 돌려준다", "e2e/renamed_test.go": "package e2e"})
	if hc, _ := SpecHash(c, "X"); hc == ha {
		t.Error("파일명이 달라졌는데 해시가 같음")
	}
}

func TestSpecHashErrorsWhenSpecMissing(t *testing.T) {
	if _, err := SpecHash(t.TempDir(), "NOPE"); err == nil {
		t.Error("스펙이 없는데 해시가 계산됨(확정됐는데 스펙이 없는 상태를 숨기면 안 된다)")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "specs", "EMPTY"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := SpecHash(root, "EMPTY"); err == nil {
		t.Error("빈 스펙 디렉터리가 통과함")
	}
}

func TestSnapshotCopiesSpecAndConventionsAndIgnoresThem(t *testing.T) {
	root, wt := t.TempDir(), t.TempDir()
	writeSpec(t, root, "X", baseSpec)
	writeSpec(t, root, "Y", map[string]string{"contract.md": "다른 요구사항"}) // 복사되면 안 된다
	if err := os.WriteFile(filepath.Join(root, "CONVENTIONS.md"), []byte("Go + gin"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 이전 세션이 남긴 낡은 스냅샷 파일
	stale := filepath.Join(wt, ".uroboros", "spec", "stale.md")
	os.MkdirAll(filepath.Dir(stale), 0o755)
	os.WriteFile(stale, []byte("낡음"), 0o644)

	if err := Snapshot(root, wt, "X"); err != nil {
		t.Fatal(err)
	}
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(wt, ".uroboros", "spec", filepath.FromSlash(rel)))
		if err != nil {
			return "<없음>"
		}
		return string(b)
	}
	if read("specs/X/contract.md") != "POST /auth/logout" || read("specs/X/e2e/logout_test.go") != "package e2e" {
		t.Error("스펙이 복사되지 않음")
	}
	if read("CONVENTIONS.md") != "Go + gin" {
		t.Error("CONVENTIONS.md가 복사되지 않음")
	}
	if read("specs/Y/contract.md") != "<없음>" {
		t.Error("다른 요구사항의 스펙이 복사됨")
	}
	if read("stale.md") != "<없음>" {
		t.Error("이전 스냅샷의 낡은 파일이 남음(스펙이 바뀌어도 옛 내용을 읽게 된다)")
	}
	// 세션이 git add -A 를 해도 스냅샷이 커밋되지 않도록 .gitignore 가 모든 것을 무시한다.
	if b, _ := os.ReadFile(filepath.Join(wt, ".uroboros", ".gitignore")); strings.TrimSpace(string(b)) != "*" {
		t.Errorf(".gitignore: %q", b)
	}
}

func TestSnapshotWithoutConventionsIsFine(t *testing.T) {
	root, wt := t.TempDir(), t.TempDir()
	writeSpec(t, root, "X", baseSpec)
	if err := Snapshot(root, wt, "X"); err != nil {
		t.Fatalf("CONVENTIONS.md가 없어도 스냅샷은 만들어져야 함: %v", err)
	}
}

func TestTicketMarkerRoundTrip(t *testing.T) {
	body := TicketBody(core.Requirement{ID: "A", Title: "로그인"}, "abc123def4567890", "o/spec")
	if h, ok := TicketSpecHash(body); !ok || h != "abc123def4567890" {
		t.Errorf("티켓 해시 왕복 실패: %q %v", h, ok)
	}
	if _, ok := TicketSpecHash("마커 없음"); ok {
		t.Error("마커 없는데 ok")
	}
	if got := LastSpecHash([]string{"x", SpecMarker("old"), "y", SpecMarker("new")}); got != "new" {
		t.Errorf("가장 최근 해시여야 함: %q", got)
	}
	if LastSpecHash(nil) != "" {
		t.Error("없으면 빈 문자열")
	}
}

func TestBranchHelpers(t *testing.T) {
	if id, ok := IDFromBranch("dev/LOGIN-1"); !ok || id != "LOGIN-1" {
		t.Error(id, ok)
	}
	for _, b := range []string{"spec/A", "dev/", "main"} {
		if _, ok := IDFromBranch(b); ok {
			t.Errorf("%q 는 dev 브랜치가 아님", b)
		}
	}
}

func writeCatalogWithSources(t *testing.T, root, id string, sources []string) {
	t.Helper()
	c := core.NewCatalog()
	if err := c.Register(core.Requirement{ID: id, Title: "t", Sources: sources}, core.Upstream, core.Human); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(filepath.Join(root, "catalog.json")); err != nil {
		t.Fatal(err)
	}
}

// 세션이 스펙과 사람의 이전 답변이 어긋나 보일 때 기획서 원문으로 직접 확인할 수 있어야 한다.
// (실제 실행에서 구현 세션이 "plan/login.md가 이 저장소에 없어 확인할 수 없다"며 스펙 결함으로 질문했다)
func TestSnapshotIncludesSourcePlans(t *testing.T) {
	root, wt := t.TempDir(), t.TempDir()
	writeSpec(t, root, "X", baseSpec)
	writeSpec(t, root, "Y", map[string]string{"contract.md": "다른"})
	os.MkdirAll(filepath.Join(root, "plan"), 0o755)
	os.WriteFile(filepath.Join(root, "plan", "x.md"), []byte("X의 기획서"), 0o644)
	os.WriteFile(filepath.Join(root, "plan", "y.md"), []byte("Y의 기획서"), 0o644) // 다른 요구사항의 근거 — 복사되면 안 된다
	writeCatalogWithSources(t, root, "X", []string{"plan/x.md", "plan/없음.md", "../밖.md"})

	if err := Snapshot(root, wt, "X"); err != nil {
		t.Fatal(err)
	}
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(wt, ".uroboros", "spec", filepath.FromSlash(rel)))
		if err != nil {
			return "<없음>"
		}
		return string(b)
	}
	if read("plan/x.md") != "X의 기획서" {
		t.Error("근거 기획서가 같은 상대 경로로 복사돼야 함")
	}
	if read("plan/y.md") != "<없음>" {
		t.Error("다른 요구사항의 기획서가 복사됨")
	}
	if _, err := os.Stat(filepath.Join(wt, ".uroboros", "밖.md")); !os.IsNotExist(err) {
		t.Error("저장소 밖을 가리키는 근거는 복사하면 안 됨")
	}
	// 스냅샷 전체가 커밋되지 않도록 .gitignore가 있다(기획서도 포함).
	if b, _ := os.ReadFile(filepath.Join(wt, ".uroboros", ".gitignore")); strings.TrimSpace(string(b)) != "*" {
		t.Error(".gitignore")
	}
}

func TestSnapshotWithoutCatalogStillWorks(t *testing.T) {
	root, wt := t.TempDir(), t.TempDir()
	writeSpec(t, root, "X", baseSpec) // 카탈로그 없음
	if err := Snapshot(root, wt, "X"); err != nil {
		t.Fatalf("카탈로그가 없어도 스펙 스냅샷은 만들어져야 함: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".uroboros", "spec", "specs", "X", "contract.md")); err != nil {
		t.Error("스펙이 복사돼야 함")
	}
}
