package upstream

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/nodes/specdrive"
)

// Proposal은 AI가 쓰는 카탈로그 변경 제안이다. 상태는 AI가 바꾸지 않는다.
// 코드가 Apply로 검증해 core의 전이 규칙으로만 적용한다.
type Proposal struct {
	Register  []NewReq     `json:"register"`  // 새 요구사항(등록 상태로 시작)
	Update    []ReqUpdate  `json:"update"`    // 제목·우선순위·근거·선행 정정(상태는 못 바꾼다)
	Demote    []Reason     `json:"demote"`    // 확정된 요구사항이 변경의 영향을 받음 → 재확정 필요
	Deprecate []Reason     `json:"deprecate"` // 기획서에서 사라짐 → 폐기
	Keep      []Reason     `json:"keep"`      // 변경된 기획서를 근거로 하지만 계약에 영향 없음(이유 필수)
	Ignore    []PathReason `json:"ignore"`    // 어떤 요구사항도 되지 않는 기획서(이유 필수)
	Notes     string       `json:"notes"`
}

type NewReq struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Priority  int      `json:"priority"`
	DependsOn []string `json:"dependsOn"`
	Sources   []string `json:"sources"`
}

type ReqUpdate struct {
	ID        string    `json:"id"`
	Title     *string   `json:"title"`
	Priority  *int      `json:"priority"`
	DependsOn *[]string `json:"dependsOn"`
	Sources   *[]string `json:"sources"`
}

type Reason struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type PathReason struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ParseProposal은 제안 JSON을 읽는다. 알 수 없는 필드는 오류로 본다(오타로 의도가 조용히 사라지면 안 된다).
func ParseProposal(data []byte) (Proposal, error) {
	var p Proposal
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Proposal{}, fmt.Errorf("제안 JSON 파싱 실패: %w", err)
	}
	return p, nil
}

var idRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)

