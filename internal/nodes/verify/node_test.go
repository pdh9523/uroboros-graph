package verify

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
)

// ---- fakes ----

type created struct {
	Title, Body string
	Labels      []string
}

type fakeDev struct {
	tickets []github.Issue
	merged  []github.PR
	created []created
}

func (f *fakeDev) ListIssues(_ context.Context, _ string, labels ...string) ([]github.Issue, error) {
	var out []github.Issue
	for _, is := range f.tickets {
		ok := true
		for _, l := range labels {
			if !has(is.Labels, l) {
				ok = false
			}
		}
		if ok {
			out = append(out, is)
		}
	}
	return out, nil
}
func (f *fakeDev) ListPRs(context.Context, string) ([]github.PR, error) { return f.merged, nil }
func (f *fakeDev) CreateIssue(_ context.Context, title, body string, labels ...string) (string, error) {
	f.created = append(f.created, created{title, body, labels})
	return fmt.Sprintf("https://dev/issues/%d", 50+len(f.created)), nil
}
func (f *fakeDev) EnsureLabel(context.Context, string, string) error { return nil }

type fakeSpec struct {
	open     []github.PR
	ready    []int
	merged   []int
	mergeErr error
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

type fakeFE struct {
	issues  []github.Issue
	created []created
}

func (f *fakeFE) ListIssues(context.Context, string, ...string) ([]github.Issue, error) {
	return f.issues, nil
}
func (f *fakeFE) CreateIssue(_ context.Context, title, body string, labels ...string) (string, error) {
	f.created = append(f.created, created{title, body, labels})
	return "https://fe/issues/1", nil
}
func (f *fakeFE) EnsureLabel(context.Context, string, string) error { return nil }

type fakeDeployer struct {
	deployed  string
	deployErr error
	env       map[string]string
	deploys   []string
	stopped   int
	// failFrom 이 0보다 크면 failFrom 번째 이후의 배포가 failErr 로 실패한다(재시도 배포 실패 시험용).
	failFrom int
	failErr  error
}

func (f *fakeDeployer) Deployed(context.Context) (string, error) { return f.deployed, nil }
func (f *fakeDeployer) Deploy(_ context.Context, rev string) (Deployment, error) {
	f.deploys = append(f.deploys, rev)
	if f.failFrom > 0 && len(f.deploys) >= f.failFrom {
		return Deployment{}, f.failErr
	}
	if f.deployErr != nil {
		return Deployment{}, f.deployErr
	}
	return Deployment{Revision: rev, Env: f.env, Stop: func() { f.stopped++ }}, nil
}

type fakeE2E struct {
	byReq map[string]E2EResult // e2eDir의 요구사항 ID → 결과
	err   map[string]error
	calls []string
	envs  []map[string]string
	// seq 는 요구사항별로 호출 순서대로 돌려줄 결과다(다 쓰면 byReq).
	seq map[string][]E2EResult
}

func (f *fakeE2E) Run(_ context.Context, dir string, env map[string]string) (E2EResult, error) {
	id := filepath.Base(filepath.Dir(dir)) // .../specs/<ID>/e2e
	f.calls = append(f.calls, id)
	f.envs = append(f.envs, env)
	if e := f.err[id]; e != nil {
		return E2EResult{}, e
	}
	if q := f.seq[id]; len(q) > 0 {
		f.seq[id] = q[1:]
		return q[0], nil
	}
	return f.byReq[id], nil
}

type fakeGit struct{ anc map[string]bool }

func (f *fakeGit) IsAncestor(_ context.Context, a, d string) (bool, error) {
	return f.anc[a+">"+d], nil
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
	root string // 카탈로그를 복사해 올 곳(스펙 저장소용), 비우면 빈 디렉터리
	tmp  string
	n    int
	dirs []string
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
	w.dirs = append(w.dirs, dir)
	return dir, false, func() {}, nil
}

type fakeDraft struct{ specs []ai.DraftSpec }

func (d *fakeDraft) Sync(_ context.Context, s ai.DraftSpec) (string, error) {
	d.specs = append(d.specs, s)
	return "https://spec/pull/21", nil
}

// ---- 환경 ----

type env struct {
	t        *testing.T
	root     string
	dev      *fakeDev
	spec     *fakeSpec
	fe       *fakeFE
	deployer *fakeDeployer
	e2e      *fakeE2E
	git      *fakeGit
	ai       *fakeAI
	devWS    *fakeWS
	specWS   *fakeWS
	draft    *fakeDraft
	node     *Node
}

func writeSpec(t *testing.T, root, id, contract string) {
	t.Helper()
	for rel, c := range map[string]string{"contract.md": contract, "acceptance.md": "- ...", "e2e/x_test.go": "package e2e"} {
		p := filepath.Join(root, "specs", id, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(c), 0o644)
	}
}

// newEnv는 확정된 요구사항 ids(우선순위는 순서대로)와 확정 전 요구사항 C를 가진 스펙 저장소를 만든다.
// 각 확정 요구사항에는 현재 스펙으로 구현이 끝나(티켓 닫힘) 병합된 PR이 있고, 병합 커밋은 배포 리비전에 포함된다.
func newEnv(t *testing.T, ids ...string) *env {
	t.Helper()
	root := t.TempDir()
	cat := core.NewCatalog()
	for i, id := range ids {
		if err := cat.Register(core.Requirement{ID: id, Title: "제목" + id, Priority: i + 1}, core.Upstream, core.Human); err != nil {
			t.Fatal(err)
		}
		if err := cat.Transition(id, core.Confirmed, core.SpecDrive, core.Human); err != nil {
			t.Fatal(err)
		}
		writeSpec(t, root, id, "POST /"+id)
	}
	if err := cat.Register(core.Requirement{ID: "C", Title: "확정 전", Priority: 99}, core.Upstream, core.Human); err != nil {
		t.Fatal(err)
	}
	if err := cat.Save(filepath.Join(root, specdrive.CatalogFile)); err != nil {
		t.Fatal(err)
	}

	e := &env{t: t, root: root, dev: &fakeDev{}, spec: &fakeSpec{}, fe: &fakeFE{},
		deployer: &fakeDeployer{deployed: "D1", env: map[string]string{"BASE_URL": "http://x"}},
		e2e:      &fakeE2E{byReq: map[string]E2EResult{}, err: map[string]error{}},
		git:      &fakeGit{anc: map[string]bool{}},
		ai:       &fakeAI{},
		devWS:    &fakeWS{tmp: t.TempDir()}, specWS: &fakeWS{root: root, tmp: t.TempDir()}, draft: &fakeDraft{}}
	for i, id := range ids {
		e.implemented(id, 10+i, fmt.Sprintf("m-%s", id))
		e.e2e.byReq[id] = E2EResult{Passed: true, Output: "ok"}
	}
	e.ai.handler = func(ai.Session) ai.Result { return ai.Result{Outcome: ai.Completed, Output: noAnalysis, CostUSD: 0.2} }
	e.node = &Node{Cfg: Config{SpecRoot: root, SpecRepo: "o/spec", Now: func() time.Time { return time.Date(2026, 11, 18, 3, 4, 5, 0, time.UTC) }}, Dev: e.dev, Spec: e.spec, FE: e.fe,
		Deploy: e.deployer, E2E: e.e2e, Git: e.git, AI: e.ai, DevWS: e.devWS, SpecWS: e.specWS, SpecDraft: e.draft}
	return e
}

const noAnalysis = "```json\n{\"title\":\"\",\"phenomenon\":\"\",\"cause\":\"\",\"files\":[]}\n```"

func (e *env) hash(id string) string {
	e.t.Helper()
	hs, err := dev.ComputeHashes(e.root, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return hs.Contract // 티켓 마커는 계약 해시다
}

// implemented는 id의 구현 티켓(닫힘, 현재 스펙 기준)과 병합된 구현 PR(병합 커밋 sha)을 만들고 배포 리비전에 포함시킨다.
func (e *env) implemented(id string, ticket int, sha string) {
	e.t.Helper()
	e.dev.tickets = append(e.dev.tickets, github.Issue{Number: ticket, State: "CLOSED",
		Labels: []string{dev.LabelTicket, "req:" + id}, Body: dev.TicketBody(core.Requirement{ID: id, Title: "t"}, e.hash(id), "o/spec")})
	e.dev.merged = append(e.dev.merged, github.PR{Number: ticket + 100, Head: dev.Branch(id), State: "MERGED", MergeSHA: sha})
	e.git.anc[sha+">D1"] = true
}

func (e *env) run() (*Report, error) { return e.node.Run(context.Background()) }

func has(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func catalogAt(t *testing.T, dir string) *core.Catalog {
	t.Helper()
	c, err := core.Load(filepath.Join(dir, specdrive.CatalogFile))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func joined(rep *Report) string { return strings.Join(rep.Actions, "\n") }

// ---- 통과 ----

func TestPassPromotesViaAutoMergedPRAndAnnouncesToFE(t *testing.T) {
	e := newEnv(t, "A")
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.deployer.deploys) != 1 || e.deployer.deploys[0] != "D1" {
		t.Errorf("배포 리비전을 검증해야 함: %v", e.deployer.deploys)
	}
	if e.e2e.envs[0]["BASE_URL"] != "http://x" {
		t.Errorf("배포 환경 변수가 E2E에 전달돼야 함: %v", e.e2e.envs[0])
	}
	if e.deployer.stopped != 1 {
		t.Error("검증 후 배포 환경을 정리해야 함")
	}
	// 승격 PR: 사람 승인 없이 자동 병합
	if len(e.specWS.dirs) != 1 {
		t.Fatalf("승격 워크트리: %v", e.specWS.dirs)
	}
	if r, _ := catalogAt(t, e.specWS.dirs[0]).Get("A"); r.Status != core.Verified {
		t.Errorf("승격 브랜치의 카탈로그에서 A가 verified여야 함: %v", r.Status)
	}
	if len(e.draft.specs) == 1 && (!strings.Contains(e.draft.specs[0].CommitMessage, "A 검증 완료") || strings.HasPrefix(e.draft.specs[0].CommitMessage, "wip")) {
		t.Errorf("승격 커밋 메시지가 의미 있어야 함(실제 실행에서 wip로 남은 문제): %q", e.draft.specs[0].CommitMessage)
	}
	if len(e.draft.specs) != 1 || !strings.Contains(e.draft.specs[0].Title, "[verify] A 검증 완료") || e.draft.specs[0].Branch != "verify/A" {
		t.Errorf("승격 PR: %+v", e.draft.specs)
	}
	if len(e.spec.ready) != 1 || len(e.spec.merged) != 1 || e.spec.merged[0] != 21 {
		t.Errorf("ready=%v merged=%v", e.spec.ready, e.spec.merged)
	}
	// FE 통합 요청
	if len(e.fe.created) != 1 {
		t.Fatalf("FE 이슈: %+v", e.fe.created)
	}
	fe := e.fe.created[0]
	if !strings.Contains(fe.Title, "[API] A") || !has(fe.Labels, LabelAPIReady) || !has(fe.Labels, "req:A") ||
		!strings.Contains(fe.Body, "https://github.com/o/spec/blob/main/specs/A/contract.md") || !strings.Contains(fe.Body, "D1") {
		t.Errorf("FE 이슈: %+v", fe)
	}
	if len(e.dev.created) != 0 {
		t.Error("통과인데 버그 티켓이 생김")
	}
	if !strings.Contains(joined(rep), "verified") {
		t.Errorf("리포트: %v", rep.Actions)
	}
}

func TestPassWithoutFERepoStillPromotes(t *testing.T) {
	e := newEnv(t, "A")
	e.node.FE = nil
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.spec.merged) != 1 {
		t.Error("FE 저장소가 없어도 승격은 돼야 함")
	}
}

func TestFEIssueIsNotDuplicatedOnRetry(t *testing.T) {
	e := newEnv(t, "A")
	e.fe.issues = []github.Issue{{Number: 1, Labels: []string{LabelAPIReady, "req:A"}}}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.fe.created) != 0 {
		t.Error("이미 통합 요청이 있는데 또 발행함(승격이 실패해 재시도되는 경우 중복된다)")
	}
	if len(e.spec.merged) != 1 {
		t.Error("승격은 계속 진행돼야 함")
	}
}

func TestFailedMergeLeavesPRAndRetriesWithoutNewPR(t *testing.T) {
	e := newEnv(t, "A")
	e.spec.mergeErr = errors.New("보호 규칙")
	if _, err := e.run(); err == nil || !strings.Contains(err.Error(), "보호 규칙") {
		t.Fatalf("병합 실패를 오류로 보고해야 함: %v", err)
	}
	// 다음 사이클: 이전 시도의 PR이 남아 있다. 새 PR을 만들지 않고 그것을 병합한다.
	e.spec.mergeErr = nil
	e.spec.open = []github.PR{{Number: 21, Head: "verify/A", State: "OPEN"}}
	before := len(e.draft.specs)
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.draft.specs) != before {
		t.Error("남아 있는 승격 PR을 재사용하지 않고 새로 만듦")
	}
	if len(e.spec.merged) != 1 || e.spec.merged[0] != 21 {
		t.Errorf("재시도에서 기존 PR #21을 병합해야 함: %v", e.spec.merged)
	}
}

