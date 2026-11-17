package specdrive

import (
	"context"

	"github.com/pdh9523/uroboros-graph/internal/github"
)

// BranchCleaner는 원격 브랜치를 조회·삭제한다(gitws.Worktrees가 구현).
type BranchCleaner interface {
	RemoteTip(ctx context.Context, branch string) (string, error)
	DeleteRemote(ctx context.Context, branch string) error
}

type mergedLister interface {
	ListPRs(ctx context.Context, state string) ([]github.PR, error)
}

// ClearMergedLeftover는 이전 사이클의 PR이 병합된 뒤 지워지지 않고 남은 원격 브랜치를 정리한다.
//
// 같은 요구사항을 다시 확정·구현하면 브랜치 이름(spec/<ID>, dev/<ID>, catalog/update)이 재사용된다.
// 남은 옛 브랜치를 '진행 중인 작업'으로 이어받으면 이미 병합된 옛 커밋 위에서 작업하다 main과 충돌한다.
//
// 안전 조건: 브랜치 끝이 **병합된 PR의 head와 정확히 같을 때만** 지운다. 그 PR로 모든 내용이 main에 들어갔으므로 잃을 것이 없다.
// 병합 뒤 새 커밋이 붙었거나, 병합 없이 닫힌 PR의 브랜치는 사람의 작업일 수 있어 건드리지 않는다.
// 새 PR을 시작할 때(열린 PR이 없을 때)만 호출해야 한다.
func ClearMergedLeftover(ctx context.Context, c BranchCleaner, hub mergedLister, branch string) (bool, error) {
	tip, err := c.RemoteTip(ctx, branch)
	if err != nil || tip == "" {
		return false, err
	}
	merged, err := hub.ListPRs(ctx, "merged")
	if err != nil {
		return false, err
	}
	for _, pr := range merged {
		if pr.Head == branch && pr.SHA == tip {
			return true, c.DeleteRemote(ctx, branch)
		}
	}
	return false, nil
}
