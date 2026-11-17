package specdrive

import (
	"fmt"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

// QA는 사람이 이미 답한(닫힌) 질문 이슈다. 세션은 매번 새로 뜨므로 프롬프트로 다시 준다.
type QA struct {
	// Req는 질문이 속한 요구사항 ID다. 비어 있거나 현재 요구사항과 같으면 '이 요구사항의 답변'이다.
	Req      string
	Question string
	Answers  []string
}

func renderQAList(qas []QA, tagReq bool) string {
	var b strings.Builder
	for _, qa := range qas {
		if tagReq {
			fmt.Fprintf(&b, "- [%s] 질문: %s\n", qa.Req, strings.TrimSpace(qa.Question))
		} else {
			fmt.Fprintf(&b, "- 질문: %s\n", strings.TrimSpace(qa.Question))
		}
		for _, a := range qa.Answers {
			fmt.Fprintf(&b, "  - 답변: %s\n", strings.TrimSpace(a))
		}
	}
	return b.String()
}

// renderAnswers는 이 요구사항에서 답한 질문과, 다른 요구사항에서 사람이 이미 답한 질문(참고)을 나눠 보여 준다.
// 다른 요구사항의 답변이 병합 전이라 CONVENTIONS.md에 아직 없어도 프로젝트 전반의 결정을 재사용할 수 있게 한다.
func renderAnswers(r core.Requirement, qas []QA) string {
	var own, others []QA
	for _, qa := range qas {
		if qa.Req == "" || qa.Req == r.ID {
			own = append(own, qa)
		} else {
			others = append(others, qa)
		}
	}
	var b strings.Builder
	if len(own) == 0 {
		b.WriteString("(없음)\n")
	} else {
		b.WriteString(renderQAList(own, false))
	}
	if len(others) > 0 {
		b.WriteString("\n### 다른 요구사항에서 사람이 이미 답한 질문(참고)\n")
		b.WriteString("프로젝트 전반에 적용되는 결정(스택, 테스트 방식, 오류 형식, 정책 등)은 따르고 같은 주제를 다시 묻지 않는다. 이 요구사항과 무관한 답변은 무시한다.\n")
		b.WriteString(renderQAList(others, true))
	}
	if len(qas) > 0 {
		// 답변은 질문한 시점의 기획서를 전제로 한다. 기획서가 바뀐 뒤에도 옛 수치가 '확정된 결정'으로 남아
		// 현재 스펙과 충돌해 보이는 것을 막는다(실제 실행에서 구현 세션이 이 충돌을 스펙 결함으로 질문했다).
		b.WriteString("\n※ 사람 답변은 질문한 시점의 기획서를 전제로 한다. 이후 기획서가 바뀌어 답변 속 사실(수치·정책)이 현재 기획서·스펙과 어긋나면 **현재 기획서가 우선**이고 그 부분의 답변은 낡은 것이다. 이를 스펙 결함으로 질문하지 않는다.\n")
	}
	return b.String()
}

func renderReq(r core.Requirement) string {
	return fmt.Sprintf("- ID: %s\n- 제목: %s\n- 상태: %s\n- 근거 기획서: %s\n- 선행 요구사항: %s",
		r.ID, r.Title, r.Status, strings.Join(r.Sources, ", "), strings.Join(r.DependsOn, ", "))
}

// decisionKinds는 작성자와 리뷰어가 공유하는 결정 분류다.
// 사람 개입을 최대화하거나 최소화하는 것이 목적이 아니라, 사람만 정할 수 있는 결정을 정확히 사람에게 올리는 것이 목적이다.
const decisionKinds = `## 결정의 세 종류
산출물을 쓰며 내리는 모든 판단을 먼저 이 셋으로 분류한다.

**A. 사람이 정해야 하는 결정 — 산출물을 쓰기 전에 반드시 질문한다.**
다음 중 하나라도 해당하면 A다.
- 기획서 문장이 서로 충돌하거나 여러 뜻으로 읽힌다.
- 기획서가 침묵하지만 아키텍처·보안·데이터 모델·외부 연동·비즈니스 정책처럼 설계의 방향을 정하는 결정이다. 틀리면 확정된 계약을 강등하고 다시 확정해야 하는 것이 기준이다.
A는 그럴듯한 해석이 있어도 네가 한쪽으로 정하지 않는다. 사람이 이미 답한 주제는 다시 묻지 않는다.

**B. 관례로 메울 수 있는 틈 — 질문하지 않고 정하되 기록한다.**
기획서에 없지만 일반적인 관례가 있고 되돌리기 쉬운 결정이다(오류 본문 구조, 응답 필드명, 상태코드 선택, 경로 이름, 테스트 계정 시드 방식 등). ` + ConventionsFile + ` 에 같은 결정이 이미 있으면 그대로 따르고 기록하지 않는다. 새로 정했으면 ` + "`specs/<ID>/decisions.md`" + ` 의 표에 한 줄씩 적는다.
| 항목 | 선택 | 이유(관례) | 규약 후보(O/X) |
이 기록은 병합을 막지 않는다. 사람이 사후에 훑어보고, 프로젝트 전반에 쓸 만하면 규약으로 올린다. 계약·인수 조건 본문에는 표시를 달지 않는다.

**C. 기능의 정의상 따라오는 것 — 표시도 질문도 하지 않는다.**
기능을 그렇게 정의하면 자연히 도출되는 동작, 테스트 편의를 위한 세부 수치 등이다.`

const rules = `## 규칙
- catalog.json은 절대 수정하지 않는다. 상태 전이는 코드가 한다.
- E2E 테스트는 외부에서 관찰 가능한 계약(예: 환경변수 BASE_URL의 서버에 HTTP 요청)만 검증한다. 아직 존재하지 않는 구현 코드의 패키지·함수·타입을 import하거나 호출하지 않는다. 구현 구조는 개발 노드가 정한다.
- 정책·조건은 한 가지 뜻으로만 읽히게 쓴다.

## 규약 문서
시작 전에 ` + ConventionsFile + ` (있으면)를 읽는다. 사람이 답한 질문 중 이 요구사항에만 한정되지 않고 프로젝트 전반에 적용될 결정(스택, E2E 프레임워크, 오류 응답 형식, 계정 시드 방식 등)은 ` + ConventionsFile + ` 에 항목으로 추가한다. 이 요구사항에만 해당하는 답변은 추가하지 않는다.

## 질문하기
A유형 결정을 발견하면 파일 ` + QuestionFile + ` 에 질문을 쓰고, 산출물을 쓰기 전에 멈추고 종료한다. 발견한 A는 한 번에 모아 한 파일에 쓴다.
- 첫 줄은 제목(짧게), 이후는 배경.
- 질문마다 선택지와 네 추천안, 그 근거를 쓴다. 사람은 고르기만 하면 된다.
- 질문 개수에는 제한이 없다. 모호하면 묻는다.
질문이 있는 상태에서 산출물을 완성한 척하지 않는다.`

// WritePrompt는 처음부터 산출물을 작성하는 세션의 프롬프트다.
func WritePrompt(r core.Requirement, qas []QA) string {
	return fmt.Sprintf(`너는 스펙 저장소에서 요구사항 하나를 확정 가능한 스펙으로 만드는 작성자다.

## 요구사항
%s

## 사람이 이미 답한 질문
%s

## 순서
1. %s, 기존 specs/, 선행 요구사항의 계약, 근거 기획서를 읽는다.
2. 판단이 필요한 지점을 모두 찾아 A/B/C로 분류한다. A가 하나라도 있으면 산출물을 쓰지 말고 질문하고 종료한다.
3. A가 없으면 아래 산출물을 작성한다.
   - %s — API 계약(엔드포인트, 요청/응답, 오류 코드와 조건, 멱등성·권한 등 제약)
   - %s — 인수 조건(검증 가능한 문장: 주어-행위-기대결과, 예외 케이스 포함)
   - %s/ — 인수 조건을 검증하는 E2E 테스트(구현은 하지 않는다. 지금은 실패해야 정상)
   - specs/<ID>/decisions.md — B유형 결정 기록(없으면 만들지 않는다)

%s

%s`, renderReq(r), renderAnswers(r, qas), ConventionsFile, ContractFile(r.ID), AcceptanceFile(r.ID), E2EDir(r.ID), decisionKinds, rules)
}

// ReworkPrompt는 리뷰의 차단 지적을 반영해 같은 PR 브랜치에서 이어서 수정하는 세션의 프롬프트다.
func ReworkPrompt(r core.Requirement, qas []QA, blockers []Finding) string {
	var fb strings.Builder
	for i, f := range blockers {
		fmt.Fprintf(&fb, "%d. `%s` — %s\n", i+1, f.Where, f.Issue)
	}
	return fmt.Sprintf(`너는 스펙 저장소에서 리뷰의 차단 지적을 반영하는 작성자다. 이미 이 브랜치에 작성된 산출물을 이어서 고친다.

## 요구사항
%s

## 사람이 이미 답한 질문
%s

## 리뷰의 차단 지적
%s
차단 지적을 모두 반영한다. 지적이 A유형 결정(기획서의 모순·모호, 설계 방향을 정하는 결정)이라 네가 정할 수 없으면 추측하지 말고 질문한다.

%s

%s`, renderReq(r), renderAnswers(r, qas), fb.String(), decisionKinds, rules)
}

// ContinuePrompt는 턴 한도 등으로 중단돼 작성이 끝나지 않은 브랜치를 이어서 완성하는 세션의 프롬프트다.
func ContinuePrompt(r core.Requirement, qas []QA) string {
	return fmt.Sprintf(`이전 세션이 중단되어 산출물이 미완성일 수 있다. 이 브랜치의 현재 상태를 먼저 읽고, 빠진 부분만 이어서 완성한다.

%s`, WritePrompt(r, qas))
}

// ReviewPrompt는 작성 컨텍스트와 분리된 리뷰 세션의 프롬프트다. 파일을 수정하지 않는다.
func ReviewPrompt(r core.Requirement, qas []QA) string {
	return fmt.Sprintf(`너는 스펙 리뷰어다. 작성자와 독립적으로, 근거 기획서 원문과 산출물을 대조한다. 파일을 수정하지 않는다.
먼저 %s (있으면)와 기존 specs/를 읽는다.

## 요구사항
%s

## 사람이 이미 답한 질문(확정된 결정으로 취급)
%s

%s

## 심각도
**blocker — 병합을 막는다. 아래 중 하나에 해당하는 확실한 문제만.**
- 기획서의 요구·예외가 계약/인수 조건/E2E에서 빠졌다.
- 스펙이 기획서, 사람 답변, 또는 %s 의 규약과 모순된다.
- A유형 결정을 질문 없이 조용히 정했다: 기획서 문장이 충돌하거나 여러 뜻인데 한쪽으로 해석했거나, 설계 방향을 정하는 결정(아키텍처·보안·데이터 모델·외부 연동·비즈니스 정책)을 사람 답변 없이 정했다.
- 계약, 인수 조건, E2E가 서로 모순된다. 기존 specs/·선행 요구사항과 충돌한다.
- E2E가 이 저장소에 없는 구현 코드(패키지·함수·타입)를 import하거나 호출한다. 구현이 아직 없어 테스트가 실패하는 것은 정상이지만, 구현 내부 구조에 의존하는 것은 blocker다.

**note — 병합을 막지 않는다. 사람이 보도록 남기는 참고.**
- B유형(관례로 메운 틈) 결정이 specs/<ID>/decisions.md에 기록되지 않았거나 이유가 약하다.
- 표현·구성의 개선 제안.

**지적하지 않는 것:** C유형(기능의 정의상 따라오는 동작), 스타일, 계약 본문에 표시가 없다는 점.

애매하면 blocker가 아니라 note로 한다. blocker는 위 기준 중 어디에 해당하는지 issue에 근거를 쓴다.
같은 기준으로 판단하고, 이번 리뷰에서 발견한 blocker는 한 번에 모두 낸다.

## 출력
마지막에 반드시 아래 형식의 json 블록 하나를 쓴다. 문제가 없으면 findings는 빈 배열이다. severity는 "blocker" 또는 "note"다.
`+"```json"+`
{"findings":[{"where":"파일 경로","issue":"무엇이 왜 문제인지","severity":"blocker"}]}
`+"```", ConventionsFile, renderReq(r), renderAnswers(r, qas), decisionKinds, ConventionsFile)
}

// RenderAnswers는 사람이 이미 답한 질문을 프롬프트용으로 렌더링한다. dev 노드도 같은 형식을 쓴다.
func RenderAnswers(r core.Requirement, qas []QA) string { return renderAnswers(r, qas) }
