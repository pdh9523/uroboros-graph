package status

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

// DecisionKind는 사람이 내려야 할 결정의 종류다.
type DecisionKind string

const (
	// Attention: 자동 재작업이 반복돼도 진전이 없어 멈췄다(need-human). 가장 급하다(순환이 이 요구사항에서 멈춰 있다).
	Attention DecisionKind = "attention"
	// Answer: AI가 스스로 정할 수 없는 질문. 답변하고 이슈를 닫으면 작업이 재개된다.
	Answer DecisionKind = "answer"
	// Merge: 리뷰와 결정론 게이트를 통과한 PR. 병합(승인)하면 다음 단계로 넘어간다.
	Merge DecisionKind = "merge"
)

// Decision은 사람을 기다리는 일 하나다. 현황 이슈, 새 결정 알림, 요약이 모두 같은 모델을 쓴다.
type Decision struct {
	// Key는 결정을 식별하는 안정적인 키다("종류:owner/name#번호"). 알림을 이미 보냈는지 판단하는 데 쓴다.
	Key  string
	Kind DecisionKind
	Item Item
	What string // 무엇을 결정하는가
	Then string // 결정하면 어떻게 이어지는가
}

func (k DecisionKind) label() string {
	switch k {
	case Attention:
		return "확인"
	case Answer:
		return "답변"
	}
	return "병합"
}

func (k DecisionKind) rank() int {
	switch k {
	case Attention:
		return 0
	case Answer:
		return 1
	}
	return 2
}

// mergeThen은 PR 브랜치로 병합하면 무엇이 이어지는지 알려 준다.
func mergeThen(head string) string {
	switch {
	case strings.HasPrefix(head, "catalog/"):
		return "카탈로그 변경을 승인합니다 → spec-drive가 새·재확정 요구사항의 스펙 작업을 시작합니다"
	case strings.HasPrefix(head, "spec/"):
		return "스펙을 승인합니다(요구사항 confirmed) → dev가 구현 티켓을 만들고 구현을 시작합니다"
	case strings.HasPrefix(head, "dev/"):
		return "구현을 승인합니다 → verify가 배포본에서 E2E로 검증합니다"
	}
	return "승인합니다(병합)"
}

func newDecision(kind DecisionKind, it Item) Decision {
	d := Decision{Kind: kind, Item: it, Key: fmt.Sprintf("%s:%s#%d", kind, it.FullRepo, it.Number)}
	switch kind {
	case Attention:
		d.What = "원인을 확인하고 해결한 뒤 `need-human` 라벨을 뗀다(또는 PR·이슈를 닫는다)"
		d.Then = "자동 순환이 이 요구사항에서 다시 이어집니다"
	case Answer:
		d.What = "질문에 코멘트로 답하고 이슈를 닫는다"
		d.Then = "멈춰 있던 작업이 다음 실행에서 재개됩니다"
	default:
		d.What = "PR을 검토하고 병합한다(승인)"
		d.Then = mergeThen(it.Head)
	}
	return d
}

// Decisions는 사람이 내려야 할 결정을 시급한 순서로 돌려준다:
// 확인(순환이 멈춤) → 답변(AI가 멈춤) → 병합. 같은 종류 안에서는 오래 기다린 것이 먼저다(시각을 모르면 뒤로).
func (r *Report) Decisions() []Decision {
	var ds []Decision
	for _, it := range r.NeedsHuman {
		ds = append(ds, newDecision(Attention, it))
	}
	for _, it := range r.NeedsAnswer {
		ds = append(ds, newDecision(Answer, it))
	}
	for _, it := range r.AwaitingMerge {
		ds = append(ds, newDecision(Merge, it))
	}
	sort.SliceStable(ds, func(i, j int) bool {
		a, b := ds[i], ds[j]
		if a.Kind.rank() != b.Kind.rank() {
			return a.Kind.rank() < b.Kind.rank()
		}
		switch {
		case a.Item.Since.IsZero() != b.Item.Since.IsZero():
			return !a.Item.Since.IsZero()
		case !a.Item.Since.Equal(b.Item.Since):
			return a.Item.Since.Before(b.Item.Since)
		case a.Item.FullRepo != b.Item.FullRepo:
			return a.Item.FullRepo < b.Item.FullRepo
		}
		return a.Item.Number < b.Item.Number
	})
	return ds
}

// safe는 AI·사람이 쓴 제목을 마크다운 표·멘션에 안전하게 넣는다. '@'를 끊어 의도치 않은 멘션(알림)을 막고,
// 표 구분자와 줄바꿈을 없앤다.
func safe(s string) string {
	s = strings.ReplaceAll(s, "@", "@\u200b")
	s = strings.ReplaceAll(s, "|", "\\|")
	return strings.Join(strings.Fields(s), " ") // 줄바꿈·탭·연속 공백을 한 칸으로(표 행이 끊기지 않게)
}

