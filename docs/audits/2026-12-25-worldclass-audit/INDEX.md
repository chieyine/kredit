# World-Class File-by-File Audit Checkpoint (2026-12-25)

- **Base commit**: `dfc97d6` (local branch `kredit-fixes`, **never push to `origin`**)
- **Total tracked files in scope**: `1,458` (exact mapping in [manifest.json](manifest.json))
- **Audit shards**: `26` divided into `5` resumable waves under `shards/`
- **Remediation batches**: `7` planned under `batches/` (generated after all 26 shards finish)

## How to Resume (if credits run out)

1. Open this file (`docs/audits/2026-12-25-worldclass-audit/INDEX.md`) and find the first `[ ] pending` shard or batch below.
2. Each completed shard is already saved atomically to `shards/<shard>.json` and `shards/<shard>.md` and committed locally on `kredit-fixes`.
3. Ask the next session: *"Resume the 2026-12-25 world-class audit from `docs/audits/2026-12-25-worldclass-audit/INDEX.md`."*
4. Completed shards are skipped automatically; only remaining pending or failed shards run.

## Baseline Checks (`dfc97d6`)

See [baseline-checks.md](baseline-checks.md) for full details.

- [x] `go test ./...` — Passed (all packages green)
- [x] `golangci-lint run --timeout=5m ./...` — Printed `0 issues.` then timed out (exit 4)
- [x] `go test -race ./internal/collections ./internal/credit ./internal/payments ./internal/reports` — Passed
- [x] `pnpm run audit` — Passed (`repository-audit`, `legal-publication-check`, `product-contract-sync`, `frontend-api-coverage`, `content-audit`)
- [x] `pnpm --dir web check` — Passed (`0 errors, 0 warnings`)
- [x] `pnpm --dir web lint` — Passed (eslint + prettier clean)
- [x] `bash scripts/api-lint.sh` — Valid with `409 warnings` (incl. `info-license`, `no-ambiguous-paths` on `/ops/team/roles/{assignmentID}` vs `/ops/team/{userID}/roles`)
- [x] `bash scripts/phase6-governance-test.sh` — Passed
- [x] `python3 scripts/phase6-context-audit.py` — Passed
- [x] `bash scripts/readme-conformance.sh` — Passed
- [x] `bash scripts/sub-processor-check-test.sh` — Passed
- [x] `bash scripts/sub-processor-check.sh` — Passed
- [x] `bash scripts/implementation-plan-conformance-test.sh` — Passed
- [x] `bash scripts/load-env-test.sh` — Passed
- [x] `bash scripts/deploy-gate-test.sh` — Passed
- [x] `bash scripts/security.sh` — Completed (all 5 scanners skipped: `govulncheck`/`gosec`/`osv-scanner`/`trivy` missing, `staticcheck` incompatible with Go toolchain)
- [x] `bash scripts/supply-chain-pin-check.sh` — Passed baseline ratchet (`5 unpinned reference(s) remaining`)

## Audit Shards (26 Shards / 5 Waves)

### Wave 1 — Core Backend & Money Entrypoints
- [x] `01_cmd_all` (20/20 files, 2,464 lines) — 20 findings (`C=0 H=3 M=8 L=9`) — [md](shards/01_cmd_all.md) / [json](shards/01_cmd_all.json)
- [x] `02_internal_web_core` (34/34 files, 6,174 lines) — 21 findings (`C=0 H=6 M=9 L=6`) — [md](shards/02_internal_web_core.md) / [json](shards/02_internal_web_core.json)
- [x] `03_internal_web_handlers` (34/34 files, 8,224 lines) — 17 findings (`C=0 H=4 M=10 L=3`) — [md](shards/03_internal_web_handlers.md) / [json](shards/03_internal_web_handlers.json)
- [x] `05_internal_collections` (34/34 files, 6,930 lines) — 19 findings (`C=1 H=5 M=7 L=6`) — [md](shards/05_internal_collections.md) / [json](shards/05_internal_collections.json)
- [x] `06_internal_providers` (36/36 files, 4,735 lines) — 38 findings (`C=0 H=4 M=22 L=12`) — [md](shards/06_internal_providers.md) / [json](shards/06_internal_providers.json)

