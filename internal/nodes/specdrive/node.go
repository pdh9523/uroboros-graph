package specdrive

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
	"github.com/pdh9523/uroboros-graph/internal/github"
)

const (
	LabelGatePassed  = "gate-passed"  // 리뷰 지적 0 + 결정론 검사 통과. 사람의 병합만 남음
	LabelNeedsRework = "needs-rework" // 리뷰 지적이 남아 재작업 대기
)

// Hub는 노드가 GitHub에 요구하는 기능이다(github.Client가 구현).
type Hub interface {
	ai.PRService
	ListIssues(ctx context.Context, state string, labels ...string) ([]github.Issue, error)
	ListPRs(ctx context.Context, state string) ([]github.PR, error)
	CreateIssue(ctx context.Context, title, body string, labels ...string) (string, error)
	IssueComments(ctx context.Context, number int) ([]string, error)
	PRComments(ctx context.Context, number int) ([]string, error)
	CommentPR(ctx context.Context, number int, body string) error
	MarkReady(ctx context.Context, number int) error
	AddPRLabel(ctx context.Context, number int, label string) error
	RemovePRLabel(ctx context.Context, number int, label string) error
	EnsureLabel(ctx context.Context, name, description string) error
}

type Sessions interface {
	Run(ctx context.Context, s ai.Session) (ai.Result, error)
}

type Workspaces interface {
	Checkout(ctx context.Context, branch string) (dir string, existing bool, cleanup func(), err error)
}

type Syncer interface {
	Sync(ctx context.Context, s ai.DraftSpec) (string, error)
}

type Config struct {
	// Root는 병합 대상(main) 상태의 스펙 저장소 경로다. 카탈로그 기준점으로 쓴다.
	Root string
	Base string
	// MaxConcurrent는 동시에 열려 있을 수 있는 spec PR 수다. AI가 사람의 검토 속도를 넘지 않게 한다.
	MaxConcurrent int
	// MaxTurns는 작성·재작업 세션의 턴 한도, ReviewMaxTurns는 리뷰 세션의 턴 한도다.
	MaxTurns       int
	ReviewMaxTurns int
	SessionTimeout time.Duration
	// TurnLimitEscalation: 같은 PR이 연속으로 이 횟수만큼 턴 한도로 중단되면 need-human으로 넘긴다.
	TurnLimitEscalation int
	// MaxReworkRounds: 연속으로 이 횟수만큼 리뷰 지적이 남으면 need-human으로 넘긴다.
	MaxReworkRounds int
	Model           string
	PluginDirs      []string
}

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
	return c
}

type Node struct {
	Cfg   Config
	Hub   Hub
	AI    Sessions
	WS    Workspaces
	Draft Syncer
}

// Report는 한 사이클에서 한 일의 기록이다(로그·테스트용).
type Report struct{ Actions []string }

func (r *Report) add(format string, a ...any) {
	r.Actions = append(r.Actions, fmt.Sprintf(format, a...))
}

