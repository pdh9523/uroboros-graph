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

// 스펙 파일의 종류. 종류마다 바뀌었을 때 파이프라인이 해야 할 일이 다르다(docs/redesign.md).
//   - contract: 계약·인수 조건(그 밖의 알 수 없는 파일 포함). 바뀌면 구현이 달라져야 하므로 재확정과 재구현 경로를 거친다.
//   - e2e: E2E 테스트. 구현 계약은 그대로이므로 강등 없이 고치고 audit가 현재 구현에 다시 돌려 확인한다.
//   - notes: 결정 기록. 상태에도 구현에도 영향이 없다.
type Kind string

const (
	KindContract Kind = "contract"
	KindE2E      Kind = "e2e"
	KindNotes    Kind = "notes"
)

// NotesFile은 결정 기록 파일이다(스펙 디렉터리 기준 상대 경로).
const NotesFile = "decisions.md"

// ClassifyPath는 스펙 디렉터리 기준 상대 경로(슬래시 구분)의 종류를 돌려준다.
// 알 수 없는 파일은 계약으로 본다(보수적: 구현에 영향을 줄 수 있는 변경을 놓치지 않는다).
func ClassifyPath(rel string) Kind {
	switch {
	case rel == NotesFile:
		return KindNotes
	case rel == "e2e" || strings.HasPrefix(rel, "e2e/"):
		return KindE2E
	}
	return KindContract
}

// ClassifySpecFile은 저장소 루트 기준 경로(specs/<ID>/...)가 어느 요구사항의 어떤 종류 파일인지 돌려준다.
// 스펙 파일이 아니면 ok=false.
func ClassifySpecFile(repoPath string) (id string, kind Kind, ok bool) {
	rest, found := strings.CutPrefix(path.Clean(repoPath), "specs/")
	if !found {
		return "", "", false
	}
	id, rel, found := strings.Cut(rest, "/")
	if !found || id == "" || rel == "" {
		return "", "", false
	}
	return id, ClassifyPath(rel), true
}

// Hashes는 요구사항 스펙의 종류별 내용 해시다.
type Hashes struct {
	Contract string // 계약·인수 조건
	E2E      string // E2E 테스트
	Notes    string // 결정 기록
	Full     string // 스펙 전체(이행 전 티켓이 쓰던 해시, 세션이 본 스펙의 버전 표시)
}

// Behavior는 구현의 동작을 정의하는 부분(계약·E2E)의 해시다. 결정 기록만 바뀐 것은 감사를 다시 할 이유가 아니다.
func (h Hashes) Behavior() string {
	sum := sha256.Sum256([]byte(h.Contract + "\x00" + h.E2E))
	return hex.EncodeToString(sum[:])[:16]
}

// TicketCurrent는 티켓이 현재 스펙으로 만들어진 것인지 판단한다. 티켓 마커는 계약 해시를 쓰므로 E2E나 결정 기록만
// 바뀌어도 재구현 티켓이 생기지 않는다. 이행 전의 티켓(스펙 전체 해시)은 스펙이 하나도 안 바뀐 경우에만 현재로 본다.
func (h Hashes) TicketCurrent(ticketHash string) bool {
	return ticketHash != "" && (ticketHash == h.Contract || ticketHash == h.Full)
}

func specDirPath(specRoot, id string) string {
	return filepath.Join(specRoot, filepath.FromSlash(specDir(id)))
}

func listFiles(base string) ([]string, error) {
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
	sort.Strings(files)
	return files, err
}

// hashFiles는 경로와 내용을 모두 반영하는 해시다. 입력은 정렬된 목록이어야 한다.
func hashFiles(base string, files []string) (string, error) {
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

// ComputeHashes는 스펙 저장소 root에서 요구사항 스펙(specs/<ID>/ 이하)의 종류별 해시를 계산한다.
// 스펙이 없거나 비어 있으면 오류다(확정됐는데 스펙이 없는 상태).
func ComputeHashes(specRoot, id string) (Hashes, error) {
	base := specDirPath(specRoot, id)
	files, err := listFiles(base)
	if err != nil {
		return Hashes{}, fmt.Errorf("스펙을 읽을 수 없다(%s): %w", specDir(id), err)
	}
	if len(files) == 0 {
		return Hashes{}, fmt.Errorf("스펙이 비어 있다: %s", specDir(id))
	}
	groups := map[Kind][]string{}
	for _, f := range files {
		k := ClassifyPath(f)
		groups[k] = append(groups[k], f)
	}
	var hs Hashes
	for k, dst := range map[Kind]*string{KindContract: &hs.Contract, KindE2E: &hs.E2E, KindNotes: &hs.Notes} {
		if *dst, err = hashFiles(base, groups[k]); err != nil {
			return Hashes{}, err
		}
	}
	if hs.Full, err = hashFiles(base, files); err != nil {
		return Hashes{}, err
	}
	return hs, nil
}

// SpecHash는 스펙 전체(specs/<ID>/ 이하)의 내용 해시다. 경로와 내용이 모두 반영되며 순서에 의존하지 않는다.
// 세션이 어느 버전의 스펙을 보고 작업했는지 표시하는 데 쓴다(스펙의 어떤 파일이 바뀌어도 알아채야 한다).
func SpecHash(specRoot, id string) (string, error) {
	hs, err := ComputeHashes(specRoot, id)
	return hs.Full, err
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
