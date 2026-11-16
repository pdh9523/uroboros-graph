package core

import (
	"errors"
	"fmt"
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
	r.Status = to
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
