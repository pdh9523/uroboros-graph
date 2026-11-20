package audit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/ai"
	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
	"github.com/pdh9523/uroboros-graph/internal/nodes/dev"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
	"github.com/pdh9523/uroboros-graph/internal/nodes/verify"
)

// ---- fakes ----

type created struct {
	Title, Body string
	Labels      []string
}

type comment struct {
	Number int
	Body   string
}

type fakeDev struct {
	tickets   []github.Issue
	comments  map[int][]string
	created   []created
	commented []comment
}

func (f *fakeDev) ListIssues(context.Context, string, ...string) ([]github.Issue, error) {
	return f.tickets, nil
}
func (f *fakeDev) CreateIssue(_ context.Context, title, body string, labels ...string) (string, error) {
	f.created = append(f.created, created{title, body, labels})
	return fmt.Sprintf("https://dev/issues/%d", 90+len(f.created)), nil
}
func (f *fakeDev) EnsureLabel(context.Context, string, string) error { return nil }
func (f *fakeDev) IssueComments(_ context.Context, n int) ([]string, error) {
	return f.comments[n], nil
}
func (f *fakeDev) CommentIssue(_ context.Context, n int, body string) error {
	f.commented = append(f.commented, comment{n, body})
	return nil
}

type fakeSpec struct {
	open     []github.PR
	issues   []github.Issue
	created  []created
	ready    []int
	merged   []int
	mergeErr error
}

func (f *fakeSpec) ListIssues(context.Context, string, ...string) ([]github.Issue, error) {
	return f.issues, nil
}
func (f *fakeSpec) ListPRs(context.Context, string) ([]github.PR, error) { return f.open, nil }
func (f *fakeSpec) MarkReady(_ context.Context, n int) error {
	f.ready = append(f.ready, n)
	return nil
}
func (f *fakeSpec) MergePR(_ context.Context, n int) error {
	if f.mergeErr != nil {
		return f.mergeErr
	}
	f.merged = append(f.merged, n)
	return nil
}
func (f *fakeSpec) CreateIssue(_ context.Context, title, body string, labels ...string) (string, error) {
	f.created = append(f.created, created{title, body, labels})
	return fmt.Sprintf("https://spec/issues/%d", 70+len(f.created)), nil
}
func (f *fakeSpec) EnsureLabel(context.Context, string, string) error { return nil }

type fakeDeployer struct {
	deployed  string
	deployErr error
	deploys   []string
	stopped   int
	// failFrom 이 0보다 크면 failFrom 번째 이후의 배포가 실패한다(재시도 배포 실패 시험용).
	failFrom int
}

func (f *fakeDeployer) Deployed(context.Context) (string, error) { return f.deployed, nil }
func (f *fakeDeployer) Deploy(_ context.Context, rev string) (verify.Deployment, error) {
	f.deploys = append(f.deploys, rev)
	if f.failFrom > 0 && len(f.deploys) >= f.failFrom {
		return verify.Deployment{}, errors.New("재시도 배포 실패")
	}
	if f.deployErr != nil {
		return verify.Deployment{}, f.deployErr
	}
	return verify.Deployment{Revision: rev, Env: map[string]string{"BASE_URL": "http://x"}, Stop: func() { f.stopped++ }}, nil
}

type fakeE2E struct {
	byReq map[string]verify.E2EResult
	calls []string
	seq   map[string][]verify.E2EResult // 요구사항별 호출 순서대로의 결과(다 쓰면 byReq)
}

func (f *fakeE2E) Run(_ context.Context, dir string, _ map[string]string) (verify.E2EResult, error) {
	id := filepath.Base(filepath.Dir(dir))
	f.calls = append(f.calls, id)
	if q := f.seq[id]; len(q) > 0 {
		f.seq[id] = q[1:]
		return q[0], nil
	}
	return f.byReq[id], nil
}

type fakeAI struct {
	sessions []ai.Session
	handler  func(ai.Session) ai.Result
}

func (f *fakeAI) Run(_ context.Context, s ai.Session) (ai.Result, error) {
	f.sessions = append(f.sessions, s)
	return f.handler(s), nil
}

type fakeWS struct {
	root  string            // 카탈로그를 복사해 올 곳(스펙 저장소용)
	files map[string]string // 워크트리에 만들 파일(개발 저장소용: 근거 파일)
	tmp   string
	n     int
	dirs  []string
}

