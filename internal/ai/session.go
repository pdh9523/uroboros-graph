// Package ai는 claude CLI 세션 실행과 중단 복구를 담당한다.
// 세션은 매번 새로 뜨므로 이어서 하는 작업의 컨텍스트는 SSOT와 draft PR 브랜치에서만 복원된다.
package ai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/execx"
)

type Outcome string

const (
	Completed Outcome = "completed"
	// TurnLimit은 턴 한도로 강제 종료된 경우다. 작업이 중간에 끊겼으므로 복구가 필요하다.
	TurnLimit Outcome = "turn-limit"
	// Timeout은 실행 시간 한도로 종료된 경우다. 다음 사이클과 겹치지 않게 하는 안전장치다.
	Timeout Outcome = "timeout"
	Failed  Outcome = "failed"
)

// Interrupted는 작업이 끝까지 가지 못했는지 여부다(복구 대상).
func (o Outcome) Interrupted() bool { return o != Completed }

type Session struct {
	Dir    string
	Prompt string
	// MaxTurns는 세션 턴 한도다. AI는 자기 턴 수를 모르므로 한도를 넘으면 강제 종료된다.
	MaxTurns           int
	Model              string
	PermissionMode     string
	PluginDirs         []string
	AllowedTools       []string
	AppendSystemPrompt string
	// Timeout은 세션 최대 실행 시간(0이면 제한 없음).
	Timeout time.Duration
}

type Result struct {
	Outcome   Outcome
	Output    string
	SessionID string
	// CostUSD는 세션 토큰 비용으로, 요구사항 티켓에 누적 기록한다.
	CostUSD float64
	Raw     string
}

type Runner struct {
	R   execx.Runner
	Bin string // 기본 "claude"
}

func (r *Runner) Run(ctx context.Context, s Session) (Result, error) {
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	bin := r.Bin
	if bin == "" {
		bin = "claude"
	}
	res, err := r.R.Run(ctx, execx.Cmd{Dir: s.Dir, Name: bin, Args: s.args(), Stdin: s.Prompt})
	if errors.Is(err, context.DeadlineExceeded) {
		return Result{Outcome: Timeout, Raw: res.Stdout}, nil
	}
	if err != nil {
		return Result{}, err
	}
	return classify(res), nil
}

func (s Session) args() []string {
	a := []string{"-p", "--output-format", "json"}
	if s.MaxTurns > 0 {
		a = append(a, "--max-turns", itoa(s.MaxTurns))
	}
	if s.Model != "" {
		a = append(a, "--model", s.Model)
	}
	if s.PermissionMode != "" {
		a = append(a, "--permission-mode", s.PermissionMode)
	}
	for _, d := range s.PluginDirs {
		a = append(a, "--plugin-dir", d)
	}
	if len(s.AllowedTools) > 0 {
		a = append(a, "--allowedTools", strings.Join(s.AllowedTools, ","))
	}
	if s.AppendSystemPrompt != "" {
		a = append(a, "--append-system-prompt", s.AppendSystemPrompt)
	}
	return a
}

type cliOutput struct {
	Result         string  `json:"result"`
	IsError        bool    `json:"is_error"`
	Subtype        string  `json:"subtype"`
	TerminalReason string  `json:"terminal_reason"`
	SessionID      string  `json:"session_id"`
	TotalCostUSD   float64 `json:"total_cost_usd"`
}

// classify는 claude -p --output-format json 출력으로 세션 결과를 판정한다.
func classify(res execx.Result) Result {
	out := Result{Raw: res.Stdout}
	var o cliOutput
	if err := json.Unmarshal([]byte(res.Stdout), &o); err != nil {
		out.Outcome = Failed
		out.Output = res.Stderr
		return out
	}
	out.Output, out.SessionID, out.CostUSD = o.Result, o.SessionID, o.TotalCostUSD
	reason := strings.ToLower(o.Subtype + " " + o.TerminalReason)
	switch {
	case strings.Contains(reason, "max_turns") || strings.Contains(reason, "max-turns"):
		out.Outcome = TurnLimit
	case o.IsError || res.ExitCode != 0:
		out.Outcome = Failed
	default:
		out.Outcome = Completed
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
