package audit

import (
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/nodes/verify"
)

func flakyEnv(t *testing.T, retries int) *env {
	t.Helper()
	e := newEnv(t, "A")
	e.node.Cfg.NoLogic = true
	e.node.Cfg.E2ERetries = retries
	return e
}

func failed(names ...string) verify.E2EResult { return verify.E2EResult{Failed: names, Output: "boom"} }

// 회귀 검사가 간헐적으로 실패했다가 새 배포 환경의 재시도에서 통과하면 통과로 본다. 버그 티켓·강등 없이 기록만 남긴다.
func TestRegressionFlakyFailureThenPassIsRecordedNotTicketed(t *testing.T) {
	e := flakyEnv(t, 1)
	e.e2e.seq = map[string][]verify.E2EResult{"A": {failed("TestRace"), {Passed: true}}}
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 0 || len(e.draft.specs) != 0 || len(e.spec.merged) != 0 {
		t.Errorf("간헐 실패는 티켓·강등을 만들지 않는다: %v %v", e.dev.created, e.draft.specs)
	}
	cmt := e.commentsOn(10)
	if !strings.Contains(cmt, "간헐 실패 후 재시도 통과") || !strings.Contains(cmt, "TestRace") || !strings.Contains(cmt, e2eMarker(e.key("A"))) {
		t.Errorf("티켓 코멘트에 간헐 실패를 남기고 통과 마커도 달아야 함: %s", cmt)
	}
	if !strings.Contains(joined(rep), "회귀 검사 간헐 실패 후 통과(TestRace, 2회 시도") {
		t.Errorf("리포트: %s", joined(rep))
	}
	// 첫 시도는 사이클이 공유하는 배포, 재시도는 새 배포 + 둘 다 정리.
	if len(e.deployer.deploys) != 2 || e.deployer.stopped != 2 || len(e.e2e.calls) != 2 {
		t.Errorf("재시도는 새 배포 환경: deploys=%v stopped=%d calls=%v", e.deployer.deploys, e.deployer.stopped, e.e2e.calls)
	}
}

func TestRegressionPersistentFailureStillTicketsWithRetryHistory(t *testing.T) {
	e := flakyEnv(t, 1)
	e.e2e.byReq["A"] = failed("TestLogout")
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 || len(e.draft.specs) != 1 || len(e.e2e.calls) != 2 {
		t.Fatalf("계속 실패하면 회귀: tickets=%d demotions=%d calls=%v", len(e.dev.created), len(e.draft.specs), e.e2e.calls)
	}
	b := e.dev.created[0].Body
	for _, frag := range []string{"## 재시도", "총 2회 실행했고 모두 실패", "결정적 실패일 가능성이 높습니다"} {
		if !strings.Contains(b, frag) {
			t.Errorf("티켓에 %q: %s", frag, b)
		}
	}
	// 통과 마커는 남기지 않는다(다음 사이클에 다시 검사해야 한다).
	if strings.Contains(e.commentsOn(10), e2eMarker(e.key("A"))) {
		t.Error("실패했는데 통과 마커")
	}
}

func TestRegressionRetriesDisabledRunsOnce(t *testing.T) {
	e := flakyEnv(t, 0)
	e.e2e.seq = map[string][]verify.E2EResult{"A": {failed("TestRace"), {Passed: true}}}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.e2e.calls) != 1 || len(e.dev.created) != 1 || len(e.deployer.deploys) != 1 {
		t.Errorf("재시도 0회: calls=%v tickets=%d deploys=%v", e.e2e.calls, len(e.dev.created), e.deployer.deploys)
	}
}

// 재시도 환경을 못 만들었다고 실패를 숨기면 안 된다.
func TestRegressionRetryDeployFailureKeepsTheFailure(t *testing.T) {
	e := flakyEnv(t, 1)
	e.deployer.failFrom = 2
	e.e2e.byReq["A"] = failed("TestLogout")
	rep, err := e.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.dev.created) != 1 || !strings.Contains(e.dev.created[0].Body, "재시도를 끝까지 하지 못했습니다") {
		t.Errorf("처음의 실패는 그대로 회귀: %+v", e.dev.created)
	}
	if !strings.Contains(joined(rep), "처음의 실패를 그대로 처리") {
		t.Errorf("리포트: %s", joined(rep))
	}
}

func TestRegressionDoesNotRetryUnbuildableRevisionOrUnrunnableTests(t *testing.T) {
	e := flakyEnv(t, 2)
	e.deployer.deployErr = &verify.RevisionError{Phase: "빌드", Output: "undefined: x"}
	if _, err := e.run(); err != nil {
		t.Fatal(err)
	}
	if len(e.deployer.deploys) != 1 || len(e.dev.created) != 1 {
		t.Errorf("빌드되지 않는 리비전은 결정적: deploys=%v tickets=%d", e.deployer.deploys, len(e.dev.created))
	}
	e2 := flakyEnv(t, 2)
	e2.e2e.byReq["A"] = verify.E2EResult{Passed: false, Output: "build failed"}
	if _, err := e2.run(); err == nil || len(e2.e2e.calls) != 1 || len(e2.dev.created) != 0 {
		t.Errorf("실행하지 못한 것은 재시도·티켓 없음: err=%v calls=%v", err, e2.e2e.calls)
	}
}
