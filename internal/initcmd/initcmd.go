// Package initcmd는 대상 프로젝트에 설치할 GitHub Actions 워크플로우를 생성한다.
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

type node struct{ Name, Command string }

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// 노드 실행 순서. 앞 노드의 산출물(PR 병합 등)은 사람이 결정한 뒤 다음 순환에서 이어지므로 한 순환 안에서는 이 순서로 충분하다.
func nodes(p Params) []node {
	verify := `./graph run verify -spec-root spec -dev-root dev -spec-repo "$SPEC_REPO" -dev-repo "$DEV_REPO"`
	if p.FERepo != "" {
		verify += ` -fe-repo "$FE_REPO"`
	}
	verify += ` -model "$MODEL"`
	return []node{
		{"upstream", fmt.Sprintf(`./graph run upstream -root spec -repo "$SPEC_REPO" -plan-dir %s -model "$MODEL"`, p.PlanDir)},
		{"spec-drive", `./graph run spec-drive -root spec -repo "$SPEC_REPO" -model "$MODEL"`},
		{"dev", `./graph run dev -spec-root spec -dev-root dev -spec-repo "$SPEC_REPO" -dev-repo "$DEV_REPO" -model "$MODEL"`},
		{"verify", verify},
	}
}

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
	if strings.ContainsAny(p.ToolRef, " \t\n\"'$`") || strings.ContainsAny(p.PlanDir, " \t\n\"'$`;&|") {
		return "", fmt.Errorf("ref·plan-dir에 공백이나 셸 특수문자가 있다")
	}
	if len(strings.Fields(p.Cron)) != 5 || strings.ContainsAny(p.Cron, "\"\n") {
		return "", fmt.Errorf("cron은 5개 필드여야 한다: %q", p.Cron)
	}

	ns := nodes(p)
	names := make([]string, len(ns))
	for i, n := range ns {
		names[i] = n.Name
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
		"DefaultNodes": strings.Join(names, ","), "Nodes": ns,
	})
	return b.String(), err
}
