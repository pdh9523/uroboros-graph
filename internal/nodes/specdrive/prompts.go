package specdrive

import (
	"fmt"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

// QA는 사람이 이미 답한 질문(해결된 질문 이슈)이다. 세션은 매번 새로 뜨므로 프롬프트로 다시 준다.
type QA struct {
	Question string
	Answers  []string
}

func renderQA(qas []QA) string {
	if len(qas) == 0 {
		return "(없음)"
	}
	var b strings.Builder
	for _, qa := range qas {
		fmt.Fprintf(&b, "- 질문: %s\n", strings.TrimSpace(qa.Question))
		for _, a := range qa.Answers {
			fmt.Fprintf(&b, "  - 답변: %s\n", strings.TrimSpace(a))
		}
	}
	return b.String()
}

func renderReq(r core.Requirement) string {
	return fmt.Sprintf("- ID: %s\n- 제목: %s\n- 상태: %s\n- 근거 기획서: %s\n- 선행 요구사항: %s",
		r.ID, r.Title, r.Status, strings.Join(r.Sources, ", "), strings.Join(r.DependsOn, ", "))
}

const rules = `## 규칙
- catalog.json은 절대 수정하지 않는다. 상태 전이는 코드가 한다.
- 기획서에 없는 내용을 추측해서 채우지 않는다. 판단이 필요하면 질문한다(아래 '질문하기').
- 정책·조건은 한 가지 뜻으로만 읽히게 쓴다. 기획서 문장이 여러 뜻으로 읽히면 질문한다.
- 기획서와 사람 답변 어디에도 근거가 없는 결정(수치, 동작 규칙, 경계 조건)을 네가 정해야 하면, 계약/인수 조건의 해당 항목 끝에 ` + "`[AI 해석: 근거 또는 이유]`" + ` 를 붙인다. 표시 없이 섞어 쓰지 않는다. 사람이 병합 전에 이 표시를 보고 확인한다.
- E2E 테스트는 외부에서 관찰 가능한 계약(예: 환경변수 BASE_URL의 서버에 HTTP 요청)만 검증한다. 아직 존재하지 않는 구현 코드의 패키지·함수·타입을 import하거나 호출하지 않는다. 구현 구조는 개발 노드가 정한다.

## 질문하기
사람의 판단이 필요하면 파일 ` + QuestionFile + ` 에 질문을 쓴다(첫 줄은 제목, 이후는 배경·선택지). 그리고 작업을 멈추고 종료한다. 질문이 있는 상태에서 산출물을 완성한 척하지 않는다.`

// WritePrompt는 처음부터 산출물을 작성하는 세션의 프롬프트다.
func WritePrompt(r core.Requirement, qas []QA) string {
	return fmt.Sprintf(`너는 스펙 저장소에서 요구사항 하나를 확정 가능한 스펙으로 만드는 작성자다.

## 요구사항
%s

## 사람이 이미 답한 질문
%s

## 할 일
근거 기획서를 읽고 아래 산출물을 작성한다.
1. %s — API 계약(엔드포인트, 요청/응답, 오류 코드와 조건, 멱등성·권한 등 제약)
2. %s — 인수 조건(검증 가능한 문장: 주어-행위-기대결과, 예외 케이스 포함)
3. %s/ — 인수 조건을 검증하는 E2E 테스트(구현은 하지 않는다. 지금은 실패해야 정상)

기존 spec/ 산출물과 선행 요구사항의 계약을 먼저 읽고 모순되지 않게 쓴다.

%s`, renderReq(r), renderQA(qas), ContractFile(r.ID), AcceptanceFile(r.ID), E2EDir(r.ID), rules)
}

// ReworkPrompt는 리뷰 지적을 반영해 같은 PR 브랜치에서 이어서 수정하는 세션의 프롬프트다.
func ReworkPrompt(r core.Requirement, qas []QA, findings []Finding) string {
	var fb strings.Builder
	for i, f := range findings {
		fmt.Fprintf(&fb, "%d. `%s` — %s\n", i+1, f.Where, f.Issue)
	}
	return fmt.Sprintf(`너는 스펙 저장소에서 리뷰 지적을 반영하는 작성자다. 이미 이 브랜치에 작성된 산출물을 이어서 고친다.

## 요구사항
%s

## 사람이 이미 답한 질문
%s

## 리뷰 지적
%s
지적을 모두 반영한다. 지적이 기획서 자체의 모호함·모순 때문이라 네가 해결할 수 없으면 추측하지 말고 질문한다.

%s`, renderReq(r), renderQA(qas), fb.String(), rules)
}

// ContinuePrompt는 턴 한도 등으로 중단돼 작성이 끝나지 않은 브랜치를 이어서 완성하는 세션의 프롬프트다.
func ContinuePrompt(r core.Requirement, qas []QA) string {
	return fmt.Sprintf(`이전 세션이 중단되어 산출물이 미완성일 수 있다. 이 브랜치의 현재 상태를 먼저 읽고, 빠진 부분만 이어서 완성한다.

%s`, WritePrompt(r, qas))
}

// ReviewPrompt는 작성 컨텍스트와 분리된 리뷰 세션의 프롬프트다. 파일을 수정하지 않는다.
func ReviewPrompt(r core.Requirement, qas []QA) string {
	return fmt.Sprintf(`너는 스펙 리뷰어다. 작성자와 독립적으로, 근거 기획서 원문과 산출물을 대조한다. 파일을 수정하지 않는다.

## 요구사항
%s

## 사람이 이미 답한 질문(확정된 결정으로 취급)
%s

## 점검
- 기획서에 있는 요구·예외가 계약/인수 조건/E2E에 빠짐없이 반영됐는가
- 기획서에 없는 동작을 스펙이 만들어내지 않았는가(추측)
- 정책·조건이 한 가지 뜻으로만 읽히는가
- 계약, 인수 조건, E2E가 서로 모순되지 않는가
- 기존 specs/ 및 선행 요구사항의 계약과 충돌하지 않는가
- E2E 테스트가 이 저장소에 없는 구현 코드(패키지·함수·타입)를 import하거나 호출하지 않는가. 스펙은 구현 구조를 정하지 말고 외부에서 관찰 가능한 계약만 검증해야 한다. 구현이 아직 없어 테스트가 실패하는 것은 정상이지만, 구현 내부 구조에 의존하는 것은 지적한다.
- 기획서와 사람 답변 어디에도 근거가 없는 결정(수치, 동작 규칙, 경계 조건)이 `+"`[AI 해석: ...]`"+` 표시 없이 계약/인수 조건에 들어가 있지 않은가. 표시 없이 들어간 항목은 지적한다. 표시된 항목은 근거 설명이 타당한지 본다.

확실한 문제만 지적한다. 스타일 지적은 하지 않는다.

## 출력
마지막에 반드시 아래 형식의 json 블록 하나를 쓴다. 문제가 없으면 findings는 빈 배열이다.
`+"```json"+`
{"findings":[{"where":"파일 경로","issue":"무엇이 왜 문제인지"}]}
`+"```", renderReq(r), renderQA(qas))
}
