package status

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

var dashNow = time.Date(2026, 11, 21, 12, 30, 0, 0, time.UTC)

func ticket(n int, state string, created, closed time.Time, labels ...string) github.Issue {
	return github.Issue{Number: n, State: state, URL: "https://github.com/o/dev/issues/" + string(rune('0'+n%10)), CreatedAt: created, ClosedAt: closed, Labels: labels}
}

func dashReport() *Report {
	rep := &Report{
		Requirements: []core.Requirement{
			{ID: "A", Title: "로그인", Status: core.Verified, Priority: 1, Evidence: &core.Evidence{Rev: "abcdef1234567", ContractHash: "c", E2EHash: "e", At: "2026-11-20T03:04:05Z", Flaky: "TestRace"}},
			{ID: "B", Title: "로그아웃", Status: core.Verified, Priority: 2},
			{ID: "C", Title: "비밀번호", Status: core.Confirmed, Priority: 3, DependsOn: []string{"A", "B"}},
			{ID: "D", Title: "프로필", Status: core.Registered, Priority: 4},
			{ID: "E", Title: "옛 기능", Status: core.Deprecated, Priority: 5},
		},
		NeedsAnswer:   []Item{{Repo: "스펙", FullRepo: "o/spec", Kind: "이슈", Number: 7, Title: "정책?", URL: "https://x/7", Req: "D", Since: time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)}},
		AwaitingMerge: []Item{{Repo: "개발", FullRepo: "o/dev", Kind: "PR", Number: 9, Title: "[dev] C", URL: "https://x/9", Req: "C", Head: "dev/C", Since: time.Date(2026, 11, 21, 2, 0, 0, 0, time.UTC)}},
		InProgress:    []Item{{Repo: "스펙", FullRepo: "o/spec", Kind: "PR", Number: 11, Title: "[spec] D", URL: "https://x/11", Req: "D"}},
	}
	return rep
}

func TestBuildDashboardRowsProgressAndWaiting(t *testing.T) {
	tickets := []github.Issue{
		ticket(5, "CLOSED", time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC), time.Date(2026, 11, 19, 11, 0, 0, 0, time.UTC), "ticket", "req:A"),
		ticket(8, "CLOSED", time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC), time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC), "ticket", "bug", "audit", "req:A"),
		ticket(6, "OPEN", time.Date(2026, 11, 21, 1, 0, 0, 0, time.UTC), time.Time{}, "ticket", "req:C"),
		ticket(3, "OPEN", time.Time{}, time.Time{}, "question"), // 요구사항 라벨이 없는 티켓은 무시
	}
	d := BuildDashboard(dashReport(), tickets, DashOptions{Now: dashNow, SpecRepo: "o/spec", DevRepo: "o/dev"})

	// 진행률: 진행 대상(deprecated 제외) 대비 verified
	if d.Active != 4 || d.Verified != 2 || d.Deprecated != 1 || d.Percent != 50 {
		t.Errorf("진행률: active=%d verified=%d deprecated=%d pct=%d", d.Active, d.Verified, d.Deprecated, d.Percent)
	}
	var segs []string
	for _, s := range d.Segments {
		segs = append(segs, string(s.Status))
		if s.Status == core.Deprecated {
			t.Error("deprecated 는 막대에 넣지 않는다(진행 대상이 아님)")
		}
	}
	if strings.Join(segs, ",") != "verified,confirmed,registered" || d.Segments[0].Percent != "50.00" || d.Segments[1].Percent != "25.00" {
		t.Errorf("구간: %+v", d.Segments)
	}
	if got := d.Rows[0]; got.ID != "A" {
		t.Fatalf("우선순위순: %+v", d.Rows[0])
	}
	a, b, c, dd := d.Rows[0], d.Rows[1], d.Rows[2], d.Rows[3]

	// 티켓과 개발 기간
	if a.Ticket != "#8 외 1건 (버그 1)" || a.DevPeriod != "2026-11-18 ~ 2026-11-20 (1일 16시간)" {
		t.Errorf("A 티켓·기간: %q %q", a.Ticket, a.DevPeriod)
	}
	if c.Ticket != "#6" || c.DevPeriod != "2026-11-21 ~ 진행 중" {
		t.Errorf("C(열린 티켓): %q %q", c.Ticket, c.DevPeriod)
	}
	if b.Ticket != "" || b.DevPeriod != "" {
		t.Errorf("티켓 없는 요구사항: %q %q", b.Ticket, b.DevPeriod)
	}
	// 검증 증거
	if a.Evidence != "abcdef1 · 2026-11-20" || a.EvidenceURL != "https://github.com/o/dev/commit/abcdef1234567" || a.Flaky != "TestRace" {
		t.Errorf("A 증거: %+v", a)
	}
	if b.Evidence != "증거 없음(이행 전)" || b.EvidenceURL != "" {
		t.Errorf("B 증거: %+v", b)
	}
	if c.Evidence != "" {
		t.Errorf("verified 가 아니면 증거 칸이 비어야 함: %+v", c)
	}
	// 선행, 걸려 있는 것
	if len(c.Depends) != 2 || c.Depends[0].Text != "A" || c.Depends[0].URL != "#req-A" {
		t.Errorf("선행: %+v", c.Depends)
	}
	if len(c.Waiting) != 1 || c.Waiting[0].Text != "병합 #9" {
		t.Errorf("C 대기: %+v", c.Waiting)
	}
	if len(dd.Waiting) != 2 || dd.Waiting[0].Text != "답변 #7" || dd.Waiting[1].Text != "AI 진행 #11" {
		t.Errorf("D 대기: %+v", dd.Waiting)
	}
	if !strings.Contains(dd.Search, "답변 #7") || !strings.Contains(dd.Search, "프로필") {
		t.Errorf("검색 문자열: %q", dd.Search)
	}
	if d.AIInProgress != 1 || len(d.Decisions) != 2 || d.Decisions[0].Kind != "답변" {
		t.Errorf("결정: %+v ai=%d", d.Decisions, d.AIInProgress)
	}
	// 필터 선택지는 실제로 있는 상태만
	if len(d.Statuses) != 4 {
		t.Errorf("상태 선택지: %v", d.Statuses)
	}
}

