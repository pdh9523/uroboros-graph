package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/nodes/dev"
)

// 결함 종류. 구현이 계약과 다르면 code-defect, 스펙 자체의 모순·공백이면 spec-defect다.
const (
	KindCode = "code-defect"
	KindSpec = "spec-defect"
)

// Finding은 감사 세션이 보고한 결함 하나다.
type Finding struct {
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// Scenario는 결함을 재현하는 구체적인 입력과 기대·실제 결과다. 추측성 지적을 걸러내는 장치다.
	Scenario string `json:"scenario"`
	// Evidence는 "경로:줄" 형식의 근거다. 코드가 실제 파일과 줄 범위를 확인한다.
	Evidence []string `json:"evidence"`
}

// Result는 감사 세션의 결과다.
type Result struct {
	Verdict  string    `json:"verdict"` // "ok" | "defects"
	Findings []Finding `json:"findings"`
}

var fenceRe = regexp.MustCompile("(?s)```json\\s*(.*?)```")

// ParseResult는 세션 출력의 마지막 ```json 블록을 읽는다. 알 수 없는 필드와 모순된 판정은 거부한다.
func ParseResult(output string) (Result, error) {
	ms := fenceRe.FindAllStringSubmatch(output, -1)
	if len(ms) == 0 {
		return Result{}, fmt.Errorf("감사 출력에 ```json 블록이 없다")
	}
	var r Result
	dec := json.NewDecoder(bytes.NewReader([]byte(ms[len(ms)-1][1])))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Result{}, fmt.Errorf("감사 JSON 파싱 실패: %w", err)
	}
	switch r.Verdict {
	case "ok":
		if len(r.Findings) > 0 {
			return Result{}, fmt.Errorf("판정이 ok인데 결함이 있다")
		}
	case "defects":
		if len(r.Findings) == 0 {
			return Result{}, fmt.Errorf("판정이 defects인데 결함이 없다")
		}
	default:
		return Result{}, fmt.Errorf("알 수 없는 판정: %q", r.Verdict)
	}
	return r, nil
}

var evidenceRe = regexp.MustCompile(`^(.+?):(\d+)(?:-\d+)?$`)

// Validate는 결함이 조치할 만큼 구체적인지 확인한다. 이 검사를 통과한 결함만 조치한다.
//   - 종류가 알려진 것이고 제목·설명·재현 시나리오가 있어야 한다.
//   - 근거 중 최소 하나는 worktree 안에 실제로 있는 파일의 실제 줄이어야 한다(스펙 스냅샷은 근거가 아니다).
//
// 확인된 근거만 남긴 사본을 돌려준다.
func (f Finding) Validate(dir string) (Finding, error) {
	if f.Kind != KindCode && f.Kind != KindSpec {
		return f, fmt.Errorf("알 수 없는 종류 %q", f.Kind)
	}
	if strings.TrimSpace(f.Title) == "" || strings.TrimSpace(f.Description) == "" {
		return f, fmt.Errorf("제목·설명이 비어 있다")
	}
	if strings.TrimSpace(f.Scenario) == "" {
		return f, fmt.Errorf("재현 시나리오가 없다(추측성 지적은 조치하지 않는다)")
	}
	var ok []string
	for _, e := range f.Evidence {
		if evidenceExists(dir, strings.TrimSpace(e)) {
			ok = append(ok, strings.TrimSpace(e))
		}
	}
	if len(ok) == 0 {
		return f, fmt.Errorf("확인되는 근거(경로:줄)가 없다: %v", f.Evidence)
	}
	f.Evidence = ok
	return f, nil
}

func evidenceExists(dir, e string) bool {
	m := evidenceRe.FindStringSubmatch(e)
	if m == nil {
		return false
	}
	rel := filepath.Clean(filepath.FromSlash(m[1]))
	if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		rel == ".uroboros" || strings.HasPrefix(rel, ".uroboros"+string(filepath.Separator)) {
		return false
	}
	line, err := strconv.Atoi(m[2])
	if err != nil || line < 1 {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		return false
	}
	return line <= bytes.Count(b, []byte("\n"))+1
}

// AuditPrompt는 검증을 통과한 요구사항의 구현을 계약과 대조하는 읽기 전용 세션의 프롬프트다.
func AuditPrompt(r core.Requirement, rev string) string {
	return fmt.Sprintf(`너는 이미 E2E 검증을 통과한 구현을 계약과 대조해 감사하는 엔지니어다. 파일을 수정하지 않는다.

## 요구사항
- ID: %s
- 제목: %s
- 감사하는 리비전: %s

## 스펙(읽기 전용 스냅샷)
- %s/specs/%s/contract.md
- %s/specs/%s/acceptance.md
- %s/specs/%s/e2e/ (이미 통과한 테스트)
- %s/CONVENTIONS.md (있으면)
- %s/specs/ 아래의 다른 요구사항 스펙(모순 확인용, 있으면)

## 찾는 것
E2E가 통과했으므로 **E2E가 확인하지 않는 곳**을 본다.
- 인수 조건을 만족하지 못하는 경로(오류·경계·동시성·만료 같은 분기)
- 계약과 실제 응답·오류 코드·헤더의 불일치
- 스펙에 없는 동작 변경, 다른 요구사항 스펙과의 모순

## 규칙
- **확실한 결함만** 보고한다. 추측, 스타일, 취향, "이렇게 하면 더 좋다"는 보고하지 않는다. 결함이 없으면 그렇다고 한다.
- 결함마다 **재현 시나리오**(구체적 입력, 계약상 기대, 코드가 실제로 하는 것)와 **근거 "경로:줄"**(이 저장소의 코드 위치, 스냅샷 경로는 근거가 아니다)을 쓴다.
- kind: 구현이 계약·인수 조건과 다르면 "code-defect", 스펙 문서가 서로 모순이거나 구현이 맞다고 볼 여지가 있는 스펙의 공백이면 "spec-defect".
- 사람의 이전 답변이나 관례(decisions.md, CONVENTIONS.md)에 기록된 결정은 결함이 아니다.

## 출력
마지막에 반드시 아래 형식의 json 블록 하나를 쓴다. 결함이 없으면 verdict "ok"와 빈 findings.
`+"```json"+`
{"verdict":"defects","findings":[{"kind":"code-defect","title":"한 줄 요약","description":"무엇이 계약과 다른가","scenario":"입력 → 기대 → 실제","evidence":["internal/login/login.go:42"]}]}
`+"```", r.ID, r.Title, rev,
		dev.SnapshotDir, r.ID, dev.SnapshotDir, r.ID, dev.SnapshotDir, r.ID, dev.SnapshotDir, dev.SnapshotDir)
}
