package verify

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/nodes/dev"
)

const maxOutputRunes = 6000

// tail은 긴 출력의 끝부분만 남긴다(실패 원인은 보통 끝에 있다).
func tail(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return "…(앞부분 생략)\n" + string(r[len(r)-max:])
}

// AnalysisPrompt는 실패한 E2E의 현상과 원인을 분석하는 읽기 전용 세션의 프롬프트다.
// 이 세션은 제품을 고치지 않는다. 결과는 개발 저장소의 버그 티켓이 되어 dev 노드가 수정한다.
func AnalysisPrompt(r core.Requirement, rev string, failed []string, output string) string {
	return fmt.Sprintf(`너는 E2E 검증 실패를 분석하는 엔지니어다. 파일을 수정하지 않는다. 원인을 추정해 버그 티켓에 쓸 내용을 만든다.

## 요구사항
- ID: %s
- 제목: %s
- 검증한 리비전: %s

## 스펙(읽기 전용 스냅샷)
- %s/specs/%s/contract.md
- %s/specs/%s/acceptance.md
- %s/specs/%s/e2e/ (실패한 테스트의 소스)

## 실패한 E2E 테스트
%s

## 출력(끝부분)
%s

## 할 일
1. 실패한 테스트가 인수 조건의 어느 항목을 검증하는지 스펙에서 찾는다.
2. 이 저장소의 구현 코드를 읽고, 계약·인수 조건과 다른 부분을 찾아 원인을 추정한다.
3. 스펙이 아니라 **구현**이 틀렸다고 보는 근거를 쓴다. 스펙 자체가 모순이라 구현이 맞을 수도 있다면 그렇게 쓴다.

추측과 확인된 사실을 구분한다. 확신이 없으면 "추정"이라고 쓴다.

## 출력
마지막에 반드시 아래 형식의 json 블록 하나를 쓴다.
`+"```json"+`
{"title":"버그 한 줄 요약","phenomenon":"무엇이 어떻게 실패하는가","cause":"원인 추정(근거 파일:줄)","files":["의심되는 파일:줄"]}
`+"```", r.ID, r.Title, rev,
		dev.SnapshotDir, r.ID, dev.SnapshotDir, r.ID, dev.SnapshotDir, r.ID,
		bullets(failed), tail(output, maxOutputRunes))
}

func bullets(items []string) string {
	if len(items) == 0 {
		return "(없음)"
	}
	var b strings.Builder
	for _, it := range items {
		fmt.Fprintf(&b, "- %s\n", it)
	}
	return b.String()
}

// Analysis는 분석 세션의 결과다.
type Analysis struct {
	Title      string   `json:"title"`
	Phenomenon string   `json:"phenomenon"`
	Cause      string   `json:"cause"`
	Files      []string `json:"files"`
}

var fenceRe = regexp.MustCompile("(?s)```json\\s*(.*?)```")

// ParseAnalysis는 분석 세션 출력의 마지막 ```json 블록을 읽는다. 없거나 깨졌으면 error.
func ParseAnalysis(output string) (Analysis, error) {
	ms := fenceRe.FindAllStringSubmatch(output, -1)
	if len(ms) == 0 {
		return Analysis{}, fmt.Errorf("분석 출력에 ```json 블록이 없다")
	}
	var a Analysis
	if err := json.Unmarshal([]byte(ms[len(ms)-1][1]), &a); err != nil {
		return Analysis{}, fmt.Errorf("분석 JSON 파싱 실패: %w", err)
	}
	return a, nil
}
