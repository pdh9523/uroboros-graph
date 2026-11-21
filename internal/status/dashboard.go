package status

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

// 정적 대시보드(`graph status -html`). 서버·DB 없이 HTML 한 장으로 요구사항의 진행을 보여 준다: 진행률 막대, 요구사항 표(상태·선행·
// 대기 사유·티켓·개발 기간·검증 증거), 사람이 결정할 것. 외부 리소스를 쓰지 않는 자급자족 파일이라 아티팩트로 내려받아 열거나
// 정적 사이트(Pages)로 올려도 같다. 개발 비용 열은 세션 비용이 영구 기록되지 않아(로그에만 있다) 아직 없다.

//go:embed dashboard.html.tmpl
var dashboardTmpl string

// DashOptions는 대시보드를 만드는 데 필요한 부가 정보다.
type DashOptions struct {
	Now      time.Time
	SpecRepo string // owner/name
	DevRepo  string // owner/name (비우면 티켓·증거 링크를 만들지 않는다)
}

// Ref는 표 안의 링크 하나다.
type Ref struct {
	Text string
	URL  string
}

// DashRow는 요구사항 하나의 표 행이다.
type DashRow struct {
	ID          string
	Title       string
	Status      core.Status
	Priority    int
	Depends     []Ref // 선행 요구사항(앵커로 이어진다)
	Waiting     []Ref // 이 요구사항에 걸려 있는 결정과 AI 진행
	Ticket      string
	TicketURL   string
	DevPeriod   string // "2026-11-18 ~ 2026-11-19 (1일 2시간)" | "2026-11-18 ~ 진행 중" | ""
	Evidence    string // "abc1234 · 2026-11-20"
	EvidenceURL string
	Flaky       string
	// Search는 검색 상자가 훑는 소문자 문자열이다.
	Search string
}

// Segment는 진행률 막대의 한 구간이다.
type Segment struct {
	Status  core.Status
	Count   int
	Percent string // 진행 대상 대비 너비(CSS 에 쓴다)
}

// DecisionRow는 사람이 결정할 것 하나다.
type DecisionRow struct {
	Kind  string
	Link  Ref
	Req   string
	Title string
	What  string
	Then  string
	Since string
}

// Dashboard는 렌더링할 데이터다.
type Dashboard struct {
	Generated    string
	SpecRepo     string
	DevRepo      string
	Active       int // 진행 대상(deprecated 제외)
	Deprecated   int
	Verified     int
	Percent      int
	Segments     []Segment
	Decisions    []DecisionRow
	Rows         []DashRow
	Statuses     []core.Status // 필터 선택지(실제로 있는 상태만)
	AIInProgress int
}

var statusOrder = []core.Status{core.Verified, core.Confirmed, core.Reconfirm, core.Registered, core.Deprecated}

func fmtDay(t time.Time) string { return t.UTC().Format("2006-01-02") }

// humanDuration은 "1일 2시간", "3시간", "12분" 처럼 가장 큰 두 단위만 보여 준다.
func humanDuration(d time.Duration) string {
	if d < time.Minute {
		return "1분 미만"
	}
	days := int(d / (24 * time.Hour))
	hours := int(d%(24*time.Hour)) / int(time.Hour)
	mins := int(d%time.Hour) / int(time.Minute)
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%d일 %d시간", days, hours)
	case days > 0:
		return fmt.Sprintf("%d일", days)
	case hours > 0 && mins > 0:
		return fmt.Sprintf("%d시간 %d분", hours, mins)
	case hours > 0:
		return fmt.Sprintf("%d시간", hours)
	}
	return fmt.Sprintf("%d분", mins)
}

// devPeriod는 요구사항의 구현 티켓들로 개발 기간을 만든다: 가장 이른 티켓 생성부터, 열린 티켓이 없으면 가장 늦은 닫힘까지.
func devPeriod(ts []github.Issue) (label, url, period string) {
	if len(ts) == 0 {
		return "", "", ""
	}
	start := ts[0].CreatedAt
	var end time.Time
	open, bugs := false, 0
	latest := ts[0]
	for _, t := range ts {
		if !t.CreatedAt.IsZero() && (start.IsZero() || t.CreatedAt.Before(start)) {
			start = t.CreatedAt
		}
		if strings.EqualFold(t.State, "open") {
			open = true
		} else if t.ClosedAt.After(end) {
			end = t.ClosedAt
		}
		for _, l := range t.Labels {
			if l == "bug" {
				bugs++
				break
			}
		}
		if t.Number > latest.Number {
			latest = t
		}
	}
	label = fmt.Sprintf("#%d", latest.Number)
	if len(ts) > 1 {
		label += fmt.Sprintf(" 외 %d건", len(ts)-1)
		if bugs > 0 {
			label += fmt.Sprintf(" (버그 %d)", bugs)
		}
	}
	switch {
	case start.IsZero():
	case open || end.IsZero():
		period = fmtDay(start) + " ~ 진행 중"
	default:
		period = fmt.Sprintf("%s ~ %s (%s)", fmtDay(start), fmtDay(end), humanDuration(end.Sub(start)))
	}
	return label, latest.URL, period
}

