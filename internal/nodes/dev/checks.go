package dev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/github"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

// 결정론적 게이트(docs/redesign.md 3절). dev 노드는 AI 리뷰 전에 코드가 직접 프로젝트의 검사(빌드·테스트 등)를 돌리고,
// 저장소가 병합 조건으로 정한 GitHub 필수 상태 검사의 결과를 확인한다. 구현 세션이 스스로 테스트를 돌렸다고 말하는 것과
// 코드가 PR의 커밋에서 확인하는 것은 다르다.
//
// 어느 하나라도 실패하면 AI 리뷰를 돌리지 않고(비용 절약) 차단 지적으로 기록해 재작업으로 넘긴다.

// Check는 프로젝트가 정의하는 검사 하나다(스펙 저장소 루트의 verify.json 의 "checks").
//
//	{"checks": [
//	  {"name": "vet",  "run": ["go", "vet", "./..."]},
//	  {"name": "test", "run": ["go", "test", "./..."], "timeout": "15m"}
//	]}
type Check struct {
	Name    string   `json:"name"`
	Run     []string `json:"run"`
	Timeout string   `json:"timeout,omitempty"` // 기본 10m
}

const defaultCheckTimeout = 10 * time.Minute

func (c Check) timeout() time.Duration {
	if d, err := time.ParseDuration(c.Timeout); err == nil && d > 0 {
		return d
	}
	return defaultCheckTimeout
}

// cmdline은 사람이 읽는 명령줄이다.
func (c Check) cmdline() string { return strings.Join(c.Run, " ") }

