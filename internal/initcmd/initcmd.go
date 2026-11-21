// Package initcmd는 대상 프로젝트에 설치할 GitHub Actions 호출 파일을 생성한다.
// 순환 로직은 도구 저장소의 재사용 워크플로우(.github/workflows/cycle.yml)에 있다.
package initcmd

import (
	"bytes"
	_ "embed"
	"fmt"
	"regexp"
	"strings"
	"text/template"
)

//go:embed workflow.yml.tmpl
var workflowTmpl string

//go:embed notify.yml.tmpl
var notifyTmpl string

//go:embed spec-check.yml.tmpl
var specCheckTmpl string

// EventType은 개발 저장소의 알림 워크플로우가 스펙 저장소에 보내는 repository_dispatch 이벤트 종류다.
// 호출 파일과 알림 워크플로우가 같은 값을 써야 한다.
const EventType = "uroboros-dev-changed"

// DevChangedNodes는 개발 저장소가 바뀌었을 때 깨울 노드다. 기획서·스펙은 바뀌지 않았으므로 upstream·spec-drive는 제외한다.
const DevChangedNodes = "dev,verify,audit"

// Params는 워크플로우 생성 입력이다.
type Params struct {
	DevRepo  string // owner/name (필수)
	FERepo   string // owner/name (선택, 비우면 API 통합 요청 이슈를 만들지 않는다)
	ToolRepo string // 도구 저장소 owner/name
	ToolRef  string // 도구 저장소의 브랜치·태그(재현성을 위해 태그나 커밋 고정을 권장)
	Cron     string // 기본 매시간(정각을 피한 7분)
	PlanDir  string // 기획서 디렉터리
	Base     string // 스펙 저장소의 기본 브랜치(기획서 push 로 순환을 시작할 브랜치, 기본 main)
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// 수동 실행의 기본 노드. 재사용 워크플로우(.github/workflows/cycle.yml)의 기본값과 같아야 한다.
const defaultNodes = "upstream,spec-drive,dev,verify,audit"

// Render는 파라미터를 검증하고 워크플로우 YAML을 만든다.
func Render(p Params) (string, error) {
	if p.ToolRepo == "" {
		p.ToolRepo = "pdh9523/uroboros-graph"
	}
	if p.ToolRef == "" {
		p.ToolRef = "main"
	}
	if p.Cron == "" {
		p.Cron = "7 * * * *"
	}
	if p.PlanDir == "" {
		p.PlanDir = "plan"
	}
	if p.Base == "" {
		p.Base = "main"
	}
	if !repoRe.MatchString(p.DevRepo) {
		return "", fmt.Errorf("개발 저장소는 owner/name 형식이어야 한다: %q", p.DevRepo)
	}
	if p.FERepo != "" && !repoRe.MatchString(p.FERepo) {
		return "", fmt.Errorf("FE 저장소는 owner/name 형식이어야 한다: %q", p.FERepo)
	}
	if !repoRe.MatchString(p.ToolRepo) {
		return "", fmt.Errorf("도구 저장소는 owner/name 형식이어야 한다: %q", p.ToolRepo)
	}
	if strings.ContainsAny(p.ToolRef, " \t\n\"'$`@{}") || strings.ContainsAny(p.PlanDir, " \t\n\"'$`;&|\\") {
		return "", fmt.Errorf("ref·plan-dir에 공백이나 셸 특수문자가 있다")
	}
	if !branchRe.MatchString(p.Base) {
		return "", fmt.Errorf("브랜치 이름에 허용되지 않는 문자가 있다: %q", p.Base)
	}
	if len(strings.Fields(p.Cron)) != 5 || strings.ContainsAny(p.Cron, "\"\n") {
		return "", fmt.Errorf("cron은 5개 필드여야 한다: %q", p.Cron)
	}

	tmpl, err := template.New("workflow").Delims("[[", "]]").Parse(workflowTmpl)
	if err != nil {
		return "", err
	}
	feRepo := p.FERepo
	if feRepo == "" {
		feRepo = `""`
	}
	var b bytes.Buffer
	err = tmpl.Execute(&b, map[string]any{
		"Cron": p.Cron, "DevRepo": p.DevRepo, "FERepo": feRepo, "ToolRepo": p.ToolRepo, "ToolRef": p.ToolRef,
		"DefaultNodes": defaultNodes, "PlanDir": p.PlanDir, "EventType": EventType, "Base": p.Base,
	})
	return b.String(), err
}

// NotifyParams는 개발 저장소에 설치할 알림 워크플로우 생성 입력이다.
type NotifyParams struct {
	SpecRepo string // owner/name (필수)
	Branch   string // 감시할 개발 저장소 브랜치(기본 main)
	Nodes    string // 깨울 노드(쉼표로 구분, 기본 dev,verify,audit)
}

var (
	branchRe = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)
	nodesRe  = regexp.MustCompile(`^[a-z-]+(,[a-z-]+)*$`)
)

// RenderNotify는 개발 저장소의 변경을 스펙 저장소에 알리는 워크플로우 YAML을 만든다.
func RenderNotify(p NotifyParams) (string, error) {
	if p.Branch == "" {
		p.Branch = "main"
	}
	if p.Nodes == "" {
		p.Nodes = DevChangedNodes
	}
	if !repoRe.MatchString(p.SpecRepo) {
		return "", fmt.Errorf("스펙 저장소는 owner/name 형식이어야 한다: %q", p.SpecRepo)
	}
	if !branchRe.MatchString(p.Branch) {
		return "", fmt.Errorf("브랜치 이름에 허용되지 않는 문자가 있다: %q", p.Branch)
	}
	if !nodesRe.MatchString(p.Nodes) {
		return "", fmt.Errorf("노드는 쉼표로 구분한 이름이어야 한다(공백 없이): %q", p.Nodes)
	}
	tmpl, err := template.New("notify").Delims("[[", "]]").Parse(notifyTmpl)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	err = tmpl.Execute(&b, map[string]any{"SpecRepo": p.SpecRepo, "Branch": p.Branch, "Nodes": p.Nodes, "EventType": EventType})
	return b.String(), err
}

// SpecCheckParams는 스펙 저장소에 설치할 스펙 PR 검사 호출 파일 생성 입력이다.
type SpecCheckParams struct {
	ToolRepo string // 도구 저장소 owner/name
	ToolRef  string // 도구 저장소의 브랜치·태그
}

// RenderSpecCheck는 스펙 PR 검사(graph check spec-pr)를 부르는 호출 파일 YAML을 만든다.
func RenderSpecCheck(p SpecCheckParams) (string, error) {
	if p.ToolRepo == "" {
		p.ToolRepo = "pdh9523/uroboros-graph"
	}
	if p.ToolRef == "" {
		p.ToolRef = "main"
	}
	if !repoRe.MatchString(p.ToolRepo) {
		return "", fmt.Errorf("도구 저장소는 owner/name 형식이어야 한다: %q", p.ToolRepo)
	}
	if strings.ContainsAny(p.ToolRef, " \t\n\"'$`@{}") {
		return "", fmt.Errorf("ref에 공백이나 셸 특수문자가 있다")
	}
	tmpl, err := template.New("spec-check").Delims("[[", "]]").Parse(specCheckTmpl)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	err = tmpl.Execute(&b, map[string]any{"ToolRepo": p.ToolRepo, "ToolRef": p.ToolRef})
	return b.String(), err
}
