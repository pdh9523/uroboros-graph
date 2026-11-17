package upstream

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

type created struct {
	Title, Body string
	Labels      []string
}

type fakeHub struct {
	open, closed []github.Issue
	prs          []github.PR
	mergedPRs    []github.PR
	prComments   map[int][]string
	issueCmts    map[int][]string
	issues       []created
	commented    map[int][]string
	labeled      map[int][]string
	removed      map[int][]string
	ready        []int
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
	h.issues = append(h.issues, created{title, body, labels})
	return fmt.Sprintf("https://x/issues/%d", 100+len(h.issues)), nil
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
	handler  func(ai.Session) ai.Result
}

func (f *fakeAI) Run(_ context.Context, s ai.Session) (ai.Result, error) {
	f.sessions = append(f.sessions, s)
	return f.handler(s), nil
}

// fakeWS는 병합 대상(root)의 파일을 워크트리로 복사해 준다(기획서와 카탈로그를 세션이 읽는 것을 흉내).
type fakeWS struct {
	root, tmp string
	n         int
	dirs      []string
	prepare   func(dir string) // 이어받는 브랜치의 상태를 만든다
}

func (w *fakeWS) Checkout(context.Context, string) (string, bool, func(), error) {
	w.n++
	dir := filepath.Join(w.tmp, fmt.Sprintf("wt-%d", w.n))
	if err := copyDir(w.root, dir); err != nil {
		return "", false, nil, err
	}
	if w.prepare != nil {
		w.prepare(dir)
	}
	w.dirs = append(w.dirs, dir)
	return dir, w.prepare != nil, func() {}, nil
}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		t := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(t, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(t, b, 0o644)
	})
}

type fakeDraft struct{ syncs int }

func (d *fakeDraft) Sync(context.Context, ai.DraftSpec) (string, error) {
	d.syncs++
	return "https://x/pull/11", nil
}

// ---- 환경 ----

type env struct {
	t     *testing.T
	root  string
	hub   *fakeHub
	ai    *fakeAI
	ws    *fakeWS
	draft *fakeDraft
	node  *Node
}

// newEnv는 baseCat(A,B 확정·C 확정 전, 기준점 = 옛 해시)과 plan/ 아래 현재 기획서를 가진 스펙 저장소를 만든다.
// 현재 기획서는 기준점과 같게(변경 없음) 만들어 두고, 각 테스트가 필요한 만큼 바꾼다.
func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	cat, _ := baseCat(t)
	for _, f := range []string{"login", "logout", "search"} {
		writePlan(t, root, "plan/"+f+".md", "내용-"+f)
	}
	plans, err := HashPlans(root, "plan")
	if err != nil {
		t.Fatal(err)
	}
	cat.SetBaseline(plans) // 지금 기획서가 곧 기준점: 변경 없음
	if err := cat.Save(filepath.Join(root, CatalogFile)); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, root: root, hub: newHub(), ai: &fakeAI{}, ws: &fakeWS{root: root, tmp: t.TempDir()}, draft: &fakeDraft{}}
	e.node = &Node{Cfg: Config{Root: root}, Hub: e.hub, AI: e.ai, WS: e.ws, Draft: e.draft}
	return e
}

func (e *env) run() (*Report, error)           { return e.node.Run(context.Background()) }
func (e *env) changePlan(name, content string) { writePlan(e.t, e.root, "plan/"+name+".md", content) }
func joined(r *Report) string                  { return strings.Join(r.Actions, "\n") }

func completed() ai.Result { return ai.Result{Outcome: ai.Completed, Output: "done", CostUSD: 0.3} }

// writeProposal은 세션이 하는 일(제안 파일 쓰기)을 흉내 낸다.
func writeProposal(t *testing.T, dir, json string) {
	t.Helper()
	p := filepath.Join(dir, ProposalFile)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(json), 0o644); err != nil {
		t.Fatal(err)
	}
}

