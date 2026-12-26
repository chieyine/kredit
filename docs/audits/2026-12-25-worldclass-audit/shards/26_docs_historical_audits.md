# Audit Shard: `26_docs_historical_audits`

- **Wave**: 5
- **Base commit**: `dfc97d6`
- **Files in shard**: 62 (502669 lines)
- **Files inspected**: 62
- **Findings**: 6 (critical: 0, high: 1, medium: 3, low: 2)

## Summary

Inspected all 62 files in shard `26_docs_historical_audits` (~19.7 MB of historical audit reports, prompts, CSV/JSON registers, lint logs, and PNG screenshots). Confirmed zero real production secrets, private keys, or live API tokens committed, and zero broken markdown links (remediated in commit `dfc97d6`). Cross-checking historical audit findings against current source revealed three still-open items from `KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md`: `A2-010` (high: AES-GCM field encryption in `internal/auth/postgres.go`, `internal/buyers/postgres.go`, and `internal/notifications/store.go` still omits AAD and key versioning), `A2-006` remainder (medium: `app.operation_actions`, `app.provider_customer_bindings`, and `app.support_cases` remain baselined without RLS tenant policies), and `A2-009` (medium: `credit.PostgresStore` still embeds in-memory `credit.Store`). Repo hygiene issues include 19.7 MB of historical artifacts (led by a 13.26 MB `inventory.json` indexing `.git/` and `node_modules/`), 7 stale root-level audit/prompt files, local developer paths in `frontend-lint.json`, and literal dev DB passwords in `kredit-platform-audit-2026-09-15.md`.

## Findings

### 1. [HIGH] Unresolved A2-010: Field encryption in auth, buyers, and notifications still omits AAD and key versioning

- **File**: `KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md` (lines `247-260`)
- **Category**: `Security & Crypto`
- **Evidence**: KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md (A2-010) flagged that three production stores omit AES-GCM associated data (AAD) and key-version prefixes. Verified still present in current code: internal/auth/postgres.go:676-702 (`gcm.Seal(nonce, nonce, plaintext, nil)`), internal/buyers/postgres.go:589-614 (`gcm.Seal(nonce, nonce, value, nil)`), and internal/notifications/store.go:1019-1052 (`gcm.Seal(nonce, nonce, value, nil)`). By contrast, internal/platformsettings/crypto.go binds the setting key as AAD and prefixes `k1.<keyid>.`.
- **Impact**: Without AAD, ciphertexts can be transplanted across database rows/columns without detection; without key-version prefixes, rotating encryption keys cannot cleanly distinguish old vs. new ciphertexts.
- **Recommendation**: Port the AAD binding (table/column/record-scoped context) and `k1.<keyid>.` versioned envelope pattern from internal/platformsettings/crypto.go into internal/auth/postgres.go, internal/buyers/postgres.go, and internal/notifications/store.go, with backward-compatible decryption for existing rows.

### 2. [MEDIUM] Unresolved A2-006 remainder: Customer-data tables remain baselined without row-level tenant policies

