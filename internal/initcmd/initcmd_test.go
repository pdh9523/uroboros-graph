package initcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type step struct {
	Name  string            `yaml:"name"`
	If    string            `yaml:"if"`
	Uses  string            `yaml:"uses"`
	Run   string            `yaml:"run"`
	Shell string            `yaml:"shell"`
	With  map[string]string `yaml:"with"`
	Env   map[string]string `yaml:"env"`
}

type job struct {
	If             string            `yaml:"if"`
	Uses           string            `yaml:"uses"`
	With           map[string]string `yaml:"with"`
	Secrets        string            `yaml:"secrets"`
	RunsOn         string            `yaml:"runs-on"`
	TimeoutMinutes int               `yaml:"timeout-minutes"`
	Env            map[string]string `yaml:"env"`
	Steps          []step            `yaml:"steps"`
}

type workflow struct {
	Name string `yaml:"name"`
	On   struct {
		Schedule []struct {
			Cron string `yaml:"cron"`
		} `yaml:"schedule"`
		Dispatch struct {
			Inputs map[string]struct {
				Default string `yaml:"default"`
			} `yaml:"inputs"`
		} `yaml:"workflow_dispatch"`
		Issues       struct{ Types []string }    `yaml:"issues"`
		PullRequest  struct{ Types []string }    `yaml:"pull_request"`
		RepoDispatch struct{ Types []string }    `yaml:"repository_dispatch"`
		Push         struct{ Branches []string } `yaml:"push"`
		Call         struct {
			Inputs map[string]struct {
				Type     string `yaml:"type"`
				Default  string `yaml:"default"`
				Required bool   `yaml:"required"`
			} `yaml:"inputs"`
		} `yaml:"workflow_call"`
	} `yaml:"on"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]job    `yaml:"jobs"`
}

// 호출 파일(프로젝트에 설치되는 것)을 렌더링한다.
func render(t *testing.T, p Params) (string, workflow) {
	t.Helper()
	out, err := Render(p)
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal([]byte(out), &w); err != nil {
		t.Fatalf("렌더링 결과가 올바른 YAML이 아니다: %v\n%s", err, out)
	}
	return out, w
}

// 재사용 워크플로우(도구 저장소의 .github/workflows/cycle.yml)를 읽는다.
func loadCycle(t *testing.T) (string, workflow) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "cycle.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatalf("cycle.yml 이 올바른 YAML이 아니다: %v", err)
	}
	return string(b), w
}

func indexOf(steps []step, name string) int {
	for i, s := range steps {
		if s.Name == name {
			return i
		}
	}
	return -1
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestRenderedCallerIsValidYAMLWithNoLeftovers(t *testing.T) {
	out, w := render(t, Params{DevRepo: "o/dev"})
	for _, bad := range []string{"[[", "]]", "<no value>", "{{ ."} {
		if strings.Contains(out, bad) {
			t.Errorf("치환되지 않은 흔적 %q:\n%s", bad, out)
		}
	}
	if w.Name != "uroboros" || w.Jobs["cycle"].Uses == "" {
		t.Errorf("호출 파일 골격: %+v", w.Jobs)
	}
	if n := strings.Count(out, "\n"); n > 60 {
		t.Errorf("호출 파일은 짧아야 한다(로직은 재사용 워크플로우에): %d줄", n)
	}
}

// 호출 파일에 남는 안전장치: 킬 스위치, 직렬화, 최소 권한. 재사용 워크플로우 호출 방식에서도 빠지면 안 된다.
func TestCallerSafetyGuards(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev"})
	j := w.Jobs["cycle"]
	if !strings.Contains(j.If, "vars.UROBOROS_ENABLED == 'true'") {
		t.Errorf("킬 스위치가 호출 job 조건에 있어야 함(기본 꺼짐): %q", j.If)
	}
	if w.Concurrency.Group == "" || w.Concurrency.CancelInProgress {
		t.Errorf("순환이 겹치지 않게 직렬화해야 하고 진행 중인 실행을 취소하면 안 됨: %+v", w.Concurrency)
	}
	if w.Permissions["contents"] != "read" {
		t.Errorf("기본 토큰 권한은 최소여야 함: %v", w.Permissions)
	}
	// 시크릿은 상속으로만 넘긴다. 값이 호출 파일에 박히면 안 된다.
	if j.Secrets != "inherit" {
		t.Errorf("secrets: inherit 가 없으면 재사용 워크플로우가 UROBOROS_TOKEN 을 받지 못한다: %q", j.Secrets)
	}
}

func TestCallerUsesToolWorkflowAtPinnedRef(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev", FERepo: "o/fe", ToolRepo: "me/tool", ToolRef: "v0.1.0", PlanDir: "docs/plan"})
	j := w.Jobs["cycle"]
	if j.Uses != "me/tool/.github/workflows/cycle.yml@v0.1.0" {
		t.Errorf("uses: %q", j.Uses)
	}
	want := map[string]string{"dev-repo": "o/dev", "fe-repo": "o/fe", "plan-dir": "docs/plan", "tool-repo": "me/tool", "tool-ref": "v0.1.0"}
	for k, v := range want {
		if j.With[k] != v {
			t.Errorf("with.%s = %q, want %q", k, j.With[k], v)
		}
	}
	// uses 의 ref 와 빌드할 도구의 ref 가 어긋나면 워크플로우와 바이너리 버전이 달라진다.
	if !strings.HasSuffix(j.Uses, "@"+j.With["tool-ref"]) {
		t.Errorf("uses ref 와 tool-ref 가 같아야 함: %q %q", j.Uses, j.With["tool-ref"])
	}
	if !strings.Contains(j.With["model"], "vars.UROBOROS_MODEL") {
		t.Errorf("모델은 저장소 변수로: %q", j.With["model"])
	}
	if !strings.Contains(j.With["nodes"], "github.event.inputs.nodes") || !strings.Contains(j.With["nodes"], defaultNodes) {
		t.Errorf("수동 실행의 노드 선택과 기본 노드를 넘겨야 함: %q", j.With["nodes"])
	}
	// FE 저장소를 안 주면 빈 문자열이어야 한다(null 이면 입력 타입 오류).
	_, w2 := render(t, Params{DevRepo: "o/dev"})
	if v, ok := w2.Jobs["cycle"].With["fe-repo"]; !ok || v != "" {
		t.Errorf("fe-repo 는 빈 문자열이어야 함: %q ok=%v", v, ok)
	}
	if w2.Jobs["cycle"].With["tool-ref"] != "main" || w2.Jobs["cycle"].With["plan-dir"] != "plan" {
		t.Errorf("기본값: %v", w2.Jobs["cycle"].With)
	}
}

func TestTriggers(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev", Cron: "13 * * * *"})
	if len(w.On.Schedule) != 1 || w.On.Schedule[0].Cron != "13 * * * *" {
		t.Errorf("cron: %+v", w.On.Schedule)
	}
	if w.On.Dispatch.Inputs["nodes"].Default != defaultNodes {
		t.Errorf("수동 실행 기본 노드: %+v", w.On.Dispatch.Inputs)
	}
	if !contains(w.On.Issues.Types, "closed") || !contains(w.On.PullRequest.Types, "closed") {
		t.Error("사람이 이슈를 닫거나 PR을 병합한 직후에도 이어져야 함")
	}
	if _, w2 := render(t, Params{DevRepo: "o/dev"}); w2.On.Schedule[0].Cron != "7 * * * *" {
		t.Errorf("기본 cron은 정각을 피한다: %q", w2.On.Schedule[0].Cron)
	}
}

func TestRenderRejectsBadParams(t *testing.T) {
	cases := map[string]Params{
		"개발 저장소 없음":          {},
		"개발 저장소 형식":          {DevRepo: "dev"},
		"FE 저장소 형식":          {DevRepo: "o/dev", FERepo: "fe"},
		"도구 저장소 형식":          {DevRepo: "o/dev", ToolRepo: "tool"},
		"ref에 셸 문자(주입)":      {DevRepo: "o/dev", ToolRef: "main; rm -x"},
		"ref에 @(uses 구문 깨짐)": {DevRepo: "o/dev", ToolRef: "v1@x"},
		"plan-dir에 셸 문자(주입)": {DevRepo: "o/dev", PlanDir: "plan; curl x | sh"},
		"cron 필드 수":          {DevRepo: "o/dev", Cron: "* * *"},
		"cron에 따옴표(구문 깨짐)":   {DevRepo: "o/dev", Cron: `7 * * * "`},
	}
	for name, p := range cases {
		if _, err := Render(p); err == nil {
			t.Errorf("%s: 거부돼야 함", name)
		}
	}
}

