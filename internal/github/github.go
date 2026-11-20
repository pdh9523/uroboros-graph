// Package github는 gh CLI로 이슈·PR·라벨을 다루는 어댑터다.
// 사람과의 소통(질문 이슈, PR 승인)은 전부 여기를 통한다.
package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pdh9523/uroboros-graph/internal/execx"
)

type Issue struct {
	Number int
	Title  string
	Body   string
	State  string
	URL    string
	Labels []string
	// CreatedAt은 생성 시각이다(알 수 없으면 zero). 사람이 얼마나 기다렸는지 보여 주는 데 쓴다.
	CreatedAt time.Time
}

type PR struct {
	Number int
	Title  string
	Head   string // 브랜치명
	SHA    string // head 커밋(리뷰가 어느 커밋을 봤는지 식별)
	// MergeSHA는 병합된 PR의 병합 커밋이다(병합되지 않았으면 빈 문자열).
	MergeSHA string
	Draft    bool
	State    string
	URL      string
	Labels   []string
	// CreatedAt은 생성 시각이다(알 수 없으면 zero).
	CreatedAt time.Time
}

// parseTime은 gh 의 RFC 3339 시각을 읽는다. 비어 있거나 형식이 다르면 zero(표시용이라 오류로 삼지 않는다).
func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// CheckRun은 PR의 필수 상태 검사 하나다.
type CheckRun struct {
	Name string
	// Bucket은 gh 가 정규화한 결과다: pass | fail | pending | skipping | cancel.
	Bucket string
	URL    string
}

// Client는 한 저장소("owner/name")에 대한 gh 호출을 담당한다.
type Client struct {
	R    execx.Runner
	Repo string
}

func (c *Client) gh(ctx context.Context, args ...string) (string, error) {
	r, err := execx.Ok(c.R.Run(ctx, execx.Cmd{Name: "gh", Args: append(args, "-R", c.Repo)}))
	return r.Stdout, err
}

type ghLabel struct {
	Name string `json:"name"`
}

func names(ls []ghLabel) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.Name
	}
	return out
}

// ListIssues는 상태와 라벨(모두 만족)로 이슈를 조회한다. state: open|closed|all
func (c *Client) ListIssues(ctx context.Context, state string, labels ...string) ([]Issue, error) {
	// 주의: gh의 --label 필터는 검색 인덱스를 써서 생성 후 수 초간 결과에 안 나온다(실측 4~6초).
	// 착수 차단 판단이 이 조회에 달려 있으므로 전부 가져와 클라이언트에서 거른다.
	out, err := c.gh(ctx, "issue", "list", "--state", state, "--limit", "500", "--json", "number,title,body,state,url,labels,createdAt")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Number    int       `json:"number"`
		Title     string    `json:"title"`
		Body      string    `json:"body"`
		State     string    `json:"state"`
		URL       string    `json:"url"`
		Labels    []ghLabel `json:"labels"`
		CreatedAt string    `json:"createdAt"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("이슈 목록 파싱: %w", err)
	}
	res := make([]Issue, 0, len(raw))
	for _, r := range raw {
		is := Issue{Number: r.Number, Title: r.Title, Body: r.Body, State: r.State, URL: r.URL, Labels: names(r.Labels), CreatedAt: parseTime(r.CreatedAt)}
		if hasAll(is.Labels, labels) {
			res = append(res, is)
		}
	}
	return res, nil
}

func hasAll(have, want []string) bool {
	for _, w := range want {
		if !hasLabel(have, w) {
			return false
		}
	}
	return true
}

// CreateIssue는 이슈를 만들고 URL을 돌려준다.
func (c *Client) CreateIssue(ctx context.Context, title, body string, labels ...string) (string, error) {
	args := []string{"issue", "create", "--title", title, "--body", body}
	for _, l := range labels {
		args = append(args, "--label", l)
	}
	out, err := c.gh(ctx, args...)
	return strings.TrimSpace(out), err
}

func (c *Client) CommentIssue(ctx context.Context, number int, body string) error {
	_, err := c.gh(ctx, "issue", "comment", strconv.Itoa(number), "--body", body)
	return err
}

// IssueComments는 이슈 코멘트 본문을 시간순으로 돌려준다.
func (c *Client) IssueComments(ctx context.Context, number int) ([]string, error) {
	out, err := c.gh(ctx, "issue", "view", strconv.Itoa(number), "--json", "comments")
	if err != nil {
		return nil, err
	}
	var raw struct {
		Comments []struct {
			Body string `json:"body"`
		} `json:"comments"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("코멘트 파싱: %w", err)
	}
	res := make([]string, len(raw.Comments))
	for i, cm := range raw.Comments {
		res[i] = cm.Body
	}
	return res, nil
}

