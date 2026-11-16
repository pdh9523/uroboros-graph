//go:build smoke

// 실제 GitHub 저장소를 대상으로 하는 스모크 테스트. gh 로그인이 필요하고 이슈·PR·브랜치를 만든다
// (테스트 종료 시 이슈/PR은 닫고 브랜치는 삭제한다).
//
//	SMOKE_REPO=owner/name go test -tags smoke -v -run Smoke ./internal/github
package github_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/ai"
	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/github"
)

func smokeClient(t *testing.T) (*github.Client, string) {
	repo := os.Getenv("SMOKE_REPO")
	if repo == "" {
		t.Skip("SMOKE_REPO 미설정")
	}
	return &github.Client{R: execx.OS{}, Repo: repo}, repo
}

func TestSmokeIssuesAndBlocked(t *testing.T) {
	c, _ := smokeClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	for _, l := range []string{github.LabelQuestion, github.ReqLabel("SMOKE-1")} {
		if err := c.EnsureLabel(ctx, l, "uroboros 스모크"); err != nil {
			t.Fatalf("라벨 %s: %v", l, err)
		}
	}
	url, err := c.CreateIssue(ctx, "[smoke] 질문 이슈", "스모크 테스트 이슈(자동 정리됨)", github.LabelQuestion, github.ReqLabel("SMOKE-1"))
	if err != nil {
		t.Fatal(err)
	}
	num, err := github.NumberFromURL(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.CloseIssue(context.Background(), num) })
	t.Logf("이슈 생성: %s", url)

	issues, err := c.ListIssues(ctx, "open", github.LabelQuestion)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, is := range issues {
		if is.Number == num {
			found = true
			if github.ReqIDFromLabels(is.Labels) != "SMOKE-1" {
				t.Errorf("라벨 파싱: %v", is.Labels)
			}
		}
	}
	if !found {
		t.Fatalf("만든 이슈가 목록에 없음: %+v", issues)
	}
	if !github.Blocked(issues, nil)["SMOKE-1"] {
		t.Error("열린 질문 이슈인데 Blocked에 없음")
	}

	// 코멘트 마커 왕복 → 연속 중단 횟수
	if err := c.CommentIssue(ctx, num, github.MarkerTurnLimit+"\n턴 한도로 중단"); err != nil {
		t.Fatal(err)
	}
	if err := c.CommentIssue(ctx, num, "사람 코멘트"); err != nil {
		t.Fatal(err)
	}
	if err := c.CommentIssue(ctx, num, github.MarkerTurnLimit); err != nil {
		t.Fatal(err)
	}
	comments, err := c.IssueComments(ctx, num)
	if err != nil {
		t.Fatal(err)
	}
	if n := github.TrailingTurnLimits(comments); n != 2 {
		t.Errorf("연속 중단 횟수=%d, 기대 2 (comments=%q)", n, comments)
	}

	// 닫으면 더는 막지 않는다.
	if err := c.CloseIssue(ctx, num); err != nil {
		t.Fatal(err)
	}
	open, _ := c.ListIssues(ctx, "open", github.LabelQuestion)
	if github.Blocked(open, nil)["SMOKE-1"] {
		t.Error("이슈를 닫았는데도 Blocked")
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestSmokeDraftPR(t *testing.T) {
	c, repo := smokeClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	work := filepath.Join(t.TempDir(), "w")
	if out, err := exec.Command("gh", "repo", "clone", repo, work).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	branch := "dev/SMOKE-1"
	git(t, work, "switch", "-q", "-c", branch)

	d := &ai.DraftSyncer{R: execx.OS{}, PRs: c}
	spec := ai.DraftSpec{Dir: work, Branch: branch, Base: "main", Title: "[smoke] draft PR", Body: "스모크 테스트(자동 정리됨)"}

	url, err := d.Sync(ctx, spec)
	if err != nil {
		t.Fatalf("시작 동기화: %v", err)
	}
	num, err := github.NumberFromURL(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.ClosePR(context.Background(), num) })
	t.Logf("draft PR: %s", url)

	pr, err := c.FindOpenPR(ctx, branch)
	if err != nil || pr == nil || !pr.Draft {
		t.Fatalf("draft PR 조회 실패: pr=%+v err=%v", pr, err)
	}

	// 중단 시나리오: 미커밋 작업 → WIP 커밋 + push, PR은 중복 생성되지 않는다.
	if err := os.WriteFile(filepath.Join(work, "Smoke.kt"), []byte("class Smoke"), 0o644); err != nil {
		t.Fatal(err)
	}
	url2, err := d.Sync(ctx, spec)
	if err != nil {
		t.Fatalf("중단 동기화: %v", err)
	}
	if url2 != url {
		t.Errorf("PR이 중복 생성됨: %s != %s", url2, url)
	}
	prs, _ := c.ListPRs(ctx, "open")
	var n int
	for _, p := range prs {
		if p.Head == branch {
			n++
		}
	}
	if n != 1 {
		t.Errorf("열린 PR 수=%d, 기대 1", n)
	}
	if !github.Blocked(nil, prs, "dev/")["SMOKE-1"] {
		t.Error("열린 PR이 있는데 Blocked에 없음")
	}
	// 푸시된 WIP가 원격에 실제로 있는지
	out, err := exec.Command("gh", "api", "repos/"+repo+"/contents/Smoke.kt?ref="+branch, "-q", ".name").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Smoke.kt") {
		t.Errorf("원격 브랜치에 WIP 파일이 없음: %v %s", err, out)
	}
}