func (w *fakeWS) Checkout(context.Context, string) (string, bool, func(), error) {
	w.n++
	dir := filepath.Join(w.tmp, fmt.Sprintf("wt-%d", w.n))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", false, nil, err
	}
	if w.root != "" {
		if b, err := os.ReadFile(filepath.Join(w.root, specdrive.CatalogFile)); err == nil {
			os.WriteFile(filepath.Join(dir, specdrive.CatalogFile), b, 0o644)
		}
	}
	for rel, c := range w.files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(c), 0o644)
	}
	w.dirs = append(w.dirs, dir)
	return dir, false, func() {}, nil
}

type fakeDraft struct{ specs []ai.DraftSpec }

func (d *fakeDraft) Sync(_ context.Context, s ai.DraftSpec) (string, error) {
	d.specs = append(d.specs, s)
	return "https://spec/pull/31", nil
}

// ---- 환경 ----

var now = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

type env struct {
	t        *testing.T
	root     string
	dev      *fakeDev
	spec     *fakeSpec
	deployer *fakeDeployer
	e2e      *fakeE2E
	ai       *fakeAI
	devWS    *fakeWS
	specWS   *fakeWS
	draft    *fakeDraft
	node     *Node
}

func writeSpec(t *testing.T, root, id string) {
	t.Helper()
	for rel, c := range map[string]string{"contract.md": "POST /" + id, "acceptance.md": "- ...", "e2e/x_test.go": "package e2e"} {
		p := filepath.Join(root, "specs", id, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(c), 0o644)
	}
}

const okResult = "```json\n{\"verdict\":\"ok\",\"findings\":[]}\n```"

// newEnv는 verified 요구사항 ids(우선순위는 순서대로)와 confirmed 요구사항 C, 구현 티켓(닫힘)을 가진 환경을 만든다.
// 기본은 모든 E2E 통과, 논리 감사 결함 없음, 마커 없음(아직 감사한 적 없음)이다.
func newEnv(t *testing.T, ids ...string) *env {
	t.Helper()
	root := t.TempDir()
	cat := core.NewCatalog()
	for i, id := range ids {
		if err := cat.Register(core.Requirement{ID: id, Title: "제목" + id, Priority: i + 1}, core.Upstream, core.Human); err != nil {
			t.Fatal(err)
		}
		must := func(to core.Status, n core.Node, a core.Approval) {
			if err := cat.Transition(id, to, n, a); err != nil {
				t.Fatal(err)
			}
		}
		must(core.Confirmed, core.SpecDrive, core.Human)
		must(core.Verified, core.Verify, core.Auto)
		writeSpec(t, root, id)
	}
	if err := cat.Register(core.Requirement{ID: "C", Title: "확정", Priority: 99}, core.Upstream, core.Human); err != nil {
		t.Fatal(err)
	}
	if err := cat.Transition("C", core.Confirmed, core.SpecDrive, core.Human); err != nil {
		t.Fatal(err)
	}
	if err := cat.Save(filepath.Join(root, specdrive.CatalogFile)); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, root: root, dev: &fakeDev{comments: map[int][]string{}}, spec: &fakeSpec{},
		deployer: &fakeDeployer{deployed: "HEAD1"},
		e2e:      &fakeE2E{byReq: map[string]verify.E2EResult{}},
		ai:       &fakeAI{handler: func(ai.Session) ai.Result { return ai.Result{Outcome: ai.Completed, Output: okResult, CostUSD: 0.3} }},
		devWS:    &fakeWS{tmp: t.TempDir(), files: map[string]string{"internal/login/login.go": strings.Repeat("x\n", 50)}},
		specWS:   &fakeWS{root: root, tmp: t.TempDir()}, draft: &fakeDraft{}}
	for i, id := range ids {
		e.dev.tickets = append(e.dev.tickets, github.Issue{Number: 10 + i, State: "CLOSED", Labels: []string{dev.LabelTicket, "req:" + id}})
		e.e2e.byReq[id] = verify.E2EResult{Passed: true}
	}
	e.node = &Node{Cfg: Config{SpecRoot: root, SpecRepo: "o/spec", Now: func() time.Time { return now }},
		Dev: e.dev, Spec: e.spec, Deploy: e.deployer, E2E: e.e2e, AI: e.ai, DevWS: e.devWS, SpecWS: e.specWS, SpecDraft: e.draft}
	return e
}

