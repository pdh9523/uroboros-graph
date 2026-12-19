package wxt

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
	"github.com/pdh9523/uroboros-graph/internal/nodes/verify"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo 는 원격이 있는 작은 저장소를 만들고 (repo, 최신 커밋)을 돌려준다.
func newRepo(t *testing.T, lock string) (string, string) {
	t.Helper()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin.git"), filepath.Join(root, "repo")
	git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	git(t, root, "clone", "-q", origin, repo)
	write(t, repo, "package.json", `{"name":"ext","scripts":{"build":"wxt build"}}`)
	if lock != "" {
		write(t, repo, lock, "lock")
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "init")
	git(t, repo, "push", "-q", "origin", "main")
	return repo, git(t, repo, "rev-parse", "HEAD")
}

// runner 는 git 은 실제로 실행하고, 패키지 매니저 호출은 handler 로 가짜 처리한다.
type runner struct {
	calls   []execx.Cmd
	handler func(c execx.Cmd) (execx.Result, error)
}

func (r *runner) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	r.calls = append(r.calls, c)
	if c.Name == "git" {
		return execx.OS{}.Run(ctx, c)
	}
	return r.handler(c)
}

func (r *runner) lines() []string {
	var out []string
	for _, c := range r.calls {
		if c.Name != "git" {
			out = append(out, c.Line())
		}
	}
	return out
}

const goodManifest = `{"manifest_version":3,"name":"x","version":"1.0"}`

func buildOK(manifest string) func(c execx.Cmd) (execx.Result, error) {
	return func(c execx.Cmd) (execx.Result, error) {
		if strings.HasSuffix(c.Line(), "run build") && manifest != "" {
			dir := filepath.Join(c.Dir, ".output", "chrome-mv3")
			_ = os.MkdirAll(dir, 0o755)
			_ = os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o644)
		}
		return execx.Result{}, nil
	}
}

func noEnv() []string { return nil }

func TestPackageManagerByLockfile(t *testing.T) {
	for lock, want := range map[string]string{
		"pnpm-lock.yaml": "pnpm install --frozen-lockfile", "yarn.lock": "yarn install --frozen-lockfile",
		"bun.lock": "bun install --frozen-lockfile", "package-lock.json": "npm ci", "": "npm install",
	} {
		dir := t.TempDir()
		if lock != "" {
			write(t, dir, lock, "x")
		}
		install, build := packageManager(dir)
		if got := strings.Join(install, " "); got != want {
			t.Errorf("%q: install %q, want %q", lock, got, want)
		}
		if !strings.HasSuffix(strings.Join(build, " "), "run build") {
			t.Errorf("%q: build %v", lock, build)
		}
	}
}