func loadCat(t *testing.T, dir string) *core.Catalog {
	t.Helper()
	c, err := core.Load(filepath.Join(dir, CatalogFile))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func noSessions(e *env, why string) {
	e.ai.handler = func(ai.Session) ai.Result { e.t.Fatal(why); return ai.Result{} }
}

func (e *env) catPR(sha string) github.PR {
	pr := github.PR{Number: 7, Head: Branch, SHA: sha, Draft: true, State: "OPEN"}
	e.hub.prs = append(e.hub.prs, pr)
	return pr
}

// ---- 변경 감지 ----

func TestNoPlanChangeEndsWithoutCallingAI(t *testing.T) {
	e := newEnv(t)
	noSessions(e, "기획서가 안 바뀌었는데 AI를 부름")
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joined(rep), "기획서 변경 없음") {
		t.Errorf("리포트: %v", rep.Actions)
	}
	if e.draft.syncs != 0 || len(e.ws.dirs) != 0 {
		t.Error("변경이 없으면 PR도 워크트리도 만들면 안 됨")
	}
}

func TestPlanChangeOpensDraftPRAndAppliesProposal(t *testing.T) {
	e := newEnv(t)
	e.changePlan("profile", "새 화면") // 새 기획서
	e.ai.handler = func(s ai.Session) ai.Result {
		writeProposal(t, s.Dir, `{"register":[{"id":"PROFILE-1","title":"프로필 조회","priority":3,"dependsOn":[],"sources":["plan/profile.md"]}],"notes":"신규 화면"}`)
		return completed()
	}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if e.draft.syncs != 2 {
		t.Errorf("draft 동기화는 시작+종료 2회: %d", e.draft.syncs)
	}
	if !hasLabel(e.hub.labeled[11], "req:_upstream") {
		t.Errorf("PR 라벨: %v", e.hub.labeled[11])
	}
	s := e.ai.sessions[0]
	for _, frag := range []string{"추가됨: plan/profile.md", "A [confirmed]", ProposalFile} {
		if !strings.Contains(s.Prompt, frag) {
			t.Errorf("프롬프트에 %q 없음", frag)
		}
	}
	if contains(s.AllowedTools, "Edit") || contains(s.AllowedTools, "Bash") {
		t.Errorf("제안 세션 도구: %v", s.AllowedTools)
	}
	for _, tool := range s.AllowedTools {
		if strings.Contains(tool, "push") || tool == "Bash" {
			t.Errorf("push·무제한 Bash는 안 됨: %s", tool)
		}
	}

	// 카탈로그는 AI가 아니라 코드가 만든다.
	dir := e.ws.dirs[0]
	cat := loadCat(t, dir)
	if r, ok := cat.Get("PROFILE-1"); !ok || r.Status != core.Registered {
		t.Fatalf("새 요구사항이 registered로 등록돼야 함: %+v", r)
	}
	plans, _ := HashPlans(dir, "plan")
	if !SameHashes(cat.SourceHashes, plans) {
		t.Error("PR의 카탈로그에 새 기준점이 들어가야 함(병합되는 순간 기준점이 이동한다)")
	}
	if _, err := os.Stat(filepath.Join(dir, ProposalFile)); !os.IsNotExist(err) {
		t.Error("제안 파일이 커밋 전에 지워지지 않음")
	}
	// 병합 대상(main)의 카탈로그는 아직 그대로다. 사람이 PR을 병합하기 전까지 기준점이 움직이면 안 된다.
	if mainCat := loadCat(t, e.root); mainCat.SourceHashes["plan/profile.md"] != "" {
		t.Error("main의 기준점이 PR 병합 전에 바뀜")
	}
	cm := strings.Join(e.hub.commented[11], "\n")
	if !strings.Contains(cm, "PROFILE-1") || !strings.Contains(cm, "uroboros:proposal data=") || !strings.Contains(cm, github.MarkerSessionOK) {
		t.Errorf("제안 요약·마커·세션 결과 코멘트: %s", cm)
	}
	if !strings.Contains(joined(rep), "제안 적용") {
		t.Errorf("리포트: %v", rep.Actions)
	}
}

