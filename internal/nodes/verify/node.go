// Package verify는 노드 ④: 구현이 병합되고 배포된 요구사항을 스펙의 E2E로 검증한다.
//
// 거의 결정론적이다. 대상 선별, 배포 리비전 비교, E2E 실행, 승격은 코드가 하고 AI는 실패 원인 분석에만 쓴다.
//   - 통과: 스펙 저장소에 승격 PR(confirmed → verified)을 만들어 자동 병합하고, FE 저장소에 API 통합 요청 이슈를 발행한다.
//   - 실패: 현상과 원인을 분석해 개발 저장소에 버그 티켓을 발행한다. dev 노드가 버그를 우선 착수한다.
//   - E2E를 실행하지 못한 경우(환경·컴파일 문제)는 제품 버그의 증거가 아니므로 티켓 없이 오류로 보고한다.
package verify

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/ai"
	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
	"github.com/pdh9523/uroboros-graph/internal/nodes/dev"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

const LabelAPIReady = "api-ready" // FE 저장소: 검증을 마쳐 통합 가능한 API

// Deployment는 검증을 위해 띄운(또는 이미 떠 있는) 환경이다.
type Deployment struct {
	Revision string
	// Env는 E2E에 넘길 환경변수다(BASE_URL 포함). 스펙의 E2E와 서버를 잇는 프로젝트별 연결이다.
	Env  map[string]string
	Stop func()
}

// RevisionError는 배포 어댑터가 '이 리비전 자체'가 빌드되지 않거나 기동 직후 종료한다고 판단한 오류다.
// 포트·디스크·네트워크 같은 인프라 문제와 달리 이것은 제품 결함이다. 이런 리비전을 그대로 두면
// 매 사이클 같은 오류만 반복되고 아무도 고치지 않으므로, 버그 티켓으로 발행해 dev 노드가 고치게 한다.
type RevisionError struct {
	Phase  string // "빌드" 또는 "기동"
	Output string // 컴파일러 출력 또는 서버 로그
}

func (e *RevisionError) Error() string {
	return fmt.Sprintf("리비전 %s 실패: %s", e.Phase, tail(e.Output, 600))
}

// Deployer는 프로젝트별 배포 어댑터다.
type Deployer interface {
	// Deployed는 지금 '배포된' 개발 저장소 리비전이다. 구현 병합 커밋이 이 리비전에 포함돼야 검증한다.
	Deployed(ctx context.Context) (string, error)
	// Deploy는 해당 리비전의 검증 환경을 준비한다. 이미 운영 중인 환경이면 접속 정보만 돌려줘도 된다.
	Deploy(ctx context.Context, rev string) (Deployment, error)
}

type E2EResult struct {
	Passed bool
	Output string
	// Failed는 실패한 테스트 이름이다. 비어 있는데 Passed도 아니면 테스트를 실행하지 못한 것(컴파일·환경 문제)이다.
	Failed []string
}

// E2ERunner는 스펙의 E2E 테스트를 실행한다.
type E2ERunner interface {
	Run(ctx context.Context, e2eDir string, env map[string]string) (E2EResult, error)
}

// Ancestry는 개발 저장소에서 커밋의 선후 관계를 묻는다.
type Ancestry interface {
	IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error)
}

type DevHub interface {
	ListIssues(ctx context.Context, state string, labels ...string) ([]github.Issue, error)
	ListPRs(ctx context.Context, state string) ([]github.PR, error)
	CreateIssue(ctx context.Context, title, body string, labels ...string) (string, error)
	EnsureLabel(ctx context.Context, name, description string) error
}

type SpecHub interface {
	ListPRs(ctx context.Context, state string) ([]github.PR, error)
	MarkReady(ctx context.Context, number int) error
	MergePR(ctx context.Context, number int) error
}

// FEHub는 프런트엔드 저장소다. 설정하지 않으면(nil) 통합 요청 이슈를 만들지 않는다.
type FEHub interface {
	ListIssues(ctx context.Context, state string, labels ...string) ([]github.Issue, error)
	CreateIssue(ctx context.Context, title, body string, labels ...string) (string, error)
	EnsureLabel(ctx context.Context, name, description string) error
}

