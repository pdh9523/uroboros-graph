// Package cycle는 한 번의 실행 안에서 노드를 여러 패스 반복한다(연속 패스).
//
// 노드 하나는 한 번에 한 걸음만 간다: AI가 PR을 만들면 그 PR의 리뷰는 다음 실행에서 이뤄진다. 그런데 AI가 PR을 만든 직후에는
// 사람이 한 일이 없어 다음 실행을 깨울 이벤트가 없다(예약 실행은 몇 시간씩 건너뛸 수 있다). 그래서 한 패스에서 **외부 상태가
// 바뀌었으면**(카탈로그, PR, 이슈) 같은 실행 안에서 한 패스를 더 돈다. 상한(기본 4)에 닿거나 패스가 아무것도 바꾸지 못하면 멈춘다.
// 사람의 결정을 기다리는 단계는 상태가 바뀌지 않으므로 자연스럽게 멈춘다.
package cycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

// Canonical은 노드의 실행 순서다. 앞 노드의 산출물(PR 병합 등)은 사람이 결정한 뒤 이어지므로 한 패스 안에서는 이 순서로 충분하다.
var Canonical = []string{"upstream", "spec-drive", "dev", "verify", "audit"}

// ParseNodes는 쉼표로 구분한 노드 이름을 검사해 **정해진 실행 순서**로 돌려준다(입력 순서와 중복은 무시한다).
func ParseNodes(csv string) ([]string, error) {
	want := map[string]bool{}
	for _, raw := range strings.Split(csv, ",") {
		n := strings.TrimSpace(raw)
		if n == "" {
			continue
		}
		known := false
		for _, c := range Canonical {
			known = known || c == n
		}
		if !known {
			return nil, fmt.Errorf("알 수 없는 노드 %q (가능: %s)", n, strings.Join(Canonical, ", "))
		}
		want[n] = true
	}
	var out []string
	for _, c := range Canonical {
		if want[c] {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("실행할 노드가 없다")
	}
	return out, nil
}

// Node는 순환의 노드 하나다.
type Node struct {
	Name string
	Run  func(ctx context.Context) error
}

// Fingerprint는 외부 상태(카탈로그, 열린·닫힌 PR과 이슈)의 지문이다. 두 지문이 같으면 한 패스가 아무것도 바꾸지 못한 것이다.
type Fingerprint func(ctx context.Context) (string, error)

// Options는 반복 방식이다.
type Options struct {
	// MaxPasses는 최대 패스 수다(1이면 한 번만 돌고 지문을 계산하지 않는다).
	MaxPasses int
	// Out은 패스와 노드의 구분선을 쓰는 곳이다(nil이면 쓰지 않는다).
	Out io.Writer
}

// Result는 반복 결과다.
type Result struct {
	Passes int
	// Stopped는 멈춘 이유다: "max-passes"(상한), "no-progress"(진행 없음), "single"(한 패스만 요청),
	// "unknown"(지문을 계산하지 못해 진행 여부를 판단할 수 없음), "canceled".
	Stopped string
}

func (o Options) printf(format string, a ...any) {
	if o.Out != nil {
		fmt.Fprintf(o.Out, format, a...)
	}
}

// Run은 노드를 순서대로 돌리는 패스를 반복한다.
//
//   - 한 노드가 실패해도 나머지 노드는 계속 돈다(독립 실행).
//   - 오류는 노드마다 **마지막으로 돈 패스의 결과**만 남는다. 앞 패스의 일시적 오류가 다음 패스에서 해소되면 실패가 아니다.
//   - 진행 여부는 패스 전후의 지문으로 판단한다. 지문을 계산하지 못하면 안전하게 지금까지의 패스로 멈춘다(무한 반복 방지).
func Run(ctx context.Context, nodes []Node, fp Fingerprint, opt Options) (Result, error) {
	max := opt.MaxPasses
	if max < 1 {
		max = 1
	}
	var res Result
	var before string
	canJudge := max > 1
	if canJudge {
		var err error
		if before, err = fp(ctx); err != nil {
			opt.printf("진행 여부를 판단할 수 없어 한 패스만 돈다: %v\n", err)
			canJudge = false // 진행 여부를 모르면 한 패스만 돈다(아래에서 패스 뒤에 멈춘다)
		}
	}

	last := map[string]error{}
	for pass := 1; pass <= max; pass++ {
		opt.printf("=== 순환 %d회차 ===\n", pass)
		for _, n := range nodes {
			opt.printf("--- %s\n", n.Name)
			last[n.Name] = n.Run(ctx)
		}
		res.Passes = pass
		if ctx.Err() != nil {
			res.Stopped = "canceled"
			break
		}
		if !canJudge {
			res.Stopped = "single"
			if opt.MaxPasses > 1 {
				res.Stopped = "unknown"
			}
			break
		}
		after, err := fp(ctx)
		if err != nil {
			opt.printf("진행 여부를 판단할 수 없어 멈춘다: %v\n", err)
			res.Stopped = "unknown"
			break
		}
		progressed := after != before
		before = after
		if !progressed {
			res.Stopped = "no-progress"
			break
		}
		if pass == max {
			res.Stopped = "max-passes"
			break
		}
		opt.printf("진행이 있었다 — 한 패스 더\n")
	}
	if res.Stopped == "" {
		res.Stopped = "single"
	}
	opt.printf("=== 순환 종료: %d회 실행, 이유 %s ===\n", res.Passes, res.Stopped)

	var errs []error
	for _, n := range nodes { // 노드 순서대로(결과가 실행마다 달라지지 않게)
		if err := last[n.Name]; err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", n.Name, err))
		}
	}
	if ctx.Err() != nil {
		errs = append(errs, ctx.Err())
	}
	return res, errors.Join(errs...)
}

