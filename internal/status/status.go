// Package status는 파이프라인의 현재 상태를 한눈에 보여 준다(영상의 '진행 현황 대시보드').
// 사람이 이슈와 PR을 일일이 열어 보지 않아도 '어디를 봐야 하는지'를 알려 주는 것이 목적이다.
package status

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

// Source는 한 저장소의 열린 이슈·PR을 읽는다(github.Client가 구현).
type Source interface {
	ListIssues(ctx context.Context, state string, labels ...string) ([]github.Issue, error)
	ListPRs(ctx context.Context, state string) ([]github.PR, error)
}

// NamedSource는 이름(스펙/개발 등)을 붙인 저장소다.
type NamedSource struct {
	Name string
	Repo string
	Src  Source
}

// Item은 사람이나 AI가 처리해야 할 이슈·PR 하나다.
type Item struct {
	Repo   string
	Kind   string // "이슈" | "PR"
	Number int
	Title  string
	URL    string
	Req    string // 요구사항 ID(라벨 req:<ID>)
	Draft  bool
	// FullRepo는 owner/name 이다(결정을 식별하는 안정적인 키에 쓴다).
	FullRepo string
	// Head는 PR의 브랜치다(이슈는 비어 있다). 병합하면 무엇이 이어지는지 알려 주는 데 쓴다.
	Head string
	// Since는 생성 시각이다(알 수 없으면 zero). 사람이 기다린 시작 시점으로 보여 준다.
	Since time.Time
}

type Report struct {
	Requirements []core.Requirement
	Counts       map[core.Status]int

	NeedsAnswer   []Item // 열린 질문 이슈: 사람의 답변이 필요
	AwaitingMerge []Item // 리뷰·게이트를 통과한 PR: 사람의 병합(승인) 대기
	NeedsHuman    []Item // need-human: 자동 재작업을 멈추고 사람 확인을 요청
	InProgress    []Item // 그 밖의 열린 PR: AI가 진행 중
}

// 사람을 기다린다 = 답변이 필요한 질문 + 병합 대기 + need-human.
func (r *Report) WaitingOnHuman() int {
	return len(r.NeedsAnswer) + len(r.AwaitingMerge) + len(r.NeedsHuman)
}