func link(it Item) string {
	l := fmt.Sprintf("#%d", it.Number)
	if it.URL != "" {
		l = fmt.Sprintf("[#%d](%s)", it.Number, it.URL)
	}
	return fmt.Sprintf("%s %s %s", it.Repo, it.Kind, l)
}

func reqLabel(req string) string {
	switch req {
	case "":
		return ""
	case "_upstream":
		return "기획서 반영"
	}
	return "`" + req + "`"
}

func since(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02 15:04")
}

// evidenceText는 요구사항의 검증 증거를 한 칸에 보여 준다.
func evidenceText(q core.Requirement) string {
	if q.Status != core.Verified {
		return ""
	}
	if q.Evidence == nil {
		return "증거 없음(이행 전)"
	}
	rev := q.Evidence.Rev
	if len(rev) > 7 {
		rev = rev[:7]
	}
	day := q.Evidence.At
	if t, err := time.Parse(time.RFC3339, q.Evidence.At); err == nil {
		day = t.UTC().Format("2006-01-02")
	}
	text := fmt.Sprintf("`%s` · %s", rev, day)
	if q.Evidence.Flaky != "" {
		text += " ⚠ 간헐: " + safe(q.Evidence.Flaky) // 재시도에서 통과한 테스트(시간·경합에 기대는지 확인)
	}
	return text
}

// 현황 이슈 본문. 같은 입력이면 항상 같은 본문이다(시각을 넣지 않아 바뀐 것이 없으면 이슈를 수정하지 않는다).
const notifiedPrefix = "<!-- uroboros:status notified="

// IssueBody는 현황 이슈의 본문이다. 마지막 줄의 마커에 현재 결정 전체를 '알림을 보낸 것'으로 남긴다.
func (r *Report) IssueBody() string { return r.issueBody(r.decisionKeys()) }

func (r *Report) decisionKeys() []string {
	ds := r.Decisions()
	keys := make([]string, len(ds))
	for i, d := range ds {
		keys[i] = d.Key
	}
	return keys
}

// issueBody는 마커에 notified(알림을 이미 보낸 결정의 키)를 남겨 본문을 만든다.
func (r *Report) issueBody(notified []string) string {
	var b strings.Builder
	b.WriteString("# uroboros 현황\n\n")
	b.WriteString("> 순환이 자동으로 갱신하는 이슈입니다(직접 고치지 마세요). 새로 결정할 것이 생기면 코멘트로 알립니다.\n\n")

	ds := r.Decisions()
	fmt.Fprintf(&b, "## 사람이 결정할 것 (%d건)\n\n", len(ds))
	if len(ds) == 0 {
		b.WriteString("없음 — 모든 것이 자동으로 진행 중입니다.\n\n")
	} else {
		b.WriteString("| 종류 | 대상 | 요구사항 | 제목 | 무엇을 | 결정하면 | 대기 시작(UTC) |\n|---|---|---|---|---|---|---|\n")
		for _, d := range ds {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s |\n", d.Kind.label(), link(d.Item), reqLabel(d.Item.Req), safe(d.Item.Title), d.What, d.Then, since(d.Item.Since))
		}
		b.WriteString("\n")
	}

	// 요구사항별로 걸려 있는 것(결정, AI 진행)을 모은다.
	pending := map[string][]string{}
	for _, d := range ds {
		if d.Item.Req != "" {
			pending[d.Item.Req] = append(pending[d.Item.Req], fmt.Sprintf("%s #%d", d.Kind.label(), d.Item.Number))
		}
	}
	for _, it := range r.InProgress {
		if it.Req != "" {
			pending[it.Req] = append(pending[it.Req], fmt.Sprintf("AI 진행 #%d", it.Number))
		}
	}

	b.WriteString("## 요구사항\n\n")
	order := []core.Status{core.Registered, core.Reconfirm, core.Confirmed, core.Verified, core.Deprecated}
	var parts []string
	for _, st := range order {
		if r.Counts[st] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", st, r.Counts[st]))
		}
	}
	if len(parts) == 0 {
		parts = []string{"없음"}
	}
	fmt.Fprintf(&b, "%s\n\n", strings.Join(parts, " · "))
	if len(r.Requirements) > 0 {
		b.WriteString("| ID | 상태 | 제목 | 선행 | 검증 증거 | 걸려 있는 것 |\n|---|---|---|---|---|---|\n")
		for _, q := range r.Requirements {
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s |\n", q.ID, q.Status, safe(q.Title), strings.Join(q.DependsOn, ", "), evidenceText(q), strings.Join(pending[q.ID], ", "))
		}
		b.WriteString("\n")
	}

	if len(r.InProgress) > 0 {
		b.WriteString("## AI가 진행 중 (사람이 할 일 없음)\n\n")
		for _, it := range r.InProgress {
			fmt.Fprintf(&b, "- %s %s %s\n", link(it), reqLabel(it.Req), safe(it.Title))
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(&b, "%s%s -->\n", notifiedPrefix, strings.Join(notified, ","))
	return b.String()
}