func TestDeployBuildsExtensionAndStopCleansUp(t *testing.T) {
	repo, rev := newRepo(t, "pnpm-lock.yaml")
	r := &runner{handler: buildOK(goodManifest)}
	d := &Deployer{R: r, DevRoot: repo, Base: "main", Environ: noEnv,
		Cfg: Config{E2EEnv: map[string]string{"EXT": "{extension_path}/x"}}}

	got, err := d.Deployed(context.Background())
	if err != nil || got != rev {
		t.Fatalf("Deployed = %q, %v; want %q", got, err, rev)
	}
	dep, err := d.Deploy(context.Background(), rev)
	if err != nil {
		t.Fatal(err)
	}
	ext := dep.Env["EXTENSION_PATH"]
	if !strings.HasSuffix(ext, filepath.Join(".output", "chrome-mv3")) {
		t.Errorf("EXTENSION_PATH = %q", ext)
	}
	if _, err := os.Stat(filepath.Join(ext, "manifest.json")); err != nil {
		t.Errorf("산출물이 없다: %v", err)
	}
	if dep.Env["EXT"] != ext+"/x" {
		t.Errorf("e2e_env 치환: %q", dep.Env["EXT"])
	}
	if want := []string{"pnpm install --frozen-lockfile", "pnpm run build"}; strings.Join(r.lines(), "|") != strings.Join(want, "|") {
		t.Errorf("호출 = %v, want %v", r.lines(), want)
	}
	for _, c := range r.calls {
		if c.Name == "pnpm" && !contains(c.Vars, "CI=true") {
			t.Errorf("CI=true 가 없다: %v", c.Vars)
		}
	}
	dep.Stop()
	if _, err := os.Stat(ext); !os.IsNotExist(err) {
		t.Errorf("Stop 뒤에도 산출물이 남았다: %v", err)
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func TestDeployFailureClassification(t *testing.T) {
	fail := func(match, out string) func(execx.Cmd) (execx.Result, error) {
		return func(c execx.Cmd) (execx.Result, error) {
			if strings.Contains(c.Line(), match) {
				return execx.Result{ExitCode: 1, Stderr: out}, nil
			}
			return buildOK(goodManifest)(c)
		}
	}
	cases := []struct {
		name     string
		handler  func(execx.Cmd) (execx.Result, error)
		revision bool // 제품 결함(RevisionError)인가
		contains string
	}{
		{"빌드 실패", fail("run build", "TS2322: Type error"), true, "TS2322"},
		{"락 파일 불일치", fail("install", "ERR_PNPM_OUTDATED_LOCKFILE"), true, "OUTDATED_LOCKFILE"},
		{"네트워크로 설치 실패", fail("install", "getaddrinfo ENOTFOUND registry.npmjs.org"), false, "네트워크"},
		{"산출물 없음", buildOK(""), true, "manifest.json"},
		{"manifest 가 깨짐", buildOK("{not json"), true, "JSON"},
		{"manifest_version 없음", buildOK(`{"name":"x"}`), true, "manifest_version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, rev := newRepo(t, "pnpm-lock.yaml")
			d := &Deployer{R: &runner{handler: tc.handler}, DevRoot: repo, Base: "main", Environ: noEnv}
			_, err := d.Deploy(context.Background(), rev)
			var re *verify.RevisionError
			if got := errors.As(err, &re); got != tc.revision {
				t.Fatalf("RevisionError = %v, want %v (err=%v)", got, tc.revision, err)
			}
			if err == nil || !strings.Contains(err.Error(), tc.contains) {
				t.Errorf("err = %v, want %q 포함", err, tc.contains)
			}
			if out := git(t, repo, "worktree", "list"); strings.Count(out, "\n") != 0 {
				t.Errorf("워크트리가 남았다:\n%s", out)
			}
		})
	}
}

func TestDeployWithoutPackageJSONIsProductFailure(t *testing.T) {
	repo, _ := newRepo(t, "")
	write(t, repo, "x.txt", "x")
	git(t, repo, "rm", "-q", "package.json")
	git(t, repo, "commit", "-q", "-m", "no pkg")
	rev := git(t, repo, "rev-parse", "HEAD")
	d := &Deployer{R: &runner{handler: buildOK(goodManifest)}, DevRoot: repo, Base: "main", Environ: noEnv}
	_, err := d.Deploy(context.Background(), rev)
	var re *verify.RevisionError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want RevisionError", err)
	}
}

func TestSecretsAreScrubbedFromBuildEnvironment(t *testing.T) {
	repo, rev := newRepo(t, "package-lock.json")
	r := &runner{handler: buildOK(goodManifest)}
	environ := func() []string { return []string{"PATH=/bin", "UROBOROS_TOKEN=x", "ANTHROPIC_API_KEY=y", "HOME=/h"} }
	d := &Deployer{R: r, DevRoot: repo, Base: "main", Environ: environ}
	dep, err := d.Deploy(context.Background(), rev)
	if err != nil {
		t.Fatal(err)
	}
	defer dep.Stop()
	for _, l := range r.lines() {
		if !strings.HasPrefix(l, "env -u ANTHROPIC_API_KEY -u UROBOROS_TOKEN npm ") {
			t.Errorf("비밀을 지우지 않고 실행했다: %s", l)
		}
	}
}

func TestInvalidStepTimeoutIsAnError(t *testing.T) {
	repo, rev := newRepo(t, "")
	d := &Deployer{R: &runner{handler: buildOK(goodManifest)}, DevRoot: repo, Base: "main", Environ: noEnv, Cfg: Config{StepTimeout: "soon"}}
	if _, err := d.Deploy(context.Background(), rev); err == nil || !strings.Contains(err.Error(), "step_timeout") {
		t.Fatalf("err = %v", err)
	}
}