func TestChangedPlanForcesDecisionOnConfirmedRequirement(t *testing.T) {
	e := newEnv(t)
	e.changePlan("login", "로그인 정책이 바뀜") // 확정된 A의 근거가 바뀜
	// 1) AI가 판단을 빠뜨리면 코드가 거부한다 — 낡은 계약이 조용히 남는 것을 막는다.
	e.ai.handler = func(s ai.Session) ai.Result { writeProposal(t, s.Dir, `{}`); return completed() }
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	dir := e.ws.dirs[0]
	if status := func() core.Status { r, _ := loadCat(t, dir).Get("A"); return r.Status }(); status != core.Confirmed {
		t.Errorf("거부된 제안이 카탈로그를 바꿈: %v", status)
	}
	plans, _ := HashPlans(dir, "plan")
	if SameHashes(loadCat(t, dir).SourceHashes, plans) {
		t.Error("거부됐는데 기준점이 움직임 — 반영 안 된 변경이 기준점에 묻힌다")
	}
	cm := strings.Join(e.hub.commented[11], "\n")
	if !strings.Contains(cm, "검증에서 거부") || !strings.Contains(cm, "A(confirmed)") || !strings.Contains(cm, "uroboros:proposal-problems") {
		t.Errorf("위반 코멘트: %s", cm)
	}
	if !strings.Contains(joined(rep), "거부됨") {
		t.Errorf("리포트: %v", rep.Actions)
	}

	// 2) 다음 사이클: 거부 이유를 프롬프트로 받아 완전한 제안을 다시 쓴다.
	e.hub.prs = nil
	e.catPR("s1")
	e.hub.prComments[7] = e.hub.commented[11]
	e.ws.prepare = func(d string) { copyDir(dir, d) } // 브랜치 상태(미적용)를 이어받는다
	e.ai.handler = func(s ai.Session) ai.Result {
		if !strings.Contains(s.Prompt, "직전 제안이 거부된 이유") || !strings.Contains(s.Prompt, "A(confirmed)") {
			t.Error("거부 이유가 프롬프트로 전달돼야 함")
		}
		writeProposal(t, s.Dir, `{"demote":[{"id":"A","reason":"정책 변경"},{"id":"B","reason":"선행 계약 변경"}]}`)
		return completed()
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	cat := loadCat(t, e.ws.dirs[len(e.ws.dirs)-1])
	for _, id := range []string{"A", "B"} {
		if r, _ := cat.Get(id); r.Status != core.Reconfirm {
			t.Errorf("%s: %v", id, r.Status)
		}
	}
}

func TestQuestionFileBecomesIssueAndPausesEverything(t *testing.T) {
	e := newEnv(t)
	e.changePlan("profile", "모호한 기획")
	e.ai.handler = func(s ai.Session) ai.Result {
		p := filepath.Join(s.Dir, specdrive.QuestionFile)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("# 프로필 화면을 하나로 볼지 둘로 볼지\n기획서가 말하지 않는다"), 0o644)
		return completed()
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.hub.issues) != 1 {
		t.Fatalf("질문 이슈 1개: %+v", e.hub.issues)
	}
	q := e.hub.issues[0]
	if !strings.Contains(q.Title, "[질문] 기획서 반영:") || !contains(q.Labels, github.LabelQuestion) || !contains(q.Labels, "req:_upstream") {
		t.Errorf("질문 이슈: %+v", q)
	}
	if r, ok := loadCat(t, e.ws.dirs[0]).Get("PROFILE-1"); ok {
		t.Errorf("질문이 남았는데 제안이 적용됨: %+v", r)
	}
	if !strings.Contains(strings.Join(e.hub.commented[11], ""), markerAsked) {
		t.Error("질문으로 멈춘 세션은 asked 마커")
	}

	// 질문이 열려 있는 동안: 열린 PR도, 새 PR 시작도 멈춘다.
	e2 := newEnv(t)
	e2.changePlan("profile", "x")
	e2.hub.open = []github.Issue{{Number: 3, State: "OPEN", Labels: []string{github.LabelQuestion, "req:_upstream"}}}
	noSessions(e2, "질문 대기 중인데 세션이 시작됨")
	rep, err := e2.run()
	if err != nil || !strings.Contains(joined(rep), "답변 대기") || len(e2.ws.dirs) != 0 {
		t.Errorf("새 PR 시작이 멈춰야 함: %v %v", rep.Actions, err)
	}
	e3 := newEnv(t)
	e3.changePlan("profile", "x")
	e3.catPR("s1")
	e3.hub.open = e2.hub.open
	noSessions(e3, "질문 대기 중인데 PR을 진행함")
	if _, err := e3.run(); err != nil {
		t.Fatal(err)
	}
}

