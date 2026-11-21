// graph는 자율 그래프 주도 개발의 실행 진입점이다.
//
//	graph status [-spec-root .] [-spec-repo o/n] [-dev-repo o/n] [-publish [-deciders a,b]] [-html FILE] [-pages-branch gh-pages]   파이프라인 현황(사람을 기다리는 것 우선), -publish 면 현황 이슈 갱신과 새 결정 알림
//	graph init workflow -dev-repo o/n [-fe-repo o/n] [-out FILE]   GitHub Actions 순환 워크플로우 생성
//	graph init notify -spec-repo o/n [-branch main] [-out FILE]    개발 저장소의 변경을 스펙 저장소 순환에 알리는 워크플로우 생성
//	graph init spec-check [-tool-ref v0.1.0] [-out FILE]        스펙 PR 검사(PR 가드) 호출 파일 생성
//	graph check spec-pr -root . -base origin/main [-head HEAD]   스펙 PR이 병합돼도 안전한지 결정론적으로 검사
//	graph run cycle -spec-root S -dev-root D [-nodes a,b] [-passes 4]   노드를 순서대로 돌리고 외부 상태가 바뀌었으면 같은 실행 안에서 한 패스 더(연속 패스)
//	graph run upstream [-repo o/n] [-root .] [-plan-dir plan]  기획서 변경을 카탈로그 PR로 반영
//	graph run spec-drive [-repo owner/name] [-root .]   스펙 저장소에서 spec-drive 한 사이클 실행
//	graph run dev -spec-root S -dev-root D [-spec-repo o/n] [-dev-repo o/n]   개발 저장소에서 dev 한 사이클 실행
//	graph run verify -spec-root S -dev-root D [-fe-repo o/n]   배포된 구현을 E2E로 검증하고 승격·버그 티켓
//	graph run audit -spec-root S -dev-root D   verified 요구사항의 회귀 검사와 논리 감사, 결함이면 버그 티켓·강등
//	graph catalog add -id ID -title T [-source f]...    요구사항 등록(upstream 노드 도입 전 수동 경로)
//	graph catalog depends -id ID [-on DEP]...           선행 요구사항 교체(-on 생략 시 비움, 확정 전 상태만)
//	graph catalog list                                  카탈로그 조회
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/adapters/localgo"
	"github.com/pdh9523/uroboros-graph/internal/ai"
	"github.com/pdh9523/uroboros-graph/internal/check"
	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/cycle"
	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/github"
	"github.com/pdh9523/uroboros-graph/internal/gitws"
	"github.com/pdh9523/uroboros-graph/internal/initcmd"
	"github.com/pdh9523/uroboros-graph/internal/nodes/audit"
	"github.com/pdh9523/uroboros-graph/internal/nodes/dev"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
	"github.com/pdh9523/uroboros-graph/internal/nodes/upstream"
	"github.com/pdh9523/uroboros-graph/internal/nodes/verify"
	"github.com/pdh9523/uroboros-graph/internal/status"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "오류:", err)
		os.Exit(1)
	}
}

func usage() error {
	return errors.New("사용법: graph run spec-drive | graph catalog add|list  (-h 로 옵션 확인)")
}

func run(ctx context.Context, args []string) error {
	if len(args) >= 1 && args[0] == "status" {
		return runStatus(ctx, args[1:])
	}
	if len(args) < 2 {
		return usage()
	}
	switch args[0] + " " + args[1] {
	case "init workflow":
		return initWorkflow(args[2:])
	case "init notify":
		return initNotify(args[2:])
	case "init spec-check":
		return initSpecCheck(args[2:])
	case "check spec-pr":
		return checkSpecPR(ctx, args[2:])
	case "run cycle":
		return runCycle(ctx, args[2:])
	case "run upstream":
		return runUpstream(ctx, args[2:])
	case "run spec-drive":
		return runSpecDrive(ctx, args[2:])
	case "run dev":
		return runDev(ctx, args[2:])
	case "run verify":
		return runVerify(ctx, args[2:])
	case "run audit":
		return runAudit(ctx, args[2:])
	case "catalog add":
		return catalogAdd(args[2:])
	case "catalog depends":
		return catalogDepends(args[2:])
	case "catalog list":
		return catalogList(args[2:])
	}
	return usage()
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func runStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	specRoot := fs.String("spec-root", ".", "스펙 저장소 클론 경로(카탈로그를 읽는다)")
	specRepo := fs.String("spec-repo", "", "스펙 저장소 owner/name (비우면 spec-root의 원격에서 추정)")
	devRepo := fs.String("dev-repo", "", "개발 저장소 owner/name (비우면 개발 저장소 현황은 생략)")
	specBase := fs.String("spec-base", "main", "스펙 저장소 기준 브랜치(카탈로그를 origin/<base>에서 읽는다)")
	publish := fs.Bool("publish", false, "스펙 저장소의 현황 이슈를 갱신하고 새로 생긴 결정을 코멘트로 알린다")
	decidersCSV := fs.String("deciders", "", "새 결정을 알릴 때 멘션할 GitHub 사용자명(쉼표로 구분, -publish 일 때)")
	htmlOut := fs.String("html", "", "정적 대시보드(HTML 한 장)를 이 파일로 쓴다. 외부 리소스가 없는 자급자족 파일이다")
	pagesBranch := fs.String("pages-branch", "", "정적 대시보드를 스펙 저장소의 이 브랜치(예: gh-pages)에 index.html 로 게시한다. 브랜치가 없으면 파일 하나만 가진 새 브랜치를 만든다. 비공개 저장소의 Pages 는 유료 플랜이 필요하다")
	if err := fs.Parse(args); err != nil {
		return err
	}
	deciders, err := status.ParseDeciders(*decidersCSV)
	if err != nil {
		return err
	}
	absSpec, err := filepath.Abs(*specRoot)
	if err != nil {
		return err
	}
	r := execx.OS{}
	if *specRepo == "" {
		if *specRepo, err = inferRepo(ctx, r, absSpec); err != nil {
			return fmt.Errorf("스펙 저장소를 추정하지 못했다(-spec-repo로 지정): %w", err)
		}
	}
	cat, err := status.LoadCatalog(ctx, r, absSpec, *specBase)
	if err != nil {
		return err
	}
	sources := []status.NamedSource{{Name: "스펙", Repo: *specRepo, Src: &github.Client{R: r, Repo: *specRepo}}}
	if *devRepo != "" {
		sources = append(sources, status.NamedSource{Name: "개발", Repo: *devRepo, Src: &github.Client{R: r, Repo: *devRepo}})
	}
	rep, err := status.Build(ctx, cat, sources...)
	if err != nil {
		return err
	}
	fmt.Print(rep.Markdown())
	if *pagesBranch != "" && !validPagesBranch(*pagesBranch) {
		return fmt.Errorf("-pages-branch 에 허용되지 않는 문자가 있다: %q", *pagesBranch)
	}
	if *htmlOut != "" || *pagesBranch != "" {
		if err := writeDashboard(ctx, r, rep, *specRepo, *devRepo, *htmlOut, *pagesBranch); err != nil {
			return err
		}
	}
	if *publish {
		// 표준 출력은 Actions 실행 요약에 붙으므로 갱신 결과는 표준 오류로 낸다.
		res, err := status.Publish(ctx, &github.Client{R: r, Repo: *specRepo}, rep, deciders)
		if err != nil {
			return err
		}
		switch {
		case res.Created:
			fmt.Fprintf(os.Stderr, "현황 이슈 #%d 생성\n", res.Number)
		case res.Updated:
			fmt.Fprintf(os.Stderr, "현황 이슈 #%d 갱신\n", res.Number)
		default:
			fmt.Fprintf(os.Stderr, "현황 이슈 #%d 변경 없음\n", res.Number)
		}
		if len(res.Notified) > 0 {
			fmt.Fprintf(os.Stderr, "새 결정 %d건 알림\n", len(res.Notified))
		}
	}
	return nil
}

var pagesBranchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// validPagesBranch 는 게시할 브랜치 이름이 안전한지 본다(API 경로에 그대로 들어간다).
func validPagesBranch(b string) bool {
	return pagesBranchRe.MatchString(b) && !strings.Contains(b, "..")
}

// writeDashboard 는 정적 대시보드를 만들어 파일로 쓰고, 지정했으면 스펙 저장소의 브랜치에 게시한다.
func writeDashboard(ctx context.Context, r execx.Runner, rep *status.Report, specRepo, devRepo, htmlOut, pagesBranch string) error {
	var tickets []github.Issue
	if devRepo != "" {
		ts, err := (&github.Client{R: r, Repo: devRepo}).ListIssues(ctx, "all", "ticket")
		if err != nil {
			return fmt.Errorf("개발 저장소 티켓 조회: %w", err)
		}
		tickets = ts
	}
	b, err := status.BuildDashboard(rep, tickets, status.DashOptions{Now: time.Now(), SpecRepo: specRepo, DevRepo: devRepo}).HTML()
	if err != nil {
		return err
	}
	if htmlOut != "" {
		if err := os.WriteFile(htmlOut, b, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "대시보드 %s 생성(%d바이트)\n", htmlOut, len(b))
	}
	if pagesBranch != "" {
		changed, err := (&github.Client{R: r, Repo: specRepo}).PublishFile(ctx, pagesBranch, "index.html", b, "chore: 대시보드 갱신", status.SameDashboard)
		if err != nil {
			return fmt.Errorf("대시보드 게시(%s): %w", pagesBranch, err)
		}
		if changed {
			fmt.Fprintf(os.Stderr, "대시보드를 %s 브랜치에 게시\n", pagesBranch)
		} else {
			fmt.Fprintf(os.Stderr, "대시보드 변경 없음(%s)\n", pagesBranch)
		}
	}
	return nil
}

