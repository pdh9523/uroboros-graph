// Package wxt는 verify·audit 노드의 프로젝트별 어댑터 구현이다. WXT(브라우저 확장 프레임워크) 프로젝트용이다.
//
// 확장에는 띄울 서버가 없다. '배포'는 리비전을 임시 워크트리에 체크아웃해 의존성을 설치하고 `wxt build` 로
// 확장 산출물(manifest.json 이 있는 디렉터리)을 만드는 것이고, E2E 는 그 산출물을 Chromium 에 올려 Playwright 로 돌린다.
// E2E 에는 산출물 경로가 환경변수 EXTENSION_PATH 로 전달된다.
//
// AI 가 쓴 코드(설치 스크립트, 빌드, 테스트)를 실행하므로 모든 명령은 비밀로 보이는 환경변수를 지운 채 돈다.
package wxt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/nodes/verify"
)

// AdapterName 은 verify.json 의 "adapter" 값이다.
const AdapterName = "wxt"

// Config 는 verify.json 의 내용이다. 모든 키는 선택이다. 문자열 값과 명령 인자의 {extension_path} 는 빌드된 확장 경로로 치환된다.
type Config struct {
	Adapter        string            `json:"adapter"`
	Install        []string          `json:"install"`         // 기본: 락 파일로 패키지 매니저를 고른다(pnpm/yarn/npm/bun)
	Build          []string          `json:"build"`           // 기본: `<pm> run build`
	ExtensionDir   string            `json:"extension_dir"`   // 빌드 산출물(manifest.json 이 있는 곳). 기본 .output/chrome-mv3
	StepTimeout    string            `json:"step_timeout"`    // 설치·빌드 각각의 제한 시간. 기본 15m
	E2EEnv         map[string]string `json:"e2e_env"`         // E2E 에 줄 환경변수(EXTENSION_PATH 는 자동)
	E2EInstall     []string          `json:"e2e_install"`     // E2E 의존성 설치. 기본 ["npm","install","--no-audit","--no-fund"]
	BrowserInstall []string          `json:"browser_install"` // 브라우저 설치. 기본 ["npx","playwright","install","chromium"]
	E2ECommand     []string          `json:"e2e_command"`     // 테스트 실행. 기본 ["npx","playwright","test","--reporter=list,json"]
}

func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s 파싱 실패: %w", path, err)
	}
	return c, nil
}

func (c Config) stepTimeout() (time.Duration, error) {
	if c.StepTimeout == "" {
		return 15 * time.Minute, nil
	}
	d, err := time.ParseDuration(c.StepTimeout)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("step_timeout: %q 는 올바른 시간이 아니다", c.StepTimeout)
	}
	return d, nil
}

func (c Config) extensionDir() string {
	if c.ExtensionDir == "" {
		return ".output/chrome-mv3"
	}
	return c.ExtensionDir
}

// packageManager 는 락 파일로 패키지 매니저를 고르고 기본 설치·빌드 명령을 돌려준다.
func packageManager(src string) (install, build []string) {
	has := func(name string) bool { _, err := os.Stat(filepath.Join(src, name)); return err == nil }
	switch {
	case has("pnpm-lock.yaml"):
		return []string{"pnpm", "install", "--frozen-lockfile"}, []string{"pnpm", "run", "build"}
	case has("yarn.lock"):
		return []string{"yarn", "install", "--frozen-lockfile"}, []string{"yarn", "run", "build"}
	case has("bun.lock"), has("bun.lockb"):
		return []string{"bun", "install", "--frozen-lockfile"}, []string{"bun", "run", "build"}
	case has("package-lock.json"):
		return []string{"npm", "ci"}, []string{"npm", "run", "build"}
	}
	return []string{"npm", "install"}, []string{"npm", "run", "build"}
}

// run 은 비밀 환경변수를 지우고 명령을 실행한다. environ 이 nil 이면 프로세스 환경을 쓴다.
func run(ctx context.Context, r execx.Runner, environ []string, dir string, argv []string, vars ...string) (execx.Result, error) {
	if len(argv) == 0 {
		return execx.Result{}, errors.New("빈 명령")
	}
	c := execx.Cmd{Dir: dir, Name: argv[0], Args: argv[1:], Vars: vars}
	if scrub := execx.ScrubArgs(environ); len(scrub) > 0 {
		c = execx.Cmd{Dir: dir, Name: "env", Args: append(scrub, argv...), Vars: vars}
	}
	return r.Run(ctx, c)
}