// ---- 실패 ----

func TestFailureFilesBugTicketWithAnalysisAndDoesNotPromote(t *testing.T) {
	e := newEnv(t, "A")
	e.e2e.byReq["A"] = E2EResult{Passed: false, Failed: []string{"TestAC5_ValidationNotCounted", "TestAC9"}, Output: "expected 422 got 400\nFAIL"}
	e.ai.handler = func(s ai.Session) ai.Result {
		return ai.Result{Outcome: ai.Completed, CostUSD: 0.3, Output: "분석했다\n```json\n" +
			`{"title":"검증 실패가 실패 횟수에 포함됨","phenomenon":"422 응답이 잠금 카운트를 올린다","cause":"login.go:88 에서 검증 전에 카운트를 올린다","files":["internal/login/login.go:88"]}` + "\n```"}
	}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 {
		t.Fatalf("버그 티켓 1개: %+v", e.dev.created)
	}
	b := e.dev.created[0]
	if !strings.Contains(b.Title, "[A] 버그: 검증 실패가 실패 횟수에 포함됨") ||
		!has(b.Labels, dev.LabelTicket) || !has(b.Labels, dev.LabelBug) || !has(b.Labels, "req:A") {
		t.Errorf("버그 티켓: %+v", b)
	}
	for _, frag := range []string{"TestAC5_ValidationNotCounted", "TestAC9", "expected 422 got 400", "login.go:88", "D1", "m-A", "$0.30"} {
		if !strings.Contains(b.Body, frag) {
			t.Errorf("버그 티켓 본문에 %q 없음:\n%s", frag, b.Body)
		}
	}
	// 같은 스펙 해시 마커가 있어야 dev 노드가 '스펙이 바뀌어 재구현이 필요하다'고 오해하지 않는다.
	if h, ok := dev.TicketSpecHash(b.Body); !ok || h != e.hash("A") {
		t.Errorf("버그 티켓에 현재 스펙 해시 마커가 있어야 함: %q ok=%v", h, ok)
	}
	if len(e.spec.merged) != 0 || len(e.draft.specs) != 0 || len(e.fe.created) != 0 {
		t.Error("실패했는데 승격하거나 FE에 알림")
	}
	if e.deployer.stopped != 1 {
		t.Error("실패해도 배포 환경을 정리해야 함")
	}
	// 분석 세션은 읽기 전용이고 실패 정보를 받는다.
	s := e.ai.sessions[0]
	if contains(s.AllowedTools, "Edit") || contains(s.AllowedTools, "Write") || s.PermissionMode == "acceptEdits" {
		t.Errorf("분석 세션은 읽기 전용이어야 함: %+v", s)
	}
	if !strings.Contains(s.Prompt, "TestAC5_ValidationNotCounted") || !strings.Contains(s.Prompt, "expected 422 got 400") {
		t.Error("분석 프롬프트에 실패한 테스트와 출력이 있어야 함")
	}
	if !strings.Contains(joined(rep), "버그 티켓 발행") {
		t.Errorf("리포트: %v", rep.Actions)
	}
}