// Apply는 제안을 base 카탈로그에 적용한 결과와 위반 목록을 돌려준다. 위반이 하나라도 있으면 결과를 쓰면 안 된다.
//
// 결정론적 검사(AI가 빠뜨리거나 어기는 것을 코드가 잡는다):
//   - 모든 상태 전이는 core의 규칙으로만(등록·강등·폐기). 등록 승인 주체는 사람(카탈로그 PR 병합).
//   - 변경·삭제된 기획서를 근거로 하는 확정(confirmed·verified) 요구사항은 반드시 강등·폐기하거나 '영향 없음+이유'를 적어야 한다.
//   - 강등·폐기되는 요구사항에 의존하는 확정 요구사항도 함께 처리해야 한다(선행 계약이 바뀌었다).
//   - 모든 근거 기획서는 실제로 존재해야 하고, 모든 기획서는 어떤 요구사항의 근거이거나 이유와 함께 제외돼야 한다.
//   - 마지막에 기준점(plans)을 새로 기록한다. 병합되면 이것이 다음 변경 감지의 기준이 된다.
func Apply(base *core.Catalog, p Proposal, plans map[string]string, changes core.SourceChanges) (*core.Catalog, []string) {
	var problems []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	out, err := specdrive.CloneCatalog(base)
	if err != nil {
		return nil, []string{fmt.Sprintf("기준 카탈로그를 복사할 수 없다: %v", err)}
	}

	handled := map[string]string{} // id → demote|deprecate|keep (한 요구사항에 둘 이상 못 준다)
	mark := func(id, kind string) bool {
		if prev, ok := handled[id]; ok {
			bad("%s: %s 와 %s 를 동시에 지정할 수 없다", id, prev, kind)
			return false
		}
		handled[id] = kind
		return true
	}
	needReason := func(kind, id, reason string) {
		if strings.TrimSpace(reason) == "" {
			bad("%s %s: 이유가 비어 있다", kind, id)
		}
	}

	// 1) 강등·폐기: 확정된 것만 강등, 폐기되지 않은 것만 폐기. 전이는 core 규칙에 맡긴다.
	for _, d := range p.Demote {
		needReason("demote", d.ID, d.Reason)
		if !mark(d.ID, "demote") {
			continue
		}
		if err := out.Transition(d.ID, core.Reconfirm, core.Upstream, core.Human); err != nil {
			bad("demote %s: %v", d.ID, err)
		}
	}
	for _, d := range p.Deprecate {
		needReason("deprecate", d.ID, d.Reason)
		if !mark(d.ID, "deprecate") {
			continue
		}
		if err := out.Transition(d.ID, core.Deprecated, core.Upstream, core.Human); err != nil {
			bad("deprecate %s: %v", d.ID, err)
		}
	}
	for _, k := range p.Keep {
		needReason("keep", k.ID, k.Reason)
		if _, ok := base.Get(k.ID); !ok {
			bad("keep %s: 존재하지 않는 요구사항", k.ID)
			continue
		}
		mark(k.ID, "keep")
	}

	// 2) 등록: 입력 형식과 근거 기획서를 검사한 뒤 core에 맡긴다(중복·선행·순환 검사 포함).
	for _, n := range p.Register {
		switch {
		case !idRe.MatchString(n.ID) || strings.HasPrefix(n.ID, "_"):
			bad("register %q: ID 형식이 올바르지 않다(영문자로 시작, 영숫자·-·_, 64자 이하, _로 시작 불가)", n.ID)
			continue
		case strings.TrimSpace(n.Title) == "":
			bad("register %s: 제목이 비어 있다", n.ID)
			continue
		case len(n.Sources) == 0:
			bad("register %s: 근거 기획서(sources)가 없다", n.ID)
			continue
		}
		if err := out.Register(core.Requirement{ID: n.ID, Title: n.Title, Priority: n.Priority, DependsOn: n.DependsOn, Sources: n.Sources}, core.Upstream, core.Human); err != nil {
			bad("register %s: %v", n.ID, err)
		}
	}

	// 3) 수정: 상태는 건드리지 못한다. 선행 변경은 확정 전 상태에서만 core가 허용한다.
	for _, u := range p.Update {
		if err := out.UpdateRequirement(u.ID, u.Title, u.Priority, u.Sources); err != nil {
			bad("update %s: %v", u.ID, err)
			continue
		}
		if u.DependsOn != nil {
			if err := out.SetDependsOn(u.ID, *u.DependsOn); err != nil {
				bad("update %s: %v", u.ID, err)
			}
		}
	}

	// 4) 선행이 강등·폐기되면 의존하는 확정 요구사항도 함께 처리돼야 한다.
	for id, kind := range handled {
		if kind == "keep" {
			continue
		}
		for _, dep := range base.Dependents(id) {
			dr, ok := base.Get(dep)
			if !ok || (dr.Status != core.Confirmed && dr.Status != core.Verified) {
				continue
			}
			if k, ok := handled[dep]; !ok || k == "keep" {
				bad("%s: 선행 %s 가 %s 되는데 확정된 이 요구사항이 처리되지 않았다(함께 강등·폐기해야 한다)", dep, id, kind)
			}
		}
	}

	// 5) 변경·삭제된 기획서가 근거인 확정 요구사항은 빠짐없이 판단돼야 한다(조용히 넘어가면 낡은 계약이 남는다).
	for _, id := range base.AffectedBy(changes) {
		r, _ := base.Get(id)
		if r.Status != core.Confirmed && r.Status != core.Verified {
			continue // 아직 확정 전이면 다음 spec-drive가 새 기획서를 읽는다
		}
		if _, ok := handled[id]; !ok {
			bad("%s(%s): 근거 기획서가 바뀌었는데 demote·deprecate·keep 중 아무것도 지정하지 않았다", id, r.Status)
		}
	}

	// 6) 근거 기획서는 실제로 있어야 하고, 모든 기획서는 어떤 요구사항의 근거이거나 이유와 함께 제외돼야 한다.
	used := map[string]bool{}
	for _, r := range out.Requirements {
		if r.Status == core.Deprecated {
			continue
		}
		for _, s := range r.Sources {
			if _, ok := plans[s]; !ok {
				bad("%s: 근거 기획서 %q 가 존재하지 않는다(삭제됐거나 경로가 틀렸다) — sources를 고치거나 폐기해야 한다", r.ID, s)
			}
			used[s] = true
		}
	}
	ignored := map[string]bool{}
	for _, ig := range p.Ignore {
		if _, ok := plans[ig.Path]; !ok {
			bad("ignore %s: 존재하지 않는 기획서", ig.Path)
			continue
		}
		needReason("ignore", ig.Path, ig.Reason)
		ignored[ig.Path] = true
	}
	var orphans []string
	for path := range plans {
		if !used[path] && !ignored[path] {
			orphans = append(orphans, path)
		}
	}
	sort.Strings(orphans)
	for _, o := range orphans {
		bad("기획서 %s 가 어떤 요구사항에도 반영되지 않았다(등록하거나, 이유와 함께 ignore 해야 한다)", o)
	}

	if len(problems) > 0 {
		slices.Sort(problems)
		return nil, problems
	}
	out.SetBaseline(plans)
	return out, nil
}
