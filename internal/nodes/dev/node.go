package dev

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/ai"
	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/github"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

const (
	LabelGatePassed  = specdrive.LabelGatePassed
	LabelNeedsRework = specdrive.LabelNeedsRework
)

// SpecHub는 스펙 저장소에서 필요한 기능이다. 질문 이슈를 읽고(차단·답변) 쓴다(스펙 결함 질문).
type SpecHub interface {
	specdrive.AnswerSource
	CreateIssue(ctx context.Context, title, body string, labels ...string) (string, error)
	EnsureLabel(ctx context.Context, name, description string) error
}

// DevHub는 개발 저장소에서 필요한 기능이다. 티켓(이슈)과 구현 PR을 다룬다.
type DevHub interface {
	ListIssues(ctx context.Context, state string, labels ...string) ([]github.Issue, error)
	CreateIssue(ctx context.Context, title, body string, labels ...string) (string, error)
	CommentIssue(ctx context.Context, number int, body string) error
	ListPRs(ctx context.Context, state string) ([]github.PR, error)
	PRComments(ctx context.Context, number int) ([]string, error)
	CommentPR(ctx context.Context, number int, body string) error
	MarkReady(ctx context.Context, number int) error
	AddPRLabel(ctx context.Context, number int, label string) error
	RemovePRLabel(ctx context.Context, number int, label string) error
	EnsureLabel(ctx context.Context, name, description string) error
	// RequiredChecks는 PR의 필수 상태 검사(브랜치 보호가 요구하는 것)다. 없으면 빈 목록.
	RequiredChecks(ctx context.Context, number int) ([]github.CheckRun, error)
}

type Config struct {
	// SpecRoot는 병합 대상(main) 상태의 스펙 저장소 클론이다. 카탈로그와 스펙의 기준이다.
	SpecRoot string
	// SpecRepo는 티켓 본문에 적는 스펙 저장소 이름(owner/name)이다.
	SpecRepo string
	// Base는 개발 저장소의 병합 대상 브랜치.
	Base string
	// MaxConcurrent는 동시에 열려 있을 수 있는 구현 PR 수다. AI가 사람의 검토 속도를 넘지 않게 한다.
	MaxConcurrent int
	// MaxTurns는 구현·재작업 세션의 턴 한도(AI는 자기 턴 수를 모르므로 한도를 넘으면 강제 종료된다).
	MaxTurns       int
	ReviewMaxTurns int
	SessionTimeout time.Duration
	// TurnLimitEscalation: 같은 PR이 연속으로 이 횟수만큼 턴 한도로 중단되면 need-human으로 넘긴다.
	TurnLimitEscalation int
	// MaxReworkRounds: 연속으로 이 횟수만큼 리뷰 차단 지적이 남으면 need-human으로 넘긴다.
	MaxReworkRounds int
	// AllowedTools는 구현 세션에 허용할 도구다. 프로젝트 스택에 맞게 조정한다(기본은 Go).
	AllowedTools []string
	Model        string
	PluginDirs   []string
	// Checks는 AI 리뷰 전에 코드가 PR 커밋에서 직접 실행하는 검사다(verify.json 의 checks). 비면 이 게이트는 건너뛴다.
	Checks []Check
	// SkipRequiredChecks 가 true 이면 GitHub 필수 상태 검사를 확인하지 않는다. 필수 검사를 쓰지 않는 저장소나,
	// 검사 결과를 읽을 수 없는 토큰(세분화 PAT)을 쓸 때를 위한 **명시적** 선택이다(기본은 확인한다. 읽지 못하면 게이트를 열지 않고 오류).
	SkipRequiredChecks bool
}

// DefaultImplementTools는 Go 프로젝트 구현 세션의 기본 허용 도구다. 외부 접근·삭제·push는 포함하지 않는다.
var DefaultImplementTools = []string{
	"Read", "Grep", "Glob", "Edit", "Write",
	"Bash(go build:*)", "Bash(go test:*)", "Bash(go vet:*)", "Bash(go mod:*)", "Bash(go get:*)", "Bash(gofmt:*)",
	"Bash(git add:*)", "Bash(git commit:*)", "Bash(git status:*)", "Bash(git diff:*)", "Bash(git log:*)",
}

