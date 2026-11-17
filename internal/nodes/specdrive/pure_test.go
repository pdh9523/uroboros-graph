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
	for _, frag := range []string{"A", "login.md", "8자 이상", "catalog.json은 절대 수정하지 않는다", QuestionFile, ContractFile("A"), E2EDir("A"), DecisionsFile("A")[:len("specs/")]} {
		if !strings.Contains(w, frag) {
			t.Errorf("작성 프롬프트에 %q 없음", frag)
		}
	}
	for _, frag := range []string{"BASE_URL", "import하거나 호출하지 않는다"} {
		if !strings.Contains(w, frag) {
			t.Errorf("작성 프롬프트에 %q 규칙이 없음", frag)
		}
	}
	rw := ReworkPrompt(r, nil, []Finding{{Where: "contract.md", Issue: "오류 코드 누락"}})
	if !strings.Contains(rw, "오류 코드 누락") || !strings.Contains(rw, "차단 지적") {
		t.Error("재작업 프롬프트에 차단 지적이 없음")
	}
	rv := ReviewPrompt(r, qas)
	if !strings.Contains(rv, "수정하지 않는다") || !strings.Contains(rv, "```json") {
		t.Error("리뷰 프롬프트가 읽기 전용/출력 형식을 명시하지 않음")
	}
	if !strings.Contains(rv, "구현 코드") {
		t.Error("리뷰 프롬프트에 구현 의존 E2E 점검이 없음")
	}
}

// 결정 분류(A/B/C) 설계가 프롬프트에 유지되는지 고정한다. 이 규칙들이 빠지면 사람 개입의 종류가 무너진다.
func TestDecisionPolicyInPrompts(t *testing.T) {
	r := core.Requirement{ID: "A"}
	w := WritePrompt(r, nil)
	for _, frag := range []string{
		"산출물을 쓰기 전에 반드시 질문한다",              // A: 생성 전 확인
		"A가 하나라도 있으면 산출물을 쓰지 말고 질문하고 종료한다", // 질문 후 멈춤
		"질문 개수에는 제한이 없다",                   // 질문 횟수를 줄이지 않는다
		"질문하지 않고 정하되 기록한다",                 // B: 차단 없이 기록
		"병합을 막지 않는다",                       // B 기록은 게이트와 무관
		ConventionsFile,                    // 규약 누적
	} {
		if !strings.Contains(w, frag) {
			t.Errorf("작성 프롬프트에 정책 %q 가 없음", frag)
		}
	}
	// 계약 본문에 항목마다 표시를 다는 방식으로 되돌아가면 안 된다.
	if strings.Contains(w, "[AI 해석") {
		t.Error("인라인 [AI 해석] 표시 규칙이 되살아남")
	}

	rv := ReviewPrompt(r, nil)
	for _, frag := range []string{"blocker — 병합을 막는다", "note — 병합을 막지 않는다", "A유형 결정을 질문 없이 조용히 정했다", "애매하면 blocker가 아니라 note", "C유형", `"severity"`} {
		if !strings.Contains(rv, frag) {
			t.Errorf("리뷰 프롬프트에 %q 가 없음", frag)
		}
	}
	if strings.Contains(rv, "[AI 해석") {
		t.Error("리뷰가 표시 누락을 지적하는 규칙이 되살아남")
	}
}

func TestSeverityParsingAndFiltering(t *testing.T) {
	out := "```json\n{\"findings\":[" +
		"{\"where\":\"a\",\"issue\":\"x\",\"severity\":\"blocker\"}," +
		"{\"where\":\"b\",\"issue\":\"y\",\"severity\":\"note\"}," +
		"{\"where\":\"c\",\"issue\":\"z\"}," + // 심각도 누락 → blocker(안전한 쪽)
		"{\"where\":\"d\",\"issue\":\"w\",\"severity\":\"???\"}]}\n```"
	fs, err := ParseFindings(out)
	if err != nil {
		t.Fatal(err)
	}
	if b, n := Blockers(fs), Notes(fs); len(b) != 3 || len(n) != 1 || n[0].Where != "b" {
		t.Errorf("blockers=%v notes=%v", b, n)
	}
}

