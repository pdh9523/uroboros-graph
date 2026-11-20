package dev

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/ai"
	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/github"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

// 구현이 끝나 리뷰를 기다리는 PR(#7)이 있는 환경. 검사 실행기와 AI 세션 호출을 센다.
type gateEnv struct {
	*env
	exec     *execx.Fake
	reviewed *int // AI 리뷰(세션) 횟수
}

func newGateEnv(t *testing.T, checks []Check, exit map[string]int) *gateEnv {
	t.Helper()
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s1")
	e.dev.prComments[7] = []string{sessionOK(e.hash("A"))}
	g := &gateEnv{env: e, exec: fakeExec(exit)}
	n := 0
	g.reviewed = &n
	e.ai.handler = func(ai.Session) ai.Result { n++; return completed(noFindings) }
	e.node.Cfg.Checks = checks
	e.node.Exec = g.exec
	e.node.Environ = func() []string { return []string{"PATH=/bin"} }
	return g
}

func joinedActions(rep *Report) string { return strings.Join(rep.Actions, "\n") }

func TestFailingProjectCheckSkipsAIReviewAndSendsBlockersToRework(t *testing.T) {
	g := newGateEnv(t, vetTest, map[string]int{"go vet": 1})
	rep, err := g.run()
	if err != nil {
		t.Fatal(err)
	}
	if *g.reviewed != 0 {
		t.Error("검사가 실패하면 AI 리뷰를 돌리지 않는다(비용 절약, 고장 난 코드를 리뷰할 이유가 없다)")
	}
	if len(g.dev.ready) != 0 || contains(g.dev.labeled[7], LabelGatePassed) || !contains(g.dev.labeled[7], LabelNeedsRework) {
		t.Errorf("게이트를 열면 안 됨: ready=%v labels=%v", g.dev.ready, g.dev.labeled[7])
	}
	cmt := g.dev.prCmt[7][len(g.dev.prCmt[7])-1]
	if !strings.Contains(cmt, "결정론적 검사: 실패 1건") || !strings.Contains(cmt, "검사: vet") || !strings.Contains(cmt, "out:go vet") {
		t.Errorf("실패 코멘트: %s", cmt)
	}
	if !strings.Contains(joinedActions(rep), "결정론적 검사 실패 1건 — AI 리뷰 없이 재작업") {
		t.Errorf("리포트: %v", rep.Actions)
	}
	// 두 검사 모두 실행됐다(vet 이 실패해도 test 결과를 함께 알린다).
	if len(g.exec.Calls) != 2 {
		t.Errorf("검사 호출: %v", g.exec.Lines())
	}

	// 다음 사이클: 같은 커밋에 실패 지적이 남아 있으므로 재작업 세션이 돌고, 프롬프트가 실패 출력을 받는다.
	g.dev.prComments[7] = append(g.dev.prComments[7], cmt)
	var prompt string
	g.ai.handler = func(s ai.Session) ai.Result { prompt = s.Prompt; return completed("") }
	g.exec.Calls = nil
	rep, err = g.run()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinedActions(rep), "차단 지적 1건 재작업") || !strings.Contains(prompt, "검사: vet") || !strings.Contains(prompt, "out:go vet") {
		t.Errorf("재작업이 검사 실패를 받아야 함:\n%v\n%s", rep.Actions, prompt)
	}
	if len(g.exec.Calls) != 0 {
		t.Error("재작업 사이클에서는 검사를 다시 돌리지 않는다(새 커밋이 생긴 뒤에만)")
	}
}

func TestPassingChecksLetAIReviewRunAndAreRecordedInTheComment(t *testing.T) {
	g := newGateEnv(t, vetTest, nil)
	if _, err := g.run(); err != nil {
		t.Fatal(err)
	}
	if *g.reviewed != 1 || len(g.dev.ready) != 1 || !contains(g.dev.labeled[7], LabelGatePassed) {
		t.Errorf("검사 통과 → AI 리뷰 → gate-passed: reviewed=%d ready=%v labels=%v", *g.reviewed, g.dev.ready, g.dev.labeled[7])
	}
	cmt := g.dev.prCmt[7][len(g.dev.prCmt[7])-1]
	if !strings.HasPrefix(cmt, "결정론적 게이트: 프로젝트 검사 통과: vet, test") || !strings.Contains(cmt, "### 리뷰 결과") {
		t.Errorf("통과한 결정론적 검사가 리뷰 코멘트에 기록돼야 함: %s", cmt)
	}
	// 마커는 그대로 읽힌다(코멘트 앞에 한 줄을 붙여도 다음 사이클이 리뷰 결과를 찾는다).
	if rec, ok := specdrive.LastReview([]string{cmt}); !ok || rec.SHA != "s1" {
		t.Errorf("리뷰 마커: %+v %v", rec, ok)
	}
}