// key는 요구사항 id의 감사 키(개발 리비전 + 동작 해시)다.
func (e *env) key(id string) string {
	e.t.Helper()
	hs, err := dev.ComputeHashes(e.root, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.deployer.deployed + "@" + hs.Behavior()[:8]
}

func (e *env) run() (*Report, error) { return e.node.Run(context.Background()) }

func joined(rep *Report) string { return strings.Join(rep.Actions, "\n") }

func (e *env) catalogAt(dir string) *core.Catalog {
	e.t.Helper()
	c, err := core.Load(filepath.Join(dir, specdrive.CatalogFile))
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func hasStr(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func (e *env) commentsOn(n int) string {
	var b strings.Builder
	for _, c := range e.dev.commented {
		if c.Number == n {
			b.WriteString(c.Body + "\n")
		}
	}
	return b.String()
}

func findings(items ...string) string {
	return "```json\n{\"verdict\":\"defects\",\"findings\":[" + strings.Join(items, ",") + "]}\n```"
}

func finding(kind, title, scenario string, evidence ...string) string {
	ev := `"` + strings.Join(evidence, `","`) + `"`
	if len(evidence) == 0 {
		ev = ""
	}
	return fmt.Sprintf(`{"kind":%q,"title":%q,"description":"설명","scenario":%q,"evidence":[%s]}`, kind, title, scenario, ev)
}

// ---- 회귀 검사 ----

func TestRegressionPassLeavesMarkerAndNoTicket(t *testing.T) {
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 0 || len(e.draft.specs) != 0 || len(e.ai.sessions) != 0 {
		t.Errorf("통과하면 티켓·강등·AI 모두 없어야 함: %v %v %d", e.dev.created, e.draft.specs, len(e.ai.sessions))
	}
	if !strings.Contains(e.commentsOn(10), e2eMarker(e.key("A"))) {
		t.Errorf("최근 티켓에 감사 마커를 남겨야 함: %v", e.dev.commented)
	}
	if !strings.Contains(joined(rep), "회귀 검사 통과") {
		t.Error(joined(rep))
	}
	if e.deployer.stopped != 1 {
		t.Error("검사 후 배포 환경을 정리해야 함")
	}
}

func TestNonVerifiedAndTicketlessRequirementsAreSkipped(t *testing.T) {
	e := newEnv(t, "A")
	e.dev.tickets = nil // 티켓이 없는 verified
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 0 || len(e.deployer.deploys) != 0 {
		t.Errorf("티켓 없는 요구사항, confirmed 요구사항은 감사 대상이 아님: %v", e.e2e.calls)
	}
	if !strings.Contains(joined(rep), "A: 구현 티켓이 없어") {
		t.Error(joined(rep))
	}
}

func TestAlreadyAuditedRevisionIsNotRepeated(t *testing.T) {
	e := newEnv(t, "A")
	e.dev.comments[10] = []string{e2eMarker(e.key("A")), logicMarker(e.key("A"), now.Add(-time.Hour))}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.deployer.deploys) != 0 || len(e.e2e.calls) != 0 || len(e.ai.sessions) != 0 {
		t.Errorf("같은 리비전은 다시 감사하지 않음(비용 0): %v %v %d", e.deployer.deploys, e.e2e.calls, len(e.ai.sessions))
	}
	// 같은 리비전은 간격이 한참 지나도 다시 논리 감사하지 않는다(코드가 안 바뀌었다).
	e.dev.comments[10] = []string{e2eMarker(e.key("A")), logicMarker(e.key("A"), now.Add(-72*time.Hour))}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 0 {
		t.Errorf("같은 리비전을 오래 뒤에 다시 감사함: %d", len(e.ai.sessions))
	}
	// 리비전이 바뀌면 다시 한다(마커의 리비전과 다름).
	e.dev.comments[10] = []string{e2eMarker("OLD"), logicMarker("OLD", now.Add(-48*time.Hour))}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 1 || len(e.ai.sessions) != 1 {
		t.Errorf("리비전이 바뀌었으면 다시 감사해야 함: %v %d", e.e2e.calls, len(e.ai.sessions))
	}
}

func TestOnlyLatestTicketMarkersCount(t *testing.T) {
	// 버그 수정으로 최근 티켓이 바뀌었다면 이전 티켓의 마커는 무효다(수정된 코드를 다시 감사해야 한다).
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	e.dev.tickets = append(e.dev.tickets, github.Issue{Number: 20, State: "CLOSED", Labels: []string{dev.LabelTicket, "req:A"}})
	e.dev.comments[10] = []string{e2eMarker(e.key("A"))}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 1 {
		t.Errorf("최근 티켓(#20)에 마커가 없으므로 검사해야 함: %v", e.e2e.calls)
	}
	if e.commentsOn(20) == "" || e.commentsOn(10) != "" {
		t.Errorf("마커는 최근 티켓에만: %v", e.dev.commented)
	}
}

func TestRegressionFailureFilesBugTicketAndDemotesViaAutoMergedPR(t *testing.T) {
	e := newEnv(t, "A") // 논리 감사도 켜 둔다(회귀 실패 후에는 돌지 않아야 한다)
	e.e2e.byReq["A"] = verify.E2EResult{Passed: false, Failed: []string{"TestLogout"}, Output: "boom"}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 {
		t.Fatalf("버그 티켓 1건: %v", e.dev.created)
	}
	tk := e.dev.created[0]
	for _, l := range []string{dev.LabelTicket, dev.LabelBug, LabelAudit, "req:A"} {
		if !hasStr(tk.Labels, l) {
			t.Errorf("버그 티켓에 %q 라벨이 있어야 함(dev가 버그를 우선 착수): %v", l, tk.Labels)
		}
	}
	hs, _ := dev.ComputeHashes(e.root, "A")
	h := hs.Contract
	// 현재 스펙 해시 마커가 있어야 dev가 '스펙이 바뀌었다'고 오해해 재구현 티켓을 또 만들지 않는다.
	if got, ok := dev.TicketSpecHash(tk.Body); !ok || got != h {
		t.Errorf("티켓의 스펙 해시: %q ok=%v want %q", got, ok, h)
	}
	if !strings.Contains(tk.Body, ticketMarkerPrefix) || !strings.Contains(tk.Body, "TestLogout") || !strings.Contains(tk.Body, "boom") {
		t.Errorf("티켓 본문: %s", tk.Body)
	}
	// 강등: 스펙 저장소 PR의 카탈로그에서 A가 confirmed, 자동 병합.
	if len(e.specWS.dirs) != 1 {
		t.Fatalf("강등 워크트리: %v", e.specWS.dirs)
	}
	if r, _ := e.catalogAt(e.specWS.dirs[0]).Get("A"); r.Status != core.Confirmed {
		t.Errorf("강등 브랜치의 A: %v", r.Status)
	}
	if len(e.draft.specs) != 1 || e.draft.specs[0].Branch != "audit/A" || !strings.HasPrefix(e.draft.specs[0].CommitMessage, "chore: A 감사 결함") {
		t.Errorf("강등 PR: %+v", e.draft.specs)
	}
	if len(e.spec.merged) != 1 || len(e.spec.ready) != 1 {
		t.Errorf("자동 병합: ready=%v merged=%v", e.spec.ready, e.spec.merged)
	}
	// 실패한 리비전에는 '통과' 마커를 남기지 않는다.
	if strings.Contains(e.commentsOn(10), e2eMarker(e.key("A"))) {
		t.Error("실패했는데 통과 마커가 남음")
	}
	if !strings.Contains(joined(rep), "회귀 검사 실패") || !strings.Contains(joined(rep), "강등 PR #31") {
		t.Error(joined(rep))
	}
	// 결함이 나온 요구사항은 같은 사이클에 AI 논리 감사를 하지 않는다(어차피 구현이 바뀐다).
	if len(e.ai.sessions) != 0 {
		t.Error("회귀 실패 후 논리 감사를 돌리면 안 됨")
	}
}

func TestRevisionBuildFailureIsARegressionForEveryVerifiedRequirement(t *testing.T) {
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	e.deployer.deployErr = &verify.RevisionError{Phase: "빌드", Output: "undefined: x"}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 || !strings.Contains(e.dev.created[0].Body, "리비전 빌드") || !strings.Contains(e.dev.created[0].Body, "undefined: x") {
		t.Errorf("빌드 실패 리비전은 결함이다: %v", e.dev.created)
	}
	if len(e.e2e.calls) != 0 {
		t.Error("빌드되지 않는 리비전에서 E2E를 돌리면 안 됨")
	}
}

func TestInfrastructureErrorsDoNotCreateTicketsOrDemote(t *testing.T) {
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	e.deployer.deployErr = errors.New("포트 사용 중")
	_, err := e.run()
	if err == nil || !strings.Contains(err.Error(), "제품 결함 아님") {
		t.Errorf("인프라 오류는 오류로 보고: %v", err)
	}
	if len(e.dev.created) != 0 || len(e.draft.specs) != 0 || len(e.dev.commented) != 0 {
		t.Error("인프라 오류로 티켓·강등·마커가 생기면 안 됨(제품 결함의 증거가 아니다)")
	}

	e2 := newEnv(t, "A")
	e2.node.Cfg.NoLogic = true
	e2.e2e.byReq["A"] = verify.E2EResult{Passed: false, Output: "build failed"} // 실패한 테스트가 하나도 없음
	_, err = e2.run()
	if err == nil || !strings.Contains(err.Error(), "실행하지 못했다") || len(e2.dev.created) != 0 {
		t.Errorf("테스트를 돌리지 못한 것은 결함이 아님: %v %v", err, e2.dev.created)
	}
}

func TestDeploymentIsSharedAcrossRequirements(t *testing.T) {
	e := newEnv(t, "A", "B", "D")
	e.node.Cfg.NoLogic = true
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.deployer.deploys) != 1 || len(e.e2e.calls) != 3 || e.deployer.stopped != 1 {
		t.Errorf("한 번 배포해 모두 검사하고 한 번 정리: deploys=%v calls=%v stopped=%d", e.deployer.deploys, e.e2e.calls, e.deployer.stopped)
	}
}

func TestDefectsPerCycleAreCapped(t *testing.T) {
	// 리비전이 통째로 깨지면 모든 요구사항이 실패한다. 티켓·강등이 한꺼번에 쏟아지지 않게 한도를 둔다.
	e := newEnv(t, "A", "B", "D")
	e.node.Cfg.NoLogic = true
	e.node.Cfg.MaxDefects = 2
	for _, id := range []string{"A", "B", "D"} {
		e.e2e.byReq[id] = verify.E2EResult{Failed: []string{"T" + id}, Output: "x"}
	}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 2 || len(e.draft.specs) != 2 {
		t.Errorf("한도 2건: 티켓 %d 강등 %d", len(e.dev.created), len(e.draft.specs))
	}
	if !strings.Contains(joined(rep), "D: 이번 사이클의 결함 조치 한도") {
		t.Error(joined(rep))
	}
	if strings.Contains(e.commentsOn(12), "uroboros:audit") {
		t.Error("조치하지 못한 요구사항에 마커를 남기면 다음 사이클에 다시 검사하지 못한다")
	}
}

func TestRepeatedAuditBugsStopAutomationAndAskHuman(t *testing.T) {
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	for n := 30; n < 33; n++ { // 이미 감사 버그 티켓 3건(모두 닫힘)
		e.dev.tickets = append(e.dev.tickets, github.Issue{Number: n, State: "CLOSED", Labels: []string{dev.LabelTicket, dev.LabelBug, LabelAudit, "req:A"}})
	}
	e.e2e.byReq["A"] = verify.E2EResult{Failed: []string{"TLogout"}, Output: "x"}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 0 || len(e.draft.specs) != 0 {
		t.Errorf("반복되면 자동 조치를 멈춰야 함: %v", e.dev.created)
	}
	if len(e.spec.created) != 1 || !strings.Contains(e.spec.created[0].Title, "반복됨") || !hasStr(e.spec.created[0].Labels, github.LabelQuestion) || !hasStr(e.spec.created[0].Labels, "req:A") {
		t.Errorf("사람에게 묻는 질문 이슈: %v", e.spec.created)
	}
	// 같은 질문이 열려 있으면 또 만들지 않는다.
	e.spec.issues = []github.Issue{{Number: 5, State: "OPEN", Title: e.spec.created[0].Title, Labels: []string{github.LabelQuestion, "req:A"}}}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.spec.created) != 1 {
		t.Errorf("중복 질문: %v", e.spec.created)
	}
	_ = rep
}

