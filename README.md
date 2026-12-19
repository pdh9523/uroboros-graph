# uroboros-graph

자율 그래프 주도 개발 도구. **AI가 먼저 일하고, 필요할 때만 사람을 부른다.**
사람은 GitHub 이슈 코멘트(질문 답변)와 PR 승인으로만 결정한다. 전체 흐름은 GitHub Actions에서 매시간 순환한다.

참고: 「노트북을 닫아도 개발은 계속된다: 자율 그래프 주도 개발」(네이버클라우드 이관택) 발표의 설계를 구현한다.

## 원칙
1. **SSOT** — 스펙 저장소 한 곳에 요구사항·진행 상태·계약·인수 조건·E2E를 두고 요구사항 ID로 연결한다. 세션은 매번 새로 뜨므로 컨텍스트는 여기서만 복원한다.
2. **독립·멱등 노드** — 5개 노드는 서로 호출하지 않고 SSOT 상태만 본다. 같은 상태에서 몇 번 돌아도 결과가 같다.
3. **오픈 퀘스천** — 사람의 판단이 필요하면 질문 이슈를 올리고 해당 스펙은 멈춘다. 답이 달리면 다음 사이클에 재개한다.

## 구조
```
internal/core/   결정론적 핵심: 상태 머신·게이트·선별·변경 감지  ← 구현됨
internal/github/ 이슈·PR·라벨 어댑터(gh CLI)와 규약  ← 구현됨
internal/ai/     세션 러너(claude -p, 턴 한도), draft PR 복구  ← 구현됨
internal/nodes/  upstream · spec-drive · dev · verify · audit
internal/adapters/ 검증 어댑터 — localgo(Go 서버), wxt(브라우저 확장, docs/wxt.md)
adapters/        입력(기획서)·출력(배포, FE 이슈) — 프로젝트별
cmd/graph/       CLI (status, run <node>, init)
dashboard/       진행 현황 정적 페이지
```

상세 설계와 구현 순서는 [docs/design.md](docs/design.md).

## 개발
```bash
go test ./...
```
