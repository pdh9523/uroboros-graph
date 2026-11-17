// Package localgo는 verify 노드의 프로젝트별 어댑터 구현이다. Go 서버를 로컬에서 빌드·기동해 검증 환경으로 쓰고,
// 스펙의 Go E2E를 임시 모듈에서 실행한다. 실제 배포 환경이 있는 프로젝트는 verify.Deployer를 직접 구현해 대체한다.
//
// 스펙의 E2E가 기대하는 환경변수와 서버가 읽는 시드 환경변수는 프로젝트마다 이름이 달라서 설정 파일(verify.json)로 잇는다.
package localgo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/nodes/verify"
)

// Config는 verify.json의 내용이다. 문자열 값과 명령 인자에서 다음 자리표시자를 치환한다.
//
//	{out}       빌드 산출물 경로
//	{port}      서버가 쓸 포트
//	{base_url}  서버 주소(http://127.0.0.1:{port})
//	{accounts}  시드용 활성 계정 JSON 배열 [{"email","password"}, ...]
//	{withdrawn} 시드용 탈퇴 계정 JSON {"email","password"}
type Config struct {
	Build        []string          `json:"build"`         // 기본 ["go","build","-o","{out}","./cmd/server"]
	Run          []string          `json:"run"`           // 기본 ["{out}"]
	HealthPath   string            `json:"health_path"`   // 기본 /healthz
	StartTimeout string            `json:"start_timeout"` // 기본 60s
	ServerEnv    map[string]string `json:"server_env"`    // 서버 프로세스에 줄 환경변수
	E2EEnv       map[string]string `json:"e2e_env"`       // E2E 테스트에 줄 환경변수(BASE_URL은 자동으로 들어간다)
	AccountCount int               `json:"account_count"` // 시드 활성 계정 수, 기본 64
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

func (c Config) withDefaults() (Config, time.Duration, error) {
	if len(c.Build) == 0 {
		c.Build = []string{"go", "build", "-o", "{out}", "./cmd/server"}
	}
	if len(c.Run) == 0 {
		c.Run = []string{"{out}"}
	}
	if c.HealthPath == "" {
		c.HealthPath = "/healthz"
	}
	if c.AccountCount == 0 {
		c.AccountCount = 64
	}
	d := 60 * time.Second
	if c.StartTimeout != "" {
		var err error
		if d, err = time.ParseDuration(c.StartTimeout); err != nil {
			return c, 0, fmt.Errorf("start_timeout: %w", err)
		}
	}
	return c, d, nil
}

type vars struct{ out, port, baseURL, accounts, withdrawn string }

func (v vars) sub(s string) string {
	return strings.NewReplacer("{out}", v.out, "{port}", v.port, "{base_url}", v.baseURL, "{accounts}", v.accounts, "{withdrawn}", v.withdrawn).Replace(s)
}

func (v vars) subAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = v.sub(s)
	}
	return out
}

func (v vars) env(m map[string]string) []string {
	var out []string
	for k, val := range m {
		out = append(out, k+"="+v.sub(val))
	}
	return out
}

// fixtures는 시드용 계정을 만든다. 서버 시드와 E2E가 같은 값을 쓰도록 한 번만 만든다.
func fixtures(n int) (accounts, withdrawn string) {
	type acct struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	list := make([]acct, n)
	for i := range list {
		list[i] = acct{fmt.Sprintf("u%d@example.com", i), fmt.Sprintf("Passw0rd!%d", i)}
	}
	a, _ := json.Marshal(list)
	w, _ := json.Marshal(acct{"gone@example.com", "Passw0rd!gone"})
	return string(a), string(w)
}

// Deployer는 개발 저장소의 리비전을 로컬에서 빌드·기동해 검증 환경으로 쓴다.
type Deployer struct {
	R       execx.Runner
	DevRoot string // 개발 저장소 클론
	Base    string // 개발 저장소 병합 대상 브랜치 = '배포된' 브랜치
	Cfg     Config
}

