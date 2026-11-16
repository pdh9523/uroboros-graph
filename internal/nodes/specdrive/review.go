package specdrive

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// 지적의 심각도. blocker만 병합 게이트를 막고 재작업을 일으킨다. note는 기록해서 사람이 본다.
const (
	SeverityBlocker = "blocker"
	SeverityNote    = "note"
)

// Finding은 리뷰 AI의 지적 하나다.
type Finding struct {
	Where    string `json:"where"` // 파일 경로 또는 위치
	Issue    string `json:"issue"`
	Severity string `json:"severity"`
}

// IsBlocker는 심각도가 명시적으로 note가 아니면 blocker로 본다(알 수 없는 값은 안전한 쪽으로).
func (f Finding) IsBlocker() bool { return f.Severity != SeverityNote }

// Blockers는 게이트를 막는 지적만 돌려준다.
func Blockers(fs []Finding) []Finding { return filterFindings(fs, true) }

// Notes는 참고 지적만 돌려준다.
func Notes(fs []Finding) []Finding { return filterFindings(fs, false) }

func filterFindings(fs []Finding, blockers bool) []Finding {
	var out []Finding
	for _, f := range fs {
		if f.IsBlocker() == blockers {
			out = append(out, f)
		}
	}
	return out
}

var fenceRe = regexp.MustCompile("(?s)```json\\s*(.*?)```")

// ParseFindings는 리뷰 세션 출력의 마지막 ```json 블록에서 지적 목록을 읽는다.
// 블록이 없거나 깨졌으면 error — 이때는 '지적 없음'으로 취급하지 않고 다음 사이클에 다시 리뷰한다.
// severity가 비었거나 알 수 없는 값이면 blocker로 정규화한다.
func ParseFindings(output string) ([]Finding, error) {
	ms := fenceRe.FindAllStringSubmatch(output, -1)
	if len(ms) == 0 {
		return nil, fmt.Errorf("리뷰 출력에 ```json 블록이 없다")
	}
	var out struct {
		Findings []Finding `json:"findings"`
	}
	if err := json.Unmarshal([]byte(ms[len(ms)-1][1]), &out); err != nil {
		return nil, fmt.Errorf("리뷰 JSON 파싱 실패: %w", err)
	}
	for i := range out.Findings {
		if out.Findings[i].Severity != SeverityNote {
			out.Findings[i].Severity = SeverityBlocker
		}
	}
	return out.Findings, nil
}

// 리뷰 결과 마커. 어느 커밋을 리뷰했고 지적이 무엇이었는지를 PR 코멘트에 남긴다.
// 세션은 매번 새로 뜨므로 지적 목록 자체가 마커에 실려야 다음 사이클의 재작업 세션이 받을 수 있다.
var reviewRe = regexp.MustCompile(`<!-- uroboros:review sha=(\S+) findings=(\d+) data=(\S*) -->`)

func ReviewMarker(sha string, findings []Finding) string {
	b, _ := json.Marshal(findings)
	return fmt.Sprintf("<!-- uroboros:review sha=%s findings=%d data=%s -->", sha, len(findings), base64.StdEncoding.EncodeToString(b))
}

// ReviewRecord는 코멘트에서 읽은 리뷰 결과다.
type ReviewRecord struct {
	SHA      string
	Findings []Finding
}

// Blockers는 이 리뷰에서 게이트를 막은 지적이다.
func (r ReviewRecord) Blockers() []Finding { return Blockers(r.Findings) }

func decodeReview(comment string) (ReviewRecord, bool) {
	m := reviewRe.FindStringSubmatch(comment)
	if m == nil {
		return ReviewRecord{}, false
	}
	raw, err := base64.StdEncoding.DecodeString(m[3])
	if err != nil {
		return ReviewRecord{}, false
	}
	var fs []Finding
	if err := json.Unmarshal(raw, &fs); err != nil {
		return ReviewRecord{}, false
	}
	return ReviewRecord{SHA: m[1], Findings: fs}, true
}

// LastReview는 가장 최근 리뷰 결과를 돌려준다. 없으면 ok=false.
func LastReview(comments []string) (ReviewRecord, bool) {
	for i := len(comments) - 1; i >= 0; i-- {
		if r, ok := decodeReview(comments[i]); ok {
			return r, true
		}
	}
	return ReviewRecord{}, false
}

// TrailingFailedReviews는 최근부터 '연속으로 blocker가 있었던' 리뷰 횟수다.
// blocker가 없는 리뷰(note만 있어도)를 만나면 멈춘다. 재작업이 진전 없이 반복되는지 감지하는 데 쓴다.
func TrailingFailedReviews(comments []string) int {
	n := 0
	for i := len(comments) - 1; i >= 0; i-- {
		r, ok := decodeReview(comments[i])
		if !ok {
			continue
		}
		if len(r.Blockers()) == 0 {
			return n
		}
		n++
	}
	return n
}

func writeFindings(b *strings.Builder, fs []Finding) {
	for i, f := range fs {
		fmt.Fprintf(b, "%d. `%s` — %s\n", i+1, f.Where, f.Issue)
	}
}

// FormatReview는 리뷰 결과 코멘트 본문이다.
func FormatReview(sha string, findings []Finding, costUSD float64) string {
	blockers, notes := Blockers(findings), Notes(findings)
	var b strings.Builder
	switch {
	case len(blockers) > 0:
		fmt.Fprintf(&b, "### 리뷰 결과: 차단 지적 %d건 · 참고 %d건\n다음 사이클에서 차단 지적을 재작업합니다.\n\n#### 차단\n", len(blockers), len(notes))
		writeFindings(&b, blockers)
	case len(notes) > 0:
		fmt.Fprintf(&b, "### 리뷰 결과: 차단 지적 없음 · 참고 %d건\n게이트를 통과했습니다. 병합은 사람이 결정합니다. 아래 참고 항목은 병합 전에 확인하세요.\n", len(notes))
	default:
		b.WriteString("### 리뷰 결과: 지적 없음\n게이트를 통과했습니다. 병합은 사람이 결정합니다.\n")
	}
	if len(notes) > 0 {
		b.WriteString("\n#### 참고(병합을 막지 않음)\n")
		writeFindings(&b, notes)
	}
	fmt.Fprintf(&b, "\n리뷰 세션 비용: $%.2f\n\n%s", costUSD, ReviewMarker(sha, findings))
	return b.String()
}
