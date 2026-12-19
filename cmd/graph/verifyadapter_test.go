package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/adapters/localgo"
	"github.com/pdh9523/uroboros-graph/internal/adapters/wxt"
	"github.com/pdh9523/uroboros-graph/internal/execx"
)

func TestVerifyAdapterSelection(t *testing.T) {
	cases := []struct {
		name, json, wantErr string
		wxt                 bool
	}{
		{"adapter 없으면 localgo", `{"checks":[]}`, "", false},
		{"localgo 명시", `{"adapter":"localgo"}`, "", false},
		{"wxt", `{"adapter":"wxt","extension_dir":"dist/chrome"}`, "", true},
		{"모르는 어댑터", `{"adapter":"flutter"}`, "알 수 없는 adapter", false},
		{"깨진 JSON", `{`, "검증 어댑터 설정", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "verify.json")
			if err := os.WriteFile(p, []byte(tc.json), 0o644); err != nil {
				t.Fatal(err)
			}
			d, e, err := verifyAdapter(p, execx.OS{}, "/dev", "main")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			_, isWxt := d.(*wxt.Deployer)
			_, isLocal := d.(*localgo.Deployer)
			if isWxt != tc.wxt || isLocal == tc.wxt {
				t.Errorf("deployer %T, wxt=%v 이어야 한다", d, tc.wxt)
			}
			if _, ok := e.(*wxt.E2ERunner); ok != tc.wxt {
				t.Errorf("e2e %T", e)
			}
		})
	}
	if _, _, err := verifyAdapter(filepath.Join(t.TempDir(), "none.json"), execx.OS{}, "/d", "main"); err == nil {
		t.Error("없는 파일인데 오류가 없다")
	}
}
