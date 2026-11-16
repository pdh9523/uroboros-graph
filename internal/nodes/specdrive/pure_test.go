package specdrive

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

func baseCatalog(t *testing.T) *core.Catalog {
	t.Helper()
	c := core.NewCatalog()
	for _, r := range []core.Requirement{{ID: "A", Title: "a"}, {ID: "B", Title: "b", DependsOn: []string{"A"}}} {
		if err := c.Register(r, core.Upstream, core.Human); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func goodFS(id string) fstest.MapFS {
	return fstest.MapFS{
		ContractFile(id):          {Data: []byte("POST /x")},
		AcceptanceFile(id):        {Data: []byte("- 사용자는 ...")},
		E2EDir(id) + "/x_test.kt": {Data: []byte("test")},
	}
}

func confirmedHead(t *testing.T, base *core.Catalog, id string) *core.Catalog {
	t.Helper()
	h, err := CloneCatalog(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyConfirm(h, id); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestCheckPRPasses(t *testing.T) {
	base := baseCatalog(t)
	if p := CheckPR(base, confirmedHead(t, base, "A"), "A", goodFS("A")); len(p) != 0 {
		t.Errorf("정상 PR인데 문제 발견: %v", p)
	}
}

func TestCheckPRRejectsTampering(t *testing.T) {
	base := baseCatalog(t)

	// AI가 다른 요구사항의 상태까지 바꾼 경우
	head := confirmedHead(t, base, "A")
	if err := head.Transition("B", core.Confirmed, core.SpecDrive, core.Human); err != nil {
		t.Fatal(err)
	}
	if p := CheckPR(base, head, "A", goodFS("A")); !strings.Contains(strings.Join(p, "|"), "catalog.json") {
		t.Errorf("다른 요구사항 변경을 못 잡음: %v", p)
	}

	// 확정 전이를 적용하지 않은 경우
	if p := CheckPR(base, base, "A", goodFS("A")); len(p) == 0 {
		t.Error("확정되지 않았는데 통과")
	}

	// 기획서 기준점(sourceHashes)을 건드린 경우
	head2 := confirmedHead(t, base, "A")
	head2.SetBaseline(map[string]string{"x.md": "h"})
	if p := CheckPR(base, head2, "A", goodFS("A")); len(p) == 0 {
		t.Error("기준점 변경이 통과")
	}

	// 선행 요구사항이 확정되지 않은 B를 확정하려는 경우
	if p := CheckPR(base, confirmedHead(t, base, "A"), "B", goodFS("B")); len(p) == 0 {
		t.Error("선행 미확정인데 B 확정이 통과")
	}
}

func TestCheckPRRequiresArtifacts(t *testing.T) {
	base := baseCatalog(t)
	head := confirmedHead(t, base, "A")

	fs1 := goodFS("A")
	delete(fs1, ContractFile("A"))
	fs2 := goodFS("A")
	fs2[AcceptanceFile("A")] = &fstest.MapFile{Data: []byte("  \n")}
	fs3 := goodFS("A")
	delete(fs3, E2EDir("A")+"/x_test.kt")

	for name, fsys := range map[string]fstest.MapFS{"계약 없음": fs1, "인수 조건 비어 있음": fs2, "E2E 없음": fs3} {
		if p := CheckPR(base, head, "A", fsys); len(p) == 0 {
			t.Errorf("%s: 통과해서는 안 됨", name)
		}
	}
}

func TestParseFindings(t *testing.T) {
	out := "검토했습니다.\n```json\n{\"findings\":[]}\n```\n\n최종:\n```json\n{\"findings\":[{\"where\":\"a.md\",\"issue\":\"누락\"}]}\n```"
	fs, err := ParseFindings(out)
	if err != nil || len(fs) != 1 || fs[0].Where != "a.md" {
		t.Errorf("마지막 블록을 읽어야 함: %v %v", fs, err)
	}
	if fs, err := ParseFindings("```json\n{\"findings\":[]}\n```"); err != nil || len(fs) != 0 {
		t.Errorf("빈 지적: %v %v", fs, err)
	}
	for _, bad := range []string{"문제 없음", "```json\n{깨짐\n```"} {
		if _, err := ParseFindings(bad); err == nil {
			t.Errorf("지적 없음으로 오인하면 안 됨: %q", bad)
		}
	}
}

func TestReviewMarkerRoundTrip(t *testing.T) {
	fs := []Finding{{Where: "a.md", Issue: "--> 를 포함한 문장 <!-- 도"}}
	comment := FormatReview("abc123", fs, 0.5)
	rec, ok := LastReview([]string{"사람 코멘트", comment, "다른 코멘트"})
	if !ok || rec.SHA != "abc123" || len(rec.Findings) != 1 || rec.Findings[0].Issue != fs[0].Issue {
		t.Errorf("왕복 실패: %+v ok=%v", rec, ok)
	}
	if _, ok := LastReview([]string{"없음"}); ok {
		t.Error("마커 없는데 ok")
	}
}

func TestTrailingFailedReviews(t *testing.T) {
	bad := FormatReview("s", []Finding{{Where: "a", Issue: "x"}}, 0)
	good := FormatReview("s", nil, 0)
	cases := []struct {
		in   []string
		want int
	}{
		{nil, 0}, {[]string{bad, bad, bad}, 3}, {[]string{bad, good, bad}, 1}, {[]string{bad, bad, good}, 0},
		{[]string{bad, "일반 코멘트", bad}, 2},
	}
	for i, c := range cases {
		if got := TrailingFailedReviews(c.in); got != c.want {
			t.Errorf("case %d: got %d want %d", i, got, c.want)
		}
	}
}

func TestIDFromBranch(t *testing.T) {
	if id, ok := IDFromBranch("spec/LOGIN-1"); !ok || id != "LOGIN-1" {
		t.Error(id, ok)
	}
	for _, b := range []string{"dev/A", "spec/", "main"} {
		if _, ok := IDFromBranch(b); ok {
			t.Errorf("%q 는 spec 브랜치가 아님", b)
		}
	}
}

func TestPromptsCarryContext(t *testing.T) {
	r := core.Requirement{ID: "A", Title: "로그인", Sources: []string{"login.md"}}
	qas := []QA{{Question: "비밀번호 정책?", Answers: []string{"8자 이상"}}}
	w := WritePrompt(r, qas)
	for _, frag := range []string{"A", "login.md", "8자 이상", "catalog.json은 절대 수정하지 않는다", QuestionFile, ContractFile("A"), E2EDir("A")} {
		if !strings.Contains(w, frag) {
			t.Errorf("작성 프롬프트에 %q 없음", frag)
		}
	}
	for _, frag := range []string{"[AI 해석", "BASE_URL", "import하거나 호출하지 않는다"} {
		if !strings.Contains(w, frag) {
			t.Errorf("작성 프롬프트에 %q 규칙이 없음", frag)
		}
	}
	rw := ReworkPrompt(r, nil, []Finding{{Where: "contract.md", Issue: "오류 코드 누락"}})
	if !strings.Contains(rw, "오류 코드 누락") {
		t.Error("재작업 프롬프트에 지적이 없음")
	}
	rv := ReviewPrompt(r, qas)
	if !strings.Contains(rv, "수정하지 않는다") || !strings.Contains(rv, "```json") {
		t.Error("리뷰 프롬프트가 읽기 전용/출력 형식을 명시하지 않음")
	}
	for _, frag := range []string{"구현 코드", "[AI 해석"} {
		if !strings.Contains(rv, frag) {
			t.Errorf("리뷰 프롬프트에 %q 점검이 없음", frag)
		}
	}
}

func TestQuestionTitle(t *testing.T) {
	long := strings.Repeat("긴", 200)
	cases := []struct{ in, want string }{
		{"# 세션 종료 후 대화는?", "세션 종료 후 대화는?"},
		{"[질문] LOGIN-1: 계정 준비는?", "계정 준비는?"},
		{"## [질문] LOGIN-1: [질문] LOGIN-1: 중복", "중복"},
		{"LOGIN-1: 접두만", "접두만"},
	}
	for _, c := range cases {
		if got := QuestionTitle("LOGIN-1", c.in); got != c.want {
			t.Errorf("%q → %q, 기대 %q", c.in, got, c.want)
		}
	}
	if got := QuestionTitle("A", long); len([]rune(got)) != 80 || !strings.HasSuffix(got, "…") {
		t.Errorf("긴 제목을 80자로 줄여야 함: %d자", len([]rune(got)))
	}
}
