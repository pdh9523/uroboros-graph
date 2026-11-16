// Package specdrive는 노드 ②: 등록·재확정 필요 요구사항을 API 계약·인수 조건·E2E 테스트로 확정한다.
//
// 한 요구사항의 확정 = 스펙 저장소의 PR 하나(브랜치 spec/<ID>). PR 병합이 곧 사람의 승인이다.
package specdrive

import (
	"path"
	"strings"
)

const (
	CatalogFile  = "catalog.json"
	BranchPrefix = "spec/"

	// QuestionFile은 세션이 사람의 판단을 요청할 때 쓰는 파일이다.
	// 코드가 읽어 질문 이슈로 올리고 커밋 전에 지우므로 PR에는 남지 않는다.
	QuestionFile = ".uroboros/question.md"
)

func Branch(id string) string { return BranchPrefix + id }

func IDFromBranch(branch string) (string, bool) {
	id, ok := strings.CutPrefix(branch, BranchPrefix)
	return id, ok && id != ""
}

func SpecDir(id string) string        { return path.Join("specs", id) }
func ContractFile(id string) string   { return path.Join(SpecDir(id), "contract.md") }
func AcceptanceFile(id string) string { return path.Join(SpecDir(id), "acceptance.md") }
func E2EDir(id string) string         { return path.Join(SpecDir(id), "e2e") }