- **File**: `KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md` (lines `143-180`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md (A2-006) identified tenant-bearing tables with no RLS tenant predicate. While Gate 2 was added to scripts/rls-policy-shape-check.sh, docs/compliance/rls-missing-tenant-policy-baseline.txt:21-24 still explicitly exempts `app.operation_actions`, `app.provider_customer_bindings`, and `app.support_cases`.
- **Impact**: Write-offs/fee waivers (`app.operation_actions`), buyer-to-bank provider bindings (`app.provider_customer_bindings`), and support cases (`app.support_cases`) still rely solely on application-layer WHERE clauses for tenant isolation.
- **Recommendation**: Ensure all query paths for `app.operation_actions`, `app.provider_customer_bindings`, and `app.support_cases` set transaction-local tenant context, add `current_organization_id()` / `current_user_id()` RLS policies, and remove them from docs/compliance/rls-missing-tenant-policy-baseline.txt.

### 3. [MEDIUM] Unresolved A2-009: credit.PostgresStore still embeds in-memory Store and NewRuntimeWithDB remains monolithic

- **File**: `KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md` (lines `220-245`)
- **Category**: `Architecture & Reliability`
- **Evidence**: KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md (A2-009) noted that `credit.PostgresStore` embeds the in-memory `credit.Store` and `NewRuntimeWithDB` is a monolithic constructor with ordering-dependent `if database != nil` branches. Verified still present at internal/credit/postgres.go:35-36 (`type PostgresStore struct { *Store ... }`) and internal/web/runtime.go:143.
- **Impact**: Production PostgreSQL credit paths still carry process-local mutable cache/store state and rely on constructor branch ordering to keep pilot limits and adapters active.
- **Recommendation**: Extract domain-specific `buildX(cfg, database)` constructors from `NewRuntimeWithDB` and decouple `credit.PostgresStore` from embedding the in-memory `credit.Store`.

### 4. [MEDIUM] 19.7 MB of historical audit artifacts committed, including 13.26 MB inventory.json with .git and node_modules paths

- **File**: `docs/audits/2026-09-19-file-audit/inventory.json` (lines `1-12`)
- **Category**: `Repo Hygiene & Build Context`
- **Evidence**: docs/audits/2026-09-19-file-audit/inventory.json is 13.26 MB (387,039 lines) and enumerates 55,291 paths including 41,832 `generated-or-temporary`, 6,492 `git-metadata` (`.git/...`), and 5,820 `installed-dependency` (`node_modules/...`) entries, plus local `.env` and `ssh/` filenames (lines 115, 69429-69457). Combined with code-index.json (664 KB), reviews.json (443 KB), file-review-index.json (752 KB), FILES.csv (709 KB), and 5 PNGs (~418 KB), this shard adds ~19.7 MB of historical audit artifacts to the repository.
- **Impact**: Bloats git clone/fetch size, slows repository searches/linters, and enters Docker build contexts unless explicitly excluded in `.dockerignore`.
- **Recommendation**: Move multi-megabyte historical audit JSON/CSV/log/PNG artifacts out of the active git tree (or archive/prune `inventory.json` to exclude `.git/`, `node_modules/`, and build caches) and add `docs/audits/` and `docs/launch-audit-*/` to `.dockerignore`.

### 5. [LOW] Stale root-level audit/prompt markdown files and local filesystem paths in committed lint JSON

- **File**: `Kredit_Local_Launch_Master_Prompt_v2_2026-09-07.md` (lines `1-60`)
- **Category**: `Repo Hygiene & Privacy`
- **Evidence**: Seven historical audit/prompt/handover files sit at the repository root (KREDIT-CODE-AUDIT.md, KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md, KREDIT-LAUNCH-HANDOVER.md, KREDIT-TEST-FIXES-ROUND-2.md, KREDIT-TEST-FIXES.md, Kredit_Local_Launch_Master_Prompt_v2_2026-09-07.md, apply.md). Additionally, docs/audits/2026-09-26-source-audit/frontend-lint.json:3 records local machine path `/Users/macbookpro/Documents/Kredit.com/web/src/app.d.ts`, and Kredit_Local_Launch_Master_Prompt_v2_2026-09-07.md:1-60 contains raw AI prompt instructions at root level.
- **Impact**: Clutters the repository root with superseded operational prompts and exposes local developer filesystem paths in committed JSON lint logs.
- **Recommendation**: Consolidate root-level historical audit/handover markdown files into `docs/audits/archive/` (or remove superseded prompt/fix notes) and strip absolute local paths from committed lint logs.

### 6. [LOW] Literal development database passwords in historical audit markdown

- **File**: `docs/audits/kredit-platform-audit-2026-09-15.md` (lines `267-270`)
- **Category**: `Docs & Credential Hygiene`
- **Evidence**: docs/audits/kredit-platform-audit-2026-09-15.md:267-270 contains literal local PostgreSQL DSNs with passwords (`postgres://kredit:kredit@127.0.0.1:5432/kredit?sslmode=disable`, `kredit-app-development-only`, `kredit-worker-development-only`). While development-only, static credential strings in markdown trigger secret scanners and encourage copy-paste into real environments.
- **Impact**: Creates false-positive/noise in secret scanning and normalizes literal passwords in documentation.
- **Recommendation**: Replace literal development passwords in historical runbooks/audits with `<PASSWORD>` placeholders where feasible, or keep them explicitly allowlisted only if historical immutability is required.

## World-Class Recommendations

- Add `docs/audits/` and `docs/launch-audit-*/` to `.dockerignore` and archive/prune multi-megabyte historical JSON/CSV/PNG artifacts (especially the 13.26 MB `inventory.json` indexing `.git/` and `node_modules/`) into release/CI artifacts rather than the active Git tree.
- Move the seven root-level historical markdown files (`KREDIT-*.md`, `Kredit_Local_Launch_Master_Prompt_v2_2026-09-07.md`, `apply.md`) under `docs/audits/archive/` so the repository root contains only active operational entrypoints.
- Close the remaining open `A2-010` (AAD + versioned key IDs on auth/buyers/notifications field encryption) and `A2-006` (RLS tenant policies on `app.operation_actions`, `app.provider_customer_bindings`, `app.support_cases`) findings tracked in `KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md`.
- Maintain a single canonical `docs/audits/STATUS.md` ledger mapping open/closed audit IDs to commits and tests, rather than accumulating per-pass root handover files.

## Files Assigned

- `KREDIT-CODE-AUDIT.md`
- `KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md`
- `KREDIT-LAUNCH-HANDOVER.md`
- `KREDIT-TEST-FIXES-ROUND-2.md`
- `KREDIT-TEST-FIXES.md`
- `Kredit_Local_Launch_Master_Prompt_v2_2026-09-07.md`
- `apply.md`
- `docs/HISTORICAL_SPEC.md`
- `docs/audits/2026-09-19-file-audit/FILE-BY-FILE.md`
- `docs/audits/2026-09-19-file-audit/FINDINGS.md`
- `docs/audits/2026-09-19-file-audit/FIXES.md`
- `docs/audits/2026-09-19-file-audit/README.md`
- `docs/audits/2026-09-19-file-audit/REVIEW-LIMITS.md`
- `docs/audits/2026-09-19-file-audit/code-index.json`
- `docs/audits/2026-09-19-file-audit/inventory.json`
- `docs/audits/2026-09-19-file-audit/reviews.json`
- `docs/audits/2026-09-20-remediation/BACKUP-SAFETY.md`
- `docs/audits/2026-09-20-remediation/CLOSEOUT.md`
- `docs/audits/2026-09-20-remediation/ERP-CONTRACT.md`
- `docs/audits/2026-09-20-remediation/IMPLEMENTATION.md`
- `docs/audits/2026-09-20-remediation/REPORTING-AND-REVERSALS.md`
- `docs/audits/2026-09-22-batch-01-remediation.md`
- `docs/audits/2026-09-22-batch-02-remediation.md`
- `docs/audits/2026-09-26-source-audit/REPORT.md`
- `docs/audits/2026-09-26-source-audit/backend-lint.log`
- `docs/audits/2026-09-26-source-audit/checks.json`
- `docs/audits/2026-09-26-source-audit/coverage.json`
- `docs/audits/2026-09-26-source-audit/frontend-check.log`
- `docs/audits/2026-09-26-source-audit/frontend-lint.json`
- `docs/audits/2026-09-26-source-audit/openapi-lint.json`
- `docs/audits/2026-09-26-source-audit/screening-candidates.json`
- `docs/audits/2026-09-26-source-audit/syntax-checks.json`
- `docs/audits/2026-09-27-platform-audit/CHECKS.md`
- `docs/audits/2026-09-27-platform-audit/FILES.csv`
- `docs/audits/2026-09-27-platform-audit/IMPLEMENTATION.md`
- `docs/audits/2026-09-27-platform-audit/REPORT.md`
- `docs/audits/kredit-fixes-applied-2026-09-15.md`
- `docs/audits/kredit-platform-audit-2026-09-15.md`
- `docs/launch-audit-2026-09-08/ADMIN-CONNECTIONS.md`
- `docs/launch-audit-2026-09-08/FILE-BY-FILE.md`
- `docs/launch-audit-2026-09-08/PROGRESS.md`
- `docs/launch-audit-2026-09-08/admin-connections-mobile-actions.png`
- `docs/launch-audit-2026-09-08/admin-connections-mobile.png`
- `docs/launch-audit-2026-09-08/file-by-file-audit.json`
- `docs/launch-audit-2026-09-08/file-review-index.json`
- `docs/launch-audit-2026-09-08/home-desktop.png`
- `docs/launch-audit-2026-09-08/home-mobile.png`
- `docs/launch-audit-2026-09-08/initial-browser.log`
- `docs/launch-audit-2026-09-08/signin-desktop.png`
- `docs/launch-audit-2026-09-12/FILE-BY-FILE.md`
- `docs/launch-audit-2026-09-12/FINDINGS.md`
- `docs/launch-audit-2026-09-12/FIXES.md`
- `docs/launch-audit-2026-09-12/PROVIDERS.md`
- `docs/launch-audit-2026-09-12/README.md`
- `docs/launch-audit-2026-09-12/file-review-index.json`
- `docs/launch-audit-2026-09-12/file-review.csv`
- `docs/launch-audit-2026-09-12/findings.json`
- `docs/launch-audit-2026-09-12/repair-status.json`
- `docs/launch-audit-2026-09-12/scope.json`
- `docs/launch-audit-2026-09-21/README.md`
- `docs/launch-audit-2026-09-21/file-review-index.json`
- `docs/launch-audit-2026-09-21/file-review.csv`
