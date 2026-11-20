package dev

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
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

// ---- fakes ----

type fakeDevHub struct {
	issues     []github.Issue // 티켓(모든 상태)
	prs        []github.PR
	mergedPRs  []github.PR
	prComments map[int][]string

	created   []createdIssue
	ticketCmt map[int][]string
	prCmt     map[int][]string
	labeled   map[int][]string
	removed   map[int][]string
	ready     []int

	required    []github.CheckRun // PR의 필수 상태 검사(없으면 필수 검사 없음)
	requiredErr error
}

func (h *fakeDevHub) RequiredChecks(context.Context, int) ([]github.CheckRun, error) {
	return h.required, h.requiredErr
}

type createdIssue struct {
	Title, Body string
	Labels      []string
}

func newDevHub() *fakeDevHub {
	return &fakeDevHub{prComments: map[int][]string{}, ticketCmt: map[int][]string{}, prCmt: map[int][]string{},
		labeled: map[int][]string{}, removed: map[int][]string{}}
}

func (h *fakeDevHub) ListIssues(_ context.Context, state string, labels ...string) ([]github.Issue, error) {
	var out []github.Issue
	for _, is := range h.issues {
		if state != "all" && !strings.EqualFold(is.State, state) {
			continue
		}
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
func (h *fakeDevHub) CreateIssue(_ context.Context, title, body string, labels ...string) (string, error) {
	h.created = append(h.created, createdIssue{title, body, labels})
	return fmt.Sprintf("https://x/issues/%d", 100+len(h.created)), nil
}
func (h *fakeDevHub) CommentIssue(_ context.Context, n int, body string) error {
	h.ticketCmt[n] = append(h.ticketCmt[n], body)
	return nil
}
func (h *fakeDevHub) ListPRs(_ context.Context, state string) ([]github.PR, error) {
	if state == "merged" {
		return h.mergedPRs, nil
	}
	return h.prs, nil
}
func (h *fakeDevHub) PRComments(_ context.Context, n int) ([]string, error) {
	return h.prComments[n], nil
}
func (h *fakeDevHub) CommentPR(_ context.Context, n int, body string) error {
	h.prCmt[n] = append(h.prCmt[n], body)
	return nil
}
func (h *fakeDevHub) MarkReady(_ context.Context, n int) error {
	h.ready = append(h.ready, n)
	return nil
}
func (h *fakeDevHub) AddPRLabel(_ context.Context, n int, l string) error {
	h.labeled[n] = append(h.labeled[n], l)
	return nil
}
func (h *fakeDevHub) RemovePRLabel(_ context.Context, n int, l string) error {
	h.removed[n] = append(h.removed[n], l)
	return nil
}
func (h *fakeDevHub) EnsureLabel(context.Context, string, string) error { return nil }

type fakeSpecHub struct {
	open, closed []github.Issue
	cmts         map[int][]string
	created      []createdIssue
}

func (h *fakeSpecHub) ListIssues(_ context.Context, state string, labels ...string) ([]github.Issue, error) {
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
func (h *fakeSpecHub) IssueComments(_ context.Context, n int) ([]string, error) {
	return h.cmts[n], nil
}
func (h *fakeSpecHub) CreateIssue(_ context.Context, title, body string, labels ...string) (string, error) {
	h.created = append(h.created, createdIssue{title, body, labels})
	return fmt.Sprintf("https://spec/issues/%d", 900+len(h.created)), nil
}
func (h *fakeSpecHub) EnsureLabel(context.Context, string, string) error { return nil }

type fakeAI struct {
	sessions []ai.Session
	handler  func(s ai.Session) ai.Result
}

func (f *fakeAI) Run(_ context.Context, s ai.Session) (ai.Result, error) {
	f.sessions = append(f.sessions, s)
	return f.handler(s), nil
}

type fakeWS struct {
	tmp  string
	n    int
	dirs map[string]string
}

func (w *fakeWS) Checkout(_ context.Context, branch string) (string, bool, func(), error) {
	w.n++
	dir := filepath.Join(w.tmp, fmt.Sprintf("wt-%d", w.n))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", false, nil, err
	}
	if w.dirs == nil {
		w.dirs = map[string]string{}
	}
	w.dirs[branch] = dir
	return dir, false, func() {}, nil
}

type fakeDraft struct{ syncs int }

func (d *fakeDraft) Sync(context.Context, ai.DraftSpec) (string, error) {
	d.syncs++
	return "https://x/pull/11", nil
}

// ---- helpers ----

type env struct {
	dev   *fakeDevHub
	spec  *fakeSpecHub
	ai    *fakeAI
	ws    *fakeWS
	draft *fakeDraft
	node  *Node
	root  string
	t     *testing.T
}

// newEnv는 스펙 저장소 root에 요구사항들을 만든다. confirmed에 든 ID만 확정 상태이고 스펙 파일도 만들어 준다.
func newEnv(t *testing.T, confirmed []string, others ...core.Requirement) *env {
	t.Helper()
	root := t.TempDir()
	c := core.NewCatalog()
	for i, id := range confirmed {
		if err := c.Register(core.Requirement{ID: id, Title: "제목" + id, Priority: i + 1}, core.Upstream, core.Human); err != nil {
			t.Fatal(err)
		}
		if err := c.Transition(id, core.Confirmed, core.SpecDrive, core.Human); err != nil {
			t.Fatal(err)
		}
		writeSpec(t, root, id, baseSpec)
	}
	for _, r := range others {
		if err := c.Register(r, core.Upstream, core.Human); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Save(filepath.Join(root, specdrive.CatalogFile)); err != nil {
		t.Fatal(err)
	}
	e := &env{dev: newDevHub(), spec: &fakeSpecHub{cmts: map[int][]string{}}, ai: &fakeAI{}, ws: &fakeWS{tmp: t.TempDir()},
		draft: &fakeDraft{}, root: root, t: t}
	e.node = &Node{Cfg: Config{SpecRoot: root, SpecRepo: "o/spec", MaxConcurrent: 3},
		Spec: e.spec, Dev: e.dev, AI: e.ai, WS: e.ws, Draft: e.draft}
	return e
}

func (e *env) run() (*Report, error) { return e.node.Run(context.Background()) }

func (e *env) hash(id string) string {
	e.t.Helper()
	hs, err := ComputeHashes(e.root, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return hs.Full // 세션이 본 스펙 버전 표시(스펙의 어떤 파일이 바뀌어도 달라진다)
}

// contractHash는 티켓 마커에 쓰는 계약 해시다.
func (e *env) contractHash(id string) string {
	e.t.Helper()
	hs, err := ComputeHashes(e.root, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return hs.Contract
}

// ticket은 개발 저장소의 티켓 이슈를 만든다.
func (e *env) ticket(num int, id, state string, extraLabels ...string) github.Issue {
	is := github.Issue{Number: num, Title: "[" + id + "]", State: state,
		Labels: append([]string{LabelTicket, "req:" + id}, extraLabels...),
		Body:   TicketBody(core.Requirement{ID: id, Title: "t"}, e.contractHash(id), "o/spec")}
	e.dev.issues = append(e.dev.issues, is)
	return is
}

func (e *env) openPR(id, sha string) github.PR {
	pr := github.PR{Number: 7, Head: Branch(id), SHA: sha, Draft: true, State: "OPEN"}
	e.dev.prs = append(e.dev.prs, pr)
	return pr
}

func sessionOK(hash string) string {
	return fmt.Sprintf("구현 세션 completed · 비용 $0.50\n\n%s\n%s", github.MarkerSessionOK, SpecMarker(hash))
}
func sessionLimit(hash string) string {
	return fmt.Sprintf("구현 세션 turn-limit · 비용 $0.50\n\n%s\n%s", github.MarkerTurnLimit, SpecMarker(hash))
}
func sessionAsked(hash string) string {
	return fmt.Sprintf("구현 세션 completed · 비용 $0.10\n\n%s\n%s", MarkerAsked, SpecMarker(hash))
}

func completed(out string) ai.Result {
	return ai.Result{Outcome: ai.Completed, Output: out, CostUSD: 0.4}
}

const noFindings = "```json\n{\"findings\":[]}\n```"

func review(sha string, fs ...specdrive.Finding) string { return specdrive.FormatReview(sha, fs, 0.1) }

func blocker(issue string) specdrive.Finding {
	return specdrive.Finding{Where: "x.go:1", Issue: issue, Severity: specdrive.SeverityBlocker}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func noSessions(e *env, why string) {
	e.ai.handler = func(ai.Session) ai.Result { e.t.Fatal(why); return ai.Result{} }
}

// ---- 티켓 ----

func TestTicketsAreCreatedOnlyForConfirmedRequirements(t *testing.T) {
	e := newEnv(t, []string{"A"}, core.Requirement{ID: "B", Title: "아직 확정 전"})
	e.node.Cfg.MaxConcurrent = -1 // 착수는 막고 티켓 생성만 본다
	noSessions(e, "착수하면 안 됨")
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 {
		t.Fatalf("확정된 A의 티켓 1개만 생성돼야 함: %+v", e.dev.created)
	}
	c := e.dev.created[0]
	if !strings.Contains(c.Title, "[A]") || !contains(c.Labels, LabelTicket) || !contains(c.Labels, "req:A") {
		t.Errorf("티켓: %+v", c)
	}
	if h, ok := TicketSpecHash(c.Body); !ok || h != e.contractHash("A") {
		t.Errorf("티켓 본문에 현재 스펙 해시가 있어야 함: %q", c.Body)
	}
	if !strings.Contains(strings.Join(rep.Actions, "\n"), "티켓 #") {
		t.Errorf("리포트: %v", rep.Actions)
	}
}

func TestNoNewTicketWhenOpenOrAlreadyImplementedWithSameSpec(t *testing.T) {
	for name, state := range map[string]string{"열린 티켓": "OPEN", "같은 스펙으로 구현 완료(닫힘)": "CLOSED"} {
		e := newEnv(t, []string{"A"})
		e.node.Cfg.MaxConcurrent = -1
		e.ticket(5, "A", state)
		noSessions(e, "착수하면 안 됨")
		if _, err := e.run(); err != nil {
			t.Fatal(err)
		}
		if len(e.dev.created) != 0 {
			t.Errorf("%s: 티켓이 중복 생성됨: %+v", name, e.dev.created)
		}
	}
}

func TestReimplementationTicketWhenSpecChangedAfterClose(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.node.Cfg.MaxConcurrent = -1
	old := e.ticket(5, "A", "CLOSED")
	// 구현 완료 후 스펙이 재확정돼 내용이 바뀐다.
	writeSpec(t, e.root, "A", map[string]string{"contract.md": "POST /auth/logout (v2)"})
	noSessions(e, "착수하면 안 됨")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 {
		t.Fatalf("스펙이 바뀌면 재구현 티켓이 하나 생겨야 함: %+v (이전 #%d)", e.dev.created, old.Number)
	}
	if h, _ := TicketSpecHash(e.dev.created[0].Body); h != e.contractHash("A") || h == func() string { x, _ := TicketSpecHash(old.Body); return x }() {
		t.Error("새 티켓은 바뀐 스펙의 해시를 가져야 함")
	}
}

func TestNonContractSpecChangesDoNotCreateReimplementationTickets(t *testing.T) {
	for name, change := range map[string]map[string]string{
		"E2E만 바뀜":   {"e2e/logout_test.go": "package e2e // 보강"},
		"결정 기록만 바뀜": {"decisions.md": "| 만료 | 401 |"},
	} {
		e := newEnv(t, []string{"A"})
		e.node.Cfg.MaxConcurrent = -1
		e.ticket(5, "A", "CLOSED")
		writeSpec(t, e.root, "A", change)
		noSessions(e, "착수하면 안 됨")
		if _, err := e.run(); err != nil {
			t.Fatal(err)
		}
		if len(e.dev.created) != 0 {
			t.Errorf("%s: 계약이 그대로면 재구현 티켓을 만들면 안 됨(E2E는 audit이 현재 구현에 다시 돌린다): %+v", name, e.dev.created)
		}
	}
}

func TestLegacyTicketWithFullSpecHashStaysCurrentWhileSpecIsUnchanged(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.node.Cfg.MaxConcurrent = -1
	// 이행 전 티켓: 마커가 스펙 전체 해시다.
	e.dev.issues = append(e.dev.issues, github.Issue{Number: 5, State: "CLOSED", Labels: []string{LabelTicket, "req:A"},
		Body: TicketBody(core.Requirement{ID: "A", Title: "t"}, e.hash("A"), "o/spec")})
	noSessions(e, "착수하면 안 됨")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 0 {
		t.Errorf("이행 전 티켓이 있는 상태에서 재구현 티켓이 쏟아지면 안 됨: %+v", e.dev.created)
	}
}

// ---- 착수 ----

func TestStartImplementationOpensDraftPRAndSnapshotsSpec(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.ai.handler = func(ai.Session) ai.Result { return completed("구현 끝") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 1 {
		t.Fatalf("구현 세션이 1개여야 함: %d", len(e.ai.sessions))
	}
	s := e.ai.sessions[0]
	if s.MaxTurns != 100 || s.PermissionMode != "acceptEdits" {
		t.Errorf("세션 설정: %+v", s)
	}
	for _, frag := range []string{".uroboros/spec/specs/A/contract.md", "티켓: #5", "스펙 결함", "자주", "빌드 산출물(바이너리)은 커밋하지 않는다"} {
		if !strings.Contains(s.Prompt, frag) {
			t.Errorf("프롬프트에 %q 없음", frag)
		}
	}
	if !contains(s.AllowedTools, "Bash(go test:*)") || !contains(s.AllowedTools, "Edit") {
		t.Errorf("구현 도구: %v", s.AllowedTools)
	}
	for _, tool := range s.AllowedTools {
		if strings.Contains(tool, "push") || tool == "Bash" {
			t.Errorf("push·무제한 Bash는 허용하면 안 됨(push는 코드가 한다): %s", tool)
		}
	}
	if e.draft.syncs != 2 {
		t.Errorf("draft 동기화는 시작+종료 2회: %d", e.draft.syncs)
	}
	if !contains(e.dev.labeled[11], "req:A") {
		t.Errorf("PR에 req 라벨: %v", e.dev.labeled[11])
	}
	if c := strings.Join(e.dev.ticketCmt[5], "\n"); !strings.Contains(c, "#11") {
		t.Errorf("티켓에 PR 링크 코멘트가 없음: %q", c)
	}
	cm := strings.Join(e.dev.prCmt[11], "\n")
	if !strings.Contains(cm, github.MarkerSessionOK) || !strings.Contains(cm, SpecMarker(e.hash("A"))) || !strings.Contains(cm, "$0.40") {
		t.Errorf("세션 결과·스펙 해시·비용 기록: %q", cm)
	}
	dir := e.ws.dirs[Branch("A")]
	if b, err := os.ReadFile(filepath.Join(dir, ".uroboros", "spec", "specs", "A", "contract.md")); err != nil || string(b) != "POST /auth/logout" {
		t.Errorf("스펙 스냅샷이 워크트리에 없음: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".uroboros", ".gitignore")); strings.TrimSpace(string(b)) != "*" {
		t.Error("스냅샷이 커밋되지 않도록 .gitignore가 있어야 함")
	}
}

func TestSpecDefectQuestionGoesToSpecRepoAndStopsWork(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.ai.handler = func(s ai.Session) ai.Result {
		p := filepath.Join(s.Dir, specdrive.QuestionFile)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("# 계약과 인수 조건이 모순\ncontract.md 12행과 acceptance.md AC-3"), 0o644)
		return completed("질문함")
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.spec.created) != 1 {
		t.Fatalf("질문은 스펙 저장소에 올라가야 함: %+v", e.spec.created)
	}
	q := e.spec.created[0]
	if !strings.Contains(q.Title, "[질문] A:") || !strings.Contains(q.Title, "계약과 인수 조건이 모순") ||
		!contains(q.Labels, github.LabelQuestion) || !contains(q.Labels, "req:A") {
		t.Errorf("질문 이슈: %+v", q)
	}
	for _, d := range e.dev.created {
		if contains(d.Labels, github.LabelQuestion) {
			t.Error("스펙 결함 질문이 개발 저장소에 올라감")
		}
	}
	cm := strings.Join(e.dev.prCmt[11], "\n")
	if !strings.Contains(cm, MarkerAsked) || strings.Contains(cm, github.MarkerSessionOK) {
		t.Errorf("질문으로 멈춘 세션은 '미완료(asked)'로 기록돼야 함: %q", cm)
	}
	if _, err := os.Stat(filepath.Join(e.ws.dirs[Branch("A")], specdrive.QuestionFile)); !os.IsNotExist(err) {
		t.Error("질문 파일이 커밋 전에 지워지지 않음")
	}
}

func TestOpenSpecQuestionBlocksStart(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.spec.open = []github.Issue{{Number: 3, State: "OPEN", Labels: []string{github.LabelQuestion, "req:A"}}}
	noSessions(e, "스펙 결함 질문 대기 중인데 세션이 시작됨")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
}

func TestDemotedRequirementIsNotStarted(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	cat, _ := core.Load(filepath.Join(e.root, specdrive.CatalogFile))
	if err := cat.Transition("A", core.Reconfirm, core.SpecDrive, core.Human); err != nil {
		t.Fatal(err)
	}
	cat.Save(filepath.Join(e.root, specdrive.CatalogFile))
	noSessions(e, "재확정 대기 중인 스펙을 구현하면 안 됨")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
}

func TestBugTicketsAreStartedFirst(t *testing.T) {
	e := newEnv(t, []string{"A", "B"}) // 우선순위: A=1, B=2
	e.node.Cfg.MaxConcurrent = 1
	e.ticket(5, "A", "OPEN")
	e.ticket(6, "B", "OPEN", LabelBug)
	e.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 1 || !strings.Contains(e.ai.sessions[0].Prompt, "ID: B") {
		t.Errorf("버그 티켓(B)이 우선순위가 높은 A보다 먼저 착수돼야 함")
	}
}

func TestPriorityOrderAndOneTicketPerRequirement(t *testing.T) {
	e := newEnv(t, []string{"A", "B"})
	e.node.Cfg.MaxConcurrent = 5
	e.ticket(8, "A", "OPEN")
	e.ticket(5, "A", "OPEN") // 같은 요구사항의 중복 티켓 → 번호가 작은 것 하나만
	e.ticket(6, "B", "OPEN")
	var order []string
	e.ai.handler = func(s ai.Session) ai.Result {
		order = append(order, strings.TrimSpace(strings.SplitN(strings.SplitN(s.Prompt, "- ID: ", 2)[1], "\n", 2)[0]))
		return completed("")
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "A,B" {
		t.Errorf("요구사항당 한 번, 우선순위 순서여야 함: %v", order)
	}
	if !strings.Contains(e.ai.sessions[0].Prompt, "티켓: #5") {
		t.Error("중복 티켓 중 번호가 작은 것을 써야 함")
	}
}

func TestConcurrencyCapCountsOpenImplementationPRs(t *testing.T) {
	e := newEnv(t, []string{"A", "B"})
	e.node.Cfg.MaxConcurrent = 1
	e.ticket(5, "A", "OPEN")
	e.ticket(6, "B", "OPEN")
	e.openPR("A", "s1")
	h := e.hash("A")
	e.dev.prComments[7] = []string{sessionOK(h), review("s1")} // A는 리뷰 통과, 사람 병합 대기
	noSessions(e, "한도가 찼는데 새 구현이 시작됨")
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rep.Actions, "\n"), "병합 대기") {
		t.Errorf("병합 대기로 기록: %v", rep.Actions)
	}
}

// ---- 열린 PR 진행 ----

func TestIncompleteSessionContinuesOnSameBranch(t *testing.T) {
	for name, marker := range map[string]func(string) string{"턴 한도": sessionLimit, "스펙 질문 답변 후": sessionAsked} {
		e := newEnv(t, []string{"A"})
		e.ticket(5, "A", "OPEN")
		e.openPR("A", "s1")
		e.dev.prComments[7] = []string{marker(e.hash("A"))}
		e.ai.handler = func(ai.Session) ai.Result { return completed("") }
		if _, err := e.run(); err != nil {
			t.Fatal(err)
		}
		if len(e.ai.sessions) != 1 || !strings.Contains(e.ai.sessions[0].Prompt, "이전 세션이 중단되었다") {
			t.Errorf("%s: 이어서 구현 세션이어야 함", name)
		}
		if !strings.Contains(e.ai.sessions[0].Prompt, "티켓: #5") {
			t.Errorf("%s: 열린 PR을 이어갈 때도 실제 티켓 번호가 프롬프트에 있어야 함", name)
		}
	}
}

func TestCompletedSessionWithoutReviewGetsReviewed(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s1")
	e.dev.prComments[7] = []string{sessionOK(e.hash("A"))}
	e.ai.handler = func(ai.Session) ai.Result { return completed(noFindings) }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.dev.ready) != 1 || !contains(e.dev.labeled[7], LabelGatePassed) {
		t.Errorf("차단 지적이 없으면 ready+gate-passed: ready=%v labels=%v", e.dev.ready, e.dev.labeled[7])
	}
	s := e.ai.sessions[0]
	if s.PermissionMode == "acceptEdits" || contains(s.AllowedTools, "Edit") || contains(s.AllowedTools, "Write") {
		t.Errorf("리뷰 세션은 읽기 전용이어야 함: %+v", s)
	}
	if !contains(s.AllowedTools, "Bash(git diff:*)") || !strings.Contains(s.Prompt, "git diff origin/main...HEAD") {
		t.Error("리뷰는 git diff로 변경을 읽어야 함")
	}
}

func TestReviewBlockersLabelNeedsReworkAndRevokeGatePassed(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	pr := e.openPR("A", "s2")
	pr.Labels = []string{LabelGatePassed}
	e.dev.prs = []github.PR{pr}
	e.dev.prComments[7] = []string{sessionOK(e.hash("A")), review("s1")} // 이전 커밋은 통과였다
	e.ai.handler = func(ai.Session) ai.Result {
		return completed("```json\n{\"findings\":[{\"where\":\"a.go:3\",\"issue\":\"계약과 다른 상태코드\",\"severity\":\"blocker\"}]}\n```")
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.dev.ready) != 0 || !contains(e.dev.labeled[7], LabelNeedsRework) || !contains(e.dev.removed[7], LabelGatePassed) {
		t.Errorf("ready=%v labeled=%v removed=%v", e.dev.ready, e.dev.labeled[7], e.dev.removed[7])
	}
}

func TestReworkReceivesOnlyBlockers(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s1")
	e.dev.prComments[7] = []string{sessionOK(e.hash("A")), review("s1",
		blocker("차단-상태코드 불일치"),
		specdrive.Finding{Where: "y.go", Issue: "참고-이름 개선", Severity: specdrive.SeverityNote})}
	e.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	p := e.ai.sessions[0].Prompt
	if !strings.Contains(p, "차단-상태코드 불일치") || strings.Contains(p, "참고-이름 개선") {
		t.Error("재작업에는 차단 지적만 전달해야 함")
	}
}

func TestInterruptedReworkKeepsReceivingBlockers(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s2")
	h := e.hash("A")
	// 리뷰 → 재작업 세션이 턴 한도로 중단. 지적을 잊고 처음부터 이어쓰면 안 된다.
	e.dev.prComments[7] = []string{sessionOK(h), review("s1", blocker("차단-미해결")), sessionLimit(h)}
	e.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if p := e.ai.sessions[0].Prompt; !strings.Contains(p, "차단-미해결") {
		t.Error("중단된 재작업을 이어갈 때 리뷰의 차단 지적이 전달돼야 함")
	}
}

func TestNewCommitAfterReworkIsReviewedAgain(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s2") // 재작업으로 커밋이 바뀜
	h := e.hash("A")
	e.dev.prComments[7] = []string{sessionOK(h), review("s1", blocker("x")), sessionOK(h)}
	e.ai.handler = func(s ai.Session) ai.Result {
		if !strings.Contains(s.Prompt, "구현 리뷰어") {
			t.Error("새 커밋은 리뷰 세션이어야 함")
		}
		return completed(noFindings)
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.dev.ready) != 1 {
		t.Error("재작업 후 차단 지적이 없으면 ready")
	}
}

func TestNotesOnlyReviewWaitsForHumanWithoutRework(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s1")
	e.dev.prComments[7] = []string{sessionOK(e.hash("A")), review("s1",
		specdrive.Finding{Where: "a", Issue: "참고", Severity: specdrive.SeverityNote})}
	noSessions(e, "참고만 있는데 세션이 돎")
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rep.Actions, "\n"), "병합 대기") {
		t.Errorf("병합 대기: %v", rep.Actions)
	}
}

func TestUnparsableReviewIsNotTreatedAsPass(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s1")
	e.dev.prComments[7] = []string{sessionOK(e.hash("A"))}
	e.ai.handler = func(ai.Session) ai.Result { return completed("문제 없어 보입니다") }
	if _, err := e.run(); err == nil {
		t.Error("형식 위반 리뷰가 오류로 보고되지 않음")
	}
	if len(e.dev.ready) != 0 || len(e.dev.prCmt[7]) != 0 {
		t.Error("형식 위반 리뷰를 통과로 처리함")
	}
}

func TestSpecChangeWhileImplementedTriggersRework(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s1")
	// 세션은 옛 스펙(해시 old)을 보고 구현했고 리뷰도 통과했지만, 그 뒤 스펙이 재확정돼 바뀌었다.
	e.dev.prComments[7] = []string{sessionOK("oldhash0000000000"), review("s1")}
	e.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 1 || !strings.Contains(e.ai.sessions[0].Prompt, "스펙이 바뀌었다") {
		t.Fatalf("스펙이 바뀌었으면 통과한 PR도 새 스펙 반영 세션이 돌아야 함")
	}
	if cm := strings.Join(e.dev.prCmt[7], "\n"); !strings.Contains(cm, SpecMarker(e.hash("A"))) {
		t.Error("새 세션이 본 스펙 해시가 기록돼야 함(같은 변경을 반복 처리하지 않는다)")
	}
}

func TestDemotedRequirementPausesOpenPR(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s1")
	e.dev.prComments[7] = []string{sessionLimit(e.hash("A"))}
	cat, _ := core.Load(filepath.Join(e.root, specdrive.CatalogFile))
	cat.Transition("A", core.Reconfirm, core.SpecDrive, core.Human)
	cat.Save(filepath.Join(e.root, specdrive.CatalogFile))
	noSessions(e, "재확정 대기 중인 요구사항의 PR을 진행함")
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rep.Actions, "\n"), "재확정") {
		t.Errorf("재확정 대기로 기록: %v", rep.Actions)
	}
}

func TestSpecQuestionPausesOpenPR(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s1")
	e.dev.prComments[7] = []string{sessionAsked(e.hash("A"))}
	e.spec.open = []github.Issue{{Number: 3, State: "OPEN", Labels: []string{github.LabelQuestion, "req:A"}}}
	noSessions(e, "스펙 질문 대기 중인데 PR을 진행함")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
}

// ---- 에스컬레이션 ----

func TestRepeatedTurnLimitsEscalateButQuestionsDoNot(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s1")
	h := e.hash("A")
	for i := 0; i < 10; i++ {
		e.dev.prComments[7] = append(e.dev.prComments[7], sessionLimit(h))
	}
	noSessions(e, "need-human 이후 세션이 돎")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if !contains(e.dev.labeled[7], github.LabelNeedHuman) {
		t.Errorf("연속 10회 턴 한도는 need-human: %v", e.dev.labeled[7])
	}

	// 질문으로 멈춘 세션은 몇 번이든 need-human으로 세지 않는다(질문 횟수에 상한이 없다).
	e2 := newEnv(t, []string{"A"})
	e2.ticket(5, "A", "OPEN")
	e2.openPR("A", "s1")
	for i := 0; i < 12; i++ {
		e2.dev.prComments[7] = append(e2.dev.prComments[7], sessionAsked(h))
	}
	e2.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e2.run(); err != nil {
		t.Fatal(err)
	}
	if contains(e2.dev.labeled[7], github.LabelNeedHuman) {
		t.Error("질문 횟수는 need-human 사유가 아님")
	}
}

func TestRepeatedBlockerReviewsEscalate(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s9")
	h := e.hash("A")
	for i := 0; i < 5; i++ {
		e.dev.prComments[7] = append(e.dev.prComments[7], sessionOK(h), review("s", blocker("계속 남음")))
	}
	noSessions(e, "진전 없는 재작업이 계속됨")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if !contains(e.dev.labeled[7], github.LabelNeedHuman) {
		t.Error("차단 지적 연속 5회는 need-human")
	}
}

func TestNeedHumanPRIsSkipped(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	pr := e.openPR("A", "s1")
	pr.Labels = []string{github.LabelNeedHuman}
	e.dev.prs = []github.PR{pr}
	noSessions(e, "need-human PR에 세션이 돎")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
}

// 리뷰 → 재작업 중 스펙 결함 질문 → 사람 답변 후: 리뷰를 다시 돌리지 말고 재작업을 이어가야 한다.
// 이 구분이 없으면(질문 마커를 미완료로 보지 않으면) 미완성 코드가 그대로 재리뷰된다.
func TestQuestionDuringReworkResumesReworkWithBlockers(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.openPR("A", "s2")
	h := e.hash("A")
	e.dev.prComments[7] = []string{sessionOK(h), review("s1", blocker("차단-해결해야 함")), sessionAsked(h)}
	e.ai.handler = func(s ai.Session) ai.Result {
		if strings.Contains(s.Prompt, "구현 리뷰어") {
			t.Error("질문으로 멈춘 재작업을 이어가야지, 미완성 코드를 재리뷰하면 안 됨")
		}
		return completed("")
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 1 || !strings.Contains(e.ai.sessions[0].Prompt, "차단-해결해야 함") {
		t.Error("이어가는 재작업에 리뷰의 차단 지적이 전달돼야 함")
	}
}

// 버그 티켓의 본문(실패한 테스트·출력·원인 분석)이 구현 세션에 전달돼야 한다.
// 세션은 GitHub을 읽을 수 없어서, 전달하지 않으면 무엇을 고칠지 모른 채 시작한다.
func TestBugTicketBodyReachesImplementationSession(t *testing.T) {
	e := newEnv(t, []string{"A"})
	bug := e.ticket(5, "A", "OPEN", LabelBug)
	_ = bug
	e.dev.issues[len(e.dev.issues)-1].Body = "## 현상\n실패한 테스트: TestAC12_WrongAttemptExtendsLock\n원인 분석: login.go:88 에서 잠금 만료를 갱신하지 않는다\n" + TicketMarker(e.hash("A"))
	e.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	p := e.ai.sessions[0].Prompt
	for _, frag := range []string{"TestAC12_WrongAttemptExtendsLock", "login.go:88", "버그 티켓 #5", "추정"} {
		if !strings.Contains(p, frag) {
			t.Errorf("버그 티켓 내용이 프롬프트에 없음(%q)", frag)
		}
	}
}

func TestPlainTicketAddsNoBugContext(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e.ai.sessions[0].Prompt, "버그 티켓 #") {
		t.Error("일반 구현 티켓에 버그 안내가 붙음")
	}
}

// 버그 수정 중 세션이 중단돼 이어갈 때도 버그 내용을 다시 받아야 한다(세션은 stateless).
func TestInterruptedBugFixKeepsReceivingBugContext(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN", LabelBug)
	e.dev.issues[len(e.dev.issues)-1].Body = "버그 내용-TestAC9\n" + TicketMarker(e.hash("A"))
	e.openPR("A", "s1")
	e.dev.prComments[7] = []string{sessionLimit(e.hash("A"))}
	e.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.ai.sessions[0].Prompt, "버그 내용-TestAC9") {
		t.Error("이어서 구현할 때도 버그 티켓 내용이 전달돼야 함")
	}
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
		e := newEnv(t, []string{"A"})
		var events []string
		e.node.WS = &cleanerWS{fakeWS: e.ws, tip: tc.tip, events: &events}
		e.ticket(5, "A", "OPEN")
		e.dev.mergedPRs = []github.PR{{Head: "dev/A", SHA: "c1", Number: 1}}
		e.ai.handler = func(ai.Session) ai.Result { return completed("") }
		rep, err := e.run()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		joinedEvents := strings.Join(events, ",")
		if tc.wantCleared {
			if !strings.HasPrefix(joinedEvents, "delete dev/A,checkout dev/A") {
				t.Errorf("%s: 정리가 체크아웃보다 먼저여야 함: %s", name, joinedEvents)
			}
			if !strings.Contains(strings.Join(rep.Actions, "\n"), "옛 브랜치") {
				t.Errorf("%s: 정리를 리포트에 남겨야 함: %v", name, rep.Actions)
			}
		} else if strings.Contains(joinedEvents, "delete") {
			t.Errorf("%s: 새 커밋이 있는 브랜치를 지우면 사람의 작업을 잃는다: %s", name, joinedEvents)
		}
		if !strings.Contains(joinedEvents, "checkout dev/A") {
			t.Errorf("%s: 체크아웃은 항상 진행돼야 함: %s", name, joinedEvents)
		}
	}
}

func TestPromptTellsSessionToTrustCurrentPlanOverStaleAnswers(t *testing.T) {
	e := newEnv(t, []string{"A"})
	e.ticket(5, "A", "OPEN")
	e.spec.closed = []github.Issue{{Number: 3, Title: "[질문] A: 잠금", State: "CLOSED", Labels: []string{github.LabelQuestion, "req:A"}}}
	e.spec.cmts[3] = []string{"기본값은 기획서대로 15분"}
	e.ai.handler = func(ai.Session) ai.Result { return completed("") }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	p := e.ai.sessions[0].Prompt
	for _, frag := range []string{
		".uroboros/spec/plan/", // 기획서 원문 경로
		"기획서 원문 > 스펙(계약·인수 조건) > 사람의 이전 답변", // 우선순위
		"현재 기획서가 우선", // 낡은 답변 처리
		"기획서 원문 > 스펙",
	} {
		if !strings.Contains(p, frag) {
			t.Errorf("프롬프트에 %q 없음", frag)
		}
	}
}
