package upstream

import (
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

func verifiedBase(t *testing.T) (*core.Catalog, map[string]string) {
	t.Helper()
	base, plans := baseCat(t)
	if err := base.Verify("A", core.Evidence{Rev: "r1", ContractHash: "c1", E2EHash: "e1", At: "2026-11-18T00:00:00Z"}, core.Verify, core.Auto); err != nil {
		t.Fatal(err)
	}
	return base, plans
}

func cloneCat(t *testing.T, c *core.Catalog) *core.Catalog {
	t.Helper()
	h, err := specdrive.CloneCatalog(c)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func setReq(c *core.Catalog, id string, f func(*core.Requirement)) {
	for i := range c.Requirements {
		if c.Requirements[i].ID == id {
			f(&c.Requirements[i])
		}
	}
}

// 증거 원장은 verify 노드만 쓴다. AI가 만든 카탈로그 PR이 증거를 만들거나 바꾸거나 남겨 두면 거부한다.
func TestCheckPRProtectsEvidenceLedger(t *testing.T) {
	base, plans := verifiedBase(t)

	if ps := CheckPR(base, cloneCat(t, base), plans); len(ps) != 0 {
		t.Errorf("변경 없는 PR(증거 유지)은 통과: %v", ps)
	}
	demoted := cloneCat(t, base)
	if err := demoted.Transition("A", core.Reconfirm, core.Upstream, core.Human); err != nil {
		t.Fatal(err)
	}
	if ps := CheckPR(base, demoted, plans); len(ps) != 0 {
		t.Errorf("정상 강등(증거는 함께 지워짐)은 통과: %v", ps)
	}

	cases := map[string]func(*core.Requirement){
		"증거 값 변조": func(r *core.Requirement) {
			r.Evidence = &core.Evidence{Rev: "forged", ContractHash: "c1", E2EHash: "e1", At: "x"}
		},
		"증거 삭제(verified 유지)": func(r *core.Requirement) { r.Evidence = nil },
	}
	for name, mut := range cases {
		h := cloneCat(t, base)
		setReq(h, "A", mut)
		if ps := CheckPR(base, h, plans); !strings.Contains(strings.Join(ps, "\n"), "증거 원장") {
			t.Errorf("%s: 거부돼야 함: %v", name, ps)
		}
	}

	// 강등하면서 증거를 남겨 두는 것(카탈로그를 직접 고친 경우)
	left := cloneCat(t, base)
	setReq(left, "A", func(r *core.Requirement) { r.Status = core.Reconfirm })
	if ps := CheckPR(base, left, plans); !strings.Contains(strings.Join(ps, "\n"), "증거 원장") {
		t.Errorf("강등했는데 증거가 남음: %v", ps)
	}
	// 확정 요구사항(B)에 증거를 심는 것, 새 요구사항에 증거를 심는 것
	planted := cloneCat(t, base)
	setReq(planted, "B", func(r *core.Requirement) {
		r.Evidence = &core.Evidence{Rev: "r", ContractHash: "c", E2EHash: "e", At: "t"}
	})
	if ps := CheckPR(base, planted, plans); !strings.Contains(strings.Join(ps, "\n"), "증거 원장") {
		t.Errorf("B에 증거를 심음: %v", ps)
	}
	fresh := cloneCat(t, base)
	fresh.Requirements = append(fresh.Requirements, core.Requirement{ID: "N", Title: "t", Status: core.Registered, Sources: []string{"plan/login.md"},
		Evidence: &core.Evidence{Rev: "r", ContractHash: "c", E2EHash: "e", At: "t"}})
	if ps := CheckPR(base, fresh, plans); !strings.Contains(strings.Join(ps, "\n"), "증거 원장") {
		t.Errorf("신규 요구사항에 증거: %v", ps)
	}
}
