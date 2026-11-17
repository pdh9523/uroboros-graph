package upstream

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

func renderCatalog(c *core.Catalog) string {
	if len(c.Requirements) == 0 {
		return "(요구사항 없음)"
	}
	reqs := append([]core.Requirement(nil), c.Requirements...)
	sort.Slice(reqs, func(i, j int) bool { return reqs[i].ID < reqs[j].ID })
	var b strings.Builder
	for _, r := range reqs {
		fmt.Fprintf(&b, "- %s [%s] %s (우선순위 %d) 근거: %s", r.ID, r.Status, r.Title, r.Priority, strings.Join(r.Sources, ", "))
		if len(r.DependsOn) > 0 {
			fmt.Fprintf(&b, " / 선행: %s", strings.Join(r.DependsOn, ", "))
		}
		b.WriteString("\n")
	}
	return b.String()
}

func renderChanges(ch core.SourceChanges) string {
	var b strings.Builder
	for _, g := range []struct {
		name  string
		paths []string
	}{{"추가됨", ch.Added}, {"변경됨", ch.Changed}, {"삭제됨", ch.Removed}} {
		for _, p := range g.paths {
			fmt.Fprintf(&b, "- %s: %s\n", g.name, p)
		}
	}
	return b.String()
}

// Feedback은 이어서·재작업할 때 세션이 받는 이전 시도의 정보다. 세션은 stateless라 프롬프트로 다시 준다.
type Feedback struct {
	Previous *Proposal           // 직전에 적용된 제안(있으면)
	Problems []string            // 결정론 검사에서 위반으로 거부된 내용
	Blockers []specdrive.Finding // 리뷰의 차단 지적
}

const proposalSchema = "```json\n" + `{
  "register":  [{"id":"LOGIN-1","title":"이메일 로그인","priority":1,"dependsOn":[],"sources":["plan/login.md"]}],
  "update":    [{"id":"LOGIN-2","title":"새 제목","sources":["plan/login.md"]}],
  "demote":    [{"id":"LOGIN-3","reason":"비밀번호 정책 문장이 바뀌어 계약이 달라진다"}],
  "deprecate": [{"id":"LOGIN-4","reason":"기획서에서 해당 화면이 삭제됐다"}],
  "keep":      [{"id":"LOGIN-5","reason":"오탈자 수정이라 계약에 영향이 없다"}],
  "ignore":    [{"path":"plan/glossary.md","reason":"용어집이라 구현할 요구사항이 아니다"}],
  "notes":     "선택: 사람이 PR에서 읽을 설명"
}` + "\n```"

func rules(planDir string) string {
	return `## 규칙
- 요구사항 하나 = 독립적으로 구현하고 E2E로 검증할 수 있는 기능(API) 단위다. 여러 독립 기능을 하나로 묶지 않고, 하나의 기능을 검증 불가능하게 쪼개지도 않는다.
- ID는 영문자로 시작하고 영숫자·-·_ 만 쓴다(예: LOGIN-1). 기획서 파일명에서 따오고 번호를 붙인다. 이미 있는 ID를 재사용하지 않는다.
- 상태(registered, confirmed 등)는 쓰지 않는다. 상태 전이는 코드가 제안을 검증해 적용한다.
- 변경·삭제된 기획서를 근거로 하는 **확정(confirmed·verified) 요구사항은 하나도 빠뜨리지 않고** demote(계약이 달라짐), deprecate(기획서에서 사라짐), keep(영향 없음) 중 하나로 판단하고 이유를 쓴다. 확정 전(registered·reconfirm) 요구사항은 판단하지 않아도 된다.
- 어떤 요구사항이 demote·deprecate되면, 그 요구사항에 의존하는 확정 요구사항도 함께 처리한다.
- 모든 기획서(` + planDir + `/ 아래 .md)는 어떤 요구사항의 sources에 들어가거나, 이유와 함께 ignore 해야 한다.
- 기획서에서 사라진 파일을 sources로 가진 요구사항은 sources를 고치거나 deprecate 한다.
- 바뀐 기획서의 이전 내용은 ` + "`git log -p -- <파일>`" + ` 로 볼 수 있다. 무엇이 어떻게 바뀌었는지 읽고 판단한다.

## 질문하기
기획 의도가 모호하거나 문장이 서로 충돌하거나, 요구사항을 어떻게 나누느냐가 설계 방향을 좌우하는데 기획서가 말하지 않으면, 추측하지 않고 질문한다.
파일 ` + specdrive.QuestionFile + ` 에 질문을 쓰고(첫 줄은 짧은 제목, 이후는 배경, 질문마다 선택지와 추천안·근거), 제안을 쓰지 말고 멈춘다. 질문 개수에는 제한이 없다.
ID 명명, 우선순위 숫자, 제목 표현처럼 관례로 정할 수 있는 것은 묻지 않고 네가 정한다.`
}

