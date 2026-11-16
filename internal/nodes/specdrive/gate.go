package specdrive

import (
	"fmt"
	"io/fs"
	"reflect"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

// CloneCatalog는 카탈로그의 깊은 복사본을 만든다.
func CloneCatalog(c *core.Catalog) (*core.Catalog, error) {
	b, err := c.Marshal()
	if err != nil {
		return nil, err
	}
	return core.Parse(b)
}

// ApplyConfirm은 코드가 카탈로그에 확정 전이를 적용한다. 이미 확정이면 아무것도 하지 않는다.
// 상태 전이는 AI가 아니라 이 코드(게이트)만 한다. 사람 승인은 PR 병합으로 이뤄진다.
func ApplyConfirm(c *core.Catalog, id string) error {
	r, ok := c.Get(id)
	if !ok {
		return fmt.Errorf("요구사항 없음: %s", id)
	}
	if r.Status == core.Confirmed {
		return nil
	}
	return c.Transition(id, core.Confirmed, core.SpecDrive, core.Human)
}

// CheckPR은 spec PR이 병합돼도 안전한지 결정론적으로 검사한다. 문제 목록을 돌려주고, 비어 있으면 통과다.
//
//   - 카탈로그 변경은 해당 요구사항의 확정 전이 하나뿐이어야 한다(AI의 상태 임의 수정 차단).
//   - 계약·인수 조건·E2E 산출물이 실제로 있어야 한다.
//
// base는 병합 대상 브랜치의 카탈로그, head는 PR 브랜치의 카탈로그, fsys는 PR 브랜치 파일이다.
func CheckPR(base, head *core.Catalog, id string, fsys fs.FS) []string {
	var problems []string

	// 기대하는 카탈로그 = base에 확정 전이를 적용한 결과. head가 이와 같아야 한다.
	want, err := CloneCatalog(base)
	if err != nil {
		return []string{fmt.Sprintf("base 카탈로그를 읽을 수 없다: %v", err)}
	}
	if err := ApplyConfirm(want, id); err != nil {
		problems = append(problems, fmt.Sprintf("확정 전이가 허용되지 않는다: %v", err))
	} else if !sameCatalog(want, head) {
		problems = append(problems, "catalog.json이 확정 전이 외에 변경되었다(상태·필드·기준점을 AI가 수정하면 안 된다)")
	}

	if r, ok := head.Get(id); !ok || r.Status != core.Confirmed {
		problems = append(problems, fmt.Sprintf("%s 의 상태가 confirmed가 아니다", id))
	}

	for _, f := range []string{ContractFile(id), AcceptanceFile(id)} {
		if b, err := fs.ReadFile(fsys, f); err != nil {
			problems = append(problems, fmt.Sprintf("%s 가 없다", f))
		} else if strings.TrimSpace(string(b)) == "" {
			problems = append(problems, fmt.Sprintf("%s 가 비어 있다", f))
		}
	}
	if entries, err := fs.ReadDir(fsys, E2EDir(id)); err != nil || len(entries) == 0 {
		problems = append(problems, fmt.Sprintf("%s 에 E2E 테스트가 없다", E2EDir(id)))
	}
	return problems
}

func sameCatalog(a, b *core.Catalog) bool {
	ab, err1 := a.Marshal()
	bb, err2 := b.Marshal()
	return err1 == nil && err2 == nil && reflect.DeepEqual(ab, bb)
}
