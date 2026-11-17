// Package upstream는 노드 ①: 기획서 변경을 요구사항 카탈로그에 반영한다.
//
// 기획서(화면 단위 파일)의 내용 해시를 카탈로그의 기준점과 비교해 바뀐 파일이 없으면 AI를 부르지 않고 끝난다.
// 바뀐 파일이 있을 때만 AI가 읽고 '제안'(등록·수정·강등·폐기·영향 없음)을 쓰고, 상태 전이는 코드가 검증해 적용한다.
// 결과는 카탈로그 PR이다. 이 PR이 병합되는 순간 같은 PR에 담긴 새 해시가 변경 감지의 기준점이 된다.
package upstream

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

const (
	CatalogFile    = "catalog.json"
	DefaultPlanDir = "plan"
	// Branch는 카탈로그 PR의 브랜치다. 한 번에 하나만 연다(기준점이 하나이기 때문이다).
	Branch = "catalog/update"
	// PseudoReq는 요구사항에 속하지 않는 upstream 질문을 이슈 라벨(req:_upstream)로 묶는 가상 ID다.
	// 이렇게 하면 질문 차단·답변 전달이 요구사항과 같은 방식으로 동작한다.
	PseudoReq = "_upstream"

	ProposalFile = ".uroboros/proposal.json"
)

// HashPlans는 root 아래 planDir의 기획서(.md)를 경로(슬래시, root 기준)→내용 해시로 돌려준다.
// 카탈로그의 sources와 같은 경로 표기를 쓴다.
func HashPlans(root, planDir string) (map[string]string, error) {
	base := filepath.Join(root, filepath.FromSlash(planDir))
	out := map[string]string{}
	if _, err := os.Stat(base); os.IsNotExist(err) {
		return out, nil // 기획서가 아직 없다
	}
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(p), ".md") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = core.HashContent(b)
		return nil
	})
	return out, err
}

// SameHashes는 두 해시 맵이 같은지 비교한다.
func SameHashes(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
