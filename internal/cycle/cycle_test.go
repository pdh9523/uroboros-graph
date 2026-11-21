package cycle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

// ---- 노드 이름 ----

func TestParseNodesNormalizesToCanonicalOrder(t *testing.T) {
	got, err := ParseNodes("audit, dev,verify,dev")
	if err != nil || strings.Join(got, ",") != "dev,verify,audit" {
		t.Errorf("정해진 순서·중복 제거: %v %v", got, err)
	}
	all, _ := ParseNodes("upstream,spec-drive,dev,verify,audit")
	if strings.Join(all, ",") != strings.Join(Canonical, ",") {
		t.Errorf("%v", all)
	}
	for _, bad := range []string{"", " , ", "dev;rm", "devx", "upstream,nope"} {
		if _, err := ParseNodes(bad); err == nil {
			t.Errorf("%q: 거부돼야 함", bad)
		}
	}
}

// ---- 반복 ----

type recorder struct {
	log  []string
	errs map[string][]error // 노드별 호출 순서대로의 오류
	n    map[string]int
}

func newRecorder() *recorder { return &recorder{errs: map[string][]error{}, n: map[string]int{}} }

func (r *recorder) node(name string) Node {
	return Node{Name: name, Run: func(context.Context) error {
		r.log = append(r.log, name)
		i := r.n[name]
		r.n[name]++
		if q := r.errs[name]; i < len(q) {
			return q[i]
		}
		return nil
	}}
}

func (r *recorder) nodes(names ...string) []Node {
	var ns []Node
	for _, n := range names {
		ns = append(ns, r.node(n))
	}
	return ns
}

// fps 는 호출 순서대로 지문을 돌려주고 호출 횟수를 센다(다 쓰면 마지막 값).
func fps(values ...string) (Fingerprint, *int) {
	n := 0
	return func(context.Context) (string, error) {
		v := values[min(n, len(values)-1)]
		n++
		return v, nil
	}, &n
}

func TestStopsAfterOnePassWhenNothingChanged(t *testing.T) {
	r := newRecorder()
	fp, calls := fps("a", "a")
	res, err := Run(context.Background(), r.nodes("upstream", "dev"), fp, Options{MaxPasses: 4})
	if err != nil || res.Passes != 1 || res.Stopped != "no-progress" || strings.Join(r.log, ",") != "upstream,dev" || *calls != 2 {
		t.Errorf("진행이 없으면 한 패스로 끝: %+v %v log=%v fp=%d", res, err, r.log, *calls)
	}
}

func TestRunsAnotherPassWhileProgressIsMade(t *testing.T) {
	r := newRecorder()
	fp, _ := fps("a", "b", "c", "c")
	res, err := Run(context.Background(), r.nodes("dev", "verify"), fp, Options{MaxPasses: 5})
	if err != nil || res.Passes != 3 || res.Stopped != "no-progress" || strings.Join(r.log, ",") != "dev,verify,dev,verify,dev,verify" {
		t.Errorf("a→b→c→c: 3패스 후 멈춤: %+v log=%v", res, r.log)
	}
}

func TestPassCountIsCapped(t *testing.T) {
	r := newRecorder()
	n := 0
	fp := func(context.Context) (string, error) { n++; return fmt.Sprint(n), nil } // 매번 달라진다
	res, err := Run(context.Background(), r.nodes("dev"), fp, Options{MaxPasses: 3})
	if err != nil || res.Passes != 3 || res.Stopped != "max-passes" || len(r.log) != 3 {
		t.Errorf("상한: %+v log=%v", res, r.log)
	}
}

func TestSinglePassSkipsFingerprintEntirely(t *testing.T) {
	r := newRecorder()
	fp, calls := fps("a", "b")
	res, _ := Run(context.Background(), r.nodes("dev"), fp, Options{MaxPasses: 1})
	if res.Passes != 1 || res.Stopped != "single" || *calls != 0 {
		t.Errorf("1패스는 지문을 계산하지 않는다(gh 호출 절약, 이전 동작과 같다): %+v fp=%d", res, *calls)
	}
	// 0 이하는 1로 본다.
	res, _ = Run(context.Background(), newRecorder().nodes("dev"), fp, Options{MaxPasses: 0})
	if res.Passes != 1 {
		t.Errorf("%+v", res)
	}
}

