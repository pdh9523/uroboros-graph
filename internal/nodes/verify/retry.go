package verify

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// 간헐 실패 통제(docs/redesign.md 3절). E2E가 한 번 실패했다고 곧바로 버그 티켓과 강등을 만들면, 시간·경합·외부 의존에 따라
// 가끔 실패하는 테스트가 없는 버그를 고치려는 dev 작업과 불필요한 재검증을 낳는다. 같은 리비전을 새 배포 환경에서 다시 돌려
// 통과하면 간헐 실패로 기록하고 통과로 본다. 계속 실패할 때만 버그다.

// Outcome은 재시도를 포함한 E2E 실행 결과다.
type Outcome struct {
	// Result는 최종 결과다. 통과했으면 통과한 시도의 결과, 계속 실패했으면 마지막 실패 시도의 결과다.
	Result E2EResult
	// Attempts는 실행한 시도 횟수다(재시도하지 않았으면 1).
	Attempts int
	// Flaky는 먼저 실패했지만 재시도에서 통과한 테스트 이름이다(정렬, 중복 없음). Result가 통과일 때만 있다.
	Flaky []string
	// History는 시도마다 실패한 테스트 이름이다(통과한 시도는 비어 있다).
	History [][]string
	// RetryErr는 재시도를 실행하지 못한 오류다(배포 환경 준비 실패 등). 이때 재시도 없이 처음의 실패를 그대로 돌려준다.
	RetryErr error
}

// StableFailure는 모든 시도에서 실패한 테스트 집합이 같은지다. 같으면 결정적인 실패일 가능성이 높다.
func (o Outcome) StableFailure() bool {
	if o.Result.Passed || len(o.History) < 2 {
		return false
	}
	first := strings.Join(o.History[0], "\x00")
	for _, h := range o.History[1:] {
		if strings.Join(h, "\x00") != first {
			return false
		}
	}
	return true
}

func sortedUnique(names []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// ran은 테스트를 실제로 실행해 판정이 난 결과인지다. 실패한 테스트가 하나도 없는데 통과도 아니면 실행하지 못한 것이다
// (컴파일·환경 문제). 그런 것은 재시도해도 의미가 없고 제품 결함의 증거도 아니다.
func ran(r E2EResult) bool { return r.Passed || len(r.Failed) > 0 }

// RetryFlaky는 attempt 를 실행하고, 실패하면 최대 retries 번 더 실행한다.
//
//   - 처음 시도의 오류(배포·실행 실패)는 그대로 돌려준다. 재시도하지 않는다.
//   - 테스트를 실행하지 못한 결과(실패한 테스트 없음)는 재시도하지 않는다.
//   - 재시도에서 통과하면 Flaky 에 먼저 실패한 테스트를 기록하고 통과로 돌려준다.
//   - 계속 실패하면 마지막 실패 결과를 돌려준다(History 에 시도별 실패가 남는다).
//   - 재시도를 실행하지 못하면(오류) 처음의 실패를 숨기지 않고 그대로 돌려주며 RetryErr 에 이유를 남긴다.
//
// attempt 의 번호 0 은 첫 시도다. 재시도는 상태가 오염되지 않도록 새 배포 환경에서 돌려야 한다(호출하는 쪽이 보장한다).
func RetryFlaky(ctx context.Context, retries int, attempt func(ctx context.Context, n int) (E2EResult, error)) (Outcome, error) {
	var o Outcome
	res, err := attempt(ctx, 0)
	if err != nil {
		return o, err
	}
	o.Attempts, o.Result = 1, res
	o.History = append(o.History, failedNames(res))
	if res.Passed || !ran(res) {
		return o, nil
	}

	for i := 1; i <= retries; i++ {
		if ctx.Err() != nil {
			return o, ctx.Err()
		}
		next, err := attempt(ctx, i)
		if err != nil {
			o.RetryErr = fmt.Errorf("재시도 %d회차 실행 실패: %w", i, err)
			return o, nil
		}
		o.Attempts++
		o.History = append(o.History, failedNames(next))
		if !ran(next) { // 재시도가 테스트를 실행하지 못했다. 처음의 실패를 그대로 둔다.
			o.RetryErr = fmt.Errorf("재시도 %d회차에서 E2E를 실행하지 못했다", i)
			return o, nil
		}
		o.Result = next
		if next.Passed {
			var all []string
			for _, h := range o.History {
				all = append(all, h...)
			}
			o.Flaky = sortedUnique(all) // 앞선 시도에서 실패한 테스트 전부
			return o, nil
		}
	}
	return o, nil
}

func failedNames(r E2EResult) []string {
	if r.Passed {
		return nil
	}
	return sortedUnique(r.Failed)
}