func TestAnsweredQuestionsReachTheNextSession(t *testing.T) {
	e := newEnv(t)
	e.changePlan("profile", "x")
	e.hub.closed = []github.Issue{{Number: 3, Title: "[질문] 기획서 반영: 분할 기준", State: "CLOSED", Labels: []string{github.LabelQuestion, "req:_upstream"}}}
	e.hub.issueCmts[3] = []string{"화면 하나당 요구사항 하나로 한다"}
	e.ai.handler = func(s ai.Session) ai.Result {
		writeProposal(t, s.Dir, `{"ignore":[{"path":"plan/profile.md","reason":"시험"}]}`)
		return completed()
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.ai.sessions[0].Prompt, "화면 하나당 요구사항 하나로 한다") {
		t.Error("사람의 답변이 새 세션 프롬프트에 전달되지 않음")
	}
}

func TestOnlyOneCatalogPRAtATime(t *testing.T) {
	e := newEnv(t)
	e.changePlan("profile", "x")
	e.catPR("s1")
	e.ws.prepare = func(dir string) {} // 미적용 상태의 열린 PR
	e.ai.handler = func(s ai.Session) ai.Result {
		writeProposal(t, s.Dir, `{"ignore":[{"path":"plan/profile.md","reason":"x"}]}`)
		return completed()
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if e.draft.syncs != 1 {
		t.Errorf("열린 PR이 있으면 새 PR을 시작하지 않고 그 PR을 이어가야 함(syncs=%d)", e.draft.syncs)
	}
}

// ---- 열린 PR 진행 ----

// appliedPR는 제안이 적용돼 기준점이 이동한 브랜치 상태를 만든다.
func (e *env) appliedPR(sha string) {
	e.changePlan("profile", "새 화면")
	e.catPR(sha)
	snap, _ := HashPlans(e.root, "plan") // 기준점은 PR이 만들어진 시점의 기획서로 고정된다(이후 변경은 반영되지 않은 것이다)
	e.ws.prepare = func(dir string) {
		plans := snap
		cat := loadCat(e.t, dir)
		if err := cat.Register(core.Requirement{ID: "PROFILE-1", Title: "프로필", Sources: []string{"plan/profile.md"}}, core.Upstream, core.Human); err != nil {
			e.t.Fatal(err)
		}
		cat.SetBaseline(plans)
		cat.Save(filepath.Join(dir, CatalogFile))
	}
}

const noFindings = "```json\n{\"findings\":[]}\n```"

func TestReviewPassMarksReadyAndGatePassed(t *testing.T) {
	e := newEnv(t)
	e.appliedPR("s1")
	e.ai.handler = func(ai.Session) ai.Result { return ai.Result{Outcome: ai.Completed, Output: noFindings, CostUSD: 0.1} }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.hub.ready) != 1 || !contains(e.hub.labeled[7], LabelGatePassed) {
		t.Errorf("ready=%v labels=%v", e.hub.ready, e.hub.labeled[7])
	}
	s := e.ai.sessions[0]
	if contains(s.AllowedTools, "Write") || contains(s.AllowedTools, "Edit") || s.PermissionMode == "acceptEdits" {
		t.Errorf("리뷰 세션은 읽기 전용: %+v", s)
	}
	if !strings.Contains(s.Prompt, "git diff origin/main...HEAD -- catalog.json") {
		t.Error("리뷰는 카탈로그 diff를 읽어야 함")
	}
}

