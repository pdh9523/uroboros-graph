package verify

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/nodes/dev"
)

// ---- RetryFlaky (순수 로직) ----

func fail(names ...string) E2EResult { return E2EResult{Failed: names, Output: "실패 출력"} }
func pass() E2EResult                { return E2EResult{Passed: true} }

// script 는 호출 순서대로 결과를 돌려주고 호출 횟수를 센다.
func script(rs ...E2EResult) (func(context.Context, int) (E2EResult, error), *int) {
	n := 0
	return func(_ context.Context, i int) (E2EResult, error) {
		if i != n {
			panic("시도 번호가 호출 순서와 다르다")
		}
		r := rs[min(n, len(rs)-1)]
		n++
		return r, nil
	}, &n
}

func TestRetryFlakyPassFirstDoesNotRetry(t *testing.T) {
	f, n := script(pass())
	o, err := RetryFlaky(context.Background(), 3, f)
	if err != nil || *n != 1 || !o.Result.Passed || o.Attempts != 1 || len(o.Flaky) != 0 {
		t.Errorf("%+v %v calls=%d", o, err, *n)
	}
}

func TestRetryFlakyFailThenPassIsFlaky(t *testing.T) {
	f, n := script(fail("TestB", "TestA", "TestB"), pass())
	o, err := RetryFlaky(context.Background(), 1, f)
	if err != nil || *n != 2 || !o.Result.Passed || o.Attempts != 2 {
		t.Fatalf("%+v %v", o, err)
	}
	if strings.Join(o.Flaky, ",") != "TestA,TestB" {
		t.Errorf("먼저 실패한 테스트는 정렬·중복 제거해 기록: %v", o.Flaky)
	}
	if len(o.History) != 2 || len(o.History[1]) != 0 {
		t.Errorf("시도별 실패: %v", o.History)
	}
}

func TestRetryFlakyCollectsFailuresAcrossAllEarlierAttempts(t *testing.T) {
	f, n := script(fail("TestA"), fail("TestB"), pass())
	o, _ := RetryFlaky(context.Background(), 2, f)
	if *n != 3 || !o.Result.Passed || strings.Join(o.Flaky, ",") != "TestA,TestB" {
		t.Errorf("앞선 모든 시도의 실패를 기록: %+v calls=%d", o, *n)
	}
}

func TestRetryFlakyPersistentFailure(t *testing.T) {
	f, n := script(fail("TestA"), fail("TestA"))
	o, _ := RetryFlaky(context.Background(), 1, f)
	if *n != 2 || o.Result.Passed || o.Attempts != 2 || len(o.Flaky) != 0 || !o.StableFailure() {
		t.Errorf("같은 테스트가 계속 실패: %+v", o)
	}
	f2, _ := script(fail("TestA"), fail("TestB"))
	o2, _ := RetryFlaky(context.Background(), 1, f2)
	if o2.Result.Passed || o2.StableFailure() || o2.Result.Failed[0] != "TestB" {
		t.Errorf("시도마다 달라도 통과한 시도가 없으면 실패(마지막 시도의 결과): %+v", o2)
	}
	// 한 번만 시도했으면 안정성을 판단할 수 없다.
	f3, _ := script(fail("TestA"))
	o3, _ := RetryFlaky(context.Background(), 0, f3)
	if o3.StableFailure() || o3.Attempts != 1 {
		t.Errorf("재시도 없음: %+v", o3)
	}
}

func TestRetryFlakyZeroRetriesRunsOnce(t *testing.T) {
	f, n := script(fail("TestA"), pass())
	o, _ := RetryFlaky(context.Background(), 0, f)
	if *n != 1 || o.Result.Passed {
		t.Errorf("재시도 0회: calls=%d %+v", *n, o)
	}
}

func TestRetryFlakyDoesNotRetryWhenTestsCouldNotRun(t *testing.T) {
	// 실패한 테스트가 없는데 통과도 아님 = 컴파일·환경 문제. 재시도해도 의미가 없고 제품 결함의 증거도 아니다.
	f, n := script(E2EResult{Passed: false, Output: "build failed"}, pass())
	o, err := RetryFlaky(context.Background(), 3, f)
	if err != nil || *n != 1 || o.Result.Passed {
		t.Errorf("%+v %v calls=%d", o, err, *n)
	}
}

func TestRetryFlakyFirstAttemptErrorIsReturnedAsIs(t *testing.T) {
	boom := errors.New("배포 실패")
	n := 0
	_, err := RetryFlaky(context.Background(), 3, func(context.Context, int) (E2EResult, error) { n++; return E2EResult{}, boom })
	if !errors.Is(err, boom) || n != 1 {
		t.Errorf("처음 시도의 오류는 그대로, 재시도 없음: %v calls=%d", err, n)
	}
}

