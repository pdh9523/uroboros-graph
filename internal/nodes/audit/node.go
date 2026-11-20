// Package audit는 노드 ⑤: 이미 verified가 된 요구사항이 지금도 맞는지 다시 확인한다.
//
// verify는 '구현 직후 한 번' 검증하므로 이후 다른 요구사항의 변경으로 생긴 회귀는 잡지 못한다. audit가 그 빈 곳을 메운다.
//   - 회귀 검사(결정론): 현재 배포 리비전에서 verified 요구사항의 E2E를 다시 돌린다. AI를 쓰지 않는다.
//   - 논리 감사(AI, 읽기 전용): E2E가 확인하지 않는 경로를 계약과 대조한다. 근거(경로:줄)와 재현 시나리오가 있고
//     코드가 근거를 실제로 확인한 결함만 조치한다. 실행당 건수와 재감사 간격을 제한해 비용을 통제한다.
//
// 조치:
//   - 구현 결함(회귀 포함): 개발 저장소에 버그 티켓을 발행하고 카탈로그를 verified → confirmed 로 되돌린다(자동 병합 PR).
//     스펙은 그대로이므로 사람 승인이 필요 없다. dev 노드가 버그를 우선 고치고 병합되면 verify가 다시 검증한다.
//   - 스펙 결함: 상태를 바꾸지 않고 스펙 저장소에 질문 이슈만 만든다. 계약을 바꾸는 것은 사람의 몫이다.
//
// 상태 저장소를 따로 두지 않는다. 감사한 리비전은 요구사항의 최근 티켓 코멘트에 마커로 남긴다.
package audit

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/ai"
	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
	"github.com/pdh9523/uroboros-graph/internal/nodes/dev"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
	"github.com/pdh9523/uroboros-graph/internal/nodes/verify"
)

const (
	LabelAudit = "audit" // 감사가 발행한 버그 티켓

	// 티켓 마커. ticketMarker는 감사가 만든 버그 티켓의 표시(강등 재시도 판단용)다.
	ticketMarkerPrefix = "<!-- uroboros:audit ticket"
)

type DevHub interface {
	ListIssues(ctx context.Context, state string, labels ...string) ([]github.Issue, error)
	CreateIssue(ctx context.Context, title, body string, labels ...string) (string, error)
	EnsureLabel(ctx context.Context, name, description string) error
	IssueComments(ctx context.Context, number int) ([]string, error)
	CommentIssue(ctx context.Context, number int, body string) error
}

type SpecHub interface {
	ListIssues(ctx context.Context, state string, labels ...string) ([]github.Issue, error)
	ListPRs(ctx context.Context, state string) ([]github.PR, error)
	MarkReady(ctx context.Context, number int) error
	MergePR(ctx context.Context, number int) error
	CreateIssue(ctx context.Context, title, body string, labels ...string) (string, error)
	EnsureLabel(ctx context.Context, name, description string) error
}

type Config struct {
	SpecRoot string
	SpecRepo string
	Base     string // 스펙 저장소의 병합 대상 브랜치
	// NoLogic이면 AI 논리 감사를 하지 않고 회귀 검사만 한다.
	NoLogic bool
	// MaxLogic는 한 사이클에서 논리 감사 세션을 돌리는 요구사항 수다(비용 상한).
	MaxLogic int
	// MaxDefects는 한 사이클에서 결함으로 조치(티켓+강등)하는 요구사항 수다. 리비전이 통째로 깨졌을 때 티켓이 쏟아지는 것을 막는다.
	MaxDefects int
	// MinLogicInterval은 같은 요구사항을 논리 감사하는 최소 간격이다(리비전이 바뀌어도 이 간격 안에는 다시 하지 않는다).
	MinLogicInterval time.Duration
	// MaxAuditBugs는 한 요구사항에 감사가 발행할 수 있는 버그 티켓 수다. 넘으면 자동 조치를 멈추고 사람에게 묻는다.
	// E2ERetries는 회귀 검사 E2E가 실패했을 때 같은 리비전을 새 배포 환경에서 다시 돌리는 최대 횟수다(0이면 재시도하지 않는다).
	E2ERetries     int
	MaxAuditBugs   int
	MaxTurns       int
	SessionTimeout time.Duration
	Model          string
	PluginDirs     []string
	Now            func() time.Time
}

