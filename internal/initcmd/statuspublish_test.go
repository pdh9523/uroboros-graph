package initcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 현황 이슈 갱신과 새 결정 알림이 순환의 마지막 단계에 연결돼 있어야 한다.

func TestCallerPassesDecidersFromRepositoryVariable(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev"})
	if got := w.Jobs["cycle"].With["deciders"]; got != "${{ vars.UROBOROS_DECIDERS }}" {
		t.Errorf("결정자는 저장소 변수로: %q", got)
	}
}

func TestCycleDeclaresDecidersAndPublishesStatusLast(t *testing.T) {
	_, w := loadCycle(t)
	in := w.On.Call.Inputs["deciders"]
	if in.Type != "string" || in.Default != "" {
		t.Errorf("deciders 입력: %+v (기본은 빈 문자열 — 멘션 없이 코멘트만)", in)
	}
	_, caller := render(t, Params{DevRepo: "o/dev"})
	for k := range caller.Jobs["cycle"].With {
		if _, ok := w.On.Call.Inputs[k]; !ok {
			t.Errorf("호출 파일이 넘기는 %q 를 cycle.yml 이 선언하지 않음", k)
		}
	}
	steps := w.Jobs["cycle"].Steps
	last := steps[len(steps)-1]
	if last.Name != "현황" || !strings.Contains(last.If, "!cancelled()") {
		t.Fatalf("마지막 단계: %+v", last)
	}
	if !strings.Contains(last.Run, `-publish -deciders "$DECIDERS"`) || !strings.Contains(last.Run, `>> "$GITHUB_STEP_SUMMARY"`) {
		t.Errorf("현황 단계가 요약에 붙이고 현황 이슈를 갱신해야 함: %s", last.Run)
	}
	// 입력은 환경변수로만(스크립트에 직접 끼우면 주입 표면이 된다).
	if strings.Contains(last.Run, "${{") {
		t.Errorf("현황 단계에 표현식을 직접 보간하면 안 됨: %s", last.Run)
	}
}

// 가짜 graph 로 현황 단계를 실제 bash 에서 돌려 인자 전달과 출력 분리(표준 출력만 요약에 붙음)를 확인한다.
func TestStatusStepRunsAndKeepsSummaryClean(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 없음")
	}
	_, w := loadCycle(t)
	steps := w.Jobs["cycle"].Steps
	script := steps[len(steps)-1].Run
	dir := t.TempDir()
	sum := filepath.Join(dir, "summary")
	os.WriteFile(sum, nil, 0o644)
	fake := "#!/bin/bash\necho \"## 현황 본문\"\necho \"ARGS: $*\"\necho \"현황 이슈 #1 갱신\" >&2\n"
	if err := os.WriteFile(filepath.Join(dir, "graph"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "-c", script)
	cmd.Dir = dir
	cmd.Env = []string{"SPEC_REPO=o/spec", "DEV_REPO=o/dev", "DECIDERS=alice,bob", "GITHUB_STEP_SUMMARY=" + sum, "PATH=" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got, _ := os.ReadFile(sum)
	if !strings.Contains(string(got), "-publish -deciders alice,bob") || !strings.Contains(string(got), "## 현황 본문") {
		t.Errorf("요약: %q", got)
	}
	if strings.Contains(string(got), "갱신") {
		t.Errorf("갱신 결과(표준 오류)가 요약에 섞이면 안 됨: %q", got)
	}
	if !strings.Contains(string(out), "현황 이슈 #1 갱신") {
		t.Errorf("갱신 결과는 로그에 보여야 함: %q", out)
	}
}

func TestRequiredChecksSwitchIsWiredFromVariableToDevNode(t *testing.T) {
	_, caller := render(t, Params{DevRepo: "o/dev"})
	if got := caller.Jobs["cycle"].With["required-checks"]; got != "${{ vars.UROBOROS_REQUIRED_CHECKS || 'on' }}" {
		t.Errorf("기본은 on, 저장소 변수로 끌 수 있어야 함: %q", got)
	}
	_, w := loadCycle(t)
	in := w.On.Call.Inputs["required-checks"]
	if in.Type != "string" || in.Default != "on" {
		t.Errorf("입력: %+v", in)
	}
	if w.Jobs["cycle"].Env["REQUIRED_CHECKS"] != "${{ inputs.required-checks }}" {
		t.Errorf("환경: %v", w.Jobs["cycle"].Env)
	}
	steps := w.Jobs["cycle"].Steps
	dev := steps[indexOf(steps, "dev")].Run
	if !strings.Contains(dev, `-required-checks "$REQUIRED_CHECKS"`) {
		t.Errorf("dev 노드에만 전달: %s", dev)
	}
	for _, n := range []string{"upstream", "spec-drive", "verify", "audit"} {
		if strings.Contains(steps[indexOf(steps, n)].Run, "required-checks") {
			t.Errorf("%s 는 이 옵션을 받지 않는다", n)
		}
	}
}