// 검사는 새 커밋을 처음 리뷰할 때만 돈다. 이미 리뷰한 같은 커밋을 사이클마다 다시 검사하지 않는다.
func TestChecksDoNotRerunForAnAlreadyReviewedCommit(t *testing.T) {
	g := newGateEnv(t, vetTest, nil)
	g.dev.prComments[7] = append(g.dev.prComments[7], review("s1"))
	rep, err := g.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(g.exec.Calls) != 0 || *g.reviewed != 0 || !strings.Contains(joinedActions(rep), "리뷰 통과 — 사람의 병합 대기") {
		t.Errorf("이미 리뷰한 커밋: 검사=%v 리뷰=%d %v", g.exec.Lines(), *g.reviewed, rep.Actions)
	}
}

func TestNoChecksConfiguredKeepsAIReviewOnlyBehavior(t *testing.T) {
	g := newGateEnv(t, nil, nil)
	if _, err := g.run(); err != nil {
		t.Fatal(err)
	}
	if len(g.exec.Calls) != 0 || *g.reviewed != 1 || len(g.dev.ready) != 1 {
		t.Errorf("검사가 없으면 기존 동작: exec=%v reviewed=%d ready=%v", g.exec.Lines(), *g.reviewed, g.dev.ready)
	}
	if cmt := g.dev.prCmt[7][len(g.dev.prCmt[7])-1]; strings.Contains(cmt, "결정론적 게이트") {
		t.Errorf("실행한 것이 없는데 게이트 요약이 붙음: %s", cmt)
	}
}

func TestRequiredStatusCheckFailureBlocksWithoutAIReview(t *testing.T) {
	g := newGateEnv(t, nil, nil)
	g.dev.required = []github.CheckRun{{Name: "unit", Bucket: "pass"}, {Name: "lint", Bucket: "fail", URL: "https://ci/2"}}
	if _, err := g.run(); err != nil {
		t.Fatal(err)
	}
	cmt := g.dev.prCmt[7][len(g.dev.prCmt[7])-1]
	if *g.reviewed != 0 || len(g.dev.ready) != 0 || !contains(g.dev.labeled[7], LabelNeedsRework) ||
		!strings.Contains(cmt, "필수 상태 검사: lint") || !strings.Contains(cmt, "https://ci/2") {
		t.Errorf("필수 검사 실패는 차단: reviewed=%d ready=%v labels=%v\n%s", *g.reviewed, g.dev.ready, g.dev.labeled[7], cmt)
	}
}

func TestPendingRequiredStatusChecksWaitWithoutReviewOrVerdict(t *testing.T) {
	g := newGateEnv(t, nil, nil)
	g.dev.required = []github.CheckRun{{Name: "unit", Bucket: "pass"}, {Name: "e2e", Bucket: "pending"}}
	rep, err := g.run()
	if err != nil {
		t.Fatal(err)
	}
	if *g.reviewed != 0 || len(g.dev.ready) != 0 || len(g.dev.labeled[7]) != 0 || len(g.dev.removed[7]) != 0 {
		t.Errorf("대기 중에는 리뷰도 통과도 실패도 선언하지 않는다: reviewed=%d ready=%v labeled=%v removed=%v", *g.reviewed, g.dev.ready, g.dev.labeled[7], g.dev.removed[7])
	}
	if len(g.dev.prCmt[7]) != 0 {
		t.Errorf("대기 중에 코멘트를 쌓으면 매 사이클 코멘트가 늘어난다: %v", g.dev.prCmt[7])
	}
	if !strings.Contains(joinedActions(rep), "필수 상태 검사 대기(e2e)") {
		t.Errorf("리포트: %v", rep.Actions)
	}
	// 끝나면(통과) 다음 사이클에 리뷰가 돈다.
	g.dev.required = []github.CheckRun{{Name: "unit", Bucket: "pass"}, {Name: "e2e", Bucket: "pass"}}
	if _, err := g.run(); err != nil {
		t.Fatal(err)
	}
	cmt := g.dev.prCmt[7][len(g.dev.prCmt[7])-1]
	if *g.reviewed != 1 || len(g.dev.ready) != 1 || !strings.Contains(cmt, "필수 상태 검사 통과: unit, e2e") {
		t.Errorf("대기가 끝나면 진행: reviewed=%d ready=%v\n%s", *g.reviewed, g.dev.ready, cmt)
	}
}

