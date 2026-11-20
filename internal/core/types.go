// Package core는 그래프의 결정론적 핵심(상태 머신, 게이트, 선별, 변경 감지)을 담는다.
// AI 호출이나 GitHub 접근은 여기에 두지 않는다.
package core

// Status는 요구사항 진행 상태다. 한 단계씩만 전이하며,
// 확정된 계약을 바꾸려면 Reconfirm으로 강등한 뒤 다시 확정해야 한다.
type Status string

const (
	Registered Status = "registered" // 카탈로그에 등록됨
	Reconfirm  Status = "reconfirm"  // 재확정 필요(강등됨)
	Confirmed  Status = "confirmed"  // 계약·인수 조건·E2E 확정
	Verified   Status = "verified"   // 배포된 구현이 E2E 통과
	Deprecated Status = "deprecated" // 폐기(종단)
)

func (s Status) valid() bool {
	switch s {
	case Registered, Reconfirm, Confirmed, Verified, Deprecated:
		return true
	}
	return false
}

// Node는 그래프의 노드다. 노드끼리 서로 호출하지 않고 카탈로그 상태만 본다.
type Node string

const (
	Upstream  Node = "upstream"
	SpecDrive Node = "spec-drive"
	Dev       Node = "dev"
	Verify    Node = "verify"
	Audit     Node = "audit"
)

// Approval은 전이 승인 주체다. Human은 카탈로그/스펙 PR 병합, Auto는 결정론적 코드의 자동 병합.
type Approval string

const (
	Human Approval = "human"
	Auto  Approval = "auto"
)

// Evidence는 요구사항이 verified로 올라갈 때 코드가 남기는 증거 원장이다(AI는 쓰지 않는다).
// 어떤 구현 리비전을, 어떤 계약·E2E 버전으로 검증했는지 남겨 이후 스펙이 바뀌었는지 비교할 수 있게 한다.
// verified 가 아니게 되면(강등·폐기) 지워진다.
type Evidence struct {
	Rev          string `json:"rev"`          // 검증한 개발 저장소 리비전
	ContractHash string `json:"contractHash"` // 검증 시점의 계약·인수 조건 해시
	E2EHash      string `json:"e2eHash"`      // 검증 시점의 E2E 해시
	At           string `json:"at"`           // 검증 시각(RFC 3339 UTC)
	// Flaky는 검증 중 먼저 실패했다가 같은 리비전의 재시도에서 통과한 E2E 테스트 이름(쉼표로 구분)이다. 간헐 실패의 기록이다.
	Flaky string `json:"flaky,omitempty"`
}

type Requirement struct {
	// ID는 모든 산출물(이슈, PR, 티켓, 테스트)을 잇는 키다.
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status Status `json:"status"`
	// Priority는 작을수록 먼저 처리한다.
	Priority int `json:"priority"`
	// DependsOn은 이 요구사항보다 먼저 확정돼야 하는 요구사항 ID다.
	DependsOn []string `json:"dependsOn"`
	// Sources는 근거가 된 기획서 파일 경로(화면 단위)다.
	Sources []string `json:"sources"`
	// Evidence는 verified 일 때만 있다(verify 노드가 승격과 함께 남긴다). 이행 전의 verified 에는 없을 수 있다.
	Evidence *Evidence `json:"evidence,omitempty"`
}

// Catalog는 SSOT인 요구사항 원장이다.
type Catalog struct {
	Version      int           `json:"version"`
	Requirements []Requirement `json:"requirements"`
	// SourceHashes는 기획서 파일 경로 → 내용 해시. 카탈로그 PR 병합 시점의 값이 변경 감지 기준점이다.
	SourceHashes map[string]string `json:"sourceHashes"`
}

const CatalogVersion = 1