// EditIssueBody는 이슈 본문을 바꾼다.
func (c *Client) EditIssueBody(ctx context.Context, number int, body string) error {
	_, err := c.gh(ctx, "issue", "edit", strconv.Itoa(number), "--body", body)
	return err
}

func (c *Client) AddIssueLabel(ctx context.Context, number int, label string) error {
	_, err := c.gh(ctx, "issue", "edit", strconv.Itoa(number), "--add-label", label)
	return err
}

// EnsureLabel은 라벨이 없으면 만들고, 있으면 색·설명을 갱신한다(멱등).
func (c *Client) EnsureLabel(ctx context.Context, name, description string) error {
	_, err := c.gh(ctx, "label", "create", name, "--description", description, "--force")
	return err
}

func (c *Client) CloseIssue(ctx context.Context, number int) error {
	_, err := c.gh(ctx, "issue", "close", strconv.Itoa(number))
	return err
}

// PRComments는 PR 코멘트 본문을 시간순으로 돌려준다.
func (c *Client) PRComments(ctx context.Context, number int) ([]string, error) {
	out, err := c.gh(ctx, "pr", "view", strconv.Itoa(number), "--json", "comments")
	if err != nil {
		return nil, err
	}
	var raw struct {
		Comments []struct {
			Body string `json:"body"`
		} `json:"comments"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("PR 코멘트 파싱: %w", err)
	}
	res := make([]string, len(raw.Comments))
	for i, cm := range raw.Comments {
		res[i] = cm.Body
	}
	return res, nil
}

func (c *Client) CommentPR(ctx context.Context, number int, body string) error {
	_, err := c.gh(ctx, "pr", "comment", strconv.Itoa(number), "--body", body)
	return err
}

// MarkReady는 draft PR을 리뷰 가능 상태로 바꾼다.
func (c *Client) MarkReady(ctx context.Context, number int) error {
	_, err := c.gh(ctx, "pr", "ready", strconv.Itoa(number))
	return err
}

func (c *Client) AddPRLabel(ctx context.Context, number int, label string) error {
	_, err := c.gh(ctx, "pr", "edit", strconv.Itoa(number), "--add-label", label)
	return err
}

func (c *Client) RemovePRLabel(ctx context.Context, number int, label string) error {
	_, err := c.gh(ctx, "pr", "edit", strconv.Itoa(number), "--remove-label", label)
	return err
}

// MergePR은 PR을 squash로 병합하고 원격 브랜치를 삭제한다. 승격 PR처럼 사람 승인 없이 자동 병합하는 경우에만 쓴다.
func (c *Client) MergePR(ctx context.Context, number int) error {
	_, err := c.gh(ctx, "pr", "merge", strconv.Itoa(number), "--squash", "--delete-branch")
	return err
}

// ClosePR은 PR을 닫고 원격 브랜치를 삭제한다.
func (c *Client) ClosePR(ctx context.Context, number int) error {
	_, err := c.gh(ctx, "pr", "close", strconv.Itoa(number), "--delete-branch")
	return err
}

// NumberFromURL은 이슈/PR URL 끝의 번호를 뽑는다.
func NumberFromURL(url string) (int, error) {
	i := strings.LastIndex(url, "/")
	n, err := strconv.Atoi(url[i+1:])
	if err != nil {
		return 0, fmt.Errorf("URL에서 번호를 읽지 못함: %q", url)
	}
	return n, nil
}

// ListPRs는 PR을 조회한다. state: open|closed|merged|all
func (c *Client) ListPRs(ctx context.Context, state string) ([]PR, error) {
	out, err := c.gh(ctx, "pr", "list", "--state", state, "--limit", "500",
		"--json", "number,title,headRefName,headRefOid,isDraft,state,url,labels,mergeCommit,createdAt")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Head   string `json:"headRefName"`
		SHA    string `json:"headRefOid"`
		Merge  *struct {
			Oid string `json:"oid"`
		} `json:"mergeCommit"`
		Draft     bool      `json:"isDraft"`
		State     string    `json:"state"`
		URL       string    `json:"url"`
		Labels    []ghLabel `json:"labels"`
		CreatedAt string    `json:"createdAt"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("PR 목록 파싱: %w", err)
	}
	res := make([]PR, len(raw))
	for i, r := range raw {
		pr := PR{Number: r.Number, Title: r.Title, Head: r.Head, SHA: r.SHA, Draft: r.Draft, State: r.State, URL: r.URL, Labels: names(r.Labels), CreatedAt: parseTime(r.CreatedAt)}
		if r.Merge != nil {
			pr.MergeSHA = r.Merge.Oid
		}
		res[i] = pr
	}
	return res, nil
}