// reviewTools는 리뷰 세션의 읽기 전용 도구다(변경 내용을 읽기 위한 git 조회만 허용).
var reviewTools = []string{"Read", "Grep", "Glob", "Bash(git diff:*)", "Bash(git log:*)", "Bash(git show:*)", "Bash(git status:*)"}

func (c Config) withDefaults() Config {
	if c.Base == "" {
		c.Base = "main"
	}
	if c.MaxConcurrent == 0 {
		c.MaxConcurrent = 3
	}
	if c.MaxTurns == 0 {
		c.MaxTurns = 100
	}
	if c.ReviewMaxTurns == 0 {
		c.ReviewMaxTurns = 30
	}
	if c.SessionTimeout == 0 {
		c.SessionTimeout = 45 * time.Minute
	}
	if c.TurnLimitEscalation == 0 {
		c.TurnLimitEscalation = 10
	}
	if c.MaxReworkRounds == 0 {
		c.MaxReworkRounds = 5
	}
	if len(c.AllowedTools) == 0 {
		c.AllowedTools = DefaultImplementTools
	}
	return c
}

type Node struct {
	Cfg   Config
	Spec  SpecHub
	Dev   DevHub
	AI    specdrive.Sessions
	WS    specdrive.Workspaces // 개발 저장소의 워크트리
	Draft specdrive.Syncer     // 개발 저장소의 draft PR 동기화
	// Exec는 검사를 실행한다(nil 이면 Cfg.Checks 가 있어도 실행하지 않는다 — 설정 오류이므로 Run 이 오류로 알린다).
	Exec execx.Runner
	// Environ은 검사에 넘길 환경이다(비밀로 보이는 변수는 지운다). nil 이면 os.Environ.
	Environ func() []string
}

type Report = specdrive.Report

func add(rep *Report, format string, a ...any) {
	rep.Actions = append(rep.Actions, fmt.Sprintf(format, a...))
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
	for l, d := range map[string]string{
		LabelTicket: "요구사항 구현 티켓", LabelBug: "검증 실패로 발행된 버그 티켓",
		github.LabelNeedHuman: "자동 재작업 중단, 사람 확인 필요", LabelGatePassed: "리뷰 통과, 병합 대기", LabelNeedsRework: "리뷰 차단 지적 재작업 대기",
	} {
		if err := n.Dev.EnsureLabel(ctx, l, d); err != nil {
			return rep, err
		}
	}

	specIssues, err := n.Spec.ListIssues(ctx, "open")
	if err != nil {
		return rep, err
	}
	questions := github.Blocked(specIssues, nil) // 스펙 저장소에 열린 질문이 있는 요구사항

	tickets, err := n.Dev.ListIssues(ctx, "all", LabelTicket)
	if err != nil {
		return rep, err
	}
	prs, err := n.Dev.ListPRs(ctx, "open")
	if err != nil {
		return rep, err
	}
	var devPRs []github.PR
	for _, pr := range prs {
		if _, ok := IDFromBranch(pr.Head); ok {
			devPRs = append(devPRs, pr)
		}
	}

	var errs []error

	// 1) 확정된 요구사항에 티켓이 없으면(또는 구현 후 스펙이 바뀌었으면) 새로 만든다.
	tickets, terrs := n.ensureTickets(ctx, cat, tickets, rep)
	errs = append(errs, terrs...)

	// 2) 열린 구현 PR을 먼저 진행시킨다.
	openPR := map[string]bool{}
	for _, pr := range devPRs {
		id, _ := IDFromBranch(pr.Head)
		openPR[id] = true
		switch {
		case questions[id]:
			add(rep, "%s: 스펙 결함 질문 답변 대기 — 건너뜀", id)
		case hasLabel(pr.Labels, github.LabelNeedHuman):
			add(rep, "%s: need-human — 건너뜀", id)
		default:
			if err := n.handlePR(ctx, cat, tickets, pr, id, rep); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", id, err))
			}
		}
	}

	// 3) 남은 슬롯만큼 새 티켓에 착수한다. 버그 티켓이 우선이다.
	for _, t := range selectTickets(cat, tickets, openPR, questions, cfg.MaxConcurrent-len(devPRs)) {
		id := github.ReqIDFromLabels(t.Labels)
		req, _ := cat.Get(id)
		if err := n.start(ctx, req, t, rep); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
		}
	}
	return rep, errors.Join(errs...)
}