// Deployed는 원격 Base 브랜치의 최신 커밋이다. 이 어댑터에서는 'main이 곧 배포본'이다.
func (d *Deployer) Deployed(ctx context.Context) (string, error) {
	if _, err := execx.Ok(d.R.Run(ctx, execx.Cmd{Dir: d.DevRoot, Name: "git", Args: []string{"fetch", "--quiet", "origin"}})); err != nil {
		return "", err
	}
	res, err := execx.Ok(d.R.Run(ctx, execx.Cmd{Dir: d.DevRoot, Name: "git", Args: []string{"rev-parse", "origin/" + d.Base}}))
	return strings.TrimSpace(res.Stdout), err
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// Deploy는 rev를 임시 워크트리에 체크아웃해 빌드하고 서버를 띄운 뒤 상태 확인이 통과할 때까지 기다린다.
func (d *Deployer) Deploy(ctx context.Context, rev string) (verify.Deployment, error) {
	cfg, startTimeout, err := d.Cfg.withDefaults()
	if err != nil {
		return verify.Deployment{}, err
	}
	tmp, err := os.MkdirTemp("", "uroboros-deploy-")
	if err != nil {
		return verify.Deployment{}, err
	}
	src := filepath.Join(tmp, "src")
	var proc *exec.Cmd
	cleanup := func() {
		if proc != nil && proc.Process != nil {
			_ = proc.Process.Kill()
			_ = proc.Wait()
		}
		_, _ = d.R.Run(context.Background(), execx.Cmd{Dir: d.DevRoot, Name: "git", Args: []string{"worktree", "remove", "--force", src}})
		_ = os.RemoveAll(tmp)
	}
	fail := func(err error) (verify.Deployment, error) { cleanup(); return verify.Deployment{}, err }

	if _, err := execx.Ok(d.R.Run(ctx, execx.Cmd{Dir: d.DevRoot, Name: "git", Args: []string{"worktree", "add", "--detach", src, rev}})); err != nil {
		return fail(fmt.Errorf("리비전 체크아웃: %w", err))
	}
	port, err := freePort()
	if err != nil {
		return fail(err)
	}
	accounts, withdrawn := fixtures(cfg.AccountCount)
	v := vars{out: filepath.Join(tmp, "server"), port: fmt.Sprint(port), accounts: accounts, withdrawn: withdrawn}
	v.baseURL = "http://127.0.0.1:" + v.port

	build := v.subAll(cfg.Build)
	if res, err := execx.Ok(d.R.Run(ctx, execx.Cmd{Dir: src, Name: build[0], Args: build[1:]})); err != nil {
		// 리비전 자체가 빌드되지 않는다 — 환경 문제가 아니라 제품 결함이다.
		return fail(&verify.RevisionError{Phase: "빌드", Output: strings.TrimSpace(res.Stdout + res.Stderr)})
	}

	run := v.subAll(cfg.Run)
	proc = exec.CommandContext(context.Background(), run[0], run[1:]...)
	proc.Dir = src
	proc.Env = append(os.Environ(), v.env(cfg.ServerEnv)...)
	logf, err := os.Create(filepath.Join(tmp, "server.log"))
	if err != nil {
		return fail(err)
	}
	defer logf.Close()
	proc.Stdout, proc.Stderr = logf, logf
	if err := proc.Start(); err != nil {
		return fail(fmt.Errorf("서버 기동: %w", err))
	}
	exited := make(chan struct{})
	go func() { _ = proc.Wait(); close(exited) }()

	if err := waitHealthy(ctx, v.baseURL+cfg.HealthPath, startTimeout, exited); err != nil {
		logb, _ := os.ReadFile(filepath.Join(tmp, "server.log"))
		logs := strings.TrimSpace(string(logb))
		if errors.Is(err, errServerExited) {
			// 상태 확인 전에 스스로 종료했다(시드 파싱 실패, 패닉 등) — 제품 결함이다.
			return fail(&verify.RevisionError{Phase: "기동", Output: logs})
		}
		// 시간 초과·취소는 느린 환경일 수도 있어 인프라 문제로 둔다.
		return fail(fmt.Errorf("%w\n--- 서버 로그 ---\n%s", err, logs))
	}

	env := map[string]string{"BASE_URL": v.baseURL}
	for k, val := range cfg.E2EEnv {
		env[k] = v.sub(val)
	}
	return verify.Deployment{Revision: rev, Env: env, Stop: cleanup}, nil
}

var errServerExited = errors.New("서버가 상태 확인 전에 종료됨")

func waitHealthy(ctx context.Context, url string, timeout time.Duration, exited <-chan struct{}) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			return errServerExited
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if resp, err := client.Get(url); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("서버가 %s 안에 준비되지 않음(%s)", timeout, url)
}

// E2ERunner는 스펙의 Go E2E를 임시 모듈에서 실행한다. 스펙 저장소에 go.mod가 없어도 된다.
type E2ERunner struct {
	R       execx.Runner
	Timeout time.Duration // 기본 10분
}

var failRe = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)

func (e *E2ERunner) Run(ctx context.Context, e2eDir string, env map[string]string) (verify.E2EResult, error) {
	timeout := e.Timeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	tmp, err := os.MkdirTemp("", "uroboros-e2e-")
	if err != nil {
		return verify.E2EResult{}, err
	}
	defer os.RemoveAll(tmp)
	entries, err := os.ReadDir(e2eDir)
	if err != nil {
		return verify.E2EResult{}, fmt.Errorf("E2E 디렉터리를 읽을 수 없다: %w", err)
	}
	copied := 0
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(e2eDir, ent.Name()))
		if err != nil {
			return verify.E2EResult{}, err
		}
		if err := os.WriteFile(filepath.Join(tmp, ent.Name()), b, 0o644); err != nil {
			return verify.E2EResult{}, err
		}
		copied++
	}
	if copied == 0 {
		return verify.E2EResult{}, fmt.Errorf("E2E 파일이 없다: %s", e2eDir)
	}
	if _, err := os.Stat(filepath.Join(tmp, "go.mod")); os.IsNotExist(err) {
		if err := os.WriteFile(filepath.Join(tmp, "go.mod"), []byte("module e2e\n\ngo 1.24\n"), 0o644); err != nil {
			return verify.E2EResult{}, err
		}
	}
	if res, err := execx.Ok(e.R.Run(ctx, execx.Cmd{Dir: tmp, Name: "go", Args: []string{"mod", "tidy"}})); err != nil {
		return verify.E2EResult{}, fmt.Errorf("go mod tidy 실패: %w\n%s", err, strings.TrimSpace(res.Stdout+res.Stderr))
	}

	var vars []string
	for k, v := range env {
		vars = append(vars, k+"="+v)
	}
	res, err := e.R.Run(ctx, execx.Cmd{Dir: tmp, Name: "go", Args: []string{"test", "-count=1", "-v", "./..."}, Vars: vars})
	if err != nil {
		return verify.E2EResult{}, err
	}
	out := res.Stdout + res.Stderr
	var failed []string
	seen := map[string]bool{}
	for _, m := range failRe.FindAllStringSubmatch(out, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			failed = append(failed, m[1])
		}
	}
	return verify.E2EResult{Passed: res.ExitCode == 0, Output: out, Failed: failed}, nil
}