// ProposePrompt는 기획서 변경을 카탈로그 제안으로 옮기는 세션의 프롬프트다(처음, 이어서, 재작업 모두).
func ProposePrompt(cat *core.Catalog, changes core.SourceChanges, planDir string, qas []specdrive.QA, fb Feedback) string {
	var feedback strings.Builder
	if fb.Previous != nil {
		b, _ := json.MarshalIndent(fb.Previous, "", "  ")
		fmt.Fprintf(&feedback, "\n## 직전에 적용한 제안(참고)\n```json\n%s\n```\n", b)
	}
	if len(fb.Problems) > 0 {
		feedback.WriteString("\n## 직전 제안이 거부된 이유(결정론 검사). 모두 해결한 완전한 제안을 다시 쓴다\n")
		for _, p := range fb.Problems {
			fmt.Fprintf(&feedback, "- %s\n", p)
		}
	}
	if len(fb.Blockers) > 0 {
		feedback.WriteString("\n## 리뷰의 차단 지적. 모두 반영한 완전한 제안을 다시 쓴다\n")
		for i, f := range fb.Blockers {
			fmt.Fprintf(&feedback, "%d. `%s` — %s\n", i+1, f.Where, f.Issue)
		}
	}
	return fmt.Sprintf(`너는 기획서의 변경을 요구사항 카탈로그에 옮기는 담당자다. 기획서(%s/ 아래 화면 단위 파일)를 읽고 카탈로그를 어떻게 바꿀지 **제안**을 쓴다.

## 변경된 기획서(마지막으로 반영된 시점 이후)
%s
## 현재 카탈로그
%s
## 사람이 이미 답한 질문
%s
%s
## 할 일
1. 변경된 기획서를 읽는다(변경됨·삭제됨은 이전 내용과 비교한다).
2. 판단이 필요한 모호함이 있으면 질문한다(아래 '질문하기'). 질문했으면 제안은 쓰지 않는다.
3. 없으면 제안을 `+"`%s`"+` 에 JSON으로 쓴다. 비어 있는 항목은 생략하거나 빈 배열로 둔다. 형식 예:
%s

%s`, planDir, renderChanges(changes), renderCatalog(cat), specdrive.RenderAnswers(core.Requirement{ID: PseudoReq}, qas), feedback.String(),
		ProposalFile, proposalSchema, rules(planDir))
}

// ReviewPrompt는 작성자와 분리된 읽기 전용 리뷰 세션의 프롬프트다. 제안과 기획서 원문을 대조한다.
func ReviewPrompt(cat *core.Catalog, changes core.SourceChanges, planDir, base string, qas []specdrive.QA) string {
	return fmt.Sprintf(`너는 카탈로그 리뷰어다. 작성자와 독립적으로, 기획서 원문과 카탈로그 변경을 대조한다. 파일을 수정하지 않는다.
카탈로그 변경은 `+"`git diff origin/%s...HEAD -- catalog.json`"+` 으로 읽는다. 변경된 기획서의 이전 내용은 `+"`git log -p -- <파일>`"+` 로 본다.

## 변경된 기획서
%s
## 병합 대상의 현재 카탈로그(변경 전)
%s
## 사람이 이미 답한 질문(확정된 결정으로 취급)
%s

## 심각도
**blocker — 병합을 막는다. 확실한 것만.**
- 기획서에 있는 기능·요구가 카탈로그에 반영되지 않았다(등록도, 기존 요구사항의 sources 연결도 없다).
- 기획서에 없는 요구사항을 등록했다(근거 없음).
- 요구사항 분할이 부적절하다: 독립된 여러 기능을 하나로 묶었거나, 하나의 기능을 E2E로 검증할 수 없게 쪼갰다.
- 확정 요구사항을 '영향 없음(keep)'으로 판단했지만 바뀐 기획서의 내용이 실제로 계약(요청·응답·정책·오류)을 바꾼다.
- 기획서 문장이 모호하거나 충돌하는데 질문 없이 한쪽으로 해석해 등록했다.
- sources 매핑이 틀렸다(요구사항과 무관한 기획서를 근거로 달았다).

**note — 병합을 막지 않는다. 사람이 보도록 남기는 참고.**
- 제목 표현, 우선순위 숫자, ID 명명 개선 의견. 불필요해 보이는 강등(안전한 쪽이라 막지는 않는다).

**지적하지 않는 것:** 취향, 스타일. ID·우선순위처럼 관례로 정할 수 있는 선택.
애매하면 blocker가 아니라 note로 한다. blocker는 위 기준 중 어디에 해당하는지 근거를 쓴다. 이번 리뷰의 blocker는 한 번에 모두 낸다.

## 출력
마지막에 반드시 아래 형식의 json 블록 하나를 쓴다. 문제가 없으면 findings는 빈 배열이다. severity는 "blocker" 또는 "note"다.
`+"```json"+`
{"findings":[{"where":"파일 또는 요구사항 ID","issue":"무엇이 왜 문제인지","severity":"blocker"}]}
`+"```", base, renderChanges(changes), renderCatalog(cat), specdrive.RenderAnswers(core.Requirement{ID: PseudoReq}, qas))
}