// ensureTickets는 확정된 요구사항마다 티켓을 확보한다. 티켓 목록(새로 만든 것 포함)을 돌려준다.
//   - 티켓이 없으면 새로 만든다.
//   - 가장 최근 티켓이 닫혔고(구현 병합됨) 그 뒤 스펙이 바뀌었으면(해시 불일치) 재구현 티켓을 만든다.
//   - 열린 티켓은 건드리지 않는다. 스펙이 바뀌면 진행 중인 세션이 변경 사실을 프롬프트로 받는다.
func (n *Node) ensureTickets(ctx context.Context, cat *core.Catalog, tickets []github.Issue, rep *Report) ([]github.Issue, []error) {
	var errs []error
	for _, r := range cat.Requirements {
		if r.Status != core.Confirmed {
			continue
		}
		hs, err := ComputeHashes(n.Cfg.SpecRoot, r.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.ID, err))
			continue
		}
		latest := latestTicket(tickets, r.ID, false)
		if latest != nil {
			if strings.EqualFold(latest.State, "open") {
				continue
			}
			if h, _ := TicketSpecHash(latest.Body); hs.TicketCurrent(h) {
				continue // 이미 이 계약으로 구현이 끝났다(E2E·결정 기록만 바뀐 것은 재구현 사유가 아니다). verify 노드의 몫이다.
			}
		}
		if err := n.Dev.EnsureLabel(ctx, github.ReqLabel(r.ID), "요구사항 "+r.ID); err != nil {
			errs = append(errs, err)
			continue
		}
		title := fmt.Sprintf("[%s] %s", r.ID, r.Title)
		body := TicketBody(r, hs.Contract, n.Cfg.SpecRepo)
		url, err := n.Dev.CreateIssue(ctx, title, body, LabelTicket, github.ReqLabel(r.ID))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.ID, err))
			continue
		}
		num, err := github.NumberFromURL(url)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		tickets = append(tickets, github.Issue{Number: num, Title: title, Body: body, State: "OPEN", URL: url,
			Labels: []string{LabelTicket, github.ReqLabel(r.ID)}})
		if latest == nil {
			add(rep, "%s: 구현 티켓 #%d 생성", r.ID, num)
		} else {
			add(rep, "%s: 스펙이 바뀌어 재구현 티켓 #%d 생성", r.ID, num)
		}
	}
	return tickets, errs
}

// LatestTicket은 요구사항의 가장 최근(번호가 큰) 티켓이다. onlyOpen이면 열린 것 중에서만 찾는다. verify 노드도 쓴다.
func LatestTicket(tickets []github.Issue, id string, onlyOpen bool) *github.Issue {
	return latestTicket(tickets, id, onlyOpen)
}

// latestTicket은 요구사항의 가장 최근(번호가 큰) 티켓이다. onlyOpen이면 열린 것 중에서만 찾는다.
func latestTicket(tickets []github.Issue, id string, onlyOpen bool) *github.Issue {
	var best *github.Issue
	for i := range tickets {
		t := &tickets[i]
		if github.ReqIDFromLabels(t.Labels) != id || (onlyOpen && !strings.EqualFold(t.State, "open")) {
			continue
		}
		if best == nil || t.Number > best.Number {
			best = t
		}
	}
	return best
}

// selectTickets는 이번 사이클에 착수할 티켓을 고른다.
// 열린 티켓 중 스펙이 여전히 확정 상태이고, 스펙 저장소에 열린 질문이 없고, 열린 구현 PR이 없는 것을
// 버그 → 우선순위 → ID 순으로, 남은 슬롯 수만큼 고른다. 요구사항당 티켓은 하나(번호가 작은 것)만 본다.
func selectTickets(cat *core.Catalog, tickets []github.Issue, openPR, questions map[string]bool, slots int) []github.Issue {
	if slots <= 0 {
		return nil
	}
	byReq := map[string]github.Issue{}
	for _, t := range tickets {
		id := github.ReqIDFromLabels(t.Labels)
		if id == "" || !strings.EqualFold(t.State, "open") {
			continue
		}
		if cur, ok := byReq[id]; !ok || t.Number < cur.Number {
			byReq[id] = t
		}
	}
	var out []github.Issue
	for id, t := range byReq {
		r, ok := cat.Get(id)
		if !ok || r.Status != core.Confirmed || openPR[id] || questions[id] || hasLabel(t.Labels, github.LabelNeedHuman) {
			continue
		}
		out = append(out, t)
	}
	prio := func(t github.Issue) int { r, _ := cat.Get(github.ReqIDFromLabels(t.Labels)); return r.Priority }
	sort.Slice(out, func(i, j int) bool {
		bi, bj := hasLabel(out[i].Labels, LabelBug), hasLabel(out[j].Labels, LabelBug)
		if bi != bj {
			return bi
		}
		if pi, pj := prio(out[i]), prio(out[j]); pi != pj {
			return pi < pj
		}
		return github.ReqIDFromLabels(out[i].Labels) < github.ReqIDFromLabels(out[j].Labels)
	})
	if len(out) > slots {
		out = out[:slots]
	}
	return out
}