func TestRepairRetriesDemotionWhenAuditTicketIsOpenButStillVerified(t *testing.T) {
	e := newEnv(t, "A")
	e.dev.tickets = []github.Issue{{Number: 40, State: "OPEN", Labels: []string{dev.LabelTicket, dev.LabelBug, LabelAudit, "req:A"}, Body: "본문\n" + auditTicketMarker("HEAD0")}}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 0 {
		t.Error("티켓을 또 만들면 안 됨")
	}
	if len(e.draft.specs) != 1 || len(e.spec.merged) != 1 {
		t.Errorf("강등만 다시 시도: %v %v", e.draft.specs, e.spec.merged)
	}
	if len(e.e2e.calls) != 0 || len(e.ai.sessions) != 0 {
		t.Error("재시도 중에는 감사를 새로 돌리지 않음")
	}
	_ = rep

	// 일반 구현·버그 티켓이 열려 있는 verified(감사와 무관)는 건드리지 않는다.
	e2 := newEnv(t, "A")
	e2.dev.tickets = []github.Issue{{Number: 41, State: "OPEN", Labels: []string{dev.LabelTicket, "req:A"}, Body: "일반 티켓"}}
	if _, err := e2.run(); err != nil {
		t.Fatal(err)
	}
	if len(e2.draft.specs) != 0 || len(e2.e2e.calls) != 0 {
		t.Error("감사 티켓이 아닌 열린 티켓은 건드리지 않음")
	}
}

