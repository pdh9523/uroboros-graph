package ai

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

func runWith(t *testing.T, res execx.Result, err error, s Session) (Result, *execx.Fake) {
	t.Helper()
	f := &execx.Fake{Handler: func(execx.Cmd) (execx.Result, error) { return res, err }}
	r, e := (&Runner{R: f}).Run(context.Background(), s)
	if e != nil {
		t.Fatal(e)
	}
	return r, f
}

func TestRunClassifiesOutcomes(t *testing.T) {
	cases := []struct {
		name string
		res  execx.Result
		want Outcome
	}{
		{"정상", execx.Result{Stdout: `{"result":"done","is_error":false,"terminal_reason":"completed","session_id":"s1","total_cost_usd":0.5}`}, Completed},
		{"턴 한도(subtype)", execx.Result{Stdout: `{"is_error":true,"subtype":"error_max_turns"}`, ExitCode: 1}, TurnLimit},
		{"턴 한도(terminal_reason)", execx.Result{Stdout: `{"is_error":true,"terminal_reason":"max_turns"}`, ExitCode: 1}, TurnLimit},
		{"일반 오류", execx.Result{Stdout: `{"is_error":true,"subtype":"error_during_execution"}`, ExitCode: 1}, Failed},
		{"JSON 아님", execx.Result{Stdout: "panic", Stderr: "crash", ExitCode: 2}, Failed},
	}
	for _, tc := range cases {
		got, _ := runWith(t, tc.res, nil, Session{})
		if got.Outcome != tc.want {
			t.Errorf("%s: got %s want %s", tc.name, got.Outcome, tc.want)
		}
	}
}

func TestRunExtractsCostAndSession(t *testing.T) {
	got, _ := runWith(t, execx.Result{Stdout: `{"result":"ok","session_id":"abc","total_cost_usd":1.25}`}, nil, Session{})
	if got.SessionID != "abc" || got.CostUSD != 1.25 || got.Output != "ok" {
		t.Errorf("%+v", got)
	}
}

func TestRunBuildsArgsAndSendsPromptViaStdin(t *testing.T) {
	_, f := runWith(t, execx.Result{Stdout: `{}`}, nil, Session{
		Dir: "/w", Prompt: "구현하라", MaxTurns: 100, Model: "sonnet",
		PermissionMode: "acceptEdits", PluginDirs: []string{"/p"}, AllowedTools: []string{"Read", "Bash"},
	})
	c := f.Calls[0]
	line := c.Line()
	for _, frag := range []string{"claude -p", "--output-format json", "--max-turns 100", "--model sonnet",
		"--permission-mode acceptEdits", "--plugin-dir /p", "--allowedTools Read,Bash"} {
		if !strings.Contains(line, frag) {
			t.Errorf("인자에 %q 없음: %s", frag, line)
		}
	}
	if c.Stdin != "구현하라" || c.Dir != "/w" {
		t.Errorf("stdin=%q dir=%q", c.Stdin, c.Dir)
	}
	if strings.Contains(line, "구현하라") {
		t.Error("프롬프트가 인자에 노출됨")
	}
}

func TestRunTimeoutIsInterrupted(t *testing.T) {
	got, _ := runWith(t, execx.Result{}, context.DeadlineExceeded, Session{Timeout: time.Second})
	if got.Outcome != Timeout || !got.Outcome.Interrupted() {
		t.Errorf("got %s", got.Outcome)
	}
}

func TestRunPropagatesStartFailure(t *testing.T) {
	f := &execx.Fake{Handler: func(execx.Cmd) (execx.Result, error) { return execx.Result{}, errors.New("claude 없음") }}
	if _, err := (&Runner{R: f}).Run(context.Background(), Session{}); err == nil {
		t.Error("실행 실패가 전파되지 않음")
	}
}

type fakePRs struct {
	existing *github.PR
	created  int
}

func (p *fakePRs) FindOpenPR(context.Context, string) (*github.PR, error) { return p.existing, nil }
func (p *fakePRs) CreateDraftPR(context.Context, string, string, string, string) (string, error) {
	p.created++
	return "https://pr/new", nil
}

