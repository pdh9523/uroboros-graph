package check

import (
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

var ev = core.Evidence{Rev: "r1", ContractHash: "c1", E2EHash: "e1", At: "2026-11-18T00:00:00Z"}

// cat은 id별 상태로 카탈로그를 만든다(verified 에는 증거를 붙인다).
func cat(t *testing.T, states map[string]core.Status) *core.Catalog {
	t.Helper()
	c := core.NewCatalog()
	for id, st := range states {
		r := core.Requirement{ID: id, Title: "t", Status: st}
		if st == core.Verified {
			e := ev
			r.Evidence = &e
		}
		c.Requirements = append(c.Requirements, r)
	}
	return c
}

func ch(op, path string) Change { return Change{Path: path, Op: op} }

func joined(r Result) string { return strings.Join(r.Violations, "\n") }

func TestContractChangeOnConfirmedOrVerifiedNeedsDemotion(t *testing.T) {
	for _, st := range []core.Status{core.Confirmed, core.Verified} {
		for _, file := range []string{"specs/A/contract.md", "specs/A/acceptance.md", "specs/A/openapi.yaml"} {
			base := cat(t, map[string]core.Status{"A": st})
			// 강등 없이 계약을 바꾸는 PR
			r := SpecPR(base, cat(t, map[string]core.Status{"A": st}), []Change{ch("M", file)})
			if r.OK() || !strings.Contains(joined(r), "강등") {
				t.Errorf("%s의 %s 변경은 거부돼야 함: %+v", st, file, r)
			}
			// 같은 PR에서 reconfirm 으로 강등하면 허용(재확정 경로)
			r = SpecPR(base, cat(t, map[string]core.Status{"A": core.Reconfirm}), []Change{ch("M", file)})
			if !r.OK() {
				t.Errorf("%s → reconfirm 강등과 함께면 허용돼야 함: %v", st, r.Violations)
			}
			// 폐기하면서 스펙을 지우는 것도 허용
			r = SpecPR(base, cat(t, map[string]core.Status{"A": core.Deprecated}), []Change{ch("D", file)})
			if !r.OK() {
				t.Errorf("폐기와 함께 삭제는 허용돼야 함: %v", r.Violations)
			}
		}
	}
	// 계약 파일 삭제·추가도 계약 변경이다.
	base := cat(t, map[string]core.Status{"A": core.Verified})
	for _, op := range []string{"A", "D"} {
		if r := SpecPR(base, cat(t, map[string]core.Status{"A": core.Verified}), []Change{ch(op, "specs/A/contract.md")}); r.OK() {
			t.Errorf("op %s: 거부돼야 함", op)
		}
	}
}

// 상태가 바뀐다고 모두 재확정 경로가 아니다: 강등(reconfirm)이나 폐기만 계약 변경과 함께 올 수 있다.
func TestContractChangeWithOtherStatusChangesStillFails(t *testing.T) {
	cases := []struct{ from, to core.Status }{
		{core.Verified, core.Confirmed},  // audit 강등 모양 + 계약 변경
		{core.Confirmed, core.Verified},  // 승격 모양 + 계약 변경(증거는 있음)
		{core.Verified, core.Registered}, // 허용되지 않은 전이
	}
	for _, c := range cases {
		r := SpecPR(cat(t, map[string]core.Status{"A": c.from}), cat(t, map[string]core.Status{"A": c.to}), []Change{ch("M", "specs/A/contract.md")})
		if r.OK() || !strings.Contains(joined(r), "강등(reconfirm) 없이") {
			t.Errorf("%s → %s 와 함께 계약을 바꾸는 것은 재확정 경로가 아니다: %+v", c.from, c.to, r)
		}
	}
}

func TestE2EAndNotesChangesAreAllowedWithoutDemotion(t *testing.T) {
	for _, st := range []core.Status{core.Confirmed, core.Verified} {
		base := cat(t, map[string]core.Status{"A": st})
		head := cat(t, map[string]core.Status{"A": st})
		r := SpecPR(base, head, []Change{ch("M", "specs/A/e2e/x_test.go"), ch("A", "specs/A/e2e/y_test.go"), ch("M", "specs/A/decisions.md")})
		if !r.OK() {
			t.Errorf("%s: E2E·결정 기록만 바뀐 PR은 통과: %v", st, r.Violations)
		}
		n := strings.Join(r.Notes, "\n")
		if !strings.Contains(n, "E2E 변경은 강등 없이 허용") || !strings.Contains(n, "결정 기록 변경") {
			t.Errorf("어떤 경로로 들어왔는지 알려야 함: %q", n)
		}
	}
}

func TestUnconfirmedRequirementsMayChangeFreely(t *testing.T) {
	for _, st := range []core.Status{core.Registered, core.Reconfirm} {
		base := cat(t, map[string]core.Status{"A": st})
		// spec-drive PR 처럼 스펙을 쓰면서 확정한다.
		r := SpecPR(base, cat(t, map[string]core.Status{"A": core.Confirmed}), []Change{ch("A", "specs/A/contract.md"), ch("A", "specs/A/e2e/x_test.go")})
		if !r.OK() {
			t.Errorf("%s: 확정 전에는 계약을 자유롭게 쓴다: %v", st, r.Violations)
		}
	}
	// 카탈로그에 새로 등록되는 요구사항의 스펙을 같은 PR에서 추가
	r := SpecPR(cat(t, nil), cat(t, map[string]core.Status{"N": core.Registered}), []Change{ch("A", "specs/N/contract.md")})
	if !r.OK() {
		t.Errorf("신규 요구사항: %v", r.Violations)
	}
}

func TestDeprecatedAndUnknownRequirementSpecs(t *testing.T) {
	base := cat(t, map[string]core.Status{"A": core.Deprecated})
	head := cat(t, map[string]core.Status{"A": core.Deprecated})
	for _, f := range []string{"specs/A/contract.md", "specs/A/e2e/x_test.go", "specs/A/decisions.md"} {
		if r := SpecPR(base, head, []Change{ch("M", f)}); r.OK() || !strings.Contains(joined(r), "폐기된") {
			t.Errorf("폐기된 요구사항의 %s 수정은 거부: %+v", f, r)
		}
	}
	if r := SpecPR(base, head, []Change{ch("D", "specs/A/contract.md")}); !r.OK() {
		t.Errorf("폐기된 요구사항의 스펙 삭제는 허용: %v", r.Violations)
	}
	// 카탈로그에 없는 요구사항의 스펙
	if r := SpecPR(cat(t, nil), cat(t, nil), []Change{ch("A", "specs/GHOST/contract.md")}); r.OK() || !strings.Contains(joined(r), "카탈로그에 없는") {
		t.Errorf("카탈로그에 없는 스펙: %+v", r)
	}
}

func TestNonSpecFilesAreIgnored(t *testing.T) {
	base := cat(t, map[string]core.Status{"A": core.Verified})
	r := SpecPR(base, cat(t, map[string]core.Status{"A": core.Verified}), []Change{
		ch("M", "plan/login.md"), ch("M", "CONVENTIONS.md"), ch("M", "catalog.json"), ch("M", "verify.json"), ch("M", ".github/workflows/x.yml"), ch("M", "other/specs/A/contract.md"),
	})
	if !r.OK() || len(r.Notes) != 0 {
		t.Errorf("스펙 파일이 아니면 검사하지 않음: %+v", r)
	}
}

func TestTransitionsMustBeAllowedEdges(t *testing.T) {
	cases := []struct {
		name      string
		from, to  core.Status
		ok        bool
		withProof bool // head 에 증거를 붙일지(verified 로 올릴 때)
		wantInMsg string
	}{
		{"확정", core.Registered, core.Confirmed, true, false, ""},
		{"재확정", core.Reconfirm, core.Confirmed, true, false, ""},
		{"감사 강등(verified → confirmed)", core.Verified, core.Confirmed, true, false, ""},
		{"재확정 강등", core.Verified, core.Reconfirm, true, false, ""},
		{"폐기", core.Confirmed, core.Deprecated, true, false, ""},
		{"registered → verified 건너뛰기", core.Registered, core.Verified, false, true, "허용되지 않은 전이"},
		{"폐기에서 부활", core.Deprecated, core.Registered, false, false, "허용되지 않은 전이"},
		{"confirmed → registered", core.Confirmed, core.Registered, false, false, "허용되지 않은 전이"},
		{"증거 있는 승격", core.Confirmed, core.Verified, true, true, ""},
		{"증거 없는 승격", core.Confirmed, core.Verified, false, false, "증거 원장(evidence) 없이"},
	}
	for _, c := range cases {
		base := cat(t, map[string]core.Status{"A": c.from})
		head := cat(t, map[string]core.Status{"A": c.to})
		if c.to == core.Verified && !c.withProof {
			head.Requirements[0].Evidence = nil
		}
		r := SpecPR(base, head, nil)
		if r.OK() != c.ok {
			t.Errorf("%s: ok=%v, 기대 %v: %v", c.name, r.OK(), c.ok, r.Violations)
		}
		if c.wantInMsg != "" && !strings.Contains(joined(r), c.wantInMsg) {
			t.Errorf("%s: 메시지에 %q 가 있어야 함: %v", c.name, c.wantInMsg, r.Violations)
		}
	}
	// 신규 등록은 registered 로만
	if r := SpecPR(cat(t, nil), cat(t, map[string]core.Status{"N": core.Registered}), nil); !r.OK() {
		t.Errorf("신규 등록: %v", r.Violations)
	}
	if r := SpecPR(cat(t, nil), cat(t, map[string]core.Status{"N": core.Confirmed}), nil); r.OK() {
		t.Error("신규 요구사항을 confirmed 로 등록할 수 없다")
	}
	// 삭제 금지
	if r := SpecPR(cat(t, map[string]core.Status{"A": core.Registered}), cat(t, nil), nil); r.OK() || !strings.Contains(joined(r), "삭제할 수 없다") {
		t.Errorf("요구사항 삭제: %+v", r)
	}
}

func TestEvidenceLedgerCannotBeEdited(t *testing.T) {
	base := cat(t, map[string]core.Status{"A": core.Verified})
	forged := cat(t, map[string]core.Status{"A": core.Verified})
	forged.Requirements[0].Evidence = &core.Evidence{Rev: "forged", ContractHash: "c1", E2EHash: "e1", At: "x"}
	if r := SpecPR(base, forged, nil); r.OK() || !strings.Contains(joined(r), "수정할 수 없다") {
		t.Errorf("증거 변조: %+v", r)
	}
	removed := cat(t, map[string]core.Status{"A": core.Verified})
	removed.Requirements[0].Evidence = nil
	if r := SpecPR(base, removed, nil); r.OK() {
		t.Error("증거 삭제")
	}
	// 증거가 없던 verified(이행 전)에 증거를 채워 넣는 것도 사람이 쓰는 것이므로 거부
	legacy := cat(t, map[string]core.Status{"A": core.Verified})
	legacy.Requirements[0].Evidence = nil
	filled := cat(t, map[string]core.Status{"A": core.Verified})
	if r := SpecPR(legacy, filled, nil); r.OK() {
		t.Error("이행 전 verified 에 증거를 채워 넣을 수 없다")
	}
	// 이행 전 verified 를 그대로 두는 PR은 통과
	if r := SpecPR(legacy, legacy, nil); !r.OK() {
		t.Errorf("이행 전 verified 유지: %v", r.Violations)
	}
	// verified 가 아닌 상태에 증거(비정상 입력)
	bad := cat(t, map[string]core.Status{"A": core.Confirmed})
	bad.Requirements[0].Evidence = &core.Evidence{Rev: "r", ContractHash: "c", E2EHash: "e", At: "t"}
	if r := SpecPR(cat(t, map[string]core.Status{"A": core.Confirmed}), bad, nil); r.OK() || !strings.Contains(joined(r), "verified 가 아닌데") {
		t.Errorf("비검증 상태의 증거: %+v", r)
	}
}

// 기존 정상 흐름이 가드에 막히지 않아야 한다: verify 의 승격 PR, audit 의 강등 PR, upstream 의 강등 + spec-drive 의 확정.
func TestNormalPipelinePRsPass(t *testing.T) {
	// verify 승격: confirmed → verified + 증거, 스펙 파일 변경 없음
	if r := SpecPR(cat(t, map[string]core.Status{"A": core.Confirmed}), cat(t, map[string]core.Status{"A": core.Verified}), []Change{ch("M", "catalog.json")}); !r.OK() {
		t.Errorf("verify 승격 PR: %v", r.Violations)
	}
	// audit 강등: verified → confirmed
	if r := SpecPR(cat(t, map[string]core.Status{"A": core.Verified}), cat(t, map[string]core.Status{"A": core.Confirmed}), []Change{ch("M", "catalog.json")}); !r.OK() {
		t.Errorf("audit 강등 PR: %v", r.Violations)
	}
	// upstream 카탈로그 PR: 강등과 신규 등록, 기획서 변경
	r := SpecPR(cat(t, map[string]core.Status{"A": core.Verified}), cat(t, map[string]core.Status{"A": core.Reconfirm, "N": core.Registered}), []Change{ch("M", "catalog.json"), ch("M", "plan/login.md")})
	if !r.OK() {
		t.Errorf("upstream 카탈로그 PR: %v", r.Violations)
	}
	// 재확정 spec-drive PR: reconfirm 상태에서 계약을 다시 쓰고 확정
	r = SpecPR(cat(t, map[string]core.Status{"A": core.Reconfirm}), cat(t, map[string]core.Status{"A": core.Confirmed}), []Change{ch("M", "catalog.json"), ch("M", "specs/A/contract.md"), ch("M", "specs/A/e2e/x_test.go")})
	if !r.OK() {
		t.Errorf("재확정 spec-drive PR: %v", r.Violations)
	}
}

func TestSummaryRendering(t *testing.T) {
	ok := Result{Notes: []string{"n1"}}
	if s := ok.Summary(); !strings.Contains(s, "통과") || !strings.Contains(s, "n1") || strings.Contains(s, "❌") {
		t.Error(s)
	}
	bad := Result{Violations: []string{"v1"}, Notes: []string{"n1"}}
	if s := bad.Summary(); !strings.Contains(s, "실패") || !strings.Contains(s, "❌ v1") {
		t.Error(s)
	}
}

func TestViolationsAreDeterministicallyOrdered(t *testing.T) {
	base := cat(t, map[string]core.Status{"B": core.Verified, "A": core.Verified})
	head := cat(t, map[string]core.Status{"B": core.Verified, "A": core.Verified})
	chs := []Change{ch("M", "specs/B/contract.md"), ch("M", "specs/A/contract.md"), ch("M", "specs/A/acceptance.md")}
	first := joined(SpecPR(base, head, chs))
	for i := 0; i < 20; i++ {
		if got := joined(SpecPR(base, head, chs)); got != first {
			t.Fatalf("결과 순서가 실행마다 달라짐:\n%s\n---\n%s", first, got)
		}
	}
	if strings.Index(first, "A:") > strings.Index(first, "B:") {
		t.Errorf("ID순이어야 함: %s", first)
	}
}