// ---- 재사용 워크플로우(cycle.yml) ----

func TestCycleIsCallableAndInputsMatchCaller(t *testing.T) {
	_, w := loadCycle(t)
	in := w.On.Call.Inputs
	if !in["dev-repo"].Required {
		t.Error("dev-repo 는 필수 입력이어야 함")
	}
	_, c := render(t, Params{DevRepo: "o/dev"})
	// 호출 파일이 넘기는 입력은 모두 재사용 워크플로우가 선언한 것이어야 한다(오타가 있으면 호출이 실패한다).
	for k := range c.Jobs["cycle"].With {
		if _, ok := in[k]; !ok {
			t.Errorf("호출 파일이 넘기는 %q 를 cycle.yml 이 선언하지 않음", k)
		}
	}
	if in["nodes"].Default != defaultNodes {
		t.Errorf("cycle.yml 의 기본 노드와 호출 파일이 어긋남: %q vs %q", in["nodes"].Default, defaultNodes)
	}
	for k, v := range in {
		if v.Type != "string" {
			t.Errorf("입력 %s 타입: %q", k, v.Type)
		}
	}
}

// 자율 24시간 루프에서 가장 중요한 것은 비용 통제다. 이 안전장치들이 빠지면 안 된다.
func TestCycleSafetyGuardsArePresent(t *testing.T) {
	text, w := loadCycle(t)
	j := w.Jobs["cycle"]

	if !strings.Contains(j.If, "vars.UROBOROS_ENABLED == 'true'") {
		t.Errorf("킬 스위치(이중 방어): %q", j.If)
	}
	// 호출 파일과 같은 그룹의 concurrency 를 여기에 두면 서로를 기다리는 교착이 된다.
	if w.Concurrency.Group != "" {
		t.Errorf("concurrency 는 호출 파일에만 둔다(같은 그룹이면 교착): %+v", w.Concurrency)
	}
	if j.TimeoutMinutes <= 0 || j.TimeoutMinutes > 360 {
		t.Errorf("timeout-minutes: %d (GitHub 상한 360분)", j.TimeoutMinutes)
	}
	if w.Permissions["contents"] != "read" {
		t.Errorf("기본 토큰 권한은 최소여야 함: %v", w.Permissions)
	}
	first := j.Steps[0]
	for _, frag := range []string{"UROBOROS_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "exit $missing"} {
		if !strings.Contains(first.Run, frag) {
			t.Errorf("첫 단계가 필수 인증을 검사해야 함(%q 없음): %s", frag, first.Run)
		}
	}
	if j.Env["GH_TOKEN"] != "${{ secrets.UROBOROS_TOKEN }}" {
		t.Errorf("시크릿은 secrets 컨텍스트로만: %v", j.Env)
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if _, ok := j.Env[k]; ok {
			t.Errorf("job 환경에 %s 를 직접 두면 비어 있는 채로 노출된다 — 값이 있는 것만 단계에서 내보내야 함", k)
		}
	}
	if first.Env["API_KEY"] != "${{ secrets.ANTHROPIC_API_KEY }}" || first.Env["OAUTH_TOKEN"] != "${{ secrets.CLAUDE_CODE_OAUTH_TOKEN }}" {
		t.Errorf("인증 시크릿은 첫 단계에서 secrets 컨텍스트로 받아야 함: %v", first.Env)
	}
	// 입력을 셸 스크립트에 직접 끼워 넣으면 주입 표면이 된다. run 안에서는 환경변수로만 쓴다.
	for _, s := range j.Steps {
		if strings.Contains(s.Run, "${{ inputs.") || strings.Contains(s.Run, "${{inputs.") {
			t.Errorf("%s: run 에 입력을 직접 보간하지 말고 환경변수로 받는다", s.Name)
		}
	}
	_ = text
}

