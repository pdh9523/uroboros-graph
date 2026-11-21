package initcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 노드는 이제 `graph run cycle` 한 단계에서 정해진 순서로 돌고, 진행이 있으면 같은 실행 안에서 반복한다.

func cycleStep(t *testing.T) (step, workflow) {
	t.Helper()
	_, w := loadCycle(t)
	steps := w.Jobs["cycle"].Steps
	i := indexOf(steps, "순환")
	if i < 0 {
		t.Fatalf("순환 단계가 없다: %+v", steps)
	}
	return steps[i], w
}

func TestCycleStepRunsAllNodesViaOneCommandBeforeStatus(t *testing.T) {
	st, w := cycleStep(t)
	steps := w.Jobs["cycle"].Steps
	if !(indexOf(steps, "graph 빌드") < indexOf(steps, "순환") && indexOf(steps, "순환") < indexOf(steps, "현황")) {
		t.Error("빌드 → 순환 → 현황 순서")
	}
	// 노드별 단계는 없다(순서·반복은 도구가 책임진다).
	for _, n := range []string{"upstream", "spec-drive", "dev", "verify", "audit"} {
		if indexOf(steps, n) >= 0 {
			t.Errorf("노드별 단계 %q 가 남아 있음", n)
		}
	}
	for _, frag := range []string{
		"./graph run cycle", "-spec-root spec -dev-root dev", `-spec-repo "$SPEC_REPO" -dev-repo "$DEV_REPO"`, `-plan-dir "$PLAN_DIR"`,
		`-nodes "$NODES"`, `-passes "$PASSES"`, `-required-checks "$REQUIRED_CHECKS"`, `-model "$MODEL"`, `"${fe_args[@]}"`,
	} {
		if !strings.Contains(st.Run, frag) {
			t.Errorf("순환 명령에 %q 없음:\n%s", frag, st.Run)
		}
	}
	// 앞 단계(설정)가 실패했으면 실행하지 않는다(기본 조건 success). 현황만 !cancelled 로 항상 남긴다.
	if st.If != "" {
		t.Errorf("순환 단계는 앞 단계가 모두 성공했을 때만 돈다(기본 조건): %q", st.If)
	}
	// 실패해도 요약의 코드 펜스가 열린 채 끊기지 않고, 종료 코드는 보존된다.
	for _, frag := range []string{"set +e", "set -o pipefail", "${PIPESTATUS[0]}", `exit "$rc"`} {
		if !strings.Contains(st.Run, frag) {
			t.Errorf("단계 스크립트에 %q 없음", frag)
		}
	}
	if st.Shell != "bash" {
		t.Errorf("shell: %q", st.Shell)
	}
	// 입력은 환경변수로만(스크립트에 직접 끼우면 주입 표면이 된다).
	if strings.Contains(st.Run, "${{") {
		t.Errorf("run 에 표현식을 직접 보간하면 안 됨: %s", st.Run)
	}
	last := steps[len(steps)-1]
	if last.Name != "현황" || !strings.Contains(last.If, "!cancelled()") {
		t.Errorf("마지막 단계는 실패해도 항상 현황을 남겨야 함: %+v", last)
	}
}

func TestCycleEnvAndInputsAreWired(t *testing.T) {
	_, w := cycleStep(t)
	j := w.Jobs["cycle"]
	for k, want := range map[string]string{
		"DEV_REPO": "${{ inputs.dev-repo }}", "FE_REPO": "${{ inputs.fe-repo }}", "PLAN_DIR": "${{ inputs.plan-dir }}", "MODEL": "${{ inputs.model }}",
		"NODES": "${{ inputs.nodes }}", "SPEC_REPO": "${{ github.repository }}", "DECIDERS": "${{ inputs.deciders }}",
		"REQUIRED_CHECKS": "${{ inputs.required-checks }}", "PASSES": "${{ inputs.passes }}",
	} {
		if j.Env[k] != want {
			t.Errorf("env %s = %q, want %q", k, j.Env[k], want)
		}
	}
	in := w.On.Call.Inputs
	if in["passes"].Type != "string" || in["passes"].Default != "4" || in["required-checks"].Default != "on" {
		t.Errorf("입력 기본값: passes=%+v required-checks=%+v", in["passes"], in["required-checks"])
	}
	// 호출 파일: 저장소 변수로 조절한다(1이면 연속 패스를 끈다).
	_, caller := render(t, Params{DevRepo: "o/dev"})
	cw := caller.Jobs["cycle"].With
	if cw["passes"] != "${{ vars.UROBOROS_PASSES || '4' }}" || cw["required-checks"] != "${{ vars.UROBOROS_REQUIRED_CHECKS || 'on' }}" {
		t.Errorf("호출 파일: %v", cw)
	}
	for k := range cw {
		if _, ok := in[k]; !ok {
			t.Errorf("호출 파일이 넘기는 %q 를 cycle.yml 이 선언하지 않음", k)
		}
	}
}

// 가짜 graph 로 순환 단계를 실제 bash 에서 돌려 인자 전달, 선택적 FE 인자, 종료 코드·요약 보존을 확인한다.
func TestCycleStepBehaviorInBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 없음")
	}
	st, _ := cycleStep(t)
	dir := t.TempDir()
	sum := filepath.Join(dir, "summary")
	run := func(fe string, exit string) (string, error) {
		os.WriteFile(sum, nil, 0o644)
		os.WriteFile(filepath.Join(dir, "graph"), []byte("#!/bin/bash\necho \"ARGS: $*\"\nexit "+exit+"\n"), 0o755)
		cmd := exec.Command(bash, "-c", st.Run)
		cmd.Dir = dir
		cmd.Env = []string{"SPEC_REPO=o/spec", "DEV_REPO=o/dev", "FE_REPO=" + fe, "PLAN_DIR=docs/plan", "NODES=dev,verify", "PASSES=3",
			"REQUIRED_CHECKS=off", "MODEL=", "GITHUB_STEP_SUMMARY=" + sum, "PATH=" + os.Getenv("PATH")}
		err := cmd.Run()
		got, _ := os.ReadFile(sum)
		return string(got), err
	}
	got, err := run("", "0")
	if err != nil {
		t.Fatal(err)
	}
	want := "run cycle -spec-root spec -dev-root dev -spec-repo o/spec -dev-repo o/dev -plan-dir docs/plan -nodes dev,verify -passes 3 -required-checks off -model"
	if !strings.Contains(got, want) || strings.Contains(got, "fe-repo") {
		t.Errorf("FE 없음: 요약 %q", got)
	}
	if got, _ := run("o/fe", "0"); !strings.Contains(got, "-dev-repo o/dev -fe-repo o/fe -plan-dir") {
		t.Errorf("FE 있음: %q", got)
	}
	// 도구가 실패하면 단계도 실패하고(tee 뒤에서도 보존), 요약의 코드 펜스는 닫힌다.
	got, err = run("", "1")
	if err == nil || strings.Count(got, "```") != 2 {
		t.Errorf("종료 코드·펜스: err=%v 요약=%q", err, got)
	}
}
