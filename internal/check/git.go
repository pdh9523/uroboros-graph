package check

import (
	"context"
	"fmt"
	"strings"

	"github.com/pdh9523/uroboros-graph/internal/core"
	"github.com/pdh9523/uroboros-graph/internal/execx"
)

// catalogPath는 저장소 루트의 카탈로그 파일이다.
const catalogPath = "catalog.json"

// FromGit은 git 저장소 root 에서 base 와 head 를 비교해 스펙 PR을 검사한다.
//
// 비교 기준은 두 커밋의 **merge-base** 다(PR이 만든 변경만 본다. base 브랜치가 그 뒤로 앞서갔어도 PR이 한 일로 오인하지 않는다).
// base 는 보통 `origin/main`, head 는 PR 브랜치의 커밋이다. 작업 트리가 아니라 커밋된 내용만 읽는다.
func FromGit(ctx context.Context, r execx.Runner, root, base, head string) (Result, error) {
	git := func(args ...string) (string, error) {
		res, err := execx.Ok(r.Run(ctx, execx.Cmd{Dir: root, Name: "git", Args: args}))
		return res.Stdout, err
	}
	mb, err := git("merge-base", base, head)
	if err != nil {
		return Result{}, fmt.Errorf("merge-base %s %s: %w (checkout 은 전체 이력이 필요하다: fetch-depth 0)", base, head, err)
	}
	mb = strings.TrimSpace(mb)

	out, err := git("diff", "--name-status", "--no-renames", mb, head)
	if err != nil {
		return Result{}, fmt.Errorf("변경 파일 조회: %w", err)
	}
	changes, err := parseNameStatus(out)
	if err != nil {
		return Result{}, err
	}

	baseCat, err := catalogAt(ctx, r, root, mb)
	if err != nil {
		return Result{}, fmt.Errorf("base 카탈로그: %w", err)
	}
	headCat, err := catalogAt(ctx, r, root, head)
	if err != nil {
		// 카탈로그를 읽을 수 없는 PR은 검사를 통과할 수 없다(구조가 깨졌거나 증거 규칙 위반으로 로드가 거부됐다).
		return Result{Violations: []string{fmt.Sprintf("PR의 catalog.json 을 읽을 수 없다: %v", err)}}, nil
	}
	if headCat == nil {
		headCat = core.NewCatalog()
	}
	return SpecPR(baseCat, headCat, changes), nil
}

// catalogAt은 커밋 rev 시점의 카탈로그를 읽는다. 그 시점에 파일이 없으면 nil.
func catalogAt(ctx context.Context, r execx.Runner, root, rev string) (*core.Catalog, error) {
	spec := rev + ":" + catalogPath
	if res, err := r.Run(ctx, execx.Cmd{Dir: root, Name: "git", Args: []string{"cat-file", "-e", spec}}); err != nil {
		return nil, err
	} else if res.ExitCode != 0 {
		return nil, nil // 파일 없음
	}
	res, err := execx.Ok(r.Run(ctx, execx.Cmd{Dir: root, Name: "git", Args: []string{"show", spec}}))
	if err != nil {
		return nil, err
	}
	return core.Parse([]byte(res.Stdout))
}

// parseNameStatus는 `git diff --name-status --no-renames` 출력을 읽는다("M\tpath").
func parseNameStatus(out string) ([]Change, error) {
	var cs []Change
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		op, path, ok := strings.Cut(line, "\t")
		if !ok || path == "" || len(op) == 0 {
			return nil, fmt.Errorf("해석할 수 없는 diff 줄: %q", line)
		}
		switch op[0] {
		case 'A', 'M', 'D':
			cs = append(cs, Change{Path: path, Op: string(op[0])})
		case 'R', 'C':
			// 이름 바꾸기·복사는 경로 두 개가 한 줄에 온다. --no-renames 로 삭제+추가로 받아야 파일 종류를 잘못 분류하지 않는다.
			return nil, fmt.Errorf("이름 바꾸기·복사가 탐지됐다(--no-renames 가 필요하다): %q", line)
		default: // T(타입 변경) 등은 수정으로 본다
			cs = append(cs, Change{Path: path, Op: "M"})
		}
	}
	return cs, nil
}