func (c Config) withDefaults() Config {
	if c.Base == "" {
		c.Base = "main"
	}
	if c.MaxLogic == 0 {
		c.MaxLogic = 3
	}
	if c.MaxDefects == 0 {
		c.MaxDefects = 3
	}
	if c.MinLogicInterval == 0 {
		c.MinLogicInterval = 20 * time.Hour
	}
	if c.MaxAuditBugs == 0 {
		c.MaxAuditBugs = 3
	}
	if c.MaxTurns == 0 {
		c.MaxTurns = 40
	}
	if c.SessionTimeout == 0 {
		c.SessionTimeout = 20 * time.Minute
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return c
}

type Node struct {
	Cfg    Config
	Dev    DevHub
	Spec   SpecHub
	Deploy verify.Deployer
	E2E    verify.E2ERunner
	AI     specdrive.Sessions

	DevWS     specdrive.Workspaces // 감사 세션용 개발 저장소 워크트리
	SpecWS    specdrive.Workspaces // 강등 PR용 스펙 저장소 워크트리
	SpecDraft specdrive.Syncer
}

type Report = specdrive.Report

func add(rep *Report, format string, a ...any) {
	rep.Actions = append(rep.Actions, fmt.Sprintf(format, a...))
}

// ---- 마커 ----

var markerRe = regexp.MustCompile(`<!-- uroboros:audit (e2e|logic) rev=(\S+?)(?: at=(\d+))? -->`)

func e2eMarker(rev string) string { return fmt.Sprintf("<!-- uroboros:audit e2e rev=%s -->", rev) }
func logicMarker(rev string, at time.Time) string {
	return fmt.Sprintf("<!-- uroboros:audit logic rev=%s at=%d -->", rev, at.Unix())
}

type markState struct {
	rev string
	at  time.Time
}

// lastMarks는 코멘트에서 종류별로 가장 최근 마커를 읽는다.
func lastMarks(comments []string) (e2e, logic markState) {
	for _, c := range comments {
		for _, m := range markerRe.FindAllStringSubmatch(c, -1) {
			s := markState{rev: m[2]}
			if n, err := strconv.ParseInt(m[3], 10, 64); err == nil {
				s.at = time.Unix(n, 0)
			}
			if m[1] == "e2e" {
				e2e = s
			} else {
				logic = s
			}
		}
	}
	return
}

func auditTicketMarker(rev string) string {
	return fmt.Sprintf("%s rev=%s -->", ticketMarkerPrefix, rev)
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// run 상태: 사이클 안에서 공유한다.
type run struct {
	n        *Node
	rep      *Report
	head     string
	cat      *core.Catalog
	tickets  []github.Issue
	deploy   *verify.Deployment
	deployed bool
	rerr     *verify.RevisionError
	derr     error
	defects  int
	logics   int
}

// Run은 한 사이클을 수행한다. 요구사항 하나의 실패가 다른 요구사항을 막지 않으며 실패는 모아서 돌려준다.
func (n *Node) Run(ctx context.Context) (*Report, error) {
	n.Cfg = n.Cfg.withDefaults()
	rep := &Report{}
	cat, err := core.Load(filepath.Join(n.Cfg.SpecRoot, specdrive.CatalogFile))
	if err != nil {
		return rep, fmt.Errorf("카탈로그 로드: %w", err)
	}
	tickets, err := n.Dev.ListIssues(ctx, "all", dev.LabelTicket)
	if err != nil {
		return rep, err
	}
	head, err := n.Deploy.Deployed(ctx)
	if err != nil {
		return rep, fmt.Errorf("배포 리비전 조회: %w", err)
	}
	r := &run{n: n, rep: rep, head: head, cat: cat, tickets: tickets}
	defer func() {
		if r.deploy != nil && r.deploy.Stop != nil {
			r.deploy.Stop()
		}
	}()

	reqs := append([]core.Requirement(nil), cat.Requirements...)
	sort.Slice(reqs, func(i, j int) bool {
		if reqs[i].Priority != reqs[j].Priority {
			return reqs[i].Priority < reqs[j].Priority
		}
		return reqs[i].ID < reqs[j].ID
	})
	var errs []error
	for _, req := range reqs {
		if req.Status != core.Verified {
			continue
		}
		if err := r.audit(ctx, req); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", req.ID, err))
		}
	}
	return rep, errors.Join(errs...)
}

func (r *run) audit(ctx context.Context, req core.Requirement) error {
	n := r.n
	latest := dev.LatestTicket(r.tickets, req.ID, false)
	if latest == nil {
		add(r.rep, "%s: 구현 티켓이 없어 감사하지 않음", req.ID)
		return nil
	}
	if strings.EqualFold(latest.State, "open") {
		// 감사가 티켓은 만들었으나 강등 PR이 실패한 상태면 강등만 다시 시도한다(티켓을 또 만들지 않는다).
		if strings.Contains(latest.Body, ticketMarkerPrefix) {
			add(r.rep, "%s: 감사 티켓 #%d 가 열려 있는데 verified — 강등을 다시 시도", req.ID, latest.Number)
			num, err := n.demote(ctx, req.ID, r.head)
			if err != nil {
				return fmt.Errorf("강등: %w", err)
			}
			add(r.rep, "%s: 강등 PR #%d 자동 병합 → confirmed", req.ID, num)
		}
		return nil
	}
	// 감사 키 = 개발 리비전 + 동작 해시(계약·E2E). 코드가 바뀌었거나 계약·E2E가 바뀌었을 때 다시 감사한다(결정 기록만 바뀐 것은 제외).
	hs, err := dev.ComputeHashes(n.Cfg.SpecRoot, req.ID)
	if err != nil {
		return err
	}
	key := r.head + "@" + hs.Behavior()[:8]
	comments, err := n.Dev.IssueComments(ctx, latest.Number)
	if err != nil {
		return err
	}
	e2eMark, logicMark := lastMarks(comments)

	if e2eMark.rev != key {
		failed, err := r.regress(ctx, req, latest, key)
		if err != nil || failed {
			return err
		}
	}
	if n.Cfg.NoLogic || logicMark.rev == key {
		return nil
	}
	if r.logics >= n.Cfg.MaxLogic {
		add(r.rep, "%s: 이번 사이클의 논리 감사 한도(%d건) — 다음 사이클로", req.ID, n.Cfg.MaxLogic)
		return nil
	}
	if !logicMark.at.IsZero() && n.Cfg.Now().Sub(logicMark.at) < n.Cfg.MinLogicInterval {
		return nil // 리비전이 바뀌었어도 최근에 감사했다
	}
	r.logics++
	return r.logic(ctx, req, latest, key)
}

// deployment는 사이클당 한 번만 배포한다(요구사항마다 빌드·기동하지 않는다).
func (r *run) deployment(ctx context.Context) (*verify.Deployment, error) {
	if !r.deployed {
		r.deployed = true
		d, err := r.n.Deploy.Deploy(ctx, r.head)
		var rerr *verify.RevisionError
		switch {
		case errors.As(err, &rerr):
			r.rerr = rerr
		case err != nil:
			r.derr = fmt.Errorf("배포 환경 준비 실패(제품 결함 아님): %w", err)
		default:
			r.deploy = &d
		}
	}
	return r.deploy, r.derr
}

// regress는 verified 요구사항의 E2E를 현재 리비전에서 다시 돌린다. 결함이면 조치하고 failed=true를 돌려준다.
// 실패하면 같은 리비전을 **새 배포 환경**에서 Config.E2ERetries 번까지 다시 돌려 간헐 실패를 걸러 낸다. 재시도에서 통과하면
// 통과로 보고 기록만 남긴다(버그 티켓·강등 없음). 첫 시도는 사이클이 공유하는 배포를 쓰고 재시도는 새 배포를 쓴다.
func (r *run) regress(ctx context.Context, req core.Requirement, latest *github.Issue, key string) (failed bool, err error) {
	n := r.n
	d, err := r.deployment(ctx)
	if err != nil {
		return false, err
	}
	e2eDir := filepath.Join(n.Cfg.SpecRoot, "specs", req.ID, "e2e")
	var out verify.Outcome
	if r.rerr != nil {
		// 리비전이 빌드·기동되지 않는다: 결정적인 결함이므로 재시도하지 않는다.
		out = verify.Outcome{Attempts: 1, Result: verify.E2EResult{Failed: []string{"리비전 " + r.rerr.Phase}, Output: r.rerr.Output}}
	} else {
		out, err = verify.RetryFlaky(ctx, n.Cfg.E2ERetries, func(ctx context.Context, i int) (verify.E2EResult, error) {
			if i == 0 {
				return n.E2E.Run(ctx, e2eDir, d.Env)
			}
			dep, err := n.Deploy.Deploy(ctx, r.head) // 재시도는 새 환경에서(앞 시도가 남긴 상태가 결과를 오염시키지 않게)
			if err != nil {
				return verify.E2EResult{}, err
			}
			if dep.Stop != nil {
				defer dep.Stop()
			}
			return n.E2E.Run(ctx, e2eDir, dep.Env)
		})
		if err != nil {
			return false, fmt.Errorf("E2E 실행 실패(제품 결함 아님): %w", err)
		}
	}
	res := out.Result
	if !res.Passed && len(res.Failed) == 0 {
		return false, fmt.Errorf("E2E를 실행하지 못했다(컴파일·환경 문제 추정, 조치 없음):\n%s", tail(res.Output, 1500))
	}
	if out.RetryErr != nil {
		add(r.rep, "%s: %v — 처음의 실패를 그대로 처리", req.ID, out.RetryErr)
	}
	if res.Passed {
		note := ""
		if len(out.Flaky) > 0 {
			note = fmt.Sprintf(" — **간헐 실패 후 재시도 통과**(%s, %d회 시도). 통과로 보고 기록만 남깁니다. 테스트가 시간·경합·외부 상태에 기대는지 확인하세요", strings.Join(out.Flaky, ", "), out.Attempts)
			add(r.rep, "%s: 회귀 검사 간헐 실패 후 통과(%s, %d회 시도, 리비전 %s)", req.ID, strings.Join(out.Flaky, ", "), out.Attempts, short(r.head))
		} else {
			add(r.rep, "%s: 회귀 검사 통과(리비전 %s)", req.ID, short(r.head))
		}
		return false, n.Dev.CommentIssue(ctx, latest.Number, fmt.Sprintf("감사: 회귀 검사(E2E) 통과 — 리비전 `%s`%s\n\n%s", short(r.head), note, e2eMarker(key)))
	}
	add(r.rep, "%s: 회귀 검사 실패 %d건(리비전 %s, %d회 시도)", req.ID, len(res.Failed), short(r.head), out.Attempts)
	var b strings.Builder
	b.WriteString("검증을 통과했던 요구사항이 현재 리비전에서 **E2E에 실패**합니다(회귀).\n\n실패한 테스트:\n")
	for _, f := range res.Failed {
		fmt.Fprintf(&b, "- `%s`\n", f)
	}
	b.WriteString(verify.RetrySection(out))
	b.WriteString("\n<details><summary>E2E 출력(끝부분)</summary>\n\n```\n" + tail(res.Output, 4000) + "\n```\n</details>\n")
	title := fmt.Sprintf("회귀: %s 외 %d건 실패", res.Failed[0], len(res.Failed)-1)
	if len(res.Failed) == 1 {
		title = "회귀: " + res.Failed[0] + " 실패"
	}
	return true, r.defect(ctx, req, title, b.String())
}

// logic은 AI 논리 감사 세션을 돌리고 근거가 확인된 결함만 조치한다.
func (r *run) logic(ctx context.Context, req core.Requirement, latest *github.Issue, key string) error {
	n := r.n
	dir, _, cleanup, err := n.DevWS.Checkout(ctx, "audit/"+req.ID)
	if err != nil {
		return err
	}
	defer cleanup()
	if err := dev.Snapshot(n.Cfg.SpecRoot, dir, req.ID); err != nil {
		return err
	}
	out, err := n.AI.Run(ctx, ai.Session{
		Dir: dir, Prompt: AuditPrompt(req, r.head), MaxTurns: n.Cfg.MaxTurns, Timeout: n.Cfg.SessionTimeout,
		Model: n.Cfg.Model, PluginDirs: n.Cfg.PluginDirs,
		AllowedTools: []string{"Read", "Grep", "Glob", "Bash(git log:*)", "Bash(git diff:*)", "Bash(git show:*)"},
	})
	if err != nil {
		return err
	}
	// 세션을 돌렸으면 결과와 상관없이 이 리비전은 시도한 것으로 남긴다(실패한 세션이 매 사이클 비용을 쓰지 않게).
	mark := func(summary string) error {
		return n.Dev.CommentIssue(ctx, latest.Number, fmt.Sprintf("감사: 논리 감사 — %s (리비전 `%s`, 세션 $%.2f)\n\n%s", summary, short(r.head), out.CostUSD, logicMarker(key, n.Cfg.Now())))
	}
	if out.Outcome != ai.Completed {
		add(r.rep, "%s: 논리 감사 세션이 완료되지 않음(%s) — 이 리비전은 다시 시도하지 않음", req.ID, out.Outcome)
		return mark("세션 미완료 " + string(out.Outcome))
	}
	res, err := ParseResult(out.Output)
	if err != nil {
		add(r.rep, "%s: 논리 감사 출력을 해석하지 못함(%v) — 이 리비전은 다시 시도하지 않음", req.ID, err)
		return mark("출력 해석 실패")
	}
	if res.Verdict == "ok" {
		add(r.rep, "%s: 논리 감사 결함 없음(리비전 %s, $%.2f)", req.ID, short(r.head), out.CostUSD)
		return mark("결함 없음")
	}
	var code, spec []Finding
	for _, f := range res.Findings {
		v, err := f.Validate(dir)
		if err != nil {
			add(r.rep, "%s: 근거가 부족한 지적을 버림(%q: %v)", req.ID, f.Title, err)
			continue
		}
		if v.Kind == KindCode {
			code = append(code, v)
		} else {
			spec = append(spec, v)
		}
	}
	add(r.rep, "%s: 논리 감사 — 구현 결함 %d건, 스펙 결함 %d건(근거 확인됨, $%.2f)", req.ID, len(code), len(spec), out.CostUSD)
	var errs []error
	if len(spec) > 0 {
		if err := r.specQuestion(ctx, req, spec); err != nil {
			errs = append(errs, fmt.Errorf("스펙 결함 질문: %w", err))
		}
	}
	if len(code) > 0 {
		if err := r.defect(ctx, req, code[0].Title, codeBody(code)); err != nil {
			errs = append(errs, err)
		}
	}
	if err := mark(fmt.Sprintf("구현 결함 %d건, 스펙 결함 %d건", len(code), len(spec))); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func codeBody(fs []Finding) string {
	var b strings.Builder
	b.WriteString("감사 세션이 검증을 통과한 구현에서 계약과 다른 동작을 찾았습니다(근거 파일·줄은 코드가 확인했습니다).\n")
	for i, f := range fs {
		fmt.Fprintf(&b, "\n### %d. %s\n%s\n\n**재현:** %s\n\n근거:\n", i+1, f.Title, f.Description, f.Scenario)
		for _, e := range f.Evidence {
			fmt.Fprintf(&b, "- `%s`\n", e)
		}
	}
	return b.String()
}

// defect는 구현 결함을 조치한다: 버그 티켓 → 강등. 한도와 반복 가드를 적용한다.
func (r *run) defect(ctx context.Context, req core.Requirement, title, detail string) error {
	n := r.n
	if r.defects >= n.Cfg.MaxDefects {
		add(r.rep, "%s: 이번 사이클의 결함 조치 한도(%d건) — 다음 사이클로", req.ID, n.Cfg.MaxDefects)
		return nil
	}
	prior := 0
	for _, t := range r.tickets {
		if github.ReqIDFromLabels(t.Labels) == req.ID && hasLabel(t.Labels, LabelAudit) {
			prior++
		}
	}
	if prior >= n.Cfg.MaxAuditBugs {
		// 고쳐도 반복해서 결함이 나온다. 자동 순환을 멈추고 사람에게 묻는다.
		r.defects++
		return r.repeatQuestion(ctx, req, prior, title)
	}
	hs, err := dev.ComputeHashes(n.Cfg.SpecRoot, req.ID)
	if err != nil {
		return err
	}
	for l, d := range map[string]string{dev.LabelTicket: "요구사항 구현 티켓", dev.LabelBug: "버그 티켓", LabelAudit: "감사가 발행한 버그 티켓", github.ReqLabel(req.ID): "요구사항 " + req.ID} {
		if err := n.Dev.EnsureLabel(ctx, l, d); err != nil {
			return err
		}
	}
	body := fmt.Sprintf("요구사항 `%s` — %s\n\n## 현상\n%s\n\n## 수정 기준\n스펙(`specs/%s/`)의 계약·인수 조건이 기준입니다. 위 결함이 없어지도록 구현을 고칩니다.\n\n%s\n%s",
		req.ID, req.Title, detail, req.ID, dev.TicketMarker(hs.Contract), auditTicketMarker(r.head))
	url, err := n.Dev.CreateIssue(ctx, fmt.Sprintf("[%s] 버그(감사): %s", req.ID, title), body, dev.LabelTicket, dev.LabelBug, LabelAudit, github.ReqLabel(req.ID))
	if err != nil {
		return err
	}
	r.defects++
	add(r.rep, "%s: 버그 티켓 발행 %s", req.ID, url)
	num, err := n.demote(ctx, req.ID, r.head)
	if err != nil {
		return fmt.Errorf("티켓은 발행했으나 강등 실패(다음 사이클에 재시도): %w", err)
	}
	add(r.rep, "%s: 강등 PR #%d 자동 병합 → confirmed (구현 수정 후 verify가 다시 검증)", req.ID, num)
	return nil
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

// demote는 스펙 저장소에 강등 PR(verified → confirmed)을 만들어 자동 병합한다. 남은 PR이 있으면 재사용한다.
func (n *Node) demote(ctx context.Context, id, rev string) (int, error) {
	branch := "audit/" + id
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
		// 자동 승인 엣지(audit: verified → confirmed)만 허용된다. 다른 전이는 게이트가 거부한다.
		if err := cat.Transition(id, core.Confirmed, core.Audit, core.Auto); err != nil {
			return 0, err
		}
		if err := cat.Save(path); err != nil {
			return 0, err
		}
		url, err := n.SpecDraft.Sync(ctx, ai.DraftSpec{
			Dir: dir, Branch: branch, Base: n.Cfg.Base,
			Title:         fmt.Sprintf("[audit] %s 결함 발견 → confirmed", id),
			CommitMessage: fmt.Sprintf("chore: %s 감사 결함 → confirmed로 되돌림 (리비전 %s)", id, short(rev)),
			Body:          fmt.Sprintf("요구사항 `%s`에서 리비전 `%s`의 결함이 발견돼 `verified`를 `confirmed`로 되돌립니다(자동 병합). 계약은 그대로이며, 개발 저장소의 버그 티켓이 고쳐져 병합되면 verify가 다시 검증합니다.", id, rev),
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

// specQuestion은 스펙 결함을 스펙 저장소의 질문 이슈로 올린다. 상태는 바꾸지 않는다. 열린 같은 질문이 있으면 만들지 않는다.
func (r *run) specQuestion(ctx context.Context, req core.Requirement, fs []Finding) error {
	prefix := fmt.Sprintf("[%s] 감사:", req.ID)
	var b strings.Builder
	b.WriteString("감사 세션이 **스펙 자체**의 모순이나 공백을 찾았습니다. 구현 결함이 아니므로 자동으로 되돌리지 않았습니다. 계약을 바꿔야 하면 기획서를 고쳐 upstream이 재확정 경로로 보내게 하세요.\n")
	for i, f := range fs {
		fmt.Fprintf(&b, "\n### %d. %s\n%s\n\n**시나리오:** %s\n\n근거:\n", i+1, f.Title, f.Description, f.Scenario)
		for _, e := range f.Evidence {
			fmt.Fprintf(&b, "- `%s`\n", e)
		}
	}
	return r.openQuestion(ctx, req.ID, prefix+" "+fs[0].Title, prefix, b.String())
}

func (r *run) repeatQuestion(ctx context.Context, req core.Requirement, prior int, title string) error {
	body := fmt.Sprintf("감사가 이 요구사항에 버그 티켓을 이미 %d건 발행했는데 또 결함이 나왔습니다(최근: %s). 자동 순환이 같은 결함을 반복하고 있어 더 이상 자동으로 되돌리지 않습니다. 스펙이 모호하거나 구현 방향이 어긋났는지 확인해 주세요.", prior, title)
	return r.openQuestion(ctx, req.ID, fmt.Sprintf("[%s] 감사: 결함이 반복됨 — 사람 확인 필요", req.ID), fmt.Sprintf("[%s] 감사:", req.ID), body)
}

func (r *run) openQuestion(ctx context.Context, id, title, dupPrefix, body string) error {
	n := r.n
	open, err := n.Spec.ListIssues(ctx, "open", github.LabelQuestion)
	if err != nil {
		return err
	}
	for _, is := range open {
		if github.ReqIDFromLabels(is.Labels) == id && strings.HasPrefix(is.Title, dupPrefix) {
			add(r.rep, "%s: 감사 질문 #%d 가 이미 열려 있음", id, is.Number)
			return nil
		}
	}
	for l, d := range map[string]string{github.LabelQuestion: "사람의 판단이 필요한 질문", github.ReqLabel(id): "요구사항 " + id} {
		if err := n.Spec.EnsureLabel(ctx, l, d); err != nil {
			return err
		}
	}
	url, err := n.Spec.CreateIssue(ctx, title, body, github.LabelQuestion, github.ReqLabel(id))
	if err != nil {
		return err
	}
	add(r.rep, "%s: 감사 질문 이슈 발행 %s", id, url)
	return nil
}

func tail(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return "…(앞부분 생략)\n" + string(r[len(r)-max:])
}
