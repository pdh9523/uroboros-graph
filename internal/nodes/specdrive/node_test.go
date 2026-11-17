package specdrive

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/ai"
	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

// ---- fakes ----

type fakeHub struct {
	open, closed []github.Issue
	prs          []github.PR
	mergedPRs    []github.PR
	prComments   map[int][]string
	issueCmts    map[int][]string

	createdIssues []createdIssue
	commented     map[int][]string
	labeled       map[int][]string
	ready         []int
	removed       map[int][]string
}
type createdIssue struct {
	Title, Body string
	Labels      []string
}

func newHub() *fakeHub {
	return &fakeHub{prComments: map[int][]string{}, issueCmts: map[int][]string{}, commented: map[int][]string{}, labeled: map[int][]string{}, removed: map[int][]string{}}
}

func (h *fakeHub) ListIssues(_ context.Context, state string, labels ...string) ([]github.Issue, error) {
	src := h.open
	if state == "closed" {
		src = h.closed
	}
	var out []github.Issue
	for _, is := range src {
		ok := true
		for _, l := range labels {
			if !hasLabel(is.Labels, l) {
				ok = false
			}
		}
		if ok {
			out = append(out, is)
		}
	}
	return out, nil
}
func (h *fakeHub) ListPRs(_ context.Context, state string) ([]github.PR, error) {
	if state == "merged" {
		return h.mergedPRs, nil
	}
	return h.prs, nil
}
func (h *fakeHub) CreateIssue(_ context.Context, title, body string, labels ...string) (string, error) {
	h.createdIssues = append(h.createdIssues, createdIssue{title, body, labels})
	return fmt.Sprintf("https://x/issues/%d", 100+len(h.createdIssues)), nil
}
func (h *fakeHub) IssueComments(_ context.Context, n int) ([]string, error) {
	return h.issueCmts[n], nil
}
func (h *fakeHub) PRComments(_ context.Context, n int) ([]string, error) { return h.prComments[n], nil }
func (h *fakeHub) CommentPR(_ context.Context, n int, body string) error {
	h.commented[n] = append(h.commented[n], body)
	return nil
}
func (h *fakeHub) MarkReady(_ context.Context, n int) error { h.ready = append(h.ready, n); return nil }
func (h *fakeHub) AddPRLabel(_ context.Context, n int, l string) error {
	h.labeled[n] = append(h.labeled[n], l)
	return nil
}
func (h *fakeHub) RemovePRLabel(_ context.Context, n int, l string) error {
	h.removed[n] = append(h.removed[n], l)
	return nil
}
func (h *fakeHub) EnsureLabel(context.Context, string, string) error      { return nil }
func (h *fakeHub) FindOpenPR(context.Context, string) (*github.PR, error) { return nil, nil }
func (h *fakeHub) CreateDraftPR(context.Context, string, string, string, string) (string, error) {
	return "", nil
}

type fakeAI struct {
	sessions []ai.Session
	handler  func(s ai.Session) ai.Result
}

func (f *fakeAI) Run(_ context.Context, s ai.Session) (ai.Result, error) {
	f.sessions = append(f.sessions, s)
	return f.handler(s), nil
}

type fakeWS struct {
	root    string
	tmp     string                   // 테스트가 종료 후 결과를 검사할 수 있도록 t.TempDir() 아래에 만든다
	prepare func(branch, dir string) // nil이면 root의 카탈로그만 복사
	dirs    map[string]string
	n       int
}

func (w *fakeWS) Checkout(_ context.Context, branch string) (string, bool, func(), error) {
	w.n++
	dir := filepath.Join(w.tmp, fmt.Sprintf("wt-%d", w.n))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", false, nil, err
	}
	b, err := os.ReadFile(filepath.Join(w.root, CatalogFile))
	if err != nil {
		return "", false, nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, CatalogFile), b, 0o644); err != nil {
		return "", false, nil, err
	}
	if w.prepare != nil {
		w.prepare(branch, dir)
	}
	if w.dirs == nil {
		w.dirs = map[string]string{}
	}
	w.dirs[branch] = dir
	return dir, w.prepare != nil, func() {}, nil
}

type fakeDraft struct{ syncs int }

func (d *fakeDraft) Sync(context.Context, ai.DraftSpec) (string, error) {
	d.syncs++
	return "https://x/pull/11", nil
}

// ---- helpers ----

