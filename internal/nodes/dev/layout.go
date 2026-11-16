// Package dev는 노드 ③: 확정된 스펙을 개발 저장소에서 구현한다.
//
// 두 저장소를 다룬다. 스펙 저장소(카탈로그·스펙·질문 이슈)는 읽기 전용 기준이고,
// 개발 저장소에 요구사항당 티켓 이슈 하나와 구현 PR(브랜치 dev/<ID>)을 만든다.
// 구현 PR이 병합되면 티켓이 닫히며, 이것이 '구현 완료'다(이후 verify 노드가 배포본을 검증한다).
package dev

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
)

const (
	BranchPrefix = "dev/"

	LabelTicket = "ticket" // 요구사항당 하나의 구현 티켓
	LabelBug    = "bug"    // verify 노드가 발행하는 버그 티켓. 선별 시 우선한다

	// SnapshotDir은 세션이 읽는 스펙 스냅샷 위치다(워크트리 안, 커밋되지 않음).
	// 스펙은 스펙 저장소 소유이므로 세션이 고쳐도 반영되지 않는다.
	SnapshotDir = ".uroboros/spec"
)

func Branch(id string) string { return BranchPrefix + id }

func IDFromBranch(branch string) (string, bool) {
	id, ok := strings.CutPrefix(branch, BranchPrefix)
	return id, ok && id != ""
}

var ticketRe = regexp.MustCompile(`<!-- uroboros:ticket spec=(\S+) -->`)

// TicketMarker는 티켓 본문에 넣는 스펙 해시 마커다. 버그 티켓도 같은 마커를 달아야
// dev 노드가 '스펙이 바뀌어 재구현이 필요하다'고 오해하지 않는다.
func TicketMarker(specHash string) string {
	return fmt.Sprintf("<!-- uroboros:ticket spec=%s -->", specHash)
}

// TicketBody는 티켓 본문이다. 티켓이 어느 스펙 버전(해시)을 기준으로 만들어졌는지 마커로 남긴다.
// 구현 완료 후 스펙이 바뀌면 이 해시가 달라져 재구현 티켓이 새로 생긴다.
func TicketBody(r core.Requirement, specHash, specRepo string) string {
	return fmt.Sprintf("요구사항 `%s` — %s\n\n스펙: `%s` 저장소의 `specs/%s/` (계약·인수 조건·E2E)\n"+
		"이 티켓 하나가 이 요구사항의 구현 작업과 히스토리를 담는다. 구현 PR이 병합되면 닫힌다.\n\n%s",
		r.ID, r.Title, specRepo, r.ID, TicketMarker(specHash))
}

// TicketSpecHash는 티켓 본문에서 스펙 해시를 읽는다.
func TicketSpecHash(body string) (string, bool) {
	m := ticketRe.FindStringSubmatch(body)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// 세션 결과 마커. 스펙 해시는 세션이 어느 스펙을 보고 작업했는지 기록해, 이후 스펙이 바뀌면 알아챈다.
const (
	// MarkerAsked는 스펙 결함 질문으로 구현이 멈춘 세션이다. 답변 후 이어서 구현해야 하므로 '미완료'로 취급한다.
	// 연속 턴 한도 카운트에는 들어가지 않는다(질문 횟수에는 상한이 없다).
	MarkerAsked = "<!-- uroboros:session-asked -->"
)

var specHashRe = regexp.MustCompile(`<!-- uroboros:spec hash=(\S+) -->`)

func SpecMarker(hash string) string { return fmt.Sprintf("<!-- uroboros:spec hash=%s -->", hash) }

// LastSpecHash는 가장 최근 세션이 본 스펙 해시다. 없으면 "".
func LastSpecHash(comments []string) string {
	for i := len(comments) - 1; i >= 0; i-- {
		if m := specHashRe.FindStringSubmatch(comments[i]); m != nil {
			return m[1]
		}
	}
	return ""
}
