package execx

import (
	"context"
	"strings"
)

// Fake는 테스트용 Runner다. 호출을 기록하고 Handler가 응답을 정한다.
type Fake struct {
	Calls   []Cmd
	Handler func(c Cmd) (Result, error)
}

func (f *Fake) Run(_ context.Context, c Cmd) (Result, error) {
	f.Calls = append(f.Calls, c)
	if f.Handler == nil {
		return Result{}, nil
	}
	return f.Handler(c)
}

// Line은 "name arg1 arg2 ..." 형태의 호출 문자열이다.
func (c Cmd) Line() string { return strings.Join(append([]string{c.Name}, c.Args...), " ") }

// Lines는 기록된 호출을 문자열 목록으로 돌려준다.
func (f *Fake) Lines() []string {
	out := make([]string, len(f.Calls))
	for i, c := range f.Calls {
		out[i] = c.Line()
	}
	return out
}