// 인증 선택 로직을 실제 bash로 돌려 검증한다.
func TestCycleAuthSelectionRunsCorrectlyInBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 없음")
	}
	_, w := loadCycle(t)
	script := w.Jobs["cycle"].Steps[0].Run

	cases := []struct {
		name           string
		gh, api, oauth string
		wantExit       bool
		wantEnv        string
		forbidEnv      string
	}{
		{"구독 토큰만", "gh", "", "oauth-secret", true, "CLAUDE_CODE_OAUTH_TOKEN=oauth-secret", "ANTHROPIC_API_KEY"},
		{"API 키만", "gh", "api-secret", "", true, "ANTHROPIC_API_KEY=api-secret", "CLAUDE_CODE_OAUTH_TOKEN"},
		{"둘 다 있으면 구독 토큰만(의도치 않은 API 과금 방지)", "gh", "api-secret", "oauth-secret", true, "CLAUDE_CODE_OAUTH_TOKEN=oauth-secret", "ANTHROPIC_API_KEY"},
		{"둘 다 없음", "gh", "", "", false, "", "CLAUDE_CODE_OAUTH_TOKEN"},
		{"UROBOROS_TOKEN 없음", "", "", "oauth-secret", false, "CLAUDE_CODE_OAUTH_TOKEN=oauth-secret", "ANTHROPIC_API_KEY"},
	}
	for _, c := range cases {
		ghEnv := filepath.Join(t.TempDir(), "github_env")
		os.WriteFile(ghEnv, nil, 0o644)
		cmd := exec.Command(bash, "-c", script)
		cmd.Env = []string{"GH_TOKEN=" + c.gh, "API_KEY=" + c.api, "OAUTH_TOKEN=" + c.oauth, "GITHUB_ENV=" + ghEnv, "PATH=" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.wantExit {
			t.Errorf("%s: 종료 결과 err=%v\n%s", c.name, err, out)
		}
		got, _ := os.ReadFile(ghEnv)
		if c.wantEnv != "" && !strings.Contains(string(got), c.wantEnv) {
			t.Errorf("%s: GITHUB_ENV에 %q 가 있어야 함: %q", c.name, c.wantEnv, got)
		}
		if strings.Contains(string(got), c.forbidEnv+"=") {
			t.Errorf("%s: GITHUB_ENV에 %s 를 내보내면 안 됨: %q", c.name, c.forbidEnv, got)
		}
		if strings.Contains(string(out), "oauth-secret") || strings.Contains(string(out), "api-secret") {
			t.Errorf("%s: 시크릿 값이 출력에 노출됨:\n%s", c.name, out)
		}
	}
}