func contains(s []string, v string) bool { return has(s, v) }

func TestFailureStillFilesBugTicketWhenAnalysisFails(t *testing.T) {
	for name, handler := range map[string]func(ai.Session) ai.Result{
		"세션 실패":   func(ai.Session) ai.Result { return ai.Result{Outcome: ai.Failed} },
		"형식 위반":   func(ai.Session) ai.Result { return ai.Result{Outcome: ai.Completed, Output: "원인은 모르겠다"} },
		"턴 한도 초과": func(ai.Session) ai.Result { return ai.Result{Outcome: ai.TurnLimit} },
	} {
		e := newEnv(t, "A")
		e.e2e.byReq["A"] = E2EResult{Passed: false, Failed: []string{"TestAC1"}, Output: "boom"}
		e.ai.handler = handler
		if _, err := e.run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(e.dev.created) != 1 {
			t.Fatalf("%s: 분석이 실패해도 실패 사실은 버그 티켓으로 남아야 함", name)
		}
		b := e.dev.created[0]
		if !strings.Contains(b.Title, "TestAC1 실패") || !strings.Contains(b.Body, "원인 분석 없이 발행") || !strings.Contains(b.Body, "boom") {
			t.Errorf("%s: 분석 없는 버그 티켓: %+v", name, b)
		}
	}
}

