package upstream

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/ai"
	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/github"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

const (
	LabelGatePassed  = specdrive.LabelGatePassed
	LabelNeedsRework = specdrive.LabelNeedsRework

	// markerAsked는 기획 질문으로 멈춘 세션이다. 답변 후 이어서 해야 하므로 '미완료'로 보되
	// 연속 턴 한도 카운트에는 넣지 않는다(질문 횟수 상한 없음).
	markerAsked = "<!-- uroboros:session-asked -->"
)

type Config struct {
	// Root는 병합 대상(main) 상태의 스펙 저장소 클론이다. 카탈로그와 기획서 변경 감지의 기준이다.
	Root string
	// PlanDir은 기획서(화면 단위 .md)가 있는 디렉터리다(root 기준, 기본 plan).
	PlanDir string
	Base    string

	MaxTurns            int
	ReviewMaxTurns      int
	SessionTimeout      time.Duration
	TurnLimitEscalation int
	// MaxReworkRounds는 연속으로 이 횟수만큼 차단 지적이나 제안 위반이 남으면 need-human으로 넘긴다.
	MaxReworkRounds int
	Model           string
	PluginDirs      []string
}

func (c Config) withDefaults() Config {
	if c.PlanDir == "" {
		c.PlanDir = DefaultPlanDir
	}
	if c.Base == "" {
		c.Base = "main"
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

// proposeTools는 제안 세션의 도구다. 제안 파일을 쓸 수 있고, 변경 내용을 읽기 위한 git 조회만 허용한다.
var proposeTools = []string{"Read", "Grep", "Glob", "Write", "Bash(git log:*)", "Bash(git diff:*)", "Bash(git show:*)"}

// reviewTools는 리뷰 세션의 읽기 전용 도구다.
var reviewTools = []string{"Read", "Grep", "Glob", "Bash(git log:*)", "Bash(git diff:*)", "Bash(git show:*)", "Bash(git status:*)"}

type Node struct {
	Cfg   Config
	Hub   specdrive.Hub
	AI    specdrive.Sessions
	WS    specdrive.Workspaces
	Draft specdrive.Syncer
}

type Report = specdrive.Report

func add(rep *Report, format string, a ...any) {
	rep.Actions = append(rep.Actions, fmt.Sprintf(format, a...))
}

// Run은 한 사이클을 수행한다. 카탈로그 PR은 한 번에 하나만 열려 있다(기준점이 하나이기 때문이다).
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
		LabelGatePassed: "리뷰·게이트 통과, 병합 대기", LabelNeedsRework: "리뷰 차단 지적 재작업 대기",
		github.ReqLabel(PseudoReq): "기획서 변경 반영(upstream)",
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
	questionOpen := github.Blocked(issues, nil)[PseudoReq]

	for i := range prs {
		if prs[i].Head != Branch {
			continue
		}
		pr := prs[i]
		switch {
		case questionOpen:
			add(rep, "카탈로그 PR #%d: 기획 질문 답변 대기 — 건너뜀", pr.Number)
		case hasLabel(pr.Labels, github.LabelNeedHuman):
			add(rep, "카탈로그 PR #%d: need-human — 건너뜀", pr.Number)
		default:
			return rep, n.handlePR(ctx, cat, pr, rep)
		}
		return rep, nil
	}

	// 열린 카탈로그 PR이 없다. 기획서가 바뀌었는지 해시로만 본다. 바뀐 것이 없으면 AI를 부르지 않는다.
	plans, err := HashPlans(cfg.Root, cfg.PlanDir)
	if err != nil {
		return rep, err
	}
	changes := cat.DiffSources(plans)
	if changes.Empty() {
		add(rep, "기획서 변경 없음 — AI 호출 없이 종료")
		return rep, nil
	}
	if questionOpen {
		add(rep, "기획 질문 답변 대기 — 새 카탈로그 PR을 시작하지 않음")
		return rep, nil
	}
	return rep, n.start(ctx, cat, changes, rep)
}

func (n *Node) start(ctx context.Context, cat *core.Catalog, changes core.SourceChanges, rep *Report) error {
	if bc, ok := n.WS.(specdrive.BranchCleaner); ok {
		cleared, err := specdrive.ClearMergedLeftover(ctx, bc, n.Hub, Branch)
		if err != nil {
			return err
		}
		if cleared {
			add(rep, "병합 후 남은 옛 브랜치 %s 정리", Branch)
		}
	}
	dir, _, cleanup, err := n.WS.Checkout(ctx, Branch)
	if err != nil {
		return err
	}
	defer cleanup()

	// 세션 시작과 동시에 draft PR을 연다. 턴 한도로 끊겨도 PR과 브랜치는 남는다.
	url, err := n.Draft.Sync(ctx, n.draftSpec(dir, changes))
	if err != nil {
		return err
	}
	num, err := github.NumberFromURL(url)
	if err != nil {
		return err
	}
	if err := n.Hub.AddPRLabel(ctx, num, github.ReqLabel(PseudoReq)); err != nil {
		return err
	}
	add(rep, "기획서 변경 %d건 감지 — 카탈로그 PR #%d 열림(draft), 제안 세션 시작", len(changes.Added)+len(changes.Changed)+len(changes.Removed), num)

	qas, err := specdrive.CollectAnswers(ctx, n.Hub, PseudoReq)
	if err != nil {
		return err
	}
	return n.work(ctx, dir, num, cat, qas, Feedback{}, rep)
}

func (n *Node) handlePR(ctx context.Context, cat *core.Catalog, pr github.PR, rep *Report) error {
	comments, err := n.Hub.PRComments(ctx, pr.Number)
	if err != nil {
		return err
	}
	if github.NeedsHuman(comments, n.Cfg.TurnLimitEscalation) ||
		specdrive.TrailingFailedReviews(comments) >= n.Cfg.MaxReworkRounds || TrailingProblems(comments) >= n.Cfg.MaxReworkRounds {
		add(rep, "카탈로그 PR #%d 반복 실패 — need-human", pr.Number)
		if err := n.Hub.AddPRLabel(ctx, pr.Number, github.LabelNeedHuman); err != nil {
			return err
		}
		return n.Hub.CommentPR(ctx, pr.Number, "자동 재작업을 반복했지만 진전이 없어 사람 확인을 요청합니다(턴 한도 연속 중단, 리뷰 차단 지적 또는 제안 검증 위반 반복).")
	}

	dir, _, cleanup, err := n.WS.Checkout(ctx, pr.Head)
	if err != nil {
		return err
	}
	defer cleanup()

	plans, err := HashPlans(dir, n.Cfg.PlanDir)
	if err != nil {
		return err
	}
	changes := cat.DiffSources(plans)
	if changes.Empty() {
		add(rep, "카탈로그 PR #%d: 기획서 변경이 사라졌다(되돌려짐) — PR을 닫아도 된다", pr.Number)
		return nil
	}
	headCat, err := core.Load(filepath.Join(dir, CatalogFile))
	if err != nil {
		return err
	}
	qas, err := specdrive.CollectAnswers(ctx, n.Hub, PseudoReq)
	if err != nil {
		return err
	}
	prev, problems, problemsNewer := lastState(comments)
	last, reviewed := specdrive.LastReview(comments)

	// 제안이 적용됐다 = 브랜치 카탈로그의 기준점이 실제 기획서 해시와 같다. 이것이 '작성 완료'의 기준이다.
	// 첫 세션이 중단됐거나 질문 답변 후이거나 제안이 거부됐거나 PR이 열린 뒤 기획서가 또 바뀌면 아직 적용되지 않은 것이다.
	applied := SameHashes(headCat.SourceHashes, plans)

	switch {
	case !applied:
		add(rep, "카탈로그 PR #%d: 제안이 아직 적용되지 않음 — 이어서 제안", pr.Number)
		fb := Feedback{Previous: prev}
		if problemsNewer {
			fb.Problems = problems
		}
		return n.work(ctx, dir, pr.Number, cat, qas, fb, rep)
	case !reviewed || last.SHA != pr.SHA:
		add(rep, "카탈로그 PR #%d: 리뷰", pr.Number)
		return n.review(ctx, dir, cat, headCat, plans, changes, pr, qas)
	case len(last.Blockers()) > 0:
		add(rep, "카탈로그 PR #%d: 차단 지적 %d건 재작업", pr.Number, len(last.Blockers()))
		return n.work(ctx, dir, pr.Number, cat, qas, Feedback{Previous: prev, Blockers: last.Blockers()}, rep)
	default:
		add(rep, "카탈로그 PR #%d: 리뷰·게이트 통과 — 사람의 병합 대기", pr.Number)
		return nil
	}
}

// work는 제안 세션을 돌리고 결과(질문, 제안 적용 또는 위반, push)를 반영한다.
// 카탈로그는 AI가 쓰지 않는다. 세션이 쓴 제안을 코드가 병합 대상의 카탈로그 위에 검증해 적용한다.
func (n *Node) work(ctx context.Context, dir string, prNum int, base *core.Catalog, qas []specdrive.QA, fb Feedback, rep *Report) error {
	plans, err := HashPlans(dir, n.Cfg.PlanDir)
	if err != nil {
		return err
	}
	changes := base.DiffSources(plans)

	res, err := n.AI.Run(ctx, ai.Session{
		Dir: dir, Prompt: ProposePrompt(base, changes, n.Cfg.PlanDir, qas, fb), MaxTurns: n.Cfg.MaxTurns, Timeout: n.Cfg.SessionTimeout,
		Model: n.Cfg.Model, PluginDirs: n.Cfg.PluginDirs, PermissionMode: "acceptEdits", AllowedTools: proposeTools,
	})
	if err != nil {
		return err
	}
	q, err := specdrive.TakeQuestion(dir)
	if err != nil {
		return err
	}
	prop, found, perr := takeProposal(dir)

	marker := ""
	switch {
	case q != "":
		marker = markerAsked
	case res.Outcome == ai.Completed:
		marker = github.MarkerSessionOK
	case res.Outcome == ai.TurnLimit || res.Outcome == ai.Timeout:
		marker = github.MarkerTurnLimit
	}
	if err := n.Hub.CommentPR(ctx, prNum, fmt.Sprintf("제안 세션 %s · 비용 $%.2f\n\n%s", res.Outcome, res.CostUSD, marker)); err != nil {
		return err
	}
	add(rep, "제안 세션 %s ($%.2f)", res.Outcome, res.CostUSD)

	switch {
	case q != "":
		if err := n.askHuman(ctx, prNum, q); err != nil {
			return err
		}
		add(rep, "기획 질문 이슈 발행 — 사람 답변 대기")
	case perr != nil:
		if err := n.Hub.CommentPR(ctx, prNum, FormatProblems([]string{perr.Error()})); err != nil {
			return err
		}
		add(rep, "제안 파일을 읽지 못함: %v", perr)
	case found:
		newCat, problems := Apply(base, prop, plans, changes)
		if len(problems) > 0 {
			if err := n.Hub.CommentPR(ctx, prNum, FormatProblems(problems)); err != nil {
				return err
			}
			add(rep, "제안이 검증에서 거부됨(%d건)", len(problems))
			break
		}
		if err := newCat.Save(filepath.Join(dir, CatalogFile)); err != nil {
			return err
		}
		if err := n.Hub.CommentPR(ctx, prNum, FormatProposal(prop, changes)); err != nil {
			return err
		}
		add(rep, "제안 적용: 등록 %d · 수정 %d · 강등 %d · 폐기 %d · 영향 없음 %d", len(prop.Register), len(prop.Update), len(prop.Demote), len(prop.Deprecate), len(prop.Keep))
	case res.Outcome == ai.Completed:
		if err := n.Hub.CommentPR(ctx, prNum, FormatProblems([]string{"세션이 끝났지만 제안 파일(" + ProposalFile + ")도 질문도 남기지 않았다"})); err != nil {
			return err
		}
	}

	// 중단됐든 끝났든 작업물을 브랜치에 남긴다(WIP 커밋 + push).
	_, err = n.Draft.Sync(ctx, n.draftSpec(dir, changes))
	return err
}

// review는 작성자와 분리된 읽기 전용 세션이 기획서 원문과 카탈로그 변경을 대조하고, 결정론 게이트 검사를 합친다.
func (n *Node) review(ctx context.Context, dir string, base, head *core.Catalog, plans map[string]string, changes core.SourceChanges, pr github.PR, qas []specdrive.QA) error {
	res, err := n.AI.Run(ctx, ai.Session{
		Dir: dir, Prompt: ReviewPrompt(base, changes, n.Cfg.PlanDir, n.Cfg.Base, qas), MaxTurns: n.Cfg.ReviewMaxTurns, Timeout: n.Cfg.SessionTimeout,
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
	for _, p := range CheckPR(base, head, plans) {
		findings = append(findings, specdrive.Finding{Where: "gate", Issue: p, Severity: specdrive.SeverityBlocker})
	}
	if err := n.Hub.CommentPR(ctx, pr.Number, specdrive.FormatReview(pr.SHA, findings, res.CostUSD)); err != nil {
		return err
	}
	if len(specdrive.Blockers(findings)) > 0 {
		_ = n.Hub.RemovePRLabel(ctx, pr.Number, LabelGatePassed)
		return n.Hub.AddPRLabel(ctx, pr.Number, LabelNeedsRework)
	}
	if err := n.Hub.MarkReady(ctx, pr.Number); err != nil {
		return err
	}
	_ = n.Hub.RemovePRLabel(ctx, pr.Number, LabelNeedsRework)
	return n.Hub.AddPRLabel(ctx, pr.Number, LabelGatePassed)
}

func (n *Node) askHuman(ctx context.Context, prNum int, question string) error {
	title, body, _ := strings.Cut(question, "\n")
	title = specdrive.QuestionTitle(PseudoReq, title)
	url, err := n.Hub.CreateIssue(ctx, "[질문] 기획서 반영: "+title,
		fmt.Sprintf("%s\n\n---\n기획서 변경을 카탈로그에 반영하는 중 발견한 질문 · 카탈로그 PR #%d\n답변을 코멘트로 남기고 이슈를 닫으면 다음 사이클에 제안이 재개됩니다.", strings.TrimSpace(body), prNum),
		github.LabelQuestion, github.ReqLabel(PseudoReq))
	if err != nil {
		return err
	}
	return n.Hub.CommentPR(ctx, prNum, "기획 의도를 확정할 수 없어 질문 이슈를 올렸습니다: "+url+"\n답변(이슈 닫기) 전까지 이 PR은 멈춥니다.")
}

func (n *Node) draftSpec(dir string, changes core.SourceChanges) ai.DraftSpec {
	return ai.DraftSpec{
		Dir: dir, Branch: Branch, Base: n.Cfg.Base,
		Title: "[catalog] 기획서 변경 반영",
		Body: fmt.Sprintf("기획서 변경을 요구사항 카탈로그에 반영합니다(추가 %d · 변경 %d · 삭제 %d).\n"+
			"병합하면 `catalog.json`의 기획서 해시가 새 변경 감지 기준점이 됩니다. 이 PR은 사람의 승인입니다.", len(changes.Added), len(changes.Changed), len(changes.Removed)),
		CommitMessage: "chore: 카탈로그에 기획서 변경 반영",
	}
}

// takeProposal은 세션이 쓴 제안 파일을 읽고 지운다(PR에 커밋되지 않게). 없으면 found=false.
func takeProposal(dir string) (Proposal, bool, error) {
	p := filepath.Join(dir, ProposalFile)
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return Proposal{}, false, nil
	}
	if err != nil {
		return Proposal{}, false, err
	}
	if err := os.Remove(p); err != nil {
		return Proposal{}, false, err
	}
	_ = os.Remove(filepath.Dir(p))
	prop, err := ParseProposal(b)
	if err != nil {
		return Proposal{}, false, err
	}
	return prop, true, nil
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}
