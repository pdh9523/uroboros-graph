package localgo

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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

const goodServer = `package main

import (
	"log"
	"net/http"
	"os"
)

func main() {
	http.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	// 서버가 받은 시드 환경변수를 그대로 돌려준다(자리표시자 치환이 서버까지 전달됐는지 확인용).
	http.HandleFunc("/seed", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(os.Getenv("SEED"))) })
	log.Fatal(http.ListenAndServe(os.Getenv("ADDR"), nil))
}
`

// newRepo는 원격(bare)이 있는 작은 Go 서버 저장소를 만든다.
func newRepo(t *testing.T) (repo string) {
	t.Helper()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin.git"), filepath.Join(root, "repo")
	git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	git(t, root, "clone", "-q", origin, repo)
	write(t, repo, "go.mod", "module tiny\n\ngo 1.24\n")
	write(t, repo, "cmd/server/main.go", goodServer)
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "init")
	git(t, repo, "push", "-q", "-u", "origin", "main")
	return repo
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commit(t *testing.T, repo, msg string) string {
	t.Helper()
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", msg)
	git(t, repo, "push", "-q", "origin", "main")
	return git(t, repo, "rev-parse", "HEAD")
}

func testCfg() Config {
	return Config{
		ServerEnv:    map[string]string{"ADDR": "127.0.0.1:{port}", "SEED": "{accounts}"},
		E2EEnv:       map[string]string{"TEST_ACCOUNTS": "{accounts}", "TEST_WITHDRAWN_ACCOUNT": "{withdrawn}"},
		AccountCount: 5,
		StartTimeout: "20s",
	}
}

func get(url string) (int, string, error) {
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

func worktreeCount(t *testing.T, repo string) int {
	return len(strings.Split(git(t, repo, "worktree", "list"), "\n"))
}

func TestDeployedIsRemoteBaseHead(t *testing.T) {
	repo := newRepo(t)
	head := git(t, repo, "rev-parse", "HEAD")
	d := &Deployer{R: execx.OS{}, DevRoot: repo, Base: "main", Cfg: testCfg()}
	got, err := d.Deployed(context.Background())
	if err != nil || got != head {
		t.Errorf("Deployed=%q err=%v, 기대 %q", got, err, head)
	}
}

func TestDeployBuildsStartsServesAndStopsCleanly(t *testing.T) {
	repo := newRepo(t)
	rev := git(t, repo, "rev-parse", "HEAD")
	d := &Deployer{R: execx.OS{}, DevRoot: repo, Base: "main", Cfg: testCfg()}

	dep, err := d.Deploy(context.Background(), rev)
	if err != nil {
		t.Fatal(err)
	}
	base := dep.Env["BASE_URL"]
	if dep.Revision != rev || !strings.HasPrefix(base, "http://127.0.0.1:") {
		t.Fatalf("배포 정보: %+v", dep)
	}
	if code, _, err := get(base + "/healthz"); err != nil || code != 200 {
		t.Fatalf("상태 확인: %d %v", code, err)
	}
	// 서버가 받은 시드(자리표시자 치환 결과)와 E2E가 받을 환경이 같은 값이어야 한다.
	_, seed, err := get(base + "/seed")
	if err != nil {
		t.Fatal(err)
	}
	if seed != dep.Env["TEST_ACCOUNTS"] || strings.Count(seed, `"email"`) != 5 {
		t.Errorf("서버 시드와 E2E 환경이 일치해야 함:\n서버=%s\nE2E=%s", seed, dep.Env["TEST_ACCOUNTS"])
	}
	if !strings.Contains(dep.Env["TEST_WITHDRAWN_ACCOUNT"], "gone@example.com") {
		t.Errorf("탈퇴 계정 환경: %q", dep.Env["TEST_WITHDRAWN_ACCOUNT"])
	}
	if worktreeCount(t, repo) != 2 {
		t.Error("배포 중에는 임시 워크트리가 하나 있어야 함")
	}

	dep.Stop()
	if _, _, err := get(base + "/healthz"); err == nil {
		t.Error("Stop 후에도 서버가 살아 있음(프로세스 누수)")
	}
	if worktreeCount(t, repo) != 1 {
		t.Errorf("Stop 후 임시 워크트리가 남음:\n%s", git(t, repo, "worktree", "list"))
	}
}

func TestDeployBuildFailureLeavesNothingBehind(t *testing.T) {
	repo := newRepo(t)
	write(t, repo, "cmd/server/main.go", "package main\n\nfunc main() { 문법 오류 }\n")
	rev := commit(t, repo, "broken")
	d := &Deployer{R: execx.OS{}, DevRoot: repo, Base: "main", Cfg: testCfg()}

	_, err := d.Deploy(context.Background(), rev)
	var re *verify.RevisionError
	if !errors.As(err, &re) || re.Phase != "빌드" || !strings.Contains(re.Output, "main.go") {
		t.Fatalf("빌드 실패는 제품 결함(RevisionError)으로 구분돼야 함: %v", err)
	}
	if worktreeCount(t, repo) != 1 {
		t.Error("빌드 실패 후 워크트리가 남음")
	}
}

func TestDeployServerExitingEarlyReportsLog(t *testing.T) {
	repo := newRepo(t)
	write(t, repo, "cmd/server/main.go", "package main\n\nimport (\"fmt\"; \"os\")\n\nfunc main() { fmt.Println(\"시드 파싱 실패\"); os.Exit(1) }\n")
	rev := commit(t, repo, "crashes")
	d := &Deployer{R: execx.OS{}, DevRoot: repo, Base: "main", Cfg: testCfg()}

	start := time.Now()
	_, err := d.Deploy(context.Background(), rev)
	var re *verify.RevisionError
	if !errors.As(err, &re) || re.Phase != "기동" || !strings.Contains(re.Output, "시드 파싱 실패") {
		t.Fatalf("조기 종료는 제품 결함(RevisionError)이고 서버 로그가 담겨야 함: %v", err)
	}
	if time.Since(start) > 15*time.Second {
		t.Error("서버가 바로 죽었는데 시간 제한까지 기다림")
	}
	if worktreeCount(t, repo) != 1 {
		t.Error("실패 후 워크트리가 남음")
	}
}

func TestDeployUnknownRevisionFails(t *testing.T) {
	repo := newRepo(t)
	d := &Deployer{R: execx.OS{}, DevRoot: repo, Base: "main", Cfg: testCfg()}
	_, err := d.Deploy(context.Background(), "0000000000000000000000000000000000000000")
	if err == nil {
		t.Fatal("없는 리비전을 배포하려 했는데 성공함")
	}
	var re *verify.RevisionError
	if errors.As(err, &re) {
		t.Error("없는 리비전은 인프라 문제이지 제품 결함이 아님(버그 티켓을 만들면 안 된다)")
	}
}

// ---- E2E 실행기 ----

func e2eServer(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/bad", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

const e2eHead = `package e2e

import (
	"net/http"
	"os"
	"testing"
)

func status(t *testing.T, path string) int {
	t.Helper()
	r, err := http.Get(os.Getenv("BASE_URL") + path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	return r.StatusCode
}
`

func runE2E(t *testing.T, files map[string]string) (res interface {
}, passed bool, failed []string, out string, err error) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		write(t, dir, name, content)
	}
	r := &E2ERunner{R: execx.OS{}, Timeout: 2 * time.Minute}
	got, err := r.Run(context.Background(), dir, map[string]string{"BASE_URL": e2eServer(t)})
	return got, got.Passed, got.Failed, got.Output, err
}

