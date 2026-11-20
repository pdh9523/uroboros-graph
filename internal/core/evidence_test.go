package core

import (
	"strings"
	"testing"
)

var goodEvidence = Evidence{Rev: "abc1234", ContractHash: "c0ffee", E2EHash: "e2e1", At: "2026-11-18T12:00:00Z"}

func confirmedCat(t *testing.T, id string) *Catalog {
	t.Helper()
	c := newCat(t, Requirement{ID: id, Title: "t"})
	if err := c.Transition(id, Confirmed, SpecDrive, Human); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestVerifyRecordsEvidenceWithPromotion(t *testing.T) {
	c := confirmedCat(t, "A")
	if err := c.Verify("A", goodEvidence, Verify, Auto); err != nil {
		t.Fatal(err)
	}
	r, _ := c.Get("A")
	if r.Status != Verified || r.Evidence == nil || *r.Evidence != goodEvidence {
		t.Errorf("승격과 증거가 함께 기록돼야 함: %+v", r)
	}
}

func TestVerifyIsAllOrNothing(t *testing.T) {
	for name, ev := range map[string]Evidence{
		"리비전 없음":    {ContractHash: "c", E2EHash: "e", At: "t"},
		"계약 해시 없음":  {Rev: "r", E2EHash: "e", At: "t"},
		"E2E 해시 없음": {Rev: "r", ContractHash: "c", At: "t"},
		"시각 없음":     {Rev: "r", ContractHash: "c", E2EHash: "e"},
	} {
		c := confirmedCat(t, "A")
		if err := c.Verify("A", ev, Verify, Auto); err == nil {
			t.Errorf("%s: 불완전한 증거는 거부돼야 함", name)
		}
		if r, _ := c.Get("A"); r.Status != Confirmed || r.Evidence != nil {
			t.Errorf("%s: 거부됐으면 카탈로그가 바뀌면 안 됨: %+v", name, r)
		}
	}
	// 전이 규칙 위반(다른 노드, 확정 전 상태)도 증거를 남기지 않는다.
	c := confirmedCat(t, "A")
	if err := c.Verify("A", goodEvidence, Audit, Auto); err == nil {
		t.Error("audit는 승격할 수 없다")
	}
	d := newCat(t, Requirement{ID: "B", Title: "t"}) // registered
	if err := d.Verify("B", goodEvidence, Verify, Auto); err == nil {
		t.Error("확정 전에는 승격할 수 없다")
	}
	if r, _ := d.Get("B"); r.Evidence != nil {
		t.Error("거부됐는데 증거가 남음")
	}
	if err := c.Verify("없음", goodEvidence, Verify, Auto); err == nil {
		t.Error("없는 요구사항")
	}
}

func TestEvidenceIsClearedWhenNoLongerVerified(t *testing.T) {
	for name, to := range map[string]struct {
		status Status
		node   Node
		appr   Approval
	}{
		"감사 강등":  {Confirmed, Audit, Auto},
		"재확정 강등": {Reconfirm, Upstream, Human},
		"폐기":     {Deprecated, Upstream, Human},
	} {
		c := confirmedCat(t, "A")
		if err := c.Verify("A", goodEvidence, Verify, Auto); err != nil {
			t.Fatal(err)
		}
		if err := c.Transition("A", to.status, to.node, to.appr); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r, _ := c.Get("A"); r.Evidence != nil {
			t.Errorf("%s: verified 가 아니게 되면 증거도 지워야 함: %+v", name, r.Evidence)
		}
	}
}

func TestEvidenceRoundTripAndLegacyVerified(t *testing.T) {
	c := confirmedCat(t, "A")
	if err := c.Verify("A", goodEvidence, Verify, Auto); err != nil {
		t.Fatal(err)
	}
	b, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"contractHash": "c0ffee"`) {
		t.Errorf("증거가 직렬화돼야 함: %s", b)
	}
	back, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := back.Get("A"); r.Evidence == nil || *r.Evidence != goodEvidence {
		t.Errorf("왕복: %+v", r)
	}
	// 증거가 없는 verified(이행 전 카탈로그)와 증거 필드가 없는 JSON은 유효하다. 직렬화에도 evidence 키가 생기지 않는다.
	d := confirmedCat(t, "B")
	if err := d.Transition("B", Verified, Verify, Auto); err != nil {
		t.Fatal(err)
	}
	b, _ = d.Marshal()
	if strings.Contains(string(b), "evidence") {
		t.Errorf("증거가 없으면 키도 없어야 함(기존 카탈로그와 diff가 생기지 않는다): %s", b)
	}
	if _, err := Parse(b); err != nil {
		t.Errorf("증거 없는 verified: %v", err)
	}
}

func TestParseRejectsEvidenceOnNonVerified(t *testing.T) {
	for _, status := range []string{"registered", "reconfirm", "confirmed", "deprecated"} {
		doc := `{"version":1,"requirements":[{"id":"A","title":"t","status":"` + status + `","priority":0,"dependsOn":[],"sources":[],"evidence":{"rev":"r","contractHash":"c","e2eHash":"e","at":"t"}}],"sourceHashes":{}}`
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s 상태에 증거가 있는 카탈로그는 거부돼야 함(위조 방지)", status)
		}
	}
}

func TestEvidenceFlakyFieldRoundTripAndEquality(t *testing.T) {
	ev := goodEvidence
	ev.Flaky = "TestRace"
	c := confirmedCat(t, "A")
	if err := c.Verify("A", ev, Verify, Auto); err != nil {
		t.Fatal(err)
	}
	b, _ := c.Marshal()
	if !strings.Contains(string(b), `"flaky": "TestRace"`) {
		t.Errorf("직렬화: %s", b)
	}
	back, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := back.Get("A"); r.Evidence == nil || *r.Evidence != ev {
		t.Errorf("왕복: %+v", r.Evidence)
	}
	// 간헐이 없으면 키도 없다(기존 카탈로그와 diff 가 생기지 않는다).
	d := confirmedCat(t, "B")
	d.Verify("B", goodEvidence, Verify, Auto)
	if b, _ := d.Marshal(); strings.Contains(string(b), "flaky") {
		t.Errorf("간헐 없으면 키 없음: %s", b)
	}
}
