# Baseline Automated Checks (`dfc97d6`)

Recorded on `2026-12-25` on local branch `kredit-fixes` (base commit `dfc97d6`).

| Check | Status | Notes |
| --- | --- | --- |
| `go test ./...` | PASS | All Go packages passed (unit tests; Postgres integration tests skipped without env vars) |
| `go test -race ./internal/collections ./internal/credit ./internal/payments ./internal/reports` | PASS | Zero race conditions reported |
| `golangci-lint run --timeout=5m ./...` | TIMEOUT (exit 4) | Reported `0 issues.` before hitting the 5m timeout (`context deadline exceeded` on full load); needs Go cache warm-up or `--timeout` bump |
| `pnpm run audit` | PASS | `repository-audit` (1,458 files), `legal-publication-check`, `product-contract-sync` (76 calls / 287 routes / 286 ops), `frontend-api-coverage`, `content-audit` (12 articles) |
| `pnpm --dir web check` | PASS | `svelte-check found 0 errors and 0 warnings` |
| `pnpm --dir web lint` | PASS | ESLint + Prettier clean across all matched `src/` and `tests/` files |
| `bash scripts/api-lint.sh` | WARN (409) | Valid OpenAPI 3.1.0 spec, **409 warnings** (incl. `info-license`, `no-ambiguous-paths` on `/ops/team/roles/{assignmentID}` vs `/ops/team/{userID}/roles`, missing `operation-description`, missing `operation-4xx-response`) |
| `bash scripts/phase6-governance-test.sh` | PASS | `phase6_governance=passed` |
| `python3 scripts/phase6-context-audit.py` | PASS | Phase 6 request-context audit passed |
| `bash scripts/readme-conformance.sh` | PASS | Implementation plan + README structural conformance passed |
| `bash scripts/sub-processor-check-test.sh` | PASS | Negative-test self-check passed |
| `bash scripts/sub-processor-check.sh` | PASS | 10 production Go HTTPS references covered |
| `bash scripts/implementation-plan-conformance-test.sh` | PASS | Conformance + self-test passed |
| `bash scripts/load-env-test.sh` | PASS | Environment default loading passed |
| `bash scripts/deploy-gate-test.sh` | PASS | All 8 deploy-gate scenarios passed |
| `bash scripts/security.sh` | SKIPPED (5/5) | Non-strict mode exited 0 because `govulncheck`, `gosec`, `osv-scanner`, and `trivy` are not installed, and `staticcheck` is incompatible with the active Go toolchain |
| `bash scripts/supply-chain-pin-check.sh` | WARN (5) | Passed baseline ratchet with `5 unpinned reference(s) remaining` |

## Immediate Baseline Findings for Remediation

1. **OpenAPI hygiene (`api/openapi.yaml`)**: 409 Redocly warnings including ambiguous route matching (`/ops/team/roles/{assignmentID}` vs `/ops/team/{userID}/roles`), missing `info.license`, missing `operation-description`, and missing `4xx` responses.
2. **Security scanning blind spot (`scripts/security.sh`)**: In this local environment, 0 of 5 security scanners ran (`govulncheck`, `gosec`, `osv-scanner`, `trivy` missing; `staticcheck` incompatible with active Go toolchain). Confirm CI enforces `SECURITY_STRICT=1` with compatible scanner versions.
3. **Supply-chain pinning**: 5 unpinned references remain under `scripts/supply-chain-pin-check.sh` baseline ratchet.
4. **Go lint timeout (`.golangci.yml`)**: `timeout: 3m` is too tight under cold/heavy local load; even with warm cache `--timeout=5m` exited `4` after printing `0 issues.`.
5. **Node engine mismatch warning**: Local machine runs Node `v24.11.0`, while `package.json` specifies `>=24.20.0 <25`.