type env struct {
	hub   *fakeHub
	ai    *fakeAI
	ws    *fakeWS
	draft *fakeDraft
	node  *Node
	root  string
	t     *testing.T
}

func newEnv(t *testing.T, reqs ...core.Requirement) *env {
	t.Helper()
	root := t.TempDir()
	c := core.NewCatalog()
	for _, r := range reqs {
		if err := c.Register(r, core.Upstream, core.Human); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Save(filepath.Join(root, CatalogFile)); err != nil {
		t.Fatal(err)
	}
	e := &env{hub: newHub(), ai: &fakeAI{}, ws: &fakeWS{root: root, tmp: t.TempDir()}, draft: &fakeDraft{}, root: root, t: t}
	e.node = &Node{Cfg: Config{Root: root, MaxConcurrent: 3}, Hub: e.hub, AI: e.ai, WS: e.ws, Draft: e.draft}
	return e
}

func (e *env) run() (*Report, error) { return e.node.Run(context.Background()) }

func writeFiles(t *testing.T, dir, id string) {
	t.Helper()
	for p, c := range map[string]string{ContractFile(id): "POST /x", AcceptanceFile(id): "- ...", E2EDir(id) + "/x_test.kt": "test"} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// confirmedBranch는 PR 브랜치에 이미 작성+확정 전이가 끝난 상태를 만든다.
func (e *env) confirmedBranch(id string, withFiles bool) {
	e.ws.prepare = func(_, dir string) {
		c, err := core.Load(filepath.Join(dir, CatalogFile))
		if err != nil {
			e.t.Fatal(err)
		}
		if err := ApplyConfirm(c, id); err != nil {
			e.t.Fatal(err)
		}
		if err := c.Save(filepath.Join(dir, CatalogFile)); err != nil {
			e.t.Fatal(err)
		}
		if withFiles {
			writeFiles(e.t, dir, id)
		}
	}
}

func (e *env) pr(id, sha string) github.PR {
	return github.PR{Number: 7, Head: Branch(id), SHA: sha, Draft: true, State: "OPEN"}
}

func loadDirCatalog(t *testing.T, dir string) *core.Catalog {
	t.Helper()
	c, err := core.Load(filepath.Join(dir, CatalogFile))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const noFindings = "```json\n{\"findings\":[]}\n```"

func completed(out string) ai.Result {
	return ai.Result{Outcome: ai.Completed, Output: out, CostUSD: 0.3}
}

// ---- 시나리오 ----

func TestNewCandidateIsWrittenAndConfirmedByCode(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A", Title: "로그인", Sources: []string{"login.md"}})
	e.ai.handler = func(s ai.Session) ai.Result {
		writeFiles(t, s.Dir, "A")
		return completed("done")
	}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 1 || !strings.Contains(e.ai.sessions[0].Prompt, "로그인") {
		t.Fatalf("작성 세션이 1개여야 함: %d", len(e.ai.sessions))
	}
	if s := e.ai.sessions[0]; s.MaxTurns != 100 || s.PermissionMode != "acceptEdits" {
		t.Errorf("세션 설정: %+v", s)
	}
	if e.draft.syncs != 2 {
		t.Errorf("draft 동기화는 시작+종료 2회여야 함: %d", e.draft.syncs)
	}
	if got := loadDirCatalog(t, e.ws.dirs[Branch("A")]); func() core.Status { r, _ := got.Get("A"); return r.Status }() != core.Confirmed {
		t.Error("코드가 확정 전이를 적용하지 않음")
	}
	if !contains(e.hub.labeled[11], "req:A") {
		t.Errorf("PR에 req 라벨이 없음: %v", e.hub.labeled[11])
	}
	if cs := strings.Join(e.hub.commented[11], "\n"); !strings.Contains(cs, github.MarkerSessionOK) || !strings.Contains(cs, "$0.30") {
		t.Errorf("세션 결과/비용 코멘트 없음: %s", cs)
	}
	if len(rep.Actions) == 0 {
		t.Error("리포트가 비어 있음")
	}
}

func TestQuestionFileBecomesIssueAndBlocksConfirmation(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A", Title: "로그인"})
	e.ai.handler = func(s ai.Session) ai.Result {
		p := filepath.Join(s.Dir, QuestionFile)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("# 세션 종료 후 대화는?\n차단인가 자동 이어가기인가"), 0o644)
		return completed("질문함")
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.hub.createdIssues) != 1 {
		t.Fatalf("질문 이슈가 1개여야 함: %+v", e.hub.createdIssues)
	}
	q := e.hub.createdIssues[0]
	if !strings.Contains(q.Title, "A") || !strings.Contains(q.Title, "세션 종료 후 대화는?") ||
		!contains(q.Labels, github.LabelQuestion) || !contains(q.Labels, "req:A") {
		t.Errorf("질문 이슈: %+v", q)
	}
	dir := e.ws.dirs[Branch("A")]
	if _, err := os.Stat(filepath.Join(dir, QuestionFile)); !os.IsNotExist(err) {
		t.Error("질문 파일이 커밋 전에 지워지지 않음")
	}
	if r, _ := loadDirCatalog(t, dir).Get("A"); r.Status == core.Confirmed {
		t.Error("질문이 남았는데 확정됨")
	}
}

func TestInterruptedSessionDoesNotConfirmButSyncs(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.ai.handler = func(ai.Session) ai.Result { return ai.Result{Outcome: ai.TurnLimit, CostUSD: 1} }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if r, _ := loadDirCatalog(t, e.ws.dirs[Branch("A")]).Get("A"); r.Status == core.Confirmed {
		t.Error("중단된 세션인데 확정됨")
	}
	if e.draft.syncs != 2 {
		t.Errorf("중단돼도 작업물을 남겨야 함: syncs=%d", e.draft.syncs)
	}
	if !strings.Contains(strings.Join(e.hub.commented[11], ""), github.MarkerTurnLimit) {
		t.Error("턴 한도 마커가 없음")
	}
}

func TestOpenQuestionBlocksStart(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.open = []github.Issue{{Number: 3, State: "OPEN", Labels: []string{github.LabelQuestion, "req:A"}}}
	e.ai.handler = func(ai.Session) ai.Result { t.Fatal("질문 대기 중인데 세션이 시작됨"); return ai.Result{} }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
}

func TestAnsweredQuestionsAreFedToSession(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.closed = []github.Issue{{Number: 3, Title: "[질문] A: 정책?", Body: "배경", State: "CLOSED", Labels: []string{github.LabelQuestion, "req:A"}}}
	e.hub.issueCmts[3] = []string{"8자 이상으로 확정"}
	e.ai.handler = func(s ai.Session) ai.Result { writeFiles(t, s.Dir, "A"); return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.ai.sessions[0].Prompt, "8자 이상으로 확정") {
		t.Error("사람의 답변이 새 세션 프롬프트에 전달되지 않음")
	}
}

func TestAnswersFromOtherRequirementsAreFedAsReference(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "B", Title: "로그아웃"})
	e.hub.closed = []github.Issue{
		{Number: 3, Title: "[질문] A: 스택?", Body: "배경", State: "CLOSED", Labels: []string{github.LabelQuestion, "req:A"}},
		{Number: 4, Title: "[질문] A: 답 없이 닫힘", State: "CLOSED", Labels: []string{github.LabelQuestion, "req:A"}},
		{Number: 5, Title: "[질문] B: 토큰?", State: "CLOSED", Labels: []string{github.LabelQuestion, "req:B"}},
	}
	e.hub.issueCmts[3] = []string{"Go + gin 으로 한다"}
	e.hub.issueCmts[5] = []string{"리프레시 토큰으로 식별"}
	e.ai.handler = func(s ai.Session) ai.Result { writeFiles(t, s.Dir, "B"); return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	p := e.ai.sessions[0].Prompt
	if !strings.Contains(p, "Go + gin 으로 한다") || !strings.Contains(p, "다른 요구사항에서 사람이 이미 답한 질문") {
		t.Error("다른 요구사항의 답변이 참고로 전달되지 않음(같은 질문이 반복된다)")
	}
	if !strings.Contains(p, "리프레시 토큰으로 식별") {
		t.Error("자기 요구사항의 답변이 빠짐")
	}
	if strings.Contains(p, "답 없이 닫힘") {
		t.Error("답 없이 닫힌 질문은 결정이 아니므로 전달하면 안 됨")
	}
}

func TestOtherRequirementAnswersAreBounded(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "B"})
	for i := 1; i <= 30; i++ {
		e.hub.closed = append(e.hub.closed, github.Issue{Number: i, Title: fmt.Sprintf("Q%d", i), State: "CLOSED",
			Labels: []string{github.LabelQuestion, "req:A"}})
		e.hub.issueCmts[i] = []string{fmt.Sprintf("답%d", i)}
	}
	e.ai.handler = func(s ai.Session) ai.Result { writeFiles(t, s.Dir, "B"); return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	p := e.ai.sessions[0].Prompt
	if !strings.Contains(p, "답30") || strings.Contains(p, "답10\n") {
		t.Error("다른 요구사항 답변은 최근 것만(상한 20) 전달해야 함")
	}
}

