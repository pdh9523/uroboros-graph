package initcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// 스펙 PR 검사(spec-check): 호출 파일(init 이 생성)과 재사용 워크플로우(.github/workflows/spec-check.yml).

func renderSpecCheck(t *testing.T, p SpecCheckParams) (string, workflow) {
	t.Helper()
	out, err := RenderSpecCheck(p)
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal([]byte(out), &w); err != nil {
		t.Fatalf("스펙 검사 호출 파일이 올바른 YAML이 아니다: %v\n%s", err, out)
	}
	return out, w
}

func loadSpecCheck(t *testing.T) (string, workflow) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "spec-check.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatalf("spec-check.yml 이 올바른 YAML이 아니다: %v", err)
	}
	return string(b), w
}

func TestSpecCheckCallerShape(t *testing.T) {
	out, w := renderSpecCheck(t, SpecCheckParams{ToolRepo: "me/tool", ToolRef: "v0.2.0"})
	for _, bad := range []string{"[[", "]]", "<no value>"} {
		if strings.Contains(out, bad) {
			t.Errorf("치환되지 않은 흔적 %q", bad)
		}
	}
	for _, typ := range []string{"opened", "synchronize", "reopened"} {
		if !contains(w.On.PullRequest.Types, typ) {
			t.Errorf("PR %s 에 반응해야 함: %v", typ, w.On.PullRequest.Types)
		}
	}
	if w.Permissions["contents"] != "read" {
		t.Errorf("권한: %v", w.Permissions)
	}
	j := w.Jobs["check"]
	if j.Uses != "me/tool/.github/workflows/spec-check.yml@v0.2.0" || j.With["tool-ref"] != "v0.2.0" || j.With["tool-repo"] != "me/tool" {
		t.Errorf("uses/with: %q %v", j.Uses, j.With)
	}
	if !strings.HasSuffix(j.Uses, "@"+j.With["tool-ref"]) {
		t.Error("uses ref 와 tool-ref 가 같아야 함")
	}
	if j.With["base-ref"] != "${{ github.base_ref }}" {
		t.Errorf("base-ref: %v", j.With)
	}
	if len(j.Secrets) != 1 || j.Secrets["UROBOROS_TOKEN"] != "${{ secrets.UROBOROS_TOKEN }}" {
		t.Errorf("UROBOROS_TOKEN 하나만 명시적으로 넘겨야 함(inherit 는 소유자가 다르면 값이 비어 온다): %v", j.Secrets)
	}
	// 이 검사는 킬 스위치와 무관하다(비용이 없는 안전장치이므로 자동화를 꺼도 스펙 PR 가드는 동작해야 한다).
	if j.If != "" {
		t.Errorf("검사에 킬 스위치를 달면 안 됨: %q", j.If)
	}
	d, dw := renderSpecCheck(t, SpecCheckParams{})
	if dw.Jobs["check"].With["tool-ref"] != "main" || !strings.Contains(d, "pdh9523/uroboros-graph") {
		t.Errorf("기본값: %v", dw.Jobs["check"].With)
	}
}

func TestSpecCheckRejectsBadParams(t *testing.T) {
	for name, p := range map[string]SpecCheckParams{
		"도구 저장소 형식":  {ToolRepo: "tool"},
		"ref 에 @":    {ToolRef: "v1@x"},
		"ref 에 셸 문자": {ToolRef: "main; x"},
		"ref 에 따옴표":  {ToolRef: `m"ain`},
	} {
		if _, err := RenderSpecCheck(p); err == nil {
			t.Errorf("%s: 거부돼야 함", name)
		}
	}
}