// ParseChecks는 verify.json 에서 checks 만 읽는다(다른 키는 verify 어댑터의 것이라 무시한다). 없으면 nil.
func ParseChecks(data []byte) ([]Check, error) {
	var doc struct {
		Checks []Check `json:"checks"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("검사 설정 파싱 실패: %w", err)
	}
	seen := map[string]bool{}
	for i, c := range doc.Checks {
		switch {
		case strings.TrimSpace(c.Name) == "":
			return nil, fmt.Errorf("checks[%d]: name 이 비어 있다", i)
		case len(c.Run) == 0 || strings.TrimSpace(c.Run[0]) == "":
			return nil, fmt.Errorf("checks[%d] %q: run 이 비어 있다", i, c.Name)
		case seen[c.Name]:
			return nil, fmt.Errorf("checks[%d]: 이름이 중복됐다: %q", i, c.Name)
		}
		seen[c.Name] = true
		if c.Timeout != "" {
			if d, err := time.ParseDuration(c.Timeout); err != nil || d <= 0 {
				return nil, fmt.Errorf("checks[%d] %q: timeout 은 양의 기간이어야 한다(예: 5m): %q", i, c.Name, c.Timeout)
			}
		}
	}
	return doc.Checks, nil
}

// LoadChecks는 설정 파일에서 검사 목록을 읽는다. 파일이 없으면 검사가 없는 것이다(게이트는 AI 리뷰만).
func LoadChecks(path string) ([]Check, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cs, err := ParseChecks(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cs, nil
}

// CheckResult는 검사 하나의 실행 결과다.
type CheckResult struct {
	Check    Check
	Passed   bool
	ExitCode int
	TimedOut bool
	Output   string // 표준 출력+오류의 끝부분
}

const maxCheckOutput = 1500

var secretEnvRe = regexp.MustCompile(`(?i)(token|secret|password|passwd|api_?key|credential|private_?key)`)

// scrubArgs는 환경에서 비밀로 보이는 변수를 지우는 `env -u NAME ...` 인자다.
//
// 검사는 AI가 쓴 코드(테스트 포함)를 실행한다. 순환의 환경에는 GitHub 토큰과 claude 인증이 들어 있으므로
// 그대로 실행하면 AI가 쓴 코드가 이를 읽어 밖으로 보낼 수 있다. 이름에 token·secret·password·api key·credential 이
// 들어간 변수를 지운 채 실행한다(PATH, HOME, GOPATH 같은 것은 그대로 둔다).
func scrubArgs(environ []string) []string {
	var names []string
	for _, kv := range environ {
		name, _, ok := strings.Cut(kv, "=")
		if ok && secretEnvRe.MatchString(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var args []string
	for _, n := range names {
		args = append(args, "-u", n)
	}
	return args
}

func tailText(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return "…(앞부분 생략)\n" + string(r[len(r)-max:])
}

// RunChecks는 dir(PR 커밋이 체크아웃된 작업 디렉터리)에서 검사를 차례로 모두 실행한다.
// 앞의 검사가 실패해도 나머지를 돌려 한 번에 모든 실패를 알린다. 부모 컨텍스트가 취소되면 오류를 돌려준다.
func RunChecks(ctx context.Context, r execx.Runner, environ []string, dir string, checks []Check) ([]CheckResult, error) {
	scrub := scrubArgs(environ)
	var out []CheckResult
	for _, c := range checks {
		cctx, cancel := context.WithTimeout(ctx, c.timeout())
		cmd := execx.Cmd{Dir: dir, Name: c.Run[0], Args: c.Run[1:]}
		if len(scrub) > 0 {
			cmd = execx.Cmd{Dir: dir, Name: "env", Args: append(append([]string{}, scrub...), c.Run...)}
		}
		res, err := r.Run(cctx, cmd)
		timedOut := cctx.Err() != nil && ctx.Err() == nil
		cancel()
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		cr := CheckResult{Check: c, ExitCode: res.ExitCode, Output: tailText(res.Stdout+res.Stderr, maxCheckOutput)}
		switch {
		case timedOut:
			cr.TimedOut = true
		case err != nil: // 실행 자체를 못 한 경우(명령을 시작하지 못함)도 실패다. 통과로 취급하면 안 된다.
			cr.ExitCode = -1
			cr.Output = tailText(err.Error()+"\n"+cr.Output, maxCheckOutput)
		default:
			cr.Passed = res.ExitCode == 0
		}
		out = append(out, cr)
	}
	return out, nil
}

// FailedFindings는 실패한 검사를 차단 지적으로 바꾼다(재작업 세션과 PR 코멘트가 이것을 받는다).
func FailedFindings(results []CheckResult) []specdrive.Finding {
	var fs []specdrive.Finding
	for _, r := range results {
		if r.Passed {
			continue
		}
		why := fmt.Sprintf("`%s` 실패(종료 코드 %d)", r.Check.cmdline(), r.ExitCode)
		if r.TimedOut {
			why = fmt.Sprintf("`%s` 이(가) 제한 시간(%s) 안에 끝나지 않았다", r.Check.cmdline(), r.Check.timeout())
		}
		fs = append(fs, specdrive.Finding{
			Where:    "검사: " + r.Check.Name,
			Issue:    fmt.Sprintf("%s. 출력 끝부분:\n```\n%s\n```", why, r.Output),
			Severity: specdrive.SeverityBlocker,
		})
	}
	return fs
}

// PassedNames는 통과한 검사의 이름이다.
func PassedNames(results []CheckResult) []string {
	var names []string
	for _, r := range results {
		if r.Passed {
			names = append(names, r.Check.Name)
		}
	}
	return names
}

// StatusCheckVerdict는 GitHub 필수 상태 검사 결과를 게이트 판정으로 바꾼다.
//   - fail·cancel 은 차단 지적이다.
//   - pending 은 아직 판단할 수 없다는 뜻이다(기다린다). 실패가 하나라도 있으면 기다리지 않고 실패로 본다.
//   - pass·skipping 은 통과다.
//
// 알 수 없는 상태는 통과로 보지 않고 기다린다(조용히 게이트를 여는 것보다 낫다).
func StatusCheckVerdict(runs []github.CheckRun) (failed []specdrive.Finding, pending []string, passed []string) {
	for _, c := range runs {
		switch c.Bucket {
		case "pass", "skipping":
			passed = append(passed, c.Name)
		case "fail", "cancel":
			where := "필수 상태 검사: " + c.Name
			issue := fmt.Sprintf("GitHub 필수 상태 검사 `%s` 이(가) 통과하지 못했다(%s).", c.Name, c.Bucket)
			if c.URL != "" {
				issue += " 상세: " + c.URL
			}
			failed = append(failed, specdrive.Finding{Where: where, Issue: issue + " 원인을 확인해 고친다.", Severity: specdrive.SeverityBlocker})
		default: // pending 과 알 수 없는 상태
			pending = append(pending, c.Name)
		}
	}
	return
}

// FormatGateFailure는 결정론적 게이트 실패를 알리는 PR 코멘트다. 리뷰 마커를 달아 다음 사이클의 재작업이 지적을 받게 한다.
func FormatGateFailure(sha string, findings []specdrive.Finding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### 결정론적 검사: 실패 %d건\n", len(findings))
	b.WriteString("AI 리뷰 전에 코드가 직접 실행·확인한 검사입니다. 검사가 통과해야 AI 리뷰를 돌립니다. 다음 사이클에서 아래 실패를 재작업합니다.\n\n#### 차단\n")
	for i, f := range findings {
		fmt.Fprintf(&b, "%d. `%s` — %s\n", i+1, f.Where, f.Issue)
	}
	fmt.Fprintf(&b, "\n%s", specdrive.ReviewMarker(sha, findings))
	return b.String()
}