// 재시도를 못 했다고 처음의 실패를 숨기면 안 된다(실패를 통과로 바꾸는 가장 쉬운 길이다).
func TestRetryFlakyRetryErrorKeepsTheOriginalFailure(t *testing.T) {
	n := 0
	o, err := RetryFlaky(context.Background(), 2, func(_ context.Context, i int) (E2EResult, error) {
		n++
		if i == 0 {
			return fail("TestA"), nil
		}
		return E2EResult{}, errors.New("포트 사용 중")
	})
	if err != nil || n != 2 || o.Result.Passed || o.Result.Failed[0] != "TestA" || o.Attempts != 1 || o.RetryErr == nil || !strings.Contains(o.RetryErr.Error(), "포트 사용 중") {
		t.Errorf("처음의 실패를 그대로 돌려주고 이유를 남겨야 함: %+v %v", o, err)
	}
	// 재시도가 테스트를 실행하지 못한 경우도 같다.
	f, _ := script(fail("TestA"), E2EResult{Output: "컴파일 오류"})
	o, _ = RetryFlaky(context.Background(), 2, f)
	if o.Result.Passed || o.Result.Failed[0] != "TestA" || o.RetryErr == nil {
		t.Errorf("재시도가 실행되지 못함: %+v", o)
	}
}

func TestRetryFlakyStopsWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	_, err := RetryFlaky(ctx, 5, func(context.Context, int) (E2EResult, error) { n++; cancel(); return fail("TestA"), nil })
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Errorf("취소되면 재시도하지 않고 오류: %v calls=%d", err, n)
	}
}

// ---- verify 노드 ----

func withRetries(e *env, n int) { e.node.Cfg.E2ERetries = n }

func TestFlakyFailureThenPassPromotesRecordsEvidenceAndFilesNoBug(t *testing.T) {
	e := newEnv(t, "A")
	withRetries(e, 1)
	e.e2e.seq = map[string][]E2EResult{"A": {fail("TestRace"), pass()}}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 0 {
		t.Errorf("재시도에서 통과하면 버그 티켓을 만들면 안 됨: %+v", e.dev.created)
	}
	if len(e.spec.merged) != 1 || len(e.e2e.calls) != 2 {
		t.Errorf("통과로 보고 승격: merged=%v calls=%v", e.spec.merged, e.e2e.calls)
	}
	// 재시도는 새 배포 환경에서, 두 환경 모두 정리한다.
	if len(e.deployer.deploys) != 2 || e.deployer.stopped != 2 {
		t.Errorf("재시도는 새 배포 환경: deploys=%v stopped=%d", e.deployer.deploys, e.deployer.stopped)
	}
	r, _ := catalogAt(t, e.specWS.dirs[0]).Get("A")
	if r.Status != core.Verified || r.Evidence == nil || r.Evidence.Flaky != "TestRace" {
		t.Errorf("간헐 실패를 증거 원장에 기록: %+v", r.Evidence)
	}
	if !strings.Contains(e.draft.specs[0].Body, "간헐 실패") || !strings.Contains(e.draft.specs[0].Body, "TestRace") {
		t.Errorf("승격 PR 본문에 간헐 실패를 알려야 함: %s", e.draft.specs[0].Body)
	}
	if !strings.Contains(joined(rep), "간헐 실패 후 통과(TestRace, 2회 시도") {
		t.Errorf("리포트: %s", joined(rep))
	}
}

func TestCleanPassRecordsNoFlakyAndRunsOnce(t *testing.T) {
	e := newEnv(t, "A")
	withRetries(e, 2)
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	r, _ := catalogAt(t, e.specWS.dirs[0]).Get("A")
	if len(e.e2e.calls) != 1 || len(e.deployer.deploys) != 1 || r.Evidence == nil || r.Evidence.Flaky != "" {
		t.Errorf("한 번에 통과하면 재시도·기록 없음: calls=%v deploys=%v ev=%+v", e.e2e.calls, e.deployer.deploys, r.Evidence)
	}
	if strings.Contains(e.draft.specs[0].Body, "간헐") {
		t.Errorf("승격 PR 본문: %s", e.draft.specs[0].Body)
	}
}