func TestDeterministicGateOverridesAIPass(t *testing.T) {
	e := newEnv(t)
	e.changePlan("profile", "새 화면")
	e.catPR("s1")
	// 제안은 적용돼 기준점은 맞지만, 누군가 카탈로그를 직접 고쳐 확정 전 C를 confirmed로 올렸다.
	e.ws.prepare = func(dir string) {
		plans, _ := HashPlans(dir, "plan")
		cat := loadCat(e.t, dir)
		for i := range cat.Requirements {
			if cat.Requirements[i].ID == "C" {
				cat.Requirements[i].Status = core.Confirmed
			}
		}
		cat.Register(core.Requirement{ID: "P-1", Title: "t", Sources: []string{"plan/profile.md"}}, core.Upstream, core.Human)
		cat.SetBaseline(plans)
		cat.Save(filepath.Join(dir, CatalogFile))
	}
	e.ai.handler = func(ai.Session) ai.Result { return ai.Result{Outcome: ai.Completed, Output: noFindings} } // 리뷰 AI는 통과시킨다
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.hub.ready) != 0 || contains(e.hub.labeled[7], LabelGatePassed) {
		t.Error("리뷰 AI가 통과시켜도 AI가 카탈로그로 상태를 올렸으면 게이트가 막아야 함")
	}
	if rec, _ := specdrive.LastReview(e.hub.commented[7]); len(rec.Blockers()) == 0 || rec.Blockers()[0].Where != "gate" {
		t.Errorf("게이트 지적이 기록돼야 함: %+v", rec)
	}
}