func TestConcurrencyCapCountsOpenSpecPRs(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"}, core.Requirement{ID: "B"})
	e.node.Cfg.MaxConcurrent = 1
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	e.hub.prComments[7] = []string{FormatReview("s1", nil, 0)} // A는 게이트 통과, 사람 병합 대기
	e.confirmedBranch("A", true)
	e.ai.handler = func(ai.Session) ai.Result { t.Fatal("한도가 찼는데 새 세션 시작"); return ai.Result{} }
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rep.Actions, "\n"), "병합 대기") {
		t.Errorf("사람 병합 대기로 기록돼야 함: %v", rep.Actions)
	}
}

func TestReviewPassMarksReadyAndGatePassed(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	e.confirmedBranch("A", true)
	e.ai.handler = func(ai.Session) ai.Result { return completed(noFindings) }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.hub.ready) != 1 || !contains(e.hub.labeled[7], LabelGatePassed) {
		t.Errorf("ready=%v labels=%v", e.hub.ready, e.hub.labeled[7])
	}
	if s := e.ai.sessions[0]; strings.Join(s.AllowedTools, ",") != "Read,Grep,Glob" || s.PermissionMode == "acceptEdits" {
		t.Errorf("리뷰 세션은 읽기 전용이어야 함: %+v", s)
	}
	rec, ok := LastReview(e.hub.commented[7])
	if !ok || rec.SHA != "s1" || len(rec.Findings) != 0 {
		t.Errorf("리뷰 마커: %+v ok=%v", rec, ok)
	}
}