func tail(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return "…(앞부분 생략)\n" + string(r[len(r)-max:])
}

// Deployer 는 개발 저장소의 리비전을 빌드해 확장 산출물을 검증 환경으로 쓴다.
type Deployer struct {
	R       execx.Runner
	DevRoot string // 개발 저장소 클론
	Base    string // 개발 저장소 병합 대상 브랜치 = '배포된' 브랜치
	Cfg     Config
	Environ func() []string // 테스트용. 비우면 os.Environ
}

func (d *Deployer) environ() []string {
	if d.Environ != nil {
		return d.Environ()
	}
	return os.Environ()
}

// Deployed 는 원격 Base 브랜치의 최신 커밋이다. 이 어댑터에서는 'main 이 곧 배포본'이다.
func (d *Deployer) Deployed(ctx context.Context) (string, error) {
	if _, err := execx.Ok(d.R.Run(ctx, execx.Cmd{Dir: d.DevRoot, Name: "git", Args: []string{"fetch", "--quiet", "origin"}})); err != nil {
		return "", err
	}
	res, err := execx.Ok(d.R.Run(ctx, execx.Cmd{Dir: d.DevRoot, Name: "git", Args: []string{"rev-parse", "origin/" + d.Base}}))
	return strings.TrimSpace(res.Stdout), err
}

// 네트워크·레지스트리 문제로 보이는 출력. 이런 설치 실패는 제품 결함이 아니라 인프라 문제다.
var infraRe = regexp.MustCompile(`(?i)(ENOTFOUND|ETIMEDOUT|ECONNRESET|ECONNREFUSED|EAI_AGAIN|socket hang up|network|ERR_PNPM_FETCH|ERR_PNPM_META_FETCH|\b50[234]\b|\b429\b)`)

// Deploy 는 rev 를 임시 워크트리에 체크아웃해 의존성을 설치하고 빌드한다. 산출물 경로가 EXTENSION_PATH 로 E2E 에 간다.
func (d *Deployer) Deploy(ctx context.Context, rev string) (verify.Deployment, error) {
	stepTimeout, err := d.Cfg.stepTimeout()
	if err != nil {
		return verify.Deployment{}, err
	}
	tmp, err := os.MkdirTemp("", "uroboros-wxt-")
	if err != nil {
		return verify.Deployment{}, err
	}
	src := filepath.Join(tmp, "src")
	cleanup := func() {
		_, _ = d.R.Run(context.Background(), execx.Cmd{Dir: d.DevRoot, Name: "git", Args: []string{"worktree", "remove", "--force", src}})
		_ = os.RemoveAll(tmp)
	}
	fail := func(err error) (verify.Deployment, error) { cleanup(); return verify.Deployment{}, err }

	if _, err := execx.Ok(d.R.Run(ctx, execx.Cmd{Dir: d.DevRoot, Name: "git", Args: []string{"worktree", "add", "--detach", src, rev}})); err != nil {
		return fail(fmt.Errorf("리비전 체크아웃: %w", err))
	}
	if _, err := os.Stat(filepath.Join(src, "package.json")); err != nil {
		return fail(&verify.RevisionError{Phase: "빌드", Output: "package.json 이 없다 — WXT 프로젝트가 아니다"})
	}

	defInstall, defBuild := packageManager(src)
	install, build := d.Cfg.Install, d.Cfg.Build
	if len(install) == 0 {
		install = defInstall
	}
	if len(build) == 0 {
		build = defBuild
	}
	environ := d.environ()
	ci := "CI=true"

	step := func(argv []string) (execx.Result, bool, error) {
		sctx, cancel := context.WithTimeout(ctx, stepTimeout)
		defer cancel()
		res, err := run(sctx, d.R, environ, src, argv, ci)
		if err != nil && ctx.Err() == nil && sctx.Err() != nil {
			// 단계 제한 시간 초과 — 느린 환경일 수도 있어 인프라 문제로 둔다.
			return res, false, fmt.Errorf("%q 가 %s 안에 끝나지 않음", strings.Join(argv, " "), stepTimeout)
		}
		return res, res.ExitCode == 0 && err == nil, err
	}

	if res, ok, err := step(install); err != nil {
		return fail(fmt.Errorf("의존성 설치: %w", err))
	} else if !ok {
		out := strings.TrimSpace(res.Stdout + res.Stderr)
		if infraRe.MatchString(out) {
			return fail(fmt.Errorf("의존성 설치 실패(네트워크로 보임): %s", tail(out, 600)))
		}
		// 락 파일이 package.json 과 어긋나는 것처럼 코드가 만든 실패다 — 제품 결함이다.
		return fail(&verify.RevisionError{Phase: "빌드", Output: "의존성 설치 실패\n" + out})
	}
	if res, ok, err := step(build); err != nil {
		return fail(fmt.Errorf("빌드: %w", err))
	} else if !ok {
		return fail(&verify.RevisionError{Phase: "빌드", Output: strings.TrimSpace(res.Stdout + res.Stderr)})
	}

	ext := filepath.Join(src, d.Cfg.extensionDir())
	if msg := checkManifest(ext); msg != "" {
		return fail(&verify.RevisionError{Phase: "빌드", Output: msg})
	}

	env := map[string]string{"EXTENSION_PATH": ext}
	for k, val := range d.Cfg.E2EEnv {
		env[k] = strings.ReplaceAll(val, "{extension_path}", ext)
	}
	return verify.Deployment{Revision: rev, Env: env, Stop: cleanup}, nil
}