func TestNodeFailureDoesNotStopOthersAndOnlyLastPassCounts(t *testing.T) {
	r := newRecorder()
	r.errs["dev"] = []error{errors.New("일시적 오류"), nil} // 1패스에서 실패, 2패스에서 해소
	r.errs["audit"] = []error{nil, errors.New("계속 실패")}
	fp, _ := fps("a", "b", "b")
	res, err := Run(context.Background(), r.nodes("dev", "verify", "audit"), fp, Options{MaxPasses: 4})
	if res.Passes != 2 || strings.Join(r.log, ",") != "dev,verify,audit,dev,verify,audit" {
		t.Fatalf("한 노드의 실패가 나머지를 막으면 안 됨: %+v %v", res, r.log)
	}
	if err == nil || !strings.Contains(err.Error(), "audit: 계속 실패") || strings.Contains(err.Error(), "일시적") {
		t.Errorf("마지막 패스의 결과만 오류로 남는다: %v", err)
	}
	// 마지막 패스에도 실패한 노드가 없으면 성공이다.
	r2 := newRecorder()
	r2.errs["dev"] = []error{errors.New("일시적 오류")}
	fp2, _ := fps("a", "b", "b")
	if _, err := Run(context.Background(), r2.nodes("dev"), fp2, Options{MaxPasses: 4}); err != nil {
		t.Errorf("해소된 오류는 실패가 아니다: %v", err)
	}
}

func TestErrorWithoutProgressStopsAndIsReported(t *testing.T) {
	r := newRecorder()
	r.errs["dev"] = []error{errors.New("권한 없음"), errors.New("권한 없음")}
	fp, _ := fps("a", "a")
	res, err := Run(context.Background(), r.nodes("dev"), fp, Options{MaxPasses: 4})
	if res.Passes != 1 || err == nil || !strings.Contains(err.Error(), "dev: 권한 없음") {
		t.Errorf("진행 없이 실패하면 반복하지 않는다(같은 오류를 되풀이하지 않는다): %+v %v", res, err)
	}
}

func TestFingerprintErrorsNeverLoopForever(t *testing.T) {
	// 처음부터 계산하지 못하면 한 패스만 돈다.
	r := newRecorder()
	var out bytes.Buffer
	bad := func(context.Context) (string, error) { return "", errors.New("gh 실패") }
	res, err := Run(context.Background(), r.nodes("dev"), bad, Options{MaxPasses: 4, Out: &out})
	if err != nil || res.Passes != 1 || res.Stopped != "unknown" || !strings.Contains(out.String(), "한 패스만 돈다") {
		t.Errorf("처음 실패: %+v %v\n%s", res, err, out.String())
	}
	// 패스 뒤에 계산하지 못하면 거기서 멈춘다.
	r2 := newRecorder()
	n := 0
	flaky := func(context.Context) (string, error) {
		n++
		if n == 1 {
			return "a", nil
		}
		return "", errors.New("gh 실패")
	}
	res, _ = Run(context.Background(), r2.nodes("dev"), flaky, Options{MaxPasses: 4})
	if res.Passes != 1 || res.Stopped != "unknown" {
		t.Errorf("패스 뒤 실패: %+v", res)
	}
}

func TestCancellationStopsTheLoop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	nodes := []Node{{Name: "dev", Run: func(context.Context) error { calls++; cancel(); return nil }}}
	fp, _ := fps("a", "b")
	res, err := Run(ctx, nodes, fp, Options{MaxPasses: 4})
	if calls != 1 || res.Stopped != "canceled" || !errors.Is(err, context.Canceled) {
		t.Errorf("취소되면 더 돌지 않는다: calls=%d %+v %v", calls, res, err)
	}
}