// Run은 한 사이클을 수행한다. 요구사항 하나의 실패가 다른 요구사항을 막지 않으며,
// 실패는 모아서 error로 돌려준다.
func (n *Node) Run(ctx context.Context) (*Report, error) {
	cfg := n.Cfg.withDefaults()
	n.Cfg = cfg
	rep := &Report{}

	cat, err := core.Load(filepath.Join(cfg.Root, CatalogFile))
	if err != nil {
		return rep, fmt.Errorf("카탈로그 로드: %w", err)
	}
	for l, d := range map[string]string{
		github.LabelQuestion: "사람의 판단이 필요한 질문", github.LabelNeedHuman: "자동 재작업 중단, 사람 확인 필요",
		LabelGatePassed: "게이트 통과, 병합 대기", LabelNeedsRework: "리뷰 지적 재작업 대기",
	} {
		if err := n.Hub.EnsureLabel(ctx, l, d); err != nil {
			return rep, err
		}
	}

	issues, err := n.Hub.ListIssues(ctx, "open")
	if err != nil {
		return rep, err
	}
	prs, err := n.Hub.ListPRs(ctx, "open")
	if err != nil {
		return rep, err
	}

	var errs []error
	questions := github.Blocked(issues, nil) // 열린 질문 이슈가 있는 요구사항
	var specPRs []github.PR
	for _, pr := range prs {
		if _, ok := IDFromBranch(pr.Head); ok {
			specPRs = append(specPRs, pr)
		}
	}

	// 1) 이미 열린 spec PR을 먼저 진행시킨다.
	for _, pr := range specPRs {
		id, _ := IDFromBranch(pr.Head)
		switch {
		case questions[id]:
			rep.add("%s: 질문 답변 대기 — 건너뜀", id)
		case hasLabel(pr.Labels, github.LabelNeedHuman):
			rep.add("%s: need-human — 건너뜀", id)
		default:
			if err := n.handlePR(ctx, cat, pr, id, rep); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", id, err))
			}
		}
	}

	// 2) 남은 슬롯만큼 새 후보에 착수한다.
	blocked := github.Blocked(issues, prs, BranchPrefix)
	for _, r := range cat.Select(core.SelectInput{
		Statuses: []core.Status{core.Registered, core.Reconfirm},
		Blocked:  blocked, InFlight: len(specPRs), MaxConcurrent: cfg.MaxConcurrent,
	}) {
		if err := n.start(ctx, r, rep); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.ID, err))
		}
	}
	return rep, errors.Join(errs...)
}

// start는 새 요구사항의 spec PR을 열고 작성 세션을 돌린다.
func (n *Node) start(ctx context.Context, r core.Requirement, rep *Report) error {
	if bc, ok := n.WS.(BranchCleaner); ok {
		cleared, err := ClearMergedLeftover(ctx, bc, n.Hub, Branch(r.ID))
		if err != nil {
			return err
		}
		if cleared {
			rep.add("%s: 병합 후 남은 옛 브랜치 %s 정리", r.ID, Branch(r.ID))
		}
	}
	dir, _, cleanup, err := n.WS.Checkout(ctx, Branch(r.ID))
	if err != nil {
		return err
	}
	defer cleanup()

	// 세션 시작과 동시에 draft PR을 연다. 턴 한도로 끊겨도 PR과 브랜치는 남는다.
	url, err := n.Draft.Sync(ctx, n.draftSpec(dir, r))
	if err != nil {
		return err
	}
	num, err := github.NumberFromURL(url)
	if err != nil {
		return err
	}
	if err := n.Hub.EnsureLabel(ctx, github.ReqLabel(r.ID), "요구사항 "+r.ID); err != nil {
		return err
	}
	if err := n.Hub.AddPRLabel(ctx, num, github.ReqLabel(r.ID)); err != nil {
		return err
	}
	rep.add("%s: spec PR #%d 열림(draft), 작성 세션 시작", r.ID, num)

	qas, err := n.answered(ctx, r.ID)
	if err != nil {
		return err
	}
	return n.work(ctx, dir, num, r, WritePrompt(r, qas), rep)
}