type Config struct {
	SpecRoot string
	SpecRepo string
	// Base는 스펙 저장소의 병합 대상 브랜치.
	Base string
	// AnalysisMaxTurns는 실패 분석 세션의 턴 한도다.
	AnalysisMaxTurns int
	SessionTimeout   time.Duration
	Model            string
	PluginDirs       []string
	Now              func() time.Time // 증거 시각(테스트용, 기본 time.Now)
	// E2ERetries는 E2E가 실패했을 때 같은 리비전을 새 배포 환경에서 다시 돌리는 최대 횟수다(0이면 재시도하지 않는다).
	E2ERetries int
}

func (c Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c Config) withDefaults() Config {
	if c.Base == "" {
		c.Base = "main"
	}
	if c.AnalysisMaxTurns == 0 {
		c.AnalysisMaxTurns = 30
	}
	if c.SessionTimeout == 0 {
		c.SessionTimeout = 20 * time.Minute
	}
	return c
}

type Node struct {
	Cfg    Config
	Dev    DevHub
	Spec   SpecHub
	FE     FEHub // nil 가능
	Deploy Deployer
	E2E    E2ERunner
	Git    Ancestry
	AI     specdrive.Sessions

	DevWS     specdrive.Workspaces // 개발 저장소 워크트리(실패 분석용)
	SpecWS    specdrive.Workspaces // 스펙 저장소 워크트리(승격 PR용)
	SpecDraft specdrive.Syncer     // 스펙 저장소 draft PR 동기화
}

type Report = specdrive.Report

func add(rep *Report, format string, a ...any) {
	rep.Actions = append(rep.Actions, fmt.Sprintf(format, a...))
}

// candidate는 검증할 요구사항과 근거다.
type candidate struct {
	Req      core.Requirement
	Hash     string // 구현된 계약 버전(버그 티켓 마커에 쓴다)
	Hashes   dev.Hashes
	MergeSHA string // 구현 PR의 병합 커밋
	Ticket   int
}

// Run은 한 사이클을 수행한다. 요구사항 하나의 실패가 다른 요구사항을 막지 않으며 실패는 모아서 돌려준다.
func (n *Node) Run(ctx context.Context) (*Report, error) {
	cfg := n.Cfg.withDefaults()
	n.Cfg = cfg
	rep := &Report{}

	cat, err := core.Load(filepath.Join(cfg.SpecRoot, specdrive.CatalogFile))
	if err != nil {
		return rep, fmt.Errorf("카탈로그 로드: %w", err)
	}
	tickets, err := n.Dev.ListIssues(ctx, "all", dev.LabelTicket)
	if err != nil {
		return rep, err
	}
	merged, err := n.Dev.ListPRs(ctx, "merged")
	if err != nil {
		return rep, err
	}
	deployed, err := n.Deploy.Deployed(ctx)
	if err != nil {
		return rep, fmt.Errorf("배포 리비전 조회: %w", err)
	}

	reqs := append([]core.Requirement(nil), cat.Requirements...)
	sort.Slice(reqs, func(i, j int) bool {
		if reqs[i].Priority != reqs[j].Priority {
			return reqs[i].Priority < reqs[j].Priority
		}
		return reqs[i].ID < reqs[j].ID
	})

	var errs []error
	for _, r := range reqs {
		if r.Status != core.Confirmed {
			continue
		}
		c, why, err := n.candidate(ctx, r, tickets, merged, deployed)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.ID, err))
			continue
		}
		if c == nil {
			add(rep, "%s: %s", r.ID, why)
			continue
		}
		if err := n.verify(ctx, *c, deployed, rep); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.ID, err))
		}
	}
	return rep, errors.Join(errs...)
}