func TestOutputMarksPassesAndNodes(t *testing.T) {
	r := newRecorder()
	var out bytes.Buffer
	fp, _ := fps("a", "b", "b")
	if _, err := Run(context.Background(), r.nodes("dev", "verify"), fp, Options{MaxPasses: 3, Out: &out}); err != nil {
		t.Fatal(err)
	}
	for _, frag := range []string{"=== 순환 1회차 ===", "--- dev", "--- verify", "진행이 있었다", "=== 순환 2회차 ===", "순환 종료: 2회 실행, 이유 no-progress"} {
		if !strings.Contains(out.String(), frag) {
			t.Errorf("출력에 %q 가 있어야 함:\n%s", frag, out.String())
		}
	}
}

// ---- 지문 ----

type fakeSrc struct {
	issues []github.Issue
	prs    []github.PR
	err    error
}

func (f *fakeSrc) ListIssues(context.Context, string, ...string) ([]github.Issue, error) {
	return f.issues, f.err
}
func (f *fakeSrc) ListPRs(context.Context, string) ([]github.PR, error) { return f.prs, f.err }

func catalogOf(t *testing.T, status core.Status) func(context.Context) (*core.Catalog, error) {
	return func(context.Context) (*core.Catalog, error) {
		c := core.NewCatalog()
		c.Requirements = []core.Requirement{{ID: "A", Title: "t", Status: status}}
		return c, nil
	}
}