// 배포 리비전 자체가 빌드·기동되지 않으면 제품 결함이다. 오류만 반복 보고하면 아무도 고치지 않는다.
func TestRevisionThatDoesNotBuildOrStartFilesBugTicket(t *testing.T) {
	for phase, output := range map[string]string{
		"빌드": "internal/login/session.go:37:9: declared and not used: v",
		"기동": "panic: SEED_ACCOUNTS 파싱 실패",
	} {
		e := newEnv(t, "A")
		e.deployer.deployErr = &RevisionError{Phase: phase, Output: output}
		rep, err := e.run()
		if err != nil {
			t.Fatalf("%s: 제품 결함은 오류가 아니라 버그 티켓으로 처리돼야 함: %v", phase, err)
		}
		if len(e.dev.created) != 1 {
			t.Fatalf("%s: 버그 티켓 1개: %+v", phase, e.dev.created)
		}
		b := e.dev.created[0]
		if !strings.Contains(b.Title, "리비전 "+phase+" 실패") || !has(b.Labels, dev.LabelBug) || !strings.Contains(b.Body, output) {
			t.Errorf("%s: 버그 티켓: %+v", phase, b)
		}
		if h, ok := dev.TicketSpecHash(b.Body); !ok || h != e.hash("A") {
			t.Errorf("%s: 스펙 해시 마커가 있어야 함", phase)
		}
		if len(e.e2e.calls) != 0 || len(e.spec.merged) != 0 {
			t.Errorf("%s: E2E를 돌리거나 승격하면 안 됨", phase)
		}
		if !strings.Contains(joined(rep), "버그로 처리") {
			t.Errorf("%s: 리포트: %v", phase, rep.Actions)
		}
		// 다음 사이클: 버그 티켓이 열려 있으므로 같은 실패로 티켓을 또 만들지 않는다.
		e.dev.tickets = append(e.dev.tickets, github.Issue{Number: 70, State: "OPEN", Labels: []string{dev.LabelTicket, dev.LabelBug, "req:A"}})
		before := len(e.dev.created)
		if _, err := e.run(); err != nil || len(e.dev.created) != before {
			t.Errorf("%s: 열린 버그 티켓이 있는데 또 발행함", phase)
		}
	}
}