func TestSpecCheckReusableWorkflow(t *testing.T) {
	text, w := loadSpecCheck(t)
	in := w.On.Call.Inputs
	if !in["base-ref"].Required {
		t.Error("base-ref 는 필수 입력")
	}
	_, caller := renderSpecCheck(t, SpecCheckParams{})
	for k := range caller.Jobs["check"].With {
		if _, ok := in[k]; !ok {
			t.Errorf("호출 파일이 넘기는 %q 를 spec-check.yml 이 선언하지 않음", k)
		}
	}
	if w.Concurrency.Group != "" {
		t.Error("검사는 직렬화하지 않는다(PR마다 독립)")
	}
	if w.Permissions["contents"] != "read" {
		t.Errorf("권한: %v", w.Permissions)
	}
	j := w.Jobs["check"]
	if j.TimeoutMinutes <= 0 || j.TimeoutMinutes > 30 {
		t.Errorf("검사는 짧은 타임아웃: %d", j.TimeoutMinutes)
	}
	if j.Env["BASE_REF"] != "${{ inputs.base-ref }}" {
		t.Errorf("입력은 환경변수로: %v", j.Env)
	}
	steps := j.Steps
	spec := steps[indexOf(steps, "스펙 저장소 체크아웃")]
	// merge-base 를 구하려면 전체 이력이 필요하다.
	if spec.With["fetch-depth"] != "0" || spec.With["path"] != "spec" {
		t.Errorf("스펙 체크아웃: %v", spec.With)
	}
	tool := steps[indexOf(steps, "도구 체크아웃")]
	if tool.With["token"] != "${{ secrets.UROBOROS_TOKEN }}" || tool.With["repository"] != "${{ inputs.tool-repo }}" || tool.With["ref"] != "${{ inputs.tool-ref }}" {
		t.Errorf("도구 체크아웃: %v", tool.With)
	}
	if !(indexOf(steps, "스펙 저장소 체크아웃") < indexOf(steps, "graph 빌드") && indexOf(steps, "graph 빌드") < indexOf(steps, "스펙 PR 검사")) {
		t.Error("빌드 후에 검사해야 함")
	}
	run := steps[indexOf(steps, "스펙 PR 검사")].Run
	if !strings.Contains(run, `./graph check spec-pr -root spec -base "origin/$BASE_REF" -head HEAD`) {
		t.Errorf("검사 명령: %s", run)
	}
	for _, s := range steps {
		if strings.Contains(s.Run, "${{ inputs.") || strings.Contains(s.Run, "${{inputs.") {
			t.Errorf("%s: run 에 입력을 직접 보간하지 말고 환경변수로 받는다", s.Name)
		}
	}
	// AI 인증은 필요 없다(결정론적 검사).
	for _, forbid := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "claude-code"} {
		if strings.Contains(text, forbid) {
			t.Errorf("결정론적 검사에 AI 인증·설치가 들어 있음: %s", forbid)
		}
	}
}

func TestSpecCheckScriptsBehaveInBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 없음")
	}
	_, w := loadSpecCheck(t)
	steps := w.Jobs["check"].Steps
	dir := t.TempDir()
	sum := filepath.Join(dir, "summary")

	// 필수 값 확인 단계: 있으면 통과, 없으면 실패
	guard := steps[indexOf(steps, "필수 시크릿 확인")].Run
	for tok, ok := range map[string]bool{"x": true, "": false} {
		cmd := exec.Command(bash, "-c", guard)
		cmd.Env = []string{"TOKEN=" + tok, "PATH=" + os.Getenv("PATH")}
		if err := cmd.Run(); (err == nil) != ok {
			t.Errorf("TOKEN=%q: err=%v", tok, err)
		}
	}

	// 검사 단계: 가짜 graph 의 종료 코드와 출력이 그대로 전달돼야 한다(tee 뒤에서도 실패가 보존된다).
	script := steps[indexOf(steps, "스펙 PR 검사")].Run
	for code, wantFail := range map[string]bool{"0": false, "1": true} {
		os.WriteFile(sum, nil, 0o644)
		os.WriteFile(filepath.Join(dir, "graph"), []byte("#!/bin/bash\necho \"ARGS: $*\"\nexit "+code+"\n"), 0o755)
		cmd := exec.Command(bash, "-c", script)
		cmd.Dir = dir
		cmd.Env = []string{"BASE_REF=main", "GITHUB_STEP_SUMMARY=" + sum, "PATH=" + os.Getenv("PATH")}
		err := cmd.Run()
		if (err != nil) != wantFail {
			t.Errorf("graph exit %s: 단계 결과 err=%v", code, err)
		}
		got, _ := os.ReadFile(sum)
		if !strings.Contains(string(got), "check spec-pr -root spec -base origin/main -head HEAD") {
			t.Errorf("graph exit %s: 요약에 호출 인자가 있어야 함: %q", code, got)
		}
	}
	// 모든 단계가 bash 문법으로 유효
	for i, s := range steps {
		if s.Run == "" {
			continue
		}
		p := filepath.Join(dir, "s.sh")
		body := strings.ReplaceAll(strings.ReplaceAll(s.Run, "${{", "$(( "), "}}", " ))")
		os.WriteFile(p, []byte(body), 0o644)
		if out, err := exec.Command(bash, "-n", p).CombinedOutput(); err != nil {
			t.Errorf("단계 %d(%s) bash 문법 오류: %v\n%s", i, s.Name, err, out)
		}
	}
}
