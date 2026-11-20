package dev

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/github"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

// ---- 설정 ----

func TestParseChecks(t *testing.T) {
	cs, err := ParseChecks([]byte(`{"build":["go","build"],"server_env":{"A":"b"},"checks":[
		{"name":"vet","run":["go","vet","./..."]},
		{"name":"test","run":["go","test","./..."],"timeout":"15m"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 || cs[0].Name != "vet" || cs[1].Timeout != "15m" || cs[1].timeout() != 15*time.Minute || cs[0].timeout() != defaultCheckTimeout {
		t.Errorf("%+v", cs)
	}
	// verify 어댑터의 키만 있고 checks 가 없는 verify.json 은 검사 없음이다.
	if cs, err := ParseChecks([]byte(`{"build":["go","build"]}`)); err != nil || cs != nil {
		t.Errorf("checks 없음: %+v %v", cs, err)
	}
	bad := map[string]string{
		"깨진 JSON":      `{`,
		"이름 없음":        `{"checks":[{"run":["x"]}]}`,
		"run 없음":       `{"checks":[{"name":"a"}]}`,
		"빈 명령":         `{"checks":[{"name":"a","run":[" "]}]}`,
		"이름 중복":        `{"checks":[{"name":"a","run":["x"]},{"name":"a","run":["y"]}]}`,
		"timeout 형식":   `{"checks":[{"name":"a","run":["x"],"timeout":"오분"}]}`,
		"timeout 0 이하": `{"checks":[{"name":"a","run":["x"],"timeout":"-1m"}]}`,
	}
	for name, doc := range bad {
		if _, err := ParseChecks([]byte(doc)); err == nil {
			t.Errorf("%s: 거부돼야 함(검사가 조용히 사라지면 게이트가 열린다)", name)
		}
	}
}

func TestLoadChecksMissingFileMeansNoChecks(t *testing.T) {
	dir := t.TempDir()
	if cs, err := LoadChecks(filepath.Join(dir, "없음.json")); err != nil || cs != nil {
		t.Errorf("파일이 없으면 검사 없음: %+v %v", cs, err)
	}
	p := filepath.Join(dir, "verify.json")
	os.WriteFile(p, []byte(`{"checks":[{"name":"a","run":["go","vet"]}]}`), 0o644)
	if cs, err := LoadChecks(p); err != nil || len(cs) != 1 {
		t.Errorf("%+v %v", cs, err)
	}
	os.WriteFile(p, []byte(`{"checks":[{"name":""}]}`), 0o644)
	if _, err := LoadChecks(p); err == nil || !strings.Contains(err.Error(), "verify.json") {
		t.Errorf("잘못된 설정은 파일 이름과 함께 오류: %v", err)
	}
}

// ---- 실행 ----

func fakeExec(exit map[string]int) *execx.Fake {
	return &execx.Fake{Handler: func(c execx.Cmd) (execx.Result, error) {
		line := c.Line()
		for frag, code := range exit {
			if strings.Contains(line, frag) {
				return execx.Result{ExitCode: code, Stdout: "out:" + frag, Stderr: "err:" + frag}, nil
			}
		}
		return execx.Result{}, nil
	}}
}

var vetTest = []Check{{Name: "vet", Run: []string{"go", "vet", "./..."}}, {Name: "test", Run: []string{"go", "test", "./..."}}}

func TestRunChecksRunsAllAndReportsEveryFailure(t *testing.T) {
	f := fakeExec(map[string]int{"vet": 1, "test": 2})
	rs, err := RunChecks(context.Background(), f, []string{"PATH=/bin"}, "/wt", vetTest)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 || rs[0].Passed || rs[1].Passed || rs[0].ExitCode != 1 || rs[1].ExitCode != 2 {
		t.Errorf("앞의 검사가 실패해도 나머지를 돌려 한 번에 알려야 함: %+v", rs)
	}
	if f.Calls[0].Dir != "/wt" {
		t.Errorf("PR 커밋이 체크아웃된 디렉터리에서 실행해야 함: %q", f.Calls[0].Dir)
	}
	fs := FailedFindings(rs)
	if len(fs) != 2 || fs[0].Where != "검사: vet" || !fs[0].IsBlocker() ||
		!strings.Contains(fs[0].Issue, "`go vet ./...` 실패(종료 코드 1)") || !strings.Contains(fs[0].Issue, "out:vet") || !strings.Contains(fs[0].Issue, "err:vet") {
		t.Errorf("지적: %+v", fs)
	}
	if got := PassedNames(rs); len(got) != 0 {
		t.Errorf("통과한 것: %v", got)
	}
	f2 := fakeExec(map[string]int{"vet": 1})
	rs, _ = RunChecks(context.Background(), f2, nil, "/wt", vetTest)
	if got := PassedNames(rs); len(got) != 1 || got[0] != "test" || len(FailedFindings(rs)) != 1 {
		t.Errorf("일부만 실패: %+v", rs)
	}
}

func TestRunChecksStripsSecretLookingEnvironmentFromCommand(t *testing.T) {
	f := fakeExec(nil)
	environ := []string{"PATH=/bin", "HOME=/home/r", "GH_TOKEN=abc", "CLAUDE_CODE_OAUTH_TOKEN=def", "ANTHROPIC_API_KEY=ghi", "MY_PASSWORD=x", "AWS_SECRET_ACCESS_KEY=y", "GOPATH=/go", "UROBOROS_TOKEN=z", "NO_EQUALS"}
	if _, err := RunChecks(context.Background(), f, environ, "/wt", vetTest[:1]); err != nil {
		t.Fatal(err)
	}
	line := f.Lines()[0]
	for _, name := range []string{"GH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "MY_PASSWORD", "AWS_SECRET_ACCESS_KEY", "UROBOROS_TOKEN"} {
		if !strings.Contains(line, "-u "+name) {
			t.Errorf("%s 를 지워야 함: %s", name, line)
		}
	}
	for _, keep := range []string{"-u PATH", "-u HOME", "-u GOPATH"} {
		if strings.Contains(line, keep) {
			t.Errorf("비밀이 아닌 변수는 남겨야 함(%s): %s", keep, line)
		}
	}
	if !strings.HasPrefix(line, "env -u ") || !strings.HasSuffix(line, "go vet ./...") {
		t.Errorf("env -u ... <명령> 형태여야 함: %s", line)
	}
	// 비밀로 보이는 변수가 없으면 env 로 감싸지 않고 그대로 실행한다.
	f2 := fakeExec(nil)
	RunChecks(context.Background(), f2, []string{"PATH=/bin"}, "/wt", vetTest[:1])
	if got := f2.Lines()[0]; got != "go vet ./..." {
		t.Errorf("감쌀 필요 없음: %s", got)
	}
}

// 실제 프로세스로: AI가 쓴 테스트 코드가 환경의 토큰을 읽어 밖으로 보낼 수 없어야 한다.
func TestRunChecksRealProcessCannotSeeSecrets(t *testing.T) {
	if _, err := exec.LookPath("env"); err != nil {
		t.Skip("env 없음")
	}
	t.Setenv("MY_TEST_TOKEN", "s3cret-value")
	t.Setenv("MY_VISIBLE", "visible-value")
	checks := []Check{{Name: "peek", Run: []string{"sh", "-c", `echo "token=[$MY_TEST_TOKEN] visible=[$MY_VISIBLE]"`}}}
	rs, err := RunChecks(context.Background(), execx.OS{}, os.Environ(), t.TempDir(), checks)
	if err != nil || len(rs) != 1 || !rs[0].Passed {
		t.Fatalf("%+v %v", rs, err)
	}
	if strings.Contains(rs[0].Output, "s3cret-value") || !strings.Contains(rs[0].Output, "token=[]") || !strings.Contains(rs[0].Output, "visible=[visible-value]") {
		t.Errorf("비밀은 지우고 나머지는 남겨야 함: %q", rs[0].Output)
	}
	// 대조: 지우지 않으면 읽힌다(위 검사가 의미 있다는 증거).
	rs, _ = RunChecks(context.Background(), execx.OS{}, nil, t.TempDir(), checks)
	if !strings.Contains(rs[0].Output, "s3cret-value") {
		t.Errorf("대조군: 환경을 지우지 않으면 비밀이 보여야 함: %q", rs[0].Output)
	}
}

func TestRunChecksTimeoutIsAFailureNotAPass(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep 없음")
	}
	start := time.Now()
	rs, err := RunChecks(context.Background(), execx.OS{}, nil, t.TempDir(), []Check{{Name: "slow", Run: []string{"sleep", "5"}, Timeout: "200ms"}})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 3*time.Second || len(rs) != 1 || rs[0].Passed || !rs[0].TimedOut {
		t.Errorf("제한 시간이 지나면 실패로 끊어야 함: %+v (%v)", rs, time.Since(start))
	}
	if fs := FailedFindings(rs); len(fs) != 1 || !strings.Contains(fs[0].Issue, "제한 시간") {
		t.Errorf("지적: %+v", fs)
	}
}

func TestRunChecksCannotStartIsFailureAndParentCancelAborts(t *testing.T) {
	bad := &execx.Fake{Handler: func(execx.Cmd) (execx.Result, error) {
		return execx.Result{}, errors.New("실행 파일을 찾을 수 없다")
	}}
	rs, err := RunChecks(context.Background(), bad, nil, "/wt", vetTest[:1])
	if err != nil || len(rs) != 1 || rs[0].Passed || rs[0].ExitCode != -1 || !strings.Contains(rs[0].Output, "찾을 수 없다") {
		t.Errorf("시작하지 못한 검사는 통과가 아니다: %+v %v", rs, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RunChecks(ctx, fakeExec(nil), nil, "/wt", vetTest); !errors.Is(err, context.Canceled) {
		t.Errorf("부모 컨텍스트가 취소되면 오류로 중단: %v", err)
	}
}

func TestCheckOutputIsTruncatedFromTheFront(t *testing.T) {
	long := strings.Repeat("x", 5000) + "마지막줄"
	f := &execx.Fake{Handler: func(execx.Cmd) (execx.Result, error) { return execx.Result{ExitCode: 1, Stdout: long}, nil }}
	rs, _ := RunChecks(context.Background(), f, nil, "/wt", vetTest[:1])
	if len([]rune(rs[0].Output)) > maxCheckOutput+30 || !strings.HasSuffix(rs[0].Output, "마지막줄") || !strings.HasPrefix(rs[0].Output, "…(앞부분 생략)") {
		t.Errorf("실패 원인은 보통 끝에 있다: len=%d", len([]rune(rs[0].Output)))
	}
}

// ---- GitHub 필수 상태 검사 ----

func TestStatusCheckVerdict(t *testing.T) {
	runs := []github.CheckRun{
		{Name: "unit", Bucket: "pass"}, {Name: "docs", Bucket: "skipping"},
		{Name: "lint", Bucket: "fail", URL: "https://ci/2"}, {Name: "build", Bucket: "cancel"},
		{Name: "e2e", Bucket: "pending"}, {Name: "weird", Bucket: "unknown-state"},
	}
	failed, pending, passed := StatusCheckVerdict(runs)
	if strings.Join(passed, ",") != "unit,docs" || strings.Join(pending, ",") != "e2e,weird" {
		t.Errorf("passed=%v pending=%v", passed, pending)
	}
	if len(failed) != 2 || failed[0].Where != "필수 상태 검사: lint" || !strings.Contains(failed[0].Issue, "https://ci/2") || !failed[0].IsBlocker() || failed[1].Where != "필수 상태 검사: build" {
		t.Errorf("failed=%+v", failed)
	}
	// 알 수 없는 상태는 통과가 아니다(조용히 게이트를 열면 안 된다).
	if _, pend, pass := StatusCheckVerdict([]github.CheckRun{{Name: "x", Bucket: ""}}); len(pass) != 0 || len(pend) != 1 {
		t.Errorf("빈 상태: pass=%v pend=%v", pass, pend)
	}
	if f, p, ok := StatusCheckVerdict(nil); f != nil || p != nil || ok != nil {
		t.Error("필수 검사가 없으면 아무것도 없다")
	}
}

func TestFormatGateFailureCarriesReviewMarkerForRework(t *testing.T) {
	fs := []specdrive.Finding{{Where: "검사: vet", Issue: "실패", Severity: specdrive.SeverityBlocker}}
	c := FormatGateFailure("sha1", fs)
	if !strings.Contains(c, "결정론적 검사: 실패 1건") || !strings.Contains(c, "`검사: vet` — 실패") {
		t.Errorf("코멘트: %s", c)
	}
	rec, ok := specdrive.LastReview([]string{c})
	if !ok || rec.SHA != "sha1" || len(rec.Blockers()) != 1 || rec.Blockers()[0].Where != "검사: vet" {
		t.Errorf("다음 사이클의 재작업이 이 지적을 받을 수 있어야 함: %+v %v", rec, ok)
	}
}