func TestFailureTakesPrecedenceOverPending(t *testing.T) {
	g := newGateEnv(t, nil, nil)
	g.dev.required = []github.CheckRun{{Name: "e2e", Bucket: "pending"}, {Name: "lint", Bucket: "fail"}}
	if _, err := g.run(); err != nil {
		t.Fatal(err)
	}
	if !contains(g.dev.labeled[7], LabelNeedsRework) || len(g.dev.prCmt[7]) != 1 { // 이번 실행에서 게시한 것은 실패 코멘트 하나
		t.Errorf("실패가 있으면 나머지를 기다리지 않고 재작업으로: labels=%v comments=%d", g.dev.labeled[7], len(g.dev.prCmt[7]))
	}
}

func TestRequiredStatusLookupErrorDoesNotOpenTheGate(t *testing.T) {
	g := newGateEnv(t, nil, nil)
	g.dev.requiredErr = errors.New("HTTP 401")
	_, err := g.run()
	if err == nil || !strings.Contains(err.Error(), "필수 상태 검사 조회") {
		t.Errorf("조회 실패는 오류로 알려야 함: %v", err)
	}
	if *g.reviewed != 0 || len(g.dev.ready) != 0 || contains(g.dev.labeled[7], LabelGatePassed) {
		t.Errorf("조회에 실패한 것을 '필수 검사 없음'으로 취급해 통과시키면 안 됨: reviewed=%d ready=%v", *g.reviewed, g.dev.ready)
	}
}

func TestChecksConfiguredWithoutExecutorIsAnError(t *testing.T) {
	g := newGateEnv(t, vetTest, nil)
	g.node.Exec = nil
	_, err := g.run()
	if err == nil || !strings.Contains(err.Error(), "실행기") || len(g.dev.ready) != 0 {
		t.Errorf("검사가 설정됐는데 실행하지 못하면 통과시키지 않고 오류: %v ready=%v", err, g.dev.ready)
	}
}

func TestChecksRunWithSecretsStrippedFromEnvironment(t *testing.T) {
	g := newGateEnv(t, vetTest[:1], nil)
	g.node.Environ = func() []string { return []string{"PATH=/bin", "GH_TOKEN=abc", "CLAUDE_CODE_OAUTH_TOKEN=def"} }
	if _, err := g.run(); err != nil {
		t.Fatal(err)
	}
	if line := g.exec.Lines()[0]; !strings.HasPrefix(line, "env -u CLAUDE_CODE_OAUTH_TOKEN -u GH_TOKEN go vet") {
		t.Errorf("AI가 쓴 코드를 돌리는 검사에는 토큰을 넘기지 않는다: %s", line)
	}
}

// 결정론적 실패도 리뷰 차단 지적과 같은 횟수 세기에 들어가 진전 없는 반복이 사람에게 넘어간다.
func TestRepeatedGateFailuresEscalateToHuman(t *testing.T) {
	g := newGateEnv(t, vetTest, map[string]int{"go vet": 1})
	fs := []specdrive.Finding{{Where: "검사: vet", Issue: "실패", Severity: specdrive.SeverityBlocker}}
	cs := []string{sessionOK(g.hash("A"))}
	for i := 0; i < 5; i++ {
		cs = append(cs, FormatGateFailure("s"+string(rune('0'+i)), fs), sessionOK(g.hash("A")))
	}
	g.dev.prComments[7] = cs
	if _, err := g.run(); err != nil {
		t.Fatal(err)
	}
	if !contains(g.dev.labeled[7], "need-human") || *g.reviewed != 0 || len(g.exec.Calls) != 0 {
		t.Errorf("검사 실패가 5번 연속이면 need-human: labels=%v exec=%v", g.dev.labeled[7], g.exec.Lines())
	}
}