func TestMultipleFailuresTitleSummarizes(t *testing.T) {
	if got := failureTitle(Analysis{}, []string{"TestA", "TestB", "TestC"}); got != "TestA 외 2건 실패" {
		t.Errorf("%q", got)
	}
}

// ---- 제품 버그가 아닌 실패는 티켓을 만들지 않는다 ----

func TestInfrastructureProblemsDoNotFileBugs(t *testing.T) {
	cases := map[string]func(e *env){
		"E2E 실행기 오류":  func(e *env) { e.e2e.err["A"] = errors.New("go mod tidy 실패") },
		"배포 환경 준비 실패": func(e *env) { e.deployer.deployErr = errors.New("빌드 실패") },
		"테스트를 돌리지 못함(컴파일 오류 등)": func(e *env) {
			e.e2e.byReq["A"] = E2EResult{Passed: false, Failed: nil, Output: "[build failed]"}
		},
	}
	for name, setup := range cases {
		e := newEnv(t, "A")
		setup(e)
		if _, err := e.run(); err == nil {
			t.Errorf("%s: 오류로 보고돼야 함", name)
		}
		if len(e.dev.created) != 0 {
			t.Errorf("%s: 제품 버그의 증거가 없는데 버그 티켓이 생김: %+v", name, e.dev.created)
		}
		if len(e.spec.merged) != 0 {
			t.Errorf("%s: 승격되면 안 됨", name)
		}
	}
}

