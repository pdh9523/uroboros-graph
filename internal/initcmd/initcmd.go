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

// Params는 워크플로우 생성 입력이다.
type Params struct {
	DevRepo  string // owner/name (필수)
	FERepo   string // owner/name (선택, 비우면 API 통합 요청 이슈를 만들지 않는다)
	ToolRepo string // 도구 저장소 owner/name
	ToolRef  string // 도구 저장소의 브랜치·태그(재현성을 위해 태그나 커밋 고정을 권장)
	Cron     string // 기본 매시간(정각을 피한 7분)
	PlanDir  string // 기획서 디렉터리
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
	if !repoRe.MatchString(p.DevRepo) {
		return "", fmt.Errorf("개발 저장소는 owner/name 형식이어야 한다: %q", p.DevRepo)
	}
	if p.FERepo != "" && !repoRe.MatchString(p.FERepo) {
		return "", fmt.Errorf("FE 저장소는 owner/name 형식이어야 한다: %q", p.FERepo)
	}
	if !repoRe.MatchString(p.ToolRepo) {
		return "", fmt.Errorf("도구 저장소는 owner/name 형식이어야 한다: %q", p.ToolRepo)
	}
	if strings.ContainsAny(p.ToolRef, " \t\n\"'$`@{}") || strings.ContainsAny(p.PlanDir, " \t\n\"'$`;&|") {
		return "", fmt.Errorf("ref·plan-dir에 공백이나 셸 특수문자가 있다")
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
		"DefaultNodes": defaultNodes, "PlanDir": p.PlanDir,
	})
	return b.String(), err
}
