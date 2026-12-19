// Package execx는 외부 명령(gh, git, claude) 실행을 추상화한다. 테스트에서는 Fake로 대체한다.
package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

type Result struct {
	Stdout, Stderr string
	ExitCode       int
}

type Cmd struct {
	Dir   string
	Vars  []string // 추가 환경변수(KEY=VAL)
	Stdin string
	Name  string
	Args  []string
}

// Runner는 명령을 실행한다. 비정상 종료는 error가 아니라 Result.ExitCode로 돌려주고,
// 실행 자체를 못 한 경우(바이너리 없음, 컨텍스트 취소 등)만 error다.
type Runner interface {
	Run(ctx context.Context, c Cmd) (Result, error)
}

type OS struct{}

func (OS) Run(ctx context.Context, c Cmd) (Result, error) {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	if len(c.Vars) > 0 {
		cmd.Env = append(cmd.Environ(), c.Vars...)
	}
	if c.Stdin != "" {
		cmd.Stdin = bytes.NewBufferString(c.Stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	res := Result{Stdout: out.String(), Stderr: errb.String()}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		if ctx.Err() != nil { // 타임아웃/취소로 죽은 경우는 실행 실패로 본다
			return res, ctx.Err()
		}
		return res, nil
	}
	return res, err
}

// ExitError는 종료 코드가 0이 아닌 경우의 오류다.
type ExitError struct{ Result Result }

func (e *ExitError) Error() string {
	return fmt.Sprintf("명령 실패(exit %d): %s", e.Result.ExitCode, e.Result.Stderr)
}

// Ok는 종료 코드 0을 요구한다. 아니면 stderr를 담은 *ExitError를 돌려준다.
func Ok(r Result, err error) (Result, error) {
	if err != nil {
		return r, err
	}
	if r.ExitCode != 0 {
		return r, &ExitError{Result: r}
	}
	return r, nil
}

var secretEnvRe = regexp.MustCompile(`(?i)(token|secret|password|passwd|api_?key|credential|private_?key)`)

// ScrubArgs는 환경에서 비밀로 보이는 변수를 지우는 `env -u NAME ...` 인자다. 비밀이 없으면 nil이다.
//
// AI가 쓴 코드(검사, 빌드 스크립트, E2E)를 실행할 때 순환 환경의 GitHub 토큰과 claude 인증이 새어 나가지 않게 한다.
// 이름에 token·secret·password·api key·credential 이 들어간 변수를 지우고 PATH, HOME 같은 것은 그대로 둔다.
func ScrubArgs(environ []string) []string {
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