func TestRealChecksRunInThePRWorktree(t *testing.T) {
	// 실제 프로세스로: 검사는 PR 브랜치가 체크아웃된 워크트리 디렉터리에서 돈다.
	g := newGateEnv(t, []Check{{Name: "pwd", Run: []string{"pwd"}}}, nil)
	g.node.Exec = execx.OS{}
	g.node.Environ = func() []string { return nil }
	if _, err := g.run(); err != nil {
		t.Fatal(err)
	}
	cmt := g.dev.prCmt[7][len(g.dev.prCmt[7])-1]
	if !strings.Contains(cmt, "프로젝트 검사 통과: pwd") || *g.reviewed != 1 {
		t.Errorf("실제 실행: %s", cmt)
	}
	_ = context.Background()
}

// 이전 커밋에서 통과했던 PR에 새 커밋이 들어와 검사에 실패하면 gate-passed 를 회수해야 한다(사람이 낡은 통과 표시를 보고 병합하면 안 된다).
func TestGateFailureRevokesPreviousGatePassed(t *testing.T) {
	for name, mut := range map[string]func(*gateEnv){
		"프로젝트 검사 실패":  func(g *gateEnv) { g.exec.Handler = fakeExec(map[string]int{"go vet": 1}).Handler },
		"필수 상태 검사 실패": func(g *gateEnv) { g.dev.required = []github.CheckRun{{Name: "lint", Bucket: "fail"}} },
	} {
		g := newGateEnv(t, vetTest, nil)
		pr := g.dev.prs[0]
		pr.Labels = []string{LabelGatePassed}
		pr.SHA = "s2" // 새 커밋
		g.dev.prs = []github.PR{pr}
		g.dev.prComments[7] = append(g.dev.prComments[7], review("s1")) // 이전 커밋은 통과였다
		mut(g)
		if _, err := g.run(); err != nil {
			t.Fatal(err)
		}
		if !contains(g.dev.removed[7], LabelGatePassed) || !contains(g.dev.labeled[7], LabelNeedsRework) || len(g.dev.ready) != 0 {
			t.Errorf("%s: 낡은 gate-passed 를 회수해야 함: removed=%v labeled=%v ready=%v", name, g.dev.removed[7], g.dev.labeled[7], g.dev.ready)
		}
	}
}

func TestPendingChecksRevokeStaleGatePassed(t *testing.T) {
	g := newGateEnv(t, nil, nil)
	pr := g.dev.prs[0]
	pr.Labels = []string{LabelGatePassed}
	pr.SHA = "s2"
	g.dev.prs = []github.PR{pr}
	g.dev.prComments[7] = append(g.dev.prComments[7], review("s1"))
	g.dev.required = []github.CheckRun{{Name: "e2e", Bucket: "pending"}}
	if _, err := g.run(); err != nil {
		t.Fatal(err)
	}
	if !contains(g.dev.removed[7], LabelGatePassed) || len(g.dev.ready) != 0 || len(g.dev.labeled[7]) != 0 {
		t.Errorf("대기 중에는 낡은 통과 표시를 회수하되 다른 판정은 하지 않는다: removed=%v labeled=%v", g.dev.removed[7], g.dev.labeled[7])
	}
}

// 필수 검사를 쓰지 않는 저장소를 위한 명시적 선택: 확인하지 않는다(프로젝트 검사와 AI 리뷰는 그대로).
func TestSkipRequiredChecksDoesNotAskGitHub(t *testing.T) {
	g := newGateEnv(t, vetTest, nil)
	g.node.Cfg.SkipRequiredChecks = true
	g.dev.requiredErr = errors.New("권한 없음") // 확인했다면 오류가 났을 것이다
	g.dev.required = []github.CheckRun{{Name: "lint", Bucket: "fail"}}
	if _, err := g.run(); err != nil {
		t.Fatalf("확인하지 않으므로 오류도 실패도 없어야 함: %v", err)
	}
	if *g.reviewed != 1 || len(g.dev.ready) != 1 || len(g.exec.Calls) != 2 {
		t.Errorf("프로젝트 검사와 AI 리뷰는 그대로: reviewed=%d ready=%v exec=%v", *g.reviewed, g.dev.ready, g.exec.Lines())
	}
	if cmt := g.dev.prCmt[7][len(g.dev.prCmt[7])-1]; strings.Contains(cmt, "필수 상태 검사 통과") {
		t.Errorf("확인하지 않았는데 통과로 적으면 안 됨: %s", cmt)
	}
	// 기본값(확인함)에서는 같은 조건이 오류다.
	g2 := newGateEnv(t, vetTest, nil)
	g2.dev.requiredErr = errors.New("권한 없음")
	if _, err := g2.run(); err == nil {
		t.Error("기본은 확인하고, 읽지 못하면 오류")
	}
}