func TestDemotionFailureIsReportedAndKeepsTicketForRetry(t *testing.T) {
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	e.e2e.byReq["A"] = verify.E2EResult{Failed: []string{"T"}, Output: "x"}
	e.spec.mergeErr = errors.New("브랜치 보호")
	_, err := e.run()
	if err == nil || !strings.Contains(err.Error(), "강등 실패") {
		t.Errorf("강등 실패는 보고: %v", err)
	}
	if len(e.dev.created) != 1 {
		t.Error("티켓은 이미 발행됐다(다음 사이클에 강등만 재시도한다)")
	}
}

func TestDemotionReusesLeftoverPR(t *testing.T) {
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	e.e2e.byReq["A"] = verify.E2EResult{Failed: []string{"T"}, Output: "x"}
	e.spec.open = []github.PR{{Number: 77, Head: "audit/A"}}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.draft.specs) != 0 || len(e.spec.merged) != 1 || e.spec.merged[0] != 77 {
		t.Errorf("남은 PR을 재사용해야 함: %v %v", e.draft.specs, e.spec.merged)
	}
}

// ---- 논리 감사 ----

func TestLogicAuditOkLeavesMarkerWithTimestamp(t *testing.T) {
	e := newEnv(t, "A")
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 1 {
		t.Fatalf("세션 1건: %d", len(e.ai.sessions))
	}
	s := e.ai.sessions[0]
	// 읽기 전용: 쓰기·push·임의 Bash 도구가 없어야 한다.
	for _, tool := range s.AllowedTools {
		if tool == "Edit" || tool == "Write" || tool == "Bash" || strings.Contains(tool, "push") {
			t.Errorf("감사 세션은 읽기 전용이어야 함: %v", s.AllowedTools)
		}
	}
	if !strings.Contains(s.Prompt, "HEAD1") || !strings.Contains(s.Prompt, "확실한 결함만") {
		t.Error("프롬프트: 리비전과 '확실한 결함만' 규칙")
	}
	if _, err := os.Stat(filepath.Join(s.Dir, ".uroboros", "spec", "specs", "A", "contract.md")); err != nil {
		t.Error("세션이 스펙 스냅샷을 읽을 수 있어야 함")
	}
	if !strings.Contains(e.commentsOn(10), logicMarker(e.key("A"), now)) {
		t.Errorf("논리 감사 마커(시각 포함): %v", e.dev.commented)
	}
	if !strings.Contains(joined(rep), "논리 감사 결함 없음") {
		t.Error(joined(rep))
	}
}

