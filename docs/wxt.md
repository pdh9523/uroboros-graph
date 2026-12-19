# WXT(브라우저 확장) 검증 어댑터

verify·audit 노드는 프로젝트마다 다른 두 가지를 어댑터에 맡긴다: **배포**(리비전을 검증 가능한 환경으로 만든다)와 **E2E 실행**(스펙의 E2E 를 그 환경에 돌린다). 기본 어댑터(`localgo`)는 Go 서버용이다. 이 문서는 [WXT](https://wxt.dev) 확장 프로젝트용 `wxt` 어댑터다. 구현은 `internal/adapters/wxt`.

확장에는 띄울 서버가 없으므로 '배포'는 **확장 빌드**고, E2E 는 **빌드된 확장을 Chromium 에 올려 Playwright 로 돌리는 것**이다. dev 노드의 결정론적 게이트(`checks`)와 나머지 노드는 어댑터와 무관하다.

## 켜기

스펙 저장소 `verify.json` 에 `"adapter": "wxt"` 를 둔다(없으면 `localgo`). 나머지 키는 모두 선택이다.

```json
{
  "adapter": "wxt",
  "checks": [
    {"name": "typecheck", "run": ["pnpm", "exec", "tsc", "--noEmit"]},
    {"name": "unit", "run": ["pnpm", "test"], "timeout": "10m"}
  ]
}
```

| 키 | 기본값 | 내용 |
|---|---|---|
| `install` | 락 파일로 고른다 | 의존성 설치. `pnpm-lock.yaml`→`pnpm install --frozen-lockfile`, `yarn.lock`→`yarn install --frozen-lockfile`, `bun.lock`→`bun install --frozen-lockfile`, `package-lock.json`→`npm ci`, 없으면 `npm install` |
| `build` | `<패키지 매니저> run build` | `package.json` 의 `build` 스크립트(`wxt build`) |
| `extension_dir` | `.output/chrome-mv3` | 빌드 산출물(`manifest.json` 이 있는 곳). 개발 저장소 루트 기준 |
| `step_timeout` | `15m` | 설치·빌드 각각의 제한 시간 |
| `e2e_env` | 없음 | E2E 에 줄 환경변수. 값의 `{extension_path}` 는 빌드된 확장 경로로 치환 |
| `e2e_install` | `npm install --no-audit --no-fund` | E2E 의존성 설치 |
| `browser_install` | `npx playwright install chromium` | 브라우저 설치(이미 있으면 바로 끝난다) |
| `e2e_command` | `npx playwright test --reporter=list,json` | 테스트 실행. 바꾸면 JSON 리포트를 직접 내야 실패한 테스트를 알 수 있다 |

## 동작

**배포(`Deploy`).** 리비전을 임시 워크트리에 체크아웃 → 설치 → 빌드 → `extension_dir/manifest.json` 이 올바른지 확인. 산출물 경로가 E2E 에 환경변수 **`EXTENSION_PATH`** 로 간다. 'main 이 곧 배포본'(원격 `main` 의 최신 커밋)이라는 가정은 `localgo` 와 같다.

**실패 분류.** 제품 결함인지 인프라 문제인지에 따라 다르게 다룬다(제품 결함이 아닌데 버그 티켓을 만들면 dev 노드가 없는 버그를 고치려 든다).

| 상황 | 분류 |
|---|---|
| 빌드 실패, 산출물·`manifest.json` 없음/깨짐, `package.json` 없음 | 제품 결함 → 버그 티켓 |
| 설치 실패(락 파일 불일치 등 코드가 만든 것) | 제품 결함 → 버그 티켓 |
| 설치 실패인데 출력이 네트워크 문제(`ENOTFOUND`, `ETIMEDOUT`, `ERR_PNPM_FETCH`, 5xx, 429 …)로 보임 | 인프라 오류(티켓 없음, 다음 사이클 재시도) |
| 단계 제한 시간 초과, E2E 의존성·브라우저 설치 실패 | 인프라 오류 |
| E2E 테스트가 실패 | 제품 결함 → 버그 티켓(실패한 테스트 이름이 `파일 > describe > 테스트` 로 남는다) |
| 테스트가 시작되지 못함(리포트 없음), 테스트 0건 | 통과도 실패도 아님 → 오류로 보고 |

**E2E(`E2ERunner`).** 스펙의 `specs/<ID>/e2e/` 를 하위 디렉터리까지 임시 디렉터리에 복사한다(`node_modules`, `.git` 은 제외, 심볼릭 링크는 따라가지 않는다). 스펙이 `package.json` 이나 `playwright.config.*` 를 주지 않으면 기본값(`@playwright/test`, 직렬 실행·재시도 없음)을 만든다. 재시도는 어댑터가 아니라 도구(`-e2e-retries`)가 **새 배포 환경에서** 한다.

**보안.** 설치 스크립트·빌드·테스트는 AI 가 쓴 코드를 실행한다. 모든 명령은 `token`·`secret`·`password`·`api key`·`credential` 이 이름에 든 환경변수를 지운 채 돈다(dev 노드의 검사와 같은 규칙, `execx.ScrubArgs`). 의존성의 설치 스크립트는 막지 못하므로, 락 파일이 있는 프로젝트에서 의존성 추가는 사람이 PR 에서 확인한다.

## E2E 작성 규약(스펙 저장소 `CONVENTIONS.md` 에 옮겨 적는다)

- 테스트는 `specs/<ID>/e2e/*.spec.ts` 로 쓴다(Playwright, TypeScript).
- 확장은 `EXTENSION_PATH` 의 산출물을 `chromium.launchPersistentContext` 의 `--disable-extensions-except` 와 `--load-extension` 으로 올린다. `channel: 'chromium'` 을 쓰고 **`headless` 를 켜지 않는다**(확장은 헤드풀 Chromium 이 필요하다. 디스플레이가 없는 리눅스에서는 어댑터가 `xvfb-run` 으로 감싼다).
- 확장 ID 는 서비스 워커 URL(`chrome-extension://<id>/…`)에서 얻는다.
- 시간·외부 네트워크에 기대지 않는다. 간헐 실패는 다시 돌려 통과하면 통과로 기록되지만(`-e2e-retries`) 고쳐야 할 테스트로 표시된다.

## GitHub Actions

재사용 워크플로우 `cycle.yml` 은 스펙 저장소 `verify.json` 의 `adapter` 가 `wxt` 일 때만 추가로 Node 22, `corepack`(pnpm·yarn), Xvfb, Chromium 시스템 라이브러리(`playwright install-deps chromium`)를 설치한다. 다른 어댑터면 아무것도 하지 않는다. 브라우저 본체와 E2E 의존성은 어댑터가 E2E 마다 설치한다.

## 검증 상태

- 단위 테스트(가짜 러너): 패키지 매니저 선택, 실패 분류, 비밀 제거, 복사 규칙, 리포트 해석.
- **실제 Playwright 스모크 테스트**(로컬 macOS, Playwright 1.56.1): 최소 MV3 확장을 빌드해 올리고, 서비스 워커가 뜨는 것과 일부러 실패시킨 테스트 한 건이 `파일 > describe > 테스트` 로 정확히 보고되는 것을 확인했다. 직접 돌려 보려면 `UROBOROS_WXT_SMOKE=1.56.1 go test ./internal/adapters/wxt -run Smoke -v`.
- **확인하지 못한 것:** 실제 WXT 프로젝트(`wxt build`)로 돌려 보지 않았다(스모크의 빌드는 같은 경로에 산출물을 쓰는 스크립트다). GitHub 러너(리눅스, Xvfb)에서의 확장 E2E 와 `cycle.yml` 의 새 단계도 실제로 돌려 보지 않았다. 첫 실행은 `nodes=verify` 수동 실행으로 확인한다.

## 알려진 한계

- 'main 이 곧 배포본'이라 스토어 제출·배포 지연은 모사하지 않는다.
- Chromium 만 지원한다(Firefox 확장은 Playwright 로 올리기 어렵다).
- `yarn` 은 classic(`--frozen-lockfile`)만 기본값이다. Berry 는 `install` 을 직접 지정한다(`["yarn","install","--immutable"]`).
- 한 사이클에서 요구사항을 순차 검증한다(`localgo` 와 같다).