func TestFormatReviewDistinguishesBlockersAndNotes(t *testing.T) {
	note := Finding{Where: "decisions.md", Issue: "이유 약함", Severity: SeverityNote}
	block := Finding{Where: "contract.md", Issue: "모순", Severity: SeverityBlocker}

	onlyNote := FormatReview("s", []Finding{note}, 0)
	if !strings.Contains(onlyNote, "차단 지적 없음") || !strings.Contains(onlyNote, "게이트를 통과") || strings.Contains(onlyNote, "재작업합니다") {
		t.Errorf("참고만 있으면 통과로 표시해야 함:\n%s", onlyNote)
	}
	both := FormatReview("s", []Finding{block, note}, 0)
	if !strings.Contains(both, "차단 지적 1건") || !strings.Contains(both, "참고 1건") || !strings.Contains(both, "재작업합니다") {
		t.Errorf("차단+참고 표시:\n%s", both)
	}
	// 마커 왕복에서 심각도가 보존된다.
	rec, ok := LastReview([]string{both})
	if !ok || len(rec.Blockers()) != 1 || len(Notes(rec.Findings)) != 1 {
		t.Errorf("심각도가 마커에 보존되지 않음: %+v", rec)
	}
}

func TestTrailingFailedReviewsCountsOnlyBlockers(t *testing.T) {
	note := FormatReview("s", []Finding{{Where: "a", Issue: "x", Severity: SeverityNote}}, 0)
	block := FormatReview("s", []Finding{{Where: "a", Issue: "x", Severity: SeverityBlocker}}, 0)
	if got := TrailingFailedReviews([]string{block, block, note}); got != 0 {
		t.Errorf("note만 있는 리뷰는 통과로 세야 함: %d", got)
	}
	if got := TrailingFailedReviews([]string{note, block, block}); got != 2 {
		t.Errorf("연속 blocker 리뷰 수: %d", got)
	}
}

func TestQuestionTitle(t *testing.T) {
	long := strings.Repeat("긴", 200)
	cases := []struct{ in, want string }{
		{"# 세션 종료 후 대화는?", "세션 종료 후 대화는?"},
		{"[질문] LOGIN-1: 계정 준비는?", "계정 준비는?"},
		{"## [질문] LOGIN-1: [질문] LOGIN-1: 중복", "중복"},
		{"LOGIN-1: 접두만", "접두만"},
		{"LOGIN-1 로그아웃: 인증 방식", "로그아웃: 인증 방식"}, // 세션이 ID를 공백으로 붙인 실제 사례
		{"[질문] LOGIN-1 계정 준비는?", "계정 준비는?"},
		{"LOGIN-10 다른 요구사항 이야기", "LOGIN-10 다른 요구사항 이야기"}, // 다른 ID는 접두로 보지 않는다
		{"LOGIN-1", "LOGIN-1"}, // ID만 있으면 비우지 않는다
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

func TestRenderAnswersSeparatesOwnAndOthers(t *testing.T) {
	r := core.Requirement{ID: "B"}
	out := renderAnswers(r, []QA{
		{Req: "B", Question: "내 질문", Answers: []string{"내 답"}},
		{Req: "A", Question: "스택은?", Answers: []string{"Go + gin"}},
	})
	ownIdx, othersIdx := strings.Index(out, "내 답"), strings.Index(out, "다른 요구사항에서 사람이 이미 답한 질문")
	if ownIdx < 0 || othersIdx < 0 || ownIdx > othersIdx {
		t.Fatalf("자기 답변이 먼저, 다른 요구사항 답변은 참고 절에 있어야 함:\n%s", out)
	}
	if !strings.Contains(out[othersIdx:], "[A] 질문: 스택은?") || !strings.Contains(out[othersIdx:], "Go + gin") {
		t.Errorf("다른 요구사항 답변에 출처(ID)가 표시돼야 함:\n%s", out)
	}
	if strings.Contains(out[:othersIdx], "Go + gin") {
		t.Error("다른 요구사항 답변이 자기 답변 절에 섞임")
	}
	// 다른 요구사항 답변만 있으면 자기 절은 '(없음)'.
	if o := renderAnswers(r, []QA{{Req: "A", Question: "q", Answers: []string{"a"}}}); !strings.HasPrefix(o, "(없음)") {
		t.Errorf("자기 답변이 없으면 (없음):\n%s", o)
	}
	// 다른 요구사항 답변이 없으면 참고 절 자체가 없다.
	if o := renderAnswers(r, nil); strings.Contains(o, "다른 요구사항") {
		t.Errorf("참고 절이 불필요하게 생김:\n%s", o)
	}
}

func TestAnswersCarryTheStalenessNoteOnlyWhenThereAreAnswers(t *testing.T) {
	r := core.Requirement{ID: "A"}
	with := renderAnswers(r, []QA{{Req: "A", Question: "q", Answers: []string{"기본값은 15분"}}})
	if !strings.Contains(with, "현재 기획서가 우선") || !strings.Contains(with, "스펙 결함으로 질문하지 않는다") {
		t.Errorf("답변이 있으면 시점 전제와 우선순위를 알려야 함:\n%s", with)
	}
	if without := renderAnswers(r, nil); strings.Contains(without, "현재 기획서가 우선") {
		t.Error("답변이 없으면 안내가 불필요")
	}
}