### Wave 2 — Financial Core, Auth & Tenancy
- [x] `07_internal_money_core` (40/40 files, 7,355 lines) — 25 findings (`C=0 H=5 M=12 L=8`) — [md](shards/07_internal_money_core.md) / [json](shards/07_internal_money_core.json)
- [x] `08_internal_money_workflows` (40/40 files, 8,068 lines) — 29 findings (`C=0 H=8 M=13 L=8`) — [md](shards/08_internal_money_workflows.md) / [json](shards/08_internal_money_workflows.json)
- [x] `09_internal_auth_access_tenancy` (44/44 files, 6,734 lines) — 21 findings (`C=0 H=5 M=12 L=4`) — [md](shards/09_internal_auth_access_tenancy.md) / [json](shards/09_internal_auth_access_tenancy.json)
- [x] `10_internal_buyers_mandates_onboarding` (41/41 files, 7,120 lines) — 37 findings (`C=0 H=12 M=16 L=9`) — [md](shards/10_internal_buyers_mandates_onboarding.md) / [json](shards/10_internal_buyers_mandates_onboarding.json)
- [x] `11_internal_platform_ops_config` (57/57 files, 8,889 lines) — 28 findings (`C=0 H=6 M=10 L=12`) — [md](shards/11_internal_platform_ops_config.md) / [json](shards/11_internal_platform_ops_config.json)

### Wave 3 — DB, RLS, Jobs, Infra & Scripts
- [x] `12_internal_db_jobs_reliability` (58/58 files, 6,946 lines) — 18 findings (`C=0 H=5 M=9 L=4`) — [md](shards/12_internal_db_jobs_reliability.md) / [json](shards/12_internal_db_jobs_reliability.json)
- [x] `14_db_migrations_early` (120/120 files, 7,332 lines) — 21 findings (`C=0 H=6 M=9 L=6`) — [md](shards/14_db_migrations_early.md) / [json](shards/14_db_migrations_early.json)
- [x] `15_db_migrations_recent_and_roles` (105/105 files, 5,793 lines) — 29 findings (`C=0 H=10 M=14 L=5`) — [md](shards/15_db_migrations_recent_and_roles.md) / [json](shards/15_db_migrations_recent_and_roles.json)
- [x] `23_infra_ci_root_config` (54/54 files, 6,267 lines) — 22 findings (`C=1 H=7 M=10 L=4`) — [md](shards/23_infra_ci_root_config.md) / [json](shards/23_infra_ci_root_config.json)
- [x] `24_scripts_all` (69/69 files, 4,674 lines) — 30 findings (`C=0 H=5 M=14 L=11`) — [md](shards/24_scripts_all.md) / [json](shards/24_scripts_all.json)

### Wave 4 — Frontend SvelteKit & OpenAPI
- [x] `16_web_core_and_lib_1` (75/75 files, 13,470 lines) — 23 findings (`C=0 H=2 M=10 L=11`) — [md](shards/16_web_core_and_lib_1.md) / [json](shards/16_web_core_and_lib_1.json)
- [x] `17_web_lib_2` (50/50 files, 4,727 lines) — 21 findings (`C=0 H=1 M=10 L=10`) — [md](shards/17_web_lib_2.md) / [json](shards/17_web_lib_2.json)
- [x] `18_web_routes_public_auth_admin` (106/106 files, 16,907 lines) — 6 findings (`C=0 H=0 M=3 L=3`) — [md](shards/18_web_routes_public_auth_admin.md) / [json](shards/18_web_routes_public_auth_admin.json)
- [x] `19_web_routes_workspace_1` (18/18 files, 4,818 lines) — 18 findings (`C=0 H=3 M=13 L=2`) — [md](shards/19_web_routes_workspace_1.md) / [json](shards/19_web_routes_workspace_1.json)
- [x] `20_web_routes_workspace_2` (19/19 files, 5,536 lines) — 5 findings (`C=0 H=0 M=2 L=3`) — [md](shards/20_web_routes_workspace_2.md) / [json](shards/20_web_routes_workspace_2.json)
- [x] `22_api_openapi` (4/4 files, 11,760 lines) — 7 findings (`C=0 H=2 M=4 L=1`) — [md](shards/22_api_openapi.md) / [json](shards/22_api_openapi.json)

### Wave 5 — Tests, Comms/Misc & Documentation
- [ ] `04_internal_web_tests` (38 files, 3,587 lines) — pending
- [ ] `13_internal_comms_docs_misc` (74 files, 9,455 lines) — pending
- [ ] `21_web_tests_and_support` (44 files, 6,559 lines) — pending
- [ ] `25_docs_active` (182 files, 20,678 lines) — pending
- [ ] `26_docs_historical_audits` (62 files, 502,669 lines) — pending

## Remediation Batches (Synthesized After Wave 5)

- [ ] `batches/01-security-and-auth.md` — pending synthesis
- [ ] `batches/02-financial-and-collections.md` — pending synthesis
- [ ] `batches/03-tenant-isolation-and-sql-rls.md` — pending synthesis
- [ ] `batches/04-backend-reliability-and-concurrency.md` — pending synthesis
- [ ] `batches/05-frontend-svelte-ux-and-a11y.md` — pending synthesis
- [ ] `batches/06-openapi-infra-ci-and-scripts.md` — pending synthesis
- [ ] `batches/07-tests-docs-and-worldclass-polish.md` — pending synthesis
