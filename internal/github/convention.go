package github

import "strings"

// 라벨·브랜치·마커 규약. 요구사항 ID가 이슈, PR, 티켓을 잇는 키다.
const (
	LabelQuestion  = "question"   // 사람의 판단이 필요한 질문 이슈
	LabelNeedHuman = "need-human" // 자동 재작업을 멈추고 사람 확인을 요청
	LabelReqPrefix = "req:"       // req:<요구사항ID>

	// 티켓 코멘트에 남기는 세션 결과 마커(연속 중단 횟수 계산용)
	MarkerTurnLimit = "<!-- uroboros:turn-limit -->"
	MarkerSessionOK = "<!-- uroboros:session-ok -->"
)

// ReqLabel은 요구사항 ID에 대한 라벨명이다.
func ReqLabel(id string) string { return LabelReqPrefix + id }

// ReqIDFromLabels는 라벨에서 요구사항 ID를 뽑는다. 없으면 "".
func ReqIDFromLabels(labels []string) string {
	for _, l := range labels {
		if id, ok := strings.CutPrefix(l, LabelReqPrefix); ok && id != "" {
			return id
		}
	}
	return ""
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

func isOpen(state string) bool { return state == "" || strings.EqualFold(state, "open") }

// Blocked는 이번 사이클에 새로 착수하면 안 되는 요구사항 ID를 돌려준다:
// 열린 질문 이슈가 있거나, 이미 열린 PR이 있는 것.
// branchPrefixes는 PR 브랜치 규약(예: "spec/", "dev/")이다.
func Blocked(issues []Issue, prs []PR, branchPrefixes ...string) map[string]bool {
	blocked := map[string]bool{}
	for _, is := range issues {
		if !isOpen(is.State) || !hasLabel(is.Labels, LabelQuestion) {
			continue
		}
		if id := ReqIDFromLabels(is.Labels); id != "" {
			blocked[id] = true
		}
	}
	for _, pr := range prs {
		if !isOpen(pr.State) {
			continue
		}
		if id := ReqIDFromLabels(pr.Labels); id != "" {
			blocked[id] = true
			continue
		}
		for _, p := range branchPrefixes {
			if id, ok := strings.CutPrefix(pr.Head, p); ok && id != "" {
				blocked[id] = true
			}
		}
	}
	return blocked
}

// TrailingTurnLimits는 코멘트 끝에서부터 '연속' 턴 한도 중단 횟수를 센다.
// 정상 종료 마커를 만나면 그 앞은 세지 않는다. 마커 없는 일반 코멘트는 건너뛴다.
func TrailingTurnLimits(comments []string) int {
	n := 0
	for i := len(comments) - 1; i >= 0; i-- {
		switch {
		case strings.Contains(comments[i], MarkerSessionOK):
			return n
		case strings.Contains(comments[i], MarkerTurnLimit):
			n++
		}
	}
	return n
}

// NeedsHuman은 연속 중단이 한도에 도달해 사람 확인으로 넘겨야 할 때 true다.
func NeedsHuman(comments []string, limit int) bool {
	return limit > 0 && TrailingTurnLimits(comments) >= limit
}