// FindOpenPR은 head 브랜치로 열려 있는 PR을 찾는다. 없으면 nil.
func (c *Client) FindOpenPR(ctx context.Context, head string) (*PR, error) {
	prs, err := c.ListPRs(ctx, "open")
	if err != nil {
		return nil, err
	}
	for i := range prs {
		if prs[i].Head == head {
			return &prs[i], nil
		}
	}
	return nil, nil
}

// CreateDraftPR은 draft PR을 만들고 URL을 돌려준다.
func (c *Client) CreateDraftPR(ctx context.Context, head, base, title, body string) (string, error) {
	out, err := c.gh(ctx, "pr", "create", "--draft", "--head", head, "--base", base, "--title", title, "--body", body)
	return strings.TrimSpace(out), err
}

// RequiredChecks는 PR의 **필수** 상태 검사(브랜치 보호가 요구하는 것)를 돌려준다. 필수 검사가 없으면 빈 목록이다.
//
// 필수가 아닌 검사(서드파티 리뷰어 등)는 일부러 제외한다: 저장소가 병합 조건으로 정한 것만 게이트의 근거가 된다.
// gh 는 필수 검사가 없으면 "no required checks reported" 를 stderr 로 내고 종료 코드 1을 돌려주고, 검사가 대기·실패 중이면
// 종료 코드가 0이 아닐 수 있으므로 종료 코드가 아니라 출력으로 판단한다.
func (c *Client) RequiredChecks(ctx context.Context, number int) ([]CheckRun, error) {
	res, err := c.R.Run(ctx, execx.Cmd{Name: "gh", Args: []string{"pr", "checks", strconv.Itoa(number), "--required", "--json", "name,bucket,link", "-R", c.Repo}})
	if err != nil {
		return nil, err
	}
	out := strings.TrimSpace(res.Stdout)
	if !strings.HasPrefix(out, "[") {
		if strings.Contains(res.Stderr, "no required checks") || strings.Contains(res.Stdout, "no required checks") {
			return nil, nil
		}
		msg := strings.TrimSpace(res.Stderr + res.Stdout)
		if strings.Contains(msg, "Resource not accessible") {
			// 실제 실행에서 관찰: 세분화 토큰(fine-grained PAT)이면 GraphQL 이 거부한다. 공식 문서의 PAT 저장소 권한 목록에는
			// 검사 결과를 읽는 권한(Checks)이 없다(Checks 는 GitHub App 권한이다). 있는 것은 Commit statuses 뿐이다.
			return nil, fmt.Errorf("이 토큰으로는 PR 검사 결과를 읽을 수 없다(세분화 토큰에는 Checks 권한이 없다). classic PAT(repo) 또는 GitHub App 토큰을 쓰거나, 필수 상태 검사를 쓰지 않는 저장소는 dev 노드를 -required-checks off 로 실행한다: %s", msg)
		}
		return nil, fmt.Errorf("필수 상태 검사를 읽지 못했다(종료 코드 %d): %s", res.ExitCode, msg)
	}
	var raw []struct {
		Name   string `json:"name"`
		Bucket string `json:"bucket"`
		Link   string `json:"link"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("필수 상태 검사 파싱: %w", err)
	}
	cs := make([]CheckRun, len(raw))
	for i, r := range raw {
		cs[i] = CheckRun{Name: r.Name, Bucket: r.Bucket, URL: r.Link}
	}
	return cs, nil
}
