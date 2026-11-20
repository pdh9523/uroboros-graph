package status

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

func at(h int) time.Time { return time.Date(2026, 11, 18, h, 0, 0, 0, time.UTC) }

func item(repo, kind string, n int, req, head string, since time.Time) Item {
	return Item{Repo: "스펙", FullRepo: repo, Kind: kind, Number: n, Title: kind + "-" + req, URL: "https://x/" + req, Req: req, Head: head, Since: since}
}

func TestDecisionsAreOrderedByUrgencyThenAge(t *testing.T) {
	rep := &Report{
		AwaitingMerge: []Item{item("o/spec", "PR", 30, "C", "spec/C", at(9)), item("o/dev", "PR", 31, "A", "dev/A", at(5))},
		NeedsAnswer:   []Item{item("o/spec", "이슈", 20, "B", "", at(8)), item("o/spec", "이슈", 21, "A", "", time.Time{}), item("o/spec", "이슈", 22, "A", "", at(2))},
		NeedsHuman:    []Item{item("o/dev", "PR", 40, "A", "dev/A", at(11))},
	}
	var got []string
	for _, d := range rep.Decisions() {
		got = append(got, d.Key)
	}
	want := []string{
		"attention:o/dev#40",                                       // 순환이 멈춰 있다: 가장 급함
		"answer:o/spec#22", "answer:o/spec#20", "answer:o/spec#21", // AI가 멈춰 있다: 오래된 것 먼저, 시각을 모르면 뒤
		"merge:o/dev#31", "merge:o/spec#30",
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("순서:\n got %v\nwant %v", got, want)
	}
}

func TestDecisionKeysAreStableAndDistinguishRepos(t *testing.T) {
	// 같은 번호라도 저장소가 다르면 다른 결정이다(스펙 저장소 #5 와 개발 저장소 #5).
	rep := &Report{AwaitingMerge: []Item{item("o/spec", "PR", 5, "A", "spec/A", at(1)), item("o/dev", "PR", 5, "A", "dev/A", at(1))}}
	ds := rep.Decisions()
	if len(ds) != 2 || ds[0].Key == ds[1].Key {
		t.Errorf("키가 저장소를 구분해야 함: %+v", ds)
	}
	if rep.Decisions()[0].Key != ds[0].Key {
		t.Error("키가 호출마다 달라짐")
	}
}

func TestMergeDecisionExplainsWhatFollows(t *testing.T) {
	for head, want := range map[string]string{
		"catalog/update": "spec-drive가",
		"spec/LOGIN-1":   "dev가 구현 티켓",
		"dev/LOGIN-1":    "verify가 배포본",
		"feature/x":      "승인합니다",
	} {
		d := newDecision(Merge, item("o/r", "PR", 1, "A", head, at(1)))
		if !strings.Contains(d.Then, want) {
			t.Errorf("%s: %q 에 %q 가 있어야 함", head, d.Then, want)
		}
	}
}

func verifiedCatalog(t *testing.T) *core.Catalog {
	t.Helper()
	c := catalog(t) // A verified(증거 없음), B confirmed, C registered
	c.Requirements = append(c.Requirements, core.Requirement{ID: "D", Title: "프로필", Status: core.Verified,
		Evidence: &core.Evidence{Rev: "ebc5e3d1234567", ContractHash: "c", E2EHash: "e", At: "2026-11-18T03:04:05Z"}})
	return c
}