func TestBuildDashboardEmptyAndNoDevRepo(t *testing.T) {
	d := BuildDashboard(&Report{}, nil, DashOptions{Now: dashNow, SpecRepo: "o/spec"})
	if d.Percent != 0 || d.Active != 0 || len(d.Rows) != 0 || len(d.Segments) != 0 {
		t.Errorf("빈 카탈로그: %+v", d)
	}
	if _, err := d.HTML(); err != nil {
		t.Errorf("빈 대시보드도 렌더링돼야 함: %v", err)
	}
	// 개발 저장소를 모르면 커밋 링크를 만들지 않는다.
	rep := &Report{Requirements: []core.Requirement{{ID: "A", Title: "t", Status: core.Verified, Evidence: &core.Evidence{Rev: "abc", ContractHash: "c", E2EHash: "e", At: "2026-11-20T00:00:00Z"}}}}
	if r := BuildDashboard(rep, nil, DashOptions{Now: dashNow}).Rows[0]; r.EvidenceURL != "" || r.Evidence != "abc · 2026-11-20" {
		t.Errorf("%+v", r)
	}
	// 모두 deprecated 이면 진행 대상 0, 막대 없음
	rep = &Report{Requirements: []core.Requirement{{ID: "A", Title: "t", Status: core.Deprecated}}}
	if d := BuildDashboard(rep, nil, DashOptions{Now: dashNow}); d.Active != 0 || d.Percent != 0 || len(d.Segments) != 0 {
		t.Errorf("%+v", d)
	}
}

func TestHumanDuration(t *testing.T) {
	for in, want := range map[time.Duration]string{
		10 * time.Second:              "1분 미만",
		12 * time.Minute:              "12분",
		3 * time.Hour:                 "3시간",
		3*time.Hour + 20*time.Minute:  "3시간 20분",
		24 * time.Hour:                "1일",
		26*time.Hour + 40*time.Minute: "1일 2시간",
		50 * 24 * time.Hour:           "50일",
	} {
		if got := humanDuration(in); got != want {
			t.Errorf("%v: %q want %q", in, got, want)
		}
	}
}