func TestLogicAuditNoLogicFlagSkipsAI(t *testing.T) {
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 0 {
		t.Error("-no-logic 이면 AI를 부르면 안 됨")
	}
}

func TestLogicAuditBudgetAndInterval(t *testing.T) {
	e := newEnv(t, "A", "B", "D")
	e.node.Cfg.MaxLogic = 2
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.ai.sessions) != 2 || !strings.Contains(joined(rep), "D: 이번 사이클의 논리 감사 한도") {
		t.Errorf("사이클당 논리 감사 한도: %d\n%s", len(e.ai.sessions), joined(rep))
	}

	// 리비전이 바뀌었어도 최근(간격 안)에 감사했다면 다시 하지 않는다.
	e2 := newEnv(t, "A")
	e2.dev.comments[10] = []string{e2eMarker("OLD"), logicMarker("OLD", now.Add(-2*time.Hour))}
	if _, err := e2.run(); err != nil {
		t.Fatal(err)
	}
	if len(e2.ai.sessions) != 0 || len(e2.e2e.calls) != 1 {
		t.Errorf("논리 감사는 간격 안에는 다시 하지 않고, 회귀 검사는 한다: ai=%d e2e=%v", len(e2.ai.sessions), e2.e2e.calls)
	}
	e3 := newEnv(t, "A")
	e3.dev.comments[10] = []string{logicMarker("OLD", now.Add(-21*time.Hour))}
	if _, err := e3.run(); err != nil {
		t.Fatal(err)
	}
	if len(e3.ai.sessions) != 1 {
		t.Error("간격(20시간)이 지났으면 다시 감사")
	}
}

