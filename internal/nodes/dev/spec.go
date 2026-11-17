package dev

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

func specDir(id string) string { return path.Join("specs", id) }

// SpecHash는 스펙 저장소 root에서 요구사항 스펙(specs/<ID>/ 이하 전체)의 내용 해시를 계산한다.
// 경로와 내용이 모두 반영되며 순서에 의존하지 않는다. 스펙이 없으면 오류다(확정됐는데 스펙이 없는 상태).
func SpecHash(specRoot, id string) (string, error) {
	base := filepath.Join(specRoot, filepath.FromSlash(specDir(id)))
	var files []string
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(base, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("스펙을 읽을 수 없다(%s): %w", specDir(id), err)
	}
	if len(files) == 0 {
		return "", fmt.Errorf("스펙이 비어 있다: %s", specDir(id))
	}
	sort.Strings(files)
	h := sha256.New()
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(f)))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", f, len(b))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// Snapshot은 세션이 읽을 스펙(specs/<ID>/, CONVENTIONS.md)을 워크트리의 SnapshotDir로 복사한다.
// SnapshotDir에는 모든 것을 무시하는 .gitignore를 두어, 세션이 `git add -A`를 해도 커밋되지 않는다.
func Snapshot(specRoot, worktree, id string) error {
	dst := filepath.Join(worktree, filepath.FromSlash(SnapshotDir))
	if err := os.RemoveAll(dst); err != nil { // 이전 세션의 낡은 스냅샷을 지운다
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(dst), ".gitignore"), []byte("*\n"), 0o644); err != nil {
		return err
	}
	if err := copyTree(filepath.Join(specRoot, filepath.FromSlash(specDir(id))), filepath.Join(dst, filepath.FromSlash(specDir(id)))); err != nil {
		return err
	}
	if b, err := os.ReadFile(filepath.Join(specRoot, "CONVENTIONS.md")); err == nil {
		if err := os.WriteFile(filepath.Join(dst, "CONVENTIONS.md"), b, 0o644); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return snapshotPlans(specRoot, dst, id)
}

// snapshotPlans는 요구사항의 근거 기획서를 같은 상대 경로로 스냅샷에 복사한다(읽기 전용).
// 세션이 스펙과 사람의 이전 답변이 어긋나 보일 때 기획서 원문으로 직접 확인할 수 있어야 한다.
// 카탈로그가 없거나 근거 파일이 없으면 건너뛴다(스펙 스냅샷 자체는 이미 만들어졌다).
func snapshotPlans(specRoot, dst, id string) error {
	cat, err := core.Load(filepath.Join(specRoot, "catalog.json"))
	if err != nil {
		return nil
	}
	r, ok := cat.Get(id)
	if !ok {
		return nil
	}
	for _, src := range r.Sources {
		rel := filepath.FromSlash(src)
		if filepath.IsAbs(rel) || strings.HasPrefix(filepath.ToSlash(filepath.Clean(rel)), "../") {
			continue // 저장소 밖을 가리키는 근거는 복사하지 않는다
		}
		b, err := os.ReadFile(filepath.Join(specRoot, rel))
		if err != nil {
			continue
		}
		target := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}
