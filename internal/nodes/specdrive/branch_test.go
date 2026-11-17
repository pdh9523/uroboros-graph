package specdrive

import (
	"context"
	"errors"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/github"
)

type fakeCleaner struct {
	tips    map[string]string
	deleted []string
	err     error
}

func (f *fakeCleaner) RemoteTip(_ context.Context, b string) (string, error) { return f.tips[b], f.err }
func (f *fakeCleaner) DeleteRemote(_ context.Context, b string) error {
	f.deleted = append(f.deleted, b)
	return nil
}

type fakeMerged struct{ prs []github.PR }

func (f fakeMerged) ListPRs(context.Context, string) ([]github.PR, error) { return f.prs, nil }

func TestClearMergedLeftoverOnlyWhenTipEqualsMergedHead(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		tip    string
		merged []github.PR
		want   bool
	}{
		"끝 커밋이 병합된 PR의 head와 같음(남은 브랜치)": {"c1", []github.PR{{Head: "spec/A", SHA: "c1"}}, true},
		"병합 뒤 새 커밋이 붙음(사람의 작업일 수 있음)":    {"c2", []github.PR{{Head: "spec/A", SHA: "c1"}}, false},
		"병합된 PR이 없음(닫힌 PR·진행 중 작업)":      {"c1", nil, false},
		"다른 브랜치의 병합 PR":                  {"c1", []github.PR{{Head: "spec/B", SHA: "c1"}}, false},
		"원격에 브랜치가 없음":                    {"", []github.PR{{Head: "spec/A", SHA: "c1"}}, false},
	}
	for name, tc := range cases {
		c := &fakeCleaner{tips: map[string]string{"spec/A": tc.tip}}
		got, err := ClearMergedLeftover(ctx, c, fakeMerged{tc.merged}, "spec/A")
		if err != nil || got != tc.want {
			t.Errorf("%s: got=%v err=%v want=%v", name, got, err, tc.want)
		}
		if tc.want != (len(c.deleted) == 1) {
			t.Errorf("%s: 삭제 호출 %v", name, c.deleted)
		}
	}
}

func TestClearMergedLeftoverPropagatesErrors(t *testing.T) {
	c := &fakeCleaner{tips: map[string]string{"spec/A": "c1"}, err: errors.New("네트워크")}
	if _, err := ClearMergedLeftover(context.Background(), c, fakeMerged{}, "spec/A"); err == nil {
		t.Error("조회 오류는 삼키면 안 된다(삭제 여부를 모르는 채 진행하면 충돌한다)")
	}
}
