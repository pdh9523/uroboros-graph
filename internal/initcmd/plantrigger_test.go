package initcmd

import (
	"strings"
	"testing"
)

// 기획서를 커밋하면 다음 예약 실행을 기다리지 않고 바로 순환이 시작돼야 한다.
func TestCallerStartsOnPlanPush(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev"})
	if len(w.On.Push.Branches) != 1 || w.On.Push.Branches[0] != "main" {
		t.Errorf("스펙 저장소 기본 브랜치의 push 에만: %v", w.On.Push.Branches)
	}
	if len(w.On.Push.Paths) != 1 || w.On.Push.Paths[0] != "plan/**" {
		t.Errorf("기획서 경로의 변경에만 반응해야 함(카탈로그·스펙 변경이 순환을 다시 깨우면 안 된다): %v", w.On.Push.Paths)
	}
	// 노드 선택은 push 에서도 기본(전체)이다. 수동·알림 입력이 없으므로 기본값으로 떨어진다.
	if !strings.Contains(w.Jobs["cycle"].With["nodes"], "'"+defaultNodes+"'") {
		t.Errorf("nodes: %q", w.Jobs["cycle"].With["nodes"])
	}
}

func TestPlanPushFollowsPlanDirAndBase(t *testing.T) {
	_, w := render(t, Params{DevRepo: "o/dev", PlanDir: "docs/plan", Base: "develop"})
	if w.On.Push.Branches[0] != "develop" || w.On.Push.Paths[0] != "docs/plan/**" {
		t.Errorf("%v %v", w.On.Push.Branches, w.On.Push.Paths)
	}
	for name, p := range map[string]Params{
		"기획서 경로에 따옴표":  {DevRepo: "o/dev", PlanDir: `a"b`},
		"기획서 경로에 역슬래시": {DevRepo: "o/dev", PlanDir: `a\b`},
		"브랜치에 따옴표(구문)": {DevRepo: "o/dev", Base: `m"ain`},
		"브랜치에 공백":      {DevRepo: "o/dev", Base: "ma in"},
	} {
		if _, err := Render(p); err == nil {
			t.Errorf("%s: 거부돼야 함(YAML 구문을 깨거나 트리거를 오염시킨다)", name)
		}
	}
}
