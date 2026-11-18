package core

import (
	"errors"
	"fmt"
	"slices"
)

// ErrTransition은 허용되지 않은 전이(게이트 거부)를 나타낸다.
var ErrTransition = errors.New("전이 거부")

type edge struct {
	from     Status // "" = 신규 등록
	to       Status
	nodes    []Node
	approval Approval // Human 엣지는 사람 승인 필수, Auto 엣지는 자동도 허용
}

// edges가 전이 규칙의 단일 원천이다. 여기에 없는 전이는 어떤 노드도 할 수 없다.
var edges = []edge{
	{"", Registered, []Node{Upstream}, Human},
	{Registered, Confirmed, []Node{SpecDrive}, Human},
	{Reconfirm, Confirmed, []Node{SpecDrive}, Human},
	{Confirmed, Verified, []Node{Verify}, Auto},
	// 강등: 확정된 계약을 바꾸려면 재확정 경로를 거쳐야 한다.
	{Confirmed, Reconfirm, []Node{Upstream, SpecDrive}, Human},
	{Verified, Reconfirm, []Node{Upstream, SpecDrive}, Human},
	// 감사: 검증을 통과했던 구현이 회귀했거나 계약과 다르다는 증거가 나오면 계약은 그대로 두고 구현 검증만 되돌린다.
	// 스펙은 바뀌지 않으므로 사람 승인 없이 자동이다(고쳐서 병합되면 verify가 다시 검증한다).
	{Verified, Confirmed, []Node{Audit}, Auto},
	// 폐기: 기획서에서 사라진 요구사항.
	{Registered, Deprecated, []Node{Upstream}, Human},
	{Reconfirm, Deprecated, []Node{Upstream}, Human},
	{Confirmed, Deprecated, []Node{Upstream}, Human},
	{Verified, Deprecated, []Node{Upstream}, Human},
}

// CheckTransition은 노드가 승인 주체와 함께 from→to를 수행할 수 있는지 검사한다.
func CheckTransition(from, to Status, node Node, approval Approval) error {
	for _, e := range edges {
		if e.from != from || e.to != to {
			continue
		}
		if !contains(e.nodes, node) {
			return fmt.Errorf("%w: %s 노드는 %q→%s 를 할 수 없다", ErrTransition, node, from, to)
		}
		if e.approval == Human && approval != Human {
			return fmt.Errorf("%w: %q→%s 는 사람 승인이 필요하다", ErrTransition, from, to)
		}
		return nil
	}
	return fmt.Errorf("%w: %q→%s 는 정의되지 않은 전이다", ErrTransition, from, to)
}

// Register는 신규 요구사항을 등록한다(upstream 전용, 사람 승인).
func (c *Catalog) Register(r Requirement, node Node, approval Approval) error {
	if err := CheckTransition("", Registered, node, approval); err != nil {
		return err
	}
	if r.ID == "" {
		return errors.New("요구사항 ID가 비어 있다")
	}
	if c.find(r.ID) != nil {
		return fmt.Errorf("이미 존재하는 요구사항: %s", r.ID)
	}
	for _, d := range r.DependsOn {
		if d == r.ID {
			return fmt.Errorf("%s 는 자기 자신에 의존할 수 없다", r.ID)
		}
	}
	r.Status = Registered
	c.Requirements = append(c.Requirements, r)
	if err := c.validate(); err != nil { // 사이클·미존재 의존성 검사
		c.Requirements = c.Requirements[:len(c.Requirements)-1]
		return err
	}
	return nil
}