func TestDashboardHTMLRendersAllSections(t *testing.T) {
	tickets := []github.Issue{ticket(5, "CLOSED", time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC), time.Date(2026, 11, 19, 11, 0, 0, 0, time.UTC), "ticket", "req:A")}
	b, err := BuildDashboard(dashReport(), tickets, DashOptions{Now: dashNow, SpecRepo: "o/spec", DevRepo: "o/dev"}).HTML()
	if err != nil {
		t.Fatal(err)
	}
	h := string(b)
	for _, frag := range []string{
		"<title>uroboros 현황</title>", "생성 2026-11-21 12:30 UTC", "스펙 o/spec", "개발 o/dev",
		`<span class="pct">50%</span>`, "완료 2 / 진행 대상 4 · deprecated 1건 제외", "AI 진행 중 1건",
		`style="width: 50.00%"`, `class="s-verified"`, "사람이 결정할 것 (2건)",
		`id="req-C"`, `href="#req-A"`, "병합 #9", "답변 #7", "⚠ 간헐: TestRace",
		`href="https://github.com/o/dev/commit/abcdef1234567"`, "2026-11-18 ~ 2026-11-19 (1일 2시간)",
		`<select id="st">`, `<option value="verified">verified</option>`,
	} {
		if !strings.Contains(h, frag) {
			t.Errorf("HTML 에 %q 가 있어야 함", frag)
		}
	}
	// html/template 이 값을 안전하지 않다고 판단하면 ZgotmplZ 로 바꾼다. 있으면 템플릿이 깨진 것이다.
	if strings.Contains(h, "ZgotmplZ") {
		t.Errorf("이스케이프 필터가 값을 막았다(ZgotmplZ)")
	}
	// 같은 입력이면 항상 같은 출력이다.
	b2, _ := BuildDashboard(dashReport(), tickets, DashOptions{Now: dashNow, SpecRepo: "o/spec", DevRepo: "o/dev"}).HTML()
	if string(b2) != h {
		t.Error("출력이 결정적이지 않음")
	}
}

// 자급자족: 외부 스크립트·스타일·폰트·이미지를 불러오지 않는다(아티팩트로 내려받아 오프라인에서 열어도 같고, 추적·공급망 위험이 없다).
func TestDashboardHTMLIsSelfContained(t *testing.T) {
	b, _ := BuildDashboard(dashReport(), nil, DashOptions{Now: dashNow, SpecRepo: "o/spec", DevRepo: "o/dev"}).HTML()
	h := string(b)
	for _, bad := range []string{"<script src", "<link ", "@import", "url(", "<img", "<iframe", "fetch(", "XMLHttpRequest", "http://"} {
		if strings.Contains(h, bad) {
			t.Errorf("외부 리소스·네트워크 호출 흔적: %q", bad)
		}
	}
	// 스크립트는 인라인 하나뿐이다.
	if n := strings.Count(h, "<script>"); n != 1 {
		t.Errorf("인라인 스크립트 1개: %d", n)
	}
	// 링크는 모두 GitHub 또는 문서 안 앵커다.
	for _, m := range regexp.MustCompile(`href="([^"]*)"`).FindAllStringSubmatch(h, -1) {
		if !strings.HasPrefix(m[1], "#") && !strings.HasPrefix(m[1], "https://") {
			t.Errorf("예상 밖의 링크: %q", m[1])
		}
	}
	// 새 창으로 여는 링크는 opener 를 끊는다.
	if strings.Contains(h, `target="_blank"`) && !strings.Contains(h, `rel="noopener noreferrer"`) {
		t.Error("target=_blank 에는 rel=noopener noreferrer 가 필요하다")
	}
}

// 제목·요구사항 이름처럼 AI·사람이 쓴 텍스트가 스크립트를 실행하거나 속성·표를 깨뜨리면 안 된다.
func TestDashboardHTMLEscapesUntrustedText(t *testing.T) {
	evil := `</td><script>alert(1)</script><img src=x onerror=alert(2)>"'`
	rep := &Report{
		Requirements: []core.Requirement{{ID: "A", Title: evil, Status: core.Registered}},
		NeedsAnswer:  []Item{{Repo: "스펙", FullRepo: "o/spec", Kind: "이슈", Number: 1, Title: evil, URL: `javascript:alert(3)`, Req: "A"}},
	}
	b, err := BuildDashboard(rep, []github.Issue{{Number: 2, State: "OPEN", URL: `javascript:alert(4)`, Labels: []string{"req:A"}}}, DashOptions{Now: dashNow, SpecRepo: "o/spec"}).HTML()
	if err != nil {
		t.Fatal(err)
	}
	h := string(b)
	if strings.Contains(h, "<script>alert") || strings.Contains(h, "<img src=x") || strings.Contains(h, "onerror=alert(2)>") {
		t.Errorf("텍스트가 마크업으로 해석됨:\n%s", h)
	}
	if strings.Contains(h, `href="javascript:`) {
		t.Errorf("javascript: 링크가 그대로 들어감")
	}
	if !strings.Contains(h, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("이스케이프된 텍스트가 보여야 함")
	}
	if n := strings.Count(h, "<script>"); n != 1 {
		t.Errorf("스크립트는 우리 인라인 하나뿐이어야 함: %d", n)
	}
}