func TestIssueBodyShowsDecisionsEvidenceAndPendingWork(t *testing.T) {
	rep, err := Build(context.Background(), verifiedCatalog(t), NamedSource{Name: "스펙", Repo: "o/spec", Src: fakeSrc{
		issues: []github.Issue{{Number: 16, Title: "[질문] D: 만료 정책?", URL: "https://x/16", Labels: []string{"question", "req:D"}, CreatedAt: at(7)}},
		prs: []github.PR{
			{Number: 17, Title: "[spec] B", URL: "https://x/17", Head: "spec/B", Labels: []string{"gate-passed", "req:B"}, CreatedAt: at(8)},
			{Number: 18, Title: "[spec] C", URL: "https://x/18", Head: "spec/C", Labels: []string{"req:C"}, Draft: true},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	body := rep.IssueBody()
	for _, frag := range []string{
		"## 사람이 결정할 것 (2건)",
		"| 답변 | 스펙 이슈 [#16](https://x/16) | `D` |", "질문에 코멘트로 답하고", "2026-11-18 07:00",
		"| 병합 | 스펙 PR [#17](https://x/17) | `B` |", "dev가 구현 티켓",
		"| `D` | verified | 프로필 |  | `ebc5e3d` · 2026-11-18 | 답변 #16 |", // 증거와 걸려 있는 질문
		"| `A` | verified | 로그인 |  | 증거 없음(이행 전) |  |",                  // 이행 전 verified
		"| `B` | confirmed | 로그아웃 | A |  | 병합 #17 |",
		"| `C` | registered | 검색 |  |  | AI 진행 #18 |",
		"## AI가 진행 중", "<!-- uroboros:status notified=answer:o/spec#16,merge:o/spec#17 -->",
	} {
		if !strings.Contains(body, frag) {
			t.Errorf("본문에 %q 가 있어야 함:\n%s", frag, body)
		}
	}
	if body != rep.IssueBody() {
		t.Error("같은 입력인데 본문이 달라짐(바뀐 것이 없으면 이슈를 수정하지 않는다는 전제가 깨진다)")
	}
	// 시각이 본문에 들어가면 매 실행마다 본문이 바뀐다.
	if strings.Contains(body, "갱신 시각") || strings.Contains(body, time.Now().UTC().Format("2006-01-02 15:04")) {
		t.Error("실행 시각이 본문에 들어감")
	}
}

func TestIssueBodyWithNothingWaiting(t *testing.T) {
	rep, err := Build(context.Background(), verifiedCatalog(t), NamedSource{Name: "스펙", Repo: "o/spec", Src: fakeSrc{}})
	if err != nil {
		t.Fatal(err)
	}
	body := rep.IssueBody()
	if !strings.Contains(body, "## 사람이 결정할 것 (0건)") || !strings.Contains(body, "모든 것이 자동으로 진행 중") || strings.Contains(body, "| 종류 |") {
		t.Errorf("결정이 없으면 표 없이 안내만: %s", body)
	}
	if !strings.HasSuffix(strings.TrimSpace(body), "notified= -->") {
		t.Errorf("마커는 비어 있어야 함: %s", body)
	}
}

// AI·사람이 쓴 제목이 표를 깨거나 의도치 않은 멘션(알림)을 만들면 안 된다.
func TestIssueBodyNeutralizesUntrustedText(t *testing.T) {
	rep := &Report{NeedsAnswer: []Item{item("o/spec", "이슈", 1, "A", "", at(1))}}
	rep.NeedsAnswer[0].Title = "정책 | @victim 에게 알림\r\n둘째 줄"
	rep.Requirements = []core.Requirement{{ID: "A", Title: "제목 | @other", Status: core.Registered}}
	body := rep.IssueBody()
	if strings.Contains(body, "@victim") || strings.Contains(body, "@other") {
		t.Errorf("'@' 뒤에 영폭 공백을 넣어 멘션을 끊어야 함:\n%s", body)
	}
	if strings.Contains(body, "\r") {
		t.Errorf("CR 이 본문에 남음(윈도 줄바꿈이 표를 깬다)")
	}
	// 제목이 한 줄로 합쳐져야 한다. 줄바꿈이 남으면 표 행이 끊겨 표가 깨진다.
	if !strings.Contains(body, "알림 둘째 줄") || strings.Count(body, "\n| 답변 |") != 1 {
		t.Errorf("줄바꿈이 표를 깨면 안 됨:\n%s", body)
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "둘째 줄") && (!strings.HasPrefix(line, "| 답변 |") || !strings.HasSuffix(line, "|")) {
			t.Errorf("제목이 표 행 밖으로 샘: %q", line)
		}
	}
	if !strings.Contains(body, `정책 \| @`) {
		t.Errorf("표 구분자는 이스케이프:\n%s", body)
	}
}

func TestBuildFillsDecisionFieldsFromSources(t *testing.T) {
	rep, err := Build(context.Background(), core.NewCatalog(), NamedSource{Name: "개발", Repo: "o/dev", Src: fakeSrc{
		prs: []github.PR{{Number: 9, Title: "t", URL: "u", Head: "dev/A", Labels: []string{"gate-passed", "req:A"}, CreatedAt: at(3)}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	it := rep.AwaitingMerge[0]
	if it.FullRepo != "o/dev" || it.Head != "dev/A" || !it.Since.Equal(at(3)) {
		t.Errorf("Item 필드: %+v", it)
	}
}

func TestEvidenceColumnFlagsFlakyTests(t *testing.T) {
	q := core.Requirement{ID: "A", Status: core.Verified, Evidence: &core.Evidence{Rev: "abcdef123456", ContractHash: "c", E2EHash: "e", At: "2026-11-18T03:04:05Z", Flaky: "TestRace, Test|Pipe @x"}}
	got := evidenceText(q)
	if !strings.Contains(got, "`abcdef1` · 2026-11-18") || !strings.Contains(got, "⚠ 간헐: TestRace, Test\\|Pipe") || strings.Contains(got, "@x") {
		t.Errorf("간헐 표시(표를 깨거나 멘션을 만들면 안 됨): %q", got)
	}
	q.Evidence.Flaky = ""
	if strings.Contains(evidenceText(q), "간헐") {
		t.Error("간헐이 없으면 표시하지 않음")
	}
}