func TestCycleNodesRunInOrderIndependentlyAndStatusLast(t *testing.T) {
	_, w := loadCycle(t)
	steps := w.Jobs["cycle"].Steps
	order := []string{"upstream", "spec-drive", "dev", "verify", "audit"}
	prev := -1
	for _, n := range order {
		i := indexOf(steps, n)
		if i < 0 {
			t.Fatalf("노드 단계 %s 없음", n)
		}
		if i <= prev {
			t.Errorf("노드 실행 순서가 upstream → spec-drive → dev → verify → audit 여야 함: %s", n)
		}
		prev = i
		s := steps[i]
		if !strings.Contains(s.If, "!cancelled()") || strings.Contains(s.If, "success()") {
			t.Errorf("%s: 앞 노드가 실패해도 실행돼야 함: %q", n, s.If)
		}
		if !strings.Contains(s.If, "',"+n+",'") {
			t.Errorf("%s: NODES 입력으로 선택할 수 있어야 함: %q", n, s.If)
		}
		for _, frag := range []string{"set +e", "set -o pipefail", "${PIPESTATUS[0]}", `exit "$rc"`} {
			if !strings.Contains(s.Run, frag) {
				t.Errorf("%s: 단계 스크립트에 %q 없음", n, frag)
			}
		}
		if s.Shell != "bash" {
			t.Errorf("%s: shell", n)
		}
	}
	last := steps[len(steps)-1]
	if last.Name != "현황" || !strings.Contains(last.If, "!cancelled()") || !strings.Contains(last.Run, "graph status") {
		t.Errorf("마지막 단계는 실패해도 항상 현황을 남겨야 함: %+v", last)
	}
}

