package core

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
)

// HashContent는 기획서 파일 내용의 지문이다.
func HashContent(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SourceChanges는 기준점 대비 기획서 파일 변경 내역이다(경로는 정렬됨).
type SourceChanges struct {
	Added, Changed, Removed []string
}

func (s SourceChanges) Empty() bool {
	return len(s.Added)+len(s.Changed)+len(s.Removed) == 0
}

// DiffSources는 현재 기획서 해시를 카탈로그 기준점과 비교한다.
// 변경이 없으면 upstream 노드는 AI를 부르지 않고 여기서 끝난다.
func (c *Catalog) DiffSources(current map[string]string) SourceChanges {
	var s SourceChanges
	for p, h := range current {
		old, ok := c.SourceHashes[p]
		switch {
		case !ok:
			s.Added = append(s.Added, p)
		case old != h:
			s.Changed = append(s.Changed, p)
		}
	}
	for p := range c.SourceHashes {
		if _, ok := current[p]; !ok {
			s.Removed = append(s.Removed, p)
		}
	}
	slices.Sort(s.Added)
	slices.Sort(s.Changed)
	slices.Sort(s.Removed)
	return s
}

// AffectedBy는 변경·삭제된 기획서를 근거로 삼는 요구사항 ID(폐기 제외)를 돌려준다.
// 이들이 강등 후보다.
func (c *Catalog) AffectedBy(s SourceChanges) []string {
	touched := map[string]bool{}
	for _, p := range append(slices.Clone(s.Changed), s.Removed...) {
		touched[p] = true
	}
	var ids []string
	for _, r := range c.Requirements {
		if r.Status == Deprecated {
			continue
		}
		if slices.ContainsFunc(r.Sources, func(p string) bool { return touched[p] }) {
			ids = append(ids, r.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// SetBaseline은 변경 감지 기준점을 갱신한다. 카탈로그 PR이 병합되는 시점에만 호출한다.
func (c *Catalog) SetBaseline(hashes map[string]string) {
	c.SourceHashes = maps.Clone(hashes)
}