func (n *Node) handlePR(ctx context.Context, cat *core.Catalog, pr github.PR, id string, rep *Report) error {
	req, ok := cat.Get(id)
	if !ok || (req.Status != core.Registered && req.Status != core.Reconfirm) {
		rep.add("%s: 카탈로그 상태가 대기 상태가 아님 — 건너뜀", id)
		return nil
	}
	comments, err := n.Hub.PRComments(ctx, pr.Number)
	if err != nil {
		return err
	}
	if github.NeedsHuman(comments, n.Cfg.TurnLimitEscalation) || TrailingFailedReviews(comments) >= n.Cfg.MaxReworkRounds {
		rep.add("%s: PR #%d 반복 실패 — need-human", id, pr.Number)
		if err := n.Hub.AddPRLabel(ctx, pr.Number, github.LabelNeedHuman); err != nil {
			return err
		}
		return n.Hub.CommentPR(ctx, pr.Number, "자동 재작업을 반복했지만 진전이 없어 사람 확인을 요청합니다(턴 한도 연속 중단 또는 리뷰 지적 반복).")
	}

	dir, _, cleanup, err := n.WS.Checkout(ctx, pr.Head)
	if err != nil {
		return err
	}
	defer cleanup()

	headCat, err := core.Load(filepath.Join(dir, CatalogFile))
	if err != nil {
		return err
	}
	qas, err := n.answered(ctx, id)
	if err != nil {
		return err
	}

	// 작성이 끝나지 않은 브랜치(확정 전이가 아직 적용되지 않음)는 이어서 작성한다.
	if hr, _ := headCat.Get(id); hr.Status != core.Confirmed {
		rep.add("%s: PR #%d 작성 미완료 — 이어서 작성", id, pr.Number)
		return n.work(ctx, dir, pr.Number, req, ContinuePrompt(req, qas), rep)
	}

	last, reviewed := LastReview(comments)
	switch {
	case !reviewed || last.SHA != pr.SHA:
		rep.add("%s: PR #%d 리뷰", id, pr.Number)
		return n.review(ctx, cat, headCat, dir, pr, req, qas, rep)
	case len(last.Blockers()) > 0:
		rep.add("%s: PR #%d 차단 지적 %d건 재작업", id, pr.Number, len(last.Blockers()))
		return n.work(ctx, dir, pr.Number, req, ReworkPrompt(req, qas, last.Blockers()), rep)
	default:
		rep.add("%s: PR #%d 게이트 통과 — 사람의 병합 대기", id, pr.Number)
		return nil
	}
}

// work는 작성·재작업·이어쓰기 세션을 돌리고 결과(질문, 확정 전이, push)를 반영한다.
func (n *Node) work(ctx context.Context, dir string, prNum int, r core.Requirement, prompt string, rep *Report) error {
	res, err := n.AI.Run(ctx, ai.Session{
		Dir: dir, Prompt: prompt, MaxTurns: n.Cfg.MaxTurns, Timeout: n.Cfg.SessionTimeout,
		Model: n.Cfg.Model, PluginDirs: n.Cfg.PluginDirs, PermissionMode: "acceptEdits",
		AllowedTools: []string{"Read", "Grep", "Glob", "Edit", "Write"},
	})
	if err != nil {
		return err
	}

	// 세션 결과를 PR에 기록한다(연속 중단 횟수와 토큰 비용 누적의 근거).
	marker := ""
	switch res.Outcome {
	case ai.Completed:
		marker = github.MarkerSessionOK
	case ai.TurnLimit, ai.Timeout:
		marker = github.MarkerTurnLimit
	}
	if err := n.Hub.CommentPR(ctx, prNum, fmt.Sprintf("작성 세션 %s · 비용 $%.2f\n\n%s", res.Outcome, res.CostUSD, marker)); err != nil {
		return err
	}
	rep.add("%s: 세션 %s ($%.2f)", r.ID, res.Outcome, res.CostUSD)

	q, err := TakeQuestion(dir)
	if err != nil {
		return err
	}
	switch {
	case q != "":
		if err := n.askHuman(ctx, r, prNum, q); err != nil {
			return err
		}
		rep.add("%s: 질문 이슈 발행 — 사람 답변 대기", r.ID)
	case res.Outcome == ai.Completed:
		// 확정 전이는 코드가 적용한다. 사람 승인은 이 PR의 병합이다.
		cat, err := core.Load(filepath.Join(dir, CatalogFile))
		if err != nil {
			return err
		}
		if err := ApplyConfirm(cat, r.ID); err != nil {
			return err
		}
		if err := cat.Save(filepath.Join(dir, CatalogFile)); err != nil {
			return err
		}
	}

	// 중단됐든 끝났든 작업물을 브랜치에 남긴다(WIP 커밋 + push).
	_, err = n.Draft.Sync(ctx, n.draftSpec(dir, r))
	return err
}

