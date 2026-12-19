package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/pdh9523/uroboros-graph/internal/adapters/localgo"
	"github.com/pdh9523/uroboros-graph/internal/adapters/wxt"
	"github.com/pdh9523/uroboros-graph/internal/execx"
	"github.com/pdh9523/uroboros-graph/internal/nodes/verify"
)

// verifyAdapter 는 verify.json 의 "adapter" 값("localgo"(기본) | "wxt")으로 배포·E2E 어댑터를 고른다.
// verify.json 의 나머지 키는 고른 어댑터의 설정이다.
func verifyAdapter(path string, r execx.Runner, devRoot, base string) (verify.Deployer, verify.E2ERunner, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("검증 어댑터 설정(%s): %w", path, err)
	}
	var head struct {
		Adapter string `json:"adapter"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return nil, nil, fmt.Errorf("검증 어댑터 설정(%s): %w", path, err)
	}
	switch head.Adapter {
	case "", "localgo":
		cfg, err := localgo.LoadConfig(path)
		if err != nil {
			return nil, nil, fmt.Errorf("검증 어댑터 설정(%s): %w", path, err)
		}
		return &localgo.Deployer{R: r, DevRoot: devRoot, Base: base, Cfg: cfg}, &localgo.E2ERunner{R: r}, nil
	case wxt.AdapterName:
		cfg, err := wxt.LoadConfig(path)
		if err != nil {
			return nil, nil, fmt.Errorf("검증 어댑터 설정(%s): %w", path, err)
		}
		return &wxt.Deployer{R: r, DevRoot: devRoot, Base: base, Cfg: cfg}, &wxt.E2ERunner{R: r, Cfg: cfg}, nil
	}
	return nil, nil, fmt.Errorf("검증 어댑터 설정(%s): 알 수 없는 adapter %q (localgo 또는 wxt)", path, head.Adapter)
}
