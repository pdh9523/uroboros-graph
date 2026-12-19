package wxt

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pdh9523/uroboros-graph/internal/execx"
)

// TestSmokeRealPlaywright 는 가짜 없이 실제 npm·Playwright·Chromium 으로 Deploy→E2E 를 한 바퀴 돈다.
// 네트워크(npm)와 Chromium 이 필요해서 UROBOROS_WXT_SMOKE=<@playwright/test 버전> 일 때만 돈다.
//
//	UROBOROS_WXT_SMOKE=1.56.1 go test ./internal/adapters/wxt -run Smoke -v
func TestSmokeRealPlaywright(t *testing.T) {
	pwVersion := os.Getenv("UROBOROS_WXT_SMOKE")
	if pwVersion == "" {
		t.Skip("UROBOROS_WXT_SMOKE 를 설정하면 실제 Playwright 로 돈다")
	}
	repo, rev := newRepo(t, "package-lock.json")
	// WXT 대신 같은 모양의 산출물(.output/chrome-mv3)을 만드는 빌드 스크립트. 서비스 워커가 있는 최소 MV3 확장이다.
	write(t, repo, "package.json", `{"name":"ext","scripts":{"build":"node build.js"}}`)
	write(t, repo, "package-lock.json", `{"name":"ext","lockfileVersion":3,"requires":true,"packages":{"":{"name":"ext"}}}`)
	write(t, repo, "build.js", `const fs=require('fs');fs.mkdirSync('.output/chrome-mv3',{recursive:true});
fs.writeFileSync('.output/chrome-mv3/manifest.json',JSON.stringify({manifest_version:3,name:'smoke',version:'1.0',background:{service_worker:'bg.js'}}));
fs.writeFileSync('.output/chrome-mv3/bg.js','// bg');`)
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "ext")
	git(t, repo, "push", "-q", "origin", "main")
	rev = git(t, repo, "rev-parse", "HEAD")

	spec := t.TempDir()
	write(t, spec, "package.json", `{"name":"e2e","private":true,"devDependencies":{"@playwright/test":"`+pwVersion+`"}}`)
	write(t, spec, "ext.spec.ts", `import { test, expect, chromium } from '@playwright/test';
test.describe('smoke', () => {
  test('서비스 워커가 뜬다', async () => {
    const ctx = await chromium.launchPersistentContext('', { channel: 'chromium', args: [
      '--disable-extensions-except=' + process.env.EXTENSION_PATH, '--load-extension=' + process.env.EXTENSION_PATH] });
    let [sw] = ctx.serviceWorkers();
    if (!sw) sw = await ctx.waitForEvent('serviceworker');
    expect(sw.url()).toContain('chrome-extension://');
    await ctx.close();
  });
  test('일부러 실패', async () => { expect(1).toBe(2); });
});
`)
	r := execx.OS{}
	d := &Deployer{R: r, DevRoot: repo, Base: "main"}
	dep, err := d.Deploy(context.Background(), rev)
	if err != nil {
		t.Fatal(err)
	}
	defer dep.Stop()
	if _, err := os.Stat(filepath.Join(dep.Env["EXTENSION_PATH"], "manifest.json")); err != nil {
		t.Fatal(err)
	}
	res, err := (&E2ERunner{R: r}).Run(context.Background(), spec, dep.Env)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Passed=%v Failed=%v\n%s", res.Passed, res.Failed, res.Output)
	if res.Passed || len(res.Failed) != 1 || !strings.HasSuffix(res.Failed[0], "smoke > 일부러 실패") {
		t.Errorf("실패한 테스트 하나만 보고돼야 한다: %v", res.Failed)
	}
}