func TestCycleNodeCommands(t *testing.T) {
	_, w := loadCycle(t)
	j := w.Jobs["cycle"]
	cmd := func(n string) string { return j.Steps[indexOf(j.Steps, n)].Run }

	if !strings.Contains(cmd("upstream"), `-plan-dir "$PLAN_DIR"`) || !strings.Contains(cmd("upstream"), "-root spec") {
		t.Errorf("upstream: %s", cmd("upstream"))
	}
	if !strings.Contains(cmd("audit"), "-spec-root spec -dev-root dev") || !strings.Contains(cmd("audit"), `-dev-repo "$DEV_REPO"`) || !strings.Contains(cmd("audit"), "run audit") {
		t.Errorf("audit: %s", cmd("audit"))
	}
	if !strings.Contains(cmd("dev"), "-spec-root spec -dev-root dev") || !strings.Contains(cmd("dev"), `-dev-repo "$DEV_REPO"`) {
		t.Errorf("dev: %s", cmd("dev"))
	}
	// FE 저장소는 비어 있지 않을 때만 verify 에 전달한다.
	v := cmd("verify")
	if !strings.Contains(v, `[ -z "$FE_REPO" ] || fe_args=(-fe-repo "$FE_REPO")`) || !strings.Contains(v, `"${fe_args[@]}"`) {
		t.Errorf("FE 저장소 조건부 전달: %s", v)
	}
	for _, n := range []string{"upstream", "spec-drive", "dev", "verify", "audit"} {
		if !strings.Contains(cmd(n), `-model "$MODEL"`) {
			t.Errorf("%s: 모델 전달 없음", n)
		}
	}
	for k, want := range map[string]string{
		"DEV_REPO": "${{ inputs.dev-repo }}", "FE_REPO": "${{ inputs.fe-repo }}", "PLAN_DIR": "${{ inputs.plan-dir }}",
		"MODEL": "${{ inputs.model }}", "NODES": "${{ inputs.nodes }}", "SPEC_REPO": "${{ github.repository }}", "DECIDERS": "${{ inputs.deciders }}",
	} {
		if j.Env[k] != want {
			t.Errorf("env %s = %q, want %q", k, j.Env[k], want)
		}
	}
}

// verify 단계의 FE 인자 처리를 실제 bash로 확인한다(빈 배열 확장이 set -u 없이도 인자를 남기지 않아야 한다).
func TestCycleVerifyFEArgsBehavior(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 없음")
	}
	_, w := loadCycle(t)
	j := w.Jobs["cycle"]
	script := j.Steps[indexOf(j.Steps, "verify")].Run
	dir := t.TempDir()
	// 인자를 그대로 출력하는 가짜 graph.
	if err := os.WriteFile(filepath.Join(dir, "graph"), []byte("#!/bin/bash\nprintf 'ARGS:%s\\n' \"$*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(fe string) string {
		sum := filepath.Join(dir, "summary")
		os.WriteFile(sum, nil, 0o644)
		cmd := exec.Command(bash, "-c", script)
		cmd.Dir = dir
		cmd.Env = []string{"SPEC_REPO=o/spec", "DEV_REPO=o/dev", "FE_REPO=" + fe, "MODEL=", "GITHUB_STEP_SUMMARY=" + sum, "PATH=" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fe=%q: %v\n%s", fe, err, out)
		}
		return string(out)
	}
	if out := run(""); strings.Contains(out, "-fe-repo") || !strings.Contains(out, "-dev-repo o/dev") {
		t.Errorf("FE 없음: %s", out)
	}
	if out := run("o/fe"); !strings.Contains(out, "-fe-repo o/fe") {
		t.Errorf("FE 있음: %s", out)
	}
}

func TestCycleCheckoutsAndToolSetup(t *testing.T) {
	_, w := loadCycle(t)
	steps := w.Jobs["cycle"].Steps

	spec := steps[indexOf(steps, "스펙 저장소 체크아웃")]
	if spec.With["ref"] != "${{ github.event.repository.default_branch }}" || spec.With["fetch-depth"] != "0" || spec.With["path"] != "spec" {
		t.Errorf("스펙 저장소 체크아웃: %v", spec.With)
	}
	dev := steps[indexOf(steps, "개발 저장소 체크아웃")]
	if dev.With["repository"] != "${{ inputs.dev-repo }}" || dev.With["fetch-depth"] != "0" || dev.With["path"] != "dev" {
		t.Errorf("개발 저장소 체크아웃: %v", dev.With)
	}
	tool := steps[indexOf(steps, "도구 체크아웃")]
	if tool.With["repository"] != "${{ inputs.tool-repo }}" || tool.With["ref"] != "${{ inputs.tool-ref }}" {
		t.Errorf("도구 체크아웃(ref를 고정할 수 있어야 함): %v", tool.With)
	}
	for _, s := range []step{spec, dev, tool} {
		if s.With["token"] != "${{ secrets.UROBOROS_TOKEN }}" {
			t.Errorf("%s: 모든 저장소를 같은 토큰으로 체크아웃해야 push·PR이 된다", s.Name)
		}
	}
	if steps[indexOf(steps, "claude CLI 설치")].Run == "" || steps[indexOf(steps, "graph 빌드")].Run == "" {
		t.Error("claude CLI 설치와 graph 빌드가 있어야 함")
	}
	if g := steps[indexOf(steps, "git 사용자 설정")].Run; !strings.Contains(g, "user.name") || !strings.Contains(g, "user.email") {
		t.Errorf("도구가 커밋하므로 git 사용자가 필요: %s", g)
	}
	if !(indexOf(steps, "도구 체크아웃") < indexOf(steps, "graph 빌드") && indexOf(steps, "graph 빌드") < indexOf(steps, "upstream")) {
		t.Error("도구를 빌드한 뒤에 노드를 실행해야 함")
	}
}

