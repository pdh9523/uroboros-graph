package github

import (
	"context"
	"encoding/base64"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/execx"
)

func fakeGH(out string) (*Client, *execx.Fake) {
	f := &execx.Fake{Handler: func(execx.Cmd) (execx.Result, error) { return execx.Result{Stdout: out}, nil }}
	return &Client{R: f, Repo: "o/spec"}, f
}

func TestListIssuesParsesAndPassesFilters(t *testing.T) {
	c, f := fakeGH(`[
	 {"number":7,"title":"Q","body":"b","state":"OPEN","url":"u","labels":[{"name":"question"},{"name":"req:LOGIN-1"}],"createdAt":"2026-11-18T12:34:56Z"},
	 {"number":8,"title":"bug","body":"","state":"OPEN","url":"u8","labels":[{"name":"bug"}]}]`)
	got, err := c.ListIssues(context.Background(), "open", "question")
	if err != nil {
		t.Fatal(err)
	}
	want := []Issue{{Number: 7, Title: "Q", Body: "b", State: "OPEN", URL: "u", Labels: []string{"question", "req:LOGIN-1"}, CreatedAt: time.Date(2026, 11, 18, 12, 34, 56, 0, time.UTC)}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("라벨은 클라이언트에서 걸러야 한다: got %+v", got)
	}
	line := f.Lines()[0]
	for _, frag := range []string{"issue list", "--state open", "-R o/spec"} {
		if !strings.Contains(line, frag) {
			t.Errorf("호출에 %q 없음: %s", frag, line)
		}
	}
	if strings.Contains(line, "--label") {
		t.Errorf("--label은 검색 인덱스 지연이 있어 쓰면 안 된다: %s", line)
	}
}

func TestListPRsAndFindOpenPR(t *testing.T) {
	c, _ := fakeGH(`[{"number":3,"title":"t","headRefName":"spec/A","isDraft":true,"state":"OPEN","url":"u3","labels":[]}]`)
	pr, err := c.FindOpenPR(context.Background(), "spec/A")
	if err != nil || pr == nil || pr.Number != 3 || !pr.Draft {
		t.Fatalf("pr=%+v err=%v", pr, err)
	}
	if pr, _ := c.FindOpenPR(context.Background(), "spec/none"); pr != nil {
		t.Error("없는 브랜치인데 PR이 반환됨")
	}
}

func TestIssueCommentsParses(t *testing.T) {
	c, _ := fakeGH(`{"comments":[{"body":"a"},{"body":"b"}]}`)
	got, err := c.IssueComments(context.Background(), 1)
	if err != nil || !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("got %v err %v", got, err)
	}
}

func TestCommandFailureSurfacesStderr(t *testing.T) {
	f := &execx.Fake{Handler: func(execx.Cmd) (execx.Result, error) {
		return execx.Result{ExitCode: 1, Stderr: "boom"}, nil
	}}
	c := &Client{R: f, Repo: "o/r"}
	if _, err := c.ListPRs(context.Background(), "open"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("stderr가 오류에 담기지 않음: %v", err)
	}
}

