package core

import (
	"errors"
	"reflect"
	"testing"
)

func newCat(t *testing.T, reqs ...Requirement) *Catalog {
	t.Helper()
	c := NewCatalog()
	for _, r := range reqs {
		if err := c.Register(r, Upstream, Human); err != nil {
			t.Fatalf("register %s: %v", r.ID, err)
		}
	}
	return c
}

func status(c *Catalog, id string) Status { r, _ := c.Get(id); return r.Status }

func TestTransitionRules(t *testing.T) {
	cases := []struct {
		name     string
		from, to Status
		node     Node
		appr     Approval
		ok       bool
	}{
		{"등록", "", Registered, Upstream, Human, true},
		{"등록은 사람 승인 필수", "", Registered, Upstream, Auto, false},
		{"다른 노드는 등록 불가", "", Registered, SpecDrive, Human, false},
		{"확정", Registered, Confirmed, SpecDrive, Human, true},
		{"재확정", Reconfirm, Confirmed, SpecDrive, Human, true},
		{"확정은 자동 승인 불가", Registered, Confirmed, SpecDrive, Auto, false},
		{"dev는 확정 불가", Registered, Confirmed, Dev, Human, false},
		{"검증 승격은 자동 허용", Confirmed, Verified, Verify, Auto, true},
		{"검증 승격 사람도 가능", Confirmed, Verified, Verify, Human, true},
		{"audit은 검증 승격 불가", Confirmed, Verified, Audit, Auto, false},
		{"한 단계 건너뛰기 금지", Registered, Verified, Verify, Auto, false},
		{"감사는 검증됨을 확정으로 자동 되돌림", Verified, Confirmed, Audit, Auto, true},
		{"검증됨 되돌림은 감사만", Verified, Confirmed, Verify, Auto, false},
		{"검증됨 되돌림은 upstream도 불가(재확정 경로를 써야 함)", Verified, Confirmed, Upstream, Human, false},
		{"감사는 확정 아닌 상태를 건드릴 수 없음", Confirmed, Registered, Audit, Auto, false},
		{"감사는 폐기 불가", Verified, Deprecated, Audit, Auto, false},
		{"감사는 재확정 강등 불가(스펙 변경은 사람 경로)", Verified, Reconfirm, Audit, Auto, false},
		{"강등", Confirmed, Reconfirm, SpecDrive, Human, true},
		{"검증됨 강등", Verified, Reconfirm, Upstream, Human, true},
		{"강등 없이 등록으로 복귀 금지", Confirmed, Registered, Upstream, Human, false},
		{"폐기", Confirmed, Deprecated, Upstream, Human, true},
		{"폐기는 종단", Deprecated, Registered, Upstream, Human, false},
	}
	for _, tc := range cases {
		err := CheckTransition(tc.from, tc.to, tc.node, tc.appr)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err=%v, 기대 ok=%v", tc.name, err, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrTransition) {
			t.Errorf("%s: ErrTransition이 아님: %v", tc.name, err)
		}
	}
}

func TestConfirmRequiresDependencies(t *testing.T) {
	c := newCat(t,
		Requirement{ID: "A"},
		Requirement{ID: "B", DependsOn: []string{"A"}},
	)
	if err := c.Transition("B", Confirmed, SpecDrive, Human); !errors.Is(err, ErrTransition) {
		t.Fatalf("선행 미확정인데 확정됨: %v", err)
	}
	if err := c.Transition("A", Confirmed, SpecDrive, Human); err != nil {
		t.Fatal(err)
	}
	if err := c.Transition("B", Confirmed, SpecDrive, Human); err != nil {
		t.Fatalf("선행 확정 후 확정 실패: %v", err)
	}
}

func TestRegisterValidation(t *testing.T) {
	c := newCat(t, Requirement{ID: "A"})
	if err := c.Register(Requirement{ID: "A"}, Upstream, Human); err == nil {
		t.Error("중복 ID 허용됨")
	}
	if err := c.Register(Requirement{ID: "X", DependsOn: []string{"X"}}, Upstream, Human); err == nil {
		t.Error("자기 의존 허용됨")
	}
	if err := c.Register(Requirement{ID: "Y", DependsOn: []string{"없음"}}, Upstream, Human); err == nil {
		t.Error("미존재 선행 허용됨")
	}
	if _, ok := c.Get("Y"); ok {
		t.Error("실패한 등록이 롤백되지 않음")
	}
}

func TestCycleRejected(t *testing.T) {
	_, err := Parse([]byte(`{"version":1,"requirements":[
	 {"id":"A","status":"registered","dependsOn":["B"]},
	 {"id":"B","status":"registered","dependsOn":["A"]}]}`))
	if err == nil {
		t.Fatal("순환 의존성이 통과됨")
	}
}