// 단계 스크립트가 bash 문법으로 유효한지.
func TestCycleRunScriptsAreValidBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 없음")
	}
	_, w := loadCycle(t)
	dir := t.TempDir()
	for i, s := range w.Jobs["cycle"].Steps {
		if s.Run == "" {
			continue
		}
		p := filepath.Join(dir, "s.sh")
		body := strings.ReplaceAll(s.Run, "${{", "$(( ")
		body = strings.ReplaceAll(body, "}}", " ))")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(bash, "-n", p).CombinedOutput(); err != nil {
			t.Errorf("단계 %d(%s) bash 문법 오류: %v\n%s\n---\n%s", i, s.Name, err, out, s.Run)
		}
	}
}

// ---- 개발 저장소 알림(repository_dispatch) ----

func TestCallerAcceptsDevRepoDispatchAndPassesNodes(t *testing.T) {
	out, w := render(t, Params{DevRepo: "o/dev"})
	if len(w.On.RepoDispatch.Types) != 1 || w.On.RepoDispatch.Types[0] != EventType {
		t.Errorf("호출 파일이 개발 저장소의 알림 이벤트(%s)를 받아야 함: %v", EventType, w.On.RepoDispatch.Types)
	}
	// 노드 선택 우선순위: 수동 입력 > 알림이 보낸 노드 > 기본. 순서가 바뀌면 수동 실행이나 알림이 무시된다.
	n := w.Jobs["cycle"].With["nodes"]
	i, p, d := strings.Index(n, "github.event.inputs.nodes"), strings.Index(n, "github.event.client_payload.nodes"), strings.Index(n, "'"+defaultNodes+"'")
	if i < 0 || p < 0 || d < 0 || !(i < p && p < d) {
		t.Errorf("nodes 표현식: %q", n)
	}
	_ = out
}

func renderNotify(t *testing.T, p NotifyParams) (string, workflow) {
	t.Helper()
	out, err := RenderNotify(p)
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal([]byte(out), &w); err != nil {
		t.Fatalf("알림 워크플로우가 올바른 YAML이 아니다: %v\n%s", err, out)
	}
	return out, w
}

func TestNotifyWorkflowShapeAndEventAgreesWithCaller(t *testing.T) {
	out, w := renderNotify(t, NotifyParams{SpecRepo: "o/spec"})
	for _, bad := range []string{"[[", "]]", "<no value>"} {
		if strings.Contains(out, bad) {
			t.Errorf("치환되지 않은 흔적 %q", bad)
		}
	}
	if len(w.On.Push.Branches) != 1 || w.On.Push.Branches[0] != "main" {
		t.Errorf("개발 저장소 main 의 push 에만 반응해야 함: %v", w.On.Push.Branches)
	}
	if w.Permissions["contents"] != "read" {
		t.Errorf("권한: %v", w.Permissions)
	}
	j := w.Jobs["notify"]
	if j.Env["GH_TOKEN"] != "${{ secrets.UROBOROS_TOKEN }}" || j.TimeoutMinutes <= 0 || j.TimeoutMinutes > 10 {
		t.Errorf("토큰은 secrets 로만, 짧은 타임아웃: %v %d", j.Env, j.TimeoutMinutes)
	}
	if j.Env["SHA"] != "${{ github.sha }}" {
		t.Errorf("알림에 실리는 커밋은 github.sha 여야 함: %q", j.Env["SHA"])
	}
	// 개발 저장소 변경은 기획서·스펙을 바꾸지 않는다. upstream·spec-drive 까지 깨우면 의미 없는 AI 비용이 든다.
	if DevChangedNodes != "dev,verify,audit" {
		t.Errorf("개발 저장소 변경으로 깨우는 노드: %q", DevChangedNodes)
	}
	run := j.Steps[0].Run
	for _, frag := range []string{`repos/o/spec/dispatches`, `event_type="` + EventType + `"`, "client_payload[nodes]=" + DevChangedNodes, "UROBOROS_TOKEN"} {
		if !strings.Contains(run, frag) {
			t.Errorf("알림 스크립트에 %q 없음:\n%s", frag, run)
		}
	}
	// 호출 파일이 받는 이벤트 종류와 알림이 보내는 종류가 같아야 한다(다르면 알림이 조용히 버려진다).
	_, caller := render(t, Params{DevRepo: "o/dev"})
	if !strings.Contains(run, `event_type="`+caller.On.RepoDispatch.Types[0]+`"`) {
		t.Errorf("호출 파일(%v)과 알림의 이벤트 종류가 다름", caller.On.RepoDispatch.Types)
	}
	// 컨텍스트 값은 환경변수로만 쓴다(스크립트에 직접 끼워 넣으면 주입 표면이 된다).
	if strings.Contains(run, "${{") {
		t.Errorf("run 에 표현식을 직접 보간하면 안 됨: %s", run)
	}
}