func syncWith(t *testing.T, dirty bool, ahead string, prs *fakePRs) (*execx.Fake, string) {
	t.Helper()
	f := &execx.Fake{Handler: func(c execx.Cmd) (execx.Result, error) {
		switch {
		case strings.HasPrefix(c.Line(), "git status"):
			if dirty {
				return execx.Result{Stdout: " M a.kt\n"}, nil
			}
		case strings.HasPrefix(c.Line(), "git rev-list"):
			return execx.Result{Stdout: ahead + "\n"}, nil
		}
		return execx.Result{}, nil
	}}
	url, err := (&DraftSyncer{R: f, PRs: prs}).Sync(context.Background(),
		DraftSpec{Dir: "/w", Branch: "dev/A", Base: "main", Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	return f, url
}

func TestSyncPreservesUncommittedWorkAndOpensDraft(t *testing.T) {
	prs := &fakePRs{}
	f, url := syncWith(t, true, "2", prs)
	got := strings.Join(f.Lines(), "\n")
	for _, frag := range []string{"git add -A", "git commit -m wip", "git push -u origin dev/A"} {
		if !strings.Contains(got, frag) {
			t.Errorf("호출에 %q 없음:\n%s", frag, got)
		}
	}
	if strings.Contains(got, "--allow-empty") {
		t.Error("이미 앞선 커밋이 있는데 빈 커밋을 만듦")
	}
	if prs.created != 1 || url != "https://pr/new" {
		t.Errorf("created=%d url=%s", prs.created, url)
	}
}

func TestSyncStartCreatesEmptyCommitWhenNothingAhead(t *testing.T) {
	prs := &fakePRs{}
	f, _ := syncWith(t, false, "0", prs)
	if !strings.Contains(strings.Join(f.Lines(), "\n"), "--allow-empty") {
		t.Error("base보다 앞선 커밋이 없는데 빈 커밋을 만들지 않음 → PR을 열 수 없다")
	}
	if prs.created != 1 {
		t.Errorf("created=%d", prs.created)
	}
}

func TestSyncIsIdempotentWhenPRExists(t *testing.T) {
	prs := &fakePRs{existing: &github.PR{URL: "https://pr/old"}}
	f, url := syncWith(t, false, "3", prs)
	if prs.created != 0 || url != "https://pr/old" {
		t.Errorf("created=%d url=%s", prs.created, url)
	}
	if strings.Contains(strings.Join(f.Lines(), "\n"), "git commit") {
		t.Error("변경도 없고 앞선 커밋도 있는데 커밋함")
	}
}

func TestSyncPushFailureIsReported(t *testing.T) {
	f := &execx.Fake{Handler: func(c execx.Cmd) (execx.Result, error) {
		if strings.HasPrefix(c.Line(), "git push") {
			return execx.Result{ExitCode: 1, Stderr: "denied"}, nil
		}
		if strings.HasPrefix(c.Line(), "git rev-list") {
			return execx.Result{Stdout: "1"}, nil
		}
		return execx.Result{}, nil
	}}
	prs := &fakePRs{}
	_, err := (&DraftSyncer{R: f, PRs: prs}).Sync(context.Background(), DraftSpec{Branch: "b", Base: "main"})
	if err == nil || prs.created != 0 {
		t.Errorf("push 실패 시 PR을 만들면 안 됨: err=%v created=%d", err, prs.created)
	}
}

func TestSyncCommitMessageIsConfigurable(t *testing.T) {
	commitMsg := func(spec DraftSpec) string {
		f := &execx.Fake{Handler: func(c execx.Cmd) (execx.Result, error) {
			switch {
			case strings.HasPrefix(c.Line(), "git status"):
				return execx.Result{Stdout: " M catalog.json\n"}, nil
			case strings.HasPrefix(c.Line(), "git rev-list"):
				return execx.Result{Stdout: "1\n"}, nil
			}
			return execx.Result{}, nil
		}}
		if _, err := (&DraftSyncer{R: f, PRs: &fakePRs{}}).Sync(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		for _, c := range f.Calls {
			if c.Name == "git" && len(c.Args) > 0 && c.Args[0] == "commit" {
				return c.Args[len(c.Args)-1]
			}
		}
		return ""
	}
	if got := commitMsg(DraftSpec{Branch: "b", Base: "main"}); !strings.HasPrefix(got, "wip:") {
		t.Errorf("기본은 WIP 메시지: %q", got)
	}
	if got := commitMsg(DraftSpec{Branch: "b", Base: "main", CommitMessage: "chore: 의미 있는 메시지"}); got != "chore: 의미 있는 메시지" {
		t.Errorf("지정한 메시지를 써야 함(승격 커밋이 wip로 남으면 main 이력이 오해를 부른다): %q", got)
	}
}

// 병합된 옛 브랜치를 지운 직후 같은 이름으로 올리면 GitHub가 ref 잠금 경합으로 거절할 수 있다(실제 실행에서 관찰).
func TestSyncPushRefLockRace(t *testing.T) {
	const raceErr = "! [remote rejected] b -> b (cannot lock ref 'refs/heads/b': reference already exists)"
	headOut := "abc123\n"
	run := func(pushResults []execx.Result, remoteTip string) (*execx.Fake, *fakePRs, error) {
		pushes := 0
		f := &execx.Fake{Handler: func(c execx.Cmd) (execx.Result, error) {
			switch {
			case strings.HasPrefix(c.Line(), "git push"):
				r := pushResults[min(pushes, len(pushResults)-1)]
				pushes++
				return r, nil
			case strings.HasPrefix(c.Line(), "git rev-list"):
				return execx.Result{Stdout: "1"}, nil
			case strings.HasPrefix(c.Line(), "git rev-parse HEAD"):
				return execx.Result{Stdout: headOut}, nil
			case strings.HasPrefix(c.Line(), "git ls-remote"):
				return execx.Result{Stdout: remoteTip}, nil
			}
			return execx.Result{}, nil
		}}
		prs := &fakePRs{}
		_, err := (&DraftSyncer{R: f, PRs: prs, RetryDelay: time.Millisecond}).Sync(context.Background(), DraftSpec{Branch: "b", Base: "main"})
		return f, prs, err
	}
	pushCount := func(f *execx.Fake) int {
		n := 0
		for _, l := range f.Lines() {
			if strings.HasPrefix(l, "git push") {
				n++
			}
		}
		return n
	}
	fail := execx.Result{ExitCode: 1, Stderr: raceErr}

	// 원격이 이미 우리 HEAD와 같으면 올라간 것이다: 다시 올리지 않고 PR을 만든다.
	f, prs, err := run([]execx.Result{fail}, "abc123\trefs/heads/b\n")
	if err != nil || prs.created != 1 || pushCount(f) != 1 {
		t.Errorf("원격이 이미 같음: err=%v created=%d pushes=%d", err, prs.created, pushCount(f))
	}
	// 다르면 한 번 더 시도하고, 성공하면 계속한다.
	f, prs, err = run([]execx.Result{fail, {}}, "zzz\trefs/heads/b\n")
	if err != nil || prs.created != 1 || pushCount(f) != 2 {
		t.Errorf("재시도 성공: err=%v created=%d pushes=%d", err, prs.created, pushCount(f))
	}
	// 계속 실패하면 오류이고 PR을 만들지 않는다(무한 재시도 없음).
	f, prs, err = run([]execx.Result{fail}, "zzz\trefs/heads/b\n")
	if err == nil || prs.created != 0 || pushCount(f) != 2 {
		t.Errorf("재시도도 실패: err=%v created=%d pushes=%d", err, prs.created, pushCount(f))
	}
	// HEAD를 읽지 못하면(빈 값) 원격이 같다고 단정하지 않는다.
	headOut = ""
	f, prs, err = run([]execx.Result{fail}, "")
	if err == nil || prs.created != 0 || pushCount(f) != 2 {
		t.Errorf("빈 HEAD로 성공 처리됨: err=%v created=%d pushes=%d", err, prs.created, pushCount(f))
	}
	headOut = "abc123\n"
	// 다른 이유의 실패(권한)는 재시도·원격 조회 없이 바로 보고한다.
	f, _, err = run([]execx.Result{{ExitCode: 1, Stderr: "denied"}}, "abc123\trefs/heads/b\n")
	if err == nil || pushCount(f) != 1 || strings.Contains(strings.Join(f.Lines(), "\n"), "ls-remote") {
		t.Errorf("권한 오류: err=%v pushes=%d", err, pushCount(f))
	}
}