func TestSelect(t *testing.T) {
	c := newCat(t,
		Requirement{ID: "A", Priority: 2},
		Requirement{ID: "B", Priority: 1},
		Requirement{ID: "C", Priority: 1, DependsOn: []string{"A"}}, // 선행 미확정 → 제외
		Requirement{ID: "D", Priority: 3},
		Requirement{ID: "E", Priority: 0},
	)
	ids := func(rs []Requirement) []string {
		var o []string
		for _, r := range rs {
			o = append(o, r.ID)
		}
		return o
	}
	in := SelectInput{Statuses: []Status{Registered}, Blocked: map[string]bool{"E": true}, MaxConcurrent: 10}
	if got, want := ids(c.Select(in)), []string{"B", "A", "D"}; !reflect.DeepEqual(got, want) {
		t.Errorf("우선순위/제외: got %v want %v", got, want)
	}
	in.MaxConcurrent, in.InFlight = 3, 1 // 여유 슬롯 2
	if got, want := ids(c.Select(in)), []string{"B", "A"}; !reflect.DeepEqual(got, want) {
		t.Errorf("동시작업 한도: got %v want %v", got, want)
	}
	in.InFlight = 3
	if got := c.Select(in); got != nil {
		t.Errorf("한도 소진인데 선택됨: %v", got)
	}
	// A 확정 후에는 C가 후보가 된다.
	if err := c.Transition("A", Confirmed, SpecDrive, Human); err != nil {
		t.Fatal(err)
	}
	in = SelectInput{Statuses: []Status{Registered}, MaxConcurrent: 10}
	if got := ids(c.Select(in)); !contains2(got, "C") {
		t.Errorf("선행 확정 후 C가 선택되지 않음: %v", got)
	}
}

