package upstream

import (
	"fmt"
	"sort"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

// CheckPR은 카탈로그 PR이 병합돼도 안전한지 결정론적으로 검사한다. 위반 목록을 돌려주고, 비어 있으면 통과다.
// base는 병합 대상 브랜치의 카탈로그, head는 PR 브랜치의 카탈로그, plans는 PR 브랜치의 기획서 해시다.
//
//   - 기준점(sourceHashes)이 PR 브랜치의 실제 기획서 해시와 같아야 한다. 다르면 제안이 적용되지 않았거나
//     PR이 열린 뒤 기획서가 또 바뀐 것이다(병합하면 반영 안 된 변경이 기준점에 묻혀 영원히 놓친다).
//   - 요구사항은 삭제할 수 없다(폐기는 상태 전이다).
//   - 상태는 upstream에게 허용된 전이(등록, 강등, 폐기)로만 바뀔 수 있고, 새 요구사항은 registered로만 시작한다.
//     AI가 카탈로그를 직접 고쳐 확정·검증으로 올리는 것을 막는다.
func CheckPR(base, head *core.Catalog, plans map[string]string) []string {
	var problems []string
	if !SameHashes(head.SourceHashes, plans) {
		problems = append(problems, "카탈로그의 기획서 기준점이 브랜치의 실제 기획서와 다르다(제안이 적용되지 않았거나 PR이 열린 뒤 기획서가 또 바뀌었다)")
	}
	baseReq := map[string]core.Requirement{}
	for _, r := range base.Requirements {
		baseReq[r.ID] = r
	}
	headReq := map[string]core.Requirement{}
	for _, r := range head.Requirements {
		headReq[r.ID] = r
	}
	var ids []string
	for id := range baseReq {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, ok := headReq[id]; !ok {
			problems = append(problems, fmt.Sprintf("%s: 요구사항을 삭제할 수 없다(폐기는 deprecated 전이로 한다)", id))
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
		if existed && from == hr.Status {
			continue
		}
		if err := core.CheckTransition(from, hr.Status, core.Upstream, core.Human); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", id, err))
		}
	}
	return problems
}