func TestReviewFindingsLabelNeedsRework(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	e.confirmedBranch("A", true)
	e.ai.handler = func(ai.Session) ai.Result {
		return completed("```json\n{\"findings\":[{\"where\":\"contract.md\",\"issue\":\"오류 코드 누락\"}]}\n```")
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.hub.ready) != 0 || !contains(e.hub.labeled[7], LabelNeedsRework) {
		t.Errorf("지적이 있는데 ready/라벨 처리가 잘못됨: ready=%v labels=%v", e.hub.ready, e.hub.labeled[7])
	}
	if rec, _ := LastReview(e.hub.commented[7]); len(rec.Findings) != 1 {
		t.Errorf("지적이 마커에 기록되지 않음: %+v", rec)
	}
}

func TestFindingsRevokeEarlierGatePassed(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	pr := e.pr("A", "s2")
	pr.Labels = []string{LabelGatePassed} // 이전 커밋에서는 통과했던 PR
	e.hub.prs = []github.PR{pr}
	e.confirmedBranch("A", true)
	e.ai.handler = func(ai.Session) ai.Result {
		return completed("```json\n{\"findings\":[{\"where\":\"a\",\"issue\":\"b\"}]}\n```")
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if !contains(e.hub.removed[7], LabelGatePassed) || !contains(e.hub.labeled[7], LabelNeedsRework) {
		t.Errorf("지적이 생기면 gate-passed를 거두고 needs-rework를 붙여야 함: removed=%v added=%v", e.hub.removed[7], e.hub.labeled[7])
	}
}

func TestNotesOnlyReviewPassesTheGate(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	e.confirmedBranch("A", true)
	e.ai.handler = func(ai.Session) ai.Result {
		return completed("```json\n{\"findings\":[{\"where\":\"decisions.md\",\"issue\":\"이유가 약함\",\"severity\":\"note\"}]}\n```")
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.hub.ready) != 1 || !contains(e.hub.labeled[7], LabelGatePassed) || contains(e.hub.labeled[7], LabelNeedsRework) {
		t.Errorf("참고만 있으면 게이트를 통과해야 함: ready=%v labels=%v", e.hub.ready, e.hub.labeled[7])
	}
	if c := strings.Join(e.hub.commented[7], "\n"); !strings.Contains(c, "이유가 약함") {
		t.Error("참고 항목이 PR 코멘트에 남아야 함(사람이 볼 수 있게)")
	}
}

func TestReworkOnlyReceivesBlockers(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	e.hub.prComments[7] = []string{FormatReview("s1", []Finding{
		{Where: "contract.md", Issue: "차단-모순", Severity: SeverityBlocker},
		{Where: "decisions.md", Issue: "참고-사소함", Severity: SeverityNote},
	}, 0)}
	e.confirmedBranch("A", true)
	e.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	p := e.ai.sessions[0].Prompt
	if !strings.Contains(p, "차단-모순") || strings.Contains(p, "참고-사소함") {
		t.Error("재작업에는 차단 지적만 전달해야 함(참고는 재작업을 일으키지 않는다)")
	}
}

func TestNoteOnlyLastReviewWaitsForHumanWithoutRework(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	e.hub.prComments[7] = []string{FormatReview("s1", []Finding{{Where: "d", Issue: "참고", Severity: SeverityNote}}, 0)}
	e.confirmedBranch("A", true)
	e.ai.handler = func(ai.Session) ai.Result { t.Fatal("참고만 있는데 재작업이 시작됨"); return ai.Result{} }
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rep.Actions, "\n"), "병합 대기") {
		t.Errorf("병합 대기로 기록돼야 함: %v", rep.Actions)
	}
}