// checkManifest 는 빌드 산출물이 불러올 수 있는 확장인지 확인하고 문제가 있으면 설명을 돌려준다.
func checkManifest(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return fmt.Sprintf("빌드는 끝났지만 확장 산출물이 없다: %s/manifest.json (extension_dir 설정이나 wxt 출력 경로를 확인)", dir)
	}
	var m struct {
		Version int    `json:"manifest_version"`
		Name    string `json:"name"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "manifest.json 이 올바른 JSON 이 아니다: " + err.Error()
	}
	if m.Version == 0 {
		return "manifest.json 에 manifest_version 이 없다"
	}
	return ""
}

// E2ERunner 는 스펙의 Playwright E2E 를 임시 디렉터리에서 실행한다. 스펙 저장소에 package.json 이 없어도 된다.
type E2ERunner struct {
	R       execx.Runner
	Cfg     Config
	Timeout time.Duration   // 기본 15분
	Environ func() []string // 테스트용. 비우면 os.Environ
	// 테스트용 훅. 비우면 실제 환경을 본다.
	UseXvfb func() bool
}

const defaultPackageJSON = `{
  "name": "uroboros-e2e",
  "private": true,
  "devDependencies": { "@playwright/test": "^1.49.0" }
}
`

// 스펙이 설정을 주지 않았을 때 쓰는 기본 설정. 확장은 한 프로세스를 공유하는 영속 컨텍스트로 띄우므로 직렬로 돈다.
// 재시도는 도구(-e2e-retries)가 새 환경에서 하므로 여기서는 하지 않는다.
const defaultConfigTS = `import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: '.',
  timeout: 30_000,
  retries: 0,
  workers: 1,
  fullyParallel: false,
});
`

func (e *E2ERunner) environ() []string {
	if e.Environ != nil {
		return e.Environ()
	}
	return os.Environ()
}

func (e *E2ERunner) needXvfb() bool {
	if e.UseXvfb != nil {
		return e.UseXvfb()
	}
	if runtime.GOOS != "linux" || os.Getenv("DISPLAY") != "" {
		return false
	}
	_, err := exec.LookPath("xvfb-run")
	return err == nil
}

func copyTree(src, dst string) (files int, err error) {
	err = filepath.WalkDir(src, func(p string, de os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if de.IsDir() {
			if de.Name() == "node_modules" || de.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if !de.Type().IsRegular() { // 링크는 따라가지 않는다(스펙 밖 파일을 끌어오지 않게)
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files++
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	return files, err
}

func hasAny(dir string, names ...string) bool {
	for _, n := range names {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			return true
		}
	}
	return false
}

// expect 의 assertion 메시지는 색 설정과 무관하게 ANSI 코드를 넣는다. 출력이 티켓 본문에 들어가므로 지운다.
var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

type pwReport struct {
	Stats struct {
		Expected   int `json:"expected"`
		Unexpected int `json:"unexpected"`
	} `json:"stats"`
	Suites []pwSuite `json:"suites"`
}
type pwSuite struct {
	Title  string    `json:"title"`
	Specs  []pwSpec  `json:"specs"`
	Suites []pwSuite `json:"suites"`
}
type pwSpec struct {
	Title string `json:"title"`
	File  string `json:"file"`
	OK    bool   `json:"ok"`
}

// failedSpecs 는 Playwright JSON 리포트에서 실패한 테스트를 "파일 > 제목 > ..." 로 모은다.
func failedSpecs(rep pwReport) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(s pwSuite, path []string)
	walk = func(s pwSuite, path []string) {
		p := path
		if s.Title != "" {
			p = append(append([]string{}, path...), s.Title)
		}
		for _, sp := range s.Specs {
			if sp.OK {
				continue
			}
			name := strings.Join(append(append([]string{}, p...), sp.Title), " > ")
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
		for _, c := range s.Suites {
			walk(c, p)
		}
	}
	for _, s := range rep.Suites {
		walk(s, nil)
	}
	return out
}

func (e *E2ERunner) Run(ctx context.Context, e2eDir string, env map[string]string) (verify.E2EResult, error) {
	timeout := e.Timeout
	if timeout == 0 {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	tmp, err := os.MkdirTemp("", "uroboros-wxt-e2e-")
	if err != nil {
		return verify.E2EResult{}, err
	}
	defer os.RemoveAll(tmp)
	work := filepath.Join(tmp, "e2e")
	if err := os.MkdirAll(work, 0o755); err != nil {
		return verify.E2EResult{}, err
	}
	if _, err := os.Stat(e2eDir); err != nil {
		return verify.E2EResult{}, fmt.Errorf("E2E 디렉터리를 읽을 수 없다: %w", err)
	}
	n, err := copyTree(e2eDir, work)
	if err != nil {
		return verify.E2EResult{}, err
	}
	if n == 0 {
		return verify.E2EResult{}, fmt.Errorf("E2E 파일이 없다: %s", e2eDir)
	}
	if !hasAny(work, "package.json") {
		if err := os.WriteFile(filepath.Join(work, "package.json"), []byte(defaultPackageJSON), 0o644); err != nil {
			return verify.E2EResult{}, err
		}
	}
	if !hasAny(work, "playwright.config.ts", "playwright.config.js", "playwright.config.mjs", "playwright.config.mts", "playwright.config.cjs") {
		if err := os.WriteFile(filepath.Join(work, "playwright.config.ts"), []byte(defaultConfigTS), 0o644); err != nil {
			return verify.E2EResult{}, err
		}
	}

	environ := e.environ()
	setup := func(what string, argv, def []string) error {
		if len(argv) == 0 {
			argv = def
		}
		res, err := run(ctx, e.R, environ, work, argv, "CI=true")
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("%s 실패(exit %d): %s", what, res.ExitCode, tail(res.Stdout+res.Stderr, 800))
		}
		return nil
	}
	if err := setup("E2E 의존성 설치", e.Cfg.E2EInstall, []string{"npm", "install", "--no-audit", "--no-fund"}); err != nil {
		return verify.E2EResult{}, err
	}
	if err := setup("브라우저 설치", e.Cfg.BrowserInstall, []string{"npx", "playwright", "install", "chromium"}); err != nil {
		return verify.E2EResult{}, err
	}

	cmd := e.Cfg.E2ECommand
	if len(cmd) == 0 {
		cmd = []string{"npx", "playwright", "test", "--reporter=list,json"}
	}
	if e.needXvfb() { // 확장은 헤드풀 Chromium 이 필요하다. 디스플레이가 없는 리눅스(러너)에서는 가상 디스플레이를 쓴다.
		cmd = append([]string{"xvfb-run", "-a"}, cmd...)
	}
	reportPath := filepath.Join(tmp, "report.json")
	// 출력이 버그 티켓 본문에 들어가므로 ANSI 색을 끈다.
	vars := []string{"CI=true", "NO_COLOR=1", "FORCE_COLOR=0", "PLAYWRIGHT_JSON_OUTPUT_NAME=" + reportPath}
	for k, v := range env {
		vars = append(vars, k+"="+v)
	}
	res, err := run(ctx, e.R, environ, work, cmd, vars...)
	if err != nil {
		return verify.E2EResult{}, err
	}
	out := ansiRe.ReplaceAllString(res.Stdout+res.Stderr, "")

	result := verify.E2EResult{Output: out}
	b, rerr := os.ReadFile(reportPath)
	if rerr != nil {
		// 리포트가 없다 — 테스트가 시작되지 못했다(설정 오류, 브라우저 기동 실패 등). 실패한 테스트 없이 통과도 아니므로 환경 문제로 보고된다.
		return result, nil
	}
	var rep pwReport
	if err := json.Unmarshal(b, &rep); err != nil {
		return result, nil
	}
	result.Failed = failedSpecs(rep)
	result.Passed = res.ExitCode == 0 && rep.Stats.Unexpected == 0 && rep.Stats.Expected > 0
	return result, nil
}