// start는 새 티켓의 구현 PR을 열고 구현 세션을 돌린다.
func (n *Node) start(ctx context.Context, r core.Requirement, t github.Issue, rep *Report) error {
	hash, err := SpecHash(n.Cfg.SpecRoot, r.ID)
	if err != nil {
		return err
	}
	if bc, ok := n.WS.(specdrive.BranchCleaner); ok {
		cleared, err := specdrive.ClearMergedLeftover(ctx, bc, n.Dev, Branch(r.ID))
		if err != nil {
			return err
		}
		if cleared {
			add(rep, "%s: 병합 후 남은 옛 브랜치 %s 정리", r.ID, Branch(r.ID))
		}
	}
	dir, _, cleanup, err := n.WS.Checkout(ctx, Branch(r.ID))
	if err != nil {
		return err
	}
	defer cleanup()

	// 세션 시작과 동시에 draft PR을 연다. 턴 한도로 끊겨도 PR과 브랜치는 남는다. 병합되면 티켓이 닫힌다.
	url, err := n.Draft.Sync(ctx, n.draftSpec(dir, r, t.Number))
	if err != nil {
		return err
	}
	num, err := github.NumberFromURL(url)
	if err != nil {
		return err
	}
	if err := n.Dev.AddPRLabel(ctx, num, github.ReqLabel(r.ID)); err != nil {
		return err
	}
	if err := n.Dev.CommentIssue(ctx, t.Number, fmt.Sprintf("구현 PR #%d 시작: %s", num, url)); err != nil {
		return err
	}
	add(rep, "%s: 티켓 #%d → 구현 PR #%d 열림(draft), 구현 세션 시작", r.ID, t.Number, num)

	if err := Snapshot(n.Cfg.SpecRoot, dir, r.ID); err != nil {
		return err
	}
	qas, err := specdrive.CollectAnswers(ctx, n.Spec, r.ID)
	if err != nil {
		return err
	}
	return n.work(ctx, dir, num, r, t.Number, hash, WithTicketContext(ImplementPrompt(r, t.Number, qas), &t), rep)
}

// sessionState는 PR 코멘트에서 읽은 진행 상태다.
type sessionState struct {
	lastSession int  // 마지막 세션 결과 마커의 코멘트 위치(없으면 -1)
	incomplete  bool // 마지막 세션이 턴 한도·타임아웃·질문으로 끝나 미완료
	lastReview  int  // 마지막 리뷰 코멘트 위치(없으면 -1)
}

func readState(comments []string) sessionState {
	st := sessionState{lastSession: -1, lastReview: -1}
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if st.lastReview < 0 && strings.Contains(c, "<!-- uroboros:review ") {
			st.lastReview = i
		}
		if st.lastSession < 0 {
			switch {
			case strings.Contains(c, github.MarkerSessionOK):
				st.lastSession = i
			case strings.Contains(c, github.MarkerTurnLimit), strings.Contains(c, MarkerAsked):
				st.lastSession, st.incomplete = i, true
			}
		}
	}
	return st
}