func TestOneRequirementFailingDoesNotBlockOthers(t *testing.T) {
	e := newEnv(t, "A", "B")
	e.e2e.err["A"] = errors.New("환경 문제")
	if _, err := e.run(); err == nil {
		t.Error("A의 오류가 보고돼야 함")
	}
	if len(e.spec.merged) != 1 {
		t.Errorf("A가 실패해도 B는 검증·승격돼야 함: merged=%v", e.spec.merged)
	}
}

// ---- 검증 대상 선별 ----

func TestOnlyConfirmedAndImplementedRequirementsAreVerified(t *testing.T) {
	e := newEnv(t, "A") // C는 확정 전
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	for _, id := range e.e2e.calls {
		if id == "C" {
			t.Error("확정 전 요구사항을 검증함")
		}
	}
}

func TestSkipConditions(t *testing.T) {
	cases := map[string]struct {
		mutate func(e *env)
		reason string
	}{
		"티켓이 아직 열림(구현 또는 버그 수정 진행 중)": {func(e *env) {
			e.dev.tickets[0].State = "OPEN"
		}, "진행 중"},
		"티켓이 없음": {func(e *env) { e.dev.tickets = nil }, "티켓 없음"},
		"구현 후 스펙이 바뀜": {func(e *env) {
			writeSpec(e.t, e.root, "A", "POST /A (v2)")
		}, "계약이 바뀌어"},
		"병합된 구현 PR이 없음":     {func(e *env) { e.dev.merged = nil }, "병합 커밋을 찾지 못함"},
		"구현 커밋이 아직 배포되지 않음": {func(e *env) { e.git.anc = map[string]bool{} }, "배포 대기"},
	}
	for name, tc := range cases {
		e := newEnv(t, "A")
		tc.mutate(e)
		rep, err := e.run()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(e.deployer.deploys) != 0 || len(e.e2e.calls) != 0 {
			t.Errorf("%s: 검증하면 안 됨", name)
		}
		if !strings.Contains(joined(rep), tc.reason) {
			t.Errorf("%s: 건너뛴 이유가 리포트에 있어야 함(%q): %v", name, tc.reason, rep.Actions)
		}
	}
}

func TestAlreadyVerifiedIsSkipped(t *testing.T) {
	e := newEnv(t, "A")
	cat := catalogAt(t, e.root)
	if err := cat.Transition("A", core.Verified, core.Verify, core.Auto); err != nil {
		t.Fatal(err)
	}
	cat.Save(filepath.Join(e.root, specdrive.CatalogFile))
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 0 {
		t.Error("이미 verified인 요구사항을 다시 검증함")
	}
}

func TestBugFixMergeTriggersReverification(t *testing.T) {
	e := newEnv(t, "A")
	// 처음 구현(#10)과 그 뒤 버그 수정(#60, 같은 스펙 해시 마커)이 모두 병합돼 닫혔다. 최신은 버그 티켓이다.
	e.dev.tickets = append(e.dev.tickets, github.Issue{Number: 60, State: "CLOSED",
		Labels: []string{dev.LabelTicket, dev.LabelBug, "req:A"}, Body: "버그\n\n" + dev.TicketMarker(e.hash("A"))})
	e.dev.merged = append(e.dev.merged, github.PR{Number: 160, Head: dev.Branch("A"), MergeSHA: "m-fix"})
	e.git.anc["m-fix>D1"] = true
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 1 || len(e.spec.merged) != 1 {
		t.Errorf("버그 수정이 배포됐으면 다시 검증해 승격해야 함: calls=%v merged=%v", e.e2e.calls, e.spec.merged)
	}
}

