package initcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 정적 대시보드: 순환의 현황 단계가 dashboard.html 을 만들고, 아티팩트로 보관하며, 브랜치를 지정했으면 게시한다.

func TestDashboardStepsAreWired(t *testing.T) {
	_, w := loadCycle(t)
	steps := w.Jobs["cycle"].Steps
	st := steps[indexOf(steps, "현황")]
	for _, frag := range []string{"-publish", "-html dashboard.html", `"${pages_args[@]}"`, `pages_args=(-pages-branch "$DASHBOARD_BRANCH")`} {
		if !strings.Contains(st.Run, frag) {
			t.Errorf("현황 단계에 %q 없음:\n%s", frag, st.Run)
		}
	}
	if strings.Contains(st.Run, "${{") {
		t.Errorf("현황 단계에 표현식을 직접 보간하면 안 됨: %s", st.Run)
	}

	i := indexOf(steps, "대시보드 보관")
	if i < 0 || i != indexOf(steps, "현황")+1 {
		t.Fatalf("현황 바로 뒤에 보관 단계가 있어야 함: %d", i)
	}
	art := steps[i]
	if !strings.HasPrefix(art.Uses, "actions/upload-artifact@v4") || art.With["path"] != "dashboard.html" || art.With["name"] != "uroboros-dashboard" {
		t.Errorf("아티팩트 단계: %+v", art)
	}
	// 파일이 없으면(현황 단계가 일찍 실패) 건너뛰고, 취소돼도 건너뛴다. 현황이 실패해도 만들어진 파일은 보관한다.
	if !strings.Contains(art.If, "!cancelled()") || !strings.Contains(art.If, "hashFiles('dashboard.html') != ''") {
		t.Errorf("조건: %q", art.If)
	}
	if art.With["retention-days"] == "" {
		t.Error("보관 기간을 정해야 함(아티팩트가 쌓이지 않게)")
	}
	in := w.On.Call.Inputs["dashboard-branch"]
	if in.Type != "string" || in.Default != "" {
		t.Errorf("입력: %+v (기본은 게시하지 않음)", in)
	}
	if w.Jobs["cycle"].Env["DASHBOARD_BRANCH"] != "${{ inputs.dashboard-branch }}" {
		t.Errorf("환경: %v", w.Jobs["cycle"].Env)
	}
	_, caller := render(t, Params{DevRepo: "o/dev"})
	if got := caller.Jobs["cycle"].With["dashboard-branch"]; got != "${{ vars.UROBOROS_DASHBOARD_BRANCH }}" {
		t.Errorf("호출 파일은 저장소 변수로: %q", got)
	}
}

// 가짜 graph 로 현황 단계를 실제 bash 에서 돌려 게시 옵션이 브랜치를 지정했을 때만 전달되는지 확인한다.
func TestDashboardPagesArgIsPassedOnlyWhenConfigured(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 없음")
	}
	_, w := loadCycle(t)
	steps := w.Jobs["cycle"].Steps
	script := steps[indexOf(steps, "현황")].Run
	dir := t.TempDir()
	sum := filepath.Join(dir, "summary")
	if err := os.WriteFile(filepath.Join(dir, "graph"), []byte("#!/bin/bash\necho \"ARGS: $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(branch string) string {
		os.WriteFile(sum, nil, 0o644)
		cmd := exec.Command(bash, "-c", script)
		cmd.Dir = dir
		cmd.Env = []string{"SPEC_REPO=o/spec", "DEV_REPO=o/dev", "DECIDERS=", "DASHBOARD_BRANCH=" + branch, "GITHUB_STEP_SUMMARY=" + sum, "PATH=" + os.Getenv("PATH")}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		got, _ := os.ReadFile(sum)
		return string(got)
	}
	if got := run(""); !strings.Contains(got, "-html dashboard.html") || strings.Contains(got, "pages-branch") {
		t.Errorf("브랜치를 지정하지 않으면 게시하지 않는다: %q", got)
	}
	if got := run("gh-pages"); !strings.Contains(got, "-html dashboard.html -pages-branch gh-pages") {
		t.Errorf("브랜치를 지정하면 전달: %q", got)
	}
}