func contains2(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestDiffSourcesAndAffected(t *testing.T) {
	c := newCat(t,
		Requirement{ID: "A", Sources: []string{"login.md"}},
		Requirement{ID: "B", Sources: []string{"main.md", "login.md"}},
		Requirement{ID: "C", Sources: []string{"old.md"}},
	)
	c.SetBaseline(map[string]string{"login.md": "h1", "main.md": "h2", "old.md": "h3"})

	same := map[string]string{"login.md": "h1", "main.md": "h2", "old.md": "h3"}
	if !c.DiffSources(same).Empty() {
		t.Error("변경 없는데 변경으로 감지됨")
	}

	cur := map[string]string{"login.md": "h1x", "main.md": "h2", "new.md": "h4"} // old.md 삭제
	d := c.DiffSources(cur)
	want := SourceChanges{Added: []string{"new.md"}, Changed: []string{"login.md"}, Removed: []string{"old.md"}}
	if !reflect.DeepEqual(d, want) {
		t.Fatalf("got %+v want %+v", d, want)
	}
	if got, w := c.AffectedBy(d), []string{"A", "B", "C"}; !reflect.DeepEqual(got, w) {
		t.Errorf("영향받는 요구사항: got %v want %v", got, w)
	}

	// 기준점은 명시적으로 갱신해야 바뀐다.
	c.SetBaseline(cur)
	if !c.DiffSources(cur).Empty() {
		t.Error("기준점 갱신 후에도 변경으로 감지됨")
	}
}

func TestMarshalRoundTripIsStable(t *testing.T) {
	c := newCat(t, Requirement{ID: "B"}, Requirement{ID: "A", Sources: []string{"x.md"}})
	c.SetBaseline(map[string]string{"z.md": "1", "a.md": "2"})
	b1, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	c2, err := Parse(b1)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := c2.Marshal()
	if string(b1) != string(b2) {
		t.Errorf("직렬화가 안정적이지 않음:\n%s\n%s", b1, b2)
	}
	if c2.Requirements[0].ID != "A" {
		t.Error("ID순 정렬 아님")
	}
}

func TestHashContent(t *testing.T) {
	if HashContent([]byte("a")) == HashContent([]byte("b")) || HashContent([]byte("a")) != HashContent([]byte("a")) {
		t.Error("해시가 결정적이지 않거나 충돌")
	}
}

func TestSetDependsOn(t *testing.T) {
	c := newCat(t, Requirement{ID: "A"}, Requirement{ID: "B"}, Requirement{ID: "C", DependsOn: []string{"A"}})

	if err := c.SetDependsOn("B", []string{"A"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := c.Get("B"); len(r.DependsOn) != 1 || r.DependsOn[0] != "A" {
		t.Errorf("선행이 반영되지 않음: %+v", r)
	}
	// 선행이 생기면 선행이 확정되기 전에는 B를 확정할 수 없다(기존 게이트와 연결).
	if err := c.Transition("B", Confirmed, SpecDrive, Human); !errors.Is(err, ErrTransition) {
		t.Errorf("선행 미확정인데 확정됨: %v", err)
	}
	// 교체·비우기
	if err := c.SetDependsOn("C", nil); err != nil {
		t.Fatal(err)
	}
	if r, _ := c.Get("C"); len(r.DependsOn) != 0 {
		t.Errorf("비우기 실패: %+v", r)
	}
}

func TestSetDependsOnRejectsInvalidAndLeavesCatalogUnchanged(t *testing.T) {
	c := newCat(t, Requirement{ID: "A"}, Requirement{ID: "B", DependsOn: []string{"A"}})
	before, _ := c.Marshal()

	cases := map[string]struct {
		id   string
		deps []string
	}{
		"자기 의존":     {"A", []string{"A"}},
		"미존재 선행":    {"A", []string{"없음"}},
		"순환(A→B→A)": {"A", []string{"B"}},
		"미존재 요구사항":  {"Z", []string{"A"}},
	}
	for name, tc := range cases {
		if err := c.SetDependsOn(tc.id, tc.deps); err == nil {
			t.Errorf("%s: 거부돼야 함", name)
		}
	}
	if after, _ := c.Marshal(); string(after) != string(before) {
		t.Errorf("실패한 수정이 카탈로그를 바꿈:\n%s\n---\n%s", before, after)
	}
}

func TestSetDependsOnOnlyBeforeConfirmation(t *testing.T) {
	c := newCat(t, Requirement{ID: "A"}, Requirement{ID: "B"})
	if err := c.Transition("B", Confirmed, SpecDrive, Human); err != nil {
		t.Fatal(err)
	}
	if err := c.SetDependsOn("B", []string{"A"}); !errors.Is(err, ErrTransition) {
		t.Errorf("확정된 요구사항의 선행을 조용히 바꿀 수 없어야 함: %v", err)
	}
	// 강등 후에는 가능하다.
	if err := c.Transition("B", Reconfirm, SpecDrive, Human); err != nil {
		t.Fatal(err)
	}
	if err := c.SetDependsOn("B", []string{"A"}); err != nil {
		t.Errorf("재확정 필요 상태에서는 가능해야 함: %v", err)
	}
}

func TestDependents(t *testing.T) {
	c := newCat(t, Requirement{ID: "A"}, Requirement{ID: "B", DependsOn: []string{"A"}}, Requirement{ID: "C", DependsOn: []string{"A", "B"}}, Requirement{ID: "D"})
	if got := c.Dependents("A"); !reflect.DeepEqual(got, []string{"B", "C"}) {
		t.Errorf("A의 후속: %v", got)
	}
	if got := c.Dependents("D"); len(got) != 0 {
		t.Errorf("후속이 없어야 함: %v", got)
	}
	// 폐기된 요구사항은 후속으로 세지 않는다.
	if err := c.Transition("B", Deprecated, Upstream, Human); err != nil {
		t.Fatal(err)
	}
	if got := c.Dependents("A"); !reflect.DeepEqual(got, []string{"C"}) {
		t.Errorf("폐기된 B는 제외: %v", got)
	}
}

func TestUpdateRequirementOnlyTouchesMetadata(t *testing.T) {
	c := newCat(t, Requirement{ID: "A", Title: "옛 제목", Priority: 5, Sources: []string{"a.md"}})
	title, prio, src := "새 제목", 1, []string{"a.md", "b.md"}
	if err := c.UpdateRequirement("A", &title, &prio, &src); err != nil {
		t.Fatal(err)
	}
	r, _ := c.Get("A")
	if r.Title != "새 제목" || r.Priority != 1 || len(r.Sources) != 2 || r.Status != Registered {
		t.Errorf("%+v", r)
	}
	if err := c.UpdateRequirement("A", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if r2, _ := c.Get("A"); r2.Title != "새 제목" || r2.Priority != 1 {
		t.Error("nil 필드는 그대로여야 함")
	}
	if err := c.UpdateRequirement("없음", &title, nil, nil); err == nil {
		t.Error("없는 요구사항")
	}
	if err := c.Transition("A", Deprecated, Upstream, Human); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateRequirement("A", &title, nil, nil); !errors.Is(err, ErrTransition) {
		t.Errorf("폐기된 요구사항 수정 거부: %v", err)
	}
}