func (n *Node) handlePR(ctx context.Context, cat *core.Catalog, tickets []github.Issue, pr github.PR, id string, rep *Report) error {
	req, ok := cat.Get(id)
	if !ok || req.Status != core.Confirmed {
		add(rep, "%s: 스펙이 확정 상태가 아님(재확정 대기 등) — 건너뜀", id)
		return nil
	}
	comments, err := n.Dev.PRComments(ctx, pr.Number)
	if err != nil {
		return err
	}
	if github.NeedsHuman(comments, n.Cfg.TurnLimitEscalation) || specdrive.TrailingFailedReviews(comments) >= n.Cfg.MaxReworkRounds {
		add(rep, "%s: PR #%d 반복 실패 — need-human", id, pr.Number)
		if err := n.Dev.AddPRLabel(ctx, pr.Number, github.LabelNeedHuman); err != nil {
			return err
		}
		return n.Dev.CommentPR(ctx, pr.Number, "자동 재작업을 반복했지만 진전이 없어 사람 확인을 요청합니다(턴 한도 연속 중단 또는 리뷰 차단 지적 반복).")
	}

	hash, err := SpecHash(n.Cfg.SpecRoot, id)
	if err != nil {
		return err
	}
	ticket := 0 // 표시용 번호. 티켓이 없으면 0
	tk := latestTicket(tickets, id, false)
	if tk != nil {
		ticket = tk.Number
	}
	dir, _, cleanup, err := n.WS.Checkout(ctx, pr.Head)
	if err != nil {
		return err
	}
	defer cleanup()
	if err := Snapshot(n.Cfg.SpecRoot, dir, id); err != nil {
		return err
	}
	qas, err := specdrive.CollectAnswers(ctx, n.Spec, id)
	if err != nil {
		return err
	}

	st := readState(comments)
	last, reviewed := specdrive.LastReview(comments)
	seen := LastSpecHash(comments)
	specChanged := seen != "" && seen != hash

	switch {
	case st.lastSession < 0 || (st.incomplete && st.lastSession > st.lastReview):
		// 구현이 끝나지 않았다(턴 한도·타임아웃·스펙 결함 질문의 답변 후). 같은 브랜치에서 이어서 한다.
		add(rep, "%s: PR #%d 구현 미완료 — 이어서 구현", id, pr.Number)
		prompt := WithTicketContext(ContinuePrompt(req, ticket, qas, specChanged), tk)
		if reviewed && len(last.Blockers()) > 0 {
			prompt = WithTicketContext(ReworkPrompt(req, ticket, qas, last.Blockers(), specChanged), tk)
		}
		return n.work(ctx, dir, pr.Number, req, ticket, hash, prompt, rep)
	case specChanged:
		add(rep, "%s: PR #%d 스펙이 바뀜 — 반영", id, pr.Number)
		return n.work(ctx, dir, pr.Number, req, ticket, hash, WithTicketContext(ReworkPrompt(req, ticket, qas, last.Blockers(), true), tk), rep)
	case !reviewed || last.SHA != pr.SHA:
		add(rep, "%s: PR #%d 리뷰", id, pr.Number)
		return n.review(ctx, dir, pr, req, ticket, qas, rep)
	case len(last.Blockers()) > 0:
		add(rep, "%s: PR #%d 차단 지적 %d건 재작업", id, pr.Number, len(last.Blockers()))
		return n.work(ctx, dir, pr.Number, req, ticket, hash, WithTicketContext(ReworkPrompt(req, ticket, qas, last.Blockers(), false), tk), rep)
	default:
		add(rep, "%s: PR #%d 리뷰 통과 — 사람의 병합 대기", id, pr.Number)
		return nil
	}
}

// work는 구현·이어서·재작업 세션을 돌리고 결과(질문, 기록, push)를 반영한다.
func (n *Node) work(ctx context.Context, dir string, prNum int, r core.Requirement, ticket int, hash, prompt string, rep *Report) error {
	res, err := n.AI.Run(ctx, ai.Session{
		Dir: dir, Prompt: prompt, MaxTurns: n.Cfg.MaxTurns, Timeout: n.Cfg.SessionTimeout,
		Model: n.Cfg.Model, PluginDirs: n.Cfg.PluginDirs, PermissionMode: "acceptEdits",
		AllowedTools: n.Cfg.AllowedTools,
	})
	if err != nil {
		return err
	}

	q, err := specdrive.TakeQuestion(dir)
	if err != nil {
		return err
	}

	// 결과를 PR에 기록한다(연속 중단 횟수, 토큰 비용 누적, 세션이 본 스펙 버전의 근거).
	marker := ""
	switch {
	case q != "":
		marker = MarkerAsked
	case res.Outcome == ai.Completed:
		marker = github.MarkerSessionOK
	case res.Outcome == ai.TurnLimit || res.Outcome == ai.Timeout:
		marker = github.MarkerTurnLimit
	}
	if err := n.Dev.CommentPR(ctx, prNum, fmt.Sprintf("구현 세션 %s · 비용 $%.2f\n\n%s\n%s", res.Outcome, res.CostUSD, marker, SpecMarker(hash))); err != nil {
		return err
	}
	add(rep, "%s: 세션 %s ($%.2f)", r.ID, res.Outcome, res.CostUSD)

	if q != "" {
		if err := n.askSpecOwner(ctx, r, prNum, q); err != nil {
			return err
		}
		add(rep, "%s: 스펙 결함 질문 이슈 발행(스펙 저장소) — 구현 중단, 사람 답변 대기", r.ID)
	}

	// 중단됐든 끝났든 작업물을 브랜치에 남긴다(WIP 커밋 + push).
	_, err = n.Draft.Sync(ctx, n.draftSpec(dir, r, ticket))
	return err
}