func TestSameDashboardIgnoresOnlyTheGeneratedTime(t *testing.T) {
	rep := dashReport()
	at := func(h int) []byte {
		b, err := BuildDashboard(rep, nil, DashOptions{Now: time.Date(2026, 11, 21, h, 0, 0, 0, time.UTC), SpecRepo: "o/spec"}).HTML()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if !SameDashboard(at(10), at(11)) {
		t.Error("생성 시각만 다르면 같은 대시보드")
	}
	if SameDashboard(at(10), at(10)[:len(at(10))-20]) {
		t.Error("내용이 잘려 있으면 다르다")
	}
	changed := dashReport()
	changed.Requirements[0].Status = core.Confirmed
	b, _ := BuildDashboard(changed, nil, DashOptions{Now: time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC), SpecRepo: "o/spec"}).HTML()
	if SameDashboard(at(10), b) {
		t.Error("상태가 바뀌면 다른 대시보드(생성 시각이 같아도)")
	}
}

// 표는 우선순위순이다(ID 순서와 다를 수 있다).
func TestDashboardRowsAreOrderedByPriorityThenID(t *testing.T) {
	rep := &Report{Requirements: []core.Requirement{
		{ID: "Z", Title: "z", Status: core.Registered, Priority: 1},
		{ID: "B", Title: "b", Status: core.Registered, Priority: 3},
		{ID: "A", Title: "a", Status: core.Registered, Priority: 3},
		{ID: "M", Title: "m", Status: core.Registered, Priority: 2},
	}}
	var ids []string
	for _, r := range BuildDashboard(rep, nil, DashOptions{Now: dashNow}).Rows {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "Z,M,A,B" {
		t.Errorf("우선순위, 같으면 ID 순: %v", ids)
	}
}

// 개발 기간의 시작은 가장 이른 티켓 생성 시각이다(조회 순서와 무관하게).
func TestDevPeriodStartsAtTheEarliestTicketRegardlessOfOrder(t *testing.T) {
	rep := &Report{Requirements: []core.Requirement{{ID: "A", Title: "t", Status: core.Verified}}}
	late := ticket(9, "CLOSED", time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC), "ticket", "bug", "req:A")
	early := ticket(5, "CLOSED", time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC), "ticket", "req:A")
	for name, ts := range map[string][]github.Issue{"늦은 것 먼저": {late, early}, "이른 것 먼저": {early, late}} {
		r := BuildDashboard(rep, ts, DashOptions{Now: dashNow}).Rows[0]
		if r.DevPeriod != "2026-11-18 ~ 2026-11-21 (3일)" {
			t.Errorf("%s: %q", name, r.DevPeriod)
		}
	}
}

// 새 창으로 여는 링크는 모두 opener 를 끊어야 한다(어느 하나만 빠져도 안 된다).
func TestEveryNewWindowLinkDropsTheOpener(t *testing.T) {
	b, _ := BuildDashboard(dashReport(), []github.Issue{ticket(5, "OPEN", time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC), time.Time{}, "ticket", "req:A")}, DashOptions{Now: dashNow, SpecRepo: "o/spec", DevRepo: "o/dev"}).HTML()
	anchors := regexp.MustCompile(`<a [^>]*>`).FindAllString(string(b), -1)
	n := 0
	for _, a := range anchors {
		if strings.Contains(a, `target="_blank"`) {
			n++
			if !strings.Contains(a, `rel="noopener noreferrer"`) {
				t.Errorf("rel 이 없는 새 창 링크: %s", a)
			}
		}
	}
	if n < 4 {
		t.Errorf("결정·대기·티켓·증거 링크가 새 창으로 열려야 함: %d", n)
	}
}