func TestLogicCodeDefectWithVerifiedEvidenceTicketsAndDemotes(t *testing.T) {
	e := newEnv(t, "A")
	e.ai.handler = func(ai.Session) ai.Result {
		return ai.Result{Outcome: ai.Completed, CostUSD: 0.4, Output: "분석 끝\n" + findings(
			finding(KindCode, "만료 토큰이 200", "만료된 토큰으로 GET /me → 401 기대 → 200", "internal/login/login.go:12"),
		)}
	}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 {
		t.Fatalf("버그 티켓 1건: %v", e.dev.created)
	}
	tk := e.dev.created[0]
	if !strings.Contains(tk.Body, "만료된 토큰으로 GET /me") || !strings.Contains(tk.Body, "internal/login/login.go:12") || !hasStr(tk.Labels, LabelAudit) || !hasStr(tk.Labels, dev.LabelBug) {
		t.Errorf("티켓: %+v", tk)
	}
	if len(e.draft.specs) != 1 || len(e.spec.merged) != 1 {
		t.Error("구현 결함은 강등해야 함")
	}
	if !strings.Contains(e.commentsOn(10), "logic rev=HEAD1") {
		t.Error("조치 후에도 논리 감사 마커를 남겨 같은 리비전을 다시 감사하지 않게 한다")
	}
	if len(e.spec.created) != 0 {
		t.Error("구현 결함으로 스펙 질문을 만들면 안 됨")
	}
	_ = rep
}

func TestLogicFindingsWithoutVerifiableEvidenceAreDropped(t *testing.T) {
	e := newEnv(t, "A")
	e.ai.handler = func(ai.Session) ai.Result {
		return ai.Result{Outcome: ai.Completed, Output: findings(
			finding(KindCode, "없는 파일", "시나리오", "internal/nothing.go:3"),
			finding(KindCode, "줄 범위 밖", "시나리오", "internal/login/login.go:9999"),
			finding(KindCode, "스냅샷은 근거 아님", "시나리오", ".uroboros/spec/specs/A/contract.md:1"),
			finding(KindCode, "경로 이탈", "시나리오", "../secret.txt:1"),
			finding(KindCode, "시나리오 없음", "", "internal/login/login.go:3"),
			finding(KindCode, "근거 없음", "시나리오"),
			finding("style", "종류 불명", "시나리오", "internal/login/login.go:3"),
		)}
	}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 0 || len(e.draft.specs) != 0 || len(e.spec.created) != 0 {
		t.Errorf("검증되지 않은 지적으로 조치하면 안 됨(오탐이 자동으로 강등을 일으킨다): %v %v %v", e.dev.created, e.draft.specs, e.spec.created)
	}
	if strings.Count(joined(rep), "근거가 부족한 지적을 버림") != 7 {
		t.Errorf("버린 지적을 보고해야 함:\n%s", joined(rep))
	}
	if !strings.Contains(e.commentsOn(10), "logic rev=HEAD1") {
		t.Error("조치가 없어도 시도한 리비전은 기록")
	}
}

func TestLogicSpecDefectOpensQuestionWithoutChangingState(t *testing.T) {
	e := newEnv(t, "A")
	e.ai.handler = func(ai.Session) ai.Result {
		return ai.Result{Outcome: ai.Completed, Output: findings(finding(KindSpec, "A와 B의 오류 코드가 모순", "같은 입력에 401과 403", "internal/login/login.go:5"))}
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.spec.created) != 1 {
		t.Fatalf("스펙 저장소 질문 1건: %v", e.spec.created)
	}
	q := e.spec.created[0]
	if !strings.HasPrefix(q.Title, "[A] 감사:") || !hasStr(q.Labels, github.LabelQuestion) || !hasStr(q.Labels, "req:A") {
		t.Errorf("질문: %+v", q)
	}
	if len(e.dev.created) != 0 || len(e.draft.specs) != 0 {
		t.Error("스펙 결함은 구현 티켓도 강등도 만들지 않는다(계약을 바꾸는 것은 사람의 몫)")
	}
}

