package dev

import (
	"fmt"
	"path"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

func snapshotFile(rel string) string { return path.Join(SnapshotDir, rel) }

func specPaths(id string) string {
	return fmt.Sprintf("- %s\n- %s\n- %s/ (E2E)\n- %s (있으면)\n- %s (프로젝트 규약, 있으면)",
		snapshotFile(path.Join(specDir(id), "contract.md")),
		snapshotFile(path.Join(specDir(id), "acceptance.md")),
		snapshotFile(path.Join(specDir(id), "e2e")),
		snapshotFile(path.Join(specDir(id), "decisions.md")),
		snapshotFile("CONVENTIONS.md"))
}

func renderReq(r core.Requirement, ticket int) string {
	return fmt.Sprintf("- ID: %s\n- 제목: %s\n- 티켓: #%d", r.ID, r.Title, ticket)
}

const rules = `## 규칙
- 스펙(` + SnapshotDir + `)은 읽기 전용이다. 고쳐도 반영되지 않는다. 계약과 인수 조건을 만족하는 구현이 목표다.
- 스펙에 없는 기능이나 동작을 추가하지 않는다. 스펙에 없는 부분의 내부 설계(패키지 구조, 자료구조, 라이브러리 선택)는 네가 정하며 질문하지 않는다.
- ` + SnapshotDir + `의 E2E 테스트는 스펙 저장소 소유다. 구현 저장소에 복사해 고치지 않는다. 서버를 띄워 환경변수 BASE_URL로 실행해 검증하는 것은 좋다.
- 단위 테스트를 추가한다.
- 빌드 산출물(바이너리)은 커밋하지 않는다. 컴파일 확인은 ` + "`go vet ./...`" + ` 또는 ` + "`go build -o /dev/null ./...`" + ` 로 한다. ` + "`git status`" + ` 로 커밋 대상을 확인한다.
- push는 하지 않는다(코드가 한다). 의미 있는 단위마다 자주 ` + "`git add -A && git commit`" + ` 한다. 세션은 턴 한도로 갑자기 끝날 수 있고, 커밋하지 않은 작업은 일부 유실될 수 있다.

## 스펙 결함 발견 시
스펙(계약·인수 조건)이 서로 모순되거나, 구현이 불가능하거나, 실제로는 필요한데 빠진 것이면 한쪽으로 해석해서 구현하지 않는다.
파일 ` + specdrive.QuestionFile + ` 에 질문을 쓰고(첫 줄은 짧은 제목, 이후는 어느 파일 어느 부분이 왜 문제인지, 선택지와 네 추천안), 구현을 멈추고 종료한다.
질문은 스펙 저장소에 이슈로 올라가고 사람이 답한다. 내부 구현 방식의 선택은 스펙 결함이 아니므로 질문하지 않는다.`

func specNotice(changed bool) string {
	if !changed {
		return ""
	}
	return "\n## 스펙이 바뀌었다\n이전 세션이 본 뒤로 스펙이 바뀌었다(재확정). 현재 스펙을 처음부터 다시 읽고, 이전 구현이 새 스펙과 어긋나는 부분을 고친다.\n"
}

// ImplementPrompt는 처음부터 구현하는 세션의 프롬프트다.
func ImplementPrompt(r core.Requirement, ticket int, qas []specdrive.QA) string {
	return fmt.Sprintf(`너는 개발 저장소에서 확정된 스펙을 구현하는 개발자다.

## 요구사항
%s

## 스펙(읽기 전용 스냅샷)
%s

## 사람이 이미 답한 질문(스펙 결함 질문 포함)
%s

## 순서
1. 스펙 전체와 이 저장소의 기존 코드, 외부 연동 가이드 문서(docs/ 등, 있으면)를 먼저 읽는다.
2. 구현한다. 계약의 경로·요청/응답·오류 코드, 인수 조건의 모든 항목을 만족해야 한다.
3. 단위 테스트를 추가하고 빌드·테스트가 통과하는지 확인한다.

%s`, renderReq(r, ticket), specPaths(r.ID), renderAnswers(r, qas), rules)
}

// ContinuePrompt는 중단(턴 한도·질문 답변 후)된 구현을 같은 브랜치에서 이어서 완성하는 세션의 프롬프트다.
func ContinuePrompt(r core.Requirement, ticket int, qas []specdrive.QA, specChanged bool) string {
	return fmt.Sprintf(`이전 세션이 중단되었다. 이 브랜치의 현재 상태(git log, git diff origin/main...HEAD)를 먼저 읽고, 빠진 부분만 이어서 완성한다.
%s
%s`, specNotice(specChanged), ImplementPrompt(r, ticket, qas))
}

// ReworkPrompt는 리뷰의 차단 지적을 같은 PR 브랜치에서 반영하는 세션의 프롬프트다.
func ReworkPrompt(r core.Requirement, ticket int, qas []specdrive.QA, blockers []specdrive.Finding, specChanged bool) string {
	var fb strings.Builder
	for i, f := range blockers {
		fmt.Fprintf(&fb, "%d. `%s` — %s\n", i+1, f.Where, f.Issue)
	}
	return fmt.Sprintf(`너는 개발 저장소에서 리뷰의 차단 지적을 반영하는 개발자다. 이미 이 브랜치에 구현된 코드를 이어서 고친다.
%s
## 요구사항
%s

## 스펙(읽기 전용 스냅샷)
%s

## 사람이 이미 답한 질문
%s

## 리뷰의 차단 지적
%s
차단 지적을 모두 반영한다. 지적이 스펙 자체의 결함이라 네가 해결할 수 없으면 추측하지 말고 질문한다.

%s`, specNotice(specChanged), renderReq(r, ticket), specPaths(r.ID), renderAnswers(r, qas), fb.String(), rules)
}

// ReviewPrompt는 구현 컨텍스트와 분리된 리뷰 세션의 프롬프트다. 파일을 수정하지 않는다.
func ReviewPrompt(r core.Requirement, ticket int, qas []specdrive.QA, base string) string {
	return fmt.Sprintf(`너는 구현 리뷰어다. 구현자와 독립적으로, 변경 내용을 스펙(계약·인수 조건)과 대조한다. 파일을 수정하지 않는다.
변경 내용은 `+"`git diff origin/%s...HEAD`"+` 로 읽는다.

## 요구사항
%s

## 스펙(읽기 전용 스냅샷)
%s

## 사람이 이미 답한 질문(확정된 결정으로 취급)
%s

## 심각도
**blocker — 병합을 막는다. 확실한 것만.**
- 계약 위반: 경로, 메서드, 요청/응답 형식, 상태코드, 오류 코드가 계약과 다르다.
- 인수 조건 항목이 구현되지 않았거나 만족하지 못한다(예외 케이스 포함).
- 스펙에 없는 기능·동작을 추가했다.
- 스펙의 모순이나 모호함을 구현자가 조용히 한쪽으로 해석했다(질문했어야 한다).
- `+SnapshotDir+`의 CONVENTIONS.md 규약 위반.
- 명백한 보안 결함(인증 우회, 민감정보 노출, 주입 등)이나 데이터 손상 위험.
- 빌드나 테스트가 깨진다.

**note — 병합을 막지 않는다. 사람이 보도록 남기는 참고.**
- 테스트 보강 제안, 가독성·구조 개선, 성능 우려.

**지적하지 않는 것:** 스펙이 정하지 않은 내부 설계의 취향, 스타일.

애매하면 blocker가 아니라 note로 한다. blocker는 위 기준 중 어디에 해당하는지 issue에 근거를 쓴다.
이번 리뷰에서 발견한 blocker는 한 번에 모두 낸다.

## 출력
마지막에 반드시 아래 형식의 json 블록 하나를 쓴다. 문제가 없으면 findings는 빈 배열이다. severity는 "blocker" 또는 "note"다.
`+"```json"+`
{"findings":[{"where":"파일 경로:줄","issue":"무엇이 왜 문제인지","severity":"blocker"}]}
`+"```", base, renderReq(r, ticket), specPaths(r.ID), renderAnswers(r, qas))
}

// renderAnswers는 사람이 이미 답한 질문을 보여 준다. spec-drive와 같은 형식을 쓴다.
func renderAnswers(r core.Requirement, qas []specdrive.QA) string {
	return specdrive.RenderAnswers(r, qas)
}