func TestDeterministicGateOverridesAIPass(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	e.confirmedBranch("A", false) // 산출물 파일이 없음
	e.ai.handler = func(ai.Session) ai.Result { return completed(noFindings) }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.hub.ready) != 0 {
		t.Error("리뷰 AI가 통과시켜도 산출물이 없으면 게이트가 막아야 함")
	}
	rec, _ := LastReview(e.hub.commented[7])
	if len(rec.Findings) == 0 || rec.Findings[0].Where != "gate" {
		t.Errorf("게이트 지적이 기록돼야 함: %+v", rec)
	}
}

func TestUnparsableReviewIsNotTreatedAsPass(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	e.confirmedBranch("A", true)
	e.ai.handler = func(ai.Session) ai.Result { return completed("문제 없어 보입니다") }
	if _, err := e.run(); err == nil {
		t.Error("형식 위반 리뷰가 오류로 보고되지 않음")
	}
	if len(e.hub.ready) != 0 || len(e.hub.commented[7]) != 0 {
		t.Error("형식 위반 리뷰를 통과로 처리함")
	}
}

func TestReworkReceivesFindingsAtSameCommit(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	e.hub.prComments[7] = []string{FormatReview("s1", []Finding{{Where: "contract.md", Issue: "오류 코드 누락"}}, 0)}
	e.confirmedBranch("A", true)
	e.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 1 || !strings.Contains(e.ai.sessions[0].Prompt, "오류 코드 누락") {
		t.Fatalf("재작업 세션에 지적이 전달돼야 함: %d", len(e.ai.sessions))
	}
	if e.draft.syncs != 1 {
		t.Errorf("재작업 결과를 push해야 함: %d", e.draft.syncs)
	}
}

func TestNewCommitIsReviewedAgain(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s2")} // 재작업으로 커밋이 바뀜
	e.hub.prComments[7] = []string{FormatReview("s1", []Finding{{Where: "x", Issue: "y"}}, 0)}
	e.confirmedBranch("A", true)
	e.ai.handler = func(s ai.Session) ai.Result {
		if !strings.Contains(s.Prompt, "스펙 리뷰어") {
			t.Error("새 커밋은 리뷰 세션이어야 함")
		}
		return completed(noFindings)
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.hub.ready) != 1 {
		t.Error("재작업 후 지적이 없으면 ready가 돼야 함")
	}
}