func TestBlocked(t *testing.T) {
	issues := []Issue{
		{State: "OPEN", Labels: []string{"question", "req:A"}},
		{State: "CLOSED", Labels: []string{"question", "req:B"}}, // 해결된 질문은 막지 않음
		{State: "OPEN", Labels: []string{"bug", "req:C"}},        // 질문이 아님
	}
	prs := []PR{
		{State: "OPEN", Labels: []string{"req:D"}},
		{State: "OPEN", Head: "spec/E"},
		{State: "MERGED", Head: "spec/F"},
	}
	got := Blocked(issues, prs, "spec/")
	want := map[string]bool{"A": true, "D": true, "E": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
}

func TestTrailingTurnLimits(t *testing.T) {
	tl, ok := MarkerTurnLimit, MarkerSessionOK
	cases := []struct {
		name string
		in   []string
		want int
	}{
		{"없음", nil, 0},
		{"연속 3회", []string{tl, tl, tl}, 3},
		{"사이에 일반 코멘트는 무시", []string{tl, "사람 코멘트", tl}, 2},
		{"정상 종료가 끊는다", []string{tl, tl, ok, tl}, 1},
		{"정상 종료가 마지막", []string{tl, tl, ok}, 0},
	}
	for _, tc := range cases {
		if got := TrailingTurnLimits(tc.in); got != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
	ten := make([]string, 10)
	for i := range ten {
		ten[i] = tl
	}
	if !NeedsHuman(ten, 10) || NeedsHuman(ten[:9], 10) {
		t.Error("연속 10회 한도 판정이 틀림")
	}
}

func TestListPRsParsesMergeCommit(t *testing.T) {
	c, _ := fakeGH(`[
	 {"number":1,"title":"a","headRefName":"dev/A","headRefOid":"h1","isDraft":false,"state":"MERGED","url":"u1","labels":[],"mergeCommit":{"oid":"m1"}},
	 {"number":2,"title":"b","headRefName":"dev/B","headRefOid":"h2","isDraft":true,"state":"OPEN","url":"u2","labels":[],"mergeCommit":null}]`)
	prs, err := c.ListPRs(context.Background(), "all")
	if err != nil || len(prs) != 2 {
		t.Fatalf("prs=%+v err=%v", prs, err)
	}
	if prs[0].MergeSHA != "m1" || prs[1].MergeSHA != "" {
		t.Errorf("병합 커밋: %q / %q (병합 안 된 PR은 비어 있어야 함)", prs[0].MergeSHA, prs[1].MergeSHA)
	}
}

func TestMergePRSquashesAndDeletesBranch(t *testing.T) {
	c, f := fakeGH("")
	if err := c.MergePR(context.Background(), 9); err != nil {
		t.Fatal(err)
	}
	line := f.Lines()[0]
	for _, frag := range []string{"pr merge 9", "--squash", "--delete-branch", "-R o/spec"} {
		if !strings.Contains(line, frag) {
			t.Errorf("호출에 %q 없음: %s", frag, line)
		}
	}
}

func TestCreatedAtIsParsedLeniently(t *testing.T) {
	c, f := fakeGH(`[{"number":1,"title":"a","headRefName":"b","labels":[],"createdAt":"2026-11-18T01:02:03Z"},
	                  {"number":2,"title":"b","headRefName":"c","labels":[]},
	                  {"number":3,"title":"c","headRefName":"d","labels":[],"createdAt":"어제"}]`)
	prs, err := c.ListPRs(context.Background(), "open")
	if err != nil {
		t.Fatal(err)
	}
	if !prs[0].CreatedAt.Equal(time.Date(2026, 11, 18, 1, 2, 3, 0, time.UTC)) {
		t.Errorf("PR 생성 시각: %v", prs[0].CreatedAt)
	}
	if !prs[1].CreatedAt.IsZero() || !prs[2].CreatedAt.IsZero() {
		t.Errorf("없거나 형식이 다르면 zero 이고 조회가 실패하면 안 됨: %v %v", prs[1].CreatedAt, prs[2].CreatedAt)
	}
	if !strings.Contains(f.Lines()[0], "createdAt") {
		t.Errorf("createdAt 을 요청해야 함: %s", f.Lines()[0])
	}
}

func TestEditIssueBody(t *testing.T) {
	c, f := fakeGH("")
	if err := c.EditIssueBody(context.Background(), 9, "새 본문 --with-flag"); err != nil {
		t.Fatal(err)
	}
	if got := f.Lines()[0]; got != "gh issue edit 9 --body 새 본문 --with-flag -R o/spec" {
		t.Errorf("호출: %s", got)
	}
}

func ghResult(stdout, stderr string, exit int) *execx.Fake {
	return &execx.Fake{Handler: func(execx.Cmd) (execx.Result, error) {
		return execx.Result{Stdout: stdout, Stderr: stderr, ExitCode: exit}, nil
	}}
}

func TestRequiredChecksParsesAndAsksOnlyForRequired(t *testing.T) {
	f := ghResult(`[{"name":"unit","bucket":"pass","link":"https://ci/1"},{"name":"lint","bucket":"fail","link":"https://ci/2"},{"name":"e2e","bucket":"pending","link":""}]`, "", 0)
	got, err := (&Client{R: f, Repo: "o/dev"}).RequiredChecks(context.Background(), 12)
	if err != nil {
		t.Fatal(err)
	}
	want := []CheckRun{{"unit", "pass", "https://ci/1"}, {"lint", "fail", "https://ci/2"}, {"e2e", "pending", ""}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	line := f.Lines()[0]
	for _, frag := range []string{"pr checks 12", "--required", "--json name,bucket,link", "-R o/dev"} {
		if !strings.Contains(line, frag) {
			t.Errorf("호출에 %q 없음: %s", frag, line)
		}
	}
}

// gh 는 검사가 실패·대기 중이면 종료 코드가 0이 아닐 수 있다. 출력이 있으면 종료 코드와 무관하게 읽어야 한다(실패를 놓치면 안 된다).
func TestRequiredChecksReadsOutputEvenWhenExitCodeIsNonZero(t *testing.T) {
	for _, exit := range []int{1, 8} {
		got, err := (&Client{R: ghResult(`[{"name":"unit","bucket":"fail","link":"u"}]`, "", exit), Repo: "o/dev"}).RequiredChecks(context.Background(), 1)
		if err != nil || len(got) != 1 || got[0].Bucket != "fail" {
			t.Errorf("exit %d: %+v %v", exit, got, err)
		}
	}
}

func TestRequiredChecksNoneRequiredIsEmptyNotError(t *testing.T) {
	got, err := (&Client{R: ghResult("", "no required checks reported on the 'dev/A' branch\n", 1), Repo: "o/dev"}).RequiredChecks(context.Background(), 1)
	if err != nil || len(got) != 0 {
		t.Errorf("필수 검사가 없는 저장소는 통과 조건이 없을 뿐이다: %+v %v", got, err)
	}
	// 다른 실패(권한, 네트워크)는 '필수 검사 없음'으로 오인하면 안 된다 — 게이트를 조용히 건너뛰게 된다.
	for _, stderr := range []string{"HTTP 401: Bad credentials", "could not resolve host", ""} {
		if _, err := (&Client{R: ghResult("", stderr, 1), Repo: "o/dev"}).RequiredChecks(context.Background(), 1); err == nil {
			t.Errorf("stderr %q: 오류여야 함", stderr)
		}
	}
	if _, err := (&Client{R: ghResult("[깨짐", "", 0), Repo: "o/dev"}).RequiredChecks(context.Background(), 1); err == nil {
		t.Error("깨진 JSON")
	}
}

// 실제 실행에서 관찰: 세분화 토큰은 GraphQL 이 거부한다(PAT 에는 Checks 권한이 없다). 어떻게 해야 하는지 알려 줘야 한다.
func TestRequiredChecksPermissionErrorExplainsWhatIsNeeded(t *testing.T) {
	stderr := "GraphQL: Resource not accessible by personal access token (node.statusCheckRollup.nodes.0.commit.statusCheckRollup)"
	_, err := (&Client{R: ghResult("", stderr, 1), Repo: "o/dev"}).RequiredChecks(context.Background(), 1)
	if err == nil {
		t.Fatal("오류여야 함")
	}
	for _, frag := range []string{"세분화 토큰에는 Checks 권한이 없다", "classic PAT", "GitHub App", "-required-checks off", "Resource not accessible"} {
		if !strings.Contains(err.Error(), frag) {
			t.Errorf("오류에 %q 가 있어야 함: %v", frag, err)
		}
	}
}

func TestClosedAtIsParsed(t *testing.T) {
	c, f := fakeGH(`[{"number":1,"title":"t","state":"CLOSED","labels":[],"createdAt":"2026-11-18T01:00:00Z","closedAt":"2026-11-19T02:30:00Z"},
	                  {"number":2,"title":"u","state":"OPEN","labels":[],"createdAt":"2026-11-18T01:00:00Z","closedAt":null}]`)
	is, err := c.ListIssues(context.Background(), "all")
	if err != nil {
		t.Fatal(err)
	}
	if !is[0].ClosedAt.Equal(time.Date(2026, 11, 19, 2, 30, 0, 0, time.UTC)) || !is[1].ClosedAt.IsZero() {
		t.Errorf("닫힌 시각: %v %v", is[0].ClosedAt, is[1].ClosedAt)
	}
	if !strings.Contains(f.Lines()[0], "closedAt") {
		t.Errorf("closedAt 을 요청해야 함: %s", f.Lines()[0])
	}
}

// ---- 브랜치 파일 게시(대시보드) ----

type apiCall struct{ line, stdin string }

// apiFake 는 `gh api` 호출을 기록하고 경로·메서드별로 응답을 정한다.
func apiFake(handler func(line string) execx.Result) (*Client, *[]apiCall) {
	var calls []apiCall
	f := &execx.Fake{Handler: func(c execx.Cmd) (execx.Result, error) {
		calls = append(calls, apiCall{c.Line(), c.Stdin})
		return handler(c.Line()), nil
	}}
	return &Client{R: f, Repo: "o/spec"}, &calls
}

func notFound() execx.Result { return execx.Result{ExitCode: 1, Stderr: "gh: Not Found (HTTP 404)"} }

func TestPublishFileCreatesOrphanBranchWhenMissing(t *testing.T) {
	c, calls := apiFake(func(line string) execx.Result {
		switch {
		case strings.Contains(line, "git/ref/heads/gh-pages"):
			return notFound()
		case strings.Contains(line, "git/blobs"):
			return execx.Result{Stdout: `{"sha":"BLOB"}`}
		case strings.Contains(line, "git/trees"):
			return execx.Result{Stdout: `{"sha":"TREE"}`}
		case strings.Contains(line, "git/commits"):
			return execx.Result{Stdout: `{"sha":"COMMIT"}`}
		}
		return execx.Result{Stdout: `{}`}
	})
	changed, err := c.PublishFile(context.Background(), "gh-pages", "index.html", []byte("<html>"), "대시보드", nil)
	if err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	var lines []string
	for _, c := range *calls {
		lines = append(lines, c.line)
	}
	got := strings.Join(lines, "\n")
	for _, frag := range []string{"api -X GET repos/o/spec/git/ref/heads/gh-pages", "api -X POST repos/o/spec/git/blobs", "api -X POST repos/o/spec/git/trees", "api -X POST repos/o/spec/git/commits", "api -X POST repos/o/spec/git/refs"} {
		if !strings.Contains(got, frag) {
			t.Errorf("호출에 %q 없음:\n%s", frag, got)
		}
	}
	for _, c := range *calls {
		if strings.Contains(c.line, "-R ") {
			t.Errorf("gh api 는 -R 을 받지 않는다: %s", c.line)
		}
	}
	// 부모 없는 커밋이어야 한다(기본 브랜치의 내용이 실리면 스펙이 정적 사이트로 공개될 수 있다).
	for _, c := range *calls {
		if strings.Contains(c.line, "git/commits") && !strings.Contains(c.stdin, `"parents":[]`) {
			t.Errorf("orphan 커밋이어야 함: %s", c.stdin)
		}
		if strings.Contains(c.line, "git/trees") && (!strings.Contains(c.stdin, `"path":"index.html"`) || !strings.Contains(c.stdin, `"sha":"BLOB"`)) {
			t.Errorf("파일 하나만 가진 tree: %s", c.stdin)
		}
		if strings.Contains(c.line, "git/refs") && (!strings.Contains(c.stdin, `"ref":"refs/heads/gh-pages"`) || !strings.Contains(c.stdin, `"sha":"COMMIT"`)) {
			t.Errorf("ref: %s", c.stdin)
		}
	}
}

func TestPublishFileUpdatesOnlyWhenContentDiffers(t *testing.T) {
	old := base64.StdEncoding.EncodeToString([]byte("<old>"))
	mk := func(current []byte) (*Client, *[]apiCall) {
		enc := base64.StdEncoding.EncodeToString(current)
		// GitHub 는 본문을 60자마다 줄바꿈해 돌려준다.
		wrapped := strings.Join([]string{enc[:min(4, len(enc))], enc[min(4, len(enc)):]}, "\n")
		return apiFake(func(line string) execx.Result {
			switch {
			case strings.Contains(line, "git/ref/heads/gh-pages"):
				return execx.Result{Stdout: `{"ref":"x"}`}
			case strings.Contains(line, "contents/index.html?ref=gh-pages"):
				return execx.Result{Stdout: `{"sha":"OLDSHA","content":"` + strings.ReplaceAll(wrapped, "\n", `\n`) + `"}`}
			}
			return execx.Result{Stdout: `{}`}
		})
	}
	_ = old
	// 같은 내용이면 아무것도 쓰지 않는다(매 순환마다 커밋이 쌓이면 안 된다).
	c, calls := mk([]byte("<same>"))
	changed, err := c.PublishFile(context.Background(), "gh-pages", "index.html", []byte("<same>"), "m", nil)
	if err != nil || changed {
		t.Fatalf("같으면 변경 없음: %v %v", changed, err)
	}
	for _, cl := range *calls {
		if strings.Contains(cl.line, "-X PUT") {
			t.Errorf("쓰기가 있으면 안 됨: %s", cl.line)
		}
	}
	// 다르면 이전 sha 로 갱신한다.
	c, calls = mk([]byte("<old>"))
	changed, err = c.PublishFile(context.Background(), "gh-pages", "index.html", []byte("<new>"), "m", nil)
	if err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	var put apiCall
	for _, cl := range *calls {
		if strings.Contains(cl.line, "-X PUT repos/o/spec/contents/index.html") {
			put = cl
		}
	}
	if !strings.Contains(put.stdin, `"sha":"OLDSHA"`) || !strings.Contains(put.stdin, `"branch":"gh-pages"`) || !strings.Contains(put.stdin, base64.StdEncoding.EncodeToString([]byte("<new>"))) {
		t.Errorf("PUT 본문: %s", put.stdin)
	}
}

func TestPublishFileWhenBranchExistsButFileDoesNot(t *testing.T) {
	c, calls := apiFake(func(line string) execx.Result {
		switch {
		case strings.Contains(line, "git/ref/heads/gh-pages"):
			return execx.Result{Stdout: `{}`}
		case strings.Contains(line, "contents/index.html?ref=gh-pages") && strings.Contains(line, "-X GET"):
			return notFound()
		}
		return execx.Result{Stdout: `{}`}
	})
	changed, err := c.PublishFile(context.Background(), "gh-pages", "index.html", []byte("x"), "m", nil)
	if err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	for _, cl := range *calls {
		if strings.Contains(cl.line, "-X PUT") && strings.Contains(cl.stdin, `"sha"`) {
			t.Errorf("새 파일에 sha 를 넣으면 안 됨: %s", cl.stdin)
		}
	}
}

func TestPublishFileErrorsAreNotMistakenForMissing(t *testing.T) {
	// 권한·네트워크 오류를 '브랜치 없음'으로 오인하면 엉뚱한 브랜치를 만든다.
	for _, stderr := range []string{"HTTP 403: Resource not accessible", "could not resolve host", ""} {
		c, calls := apiFake(func(string) execx.Result { return execx.Result{ExitCode: 1, Stderr: stderr} })
		if _, err := c.PublishFile(context.Background(), "gh-pages", "index.html", []byte("x"), "m", nil); err == nil {
			t.Errorf("stderr %q: 오류여야 함", stderr)
		}
		for _, cl := range *calls {
			if strings.Contains(cl.line, "-X POST") {
				t.Errorf("stderr %q: 오류인데 생성 호출을 함: %s", stderr, cl.line)
			}
		}
	}
	// 생성 중간에 실패하면 거기서 멈춘다(브랜치 ref 를 만들지 않는다).
	c, calls := apiFake(func(line string) execx.Result {
		switch {
		case strings.Contains(line, "git/ref/heads"):
			return notFound()
		case strings.Contains(line, "git/blobs"):
			return execx.Result{Stdout: `{"sha":"B"}`}
		case strings.Contains(line, "git/trees"):
			return execx.Result{ExitCode: 1, Stderr: "boom"}
		}
		return execx.Result{Stdout: `{}`}
	})
	if _, err := c.PublishFile(context.Background(), "gh-pages", "index.html", []byte("x"), "m", nil); err == nil {
		t.Error("중간 실패")
	}
	for _, cl := range *calls {
		if strings.Contains(cl.line, "git/refs") {
			t.Errorf("실패했는데 ref 를 만듦: %s", cl.line)
		}
	}
}

// 같은 내용으로 볼 기준을 호출하는 쪽이 정한다: 생성 시각만 다른 대시보드를 다시 올리면 순환마다 커밋이 쌓인다.
func TestPublishFileUsesCallerSuppliedEquality(t *testing.T) {
	cur := []byte("v1 생성 10:00")
	enc := base64.StdEncoding.EncodeToString(cur)
	mk := func() (*Client, *[]apiCall) {
		return apiFake(func(line string) execx.Result {
			switch {
			case strings.Contains(line, "git/ref/heads/gh-pages"):
				return execx.Result{Stdout: `{}`}
			case strings.Contains(line, "contents/index.html?ref=gh-pages"):
				return execx.Result{Stdout: `{"sha":"S","content":"` + enc + `"}`}
			}
			return execx.Result{Stdout: `{}`}
		})
	}
	ignoreTime := func(a, b []byte) bool {
		strip := func(x []byte) string { return strings.SplitN(string(x), " 생성", 2)[0] }
		return strip(a) == strip(b)
	}
	c, calls := mk()
	changed, err := c.PublishFile(context.Background(), "gh-pages", "index.html", []byte("v1 생성 11:00"), "m", ignoreTime)
	if err != nil || changed {
		t.Fatalf("시각만 다르면 같은 것: %v %v", changed, err)
	}
	for _, cl := range *calls {
		if strings.Contains(cl.line, "-X PUT") {
			t.Errorf("쓰기가 있으면 안 됨: %s", cl.line)
		}
	}
	c, _ = mk()
	if changed, err := c.PublishFile(context.Background(), "gh-pages", "index.html", []byte("v2 생성 11:00"), "m", ignoreTime); err != nil || !changed {
		t.Errorf("내용이 다르면 갱신: %v %v", changed, err)
	}
	// 기준이 없으면 바이트 비교다.
	c, _ = mk()
	if changed, _ := c.PublishFile(context.Background(), "gh-pages", "index.html", []byte("v1 생성 11:00"), "m", nil); !changed {
		t.Error("nil 기준은 바이트 비교")
	}
}