func TestReviewBlockersTriggerReworkWithPreviousProposal(t *testing.T) {
	e := newEnv(t)
	e.appliedPR("s2")
	prop := Proposal{Register: []NewReq{{ID: "PROFILE-1", Title: "프로필", Sources: []string{"plan/profile.md"}}}}
	e.hub.prComments[7] = []string{
		FormatProposal(prop, core.SourceChanges{Added: []string{"plan/profile.md"}}),
		specdrive.FormatReview("s2", []specdrive.Finding{
			{Where: "PROFILE-1", Issue: "차단-분할이 부적절", Severity: specdrive.SeverityBlocker},
			{Where: "PROFILE-1", Issue: "참고-제목 개선", Severity: specdrive.SeverityNote},
		}, 0.1),
	}
	e.ai.handler = func(s ai.Session) ai.Result {
		p := s.Prompt
		if !strings.Contains(p, "차단-분할이 부적절") || strings.Contains(p, "참고-제목 개선") {
			t.Error("재작업에는 차단 지적만 전달")
		}
		if !strings.Contains(p, "직전에 적용한 제안") || !strings.Contains(p, "PROFILE-1") {
			t.Error("재작업은 직전 제안을 받아야 함(세션은 stateless)")
		}
		writeProposal(t, s.Dir, `{"register":[{"id":"PROFILE-2","title":"프로필 수정","sources":["plan/profile.md"]}]}`)
		return completed()
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	// 재작업은 main의 카탈로그 위에서 제안 전체를 다시 적용한다(이전 시도의 결과 위에 쌓지 않는다).
	cat := loadCat(t, e.ws.dirs[len(e.ws.dirs)-1])
	if _, ok := cat.Get("PROFILE-1"); ok {
		t.Error("재작업이 이전 제안의 결과 위에 쌓임")
	}
	if _, ok := cat.Get("PROFILE-2"); !ok {
		t.Error("새 제안이 적용돼야 함")
	}
}

func TestPlanChangedAgainAfterPRIsNotAppliedAndContinues(t *testing.T) {
	e := newEnv(t)
	e.appliedPR("s1") // 제안이 적용된 PR
	// PR이 열린 뒤 기획서가 또 바뀐다 → 브랜치 카탈로그의 기준점이 실제 해시와 달라진다.
	e.changePlan("logout", "로그아웃 정책이 또 바뀜")
	e.hub.prComments[7] = []string{FormatProposal(Proposal{}, core.SourceChanges{}), specdrive.FormatReview("s1", nil, 0)}
	e.ai.handler = func(s ai.Session) ai.Result {
		if !strings.Contains(s.Prompt, "변경됨: plan/logout.md") {
			t.Error("PR 이후 바뀐 기획서도 이번 변경에 포함돼야 함")
		}
		writeProposal(t, s.Dir, `{"register":[{"id":"PROFILE-1","title":"프로필","sources":["plan/profile.md"]}],"demote":[{"id":"B","reason":"로그아웃 정책 변경"}]}`)
		return completed()
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 1 || strings.Contains(e.ai.sessions[0].Prompt, "카탈로그 리뷰어") {
		t.Fatal("미반영 변경이 있으면 리뷰가 아니라 제안 세션이어야 함(반영 안 된 변경이 기준점에 묻히면 영원히 놓친다)")
	}
}

func TestPlanChangeRevertedNeedsNothing(t *testing.T) {
	e := newEnv(t)
	e.catPR("s1") // PR은 열려 있지만 기획서는 기준점과 같다(되돌려짐)
	noSessions(e, "변경이 사라졌는데 세션이 돎")
	rep, err := e.run()
	if err != nil || !strings.Contains(joined(rep), "되돌려짐") {
		t.Errorf("%v %v", rep.Actions, err)
	}
}

func TestNotesOnlyReviewWaitsForHumanWithoutRework(t *testing.T) {
	e := newEnv(t)
	e.appliedPR("s1")
	e.hub.prComments[7] = []string{specdrive.FormatReview("s1", []specdrive.Finding{{Where: "x", Issue: "참고", Severity: specdrive.SeverityNote}}, 0)}
	noSessions(e, "참고만 있는데 세션이 돎")
	rep, err := e.run()
	if err != nil || !strings.Contains(joined(rep), "병합 대기") {
		t.Errorf("%v %v", rep.Actions, err)
	}
}

func TestUnparsableReviewIsNotTreatedAsPass(t *testing.T) {
	e := newEnv(t)
	e.appliedPR("s1")
	e.ai.handler = func(ai.Session) ai.Result {
		return ai.Result{Outcome: ai.Completed, Output: "문제 없어 보입니다"}
	}
	if _, err := e.run(); err == nil {
		t.Error("형식 위반 리뷰는 오류")
	}
	if len(e.hub.ready) != 0 || len(e.hub.commented[7]) != 0 {
		t.Error("형식 위반 리뷰를 통과로 처리함")
	}
}

// ---- 에스컬레이션 ----

func TestEscalationToHuman(t *testing.T) {
	// 제안 검증 위반이 연속 5회, 리뷰 차단 지적 연속 5회, 턴 한도 연속 10회 → need-human
	cases := map[string]func(e *env) []string{
		"제안 위반 5회": func(e *env) []string {
			var c []string
			for i := 0; i < 5; i++ {
				c = append(c, FormatProblems([]string{"위반"}))
			}
			return c
		},
		"차단 지적 5회": func(e *env) []string {
			var c []string
			for i := 0; i < 5; i++ {
				c = append(c, specdrive.FormatReview("s", []specdrive.Finding{{Where: "a", Issue: "b", Severity: specdrive.SeverityBlocker}}, 0))
			}
			return c
		},
		"턴 한도 10회": func(e *env) []string {
			var c []string
			for i := 0; i < 10; i++ {
				c = append(c, github.MarkerTurnLimit)
			}
			return c
		},
	}
	for name, mk := range cases {
		e := newEnv(t)
		e.appliedPR("s9")
		e.hub.prComments[7] = mk(e)
		noSessions(e, name+": need-human 이후 세션이 돎")
		if _, err := e.run(); err != nil {
			t.Fatal(err)
		}
		if !contains(e.hub.labeled[7], github.LabelNeedHuman) {
			t.Errorf("%s: need-human 라벨 없음", name)
		}
	}
	// 질문으로 멈춘 세션은 몇 번이든 need-human 사유가 아니다.
	e := newEnv(t)
	e.appliedPR("s9")
	for i := 0; i < 12; i++ {
		e.hub.prComments[7] = append(e.hub.prComments[7], markerAsked)
	}
	e.ai.handler = func(ai.Session) ai.Result { return ai.Result{Outcome: ai.Completed, Output: noFindings} }
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if contains(e.hub.labeled[7], github.LabelNeedHuman) {
		t.Error("질문 횟수는 need-human 사유가 아님")
	}
}

func TestNeedHumanPRIsSkipped(t *testing.T) {
	e := newEnv(t)
	e.appliedPR("s1")
	pr := e.hub.prs[0]
	pr.Labels = []string{github.LabelNeedHuman}
	e.hub.prs = []github.PR{pr}
	noSessions(e, "need-human PR에 세션이 돎")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
}

func TestMissingProposalAfterCompletedSessionIsReported(t *testing.T) {
	e := newEnv(t)
	e.changePlan("profile", "x")
	e.ai.handler = func(ai.Session) ai.Result { return completed() } // 제안도 질문도 안 남김
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if cm := strings.Join(e.hub.commented[11], "\n"); !strings.Contains(cm, "제안 파일") || !strings.Contains(cm, "uroboros:proposal-problems") {
		t.Errorf("제안 없이 끝난 세션은 위반으로 기록돼야 함(무한 대기 방지): %s", cm)
	}
}

func TestMalformedProposalIsRejectedNotApplied(t *testing.T) {
	e := newEnv(t)
	e.changePlan("profile", "x")
	e.ai.handler = func(s ai.Session) ai.Result {
		writeProposal(t, s.Dir, `{"register":[],"status":"confirmed"}`)
		return completed()
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if cm := strings.Join(e.hub.commented[11], "\n"); !strings.Contains(cm, "거부") {
		t.Errorf("status 같은 알 수 없는 필드는 거부: %s", cm)
	}
	plans, _ := HashPlans(e.ws.dirs[0], "plan")
	if SameHashes(loadCat(t, e.ws.dirs[0]).SourceHashes, plans) {
		t.Error("거부됐는데 기준점이 움직임")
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
		e := newEnv(t)
		var events []string
		e.node.WS = &cleanerWS{fakeWS: e.ws, tip: tc.tip, events: &events}
		e.changePlan("profile", "x")
		e.hub.mergedPRs = []github.PR{{Head: Branch, SHA: "c1", Number: 1}}
		e.ai.handler = func(s ai.Session) ai.Result {
			writeProposal(t, s.Dir, `{"ignore":[{"path":"plan/profile.md","reason":"시험"}]}`)
			return completed()
		}
		rep, err := e.run()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		joinedEvents := strings.Join(events, ",")
		if tc.wantCleared {
			if !strings.HasPrefix(joinedEvents, "delete catalog/update,checkout catalog/update") {
				t.Errorf("%s: 정리가 체크아웃보다 먼저여야 함: %s", name, joinedEvents)
			}
			if !strings.Contains(strings.Join(rep.Actions, "\n"), "옛 브랜치") {
				t.Errorf("%s: 정리를 리포트에 남겨야 함: %v", name, rep.Actions)
			}
		} else if strings.Contains(joinedEvents, "delete") {
			t.Errorf("%s: 새 커밋이 있는 브랜치를 지우면 사람의 작업을 잃는다: %s", name, joinedEvents)
		}
		if !strings.Contains(joinedEvents, "checkout catalog/update") {
			t.Errorf("%s: 체크아웃은 항상 진행돼야 함: %s", name, joinedEvents)
		}
	}
}
