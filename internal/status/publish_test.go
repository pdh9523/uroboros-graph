package status

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/github"
)

// fakeHub는 현황 이슈 하나를 가진 상태 있는 GitHub 가짜다. 호출 순서를 기록한다.
type fakeHub struct {
	issues     []github.Issue
	calls      []string
	comments   []string
	nextNumber int

	commentErr, editErr, listErr error
}

func (h *fakeHub) ListIssues(_ context.Context, state string, labels ...string) ([]github.Issue, error) {
	h.calls = append(h.calls, "list")
	if h.listErr != nil {
		return nil, h.listErr
	}
	var out []github.Issue
	for _, is := range h.issues {
		if strings.EqualFold(is.State, state) || state == "all" {
			for _, l := range labels {
				found := false
				for _, x := range is.Labels {
					found = found || x == l
				}
				if !found {
					goto skip
				}
			}
			out = append(out, is)
		}
	skip:
	}
	return out, nil
}
func (h *fakeHub) CreateIssue(_ context.Context, title, body string, labels ...string) (string, error) {
	h.calls = append(h.calls, "create")
	h.nextNumber++
	n := 100 + h.nextNumber
	h.issues = append(h.issues, github.Issue{Number: n, Title: title, Body: body, State: "OPEN", Labels: labels})
	return fmt.Sprintf("https://github.com/o/spec/issues/%d", n), nil
}
func (h *fakeHub) EditIssueBody(_ context.Context, n int, body string) error {
	h.calls = append(h.calls, "edit")
	if h.editErr != nil {
		return h.editErr
	}
	for i := range h.issues {
		if h.issues[i].Number == n {
			h.issues[i].Body = body
		}
	}
	return nil
}
func (h *fakeHub) CommentIssue(_ context.Context, n int, body string) error {
	h.calls = append(h.calls, "comment")
	if h.commentErr != nil {
		return h.commentErr
	}
	h.comments = append(h.comments, body)
	return nil
}
func (h *fakeHub) EnsureLabel(context.Context, string, string) error {
	h.calls = append(h.calls, "label")
	return nil
}

func (h *fakeHub) body() string { return h.issues[0].Body }

func repWith(items ...Item) *Report { return &Report{NeedsAnswer: items} }

func q(n int, since int) Item {
	return Item{Repo: "스펙", FullRepo: "o/spec", Kind: "이슈", Number: n, Title: fmt.Sprintf("질문 %d", n), URL: fmt.Sprintf("https://x/%d", n), Req: "A", Since: at(since)}
}