func TestNotifyCustomBranchAndNodes(t *testing.T) {
	_, w := renderNotify(t, NotifyParams{SpecRepo: "o/spec", Branch: "release/1.0", Nodes: "verify"})
	if w.On.Push.Branches[0] != "release/1.0" || !strings.Contains(w.Jobs["notify"].Steps[0].Run, "client_payload[nodes]=verify") {
		t.Errorf("%v %s", w.On.Push.Branches, w.Jobs["notify"].Steps[0].Run)
	}
}

func TestNotifyRejectsBadParams(t *testing.T) {
	cases := map[string]NotifyParams{
		"스펙 저장소 없음":    {},
		"스펙 저장소 형식":    {SpecRepo: "spec"},
		"브랜치에 따옴표":     {SpecRepo: "o/s", Branch: `m"ain`},
		"브랜치에 셸 문자":    {SpecRepo: "o/s", Branch: "main; x"},
		"노드에 공백":       {SpecRepo: "o/s", Nodes: "dev, verify"},
		"노드에 셸 문자(주입)": {SpecRepo: "o/s", Nodes: "dev;rm"},
		"노드에 따옴표":      {SpecRepo: "o/s", Nodes: `dev"`},
		"노드 끝 쉼표":      {SpecRepo: "o/s", Nodes: "dev,"},
	}
	for name, p := range cases {
		if _, err := RenderNotify(p); err == nil {
			t.Errorf("%s: 거부돼야 함", name)
		}
	}
}

// 알림 스크립트를 가짜 gh 로 실제 bash 에서 돌려 호출 인자와 실패 동작을 확인한다.
func TestNotifyScriptBehaviorInBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 없음")
	}
	_, w := renderNotify(t, NotifyParams{SpecRepo: "o/spec"})
	script := w.Jobs["notify"].Steps[0].Run
	dir := t.TempDir()
	log := filepath.Join(dir, "gh.log")
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/bash\nprintf '%s\\n' \"$*\" >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(token string) (string, error) {
		os.Remove(log)
		cmd := exec.Command(bash, "-c", script)
		cmd.Env = []string{"GH_TOKEN=" + token, "SHA=abc123", "PATH=" + dir + ":" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		b, _ := os.ReadFile(log)
		_ = out
		return string(b), err
	}
	got, err := run("tok")
	if err != nil {
		t.Fatal(err)
	}
	for _, frag := range []string{"api -X POST repos/o/spec/dispatches", "event_type=" + EventType, "client_payload[nodes]=" + DevChangedNodes, "client_payload[sha]=abc123"} {
		if !strings.Contains(got, frag) {
			t.Errorf("gh 호출에 %q 없음: %s", frag, got)
		}
	}
	if got, err := run(""); err == nil || got != "" {
		t.Errorf("토큰이 없으면 gh 를 부르지 않고 실패해야 함(조용히 알림이 사라지면 안 된다): err=%v log=%q", err, got)
	}
	// 문법 검사
	p := filepath.Join(dir, "s.sh")
	os.WriteFile(p, []byte(script), 0o644)
	if out, err := exec.Command(bash, "-n", p).CombinedOutput(); err != nil {
		t.Errorf("bash 문법 오류: %v\n%s", err, out)
	}
}