func TestBugFixNotYetDeployedWaits(t *testing.T) {
	e := newEnv(t, "A")
	e.dev.tickets = append(e.dev.tickets, github.Issue{Number: 60, State: "CLOSED",
		Labels: []string{dev.LabelTicket, dev.LabelBug, "req:A"}, Body: dev.TicketMarker(e.hash("A"))})
	e.dev.merged = append(e.dev.merged, github.PR{Number: 160, Head: dev.Branch("A"), MergeSHA: "m-fix"}) // 아직 배포 리비전에 없음
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 0 || !strings.Contains(joined(rep), "배포 대기") {
		t.Errorf("수정 커밋이 배포되기 전에는 다시 검증하면 안 됨: %v", rep.Actions)
	}
}

func TestVerifiesInPriorityOrder(t *testing.T) {
	e := newEnv(t, "A", "B")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(e.e2e.calls, ",") != "A,B" {
		t.Errorf("우선순위 순서: %v", e.e2e.calls)
	}
}

func TestParseAnalysis(t *testing.T) {
	a, err := ParseAnalysis("x\n```json\n{\"title\":\"t\",\"cause\":\"c\",\"files\":[\"a.go:1\"]}\n```")
	if err != nil || a.Title != "t" || a.Cause != "c" || len(a.Files) != 1 {
		t.Errorf("%+v %v", a, err)
	}
	for _, bad := range []string{"블록 없음", "```json\n{깨짐\n```"} {
		if _, err := ParseAnalysis(bad); err == nil {
			t.Errorf("%q 는 오류여야 함", bad)
		}
	}
}

func TestTailKeepsTheEnd(t *testing.T) {
	long := strings.Repeat("a", 100) + "끝"
	if got := tail(long, 10); !strings.HasSuffix(got, "끝") || len([]rune(got)) > 40 {
		t.Errorf("tail: %q", got)
	}
	if tail("짧음", 10) != "짧음" {
		t.Error("짧은 문자열은 그대로")
	}
}

// 승격은 증거 원장을 함께 남긴다: 어떤 리비전을 어떤 계약·E2E 버전으로 검증했는가.
func TestPromotionRecordsEvidenceLedger(t *testing.T) {
	e := newEnv(t, "A")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.specWS.dirs) != 1 {
		t.Fatalf("승격 워크트리: %v", e.specWS.dirs)
	}
	r, _ := catalogAt(t, e.specWS.dirs[0]).Get("A")
	hs, _ := dev.ComputeHashes(e.root, "A")
	want := core.Evidence{Rev: "D1", ContractHash: hs.Contract, E2EHash: hs.E2E, At: "2026-11-18T03:04:05Z"}
	if r.Status != core.Verified || r.Evidence == nil || *r.Evidence != want {
		t.Errorf("승격과 함께 증거가 기록돼야 함: %+v want %+v", r.Evidence, want)
	}
}

// E2E나 결정 기록만 바뀐 것은 재구현 사유가 아니다. 구현이 끝난 티켓은 그대로 현재이고 검증은 바뀐 E2E로 한다.
func TestNonContractChangeStillVerifiesButContractChangeDoesNot(t *testing.T) {
	e := newEnv(t, "A")
	writeSpecFile(t, e.root, "A", "e2e/x_test.go", "package e2e // 보강")
	writeSpecFile(t, e.root, "A", "decisions.md", "| 만료 | 401 |")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 1 || len(e.spec.merged) != 1 {
		t.Errorf("E2E·결정 기록만 바뀌었으면 검증해 승격해야 함: calls=%v merged=%v", e.e2e.calls, e.spec.merged)
	}
	// 승격 증거의 E2E 해시는 바뀐 E2E 기준이다.
	r, _ := catalogAt(t, e.specWS.dirs[0]).Get("A")
	hs, _ := dev.ComputeHashes(e.root, "A")
	if r.Evidence == nil || r.Evidence.E2EHash != hs.E2E {
		t.Errorf("증거는 현재 E2E 해시여야 함: %+v vs %s", r.Evidence, hs.E2E)
	}

	e2 := newEnv(t, "A")
	writeSpecFile(t, e2.root, "A", "contract.md", "POST /A (v2)")
	rep, err := e2.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e2.e2e.calls) != 0 || !strings.Contains(joined(rep), "계약이 바뀌어") {
		t.Errorf("계약이 바뀌었으면 재구현 전에는 검증하지 않음: %v", rep.Actions)
	}
}

func writeSpecFile(t *testing.T, root, id, rel, content string) {
	t.Helper()
	p := filepath.Join(root, "specs", id, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