// ---- 코멘트 마커: 세션은 stateless이므로 제안·위반 내용을 PR 코멘트에서 복원한다 ----

var (
	proposalRe = regexp.MustCompile(`<!-- uroboros:proposal data=(\S*) -->`)
	problemsRe = regexp.MustCompile(`<!-- uroboros:proposal-problems data=(\S*) -->`)
)

func encode(v any) string {
	b, _ := json.Marshal(v)
	return base64.StdEncoding.EncodeToString(b)
}

func ProposalMarker(p Proposal) string {
	return fmt.Sprintf("<!-- uroboros:proposal data=%s -->", encode(p))
}
func ProblemsMarker(problems []string) string {
	return fmt.Sprintf("<!-- uroboros:proposal-problems data=%s -->", encode(problems))
}

// lastState는 코멘트에서 가장 최근의 적용된 제안과 위반 목록, 그리고 둘 중 무엇이 더 최근인지를 읽는다.
func lastState(comments []string) (prev *Proposal, problems []string, problemsNewer bool) {
	pi, qi := -1, -1
	for i := len(comments) - 1; i >= 0 && (pi < 0 || qi < 0); i-- {
		if pi < 0 {
			if m := proposalRe.FindStringSubmatch(comments[i]); m != nil {
				if raw, err := base64.StdEncoding.DecodeString(m[1]); err == nil {
					var p Proposal
					if json.Unmarshal(raw, &p) == nil {
						prev, pi = &p, i
					}
				}
			}
		}
		if qi < 0 {
			if m := problemsRe.FindStringSubmatch(comments[i]); m != nil {
				if raw, err := base64.StdEncoding.DecodeString(m[1]); err == nil {
					var ps []string
					if json.Unmarshal(raw, &ps) == nil {
						problems, qi = ps, i
					}
				}
			}
		}
	}
	return prev, problems, qi > pi
}

// TrailingProblems는 최근부터 연속된 '제안 위반' 코멘트 수다. 적용 성공 코멘트를 만나면 멈춘다.
func TrailingProblems(comments []string) int {
	n := 0
	for i := len(comments) - 1; i >= 0; i-- {
		switch {
		case proposalRe.MatchString(comments[i]):
			return n
		case problemsRe.MatchString(comments[i]):
			n++
		}
	}
	return n
}

// FormatProposal은 사람이 PR에서 읽을 제안 요약이다.
func FormatProposal(p Proposal, changes core.SourceChanges) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### 카탈로그 제안이 적용되었습니다\n기획서 변경: 추가 %d · 변경 %d · 삭제 %d\n\n", len(changes.Added), len(changes.Changed), len(changes.Removed))
	section := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		fmt.Fprintf(&b, "**%s (%d)**\n", title, len(lines))
		for _, l := range lines {
			fmt.Fprintf(&b, "- %s\n", l)
		}
		b.WriteString("\n")
	}
	var l []string
	for _, r := range p.Register {
		l = append(l, fmt.Sprintf("`%s` %s — 근거 %s", r.ID, r.Title, strings.Join(r.Sources, ", ")))
	}
	section("새 요구사항 등록", l)
	l = nil
	for _, u := range p.Update {
		l = append(l, "`"+u.ID+"` 정정")
	}
	section("수정", l)
	reasons := func(rs []Reason) []string {
		var out []string
		for _, r := range rs {
			out = append(out, fmt.Sprintf("`%s` — %s", r.ID, r.Reason))
		}
		return out
	}
	section("강등(재확정 필요)", reasons(p.Demote))
	section("폐기", reasons(p.Deprecate))
	section("영향 없음", reasons(p.Keep))
	l = nil
	for _, ig := range p.Ignore {
		l = append(l, fmt.Sprintf("`%s` — %s", ig.Path, ig.Reason))
	}
	section("요구사항으로 만들지 않는 기획서", l)
	if strings.TrimSpace(p.Notes) != "" {
		fmt.Fprintf(&b, "**메모**\n%s\n\n", strings.TrimSpace(p.Notes))
	}
	b.WriteString("이 PR을 병합하면 카탈로그에 반영되고 위 기획서 해시가 새 변경 감지 기준점이 됩니다.\n\n")
	b.WriteString(ProposalMarker(p))
	return b.String()
}

// FormatProblems는 제안이 거부됐다는 PR 코멘트다.
func FormatProblems(problems []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### 카탈로그 제안이 검증에서 거부되었습니다(%d건)\n다음 사이클에서 위반을 해결한 완전한 제안을 다시 씁니다.\n\n", len(problems))
	for _, p := range problems {
		fmt.Fprintf(&b, "- %s\n", p)
	}
	b.WriteString("\n" + ProblemsMarker(problems))
	return b.String()
}