func has(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

// Build는 카탈로그와 각 저장소의 열린 이슈·PR로 현황을 만든다.
func Build(ctx context.Context, cat *core.Catalog, sources ...NamedSource) (*Report, error) {
	rep := &Report{Counts: map[core.Status]int{}}
	rep.Requirements = append(rep.Requirements, cat.Requirements...)
	sort.Slice(rep.Requirements, func(i, j int) bool { return rep.Requirements[i].ID < rep.Requirements[j].ID })
	for _, r := range rep.Requirements {
		rep.Counts[r.Status]++
	}

	for _, s := range sources {
		issues, err := s.Src.ListIssues(ctx, "open")
		if err != nil {
			return nil, fmt.Errorf("%s 저장소 이슈 조회: %w", s.Name, err)
		}
		for _, is := range issues {
			it := Item{Repo: s.Name, FullRepo: s.Repo, Kind: "이슈", Number: is.Number, Title: is.Title, URL: is.URL, Req: github.ReqIDFromLabels(is.Labels), Since: is.CreatedAt}
			switch {
			case has(is.Labels, github.LabelNeedHuman):
				rep.NeedsHuman = append(rep.NeedsHuman, it)
			case has(is.Labels, github.LabelQuestion):
				rep.NeedsAnswer = append(rep.NeedsAnswer, it)
			}
		}
		prs, err := s.Src.ListPRs(ctx, "open")
		if err != nil {
			return nil, fmt.Errorf("%s 저장소 PR 조회: %w", s.Name, err)
		}
		for _, pr := range prs {
			it := Item{Repo: s.Name, FullRepo: s.Repo, Kind: "PR", Number: pr.Number, Title: pr.Title, URL: pr.URL, Req: github.ReqIDFromLabels(pr.Labels), Draft: pr.Draft, Head: pr.Head, Since: pr.CreatedAt}
			switch {
			case has(pr.Labels, github.LabelNeedHuman):
				rep.NeedsHuman = append(rep.NeedsHuman, it)
			case has(pr.Labels, "gate-passed"):
				rep.AwaitingMerge = append(rep.AwaitingMerge, it)
			default:
				rep.InProgress = append(rep.InProgress, it)
			}
		}
	}
	return rep, nil
}

func writeItems(b *strings.Builder, title string, items []Item, hint string) {
	fmt.Fprintf(b, "### %s (%d)\n", title, len(items))
	if len(items) == 0 {
		b.WriteString("없음\n\n")
		return
	}
	fmt.Fprintf(b, "%s\n\n", hint)
	for _, it := range items {
		req := ""
		if it.Req != "" && it.Req != "_upstream" {
			req = fmt.Sprintf(" `%s`", it.Req)
		} else if it.Req == "_upstream" {
			req = " `기획서 반영`"
		}
		link := fmt.Sprintf("#%d", it.Number)
		if it.URL != "" {
			link = fmt.Sprintf("[#%d](%s)", it.Number, it.URL)
		}
		fmt.Fprintf(b, "- [%s %s] %s%s %s\n", it.Repo, it.Kind, link, req, it.Title)
	}
	b.WriteString("\n")
}

// Markdown은 사람이 읽는 현황이다. 가장 먼저 '사람을 기다리는 것'을 보여 준다.
func (r *Report) Markdown() string {
	var b strings.Builder
	b.WriteString("## 파이프라인 현황\n\n")
	if n := r.WaitingOnHuman(); n > 0 {
		fmt.Fprintf(&b, "**사람을 기다리는 것 %d건** — 아래를 처리하면 다음 실행에서 이어집니다.\n\n", n)
	} else {
		b.WriteString("**사람을 기다리는 것 없음.**\n\n")
	}
	writeItems(&b, "답변이 필요한 질문", r.NeedsAnswer, "코멘트로 답하고 이슈를 닫으면 다음 실행에서 작업이 재개됩니다.")
	writeItems(&b, "병합(승인) 대기", r.AwaitingMerge, "리뷰와 결정론 게이트를 통과했습니다. 병합하면 다음 단계로 넘어갑니다.")
	writeItems(&b, "사람 확인 필요", r.NeedsHuman, "자동 재작업이 반복돼도 진전이 없어 멈췄습니다. 원인을 확인하고 `need-human` 라벨을 떼면 재개됩니다.")
	writeItems(&b, "AI가 진행 중", r.InProgress, "사람이 할 일은 없습니다.")

	b.WriteString("### 요구사항\n")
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
		b.WriteString("| ID | 상태 | 제목 | 선행 |\n|---|---|---|---|\n")
		for _, q := range r.Requirements {
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", q.ID, q.Status, q.Title, strings.Join(q.DependsOn, ", "))
		}
	}
	return b.String()
}

// LoadCatalog는 가장 최신 카탈로그를 읽는다. 원격 base 브랜치(origin/<base>)의 것을 우선하고,
// 원격에서 읽을 수 없으면 작업 트리의 파일로 되돌아간다.
//
// 로컬 클론은 마지막 병합(예: verify의 승격 PR)을 아직 받지 못했을 수 있다. 한 순환의 마지막 단계에서
// 현황을 만들면 같은 순환에서 병합된 변경이 빠져 요구사항 상태가 한 틱씩 늦어진다.
// 읽기 전용이라 작업 트리·브랜치는 건드리지 않는다.
func LoadCatalog(ctx context.Context, r execx.Runner, root, base string) (*core.Catalog, error) {
	if _, err := execx.Ok(r.Run(ctx, execx.Cmd{Dir: root, Name: "git", Args: []string{"fetch", "--quiet", "origin", base}})); err == nil {
		res, err := execx.Ok(r.Run(ctx, execx.Cmd{Dir: root, Name: "git", Args: []string{"show", "origin/" + base + ":catalog.json"}}))
		if err == nil {
			if c, perr := core.Parse([]byte(res.Stdout)); perr == nil {
				return c, nil
			}
		}
	}
	return core.Load(filepath.Join(root, "catalog.json"))
}
