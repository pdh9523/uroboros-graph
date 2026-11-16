// Package gitws는 노드가 PR 브랜치를 격리된 worktree로 체크아웃하게 해 준다.
// 메인 작업 트리(상태 파일의 기준)와 작업 브랜치가 섞이지 않게 하는 것이 목적이다.
package gitws

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/execx"
)

type Worktrees struct {
	R execx.Runner
	// Repo는 원격이 설정된 메인 클론의 경로다.
	Repo string
	// Base는 새 브랜치를 딸 기준 브랜치(예: main).
	Base string
	// Dir은 worktree를 만들 상위 디렉터리다(비우면 임시 디렉터리).
	Dir string
}

func (w *Worktrees) git(ctx context.Context, dir string, args ...string) (execx.Result, error) {
	return execx.Ok(w.R.Run(ctx, execx.Cmd{Dir: dir, Name: "git", Args: args}))
}

// Checkout은 branch가 원격에 있으면 그 최신 상태로, 없으면 Base에서 새로 따서 worktree를 만든다.
// existing는 원격에 이미 있던 브랜치였는지다. cleanup은 worktree를 제거한다.
func (w *Worktrees) Checkout(ctx context.Context, branch string) (dir string, existing bool, cleanup func(), err error) {
	if _, err = w.git(ctx, w.Repo, "fetch", "--quiet", "origin"); err != nil {
		return "", false, nil, err
	}
	res, err := w.R.Run(ctx, execx.Cmd{Dir: w.Repo, Name: "git", Args: []string{"ls-remote", "--exit-code", "--heads", "origin", branch}})
	if err != nil {
		return "", false, nil, err
	}
	existing = res.ExitCode == 0

	parent, ownsParent := w.Dir, false
	if parent == "" {
		ownsParent = true
		if parent, err = os.MkdirTemp("", "uroboros-wt-"); err != nil {
			return "", false, nil, err
		}
	} else if err = os.MkdirAll(parent, 0o755); err != nil {
		return "", false, nil, err
	}
	dir = filepath.Join(parent, strings.ReplaceAll(branch, "/", "_"))

	if existing {
		_, err = w.git(ctx, w.Repo, "worktree", "add", "-B", branch, dir, "origin/"+branch)
	} else {
		_, err = w.git(ctx, w.Repo, "worktree", "add", "-B", branch, dir, "origin/"+w.Base)
	}
	if err != nil {
		return "", false, nil, err
	}
	cleanup = func() {
		_, _ = w.R.Run(context.Background(), execx.Cmd{Dir: w.Repo, Name: "git", Args: []string{"worktree", "remove", "--force", dir}})
		if ownsParent {
			_ = os.RemoveAll(parent) // 우리가 만든 임시 상위 디렉터리만 정리한다
		}
	}
	return dir, existing, cleanup, nil
}