func TestE2ERunnerPassAndFailParsing(t *testing.T) {
	_, passed, failed, out, err := runE2E(t, map[string]string{"a_test.go": e2eHead + `
func TestOK(t *testing.T) { if status(t, "/ok") != 200 { t.Fatal("x") } }
`})
	if err != nil || !passed || len(failed) != 0 {
		t.Fatalf("전부 통과해야 함: passed=%v failed=%v err=%v\n%s", passed, failed, err, out)
	}

	_, passed, failed, out, err = runE2E(t, map[string]string{"a_test.go": e2eHead + `
func TestOK(t *testing.T)  { if status(t, "/ok") != 200 { t.Fatal("x") } }
func TestBad(t *testing.T) { if status(t, "/bad") != 200 { t.Fatal("500이 왔다") } }
`})
	if err != nil || passed || len(failed) != 1 || failed[0] != "TestBad" {
		t.Fatalf("TestBad만 실패로 잡혀야 함: passed=%v failed=%v err=%v\n%s", passed, failed, err, out)
	}
	if !strings.Contains(out, "500이 왔다") {
		t.Error("실패 메시지가 출력에 포함돼야 함")
	}
}

func TestE2ERunnerCompileErrorIsNotReportedAsTestFailure(t *testing.T) {
	// 컴파일이 안 되면 실패한 테스트 이름이 없다 → 호출부(verify 노드)가 '실행 못 함'으로 구분해 버그 티켓을 만들지 않는다.
	_, passed, failed, out, err := runE2E(t, map[string]string{"a_test.go": "package e2e\n\nfunc broken( {\n"})
	if err != nil {
		t.Fatalf("컴파일 오류는 error가 아니라 결과로 돌려줘야 함: %v", err)
	}
	if passed || len(failed) != 0 || out == "" {
		t.Errorf("passed=%v failed=%v out=%q", passed, failed, out)
	}
}

func TestE2ERunnerRejectsMissingOrEmptyDir(t *testing.T) {
	r := &E2ERunner{R: execx.OS{}}
	if _, err := r.Run(context.Background(), filepath.Join(t.TempDir(), "없음"), nil); err == nil {
		t.Error("없는 디렉터리")
	}
	if _, err := r.Run(context.Background(), t.TempDir(), nil); err == nil {
		t.Error("빈 디렉터리(테스트가 없는데 통과로 보면 안 된다)")
	}
}

func TestLoadConfigAndPlaceholders(t *testing.T) {
	p := filepath.Join(t.TempDir(), "verify.json")
	os.WriteFile(p, []byte(`{"server_env":{"ADDR":"127.0.0.1:{port}"},"account_count":3,"start_timeout":"5s"}`), 0o644)
	c, err := LoadConfig(p)
	if err != nil || c.AccountCount != 3 || c.ServerEnv["ADDR"] != "127.0.0.1:{port}" {
		t.Fatalf("%+v %v", c, err)
	}
	cfg, d, err := c.withDefaults()
	if err != nil || d != 5*time.Second || cfg.HealthPath != "/healthz" || cfg.Build[0] != "go" || cfg.Run[0] != "{out}" {
		t.Errorf("기본값: %+v %v %v", cfg, d, err)
	}
	v := vars{out: "/o", port: "1", baseURL: "http://x:1", accounts: "[A]", withdrawn: "{W}"}
	if got := v.sub("{out} {port} {base_url} {accounts} {withdrawn}"); got != "/o 1 http://x:1 [A] {W}" {
		t.Errorf("치환: %q", got)
	}
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "없음.json")); err == nil {
		t.Error("없는 설정 파일")
	}
	if _, _, err := (Config{StartTimeout: "abc"}).withDefaults(); err == nil {
		t.Error("잘못된 start_timeout")
	}
}
