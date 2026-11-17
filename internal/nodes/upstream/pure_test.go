package upstream

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

func writePlan(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHashPlans(t *testing.T) {
	root := t.TempDir()
	writePlan(t, root, "plan/login.md", "로그인")
	writePlan(t, root, "plan/sub/logout.md", "로그아웃")
	writePlan(t, root, "plan/notes.txt", "md가 아님")
	writePlan(t, root, "other/ignored.md", "plan 밖")

	got, err := HashPlans(root, "plan")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["plan/login.md"] == "" || got["plan/sub/logout.md"] == "" {
		t.Errorf("plan/ 아래 .md만, root 기준 슬래시 경로로: %v", got)
	}
	if got["plan/login.md"] != core.HashContent([]byte("로그인")) {
		t.Error("카탈로그와 같은 해시 함수를 써야 한다")
	}
	// 내용이 바뀌면 해시가 바뀐다.
	writePlan(t, root, "plan/login.md", "로그인(수정)")
	got2, _ := HashPlans(root, "plan")
	if got2["plan/login.md"] == got["plan/login.md"] {
		t.Error("내용을 바꿨는데 해시가 같음")
	}
	// plan 디렉터리가 아직 없으면 빈 맵이다.
	if m, err := HashPlans(t.TempDir(), "plan"); err != nil || len(m) != 0 {
		t.Errorf("기획서가 없을 때: %v %v", m, err)
	}
	if !SameHashes(map[string]string{"a": "1"}, map[string]string{"a": "1"}) || SameHashes(map[string]string{"a": "1"}, map[string]string{"a": "2"}) ||
		SameHashes(map[string]string{"a": "1"}, map[string]string{"a": "1", "b": "2"}) {
		t.Error("SameHashes")
	}
}

// ---- Apply ----

// baseCat은 확정된 A(login.md 근거), 확정된 B(A에 의존, logout.md 근거), 확정 전 C(search.md 근거)를 가진 카탈로그다.
func baseCat(t *testing.T) (*core.Catalog, map[string]string) {
	t.Helper()
	c := core.NewCatalog()
	for _, r := range []core.Requirement{
		{ID: "A", Title: "로그인", Sources: []string{"plan/login.md"}},
		{ID: "B", Title: "로그아웃", Sources: []string{"plan/logout.md"}, DependsOn: []string{"A"}},
		{ID: "C", Title: "검색", Sources: []string{"plan/search.md"}},
	} {
		if err := c.Register(r, core.Upstream, core.Human); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"A", "B"} {
		if err := c.Transition(id, core.Confirmed, core.SpecDrive, core.Human); err != nil {
			t.Fatal(err)
		}
	}
	plans := map[string]string{"plan/login.md": "h-login", "plan/logout.md": "h-logout", "plan/search.md": "h-search"}
	c.SetBaseline(plans)
	return c, plans
}

func status(c *core.Catalog, id string) core.Status { r, _ := c.Get(id); return r.Status }

func probs(ps []string) string { return strings.Join(ps, "\n") }

func TestApplyRegistersNewRequirementAndMovesBaseline(t *testing.T) {
	base, plans := baseCat(t)
	plans["plan/profile.md"] = "h-profile" // 새 기획서
	changes := base.DiffSources(plans)
	out, ps := Apply(base, Proposal{Register: []NewReq{{ID: "PROFILE-1", Title: "프로필 조회", Priority: 3, Sources: []string{"plan/profile.md"}}}}, plans, changes)
	if len(ps) != 0 {
		t.Fatalf("위반: %s", probs(ps))
	}
	if status(out, "PROFILE-1") != core.Registered {
		t.Errorf("새 요구사항은 registered로 시작: %v", status(out, "PROFILE-1"))
	}
	if !SameHashes(out.SourceHashes, plans) {
		t.Error("성공하면 기준점이 새 기획서 해시로 갱신돼야 함")
	}
	// 원본은 건드리지 않는다.
	if _, ok := base.Get("PROFILE-1"); ok || SameHashes(base.SourceHashes, plans) {
		t.Error("base 카탈로그가 변경됨")
	}
}

func TestApplyRequiresDecisionForEveryAffectedConfirmedRequirement(t *testing.T) {
	base, plans := baseCat(t)
	plans["plan/login.md"] = "h-login-v2" // A의 근거가 바뀜
	changes := base.DiffSources(plans)

	// 아무 판단도 없으면 거부 — 조용히 넘어가면 낡은 계약이 남는다.
	if _, ps := Apply(base, Proposal{}, plans, changes); !strings.Contains(probs(ps), "A(confirmed)") {
		t.Fatalf("영향받은 확정 요구사항을 빠뜨리면 거부해야 함: %v", ps)
	}
	// demote → 재확정 필요(B는 A에 의존하므로 함께 처리해야 한다).
	p := Proposal{Demote: []Reason{{ID: "A", Reason: "비밀번호 정책이 바뀜"}}}
	if _, ps := Apply(base, p, plans, changes); !strings.Contains(probs(ps), "B") {
		t.Fatalf("선행 A가 강등되면 의존하는 확정 B도 처리해야 함: %v", ps)
	}
	p.Demote = append(p.Demote, Reason{ID: "B", Reason: "선행 계약이 바뀜"})
	out, ps := Apply(base, p, plans, changes)
	if len(ps) != 0 {
		t.Fatalf("위반: %s", probs(ps))
	}
	if status(out, "A") != core.Reconfirm || status(out, "B") != core.Reconfirm {
		t.Errorf("A=%v B=%v", status(out, "A"), status(out, "B"))
	}
	// 영향 없음(keep)은 이유가 있어야 한다.
	if _, ps := Apply(base, Proposal{Keep: []Reason{{ID: "A"}}}, plans, changes); !strings.Contains(probs(ps), "이유가 비어") {
		t.Errorf("이유 없는 keep: %v", ps)
	}
	out, ps = Apply(base, Proposal{Keep: []Reason{{ID: "A", Reason: "오탈자 수정"}}}, plans, changes)
	if len(ps) != 0 || status(out, "A") != core.Confirmed {
		t.Errorf("keep이면 상태 유지: %v %v", ps, status(out, "A"))
	}
	// 같은 요구사항에 상충하는 판단을 줄 수 없다.
	both := Proposal{Demote: []Reason{{ID: "A", Reason: "x"}, {ID: "B", Reason: "y"}}, Keep: []Reason{{ID: "A", Reason: "z"}}}
	if _, ps := Apply(base, both, plans, changes); !strings.Contains(probs(ps), "동시에") {
		t.Errorf("demote와 keep 동시 지정: %v", ps)
	}
}

func TestApplyNotYetConfirmedRequirementsNeedNoDecision(t *testing.T) {
	base, plans := baseCat(t)
	plans["plan/search.md"] = "h-search-v2" // 확정 전 C의 근거가 바뀜 → 다음 spec-drive가 새 기획서를 읽는다
	out, ps := Apply(base, Proposal{}, plans, base.DiffSources(plans))
	if len(ps) != 0 {
		t.Fatalf("확정 전 요구사항은 판단이 필요 없다: %s", probs(ps))
	}
	if status(out, "C") != core.Registered {
		t.Error("상태가 바뀌면 안 됨")
	}
}

func TestApplyRemovedPlanFile(t *testing.T) {
	base, plans := baseCat(t)
	delete(plans, "plan/logout.md") // B의 근거가 사라짐
	changes := base.DiffSources(plans)

	if _, ps := Apply(base, Proposal{}, plans, changes); len(ps) == 0 {
		t.Fatal("사라진 기획서가 근거인 확정 요구사항을 방치하면 거부해야 함")
	}
	out, ps := Apply(base, Proposal{Deprecate: []Reason{{ID: "B", Reason: "로그아웃 화면 삭제"}}}, plans, changes)
	if len(ps) != 0 || status(out, "B") != core.Deprecated {
		t.Fatalf("폐기: %v %v", ps, status(out, "B"))
	}
	// keep으로 두면서 sources를 고치지 않으면 dangling 근거 → 거부.
	if _, ps := Apply(base, Proposal{Keep: []Reason{{ID: "B", Reason: "영향 없음"}}}, plans, changes); !strings.Contains(probs(ps), "존재하지 않는다") {
		t.Errorf("사라진 파일을 sources로 가진 채 유지: %v", ps)
	}
	// 다른 기획서로 근거를 옮기면 유지할 수 있다.
	src := []string{"plan/login.md"}
	out, ps = Apply(base, Proposal{Keep: []Reason{{ID: "B", Reason: "로그인 문서로 통합됨"}}, Update: []ReqUpdate{{ID: "B", Sources: &src}}}, plans, changes)
	if len(ps) != 0 || !reflect.DeepEqual(func() []string { r, _ := out.Get("B"); return r.Sources }(), src) {
		t.Errorf("근거 이전: %v", ps)
	}
}

func TestApplyEveryPlanFileMustBeCoveredOrIgnored(t *testing.T) {
	base, plans := baseCat(t)
	plans["plan/glossary.md"] = "h-glossary"
	changes := base.DiffSources(plans)
	if _, ps := Apply(base, Proposal{}, plans, changes); !strings.Contains(probs(ps), "plan/glossary.md") {
		t.Fatalf("어떤 요구사항에도 반영되지 않은 기획서는 거부: %v", ps)
	}
	if _, ps := Apply(base, Proposal{Ignore: []PathReason{{Path: "plan/glossary.md"}}}, plans, changes); !strings.Contains(probs(ps), "이유가 비어") {
		t.Errorf("이유 없는 ignore: %v", ps)
	}
	if _, ps := Apply(base, Proposal{Ignore: []PathReason{{Path: "plan/없음.md", Reason: "x"}}}, plans, changes); !strings.Contains(probs(ps), "존재하지 않는 기획서") {
		t.Errorf("없는 파일 ignore: %v", ps)
	}
	if out, ps := Apply(base, Proposal{Ignore: []PathReason{{Path: "plan/glossary.md", Reason: "용어집"}}}, plans, changes); len(ps) != 0 || out == nil {
		t.Errorf("이유와 함께 제외: %v", ps)
	}
}

func TestApplyValidatesRegistrations(t *testing.T) {
	base, plans := baseCat(t)
	cases := map[string]NewReq{
		"ID 형식 오류":   {ID: "1bad", Title: "t", Sources: []string{"plan/login.md"}},
		"공백 ID":      {ID: "has space", Title: "t", Sources: []string{"plan/login.md"}},
		"_로 시작(예약)":  {ID: "_x", Title: "t", Sources: []string{"plan/login.md"}},
		"제목 없음":      {ID: "N-1", Title: " ", Sources: []string{"plan/login.md"}},
		"근거 없음":      {ID: "N-1", Title: "t"},
		"존재하지 않는 근거": {ID: "N-1", Title: "t", Sources: []string{"plan/없음.md"}},
		"중복 ID":      {ID: "A", Title: "t", Sources: []string{"plan/login.md"}},
		"존재하지 않는 선행": {ID: "N-1", Title: "t", Sources: []string{"plan/login.md"}, DependsOn: []string{"없음"}},
		"자기 의존":      {ID: "N-1", Title: "t", Sources: []string{"plan/login.md"}, DependsOn: []string{"N-1"}},
	}
	for name, nr := range cases {
		if _, ps := Apply(base, Proposal{Register: []NewReq{nr}}, plans, base.DiffSources(plans)); len(ps) == 0 {
			t.Errorf("%s: 거부돼야 함", name)
		}
	}
	// 같은 제안 안에서 먼저 등록한 요구사항을 선행으로 쓸 수 있다.
	ok := Proposal{Register: []NewReq{
		{ID: "N-1", Title: "먼저", Sources: []string{"plan/login.md"}},
		{ID: "N-2", Title: "나중", Sources: []string{"plan/login.md"}, DependsOn: []string{"N-1"}},
	}}
	if out, ps := Apply(base, ok, plans, base.DiffSources(plans)); len(ps) != 0 || out == nil {
		t.Errorf("제안 안의 선행: %v", ps)
	}
}

func TestApplyCannotBypassTransitionRules(t *testing.T) {
	base, plans := baseCat(t)
	changes := base.DiffSources(plans)
	// 확정 전(registered) 요구사항은 강등할 수 없다(core의 전이 규칙).
	if _, ps := Apply(base, Proposal{Demote: []Reason{{ID: "C", Reason: "x"}}}, plans, changes); len(ps) == 0 {
		t.Error("registered는 강등 대상이 아님")
	}
	// 없는 요구사항.
	if _, ps := Apply(base, Proposal{Demote: []Reason{{ID: "없음", Reason: "x"}}}, plans, changes); len(ps) == 0 {
		t.Error("없는 요구사항")
	}
	// 확정된 요구사항의 선행은 수정으로 바꿀 수 없다(확정된 계약의 근거가 조용히 바뀐다).
	deps := []string{"C"}
	if _, ps := Apply(base, Proposal{Update: []ReqUpdate{{ID: "B", DependsOn: &deps}}}, plans, changes); len(ps) == 0 {
		t.Error("확정된 요구사항의 선행 수정은 거부돼야 함")
	}
	// 요구사항을 폐기하면 그 근거 기획서가 어떤 요구사항에도 속하지 않게 된다 → 정리하거나 이유와 함께 제외해야 한다.
	if _, ps := Apply(base, Proposal{Deprecate: []Reason{{ID: "C", Reason: "범위에서 제외"}}}, plans, changes); !strings.Contains(probs(ps), "plan/search.md") {
		t.Fatalf("폐기 후 남은 기획서는 고아로 거부돼야 함: %v", ps)
	}
	out, ps := Apply(base, Proposal{
		Deprecate: []Reason{{ID: "C", Reason: "범위에서 제외"}},
		Ignore:    []PathReason{{Path: "plan/search.md", Reason: "범위에서 제외된 기능의 기획서"}},
	}, plans, changes)
	if len(ps) != 0 || status(out, "C") != core.Deprecated {
		t.Fatalf("폐기 + 기획서 제외: %v", ps)
	}
	// 폐기된 요구사항은 수정할 수 없다.
	title := "새 제목"
	if _, ps := Apply(base, Proposal{Deprecate: []Reason{{ID: "C", Reason: "x"}}, Update: []ReqUpdate{{ID: "C", Title: &title}},
		Ignore: []PathReason{{Path: "plan/search.md", Reason: "x"}}}, plans, changes); !strings.Contains(probs(ps), "폐기된") {
		t.Error("폐기한 요구사항을 같은 제안에서 수정할 수 없어야 함")
	}
}

func TestApplyIsAtomic(t *testing.T) {
	base, plans := baseCat(t)
	before, _ := base.Marshal()
	bad := Proposal{
		Register: []NewReq{{ID: "OK-1", Title: "정상", Sources: []string{"plan/login.md"}}},
		Demote:   []Reason{{ID: "없음", Reason: "x"}}, // 하나가 틀리면 전체를 거부한다
	}
	out, ps := Apply(base, bad, plans, base.DiffSources(plans))
	if out != nil || len(ps) == 0 {
		t.Fatalf("위반이 있으면 결과를 돌려주면 안 됨: %v %v", out, ps)
	}
	if after, _ := base.Marshal(); string(after) != string(before) {
		t.Error("거부된 제안이 base를 바꿈")
	}
}

func TestParseProposalRejectsUnknownFields(t *testing.T) {
	if _, err := ParseProposal([]byte(`{"register":[],"status":"confirmed"}`)); err == nil {
		t.Error("AI가 status 같은 필드로 상태를 건드리려 하면 거부해야 함")
	}
	if _, err := ParseProposal([]byte(`{"deprecat":[{"id":"A","reason":"x"}]}`)); err == nil {
		t.Error("오타로 의도가 조용히 사라지면 안 됨")
	}
	if _, err := ParseProposal([]byte(`{깨짐`)); err == nil {
		t.Error("깨진 JSON")
	}
	p, err := ParseProposal([]byte(`{"register":[{"id":"X-1","title":"t","priority":2,"dependsOn":[],"sources":["plan/a.md"]}],"notes":"n"}`))
	if err != nil || len(p.Register) != 1 || p.Notes != "n" {
		t.Errorf("%+v %v", p, err)
	}
}

// ---- 게이트 ----

func TestCheckPR(t *testing.T) {
	base, plans := baseCat(t)

	clone := func() *core.Catalog {
		c, err := specdrive.CloneCatalog(base)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	if ps := CheckPR(base, clone(), plans); len(ps) != 0 {
		t.Errorf("변경 없는 PR은 통과: %v", ps)
	}

	// 정상: 강등 + 새 요구사항 등록 + 기준점 갱신
	ok := clone()
	ok.Transition("A", core.Reconfirm, core.Upstream, core.Human)
	ok.Register(core.Requirement{ID: "N-1", Title: "t", Sources: []string{"plan/login.md"}}, core.Upstream, core.Human)
	if ps := CheckPR(base, ok, plans); len(ps) != 0 {
		t.Errorf("정상 변경: %v", ps)
	}

	// 기준점이 실제 기획서와 다르면(제안 미적용 또는 PR 이후 기획서 변경) 거부
	stale := clone()
	if ps := CheckPR(base, stale, map[string]string{"plan/login.md": "다른 해시", "plan/logout.md": "h-logout", "plan/search.md": "h-search"}); !strings.Contains(probs(ps), "기준점") {
		t.Errorf("기준점 불일치: %v", ps)
	}

	// 삭제 금지
	deleted := clone()
	deleted.Requirements = deleted.Requirements[1:]
	if ps := CheckPR(base, deleted, plans); !strings.Contains(probs(ps), "삭제할 수 없다") {
		t.Errorf("요구사항 삭제: %v", ps)
	}

	// AI가 카탈로그를 직접 고쳐 상태를 올리는 것을 막는다.
	for name, mut := range map[string]func(*core.Catalog){
		"registered → confirmed": func(c *core.Catalog) {
			for i := range c.Requirements {
				if c.Requirements[i].ID == "C" {
					c.Requirements[i].Status = core.Confirmed
				}
			}
		},
		"confirmed → verified": func(c *core.Catalog) {
			for i := range c.Requirements {
				if c.Requirements[i].ID == "A" {
					c.Requirements[i].Status = core.Verified
				}
			}
		},
		"새 요구사항을 confirmed로 등록": func(c *core.Catalog) {
			c.Requirements = append(c.Requirements, core.Requirement{ID: "X", Title: "t", Status: core.Confirmed, Sources: []string{"plan/login.md"}})
		},
	} {
		h := clone()
		mut(h)
		if ps := CheckPR(base, h, plans); len(ps) == 0 {
			t.Errorf("%s: 거부돼야 함", name)
		}
	}
}

// ---- 마커·프롬프트 ----

func TestMarkersRoundTrip(t *testing.T) {
	p := Proposal{Register: []NewReq{{ID: "X-1", Title: "제목", Sources: []string{"plan/x.md"}}}, Notes: "--> 와 <!-- 가 있어도"}
	comments := []string{"사람 코멘트", FormatProposal(p, core.SourceChanges{Added: []string{"plan/x.md"}}), "다른 코멘트"}
	prev, problems, newer := lastState(comments)
	if prev == nil || prev.Register[0].ID != "X-1" || len(problems) != 0 || newer {
		t.Fatalf("%+v %v %v", prev, problems, newer)
	}

	comments = append(comments, FormatProblems([]string{"위반 하나", "위반 둘"}))
	prev, problems, newer = lastState(comments)
	if prev == nil || len(problems) != 2 || !newer {
		t.Errorf("위반이 더 최근이면 newer: %+v %v %v", prev, problems, newer)
	}
	// 그 뒤에 새 제안이 적용되면 위반은 더 이상 최근이 아니다.
	comments = append(comments, FormatProposal(Proposal{}, core.SourceChanges{}))
	if _, _, newer := lastState(comments); newer {
		t.Error("적용 성공 뒤에는 위반이 최근이 아님")
	}
}

func TestTrailingProblems(t *testing.T) {
	bad := FormatProblems([]string{"x"})
	good := FormatProposal(Proposal{}, core.SourceChanges{})
	cases := []struct {
		in   []string
		want int
	}{{nil, 0}, {[]string{bad, bad, bad}, 3}, {[]string{bad, good, bad}, 1}, {[]string{bad, bad, good}, 0}, {[]string{bad, "일반", bad}, 2}}
	for i, c := range cases {
		if got := TrailingProblems(c.in); got != c.want {
			t.Errorf("case %d: got %d want %d", i, got, c.want)
		}
	}
}

func TestPromptsCarryEverythingTheSessionNeeds(t *testing.T) {
	base, plans := baseCat(t)
	plans["plan/login.md"] = "v2"
	plans["plan/new.md"] = "n"
	changes := base.DiffSources(plans)
	qas := []specdrive.QA{{Req: PseudoReq, Question: "분할 기준?", Answers: []string{"화면당 하나"}}}
	prev := &Proposal{Demote: []Reason{{ID: "A", Reason: "이전 제안"}}}

	p := ProposePrompt(base, changes, "plan", qas, Feedback{Previous: prev, Problems: []string{"위반-고아 기획서"},
		Blockers: []specdrive.Finding{{Where: "A", Issue: "차단-영향 판단 부당"}}})
	for _, frag := range []string{
		"변경됨: plan/login.md", "추가됨: plan/new.md", // 변경 내용
		"A [confirmed] 로그인", "B [confirmed]", // 현재 카탈로그
		"화면당 하나",                            // 사람 답변
		"이전 제안", "위반-고아 기획서", "차단-영향 판단 부당", // 피드백(세션은 stateless)
		ProposalFile, specdrive.QuestionFile, "git log -p", "하나도 빠뜨리지 않고", "상태(registered, confirmed 등)는 쓰지 않는다",
	} {
		if !strings.Contains(p, frag) {
			t.Errorf("제안 프롬프트에 %q 없음", frag)
		}
	}
	if strings.Contains(ProposePrompt(base, changes, "plan", nil, Feedback{}), "직전에 적용한 제안") {
		t.Error("피드백이 없으면 이전 제안 절이 없어야 함")
	}

	r := ReviewPrompt(base, changes, "plan", "main", qas)
	for _, frag := range []string{"수정하지 않는다", "git diff origin/main...HEAD -- catalog.json", "blocker — 병합을 막는다", "note — 병합을 막지 않는다",
		"기획서에 없는 요구사항을 등록했다", "영향 없음(keep)", "```json", `"severity"`, "애매하면 blocker가 아니라 note"} {
		if !strings.Contains(r, frag) {
			t.Errorf("리뷰 프롬프트에 %q 없음", frag)
		}
	}
}

func TestFormatProposalIsReadableForTheHumanApprover(t *testing.T) {
	out := FormatProposal(Proposal{
		Register:  []NewReq{{ID: "N-1", Title: "새 기능", Sources: []string{"plan/n.md"}}},
		Demote:    []Reason{{ID: "A", Reason: "정책 변경"}},
		Deprecate: []Reason{{ID: "B", Reason: "화면 삭제"}},
		Keep:      []Reason{{ID: "C", Reason: "오탈자"}},
		Notes:     "메모입니다",
	}, core.SourceChanges{Added: []string{"a"}, Changed: []string{"b", "c"}, Removed: []string{"d"}})
	for _, frag := range []string{"추가 1 · 변경 2 · 삭제 1", "`N-1` 새 기능", "강등(재확정 필요)", "정책 변경", "폐기", "화면 삭제", "영향 없음", "오탈자", "메모입니다", "기준점이 됩니다"} {
		if !strings.Contains(out, frag) {
			t.Errorf("사람이 읽는 요약에 %q 없음:\n%s", frag, out)
		}
	}
}