func fp(t *testing.T, cat func(context.Context) (*core.Catalog, error), repos ...Repo) string {
	t.Helper()
	s, err := WorldFingerprint(context.Background(), cat, repos...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestWorldFingerprintDetectsEveryKindOfProgress(t *testing.T) {
	base := func() *fakeSrc {
		return &fakeSrc{
			issues: []github.Issue{{Number: 1, State: "OPEN", Labels: []string{"question", "req:A"}}},
			prs:    []github.PR{{Number: 2, State: "OPEN", SHA: "s1", Draft: true, Labels: []string{"req:A"}}},
		}
	}
	cat := catalogOf(t, core.Confirmed)
	ref := fp(t, cat, Repo{"spec", base()})

	cases := map[string]func(*fakeSrc){
		"AI가 새 커밋을 올림(PR head 변경)": func(s *fakeSrc) { s.prs[0].SHA = "s2" },
		"리뷰가 라벨을 바꿈(gate-passed)":  func(s *fakeSrc) { s.prs[0].Labels = append(s.prs[0].Labels, "gate-passed") },
		"초안이 해제됨":                  func(s *fakeSrc) { s.prs[0].Draft = false },
		"PR이 병합됨":                  func(s *fakeSrc) { s.prs[0].State = "MERGED" },
		"새 PR이 열림":                 func(s *fakeSrc) { s.prs = append(s.prs, github.PR{Number: 3, State: "OPEN", SHA: "x"}) },
		"새 이슈(질문·티켓)":              func(s *fakeSrc) { s.issues = append(s.issues, github.Issue{Number: 9, State: "OPEN"}) },
		"이슈가 닫힘":                   func(s *fakeSrc) { s.issues[0].State = "CLOSED" },
		"이슈 라벨 변경(need-human)":     func(s *fakeSrc) { s.issues[0].Labels = append(s.issues[0].Labels, "need-human") },
	}
	for name, mut := range cases {
		s := base()
		mut(s)
		if got := fp(t, cat, Repo{"spec", s}); got == ref {
			t.Errorf("%s: 지문이 달라져야 함", name)
		}
	}
	if fp(t, catalogOf(t, core.Verified), Repo{"spec", base()}) == ref {
		t.Error("카탈로그 상태 전이: 지문이 달라져야 함")
	}
}

func TestWorldFingerprintIgnoresNoiseAndOrdering(t *testing.T) {
	cat := catalogOf(t, core.Confirmed)
	a := &fakeSrc{
		issues: []github.Issue{{Number: 1, State: "open", Title: "가", Body: "나", Labels: []string{"b", "a"}}, {Number: 2, State: "OPEN"}},
		prs:    []github.PR{{Number: 5, State: "OPEN", SHA: "s", Title: "제목"}, {Number: 4, State: "OPEN", SHA: "t"}},
	}
	b := &fakeSrc{
		issues: []github.Issue{{Number: 2, State: "OPEN"}, {Number: 1, State: "OPEN", Title: "다른 제목", Body: "다른 본문", URL: "u", Labels: []string{"a", "b"}}},
		prs:    []github.PR{{Number: 4, State: "OPEN", SHA: "t"}, {Number: 5, State: "OPEN", SHA: "s", Title: "다른 제목"}},
	}
	if fp(t, cat, Repo{"spec", a}) != fp(t, cat, Repo{"spec", b}) {
		t.Error("조회 순서·라벨 순서·제목·본문·대소문자는 진행이 아니다(진행이 아닌 기록이 지문을 흔들면 헛돌게 된다)")
	}
}

func TestWorldFingerprintSeparatesRepositories(t *testing.T) {
	cat := catalogOf(t, core.Confirmed)
	pr := func() *fakeSrc { return &fakeSrc{prs: []github.PR{{Number: 5, State: "OPEN", SHA: "s"}}} }
	spec, dev := pr(), &fakeSrc{}
	a := fp(t, cat, Repo{"spec", spec}, Repo{"dev", dev})
	// 같은 번호의 PR 이 다른 저장소에 있으면 다른 상태다.
	b := fp(t, cat, Repo{"spec", &fakeSrc{}}, Repo{"dev", pr()})
	if a == b {
		t.Error("저장소를 구별해야 함")
	}
}

func TestWorldFingerprintPropagatesErrors(t *testing.T) {
	good := catalogOf(t, core.Confirmed)
	if _, err := WorldFingerprint(context.Background(), good, Repo{"spec", &fakeSrc{err: errors.New("gh 실패")}}); err == nil {
		t.Error("저장소 조회 실패는 오류(진행 없음으로 오인하면 안 된다)")
	}
	bad := func(context.Context) (*core.Catalog, error) { return nil, errors.New("카탈로그 없음") }
	if _, err := WorldFingerprint(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "카탈로그") {
		t.Errorf("%v", err)
	}
}

func TestWorldFingerprintSeparatesRepositoriesForIssues(t *testing.T) {
	cat := catalogOf(t, core.Confirmed)
	issue := func() *fakeSrc {
		return &fakeSrc{issues: []github.Issue{{Number: 5, State: "OPEN", Labels: []string{"question"}}}}
	}
	a := fp(t, cat, Repo{"spec", issue()}, Repo{"dev", &fakeSrc{}})
	b := fp(t, cat, Repo{"spec", &fakeSrc{}}, Repo{"dev", issue()})
	if a == b {
		t.Error("같은 번호의 이슈가 다른 저장소에 있으면 다른 상태다(스펙 저장소 #5 와 개발 저장소 #5)")
	}
}

// 처음 지문을 못 구했으면 이후 지문이 구해져도 기준이 없다: 헛돌지 않고 한 패스에서 멈춘다.
func TestFirstFingerprintFailureMeansASinglePassEvenIfLaterOnesWork(t *testing.T) {
	n := 0
	fp := func(context.Context) (string, error) {
		n++
		if n == 1 {
			return "", errors.New("일시적 gh 실패")
		}
		return fmt.Sprint(n), nil // 이후에는 매번 달라진다
	}
	r := newRecorder()
	res, err := Run(context.Background(), r.nodes("dev"), fp, Options{MaxPasses: 4})
	if err != nil || res.Passes != 1 || res.Stopped != "unknown" || len(r.log) != 1 {
		t.Errorf("기준을 못 구했으면 한 패스: %+v %v log=%v", res, err, r.log)
	}
}