func TestUnfinishedBranchContinuesWriting(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	e.ws.prepare = func(_, dir string) { writeFiles(t, dir, "A") } // 산출물 일부는 있으나 확정 전이는 아직
	e.ai.handler = func(s ai.Session) ai.Result {
		if !strings.Contains(s.Prompt, "이전 세션이 중단") {
			t.Error("이어쓰기 프롬프트가 아님")
		}
		return completed("")
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if r, _ := loadDirCatalog(t, e.ws.dirs[Branch("A")]).Get("A"); r.Status != core.Confirmed {
		t.Error("이어쓰기가 끝나면 확정 전이가 적용돼야 함")
	}
}

func TestRepeatedTurnLimitsEscalateToHuman(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s1")}
	for i := 0; i < 10; i++ {
		e.hub.prComments[7] = append(e.hub.prComments[7], github.MarkerTurnLimit)
	}
	e.ai.handler = func(ai.Session) ai.Result { t.Fatal("need-human 이후 세션이 돎"); return ai.Result{} }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if !contains(e.hub.labeled[7], github.LabelNeedHuman) {
		t.Errorf("need-human 라벨 없음: %v", e.hub.labeled[7])
	}
}

func TestRepeatedFailedReviewsEscalateToHuman(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	e.hub.prs = []github.PR{e.pr("A", "s9")}
	bad := FormatReview("s", []Finding{{Where: "a", Issue: "b"}}, 0)
	e.hub.prComments[7] = []string{bad, bad, bad, bad, bad}
	e.ai.handler = func(ai.Session) ai.Result { t.Fatal("진전 없는 재작업이 계속됨"); return ai.Result{} }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if !contains(e.hub.labeled[7], github.LabelNeedHuman) {
		t.Error("리뷰 지적 반복 시 need-human으로 넘겨야 함")
	}
}

func TestNeedHumanPRIsSkipped(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A"})
	pr := e.pr("A", "s1")
	pr.Labels = []string{github.LabelNeedHuman}
	e.hub.prs = []github.PR{pr}
	e.ai.handler = func(ai.Session) ai.Result { t.Fatal("need-human PR에 세션이 돎"); return ai.Result{} }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
}

func TestOneFailureDoesNotBlockOthers(t *testing.T) {
	e := newEnv(t, core.Requirement{ID: "A", Priority: 1}, core.Requirement{ID: "B", Priority: 2})
	n := 0
	e.ai.handler = func(s ai.Session) ai.Result {
		n++
		if n == 1 {
			return ai.Result{Outcome: ai.Failed}
		}
		writeFiles(t, s.Dir, "B")
		return completed("")
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err) // 실패한 세션은 오류가 아니라 결과(Failed)로 기록된다
	}
	if len(e.ai.sessions) != 2 {
		t.Errorf("두 요구사항 모두 시도해야 함: %d", len(e.ai.sessions))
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

// 병합된 PR의 브랜치가 지워지지 않고 남아 있으면, 새 작업을 시작하기 전에(체크아웃보다 먼저) 정리해야 한다.
// 정리하지 않으면 옛 커밋을 '진행 중인 작업'으로 이어받아 main과 충돌한다(실제 실행에서 발생).
type cleanerWS struct {
	*fakeWS
	tip    string
	events *[]string
}

func (w *cleanerWS) RemoteTip(context.Context, string) (string, error) { return w.tip, nil }
func (w *cleanerWS) DeleteRemote(_ context.Context, b string) error {
	*w.events = append(*w.events, "delete "+b)
	return nil
}
func (w *cleanerWS) Checkout(ctx context.Context, b string) (string, bool, func(), error) {
	*w.events = append(*w.events, "checkout "+b)
	return w.fakeWS.Checkout(ctx, b)
}

func TestLeftoverBranchIsClearedBeforeCheckout(t *testing.T) {
	for name, tc := range map[string]struct {
		tip         string
		wantCleared bool
	}{
		"병합된 PR head와 같은 남은 브랜치": {"c1", true},
		"병합 뒤 새 커밋이 붙은 브랜치":      {"c9", false},
	} {
		e := newEnv(t, core.Requirement{ID: "A", Title: "로그인"})
		var events []string
		e.node.WS = &cleanerWS{fakeWS: e.ws, tip: tc.tip, events: &events}
		e.hub.mergedPRs = []github.PR{{Head: "spec/A", SHA: "c1", Number: 1}}
		e.ai.handler = func(s ai.Session) ai.Result { writeFiles(t, s.Dir, "A"); return completed("") }
		rep, err := e.run()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		joinedEvents := strings.Join(events, ",")
		if tc.wantCleared {
			if !strings.HasPrefix(joinedEvents, "delete spec/A,checkout spec/A") {
				t.Errorf("%s: 정리가 체크아웃보다 먼저여야 함: %s", name, joinedEvents)
			}
			if !strings.Contains(strings.Join(rep.Actions, "\n"), "옛 브랜치") {
				t.Errorf("%s: 정리를 리포트에 남겨야 함: %v", name, rep.Actions)
			}
		} else if strings.Contains(joinedEvents, "delete") {
			t.Errorf("%s: 새 커밋이 있는 브랜치를 지우면 사람의 작업을 잃는다: %s", name, joinedEvents)
		}
		if !strings.Contains(joinedEvents, "checkout spec/A") {
			t.Errorf("%s: 체크아웃은 항상 진행돼야 함: %s", name, joinedEvents)
		}
	}
}
