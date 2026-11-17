package status

import (
	"context"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

type fakeSrc struct {
	issues []github.Issue
	prs    []github.PR
	err    error
}

func (f fakeSrc) ListIssues(context.Context, string, ...string) ([]github.Issue, error) {
	return f.issues, f.err
}
func (f fakeSrc) ListPRs(context.Context, string) ([]github.PR, error) { return f.prs, f.err }

func catalog(t *testing.T) *core.Catalog {
	t.Helper()
	c := core.NewCatalog()
	for _, r := range []core.Requirement{{ID: "A", Title: "로그인"}, {ID: "B", Title: "로그아웃", DependsOn: []string{"A"}}, {ID: "C", Title: "검색"}} {
		if err := c.Register(r, core.Upstream, core.Human); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"A", "B"} {
		if err := c.Transition(id, core.Confirmed, core.SpecDrive, core.Human); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Transition("A", core.Verified, core.Verify, core.Auto); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestBuildClassifiesWhatWaitsOnWhom(t *testing.T) {
	spec := fakeSrc{
		issues: []github.Issue{
			{Number: 5, Title: "[질문] A: 정책?", URL: "u5", Labels: []string{"question", "req:A"}},
			{Number: 6, Title: "[질문] 기획서 반영: 분할", URL: "u6", Labels: []string{"question", "req:_upstream"}},
			{Number: 7, Title: "막힌 이슈", Labels: []string{"need-human", "req:C"}},
			{Number: 8, Title: "그냥 이슈", Labels: []string{"bug"}}, // 사람 대기 아님
		},
		prs: []github.PR{
			{Number: 11, Title: "[spec] B", URL: "p11", Labels: []string{"gate-passed", "req:B"}},
			{Number: 12, Title: "[spec] C 작성 중", Draft: true, Labels: []string{"req:C"}},
			{Number: 13, Title: "[spec] 막힘", Labels: []string{"need-human", "req:C"}},
		},
	}
	dev := fakeSrc{prs: []github.PR{{Number: 3, Title: "[dev] A", Labels: []string{"needs-rework", "req:A"}}}}

	rep, err := Build(context.Background(), catalog(t), NamedSource{Name: "스펙", Src: spec}, NamedSource{Name: "개발", Src: dev})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.NeedsAnswer) != 2 || len(rep.AwaitingMerge) != 1 || len(rep.NeedsHuman) != 2 || len(rep.InProgress) != 2 {
		t.Fatalf("답변 %d · 병합 대기 %d · 확인 %d · 진행 %d", len(rep.NeedsAnswer), len(rep.AwaitingMerge), len(rep.NeedsHuman), len(rep.InProgress))
	}
	if rep.WaitingOnHuman() != 5 {
		t.Errorf("사람 대기 = 답변+병합+확인: %d", rep.WaitingOnHuman())
	}
	// 같은 PR이 need-human이면서 gate-passed여도 '확인 필요'가 우선이다(막힌 것을 병합 대기로 오인하면 안 된다).
	rep2, _ := Build(context.Background(), catalog(t), NamedSource{Name: "스펙", Src: fakeSrc{prs: []github.PR{{Number: 1, Labels: []string{"gate-passed", "need-human"}}}}})
	if len(rep2.NeedsHuman) != 1 || len(rep2.AwaitingMerge) != 0 {
		t.Error("need-human이 gate-passed보다 우선해야 함")
	}
	// 개발 저장소의 PR도 같은 규칙으로 분류된다.
	if rep.InProgress[len(rep.InProgress)-1].Repo != "개발" {
		t.Errorf("저장소 이름이 보존돼야 함: %+v", rep.InProgress)
	}
}

func TestBuildCountsRequirementsByStatus(t *testing.T) {
	rep, err := Build(context.Background(), catalog(t))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Counts[core.Verified] != 1 || rep.Counts[core.Confirmed] != 1 || rep.Counts[core.Registered] != 1 {
		t.Errorf("%v", rep.Counts)
	}
	if rep.Requirements[0].ID != "A" || rep.Requirements[2].ID != "C" {
		t.Error("ID순 정렬")
	}
}

func TestBuildPropagatesSourceErrors(t *testing.T) {
	if _, err := Build(context.Background(), catalog(t), NamedSource{Name: "스펙", Src: fakeSrc{err: errTest}}); err == nil {
		t.Error("조회 실패를 '할 일 없음'으로 오인하게 숨기면 안 된다")
	}
}

type testErr struct{}

func (testErr) Error() string { return "네트워크" }

var errTest error = testErr{}

func TestMarkdownLeadsWithWhatHumansMustDo(t *testing.T) {
	spec := fakeSrc{
		issues: []github.Issue{{Number: 5, Title: "[질문] A: 정책?", URL: "https://x/5", Labels: []string{"question", "req:A"}}},
		prs:    []github.PR{{Number: 11, Title: "[spec] B", URL: "https://x/p11", Labels: []string{"gate-passed", "req:B"}}},
	}
	rep, _ := Build(context.Background(), catalog(t), NamedSource{Name: "스펙", Src: spec})
	md := rep.Markdown()
	for _, frag := range []string{
		"사람을 기다리는 것 2건", "답변이 필요한 질문 (1)", "[#5](https://x/5)", "`A`", "병합(승인) 대기 (1)", "[#11](https://x/p11)",
		"registered 1 · confirmed 1 · verified 1", "| `A` | verified | 로그인 |", "| `B` | confirmed | 로그아웃 | A |",
	} {
		if !strings.Contains(md, frag) {
			t.Errorf("현황에 %q 없음:\n%s", frag, md)
		}
	}
	// 사람 대기가 요구사항 표보다 먼저 나온다.
	if strings.Index(md, "사람을 기다리는 것") > strings.Index(md, "### 요구사항") {
		t.Error("사람 대기 목록이 먼저여야 함")
	}
	empty, _ := Build(context.Background(), catalog(t), NamedSource{Name: "스펙", Src: fakeSrc{}})
	if !strings.Contains(empty.Markdown(), "사람을 기다리는 것 없음") {
		t.Error("대기가 없으면 그렇게 말해야 함")
	}
}