// Transition은 요구사항 상태를 전이한다. 게이트 규칙을 모두 통과해야 한다.
func (c *Catalog) Transition(id string, to Status, node Node, approval Approval) error {
	r := c.find(id)
	if r == nil {
		return fmt.Errorf("요구사항 없음: %s", id)
	}
	if err := CheckTransition(r.Status, to, node, approval); err != nil {
		return err
	}
	// 확정은 선행 요구사항이 먼저 확정된 경우에만(변경 전 스펙 위에 쌓이는 것을 차단).
	if to == Confirmed {
		if blockers := c.unmetDependencies(*r); len(blockers) > 0 {
			return fmt.Errorf("%w: 선행 요구사항이 확정되지 않았다: %v", ErrTransition, blockers)
		}
	}
	if r.Status == Verified && to != Verified {
		r.Evidence = nil // 더는 검증된 상태가 아니므로 증거도 무효다
	}
	r.Status = to
	return nil
}

// Verify는 confirmed → verified 승격과 증거 기록을 한 번에 한다. 증거 없이 승격하는 것을 막는 경로다.
// 전이 규칙(노드·승인)은 Transition과 같다. 실패하면 카탈로그는 변경되지 않는다.
func (c *Catalog) Verify(id string, ev Evidence, node Node, approval Approval) error {
	if ev.Rev == "" || ev.ContractHash == "" || ev.E2EHash == "" || ev.At == "" {
		return fmt.Errorf("증거가 불완전하다: %+v", ev)
	}
	if err := c.Transition(id, Verified, node, approval); err != nil {
		return err
	}
	c.find(id).Evidence = &ev
	return nil
}

func contains(nodes []Node, n Node) bool {
	for _, x := range nodes {
		if x == n {
			return true
		}
	}
	return false
}

// SetDependsOn은 요구사항의 선행 요구사항 목록을 교체한다(사람이 카탈로그를 정정하는 경로).
//
// 이미 확정된(confirmed·verified) 요구사항의 선행을 바꾸면 확정된 계약의 근거가 조용히 바뀌므로,
// 아직 확정되지 않은 registered·reconfirm 상태에서만 허용한다. 존재하지 않는 선행, 자기 의존, 순환도 거부하고
// 실패하면 카탈로그는 변경되지 않는다.
func (c *Catalog) SetDependsOn(id string, deps []string) error {
	r := c.find(id)
	if r == nil {
		return fmt.Errorf("요구사항 없음: %s", id)
	}
	if r.Status != Registered && r.Status != Reconfirm {
		return fmt.Errorf("%w: %s 는 %s 상태라 선행을 바꿀 수 없다(재확정이 필요하면 먼저 강등)", ErrTransition, id, r.Status)
	}
	for _, d := range deps {
		if d == id {
			return fmt.Errorf("%s 는 자기 자신에 의존할 수 없다", id)
		}
	}
	prev := r.DependsOn
	r.DependsOn = append([]string{}, deps...)
	if err := c.validate(); err != nil { // 미존재 선행·순환 검사
		r.DependsOn = prev
		return err
	}
	return nil
}

// Dependents는 id에 의존하는 폐기되지 않은 요구사항 ID(정렬됨)다.
// 선행 요구사항이 강등·폐기되면 이들이 의존하던 계약이 바뀌므로 함께 처리해야 한다.
func (c *Catalog) Dependents(id string) []string {
	var out []string
	for _, r := range c.Requirements {
		if r.Status == Deprecated {
			continue
		}
		for _, d := range r.DependsOn {
			if d == id {
				out = append(out, r.ID)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}

// UpdateRequirement는 상태가 아닌 메타데이터(제목, 우선순위, 근거 기획서)를 바꾼다. nil인 필드는 그대로 둔다.
// 상태 전이는 Transition만 한다. 폐기된 요구사항은 수정할 수 없다.
func (c *Catalog) UpdateRequirement(id string, title *string, priority *int, sources *[]string) error {
	r := c.find(id)
	if r == nil {
		return fmt.Errorf("요구사항 없음: %s", id)
	}
	if r.Status == Deprecated {
		return fmt.Errorf("%w: 폐기된 요구사항은 수정할 수 없다: %s", ErrTransition, id)
	}
	if title != nil {
		r.Title = *title
	}
	if priority != nil {
		r.Priority = *priority
	}
	if sources != nil {
		r.Sources = append([]string{}, *sources...)
	}
	return nil
}