// ---- E2E ----

const reportFailed = `{
  "stats": {"expected": 1, "unexpected": 1},
  "suites": [{"title": "popup.spec.ts", "specs": [], "suites": [
    {"title": "popup", "specs": [
      {"title": "opens", "file": "popup.spec.ts", "ok": true},
      {"title": "saves", "file": "popup.spec.ts", "ok": false}]}]}]}`

const reportPassed = `{"stats":{"expected":2,"unexpected":0},"suites":[{"title":"a","specs":[{"title":"t","ok":true}]}]}`

// e2eRunner 는 테스트 실행 명령이 들어오면 PLAYWRIGHT_JSON_OUTPUT_NAME 에 리포트를 쓰는 가짜다.
func e2eRunner(report string, exit int, seen *[]execx.Cmd) *runner {
	return &runner{handler: func(c execx.Cmd) (execx.Result, error) {
		*seen = append(*seen, c)
		if strings.Contains(c.Line(), "playwright test") {
			for _, v := range c.Vars {
				if p, ok := strings.CutPrefix(v, "PLAYWRIGHT_JSON_OUTPUT_NAME="); ok && report != "" {
					_ = os.WriteFile(p, []byte(report), 0o644)
				}
			}
			return execx.Result{ExitCode: exit, Stdout: "\x1b[31m1 failed\x1b[39m"}, nil
		}
		return execx.Result{}, nil
	}}
}

func e2eSpecDir(t *testing.T) string {
	dir := t.TempDir()
	write(t, dir, "popup.spec.ts", "// test")
	write(t, dir, "helpers/fixture.ts", "// helper")
	write(t, dir, "node_modules/junk/index.js", "// 무시돼야 한다")
	return dir
}

func newE2E(r execx.Runner) *E2ERunner {
	return &E2ERunner{R: r, Environ: noEnv, UseXvfb: func() bool { return false }}
}

