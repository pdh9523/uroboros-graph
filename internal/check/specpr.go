// Package check는 스펙 저장소 PR이 병합돼도 안전한지 결정론적으로 검사한다(AI 없음).
//
// 스펙 진화의 정식 경로를 코드로 강제한다(docs/redesign.md 2절):
//   - 계약·인수 조건은 확정(confirmed)·검증(verified)된 뒤에는 강등(reconfirm) 없이 바꿀 수 없다.
//     조용한 계약 변경은 구현·검증과 어긋난 채 남는다.
//   - E2E 테스트만 바뀌는 것은 강등 없이 허용한다. 구현 계약은 그대로이고, audit이 바뀐 E2E를 현재 구현에 다시 돌린다.
//   - 결정 기록(decisions.md)은 언제든 고칠 수 있다.
//   - 상태 전이는 허용된 엣지여야 하고, verified 로 올라갈 때는 증거 원장이 있어야 한다.
package check

import (
	"fmt"
	"sort"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/nodes/dev"
)

// Change는 PR이 바꾼 파일 하나다. Op 는 git 의 A(추가) M(수정) D(삭제)이며 이름 바꾸기는 삭제+추가로 다룬다.
type Change struct {
	Path string
	Op   string
}

// Result는 검사 결과다. Violations 가 비어 있으면 통과다.
type Result struct {
	Violations []string
	Notes      []string // 통과하더라도 사람이 알아야 할 정보(어떤 경로로 들어왔는가)
}

func (r Result) OK() bool { return len(r.Violations) == 0 }

func (r *Result) violate(format string, a ...any) {
	r.Violations = append(r.Violations, fmt.Sprintf(format, a...))
}
func (r *Result) note(format string, a ...any) { r.Notes = append(r.Notes, fmt.Sprintf(format, a...)) }

// allNodes는 전이 엣지를 확인할 때 후보가 되는 노드다. PR을 만든 주체(노드)는 알 수 없으므로
// '어떤 노드라도 사람의 승인으로 할 수 있는 전이'인지만 본다(AI가 허용되지 않은 전이를 만드는 것을 막는 것이 목적이다).
var allNodes = []core.Node{core.Upstream, core.SpecDrive, core.Dev, core.Verify, core.Audit}

func transitionAllowed(from, to core.Status) bool {
	for _, n := range allNodes {
		if core.CheckTransition(from, to, n, core.Human) == nil {
			return true
		}
	}
	return false
}

// SpecPR은 base(병합 대상, 보통 병합 기준점)와 head(PR)의 카탈로그, 그리고 PR이 바꾼 파일로 PR을 검사한다.
// base 가 nil 이면 카탈로그가 아직 없던 저장소로 본다.
func SpecPR(base, head *core.Catalog, changes []Change) Result {
	var res Result
	if base == nil {
		base = core.NewCatalog()
	}
	baseReq := map[string]core.Requirement{}
	for _, r := range base.Requirements {
		baseReq[r.ID] = r
	}
	headReq := map[string]core.Requirement{}
	for _, r := range head.Requirements {
		headReq[r.ID] = r
	}

	checkCatalog(&res, baseReq, headReq)

	// 스펙 파일 변경을 요구사항·종류별로 모은다.
	type key struct {
		id   string
		kind dev.Kind
	}
	by := map[key][]Change{}
	var keys []key
	for _, c := range changes {
		id, kind, ok := dev.ClassifySpecFile(c.Path)
		if !ok {
			continue
		}
		k := key{id, kind}
		if _, seen := by[k]; !seen {
			keys = append(keys, k)
		}
		by[k] = append(by[k], c)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].id != keys[j].id {
			return keys[i].id < keys[j].id
		}
		return keys[i].kind < keys[j].kind
	})
	for _, k := range keys {
		cs := by[k]
		onlyDeletes := true
		for _, c := range cs {
			if c.Op != "D" {
				onlyDeletes = false
			}
		}
		br, baseHas := baseReq[k.id]
		hr, headHas := headReq[k.id]
		desc := fmt.Sprintf("%s: %s %d개(%s)", k.id, kindName(k.kind), len(cs), cs[0].Path)

		if !headHas {
			if !onlyDeletes {
				res.violate("%s 는 카탈로그에 없는 요구사항의 스펙이다", desc)
			}
			continue
		}
		baseStatus := core.Status("")
		if baseHas {
			baseStatus = br.Status
		}
		switch baseStatus {
		case core.Deprecated:
			if !onlyDeletes {
				res.violate("%s — 폐기된 요구사항의 스펙은 수정할 수 없다(삭제만 가능)", desc)
			}
		case core.Confirmed, core.Verified:
			switch k.kind {
			case dev.KindContract:
				if hr.Status != core.Reconfirm && hr.Status != core.Deprecated {
					res.violate("%s — %s 요구사항의 계약·인수 조건은 강등(reconfirm) 없이 바꿀 수 없다. 기획서를 고쳐 upstream이 재확정 경로(강등 → spec-drive → 재구현 → 검증)로 보내게 하거나, 이 PR에서 reconfirm 으로 강등한다", desc, baseStatus)
				} else {
					res.note("%s — 계약·인수 조건 변경, %s → %s 강등과 함께 들어옴(재확정 경로)", desc, baseStatus, hr.Status)
				}
			case dev.KindE2E:
				res.note("%s — E2E 변경은 강등 없이 허용된다(%s 유지). audit이 바뀐 E2E를 현재 구현에 다시 돌려 확인한다", desc, baseStatus)
			case dev.KindNotes:
				res.note("%s — 결정 기록 변경(상태·구현 영향 없음)", desc)
			}
		}
	}
	return res
}

