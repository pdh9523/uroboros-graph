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
		Issues      struct{ Types []string } `yaml:"issues"`
		PullRequest struct{ Types []string } `yaml:"pull_request"`
	} `yaml:"on"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]struct {
		If             string            `yaml:"if"`
		RunsOn         string            `yaml:"runs-on"`
		TimeoutMinutes int               `yaml:"timeout-minutes"`
		Env            map[string]string `yaml:"env"`
		Steps          []step            `yaml:"steps"`
	} `yaml:"jobs"`
}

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

func indexOf(steps []step, name string) int {
	for i, s := range steps {
		if s.Name == name {
			return i
		}
	}
	return -1
}

func TestRenderedWorkflowIsValidYAMLWithNoLeftovers(t *testing.T) {
	out, w := render(t, Params{DevRepo: "o/dev"})
	for _, bad := range []string{"[[", "]]", "<no value>", "{{ ."} {
		if strings.Contains(out, bad) {
			t.Errorf("치환되지 않은 흔적 %q:\n%s", bad, out)
		}
	}
	if w.Name != "uroboros" || w.Jobs["cycle"].RunsOn == "" || len(w.Jobs["cycle"].Steps) < 10 {
		t.Errorf("워크플로우 골격: %+v", w.Name)
	}
}

// 자율 24시간 루프에서 가장 중요한 것은 비용 통제다. 이 안전장치들이 템플릿에서 빠지면 안 된다.
func TestSafetyGuardsArePresent(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev"})
	job := w.Jobs["cycle"]

	if !strings.Contains(job.If, "vars.UROBOROS_ENABLED == 'true'") {
		t.Errorf("킬 스위치가 job 조건에 있어야 함(기본 꺼짐): %q", job.If)
	}
	if w.Concurrency.Group == "" || w.Concurrency.CancelInProgress {
		t.Errorf("순환이 겹치지 않게 직렬화해야 하고 진행 중인 실행을 취소하면 안 됨(상태·브랜치가 반쯤 바뀐 채 끊긴다): %+v", w.Concurrency)
	}
	if job.TimeoutMinutes <= 0 || job.TimeoutMinutes > 360 {
		t.Errorf("timeout-minutes: %d (GitHub 상한 360분)", job.TimeoutMinutes)
	}
	if w.Permissions["contents"] != "read" {
		t.Errorf("기본 토큰 권한은 최소여야 함: %v", w.Permissions)
	}
	// 시크릿이 없으면 AI 세션에 들어가기 전에 명확히 실패한다. claude 인증은 구독 토큰 또는 API 키 중 하나면 된다.
	first := job.Steps[0]
	for _, frag := range []string{"UROBOROS_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "exit $missing"} {
		if !strings.Contains(first.Run, frag) {
			t.Errorf("첫 단계가 필수 인증을 검사해야 함(%q 없음): %s", frag, first.Run)
		}
	}
	// 시크릿 값이 코드에 박혀 있으면 안 되고, job 환경에는 빈 값일 수 있는 인증 변수를 두지 않는다(CLI가 빈 값을 인증으로 오인할 수 있다).
	if job.Env["GH_TOKEN"] != "${{ secrets.UROBOROS_TOKEN }}" {
		t.Errorf("시크릿은 secrets 컨텍스트로만: %v", job.Env)
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if _, ok := job.Env[k]; ok {
			t.Errorf("job 환경에 %s 를 직접 두면 비어 있는 채로 노출된다 — 값이 있는 것만 단계에서 내보내야 함", k)
		}
	}
	if first.Env["API_KEY"] != "${{ secrets.ANTHROPIC_API_KEY }}" || first.Env["OAUTH_TOKEN"] != "${{ secrets.CLAUDE_CODE_OAUTH_TOKEN }}" {
		t.Errorf("인증 시크릿은 첫 단계에서 secrets 컨텍스트로 받아야 함: %v", first.Env)
	}
}

// 인증 선택 로직을 실제 bash로 돌려 검증한다: 구독 토큰 / API 키 / 둘 다 / 둘 다 없음 / UROBOROS_TOKEN 없음.
func TestAuthSelectionRunsCorrectlyInBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 없음")
	}
	_, w := render(t, Params{DevRepo: "o/dev"})
	script := w.Jobs["cycle"].Steps[0].Run

	cases := []struct {
		name           string
		gh, api, oauth string
		wantExit       bool // true = 성공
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
		// 시크릿 값이 로그(출력)에 나오면 안 된다.
		if strings.Contains(string(out), "oauth-secret") || strings.Contains(string(out), "api-secret") {
			t.Errorf("%s: 시크릿 값이 출력에 노출됨:\n%s", c.name, out)
		}
	}
}

func TestTriggers(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev", Cron: "13 * * * *"})
	if len(w.On.Schedule) != 1 || w.On.Schedule[0].Cron != "13 * * * *" {
		t.Errorf("cron: %+v", w.On.Schedule)
	}
	if w.On.Dispatch.Inputs["nodes"].Default != "upstream,spec-drive,dev,verify" {
		t.Errorf("수동 실행 기본 노드: %+v", w.On.Dispatch.Inputs)
	}
	if !contains(w.On.Issues.Types, "closed") || !contains(w.On.PullRequest.Types, "closed") {
		t.Error("사람이 이슈를 닫거나 PR을 병합한 직후에도 이어져야 함")
	}
	if _, w2 := render(t, Params{DevRepo: "o/dev"}); w2.On.Schedule[0].Cron != "7 * * * *" {
		t.Errorf("기본 cron은 정각을 피한다: %q", w2.On.Schedule[0].Cron)
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestNodesRunInOrderIndependentlyAndStatusLast(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev"})
	steps := w.Jobs["cycle"].Steps
	order := []string{"upstream", "spec-drive", "dev", "verify"}
	prev := -1
	for _, n := range order {
		i := indexOf(steps, n)
		if i < 0 {
			t.Fatalf("노드 단계 %s 없음", n)
		}
		if i <= prev {
			t.Errorf("노드 실행 순서가 upstream → spec-drive → dev → verify 여야 함: %s", n)
		}
		prev = i
		s := steps[i]
		// 독립 실행: 앞 단계가 실패해도 이 노드는 돈다(취소된 경우만 멈춘다). 노드 선택도 지원한다.
		if !strings.Contains(s.If, "!cancelled()") || strings.Contains(s.If, "success()") {
			t.Errorf("%s: 앞 노드가 실패해도 실행돼야 함: %q", n, s.If)
		}
		if !strings.Contains(s.If, "',"+n+",'") {
			t.Errorf("%s: NODES 입력으로 선택할 수 있어야 함: %q", n, s.If)
		}
		// 실패 시 요약의 코드 펜스가 열린 채 끊기지 않고, 종료 코드는 보존돼야 한다.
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

func TestNodeCommands(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev", PlanDir: "docs/plan"})
	steps := w.Jobs["cycle"].Steps
	cmd := func(n string) string { return steps[indexOf(steps, n)].Run }

	if !strings.Contains(cmd("upstream"), "-plan-dir docs/plan") || !strings.Contains(cmd("upstream"), "-root spec") {
		t.Errorf("upstream: %s", cmd("upstream"))
	}
	if !strings.Contains(cmd("dev"), "-spec-root spec -dev-root dev") || !strings.Contains(cmd("dev"), `-dev-repo "$DEV_REPO"`) {
		t.Errorf("dev: %s", cmd("dev"))
	}
	// FE 저장소를 주지 않으면 FE 통합 요청 옵션을 넣지 않는다.
	if strings.Contains(cmd("verify"), "-fe-repo") {
		t.Errorf("FE 저장소가 없는데 -fe-repo가 있음: %s", cmd("verify"))
	}
	_, w2 := render(t, Params{DevRepo: "o/dev", FERepo: "o/fe"})
	s2 := w2.Jobs["cycle"].Steps
	if v := s2[indexOf(s2, "verify")].Run; !strings.Contains(v, `-fe-repo "$FE_REPO"`) {
		t.Errorf("FE 저장소를 주면 verify에 전달해야 함: %s", v)
	}
	if w2.Jobs["cycle"].Env["FE_REPO"] != "o/fe" {
		t.Errorf("FE_REPO: %q", w2.Jobs["cycle"].Env["FE_REPO"])
	}
	// 모델은 저장소 변수로 바꿀 수 있고 모든 AI 노드에 전달된다.
	for _, n := range []string{"upstream", "spec-drive", "dev", "verify"} {
		if !strings.Contains(cmd(n), `-model "$MODEL"`) {
			t.Errorf("%s: 모델 전달 없음", n)
		}
	}
}

func TestCheckoutsAndToolSetup(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev", ToolRepo: "me/tool", ToolRef: "v0.1.0"})
	steps := w.Jobs["cycle"].Steps

	spec := steps[indexOf(steps, "스펙 저장소 체크아웃")]
	// 이벤트(PR 병합 등)로 실행돼도 병합 대상 브랜치를 체크아웃해야 한다(노드가 base 브랜치 상태를 요구한다). 전체 이력도 필요하다.
	if spec.With["ref"] != "${{ github.event.repository.default_branch }}" || spec.With["fetch-depth"] != "0" || spec.With["path"] != "spec" {
		t.Errorf("스펙 저장소 체크아웃: %v", spec.With)
	}
	dev := steps[indexOf(steps, "개발 저장소 체크아웃")]
	if dev.With["repository"] != "o/dev" || dev.With["fetch-depth"] != "0" || dev.With["path"] != "dev" {
		t.Errorf("개발 저장소 체크아웃: %v", dev.With)
	}
	tool := steps[indexOf(steps, "도구 체크아웃")]
	if tool.With["repository"] != "me/tool" || tool.With["ref"] != "v0.1.0" {
		t.Errorf("도구 체크아웃(재현성을 위해 ref를 고정할 수 있어야 함): %v", tool.With)
	}
	for _, s := range []step{spec, dev, tool} {
		if s.With["token"] != "${{ secrets.UROBOROS_TOKEN }}" {
			t.Errorf("%s: 두 저장소 모두 같은 토큰으로 체크아웃해야 push·PR이 된다", s.Name)
		}
	}
	if steps[indexOf(steps, "claude CLI 설치")].Run == "" || steps[indexOf(steps, "graph 빌드")].Run == "" {
		t.Error("claude CLI 설치와 graph 빌드가 있어야 함")
	}
	if g := steps[indexOf(steps, "git 사용자 설정")].Run; !strings.Contains(g, "user.name") || !strings.Contains(g, "user.email") {
		t.Errorf("도구가 커밋하므로 git 사용자가 필요: %s", g)
	}
	// 설치 → 체크아웃 후 빌드 순서.
	if !(indexOf(steps, "도구 체크아웃") < indexOf(steps, "graph 빌드") && indexOf(steps, "graph 빌드") < indexOf(steps, "upstream")) {
		t.Error("도구를 빌드한 뒤에 노드를 실행해야 함")
	}
}

func TestRenderRejectsBadParams(t *testing.T) {
	cases := map[string]Params{
		"개발 저장소 없음":          {},
		"개발 저장소 형식":          {DevRepo: "dev"},
		"FE 저장소 형식":          {DevRepo: "o/dev", FERepo: "fe"},
		"도구 저장소 형식":          {DevRepo: "o/dev", ToolRepo: "tool"},
		"ref에 셸 문자(주입)":      {DevRepo: "o/dev", ToolRef: "main; rm -x"},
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

// 렌더링 결과를 실제 도구로 한 번 더 검증한다: 단계 스크립트가 bash 문법으로 유효한지(설치돼 있을 때).
func TestRunScriptsAreValidBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 없음")
	}
	_, w := render(t, Params{DevRepo: "o/dev", FERepo: "o/fe"})
	dir := t.TempDir()
	for i, s := range w.Jobs["cycle"].Steps {
		if s.Run == "" {
			continue
		}
		p := filepath.Join(dir, "s.sh")
		// GitHub 표현식 ${{ }} 은 실행 전에 치환되므로 문법 검사에서는 자리표시값으로 바꾼다.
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