// BuildDashboard는 현황 보고와 개발 저장소의 티켓으로 대시보드 데이터를 만든다.
func BuildDashboard(rep *Report, tickets []github.Issue, opt DashOptions) Dashboard {
	d := Dashboard{Generated: opt.Now.UTC().Format("2006-01-02 15:04") + " UTC", SpecRepo: opt.SpecRepo, DevRepo: opt.DevRepo}

	// 요구사항에 걸려 있는 것(결정, AI 진행)
	waiting := map[string][]Ref{}
	for _, dec := range rep.Decisions() {
		if dec.Item.Req != "" {
			waiting[dec.Item.Req] = append(waiting[dec.Item.Req], Ref{Text: fmt.Sprintf("%s #%d", dec.Kind.label(), dec.Item.Number), URL: dec.Item.URL})
		}
	}
	for _, it := range rep.InProgress {
		d.AIInProgress++
		if it.Req != "" {
			waiting[it.Req] = append(waiting[it.Req], Ref{Text: fmt.Sprintf("AI 진행 #%d", it.Number), URL: it.URL})
		}
	}
	byReq := map[string][]github.Issue{}
	for _, t := range tickets {
		if id := github.ReqIDFromLabels(t.Labels); id != "" {
			byReq[id] = append(byReq[id], t)
		}
	}

	for _, q := range rep.Requirements {
		row := DashRow{ID: q.ID, Title: q.Title, Status: q.Status, Priority: q.Priority, Waiting: waiting[q.ID]}
		for _, dep := range q.DependsOn {
			row.Depends = append(row.Depends, Ref{Text: dep, URL: "#req-" + dep})
		}
		row.Ticket, row.TicketURL, row.DevPeriod = devPeriod(byReq[q.ID])
		if q.Status == core.Verified {
			if q.Evidence != nil {
				rev := q.Evidence.Rev
				if len(rev) > 7 {
					rev = rev[:7]
				}
				day := q.Evidence.At
				if t, err := time.Parse(time.RFC3339, q.Evidence.At); err == nil {
					day = fmtDay(t)
				}
				row.Evidence = rev + " · " + day
				if opt.DevRepo != "" {
					row.EvidenceURL = "https://github.com/" + opt.DevRepo + "/commit/" + q.Evidence.Rev
				}
				row.Flaky = q.Evidence.Flaky
			} else {
				row.Evidence = "증거 없음(이행 전)"
			}
		}
		var sb strings.Builder
		sb.WriteString(strings.ToLower(q.ID + " " + q.Title + " " + string(q.Status)))
		for _, w := range row.Waiting {
			sb.WriteString(" " + strings.ToLower(w.Text))
		}
		row.Search = sb.String()
		d.Rows = append(d.Rows, row)
	}
	sort.SliceStable(d.Rows, func(i, j int) bool {
		if d.Rows[i].Priority != d.Rows[j].Priority {
			return d.Rows[i].Priority < d.Rows[j].Priority
		}
		return d.Rows[i].ID < d.Rows[j].ID
	})

	// 진행률: 진행 대상(deprecated 제외) 대비 verified 비율
	counts := map[core.Status]int{}
	for _, r := range d.Rows {
		counts[r.Status]++
	}
	d.Deprecated = counts[core.Deprecated]
	d.Verified = counts[core.Verified]
	d.Active = len(d.Rows) - d.Deprecated
	if d.Active > 0 {
		d.Percent = d.Verified * 100 / d.Active
	}
	for _, st := range statusOrder {
		if counts[st] == 0 {
			continue
		}
		d.Statuses = append(d.Statuses, st)
		if st == core.Deprecated || d.Active == 0 {
			continue
		}
		d.Segments = append(d.Segments, Segment{Status: st, Count: counts[st], Percent: fmt.Sprintf("%.2f", float64(counts[st])*100/float64(d.Active))})
	}

	for _, dec := range rep.Decisions() {
		d.Decisions = append(d.Decisions, DecisionRow{
			Kind: dec.Kind.label(), Link: Ref{Text: link(dec.Item), URL: dec.Item.URL}, Req: reqLabelPlain(dec.Item.Req),
			Title: dec.Item.Title, What: dec.What, Then: dec.Then, Since: since(dec.Item.Since),
		})
	}
	return d
}

// reqLabelPlain은 요구사항 ID를 표시용 글자로 바꾼다(백틱 없이).
func reqLabelPlain(req string) string {
	switch req {
	case "":
		return ""
	case "_upstream":
		return "기획서 반영"
	}
	return req
}

// HTML은 대시보드를 자급자족 HTML 한 장으로 렌더링한다. 모든 값은 html/template 이 문맥에 맞게 이스케이프한다
// (제목처럼 AI·사람이 쓴 텍스트가 스크립트를 실행하거나 표를 깨뜨리면 안 된다).
func (d Dashboard) HTML() ([]byte, error) {
	t, err := template.New("dashboard").Parse(dashboardTmpl)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, d); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

var generatedRe = regexp.MustCompile(`생성 \d{4}-\d{2}-\d{2} \d{2}:\d{2} UTC`)

// SameDashboard 는 생성 시각을 빼고 두 대시보드가 같은지 본다. 정적 사이트에 올릴 때 시각만 달라진 것으로는 갱신하지 않는다
// (순환마다 커밋이 쌓이지 않게).
func SameDashboard(current, next []byte) bool {
	norm := func(b []byte) []byte { return generatedRe.ReplaceAll(b, []byte("생성 -")) }
	return bytes.Equal(norm(current), norm(next))
}
