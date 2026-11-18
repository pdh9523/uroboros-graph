package core

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
)

func NewCatalog() *Catalog {
	return &Catalog{Version: CatalogVersion, Requirements: []Requirement{}, SourceHashes: map[string]string{}}
}

func (c *Catalog) find(id string) *Requirement {
	for i := range c.Requirements {
		if c.Requirements[i].ID == id {
			return &c.Requirements[i]
		}
	}
	return nil
}

// Get은 요구사항의 복사본을 돌려준다.
func (c *Catalog) Get(id string) (Requirement, bool) {
	if r := c.find(id); r != nil {
		return *r, true
	}
	return Requirement{}, false
}

// unmetDependencies는 확정(또는 검증)되지 않은 선행 요구사항 ID를 돌려준다.
func (c *Catalog) unmetDependencies(r Requirement) []string {
	var out []string
	for _, d := range r.DependsOn {
		dep := c.find(d)
		if dep == nil || (dep.Status != Confirmed && dep.Status != Verified) {
			out = append(out, d)
		}
	}
	return out
}

// validate는 카탈로그의 구조적 불변식을 검사한다.
func (c *Catalog) validate() error {
	if c.Version != CatalogVersion {
		return fmt.Errorf("지원하지 않는 카탈로그 버전: %d", c.Version)
	}
	seen := map[string]bool{}
	for _, r := range c.Requirements {
		if r.ID == "" {
			return fmt.Errorf("ID가 빈 요구사항이 있다")
		}
		if seen[r.ID] {
			return fmt.Errorf("중복 ID: %s", r.ID)
		}
		seen[r.ID] = true
		if !r.Status.valid() {
			return fmt.Errorf("%s: 알 수 없는 상태 %q", r.ID, r.Status)
		}
		if r.Evidence != nil && r.Status != Verified {
			return fmt.Errorf("%s: 증거는 verified 일 때만 있을 수 있다(상태 %s)", r.ID, r.Status)
		}
	}
	for _, r := range c.Requirements {
		for _, d := range r.DependsOn {
			if !seen[d] {
				return fmt.Errorf("%s: 존재하지 않는 선행 요구사항 %s", r.ID, d)
			}
		}
	}
	return c.checkCycles()
}

func (c *Catalog) checkCycles() error {
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var visit func(id string, path []string) error
	visit = func(id string, path []string) error {
		switch state[id] {
		case visiting:
			return fmt.Errorf("의존성 순환: %v", append(path, id))
		case done:
			return nil
		}
		state[id] = visiting
		for _, d := range c.find(id).DependsOn {
			if err := visit(d, append(path, id)); err != nil {
				return err
			}
		}
		state[id] = done
		return nil
	}
	for _, r := range c.Requirements {
		if err := visit(r.ID, nil); err != nil {
			return err
		}
	}
	return nil
}

// Marshal은 diff가 안정적이도록 ID순으로 정렬해 직렬화한다.
func (c *Catalog) Marshal() ([]byte, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	out := *c
	out.Requirements = slices.Clone(c.Requirements)
	slices.SortFunc(out.Requirements, func(a, b Requirement) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	for i := range out.Requirements {
		if out.Requirements[i].DependsOn == nil {
			out.Requirements[i].DependsOn = []string{}
		}
		if out.Requirements[i].Sources == nil {
			out.Requirements[i].Sources = []string{}
		}
	}
	b, err := json.MarshalIndent(out, "", "  ") // map 키는 json이 정렬한다
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func Parse(data []byte) (*Catalog, error) {
	var c Catalog
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("카탈로그 파싱 실패: %w", err)
	}
	if c.SourceHashes == nil {
		c.SourceHashes = map[string]string{}
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func Load(path string) (*Catalog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

func (c *Catalog) Save(path string) error {
	data, err := c.Marshal()
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