func TestFirstPublishCreatesIssueNotifiesAndWritesMarker(t *testing.T) {
	h := &fakeHub{}
	res, err := Publish(context.Background(), h, repWith(q(16, 7), q(17, 8)), []string{"pdh9523"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created || !res.Updated || len(res.Notified) != 2 || res.Number != 101 {
		t.Errorf("결과: %+v", res)
	}
	// 순서: 조회 → 라벨 → 생성 → 코멘트(알림) → 본문 수정(마커). 코멘트가 마커 갱신보다 먼저여야 알림을 잃지 않는다.
	if got := strings.Join(h.calls, ","); got != "list,label,create,comment,edit" {
		t.Errorf("호출 순서: %s", got)
	}
	if !strings.HasPrefix(h.comments[0], "@pdh9523 새로 결정할 것이 2건") || !strings.Contains(h.comments[0], "[#16](https://x/16)") || !strings.Contains(h.comments[0], "할 일:") {
		t.Errorf("알림: %s", h.comments[0])
	}
	if !strings.Contains(h.body(), "notified=answer:o/spec#16,answer:o/spec#17 -->") {
		t.Errorf("마커: %s", h.body())
	}
	if h.issues[0].Title != StatusTitle || len(h.issues[0].Labels) != 1 || h.issues[0].Labels[0] != LabelStatus {
		t.Errorf("제목·라벨: %+v", h.issues[0])
	}
}

// 바뀐 것이 없으면 이슈를 건드리지 않고 알림도 없다(매 순환마다 코멘트·편집이 쌓이면 안 된다).
func TestRepublishWithNoChangeDoesNothing(t *testing.T) {
	h := &fakeHub{}
	rep := repWith(q(16, 7))
	if _, err := Publish(context.Background(), h, rep, []string{"me"}); err != nil {
		t.Fatal(err)
	}
	h.calls, h.comments = nil, nil
	res, err := Publish(context.Background(), h, rep, []string{"me"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(h.calls, ","); got != "list" || len(h.comments) != 0 || res.Created || res.Updated || len(res.Notified) != 0 {
		t.Errorf("변경 없음: calls=%s comments=%d res=%+v", got, len(h.comments), res)
	}
}

func TestOnlyNewDecisionsAreNotifiedAndResolvedOnesDropOut(t *testing.T) {
	h := &fakeHub{}
	if _, err := Publish(context.Background(), h, repWith(q(16, 7)), []string{"me"}); err != nil {
		t.Fatal(err)
	}
	h.comments = nil
	// 16 은 그대로, 17 이 새로 생김
	res, err := Publish(context.Background(), h, repWith(q(16, 7), q(17, 9)), []string{"me"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notified) != 1 || res.Notified[0].Item.Number != 17 || len(h.comments) != 1 || strings.Contains(h.comments[0], "#16") {
		t.Errorf("새 결정(17)만 알려야 함: %+v\n%v", res.Notified, h.comments)
	}
	// 16 이 해결됨 → 마커에서 빠지고, 알림은 없다
	h.comments = nil
	res, err = Publish(context.Background(), h, repWith(q(17, 9)), []string{"me"})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.comments) != 0 || !res.Updated || strings.Contains(h.body(), "#16,") || !strings.Contains(h.body(), "notified=answer:o/spec#17 -->") {
		t.Errorf("해결된 결정은 마커에서 빠져야 함: %s", h.body())
	}
	// 같은 결정이 다시 생기면(예: need-human 을 뗐다가 다시 걸림) 다시 알린다.
	h.comments = nil
	if _, err := Publish(context.Background(), h, repWith(q(17, 9), q(16, 7)), []string{"me"}); err != nil {
		t.Fatal(err)
	}
	if len(h.comments) != 1 || !strings.Contains(h.comments[0], "#16") {
		t.Errorf("다시 생긴 결정은 다시 알려야 함: %v", h.comments)
	}
}

func TestNoDecidersMeansNoMention(t *testing.T) {
	h := &fakeHub{}
	if _, err := Publish(context.Background(), h, repWith(q(16, 7)), nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.comments[0], "@") || !strings.HasPrefix(h.comments[0], "새로 결정할 것이 1건") {
		t.Errorf("결정자가 없으면 멘션 없이 코멘트만: %q", h.comments[0])
	}
	h2 := &fakeHub{}
	if _, err := Publish(context.Background(), h2, repWith(q(1, 1)), []string{"zed", "alice"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h2.comments[0], "@alice @zed ") {
		t.Errorf("멘션은 정렬해 한 번씩: %q", h2.comments[0])
	}
}

func TestNotificationNeutralizesUntrustedTitles(t *testing.T) {
	h := &fakeHub{}
	bad := q(16, 7)
	bad.Title = "@everyone 확인 부탁"
	if _, err := Publish(context.Background(), h, repWith(bad), []string{"me"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.comments[0], "@everyone") || strings.Count(h.comments[0], "@") != 2 { // 결정자 멘션 + 끊긴 '@'
		t.Errorf("제목의 멘션이 알림을 만들면 안 됨: %q", h.comments[0])
	}
}

func TestCommentFailureKeepsMarkerSoNextRunRetries(t *testing.T) {
	h := &fakeHub{}
	if _, err := Publish(context.Background(), h, repWith(q(16, 7)), nil); err != nil { // 이슈를 먼저 만든다
		t.Fatal(err)
	}
	h.commentErr = errors.New("rate limited")
	h.comments = nil
	before := h.body()
	_, err := Publish(context.Background(), h, repWith(q(16, 7), q(17, 9)), nil)
	if err == nil || !strings.Contains(err.Error(), "새 결정 알림") {
		t.Fatalf("알림 실패는 오류: %v", err)
	}
	if h.body() != before {
		t.Error("알림이 실패했는데 마커(본문)가 바뀌면 다음 실행에서 알림을 영영 잃는다")
	}
	h.commentErr = nil
	res, err := Publish(context.Background(), h, repWith(q(16, 7), q(17, 9)), nil)
	if err != nil || len(res.Notified) != 1 || res.Notified[0].Item.Number != 17 {
		t.Errorf("다음 실행에서 재시도: %+v %v", res, err)
	}
}

func TestEditFailureAfterCommentReportsAndMayDuplicateButNeverLoses(t *testing.T) {
	h := &fakeHub{}
	if _, err := Publish(context.Background(), h, repWith(q(16, 7)), nil); err != nil {
		t.Fatal(err)
	}
	h.editErr = errors.New("boom")
	res, err := Publish(context.Background(), h, repWith(q(16, 7), q(17, 9)), nil)
	if err == nil || !strings.Contains(err.Error(), "현황 이슈 갱신") || len(res.Notified) != 1 {
		t.Errorf("본문 갱신 실패는 오류, 알림은 나갔음: %+v %v", res, err)
	}
	h.editErr = nil
	h.comments = nil
	if _, err := Publish(context.Background(), h, repWith(q(16, 7), q(17, 9)), nil); err != nil {
		t.Fatal(err)
	}
	if len(h.comments) != 1 { // 마커를 못 고쳤으므로 중복 알림(잃는 것보다 낫다)
		t.Errorf("마커 갱신 실패 후에는 다시 알린다: %v", h.comments)
	}
}

func TestUsesOldestStatusIssueWhenDuplicatesExist(t *testing.T) {
	h := &fakeHub{issues: []github.Issue{
		{Number: 9, Title: StatusTitle, State: "OPEN", Labels: []string{LabelStatus}, Body: "옛 본문"},
		{Number: 4, Title: StatusTitle, State: "OPEN", Labels: []string{LabelStatus}, Body: "옛 본문"},
	}}
	res, err := Publish(context.Background(), h, repWith(), nil)
	if err != nil || res.Number != 4 || res.Created {
		t.Errorf("가장 오래된 현황 이슈를 써야 함: %+v %v", res, err)
	}
	if h.issues[1].Body == "옛 본문" || h.issues[0].Body != "옛 본문" {
		t.Error("선택한 이슈만 고쳐야 함")
	}
	// 닫힌 현황 이슈는 무시하고 새로 만든다.
	h2 := &fakeHub{issues: []github.Issue{{Number: 3, Title: StatusTitle, State: "CLOSED", Labels: []string{LabelStatus}}}}
	res, err = Publish(context.Background(), h2, repWith(), nil)
	if err != nil || !res.Created {
		t.Errorf("닫힌 이슈는 건드리지 않고 새로 만든다: %+v %v", res, err)
	}
}

func TestNoDecisionsCreatesIssueWithoutNotification(t *testing.T) {
	h := &fakeHub{}
	res, err := Publish(context.Background(), h, &Report{}, []string{"me"})
	if err != nil || len(h.comments) != 0 || len(res.Notified) != 0 || !res.Created {
		t.Errorf("결정이 없으면 알림 없이 만들기만: %+v %v comments=%v", res, err, h.comments)
	}
	if got := strings.Join(h.calls, ","); got != "list,label,create" {
		// 생성 본문이 이미 최종 본문과 같으므로 수정하지 않는다.
		t.Errorf("호출: %s", got)
	}
}

func TestPublishPropagatesListError(t *testing.T) {
	h := &fakeHub{listErr: errors.New("net")}
	if _, err := Publish(context.Background(), h, repWith(), nil); err == nil || !strings.Contains(err.Error(), "현황 이슈 조회") {
		t.Errorf("%v", err)
	}
}

func TestParseDeciders(t *testing.T) {
	got, err := ParseDeciders(" pdh9523 , @alice,PDH9523,bob-1 ,")
	if err != nil || strings.Join(got, ",") != "pdh9523,alice,bob-1" {
		t.Errorf("정규화·중복 제거: %v %v", got, err)
	}
	if got, err := ParseDeciders(""); err != nil || len(got) != 0 {
		t.Errorf("빈 값: %v %v", got, err)
	}
	for _, bad := range []string{"a b", "a;b", "-lead", "x\ny", "a/b", "@@a", strings.Repeat("a", 40), "a`b", "a<b"} {
		if _, err := ParseDeciders(bad); err == nil {
			t.Errorf("%q: 거부돼야 함(코멘트에 그대로 들어간다)", bad)
		}
	}
}

func TestNotifiedKeysParsing(t *testing.T) {
	if len(notifiedKeys("마커 없음")) != 0 || len(notifiedKeys("<!-- uroboros:status notified= -->")) != 0 {
		t.Error("빈 마커")
	}
	body := "x\n<!-- uroboros:status notified=a#1,b#2 -->\n"
	if k := notifiedKeys(body); !k["a#1"] || !k["b#2"] || len(k) != 2 {
		t.Errorf("%v", k)
	}
	// 마커가 여러 개면 마지막 것을 쓴다(본문 안에 마커 문자열이 섞여도 끝의 것이 우선).
	if k := notifiedKeys("<!-- uroboros:status notified=old#1 -->\n<!-- uroboros:status notified=new#2 -->"); k["old#1"] || !k["new#2"] {
		t.Errorf("%v", k)
	}
}