// review는 구현자와 분리된 읽기 전용 세션으로 변경을 스펙과 대조한다.
func (n *Node) review(ctx context.Context, dir string, pr github.PR, r core.Requirement, ticket int, qas []specdrive.QA, rep *Report) error {
	// 결정론적 게이트가 먼저다: 프로젝트 검사와 GitHub 필수 상태 검사. 실패하면 AI 리뷰 없이 재작업으로 넘긴다.
	gate, err := n.deterministicGate(ctx, dir, pr)
	if err != nil {
		return err
	}
	if len(gate.failed) > 0 {
		add(rep, "%s: PR #%d 결정론적 검사 실패 %d건 — AI 리뷰 없이 재작업", r.ID, pr.Number, len(gate.failed))
		if err := n.Dev.CommentPR(ctx, pr.Number, FormatGateFailure(pr.SHA, gate.failed)); err != nil {
			return err
		}
		_ = n.Dev.RemovePRLabel(ctx, pr.Number, LabelGatePassed)
		return n.Dev.AddPRLabel(ctx, pr.Number, LabelNeedsRework)
	}
	if len(gate.pending) > 0 {
		// 필수 상태 검사가 아직 끝나지 않았다. 리뷰도 통과도 선언하지 않고 다음 사이클에 다시 본다.
		add(rep, "%s: PR #%d 필수 상태 검사 대기(%s) — 리뷰하지 않음", r.ID, pr.Number, strings.Join(gate.pending, ", "))
		if hasLabel(pr.Labels, LabelGatePassed) {
			// 이전 커밋의 통과 표시가 남아 있으면 사람이 낡은 표시를 보고 병합할 수 있다. 현재 커밋은 아직 통과하지 않았다.
			_ = n.Dev.RemovePRLabel(ctx, pr.Number, LabelGatePassed)
		}
		return nil
	}

	res, err := n.AI.Run(ctx, ai.Session{
		Dir: dir, Prompt: ReviewPrompt(r, ticket, qas, n.Cfg.Base), MaxTurns: n.Cfg.ReviewMaxTurns, Timeout: n.Cfg.SessionTimeout,
		Model: n.Cfg.Model, PluginDirs: n.Cfg.PluginDirs, AllowedTools: reviewTools,
	})
	if err != nil {
		return err
	}
	if res.Outcome != ai.Completed {
		return fmt.Errorf("리뷰 세션이 완료되지 않음: %s", res.Outcome) // 통과로 취급하지 않고 다음 사이클에 재시도
	}
	findings, err := specdrive.ParseFindings(res.Output)
	if err != nil {
		return err
	}
	if err := n.Dev.CommentPR(ctx, pr.Number, gate.summary()+specdrive.FormatReview(pr.SHA, findings, res.CostUSD)); err != nil {
		return err
	}
	if len(specdrive.Blockers(findings)) > 0 {
		_ = n.Dev.RemovePRLabel(ctx, pr.Number, LabelGatePassed)
		return n.Dev.AddPRLabel(ctx, pr.Number, LabelNeedsRework)
	}
	if err := n.Dev.MarkReady(ctx, pr.Number); err != nil {
		return err
	}
	_ = n.Dev.RemovePRLabel(ctx, pr.Number, LabelNeedsRework)
	return n.Dev.AddPRLabel(ctx, pr.Number, LabelGatePassed)
}