func TestLogicSessionFailureIsRecordedAndNotRetriedOnSameRevision(t *testing.T) {
	for name, res := range map[string]ai.Result{
		"턴 한도":  {Outcome: ai.TurnLimit, CostUSD: 1},
		"깨진 출력": {Outcome: ai.Completed, Output: "json 블록 없음"},
	} {
		e := newEnv(t, "A")
		e.ai.handler = func(ai.Session) ai.Result { return res }
		if _, err := e.run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(e.commentsOn(10), "logic rev=HEAD1") {
			t.Errorf("%s: 실패한 세션도 기록해야 매 사이클 비용을 쓰지 않는다", name)
		}
		if len(e.dev.created) != 0 {
			t.Errorf("%s: 실패한 세션으로 티켓을 만들면 안 됨", name)
		}
	}
}

// ---- 파싱·검증 ----

func TestParseResultStrictness(t *testing.T) {
	good := "앞\n```json\n{\"verdict\":\"ok\",\"findings\":[]}\n```"
	if r, err := ParseResult(good); err != nil || r.Verdict != "ok" {
		t.Errorf("%v %v", r, err)
	}
	// 마지막 블록을 읽는다.
	two := "```json\n{\"verdict\":\"defects\",\"findings\":[{\"kind\":\"code-defect\"}]}\n```\n수정:\n" + good
	if r, err := ParseResult(two); err != nil || r.Verdict != "ok" {
		t.Errorf("마지막 블록: %v %v", r, err)
	}
	bad := map[string]string{
		"블록 없음":        "ok",
		"깨진 JSON":      "```json\n{\n```",
		"알 수 없는 필드":    "```json\n{\"verdict\":\"ok\",\"findings\":[],\"x\":1}\n```",
		"알 수 없는 판정":    "```json\n{\"verdict\":\"maybe\",\"findings\":[]}\n```",
		"ok인데 결함 있음":   "```json\n{\"verdict\":\"ok\",\"findings\":[{\"kind\":\"code-defect\"}]}\n```",
		"defects인데 없음": "```json\n{\"verdict\":\"defects\",\"findings\":[]}\n```",
	}
	for name, out := range bad {
		if _, err := ParseResult(out); err == nil {
			t.Errorf("%s: 거부돼야 함", name)
		}
	}
}

func TestEvidenceKeepsOnlyVerifiedEntries(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "pkg"), 0o755)
	os.WriteFile(filepath.Join(dir, "pkg", "a.go"), []byte("1\n2\n3\n"), 0o644)
	f := Finding{Kind: KindCode, Title: "t", Description: "d", Scenario: "s",
		Evidence: []string{"pkg/a.go:2", " pkg/a.go:3-9 ", "pkg/a.go:0", "pkg/a.go", "pkg/b.go:1", "/etc/passwd:1"}}
	v, err := f.Validate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Evidence) != 2 || v.Evidence[0] != "pkg/a.go:2" || v.Evidence[1] != "pkg/a.go:3-9" {
		t.Errorf("확인된 근거만 남아야 함: %v", v.Evidence)
	}
}

// 코드가 안 바뀌어도 스펙(특히 E2E)이 바뀌면 다시 감사한다. 바뀐 E2E를 이미 통과한 코드에 돌려 봐야 한다.
func TestSpecChangeTriggersReaudit(t *testing.T) {
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	e.dev.comments[10] = []string{e2eMarker(e.key("A")), logicMarker(e.key("A"), now.Add(-72*time.Hour))}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 0 {
		t.Fatal("스펙도 코드도 같으면 다시 하지 않음")
	}
	if err := os.WriteFile(filepath.Join(e.root, "specs", "A", "e2e", "x_test.go"), []byte("package e2e // 수정됨"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 1 {
		t.Errorf("E2E가 바뀌었으면 같은 리비전이라도 회귀 검사를 다시 해야 함: %v", e.e2e.calls)
	}
	if !strings.Contains(e.commentsOn(10), e2eMarker(e.key("A"))) {
		t.Errorf("새 키로 마커를 남겨야 함: %v", e.dev.commented)
	}
}

// 결정 기록(notes)만 바뀐 것은 감사를 다시 할 이유가 아니다(코드 동작과 무관). 계약이나 E2E가 바뀐 것만 다시 본다.
func TestNotesOnlyChangeDoesNotTriggerReaudit(t *testing.T) {
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	e.dev.comments[10] = []string{e2eMarker(e.key("A"))}
	p := filepath.Join(e.root, "specs", "A", "decisions.md")
	if err := os.WriteFile(p, []byte("| 만료 | 401 |"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 0 {
		t.Errorf("결정 기록만 바뀌었는데 다시 검사함: %v", e.e2e.calls)
	}
}