// Source는 한 저장소의 이슈·PR 조회다(github.Client가 구현).
type Source interface {
	ListIssues(ctx context.Context, state string, labels ...string) ([]github.Issue, error)
	ListPRs(ctx context.Context, state string) ([]github.PR, error)
}

// Repo는 지문에 넣을 저장소 하나다. Name은 저장소를 구별하는 이름이다(같은 번호가 저장소마다 있다).
type Repo struct {
	Name string
	Src  Source
}

// WorldFingerprint는 카탈로그와 각 저장소의 이슈·PR에서 지문을 만든다.
//
// 지문에 넣는 것은 노드가 일하면 바뀌는 것이다: 카탈로그 전체(상태 전이), 모든 이슈의 번호·상태·라벨, 모든 PR의 번호·상태·
// 초안 여부·head 커밋·라벨. AI가 PR을 만들거나 커밋을 올리고(커밋 해시), 리뷰가 라벨을 바꾸고(gate-passed 등), PR이 병합되고
// (상태), 질문 이슈가 생기는 것이 모두 반영된다. 제목·본문·코멘트는 넣지 않는다(감사 마커처럼 진행이 아닌 기록이 지문을 흔들지 않게).
func WorldFingerprint(ctx context.Context, catalog func(ctx context.Context) (*core.Catalog, error), repos ...Repo) (string, error) {
	var lines []string
	cat, err := catalog(ctx)
	if err != nil {
		return "", fmt.Errorf("카탈로그: %w", err)
	}
	b, err := cat.Marshal()
	if err != nil {
		return "", err
	}
	lines = append(lines, "catalog "+string(b))
	for _, r := range repos {
		issues, err := r.Src.ListIssues(ctx, "all")
		if err != nil {
			return "", fmt.Errorf("%s 이슈: %w", r.Name, err)
		}
		for _, is := range issues {
			lines = append(lines, fmt.Sprintf("issue %s #%d %s [%s]", r.Name, is.Number, strings.ToLower(is.State), sortedLabels(is.Labels)))
		}
		prs, err := r.Src.ListPRs(ctx, "all")
		if err != nil {
			return "", fmt.Errorf("%s PR: %w", r.Name, err)
		}
		for _, pr := range prs {
			lines = append(lines, fmt.Sprintf("pr %s #%d %s draft=%v %s [%s]", r.Name, pr.Number, strings.ToLower(pr.State), pr.Draft, pr.SHA, sortedLabels(pr.Labels)))
		}
	}
	sort.Strings(lines[1:]) // 조회 순서가 지문을 흔들지 않게
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:]), nil
}

func sortedLabels(ls []string) string {
	c := append([]string(nil), ls...)
	sort.Strings(c)
	return strings.Join(c, ",")
}