func initWorkflow(args []string) error {
	fs := flag.NewFlagSet("init workflow", flag.ContinueOnError)
	devRepo := fs.String("dev-repo", "", "개발 저장소 owner/name (필수)")
	feRepo := fs.String("fe-repo", "", "프런트엔드 저장소 owner/name (비우면 API 통합 요청 이슈를 만들지 않는다)")
	toolRepo := fs.String("tool-repo", "pdh9523/uroboros-graph", "이 도구의 저장소")
	toolRef := fs.String("tool-ref", "main", "도구의 브랜치·태그(재현성을 위해 태그 고정을 권장)")
	cron := fs.String("cron", "7 * * * *", "실행 주기(cron)")
	planDir := fs.String("plan-dir", "plan", "기획서 디렉터리")
	base := fs.String("base", "main", "스펙 저장소 기본 브랜치(기획서를 push 하면 순환을 시작할 브랜치)")
	out := fs.String("out", ".github/workflows/uroboros.yml", "생성할 파일")
	force := fs.Bool("force", false, "이미 있는 파일을 덮어쓴다")
	if err := fs.Parse(args); err != nil {
		return err
	}
	y, err := initcmd.Render(initcmd.Params{DevRepo: *devRepo, FERepo: *feRepo, ToolRepo: *toolRepo, ToolRef: *toolRef, Cron: *cron, PlanDir: *planDir, Base: *base})
	if err != nil {
		return err
	}
	if _, err := os.Stat(*out); err == nil && !*force {
		return fmt.Errorf("%s 가 이미 있다(덮어쓰려면 -force)", *out)
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(*out, []byte(y), 0o644); err != nil {
		return err
	}
	fmt.Printf("생성: %s\n저장소 변수 UROBOROS_ENABLED=true 로 켜기 전에는 아무것도 실행되지 않는다(킬 스위치). 시크릿·권한은 docs/actions.md 를 본다.\n", *out)
	return nil
}

func initNotify(args []string) error {
	fs := flag.NewFlagSet("init notify", flag.ContinueOnError)
	specRepo := fs.String("spec-repo", "", "스펙 저장소 owner/name (필수)")
	branch := fs.String("branch", "main", "감시할 개발 저장소 브랜치")
	nodes := fs.String("nodes", initcmd.DevChangedNodes, "깨울 노드(쉼표로 구분)")
	out := fs.String("out", ".github/workflows/uroboros-notify.yml", "생성할 파일")
	force := fs.Bool("force", false, "이미 있는 파일을 덮어쓴다")
	if err := fs.Parse(args); err != nil {
		return err
	}
	y, err := initcmd.RenderNotify(initcmd.NotifyParams{SpecRepo: *specRepo, Branch: *branch, Nodes: *nodes})
	if err != nil {
		return err
	}
	if _, err := os.Stat(*out); err == nil && !*force {
		return fmt.Errorf("%s 가 이미 있다(덮어쓰려면 -force)", *out)
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(*out, []byte(y), 0o644); err != nil {
		return err
	}
	fmt.Printf("생성: %s\n개발 저장소에 시크릿 UROBOROS_TOKEN(스펙 저장소 contents 쓰기 권한)을 넣어야 동작한다. 스펙 저장소의 호출 파일은 `graph init workflow -force` 로 다시 만든다(repository_dispatch 트리거 포함). docs/actions.md 를 본다.\n", *out)
	return nil
}

func initSpecCheck(args []string) error {
	fs := flag.NewFlagSet("init spec-check", flag.ContinueOnError)
	toolRepo := fs.String("tool-repo", "pdh9523/uroboros-graph", "이 도구의 저장소")
	toolRef := fs.String("tool-ref", "main", "도구의 브랜치·태그(재현성을 위해 태그 고정을 권장)")
	out := fs.String("out", ".github/workflows/uroboros-spec-check.yml", "생성할 파일")
	force := fs.Bool("force", false, "이미 있는 파일을 덮어쓴다")
	if err := fs.Parse(args); err != nil {
		return err
	}
	y, err := initcmd.RenderSpecCheck(initcmd.SpecCheckParams{ToolRepo: *toolRepo, ToolRef: *toolRef})
	if err != nil {
		return err
	}
	if _, err := os.Stat(*out); err == nil && !*force {
		return fmt.Errorf("%s 가 이미 있다(덮어쓰려면 -force)", *out)
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(*out, []byte(y), 0o644); err != nil {
		return err
	}
	fmt.Printf("생성: %s\n스펙 저장소에 시크릿 UROBOROS_TOKEN 이 있어야 한다(도구 저장소를 내려받는 데 쓴다). 병합을 막으려면 브랜치 보호에서 이 검사(check)를 필수로 지정한다. docs/actions.md 를 본다.\n", *out)
	return nil
}

func checkSpecPR(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("check spec-pr", flag.ContinueOnError)
	root := fs.String("root", ".", "스펙 저장소 클론 경로(전체 이력이 필요하다)")
	base := fs.String("base", "origin/main", "병합 대상 브랜치(예: origin/main)")
	head := fs.String("head", "HEAD", "PR의 커밋")
	if err := fs.Parse(args); err != nil {
		return err
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	res, err := check.FromGit(ctx, execx.OS{}, abs, *base, *head)
	if err != nil {
		return err
	}
	fmt.Print(res.Summary())
	if !res.OK() {
		return errors.New("스펙 PR 검사 실패")
	}
	return nil
}

// cycleParams는 한 순환에서 노드들이 공유하는 설정이다.
type cycleParams struct {
	specRoot, devRoot, specRepo, devRepo, feRepo string
	planDir, model, requiredChecks               string
}

// nodeArgs는 노드마다 `graph run <노드>` 에 넘길 인자다. 워크플로우가 노드를 따로 실행하던 명령과 같다.
func (p cycleParams) nodeArgs() map[string][]string {
	verify := []string{"-spec-root", p.specRoot, "-dev-root", p.devRoot, "-spec-repo", p.specRepo, "-dev-repo", p.devRepo}
	if p.feRepo != "" { // 비어 있으면 API 통합 요청 이슈를 만들지 않는다
		verify = append(verify, "-fe-repo", p.feRepo)
	}
	verify = append(verify, "-model", p.model)
	return map[string][]string{
		"upstream":   {"-root", p.specRoot, "-repo", p.specRepo, "-plan-dir", p.planDir, "-model", p.model},
		"spec-drive": {"-root", p.specRoot, "-repo", p.specRepo, "-model", p.model},
		"dev": {"-spec-root", p.specRoot, "-dev-root", p.devRoot, "-spec-repo", p.specRepo, "-dev-repo", p.devRepo,
			"-required-checks", p.requiredChecks, "-model", p.model},
		"verify": verify,
		"audit": {"-spec-root", p.specRoot, "-dev-root", p.devRoot, "-spec-repo", p.specRepo, "-dev-repo", p.devRepo,
			"-model", p.model},
	}
}

func runCycle(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run cycle", flag.ContinueOnError)
	specRoot := fs.String("spec-root", ".", "스펙 저장소 클론 경로(병합 대상 브랜치 상태여야 한다)")
	devRoot := fs.String("dev-root", "", "개발 저장소 클론 경로(필수)")
	specRepo := fs.String("spec-repo", "", "스펙 저장소 owner/name (비우면 spec-root의 원격에서 추정)")
	devRepo := fs.String("dev-repo", "", "개발 저장소 owner/name (비우면 dev-root의 원격에서 추정)")
	feRepo := fs.String("fe-repo", "", "프런트엔드 저장소 owner/name (비우면 API 통합 요청 이슈를 만들지 않는다)")
	planDir := fs.String("plan-dir", "plan", "기획서 디렉터리")
	specBase := fs.String("spec-base", "main", "스펙 저장소 기본 브랜치")
	model := fs.String("model", "", "AI 세션 모델(비우면 기본값)")
	nodesCSV := fs.String("nodes", strings.Join(cycle.Canonical, ","), "실행할 노드(쉼표로 구분). 실행 순서는 항상 upstream → spec-drive → dev → verify → audit 이다")
	passes := fs.Int("passes", 4, "한 실행에서 최대 패스 수(1~10). 한 패스가 카탈로그·PR·이슈를 바꿨으면 같은 실행 안에서 한 패스 더 돈다. 1이면 한 번만 돈다")
	requiredChecks := fs.String("required-checks", "on", "dev 노드의 GitHub 필수 상태 검사 확인(on|off)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *devRoot == "" {
		return errors.New("-dev-root 가 필요하다")
	}
	if *passes < 1 || *passes > 10 {
		return fmt.Errorf("-passes 는 1~10 이어야 한다: %d", *passes)
	}
	names, err := cycle.ParseNodes(*nodesCSV)
	if err != nil {
		return err
	}
	absSpec, err := filepath.Abs(*specRoot)
	if err != nil {
		return err
	}
	absDev, err := filepath.Abs(*devRoot)
	if err != nil {
		return err
	}
	r := execx.OS{}
	if *specRepo == "" {
		if *specRepo, err = inferRepo(ctx, r, absSpec); err != nil {
			return fmt.Errorf("스펙 저장소를 추정하지 못했다(-spec-repo로 지정): %w", err)
		}
	}
	if *devRepo == "" {
		if *devRepo, err = inferRepo(ctx, r, absDev); err != nil {
			return fmt.Errorf("개발 저장소를 추정하지 못했다(-dev-repo로 지정): %w", err)
		}
	}

	params := cycleParams{specRoot: absSpec, devRoot: absDev, specRepo: *specRepo, devRepo: *devRepo, feRepo: *feRepo,
		planDir: *planDir, model: *model, requiredChecks: *requiredChecks}
	nodeArgs := params.nodeArgs()
	runners := map[string]func(context.Context, []string) error{
		"upstream": runUpstream, "spec-drive": runSpecDrive, "dev": runDev, "verify": runVerify, "audit": runAudit,
	}
	var nodes []cycle.Node
	for _, name := range names {
		name := name
		nodes = append(nodes, cycle.Node{Name: name, Run: func(ctx context.Context) error { return runners[name](ctx, nodeArgs[name]) }})
	}

	fingerprint := func(ctx context.Context) (string, error) {
		catalog := func(ctx context.Context) (*core.Catalog, error) {
			return status.LoadCatalog(ctx, r, absSpec, *specBase)
		}
		return cycle.WorldFingerprint(ctx, catalog,
			cycle.Repo{Name: *specRepo, Src: &github.Client{R: r, Repo: *specRepo}},
			cycle.Repo{Name: *devRepo, Src: &github.Client{R: r, Repo: *devRepo}})
	}
	_, err = cycle.Run(ctx, nodes, fingerprint, cycle.Options{MaxPasses: *passes, Out: os.Stdout})
	return err
}

func runUpstream(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run upstream", flag.ContinueOnError)
	root := fs.String("root", ".", "스펙 저장소 클론 경로(병합 대상 브랜치 상태여야 한다)")
	repo := fs.String("repo", "", "owner/name (비우면 root의 원격에서 추정)")
	base := fs.String("base", "main", "병합 대상 브랜치")
	planDir := fs.String("plan-dir", upstream.DefaultPlanDir, "기획서(화면 단위 .md)가 있는 디렉터리(root 기준)")
	maxTurns := fs.Int("max-turns", 100, "제안·재작업 세션 턴 한도")
	reviewTurns := fs.Int("review-max-turns", 30, "리뷰 세션 턴 한도")
	timeout := fs.Duration("session-timeout", 45*time.Minute, "세션 최대 실행 시간")
	model := fs.String("model", "", "세션 모델(비우면 기본값)")
	var pluginDirs multi
	fs.Var(&pluginDirs, "plugin-dir", "세션에 로드할 플러그인 경로(반복 가능)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	absRoot, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	r := execx.OS{}
	if *repo == "" {
		if *repo, err = inferRepo(ctx, r, absRoot); err != nil {
			return fmt.Errorf("저장소를 추정하지 못했다(-repo로 지정): %w", err)
		}
	}
	if err := syncRoot(ctx, r, absRoot, *base); err != nil {
		return err
	}

	hub := &github.Client{R: r, Repo: *repo}
	node := &upstream.Node{
		Cfg: upstream.Config{Root: absRoot, PlanDir: *planDir, Base: *base, MaxTurns: *maxTurns, ReviewMaxTurns: *reviewTurns,
			SessionTimeout: *timeout, Model: *model, PluginDirs: pluginDirs},
		Hub:   hub,
		AI:    &ai.Runner{R: r},
		WS:    &gitws.Worktrees{R: r, Repo: absRoot, Base: *base},
		Draft: &ai.DraftSyncer{R: r, PRs: hub},
	}
	fmt.Printf("upstream 시작: %s (root=%s, 기획서=%s/)\n", *repo, absRoot, *planDir)
	rep, err := node.Run(ctx)
	for _, a := range rep.Actions {
		fmt.Println(" •", a)
	}
	if len(rep.Actions) == 0 {
		fmt.Println(" • 할 일 없음")
	}
	return err
}

func runSpecDrive(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run spec-drive", flag.ContinueOnError)
	root := fs.String("root", ".", "스펙 저장소 클론 경로(병합 대상 브랜치 상태여야 한다)")
	repo := fs.String("repo", "", "owner/name (비우면 root의 원격에서 추정)")
	base := fs.String("base", "main", "병합 대상 브랜치")
	maxConc := fs.Int("max-concurrent", 3, "동시에 열려 있을 수 있는 spec PR 수")
	maxTurns := fs.Int("max-turns", 100, "작성·재작업 세션 턴 한도")
	reviewTurns := fs.Int("review-max-turns", 30, "리뷰 세션 턴 한도")
	timeout := fs.Duration("session-timeout", 45*time.Minute, "세션 최대 실행 시간")
	model := fs.String("model", "", "세션 모델(비우면 기본값)")
	var pluginDirs multi
	fs.Var(&pluginDirs, "plugin-dir", "세션에 로드할 플러그인 경로(반복 가능)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	absRoot, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	r := execx.OS{}
	if *repo == "" {
		out, err := execx.Ok(r.Run(ctx, execx.Cmd{Dir: absRoot, Name: "gh", Args: []string{"repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner"}}))
		if err != nil {
			return fmt.Errorf("저장소를 추정하지 못했다(-repo로 지정): %w", err)
		}
		*repo = strings.TrimSpace(out.Stdout)
	}
	if err := syncRoot(ctx, r, absRoot, *base); err != nil {
		return err
	}

	gh := &github.Client{R: r, Repo: *repo}
	node := &specdrive.Node{
		Cfg: specdrive.Config{
			Root: absRoot, Base: *base, MaxConcurrent: *maxConc, MaxTurns: *maxTurns, ReviewMaxTurns: *reviewTurns,
			SessionTimeout: *timeout, Model: *model, PluginDirs: pluginDirs,
		},
		Hub:   gh,
		AI:    &ai.Runner{R: r},
		WS:    &gitws.Worktrees{R: r, Repo: absRoot, Base: *base},
		Draft: &ai.DraftSyncer{R: r, PRs: gh},
	}

	fmt.Printf("spec-drive 시작: %s (root=%s)\n", *repo, absRoot)
	rep, err := node.Run(ctx)
	for _, a := range rep.Actions {
		fmt.Println(" •", a)
	}
	if len(rep.Actions) == 0 {
		fmt.Println(" • 할 일 없음")
	}
	return err
}

func runDev(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run dev", flag.ContinueOnError)
	specRoot := fs.String("spec-root", ".", "스펙 저장소 클론 경로(병합 대상 브랜치 상태여야 한다, 읽기 전용으로 쓴다)")
	devRoot := fs.String("dev-root", "", "개발 저장소 클론 경로(필수)")
	specRepo := fs.String("spec-repo", "", "스펙 저장소 owner/name (비우면 spec-root의 원격에서 추정)")
	devRepo := fs.String("dev-repo", "", "개발 저장소 owner/name (비우면 dev-root의 원격에서 추정)")
	specBase := fs.String("spec-base", "main", "스펙 저장소 병합 대상 브랜치")
	base := fs.String("base", "main", "개발 저장소 병합 대상 브랜치")
	maxConc := fs.Int("max-concurrent", 3, "동시에 열려 있을 수 있는 구현 PR 수")
	maxTurns := fs.Int("max-turns", 100, "구현·재작업 세션 턴 한도")
	reviewTurns := fs.Int("review-max-turns", 30, "리뷰 세션 턴 한도")
	timeout := fs.Duration("session-timeout", 45*time.Minute, "세션 최대 실행 시간")
	model := fs.String("model", "", "세션 모델(비우면 기본값)")
	var pluginDirs, tools multi
	fs.Var(&pluginDirs, "plugin-dir", "세션에 로드할 플러그인 경로(반복 가능)")
	fs.Var(&tools, "allow-tool", "구현 세션 허용 도구(반복 가능, 주면 기본값(Go)을 대체한다. 예: 'Bash(npm test:*)')")
	requiredChecks := fs.String("required-checks", "on", "GitHub 필수 상태 검사 확인: on(기본, 읽지 못하면 게이트를 열지 않고 오류) | off(확인하지 않는다. 필수 검사를 쓰지 않는 저장소용)")
	checksPath := fs.String("checks-config", "", "AI 리뷰 전에 코드가 직접 실행할 검사 설정(기본: <spec-root>/verify.json 의 checks, 파일이 없으면 검사 없음)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *devRoot == "" {
		return errors.New("-dev-root 가 필요하다")
	}
	if *requiredChecks != "on" && *requiredChecks != "off" {
		return fmt.Errorf("-required-checks 는 on 또는 off 여야 한다: %q", *requiredChecks)
	}
	absSpec, err := filepath.Abs(*specRoot)
	if err != nil {
		return err
	}
	absDev, err := filepath.Abs(*devRoot)
	if err != nil {
		return err
	}
	if *checksPath == "" {
		*checksPath = filepath.Join(absSpec, "verify.json")
	}
	checks, err := dev.LoadChecks(*checksPath)
	if err != nil {
		return fmt.Errorf("검사 설정: %w", err)
	}
	r := execx.OS{}
	if *specRepo == "" {
		if *specRepo, err = inferRepo(ctx, r, absSpec); err != nil {
			return fmt.Errorf("스펙 저장소를 추정하지 못했다(-spec-repo로 지정): %w", err)
		}
	}
	if *devRepo == "" {
		if *devRepo, err = inferRepo(ctx, r, absDev); err != nil {
			return fmt.Errorf("개발 저장소를 추정하지 못했다(-dev-repo로 지정): %w", err)
		}
	}
	if err := syncRoot(ctx, r, absSpec, *specBase); err != nil {
		return fmt.Errorf("스펙 저장소: %w", err)
	}
	if err := syncRoot(ctx, r, absDev, *base); err != nil {
		return fmt.Errorf("개발 저장소: %w", err)
	}

	specHub := &github.Client{R: r, Repo: *specRepo}
	devHub := &github.Client{R: r, Repo: *devRepo}
	node := &dev.Node{
		Cfg: dev.Config{
			SpecRoot: absSpec, SpecRepo: *specRepo, Base: *base, MaxConcurrent: *maxConc, MaxTurns: *maxTurns,
			ReviewMaxTurns: *reviewTurns, SessionTimeout: *timeout, Model: *model, PluginDirs: pluginDirs, AllowedTools: tools,
			Checks: checks, SkipRequiredChecks: *requiredChecks == "off",
		},
		Spec:  specHub,
		Dev:   devHub,
		AI:    &ai.Runner{R: r},
		WS:    &gitws.Worktrees{R: r, Repo: absDev, Base: *base},
		Draft: &ai.DraftSyncer{R: r, PRs: devHub},
		Exec:  r,
	}

	fmt.Printf("dev 시작: 스펙 %s · 개발 %s", *specRepo, *devRepo)
	if len(checks) > 0 {
		names := make([]string, len(checks))
		for i, c := range checks {
			names[i] = c.Name
		}
		fmt.Printf(" · 결정론적 검사: %s", strings.Join(names, ", "))
	}
	fmt.Println()
	rep, err := node.Run(ctx)
	for _, a := range rep.Actions {
		fmt.Println(" •", a)
	}
	if len(rep.Actions) == 0 {
		fmt.Println(" • 할 일 없음")
	}
	return err
}

func runVerify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run verify", flag.ContinueOnError)
	specRoot := fs.String("spec-root", ".", "스펙 저장소 클론 경로(병합 대상 브랜치 상태여야 한다)")
	devRoot := fs.String("dev-root", "", "개발 저장소 클론 경로(필수)")
	specRepo := fs.String("spec-repo", "", "스펙 저장소 owner/name (비우면 spec-root의 원격에서 추정)")
	devRepo := fs.String("dev-repo", "", "개발 저장소 owner/name (비우면 dev-root의 원격에서 추정)")
	feRepo := fs.String("fe-repo", "", "프런트엔드 저장소 owner/name (비우면 API 통합 요청 이슈를 만들지 않는다)")
	cfgPath := fs.String("verify-config", "", "배포·E2E 어댑터 설정(기본: <spec-root>/verify.json)")
	specBase := fs.String("spec-base", "main", "스펙 저장소 병합 대상 브랜치")
	base := fs.String("base", "main", "개발 저장소 병합 대상 브랜치(= 배포 브랜치)")
	analysisTurns := fs.Int("analysis-max-turns", 30, "실패 분석 세션 턴 한도")
	retries := fs.Int("e2e-retries", 1, "E2E가 실패했을 때 같은 리비전을 새 배포 환경에서 다시 돌리는 최대 횟수(0이면 재시도하지 않는다). 재시도에서 통과하면 간헐 실패로 기록하고 통과로 본다")
	timeout := fs.Duration("session-timeout", 20*time.Minute, "분석 세션 최대 실행 시간")
	model := fs.String("model", "", "분석 세션 모델(비우면 기본값)")
	var pluginDirs multi
	fs.Var(&pluginDirs, "plugin-dir", "분석 세션에 로드할 플러그인 경로(반복 가능)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *devRoot == "" {
		return errors.New("-dev-root 가 필요하다")
	}
	absSpec, err := filepath.Abs(*specRoot)
	if err != nil {
		return err
	}
	absDev, err := filepath.Abs(*devRoot)
	if err != nil {
		return err
	}
	if *cfgPath == "" {
		*cfgPath = filepath.Join(absSpec, "verify.json")
	}
	cfg, err := localgo.LoadConfig(*cfgPath)
	if err != nil {
		return fmt.Errorf("검증 어댑터 설정(%s): %w", *cfgPath, err)
	}
	r := execx.OS{}
	if *specRepo == "" {
		if *specRepo, err = inferRepo(ctx, r, absSpec); err != nil {
			return fmt.Errorf("스펙 저장소를 추정하지 못했다(-spec-repo로 지정): %w", err)
		}
	}
	if *devRepo == "" {
		if *devRepo, err = inferRepo(ctx, r, absDev); err != nil {
			return fmt.Errorf("개발 저장소를 추정하지 못했다(-dev-repo로 지정): %w", err)
		}
	}
	if err := syncRoot(ctx, r, absSpec, *specBase); err != nil {
		return fmt.Errorf("스펙 저장소: %w", err)
	}
	if err := syncRoot(ctx, r, absDev, *base); err != nil {
		return fmt.Errorf("개발 저장소: %w", err)
	}

	specHub := &github.Client{R: r, Repo: *specRepo}
	devHub := &github.Client{R: r, Repo: *devRepo}
	node := &verify.Node{
		Cfg: verify.Config{SpecRoot: absSpec, SpecRepo: *specRepo, Base: *specBase, AnalysisMaxTurns: *analysisTurns,
			SessionTimeout: *timeout, Model: *model, PluginDirs: pluginDirs, E2ERetries: *retries},
		Dev:       devHub,
		Spec:      specHub,
		Deploy:    &localgo.Deployer{R: r, DevRoot: absDev, Base: *base, Cfg: cfg},
		E2E:       &localgo.E2ERunner{R: r},
		Git:       &gitws.Ancestry{R: r, Repo: absDev},
		AI:        &ai.Runner{R: r},
		DevWS:     &gitws.Worktrees{R: r, Repo: absDev, Base: *base},
		SpecWS:    &gitws.Worktrees{R: r, Repo: absSpec, Base: *specBase},
		SpecDraft: &ai.DraftSyncer{R: r, PRs: specHub},
	}
	if *feRepo != "" { // 비어 있으면 nil 인터페이스로 둬야 한다(typed nil이면 FE 호출이 실행된다)
		node.FE = &github.Client{R: r, Repo: *feRepo}
	}

	fmt.Printf("verify 시작: 스펙 %s · 개발 %s\n", *specRepo, *devRepo)
	rep, err := node.Run(ctx)
	for _, a := range rep.Actions {
		fmt.Println(" •", a)
	}
	if len(rep.Actions) == 0 {
		fmt.Println(" • 할 일 없음")
	}
	return err
}

func runAudit(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run audit", flag.ContinueOnError)
	specRoot := fs.String("spec-root", ".", "스펙 저장소 클론 경로(병합 대상 브랜치 상태여야 한다)")
	devRoot := fs.String("dev-root", "", "개발 저장소 클론 경로(필수)")
	specRepo := fs.String("spec-repo", "", "스펙 저장소 owner/name (비우면 spec-root의 원격에서 추정)")
	devRepo := fs.String("dev-repo", "", "개발 저장소 owner/name (비우면 dev-root의 원격에서 추정)")
	cfgPath := fs.String("verify-config", "", "배포·E2E 어댑터 설정(기본: <spec-root>/verify.json)")
	specBase := fs.String("spec-base", "main", "스펙 저장소 병합 대상 브랜치")
	base := fs.String("base", "main", "개발 저장소 병합 대상 브랜치(= 배포 브랜치)")
	noLogic := fs.Bool("no-logic", false, "AI 논리 감사를 하지 않고 회귀 검사(E2E 재실행)만 한다")
	retries := fs.Int("e2e-retries", 1, "회귀 검사 E2E가 실패했을 때 같은 리비전을 새 배포 환경에서 다시 돌리는 최대 횟수(0이면 재시도하지 않는다). 재시도에서 통과하면 간헐 실패로 기록하고 통과로 본다")
	maxLogic := fs.Int("max-logic", 3, "한 사이클에서 논리 감사 세션을 돌리는 요구사항 수(비용 상한)")
	maxDefects := fs.Int("max-defects", 3, "한 사이클에서 결함으로 조치(티켓+강등)하는 요구사항 수")
	minInterval := fs.Duration("min-logic-interval", 20*time.Hour, "같은 요구사항을 논리 감사하는 최소 간격")
	maxAuditBugs := fs.Int("max-audit-bugs", 3, "요구사항당 감사가 발행할 수 있는 버그 티켓 수(넘으면 사람에게 묻는다)")
	maxTurns := fs.Int("max-turns", 40, "논리 감사 세션 턴 한도")
	timeout := fs.Duration("session-timeout", 20*time.Minute, "논리 감사 세션 최대 실행 시간")
	model := fs.String("model", "", "논리 감사 세션 모델(비우면 기본값)")
	var pluginDirs multi
	fs.Var(&pluginDirs, "plugin-dir", "논리 감사 세션에 로드할 플러그인 경로(반복 가능)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *devRoot == "" {
		return errors.New("-dev-root 가 필요하다")
	}
	absSpec, err := filepath.Abs(*specRoot)
	if err != nil {
		return err
	}
	absDev, err := filepath.Abs(*devRoot)
	if err != nil {
		return err
	}
	if *cfgPath == "" {
		*cfgPath = filepath.Join(absSpec, "verify.json")
	}
	cfg, err := localgo.LoadConfig(*cfgPath)
	if err != nil {
		return fmt.Errorf("검증 어댑터 설정(%s): %w", *cfgPath, err)
	}
	r := execx.OS{}
	if *specRepo == "" {
		if *specRepo, err = inferRepo(ctx, r, absSpec); err != nil {
			return fmt.Errorf("스펙 저장소를 추정하지 못했다(-spec-repo로 지정): %w", err)
		}
	}
	if *devRepo == "" {
		if *devRepo, err = inferRepo(ctx, r, absDev); err != nil {
			return fmt.Errorf("개발 저장소를 추정하지 못했다(-dev-repo로 지정): %w", err)
		}
	}
	if err := syncRoot(ctx, r, absSpec, *specBase); err != nil {
		return fmt.Errorf("스펙 저장소: %w", err)
	}
	if err := syncRoot(ctx, r, absDev, *base); err != nil {
		return fmt.Errorf("개발 저장소: %w", err)
	}

	specHub := &github.Client{R: r, Repo: *specRepo}
	devHub := &github.Client{R: r, Repo: *devRepo}
	node := &audit.Node{
		Cfg: audit.Config{SpecRoot: absSpec, SpecRepo: *specRepo, Base: *specBase, NoLogic: *noLogic, MaxLogic: *maxLogic,
			MaxDefects: *maxDefects, MinLogicInterval: *minInterval, MaxAuditBugs: *maxAuditBugs, MaxTurns: *maxTurns, E2ERetries: *retries,
			SessionTimeout: *timeout, Model: *model, PluginDirs: pluginDirs},
		Dev:       devHub,
		Spec:      specHub,
		Deploy:    &localgo.Deployer{R: r, DevRoot: absDev, Base: *base, Cfg: cfg},
		E2E:       &localgo.E2ERunner{R: r},
		AI:        &ai.Runner{R: r},
		DevWS:     &gitws.Worktrees{R: r, Repo: absDev, Base: *base},
		SpecWS:    &gitws.Worktrees{R: r, Repo: absSpec, Base: *specBase},
		SpecDraft: &ai.DraftSyncer{R: r, PRs: specHub},
	}

	fmt.Printf("audit 시작: 스펙 %s · 개발 %s\n", *specRepo, *devRepo)
	rep, err := node.Run(ctx)
	for _, a := range rep.Actions {
		fmt.Println(" •", a)
	}
	if len(rep.Actions) == 0 {
		fmt.Println(" • 할 일 없음")
	}
	return err
}

func inferRepo(ctx context.Context, r execx.Runner, root string) (string, error) {
	out, err := execx.Ok(r.Run(ctx, execx.Cmd{Dir: root, Name: "gh", Args: []string{"repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner"}}))
	return strings.TrimSpace(out.Stdout), err
}

// syncRoot는 root가 원격 base의 최신 상태인지 확인한다. 카탈로그의 기준은 병합된 base여야 한다.
func syncRoot(ctx context.Context, r execx.Runner, root, base string) error {
	git := func(args ...string) (string, error) {
		res, err := execx.Ok(r.Run(ctx, execx.Cmd{Dir: root, Name: "git", Args: args}))
		return strings.TrimSpace(res.Stdout), err
	}
	if _, err := git("fetch", "--quiet", "origin"); err != nil {
		return err
	}
	branch, err := git("rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	if branch != base {
		return fmt.Errorf("root가 %s 브랜치가 아니라 %s 이다", base, branch)
	}
	if st, _ := git("status", "--porcelain"); st != "" {
		return errors.New("root에 커밋되지 않은 변경이 있다")
	}
	if behind, err := git("rev-list", "--count", "HEAD..origin/"+base); err != nil {
		return err
	} else if behind != "0" {
		if _, err := git("merge", "--ff-only", "origin/"+base); err != nil {
			return fmt.Errorf("origin/%s 로 빨리감기하지 못했다: %w", base, err)
		}
	}
	if ahead, _ := git("rev-list", "--count", "origin/"+base+"..HEAD"); ahead != "0" {
		return fmt.Errorf("root에 아직 push되지 않은 커밋이 %s개 있다 — 카탈로그는 병합된 %s 기준이어야 한다", ahead, base)
	}
	return nil
}

func catalogAdd(args []string) error {
	fs := flag.NewFlagSet("catalog add", flag.ContinueOnError)
	root := fs.String("root", ".", "스펙 저장소 경로")
	id := fs.String("id", "", "요구사항 ID")
	title := fs.String("title", "", "제목")
	prio := fs.Int("priority", 100, "우선순위(작을수록 먼저)")
	var sources, deps multi
	fs.Var(&sources, "source", "근거 기획서 경로(반복 가능)")
	fs.Var(&deps, "depends", "선행 요구사항 ID(반복 가능)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == "" || *title == "" {
		return errors.New("-id 와 -title 이 필요하다")
	}
	path := filepath.Join(*root, specdrive.CatalogFile)
	c, err := core.Load(path)
	if errors.Is(err, os.ErrNotExist) {
		c = core.NewCatalog()
	} else if err != nil {
		return err
	}
	// 사람이 직접 등록하는 경로이므로 승인 주체는 사람이다.
	if err := c.Register(core.Requirement{ID: *id, Title: *title, Priority: *prio, DependsOn: deps, Sources: sources}, core.Upstream, core.Human); err != nil {
		return err
	}
	if err := c.Save(path); err != nil {
		return err
	}
	fmt.Printf("등록: %s (%s) → %s\n", *id, *title, path)
	return nil
}

func catalogDepends(args []string) error {
	fs := flag.NewFlagSet("catalog depends", flag.ContinueOnError)
	root := fs.String("root", ".", "스펙 저장소 경로")
	id := fs.String("id", "", "요구사항 ID")
	var on multi
	fs.Var(&on, "on", "선행 요구사항 ID(반복 가능, 생략하면 선행을 비운다)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == "" {
		return errors.New("-id 가 필요하다")
	}
	path := filepath.Join(*root, specdrive.CatalogFile)
	c, err := core.Load(path)
	if err != nil {
		return err
	}
	if err := c.SetDependsOn(*id, on); err != nil {
		return err
	}
	if err := c.Save(path); err != nil {
		return err
	}
	fmt.Printf("%s 의 선행: %v → %s\n", *id, []string(on), path)
	return nil
}

func catalogList(args []string) error {
	fs := flag.NewFlagSet("catalog list", flag.ContinueOnError)
	root := fs.String("root", ".", "스펙 저장소 경로")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := core.Load(filepath.Join(*root, specdrive.CatalogFile))
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c.Requirements, "", "  ")
	fmt.Println(string(b))
	return nil
}