// candidate는 요구사항이 지금 검증 대상인지 판단한다. 아니면 이유를 돌려준다.
//
// 검증 대상 = 최근 티켓이 닫혔고(구현 또는 버그 수정이 병합됨), 그 티켓이 현재 스펙을 기준으로 만들어졌고,
// 병합 커밋이 배포 리비전에 포함된 요구사항이다. 열린 티켓(특히 버그)이 있으면 수정이 끝나기 전에 다시 검증하지 않는다.
func (n *Node) candidate(ctx context.Context, r core.Requirement, tickets []github.Issue, merged []github.PR, deployed string) (*candidate, string, error) {
	latest := dev.LatestTicket(tickets, r.ID, false)
	switch {
	case latest == nil:
		return nil, "구현 티켓 없음 — dev 노드 대기", nil
	case strings.EqualFold(latest.State, "open"):
		return nil, fmt.Sprintf("티켓 #%d 진행 중(구현 또는 버그 수정) — 대기", latest.Number), nil
	}
	hs, err := dev.ComputeHashes(n.Cfg.SpecRoot, r.ID)
	if err != nil {
		return nil, "", err
	}
	if h, _ := dev.TicketSpecHash(latest.Body); !hs.TicketCurrent(h) {
		return nil, "계약이 바뀌어 재구현 대기 — 검증하지 않음", nil
	}
	var pr *github.PR
	for i := range merged {
		if merged[i].Head == dev.Branch(r.ID) && merged[i].MergeSHA != "" && (pr == nil || merged[i].Number > pr.Number) {
			pr = &merged[i]
		}
	}
	if pr == nil {
		return nil, "병합된 구현 PR의 병합 커밋을 찾지 못함", nil
	}
	ok, err := n.Git.IsAncestor(ctx, pr.MergeSHA, deployed)
	if err != nil {
		return nil, "", fmt.Errorf("배포 리비전 비교: %w", err)
	}
	if !ok {
		return nil, fmt.Sprintf("배포 대기(구현 커밋 %s 이 배포 리비전 %s 에 없음)", short(pr.MergeSHA), short(deployed)), nil
	}
	return &candidate{Req: r, Hash: hs.Contract, Hashes: hs, MergeSHA: pr.MergeSHA, Ticket: latest.Number}, "", nil
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// runE2E는 새 배포 환경을 준비해 E2E를 한 번 실행한다(끝나면 환경을 정리한다). 재시도도 이 함수를 쓰므로
// 매번 새 환경이다 — 앞 시도가 남긴 상태(잠긴 계정, 소진된 시드)가 재시도 결과를 오염시키지 않는다.
// 리비전이 빌드·기동되지 않으면 *RevisionError 를 그대로 돌려준다.
func (n *Node) runE2E(ctx context.Context, rev, e2eDir string) (E2EResult, error) {
	dep, err := n.Deploy.Deploy(ctx, rev)
	var rerr *RevisionError
	if errors.As(err, &rerr) {
		return E2EResult{}, err
	}
	if err != nil {
		return E2EResult{}, fmt.Errorf("배포 환경 준비 실패(제품 버그 아님): %w", err)
	}
	if dep.Stop != nil {
		defer dep.Stop()
	}
	res, err := n.E2E.Run(ctx, e2eDir, dep.Env)
	if err != nil {
		return E2EResult{}, fmt.Errorf("E2E 실행 실패(제품 버그 아님): %w", err)
	}
	return res, nil
}

// verify는 배포된 리비전에 대해 E2E를 돌려 통과·실패를 처리한다.
// 실패하면 같은 리비전을 새 배포 환경에서 Config.E2ERetries 번까지 다시 돌린다. 재시도에서 통과하면 간헐 실패로 기록하고
// 통과로 본다(버그 티켓 없음). 계속 실패할 때만 버그다.
func (n *Node) verify(ctx context.Context, c candidate, deployed string, rep *Report) error {
	e2eDir := filepath.Join(n.Cfg.SpecRoot, "specs", c.Req.ID, "e2e")
	out, err := RetryFlaky(ctx, n.Cfg.E2ERetries, func(ctx context.Context, _ int) (E2EResult, error) {
		return n.runE2E(ctx, deployed, e2eDir)
	})
	var rerr *RevisionError
	if errors.As(err, &rerr) {
		// 리비전 자체가 빌드·기동되지 않는다. E2E는 돌릴 수 없지만 제품 결함이므로 버그 티켓을 발행한다(재시도하지 않는다).
		add(rep, "%s: 리비전 %s 이 %s되지 않음 — 버그로 처리", c.Req.ID, short(deployed), rerr.Phase)
		return n.fail(ctx, c, deployed, Outcome{Attempts: 1, Result: E2EResult{Passed: false, Failed: []string{"리비전 " + rerr.Phase}, Output: rerr.Output}}, rep)
	}
	if err != nil {
		return err
	}
	res := out.Result
	if !res.Passed && len(res.Failed) == 0 {
		// 실패한 테스트가 하나도 없는데 통과도 아니면 테스트를 돌리지 못한 것이다. 구현 결함의 증거가 아니다.
		return fmt.Errorf("E2E를 실행하지 못했다(컴파일·환경 문제 추정, 버그 티켓 없음):\n%s", tail(res.Output, 1500))
	}
	if out.RetryErr != nil {
		add(rep, "%s: %v — 처음의 실패를 그대로 처리", c.Req.ID, out.RetryErr)
	}
	if res.Passed {
		if len(out.Flaky) > 0 {
			add(rep, "%s: E2E 간헐 실패 후 통과(%s, %d회 시도, 리비전 %s) — 통과로 처리하고 기록", c.Req.ID, strings.Join(out.Flaky, ", "), out.Attempts, short(deployed))
		} else {
			add(rep, "%s: E2E 통과(리비전 %s)", c.Req.ID, short(deployed))
		}
		return n.pass(ctx, c, deployed, out.Flaky, rep)
	}
	add(rep, "%s: E2E 실패 %d건(리비전 %s, %d회 시도)", c.Req.ID, len(res.Failed), short(deployed), out.Attempts)
	return n.fail(ctx, c, deployed, out, rep)
}

// pass는 FE 통합 요청을 확보한 뒤 승격 PR을 자동 병합한다.
// FE 이슈를 먼저 만드는 이유: 승격이 병합되면 이 요구사항은 더 이상 검증 대상이 아니라 재시도할 수 없다.
// FE 이슈 발행은 멱등이라 승격이 실패해 재시도돼도 중복되지 않는다.
func (n *Node) pass(ctx context.Context, c candidate, rev string, flaky []string, rep *Report) error {
	if n.FE != nil {
		created, err := n.ensureFEIssue(ctx, c, rev)
		if err != nil {
			return fmt.Errorf("FE 통합 요청 이슈: %w", err)
		}
		if created {
			add(rep, "%s: FE 저장소에 API 통합 요청 이슈 발행", c.Req.ID)
		}
	}
	num, err := n.promote(ctx, c, rev, flaky)
	if err != nil {
		return fmt.Errorf("승격: %w", err)
	}
	add(rep, "%s: 승격 PR #%d 자동 병합 → verified", c.Req.ID, num)
	return nil
}

func (n *Node) ensureFEIssue(ctx context.Context, c candidate, rev string) (bool, error) {
	existing, err := n.FE.ListIssues(ctx, "all", LabelAPIReady)
	if err != nil {
		return false, err
	}
	for _, is := range existing {
		if github.ReqIDFromLabels(is.Labels) == c.Req.ID {
			return false, nil
		}
	}
	if err := n.FE.EnsureLabel(ctx, LabelAPIReady, "검증을 마쳐 통합 가능한 API"); err != nil {
		return false, err
	}
	if err := n.FE.EnsureLabel(ctx, github.ReqLabel(c.Req.ID), "요구사항 "+c.Req.ID); err != nil {
		return false, err
	}
	body := fmt.Sprintf("요구사항 `%s` (%s)의 API가 E2E 검증을 통과해 통합할 수 있습니다.\n\n"+
		"- 계약: https://github.com/%s/blob/%s/specs/%s/contract.md\n"+
		"- 인수 조건: https://github.com/%s/blob/%s/specs/%s/acceptance.md\n"+
		"- 검증한 개발 저장소 리비전: `%s`\n",
		c.Req.ID, c.Req.Title, n.Cfg.SpecRepo, n.Cfg.Base, c.Req.ID, n.Cfg.SpecRepo, n.Cfg.Base, c.Req.ID, rev)
	_, err = n.FE.CreateIssue(ctx, fmt.Sprintf("[API] %s %s — 통합 가능", c.Req.ID, c.Req.Title), body, LabelAPIReady, github.ReqLabel(c.Req.ID))
	return err == nil, err
}

// promote는 스펙 저장소에 승격 PR(confirmed → verified)을 만들어 사람 승인 없이 병합한다.
// 이전 시도에서 병합에 실패해 PR이 남아 있으면 그것을 재사용한다.
func (n *Node) promote(ctx context.Context, c candidate, rev string, flaky []string) (int, error) {
	branch := "verify/" + c.Req.ID
	prs, err := n.Spec.ListPRs(ctx, "open")
	if err != nil {
		return 0, err
	}
	num := 0
	for _, pr := range prs {
		if pr.Head == branch {
			num = pr.Number
		}
	}
	if num == 0 {
		dir, _, cleanup, err := n.SpecWS.Checkout(ctx, branch)
		if err != nil {
			return 0, err
		}
		defer cleanup()
		path := filepath.Join(dir, specdrive.CatalogFile)
		cat, err := core.Load(path)
		if err != nil {
			return 0, err
		}
		// 자동 승인 가능한 엣지(verify: confirmed → verified)만 허용된다. 다른 전이는 게이트가 거부한다.
		ev := core.Evidence{Rev: rev, ContractHash: c.Hashes.Contract, E2EHash: c.Hashes.E2E, At: n.Cfg.now().UTC().Format(time.RFC3339), Flaky: strings.Join(flaky, ", ")}
		if err := cat.Verify(c.Req.ID, ev, core.Verify, core.Auto); err != nil {
			return 0, err
		}
		if err := cat.Save(path); err != nil {
			return 0, err
		}
		url, err := n.SpecDraft.Sync(ctx, ai.DraftSpec{
			Dir: dir, Branch: branch, Base: n.Cfg.Base,
			Title:         fmt.Sprintf("[verify] %s 검증 완료", c.Req.ID),
			CommitMessage: fmt.Sprintf("chore: %s 검증 완료 → verified (리비전 %s)", c.Req.ID, short(rev)),
			Body:          promotionBody(c.Req.ID, rev, flaky),
		})
		if err != nil {
			return 0, err
		}
		if num, err = github.NumberFromURL(url); err != nil {
			return 0, err
		}
	}
	if err := n.Spec.MarkReady(ctx, num); err != nil {
		return num, err
	}
	return num, n.Spec.MergePR(ctx, num)
}

// fail은 실패 원인을 분석해 개발 저장소에 버그 티켓을 발행한다.
// 분석 세션이 실패해도 실패 사실은 반드시 티켓으로 남긴다(원인 분석 없이).
func (n *Node) fail(ctx context.Context, c candidate, rev string, out Outcome, rep *Report) error {
	res := out.Result
	a, cost, aerr := n.analyze(ctx, c, rev, res)
	if aerr != nil {
		add(rep, "%s: 원인 분석 실패(%v) — 분석 없이 버그 티켓 발행", c.Req.ID, aerr)
	}
	title := fmt.Sprintf("[%s] 버그: %s", c.Req.ID, failureTitle(a, res.Failed))
	body := bugBody(c, rev, out, a, aerr, cost)

	for l, d := range map[string]string{dev.LabelTicket: "요구사항 구현 티켓", dev.LabelBug: "검증 실패로 발행된 버그 티켓", github.ReqLabel(c.Req.ID): "요구사항 " + c.Req.ID} {
		if err := n.Dev.EnsureLabel(ctx, l, d); err != nil {
			return err
		}
	}
	url, err := n.Dev.CreateIssue(ctx, title, body, dev.LabelTicket, dev.LabelBug, github.ReqLabel(c.Req.ID))
	if err != nil {
		return err
	}
	add(rep, "%s: 버그 티켓 발행 %s", c.Req.ID, url)
	return nil
}

func failureTitle(a Analysis, failed []string) string {
	if strings.TrimSpace(a.Title) != "" {
		return a.Title
	}
	if len(failed) == 1 {
		return failed[0] + " 실패"
	}
	return fmt.Sprintf("%s 외 %d건 실패", failed[0], len(failed)-1)
}

// analyze는 읽기 전용 세션으로 실패 원인을 분석한다. 실패하면 error를 돌려주며 호출부가 분석 없이 진행한다.
func (n *Node) analyze(ctx context.Context, c candidate, rev string, res E2EResult) (Analysis, float64, error) {
	dir, _, cleanup, err := n.DevWS.Checkout(ctx, "verify/"+c.Req.ID)
	if err != nil {
		return Analysis{}, 0, err
	}
	defer cleanup()
	if err := dev.Snapshot(n.Cfg.SpecRoot, dir, c.Req.ID); err != nil {
		return Analysis{}, 0, err
	}
	out, err := n.AI.Run(ctx, ai.Session{
		Dir: dir, Prompt: AnalysisPrompt(c.Req, rev, res.Failed, res.Output), MaxTurns: n.Cfg.AnalysisMaxTurns,
		Timeout: n.Cfg.SessionTimeout, Model: n.Cfg.Model, PluginDirs: n.Cfg.PluginDirs,
		AllowedTools: []string{"Read", "Grep", "Glob", "Bash(git log:*)", "Bash(git diff:*)", "Bash(git show:*)"},
	})
	if err != nil {
		return Analysis{}, 0, err
	}
	if out.Outcome != ai.Completed {
		return Analysis{}, out.CostUSD, fmt.Errorf("분석 세션이 완료되지 않음: %s", out.Outcome)
	}
	a, err := ParseAnalysis(out.Output)
	return a, out.CostUSD, err
}

func bugBody(c candidate, rev string, out Outcome, a Analysis, aerr error, cost float64) string {
	res := out.Result
	var b strings.Builder
	fmt.Fprintf(&b, "요구사항 `%s` — %s\n\n", c.Req.ID, c.Req.Title)
	fmt.Fprintf(&b, "## 현상\nE2E 검증에서 실패했습니다.\n- 검증한 리비전: `%s` (구현 병합 커밋 `%s`, 이전 티켓 #%d)\n- 실패한 테스트:\n", rev, short(c.MergeSHA), c.Ticket)
	for _, f := range res.Failed {
		fmt.Fprintf(&b, "  - `%s`\n", f)
	}
	if a.Phenomenon != "" {
		fmt.Fprintf(&b, "\n%s\n", a.Phenomenon)
	}
	b.WriteString(RetrySection(out))
	b.WriteString("\n<details><summary>E2E 출력(끝부분)</summary>\n\n```\n" + tail(res.Output, 4000) + "\n```\n</details>\n")
	b.WriteString("\n## 원인 분석 (AI 추정)\n")
	switch {
	case aerr != nil:
		fmt.Fprintf(&b, "분석 세션이 실패해 원인 분석 없이 발행합니다: %v\n", aerr)
	case a.Cause == "":
		b.WriteString("(분석 결과 없음)\n")
	default:
		fmt.Fprintf(&b, "%s\n", a.Cause)
		for _, f := range a.Files {
			fmt.Fprintf(&b, "- 의심: `%s`\n", f)
		}
		fmt.Fprintf(&b, "\n분석 세션 비용: $%.2f\n", cost)
	}
	fmt.Fprintf(&b, "\n## 수정 기준\n스펙(`specs/%s/`)의 계약·인수 조건이 기준입니다. 위 테스트가 통과하도록 구현을 고칩니다.\n\n%s\n<!-- uroboros:verify rev=%s -->",
		c.Req.ID, dev.TicketMarker(c.Hash), rev)
	return b.String()
}

func promotionBody(id, rev string, flaky []string) string {
	body := fmt.Sprintf("요구사항 `%s`가 배포 리비전 `%s`에서 E2E를 통과해 `verified`로 승격합니다(자동 병합).", id, rev)
	if len(flaky) > 0 {
		body += fmt.Sprintf("\n\n⚠️ **간헐 실패:** 다음 테스트가 먼저 실패했다가 같은 리비전의 재시도(새 배포 환경)에서 통과했습니다: %s. 증거 원장(`evidence.flaky`)에 기록했습니다. 테스트가 시간·경합·외부 상태에 기대는지 확인하세요.", strings.Join(flaky, ", "))
	}
	return body
}

// RetrySection은 재시도 결과를 버그 티켓에 알린다. 같은 리비전에서 새 배포 환경으로 다시 돌려도 계속 실패했다는 것은
// 간헐 실패가 아니라 결정적 실패일 가능성이 높다는 근거다. 재시도를 하지 못했으면 그 사실도 남긴다.
func RetrySection(o Outcome) string {
	if o.Attempts <= 1 && o.RetryErr == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## 재시도\n")
	if o.Attempts > 1 {
		fmt.Fprintf(&b, "같은 리비전을 새 배포 환경에서 총 %d회 실행했고 모두 실패했습니다.\n", o.Attempts)
		for i, h := range o.History {
			fmt.Fprintf(&b, "- %d회차 실패: %s\n", i+1, strings.Join(h, ", "))
		}
		if o.StableFailure() {
			b.WriteString("매번 같은 테스트가 실패하므로 간헐 실패가 아니라 결정적 실패일 가능성이 높습니다.\n")
		} else {
			b.WriteString("시도마다 실패한 테스트가 달라 간헐적인 요소가 섞여 있을 수 있습니다. 그래도 통과한 시도가 없어 버그로 발행합니다.\n")
		}
	}
	if o.RetryErr != nil {
		fmt.Fprintf(&b, "재시도를 끝까지 하지 못했습니다: %v\n", o.RetryErr)
	}
	return b.String()
}