func TestE2EReportsFailedTestsAndPassesEnvironment(t *testing.T) {
	var seen []execx.Cmd
	var workDir string
	r := e2eRunner(reportFailed, 1, &seen)
	inner := r.handler
	r.handler = func(c execx.Cmd) (execx.Result, error) {
		if strings.Contains(c.Line(), "playwright test") {
			workDir = c.Dir
			// 스펙 파일이 하위 디렉터리까지 복사되고 node_modules 는 제외되며, 기본 설정이 만들어졌는지 확인한다.
			for _, rel := range []string{"popup.spec.ts", "helpers/fixture.ts", "package.json", "playwright.config.ts"} {
				if _, err := os.Stat(filepath.Join(c.Dir, rel)); err != nil {
					t.Errorf("%s 가 없다: %v", rel, err)
				}
			}
			if _, err := os.Stat(filepath.Join(c.Dir, "node_modules", "junk")); err == nil {
				t.Error("node_modules 가 복사됐다")
			}
		}
		return inner(c)
	}
	res, err := newE2E(r).Run(context.Background(), e2eSpecDir(t), map[string]string{"EXTENSION_PATH": "/ext"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed {
		t.Error("실패를 통과로 봤다")
	}
	if res.Output != "1 failed" {
		t.Errorf("ANSI 코드가 남았다: %q", res.Output)
	}
	if len(res.Failed) != 1 || res.Failed[0] != "popup.spec.ts > popup > saves" {
		t.Errorf("Failed = %v", res.Failed)
	}
	var testCmd execx.Cmd
	for _, c := range seen {
		if strings.Contains(c.Line(), "playwright test") {
			testCmd = c
		}
	}
	if !contains(testCmd.Vars, "EXTENSION_PATH=/ext") {
		t.Errorf("EXTENSION_PATH 가 전달되지 않았다: %v", testCmd.Vars)
	}
	var order []string
	for _, c := range seen {
		order = append(order, c.Line())
	}
	if !strings.Contains(strings.Join(order, "|"), "npm install") || !strings.Contains(strings.Join(order, "|"), "playwright install chromium") {
		t.Errorf("설치 단계가 없다: %v", order)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Error("임시 디렉터리가 남았다")
	}
}

func TestE2EPassed(t *testing.T) {
	var seen []execx.Cmd
	res, err := newE2E(e2eRunner(reportPassed, 0, &seen)).Run(context.Background(), e2eSpecDir(t), nil)
	if err != nil || !res.Passed || len(res.Failed) != 0 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
}

func TestE2EWithoutReportIsNeitherPassedNorFailed(t *testing.T) {
	// 설정 오류나 브라우저 기동 실패로 테스트가 시작되지 못한 경우 — 제품 버그로 보고하면 안 된다.
	var seen []execx.Cmd
	res, err := newE2E(e2eRunner("", 1, &seen)).Run(context.Background(), e2eSpecDir(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed || len(res.Failed) != 0 {
		t.Errorf("res = %+v", res)
	}
}

func TestE2EZeroTestsIsNotPassed(t *testing.T) {
	var seen []execx.Cmd
	res, _ := newE2E(e2eRunner(`{"stats":{"expected":0,"unexpected":0},"suites":[]}`, 0, &seen)).Run(context.Background(), e2eSpecDir(t), nil)
	if res.Passed {
		t.Error("테스트가 하나도 없는데 통과로 봤다")
	}
}

func TestE2ESetupFailureIsAnError(t *testing.T) {
	r := &runner{handler: func(c execx.Cmd) (execx.Result, error) {
		if strings.Contains(c.Line(), "playwright install") {
			return execx.Result{ExitCode: 1, Stderr: "download failed"}, nil
		}
		return execx.Result{}, nil
	}}
	_, err := newE2E(r).Run(context.Background(), e2eSpecDir(t), nil)
	if err == nil || !strings.Contains(err.Error(), "브라우저 설치") {
		t.Fatalf("err = %v", err)
	}
}

func TestE2EKeepsSpecPackageJSONAndConfig(t *testing.T) {
	dir := e2eSpecDir(t)
	write(t, dir, "package.json", `{"name":"mine"}`)
	write(t, dir, "playwright.config.js", "module.exports = {}")
	var seen []execx.Cmd
	r := e2eRunner(reportPassed, 0, &seen)
	inner := r.handler
	r.handler = func(c execx.Cmd) (execx.Result, error) {
		if strings.Contains(c.Line(), "playwright test") {
			if b, _ := os.ReadFile(filepath.Join(c.Dir, "package.json")); string(b) != `{"name":"mine"}` {
				t.Errorf("스펙의 package.json 을 덮어썼다: %s", b)
			}
			if _, err := os.Stat(filepath.Join(c.Dir, "playwright.config.ts")); err == nil {
				t.Error("스펙이 설정을 줬는데 기본 설정을 추가했다")
			}
		}
		return inner(c)
	}
	if _, err := newE2E(r).Run(context.Background(), dir, nil); err != nil {
		t.Fatal(err)
	}
}

func TestE2EUsesXvfbWhenNoDisplay(t *testing.T) {
	var seen []execx.Cmd
	e := newE2E(e2eRunner(reportPassed, 0, &seen))
	e.UseXvfb = func() bool { return true }
	if _, err := e.Run(context.Background(), e2eSpecDir(t), nil); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range seen {
		if strings.HasPrefix(c.Line(), "xvfb-run -a npx playwright test") {
			found = true
		}
	}
	if !found {
		t.Errorf("xvfb-run 으로 감싸지 않았다: %v", seen)
	}
}

func TestE2EMissingOrEmptyDir(t *testing.T) {
	var seen []execx.Cmd
	e := newE2E(e2eRunner(reportPassed, 0, &seen))
	if _, err := e.Run(context.Background(), filepath.Join(t.TempDir(), "none"), nil); err == nil {
		t.Error("없는 디렉터리인데 오류가 없다")
	}
	if _, err := e.Run(context.Background(), t.TempDir(), nil); err == nil {
		t.Error("빈 디렉터리인데 오류가 없다")
	}
}

func TestE2ETimeoutIsAnErrorNotAFailure(t *testing.T) {
	r := &runner{handler: func(c execx.Cmd) (execx.Result, error) { return execx.Result{}, context.DeadlineExceeded }}
	e := newE2E(r)
	e.Timeout = time.Second
	if _, err := e.Run(context.Background(), e2eSpecDir(t), nil); err == nil {
		t.Fatal("오류가 없다")
	}
}
