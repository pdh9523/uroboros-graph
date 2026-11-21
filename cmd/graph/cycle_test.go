package main

import (
	"strings"
	"testing"
)

// 연속 패스 명령이 노드에 넘기는 인자는 워크플로우가 노드를 따로 실행하던 명령과 같아야 한다(동작이 달라지면 안 된다).
func TestCycleNodeArgsMatchTheStandaloneCommands(t *testing.T) {
	p := cycleParams{specRoot: "/s", devRoot: "/d", specRepo: "o/spec", devRepo: "o/dev", planDir: "docs/plan", model: "m", requiredChecks: "off"}
	a := p.nodeArgs()
	join := func(n string) string { return strings.Join(a[n], " ") }

	if got := join("upstream"); got != "-root /s -repo o/spec -plan-dir docs/plan -model m" {
		t.Errorf("upstream: %s", got)
	}
	if got := join("spec-drive"); got != "-root /s -repo o/spec -model m" {
		t.Errorf("spec-drive: %s", got)
	}
	if got := join("dev"); got != "-spec-root /s -dev-root /d -spec-repo o/spec -dev-repo o/dev -required-checks off -model m" {
		t.Errorf("dev: %s", got)
	}
	if got := join("audit"); got != "-spec-root /s -dev-root /d -spec-repo o/spec -dev-repo o/dev -model m" {
		t.Errorf("audit: %s", got)
	}
	// FE 저장소가 없으면 -fe-repo 를 넣지 않는다(typed nil 처럼 FE 호출이 실행되면 안 된다).
	if got := join("verify"); strings.Contains(got, "fe-repo") || got != "-spec-root /s -dev-root /d -spec-repo o/spec -dev-repo o/dev -model m" {
		t.Errorf("verify(FE 없음): %s", got)
	}
	p.feRepo = "o/fe"
	if got := strings.Join(p.nodeArgs()["verify"], " "); got != "-spec-root /s -dev-root /d -spec-repo o/spec -dev-repo o/dev -fe-repo o/fe -model m" {
		t.Errorf("verify(FE 있음): %s", got)
	}
	// 필수 상태 검사 옵션은 dev 에만 간다.
	for _, n := range []string{"upstream", "spec-drive", "verify", "audit"} {
		if strings.Contains(join(n), "required-checks") {
			t.Errorf("%s 는 이 옵션을 받지 않는다", n)
		}
	}
	if len(a) != 5 {
		t.Errorf("노드 5개: %v", a)
	}
}

func TestValidPagesBranch(t *testing.T) {
	for _, ok := range []string{"gh-pages", "pages", "docs/site", "release-1.0", "a_b"} {
		if !validPagesBranch(ok) {
			t.Errorf("%q: 허용돼야 함", ok)
		}
	}
	// 브랜치 이름은 API 경로에 그대로 들어간다.
	for _, bad := range []string{"", "-flag", "a b", "a;b", "a\nb", "../x", "a/../b", "a?x=1", "a#b", "a\"b", ".hidden"} {
		if validPagesBranch(bad) {
			t.Errorf("%q: 거부돼야 함", bad)
		}
	}
}