func TestPersistentFailureStillFilesBugWithRetryHistory(t *testing.T) {
	e := newEnv(t, "A")
	withRetries(e, 1)
	e.e2e.byReq["A"] = E2EResult{Failed: []string{"TestLogout"}, Output: "boom"}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 || len(e.spec.merged) != 0 || len(e.e2e.calls) != 2 {
		t.Fatalf("계속 실패하면 버그: created=%d merged=%v calls=%v", len(e.dev.created), e.spec.merged, e.e2e.calls)
	}
	body := e.dev.created[0].Body
	for _, frag := range []string{"## 재시도", "총 2회 실행했고 모두 실패", "1회차 실패: TestLogout", "2회차 실패: TestLogout", "결정적 실패일 가능성이 높습니다"} {
		if !strings.Contains(body, frag) {
			t.Errorf("버그 티켓에 %q 가 있어야 함:\n%s", frag, body)
		}
	}
	if !strings.Contains(joined(rep), "E2E 실패 1건(리비전 D1, 2회 시도)") {
		t.Errorf("리포트: %s", joined(rep))
	}
}

func TestVaryingFailuresAreStillABugButSaySo(t *testing.T) {
	e := newEnv(t, "A")
	withRetries(e, 1)
	e.e2e.seq = map[string][]E2EResult{"A": {fail("TestX"), fail("TestY")}}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 || !strings.Contains(e.dev.created[0].Body, "시도마다 실패한 테스트가 달라") || strings.Contains(e.dev.created[0].Body, "결정적 실패일 가능성") {
		t.Errorf("통과한 시도가 없으면 버그로 발행하되 간헐 요소를 알려야 함: %+v", e.dev.created)
	}
}

func TestNoRetriesConfiguredKeepsOriginalBehavior(t *testing.T) {
	e := newEnv(t, "A")
	e.e2e.byReq["A"] = E2EResult{Failed: []string{"TestLogout"}, Output: "boom"}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 1 || len(e.deployer.deploys) != 1 || len(e.dev.created) != 1 || strings.Contains(e.dev.created[0].Body, "## 재시도") {
		t.Errorf("재시도 0회: calls=%v deploys=%v tickets=%d", e.e2e.calls, e.deployer.deploys, len(e.dev.created))
	}
}

// 재시도 환경을 만들지 못했다고 처음의 실패를 숨기면 안 된다: 버그 티켓은 그대로 발행하고 이유를 남긴다.
func TestRetryDeployFailureDoesNotHideTheFailure(t *testing.T) {
	e := newEnv(t, "A")
	withRetries(e, 1)
	e.deployer.failFrom, e.deployer.failErr = 2, errors.New("포트 사용 중")
	e.e2e.byReq["A"] = E2EResult{Failed: []string{"TestLogout"}, Output: "boom"}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 || len(e.spec.merged) != 0 || !strings.Contains(e.dev.created[0].Body, "재시도를 끝까지 하지 못했습니다") || !strings.Contains(e.dev.created[0].Body, "포트 사용 중") {
		t.Errorf("처음의 실패는 그대로 버그: %+v", e.dev.created)
	}
	if !strings.Contains(joined(rep), "처음의 실패를 그대로 처리") {
		t.Errorf("리포트: %s", joined(rep))
	}
}

func TestNoRetryWhenTestsCouldNotRunOrRevisionDoesNotBuild(t *testing.T) {
	e := newEnv(t, "A")
	withRetries(e, 2)
	e.e2e.byReq["A"] = E2EResult{Passed: false, Output: "build failed"}
	if _, err := e.run(); err == nil || len(e.e2e.calls) != 1 || len(e.dev.created) != 0 {
		t.Errorf("실행하지 못한 것은 재시도·티켓 없음: err=%v calls=%v tickets=%d", err, e.e2e.calls, len(e.dev.created))
	}
	e2 := newEnv(t, "A")
	withRetries(e2, 2)
	e2.deployer.deployErr = &RevisionError{Phase: "빌드", Output: "undefined: x"}
	if _, err := e2.run(); err != nil {
		t.Fatal(err)
	}
	if len(e2.deployer.deploys) != 1 || len(e2.dev.created) != 1 {
		t.Errorf("빌드되지 않는 리비전은 결정적이므로 재시도 없이 버그: deploys=%v tickets=%d", e2.deployer.deploys, len(e2.dev.created))
	}
}

func TestPromotionBodyAndRetrySectionRendering(t *testing.T) {
	if b := promotionBody("A", "abc", nil); strings.Contains(b, "간헐") {
		t.Errorf("간헐 없으면 언급하지 않음: %s", b)
	}
	if b := promotionBody("A", "abc", []string{"T1", "T2"}); !strings.Contains(b, "T1, T2") || !strings.Contains(b, "evidence.flaky") {
		t.Errorf("%s", b)
	}
	if RetrySection(Outcome{Attempts: 1}) != "" {
		t.Error("재시도하지 않았으면 섹션 없음")
	}
	_ = dev.SnapshotDir
}