func kindName(k dev.Kind) string {
	switch k {
	case dev.KindContract:
		return "계약·인수 조건 파일"
	case dev.KindE2E:
		return "E2E 파일"
	}
	return "결정 기록"
}

// checkCatalog는 카탈로그 자체의 변경을 검사한다: 삭제 금지, 허용된 전이만, 증거 원장 규칙.
func checkCatalog(res *Result, baseReq, headReq map[string]core.Requirement) {
	var ids []string
	for id := range baseReq {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, ok := headReq[id]; !ok {
			res.violate("%s: 요구사항을 삭제할 수 없다(폐기는 deprecated 전이로 한다)", id)
		}
	}
	ids = ids[:0]
	for id := range headReq {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		hr := headReq[id]
		br, existed := baseReq[id]
		from := core.Status("")
		if existed {
			from = br.Status
		}
		if from != hr.Status && !transitionAllowed(from, hr.Status) {
			res.violate("%s: %q → %s 는 허용되지 않은 전이다", id, from, hr.Status)
		}
		switch {
		case hr.Status != core.Verified:
			if hr.Evidence != nil { // 로드 시점 검사로도 막히지만 PR 검사 결과에도 이유를 남긴다
				res.violate("%s: verified 가 아닌데 증거 원장이 있다", id)
			}
		case from != core.Verified: // verified 로 올라가는 PR
			if hr.Evidence == nil {
				res.violate("%s: 증거 원장(evidence) 없이 verified 로 올릴 수 없다(verify 노드의 승격 PR은 증거를 함께 남긴다)", id)
			}
		default: // 계속 verified
			if !sameEvidence(br.Evidence, hr.Evidence) {
				res.violate("%s: 증거 원장(evidence)을 수정할 수 없다(verify 노드만 쓴다)", id)
			}
		}
	}
}

func sameEvidence(a, b *core.Evidence) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Summary는 결과를 마크다운으로 렌더링한다(Actions 실행 요약과 PR 코멘트용).
func (r Result) Summary() string {
	var b strings.Builder
	if r.OK() {
		b.WriteString("### 스펙 PR 검사: 통과\n")
	} else {
		b.WriteString("### 스펙 PR 검사: 실패\n")
		for _, v := range r.Violations {
			fmt.Fprintf(&b, "- ❌ %s\n", v)
		}
	}
	for _, n := range r.Notes {
		fmt.Fprintf(&b, "- ℹ️ %s\n", n)
	}
	return b.String()
}