// review는 작성자와 분리된 세션으로 리뷰하고, 결정론 게이트 검사 결과를 합쳐 PR에 기록한다.
func (n *Node) review(ctx context.Context, base, head *core.Catalog, dir string, pr github.PR, r core.Requirement, qas []QA, rep *Report) error {
	res, err := n.AI.Run(ctx, ai.Session{
		Dir: dir, Prompt: ReviewPrompt(r, qas), MaxTurns: n.Cfg.ReviewMaxTurns, Timeout: n.Cfg.SessionTimeout,
		Model: n.Cfg.Model, PluginDirs: n.Cfg.PluginDirs, AllowedTools: []string{"Read", "Grep", "Glob"},
	})
	if err != nil {
		return err
	}
	if res.Outcome != ai.Completed {
		return fmt.Errorf("리뷰 세션이 완료되지 않음: %s", res.Outcome) // 지적 없음으로 취급하지 않고 다음 사이클에 재시도
	}
	findings, err := ParseFindings(res.Output)
	if err != nil {
		return err
	}
	for _, p := range CheckPR(base, head, r.ID, os.DirFS(dir)) {
		findings = append(findings, Finding{Where: "gate", Issue: p, Severity: SeverityBlocker})
	}

	if err := n.Hub.CommentPR(ctx, pr.Number, FormatReview(pr.SHA, findings, res.CostUSD)); err != nil {
		return err
	}
	if len(Blockers(findings)) > 0 { // note만 있으면 게이트는 통과한다
		// 이전 리뷰에서 통과했더라도 새 지적이 생겼으면 병합 가능 표시를 거둔다.
		_ = n.Hub.RemovePRLabel(ctx, pr.Number, LabelGatePassed) // 라벨이 없을 수도 있다
		return n.Hub.AddPRLabel(ctx, pr.Number, LabelNeedsRework)
	}
	if err := n.Hub.MarkReady(ctx, pr.Number); err != nil {
		return err
	}
	_ = n.Hub.RemovePRLabel(ctx, pr.Number, LabelNeedsRework) // 라벨이 없을 수도 있다
	return n.Hub.AddPRLabel(ctx, pr.Number, LabelGatePassed)
}

func (n *Node) askHuman(ctx context.Context, r core.Requirement, prNum int, question string) error {
	title, body, _ := strings.Cut(question, "\n")
	title = QuestionTitle(r.ID, title)
	if err := n.Hub.EnsureLabel(ctx, github.ReqLabel(r.ID), "요구사항 "+r.ID); err != nil {
		return err
	}
	url, err := n.Hub.CreateIssue(ctx, fmt.Sprintf("[질문] %s: %s", r.ID, title),
		fmt.Sprintf("%s\n\n---\n요구사항 `%s` · spec PR #%d\n답변을 코멘트로 남기고 이슈를 닫으면 다음 사이클에 작업이 재개됩니다.", strings.TrimSpace(body), r.ID, prNum),
		github.LabelQuestion, github.ReqLabel(r.ID))
	if err != nil {
		return err
	}
	return n.Hub.CommentPR(ctx, prNum, "사람의 판단이 필요해 질문 이슈를 올렸습니다: "+url+"\n답변(이슈 닫기) 전까지 이 PR은 멈춥니다.")
}

const (
	// 다른 요구사항의 답변은 프롬프트가 불어나지 않게 최근 것만, 각 항목을 잘라서 준다.
	maxOtherQA    = 20
	maxQARunes    = 1500
	maxOwnQARunes = 6000
)