// askSpecOwner는 구현 중 발견한 스펙 결함을 스펙 저장소의 질문 이슈로 올린다.
// 스펙 저장소에 열린 질문이 있는 동안 이 요구사항의 구현은 멈춘다.
func (n *Node) askSpecOwner(ctx context.Context, r core.Requirement, prNum int, question string) error {
	title, body, _ := strings.Cut(question, "\n")
	title = specdrive.QuestionTitle(r.ID, title)
	if err := n.Spec.EnsureLabel(ctx, github.LabelQuestion, "사람의 판단이 필요한 질문"); err != nil {
		return err
	}
	if err := n.Spec.EnsureLabel(ctx, github.ReqLabel(r.ID), "요구사항 "+r.ID); err != nil {
		return err
	}
	url, err := n.Spec.CreateIssue(ctx, fmt.Sprintf("[질문] %s: %s", r.ID, title),
		fmt.Sprintf("%s\n\n---\n요구사항 `%s` · 구현 중 발견한 스펙 결함 · 개발 저장소 PR #%d\n"+
			"답변을 코멘트로 남기고 이슈를 닫으면 다음 사이클에 구현이 재개됩니다. 스펙 자체를 고쳐야 하면 먼저 요구사항을 강등(재확정)해야 합니다.",
			strings.TrimSpace(body), r.ID, prNum),
		github.LabelQuestion, github.ReqLabel(r.ID))
	if err != nil {
		return err
	}
	return n.Dev.CommentPR(ctx, prNum, "구현 중 스펙 결함을 발견해 스펙 저장소에 질문을 올렸습니다: "+url+"\n답변(이슈 닫기) 전까지 이 PR은 멈춥니다.")
}

func (n *Node) draftSpec(dir string, r core.Requirement, ticket int) ai.DraftSpec {
	return ai.DraftSpec{
		Dir: dir, Branch: Branch(r.ID), Base: n.Cfg.Base,
		Title: fmt.Sprintf("[dev] %s %s", r.ID, r.Title),
		Body:  fmt.Sprintf("요구사항 `%s`의 구현.\n\nCloses #%d", r.ID, ticket),
	}
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

// gateOutcome은 결정론적 게이트의 결과다.
type gateOutcome struct {
	failed        []specdrive.Finding // 하나라도 있으면 실패(차단)
	pending       []string            // 아직 끝나지 않은 필수 상태 검사
	checksPassed  []string
	statusPassed  []string
	checksRan     bool
	statusChecked bool
}

// summary는 통과한 결정론적 검사를 리뷰 코멘트 앞에 붙일 한 줄이다. 실행한 것이 없으면 빈 문자열.
func (g gateOutcome) summary() string {
	var parts []string
	if g.checksRan {
		parts = append(parts, "프로젝트 검사 통과: "+strings.Join(g.checksPassed, ", "))
	}
	if len(g.statusPassed) > 0 {
		parts = append(parts, "필수 상태 검사 통과: "+strings.Join(g.statusPassed, ", "))
	}
	if len(parts) == 0 {
		return ""
	}
	return "결정론적 게이트: " + strings.Join(parts, " · ") + "\n\n"
}

// deterministicGate는 PR 커밋에서 프로젝트 검사를 직접 실행하고 GitHub 필수 상태 검사를 확인한다.
func (n *Node) deterministicGate(ctx context.Context, dir string, pr github.PR) (gateOutcome, error) {
	var g gateOutcome
	if len(n.Cfg.Checks) > 0 {
		if n.Exec == nil {
			return g, errors.New("검사가 설정돼 있는데 실행기(Exec)가 없다")
		}
		environ := os.Environ
		if n.Environ != nil {
			environ = n.Environ
		}
		results, err := RunChecks(ctx, n.Exec, environ(), dir, n.Cfg.Checks)
		if err != nil {
			return g, err
		}
		g.checksRan = true
		g.checksPassed = PassedNames(results)
		g.failed = append(g.failed, FailedFindings(results)...)
	}
	if n.Cfg.SkipRequiredChecks {
		return g, nil
	}
	runs, err := n.Dev.RequiredChecks(ctx, pr.Number)
	if err != nil {
		// 읽지 못한 것을 '필수 검사 없음'으로 취급하면 게이트가 조용히 열린다. 오류로 알리고 다음 사이클에 다시 본다.
		return g, fmt.Errorf("필수 상태 검사 조회: %w", err)
	}
	statusFailed, pending, passed := StatusCheckVerdict(runs)
	g.failed = append(g.failed, statusFailed...)
	g.pending, g.statusPassed = pending, passed
	g.statusChecked = len(runs) > 0
	return g, nil
}
