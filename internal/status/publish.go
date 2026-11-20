package status

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/github"
)

const (
	// LabelStatus는 현황 이슈의 라벨이다. 스펙 저장소에 하나만 둔다.
	LabelStatus = "uroboros-status"
	StatusTitle = "uroboros 현황"
)

// IssueHub는 현황 이슈에 필요한 GitHub 기능이다(github.Client가 구현).
type IssueHub interface {
	ListIssues(ctx context.Context, state string, labels ...string) ([]github.Issue, error)
	CreateIssue(ctx context.Context, title, body string, labels ...string) (string, error)
	EditIssueBody(ctx context.Context, number int, body string) error
	CommentIssue(ctx context.Context, number int, body string) error
	EnsureLabel(ctx context.Context, name, description string) error
}

var loginRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// ParseDeciders는 쉼표로 구분한 GitHub 사용자명 목록을 검사해 돌려준다(빈 문자열이면 없음).
// 코멘트에 그대로 멘션으로 들어가므로 사용자명 형식이 아닌 것(공백, 마크다운, 줄바꿈)은 거부한다.
func ParseDeciders(csv string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, raw := range strings.Split(csv, ",") {
		l := strings.TrimPrefix(strings.TrimSpace(raw), "@")
		if l == "" {
			continue
		}
		if !loginRe.MatchString(l) {
			return nil, fmt.Errorf("결정자는 GitHub 사용자명이어야 한다: %q", raw)
		}
		if !seen[strings.ToLower(l)] {
			seen[strings.ToLower(l)] = true
			out = append(out, l)
		}
	}
	return out, nil
}

// PublishResult는 현황 이슈 갱신 결과다.
type PublishResult struct {
	Number   int
	Created  bool
	Updated  bool       // 본문을 고쳤다
	Notified []Decision // 이번에 새로 알린 결정
}

var notifiedRe = regexp.MustCompile(regexp.QuoteMeta(notifiedPrefix) + `(\S*) -->`)

// notifiedKeys는 본문 마커에서 이미 알림을 보낸 결정의 키를 읽는다.
func notifiedKeys(body string) map[string]bool {
	set := map[string]bool{}
	m := notifiedRe.FindAllStringSubmatch(body, -1)
	if len(m) == 0 {
		return set
	}
	for _, k := range strings.Split(m[len(m)-1][1], ",") {
		if k != "" {
			set[k] = true
		}
	}
	return set
}

// Publish는 스펙 저장소의 현황 이슈를 갱신하고 새로 생긴 결정을 알린다.
//
//   - 현황 이슈는 하나다(없으면 만든다). 본문은 같은 입력이면 같으므로 바뀐 것이 없으면 수정하지 않는다.
//   - 새 결정(마커에 없는 키)이 생기면 결정자를 멘션한 코멘트를 단다. 본문 수정은 알림이 가지 않기 때문이다.
//     결정자가 없으면 멘션 없이 코멘트만 단다(저장소를 지켜보는 사람에게만 간다).
//   - 코멘트를 먼저 달고 본문(마커)을 고친다. 도중에 실패하면 알림을 잃지 않고 중복할 수 있는 쪽으로 실패한다.
func Publish(ctx context.Context, hub IssueHub, rep *Report, deciders []string) (PublishResult, error) {
	var res PublishResult
	open, err := hub.ListIssues(ctx, "open", LabelStatus)
	if err != nil {
		return res, fmt.Errorf("현황 이슈 조회: %w", err)
	}
	var cur *github.Issue
	for i := range open {
		if cur == nil || open[i].Number < cur.Number { // 중복이 있으면 가장 오래된 것을 쓴다
			cur = &open[i]
		}
	}

	var number int
	var body string
	if cur == nil {
		if err := hub.EnsureLabel(ctx, LabelStatus, "uroboros 현황 이슈(자동 갱신)"); err != nil {
			return res, err
		}
		body = rep.issueBody(nil) // 알림을 보내기 전이라 마커는 비어 있다
		url, err := hub.CreateIssue(ctx, StatusTitle, body, LabelStatus)
		if err != nil {
			return res, fmt.Errorf("현황 이슈 생성: %w", err)
		}
		if number, err = github.NumberFromURL(url); err != nil {
			return res, err
		}
		res.Created = true
	} else {
		number, body = cur.Number, cur.Body
	}
	res.Number = number

	known := notifiedKeys(body)
	var fresh []Decision
	for _, d := range rep.Decisions() {
		if !known[d.Key] {
			fresh = append(fresh, d)
		}
	}
	if len(fresh) > 0 {
		if err := hub.CommentIssue(ctx, number, notifyComment(fresh, deciders)); err != nil {
			return res, fmt.Errorf("새 결정 알림: %w", err)
		}
		res.Notified = fresh
	}

	want := rep.IssueBody()
	if want != body {
		if err := hub.EditIssueBody(ctx, number, want); err != nil {
			return res, fmt.Errorf("현황 이슈 갱신: %w", err)
		}
		res.Updated = true
	}
	return res, nil
}

// notifyComment는 새로 생긴 결정을 알리는 코멘트다.
func notifyComment(ds []Decision, deciders []string) string {
	var b strings.Builder
	if len(deciders) > 0 {
		mentions := make([]string, len(deciders))
		for i, d := range deciders {
			mentions[i] = "@" + d
		}
		sort.Strings(mentions)
		fmt.Fprintf(&b, "%s ", strings.Join(mentions, " "))
	}
	fmt.Fprintf(&b, "새로 결정할 것이 %d건 생겼습니다.\n\n", len(ds))
	for _, d := range ds {
		line := fmt.Sprintf("- **%s** %s %s — %s", d.Kind.label(), link(d.Item), reqLabel(d.Item.Req), safe(d.Item.Title))
		if !d.Item.Since.IsZero() {
			line += fmt.Sprintf(" (대기 시작 %s UTC)", since(d.Item.Since))
		}
		fmt.Fprintf(&b, "%s\n  - 할 일: %s\n  - 결정하면: %s\n", line, d.What, d.Then)
	}
	b.WriteString("\n전체 현황은 이 이슈의 본문을 보세요.")
	return b.String()
}
