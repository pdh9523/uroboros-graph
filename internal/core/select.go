package core

import "slices"

// SelectInput은 노드가 이번 사이클에 처리할 후보를 고르는 조건이다.
type SelectInput struct {
	// Statuses는 처리 대상 상태(예: spec-drive는 Registered, Reconfirm).
	Statuses []Status
	// Blocked는 제외할 요구사항 ID(질문 이슈가 열려 있거나 PR이 이미 열린 것).
	Blocked map[string]bool
	// InFlight는 이미 진행 중인 건수, MaxConcurrent는 동시 작업 한도.
	// 한도는 AI가 사람의 검토 속도를 넘어서지 않게 하는 장치다.
	InFlight      int
	MaxConcurrent int
}

// Select는 우선순위 → ID 순으로 후보를 고른다. 선행 요구사항이 확정되지 않았으면 제외한다.
func (c *Catalog) Select(in SelectInput) []Requirement {
	slots := in.MaxConcurrent - in.InFlight
	if slots <= 0 {
		return nil
	}
	var out []Requirement
	for _, r := range c.Requirements {
		if !slices.Contains(in.Statuses, r.Status) || in.Blocked[r.ID] {
			continue
		}
		if len(c.unmetDependencies(r)) > 0 {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Requirement) int {
		if a.Priority != b.Priority {
			return a.Priority - b.Priority
		}
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	if len(out) > slots {
		out = out[:slots]
	}
	return out
}