func clip(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// CollectAnswers는 사람이 이미 답한(닫힌) 질문들이다. 이 요구사항의 것은 전부, 다른 요구사항의 것은 참고로 최근 일부만 준다.
// 다른 요구사항의 답변에는 프로젝트 전반의 결정(스택, 테스트 방식 등)이 들어 있어, CONVENTIONS.md가 병합되기 전에도
// 같은 질문이 반복되지 않게 한다.
// AnswerSource는 질문 이슈와 답변(코멘트)을 읽을 수 있는 저장소다. spec-drive와 dev 노드가 함께 쓴다.
type AnswerSource interface {
	ListIssues(ctx context.Context, state string, labels ...string) ([]github.Issue, error)
	IssueComments(ctx context.Context, number int) ([]string, error)
}

func CollectAnswers(ctx context.Context, src AnswerSource, id string) ([]QA, error) {
	closed, err := src.ListIssues(ctx, "closed", github.LabelQuestion)
	if err != nil {
		return nil, err
	}
	sort.Slice(closed, func(i, j int) bool { return closed[i].Number < closed[j].Number })
	var own, others []QA
	for _, is := range closed {
		req := github.ReqIDFromLabels(is.Labels)
		if req == "" {
			continue
		}
		cs, err := src.IssueComments(ctx, is.Number)
		if err != nil {
			return nil, err
		}
		if len(cs) == 0 {
			continue // 답 없이 닫힌 질문은 결정이 아니다
		}
		limit := maxQARunes
		if req == id {
			limit = maxOwnQARunes
		}
		qa := QA{Req: req, Question: clip(is.Title+"\n"+is.Body, limit)}
		for _, c := range cs {
			qa.Answers = append(qa.Answers, clip(c, limit))
		}
		if req == id {
			own = append(own, qa)
		} else {
			others = append(others, qa)
		}
	}
	if len(others) > maxOtherQA {
		others = others[len(others)-maxOtherQA:]
	}
	return append(own, others...), nil
}

func (n *Node) answered(ctx context.Context, id string) ([]QA, error) {
	return CollectAnswers(ctx, n.Hub, id)
}

func (n *Node) draftSpec(dir string, r core.Requirement) ai.DraftSpec {
	return ai.DraftSpec{
		Dir: dir, Branch: Branch(r.ID), Base: n.Cfg.Base,
		Title: fmt.Sprintf("[spec] %s %s", r.ID, r.Title),
		Body:  fmt.Sprintf("요구사항 `%s`의 계약·인수 조건·E2E 확정.\n병합하면 카탈로그에서 `confirmed`가 됩니다(사람 승인).", r.ID),
	}
}

// TakeQuestion은 세션이 남긴 질문 파일을 읽고 지운다(PR에 커밋되지 않게). dev 노드도 같은 규약을 쓴다.
func TakeQuestion(dir string) (string, error) {
	p := filepath.Join(dir, QuestionFile)
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := os.Remove(p); err != nil {
		return "", err
	}
	_ = os.Remove(filepath.Dir(p)) // 비어 있으면 제거
	return strings.TrimSpace(string(b)), nil
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

const maxTitleRunes = 80

// QuestionTitle은 세션이 쓴 질문 첫 줄을 이슈 제목으로 다듬는다.
// 세션이 스스로 붙인 "[질문]", "ID:", "ID 제목" 형태의 접두를 지우고(발행 시 코드가 "[질문] ID:"를 붙인다)
// 너무 길면 자른다.
func QuestionTitle(id, line string) string {
	t := strings.TrimSpace(strings.TrimLeft(line, "# "))
	for {
		before := t
		t = strings.TrimSpace(strings.TrimPrefix(t, "[질문]"))
		if rest, ok := strings.CutPrefix(t, id); ok && rest != "" {
			// ID 바로 뒤가 구분자(":", 공백, 대시류)일 때만 접두로 본다. "LOGIN-10" 같은 다른 ID는 건드리지 않는다.
			if c := rest[0]; c == ':' || c == ' ' || c == '-' && len(rest) > 1 && rest[1] == ' ' {
				t = strings.TrimSpace(strings.TrimLeft(rest, ": -"))
			}
		}
		if t == before {
			break
		}
	}
	if r := []rune(t); len(r) > maxTitleRunes {
		t = string(r[:maxTitleRunes-1]) + "…"
	}
	return t
}
