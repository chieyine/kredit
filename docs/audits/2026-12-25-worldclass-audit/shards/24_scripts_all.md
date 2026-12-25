# Audit Shard: `24_scripts_all`

- **Wave**: 3
- **Base commit**: `dfc97d6`
- **Files in shard**: 69 (4674 lines)
- **Files inspected**: 69
- **Findings**: 30 (critical: 0, high: 5, medium: 14, low: 11)

## Summary

Exhaustively inspected all 69 files in `scripts/` (verified at HEAD `7b30f74`, where `scripts/` matches `dfc97d6`; `aa9800d..7b30f74` only added `docs/audits/` checkpoints) and cross-checked referenced files in `infra/`, `db/migrations/`, `.github/workflows/`, `cmd/`, `internal/`, `web/`, and `docs/`. Found 30 concrete, verified issues: 5 high, 14 medium, and 11 low (0 critical). Highest-risk themes are: (1) unencrypted local VPS deploy backups with no retention and credentials in `pg_dump` argv, (2) deployment gate accepting skipped/neutral/unrelated checks plus single-operator override and broken systemd recovery instructions that omit restoring `/opt/kredit/kredit.service.unit`, (3) serious blind spots in both `rls-policy-shape-check.sh` (`USING (true)`, `WITH CHECK`, `kredit_worker`, single-policy ORs, `business_id`/`owner_user_id`, `jobs`/`public`) and `db-grant-check.sh` (verified hidden column-level `UPDATE` grants on `app.fee_authorizations` and `app.order_credit_notes`, plus all `SECURITY DEFINER` function `EXECUTE` grants), (4) `restore-drill.sh` applying `roles.sql` before capturing the security fingerprint and lacking `--single-transaction` / streaming decryption / fresh-cluster role handling, and (5) widespread PostgreSQL credential exposure via CLI URIs across 10 shell scripts alongside missing DB-host isolation guards on destructive dev/test scripts. All safe read-only self-tests ran and passed (`sub-processor-check`, `supply-chain-pin-check`, `phase6-governance-test`, `phase6-context-audit`, `readme-conformance`, `database-safety-test`, `deploy-gate-test`, `load-env-test`, `security-exit-test`, `sub-processor-check-test`, `implementation-plan-conformance-test`, `legal-publication-check`, `product-contract-sync`, `frontend-api-coverage`, `content-audit`, `data-inventory-test`, and all 32 `test_phase5_*`/`test_provider_evidence` unit tests).

## Findings

### 1. [HIGH] Deployment backups are stored unencrypted on the VPS, lack retention cleanup, and expose DB credentials in `pg_dump` argv

- **File**: `scripts/backup.sh` (lines `1-36`)
- **Category**: `Security & Data Protection / Backup Encryption`
- **Evidence**: scripts/backup.sh:20 executes `pg_dump "${dump_args[@]}" "$backup_database_url"` and writes a plaintext custom-format `backup.dump` to `$backup_dir/kredit-$timestamp-XXXXXX/backup.dump` (used on production deploys via `infra/environments/docker-compose.prod.yml:51-62` with `KREDIT_BACKUP_DIR=/opt/kredit/backups` from `scripts/deploy-production.sh:84`). No `age` encryption is applied (unlike `cmd/backup-r2/main.go`), no retention/pruning exists, no row is recorded in `app.backup_runs`, and the database URI containing credentials is passed directly on the `pg_dump` command line. Note: `docs/runbooks/backup-restore.md:18` documents that deploy backups are unencrypted, but the risk remains active.
- **Impact**: VPS disk compromise, snapshot leakage, or host backup exposure discloses the full production database in plaintext (financial ledger, customer PII, verification metadata, encrypted credential blobs). Local processes can read backup database credentials from `/proc/<pid>/cmdline` while `pg_dump` runs. Unbounded deploy backups can exhaust VPS disk space.
- **Recommendation**: Stream `pg_dump` through `gzip` and `age --recipient "$BACKUP_AGE_RECIPIENT"` (matching `cmd/backup-r2/main.go`), pass connection parameters via `PGHOST`/`PGPORT`/`PGUSER`/`PGPASSWORD`/`PGDATABASE`/`PGSSLMODE`/`PGSSLROOTCERT` environment variables instead of a CLI URI, and prune old local deploy archives once verified.

### 2. [HIGH] Runtime grant gate silently omits column-level grants, `SECURITY DEFINER` function `EXECUTE` grants, sequence/schema grants, `PUBLIC`, and `kredit_backup`

- **File**: `scripts/db-grant-check.sh; scripts/db-grant-inventory.sh` (lines `db-grant-check.sh:33-41; db-grant-inventory.sh:10-16`)
- **Category**: `Tenant Isolation & RLS / Privilege Auditing`
- **Evidence**: Both `scripts/db-grant-check.sh:33-41` and `scripts/db-grant-inventory.sh:11-16` query only `information_schema.role_table_grants WHERE grantee IN ('kredit_app','kredit_worker') AND table_schema IN ('app','ledger','jobs')`. Verified concrete omissions in this repo: `infra/postgres/roles.sql:271` grants `UPDATE(approved_at) ON app.fee_authorizations TO kredit_worker`, yet `docs/compliance/runtime-grant-inventory.txt:205` lists only `select`; `infra/postgres/roles.sql:354` grants `UPDATE(status,approved_by,approved_at,obligation_id) ON app.order_credit_notes TO kredit_app`, yet `docs/compliance/runtime-grant-inventory.txt:103` lists only `insert,select`. Neither script inspects `role_column_grants`, `pg_proc.proacl` (including `SECURITY DEFINER` `EXECUTE` grants to runtime roles or `PUBLIC`), sequence grants, `public.goose_db_version`, `kredit_backup`, login wrappers, or `pg_default_acl`. Additionally, `scripts/db-grant-inventory.sh:10` runs `sed -n '1,/^# Regenerate/p' "$out"`, which duplicates the entire previous file into the new output if the sentinel comment is missing.
- **Impact**: Migrations can silently introduce column-level write privileges on sensitive financial records or grant `EXECUTE` on `SECURITY DEFINER` functions to runtime roles or `PUBLIC` without failing the grant-review gate.
- **Recommendation**: Extend both scripts to inventory and diff column-level grants (`role_column_grants`), routine `EXECUTE` grants (`pg_proc.proacl`, annotated with `SECURITY DEFINER` and `PUBLIC`), sequence grants, schema grants (including `public`), `kredit_backup`, login wrappers, and `pg_default_acl`. In `db-grant-inventory.sh`, fail explicitly if `# Regenerate` is not found.

### 3. [HIGH] Deployment gate accepts skipped/neutral/unrelated check runs and allows single-operator bypass of all release gates with raw override logging

- **File**: `scripts/deploy-production.sh` (lines `24-46, 116-118`)
- **Category**: `Infra / CI / Deployment Gate Security`
- **Evidence**: `scripts/deploy-production.sh:39-44` queries `gh api --paginate "repos/{owner}/{repo}/commits/$revision/check-runs"` and checks only `if [[ -z "$checks" ]] || grep -qvE '^(success|neutral|skipped)$' <<<"$checks"`. It never verifies that required workflows (e.g., CI `verify`) exist and concluded `success`, nor checks commit statuses. Lines 24-30 allow `DEPLOY_OVERRIDE_REASON` (any single-line string of >=20 chars, even repeated characters) to bypass `origin/main`, GitHub checks, and `scripts/phase5-evidence-gate.sh` (all 14 approvals). Line 116 writes `override` verbatim to `/opt/kredit/deploy-overrides.log` without rejecting tabs, carriage returns, or ANSI/control characters.
- **Impact**: A commit whose checks were only `skipped`/`neutral` or contains only an unrelated passing check passes the deploy gate. Any single operator can bypass all CI, branch, pentest, legal, and DPIA gates with an arbitrary 20-char string and forge/corrupt tab-delimited override log entries without external alerting or dual control.
- **Recommendation**: Require explicitly named CI check runs (e.g., `verify`) with `conclusion == "success"` and reject commits with zero `success` checks; validate `DEPLOY_OVERRIDE_REASON` rejects `[[:cntrl:]]` and tabs, require a structured incident reference plus out-of-band immutable logging/alerting and secondary approval (e.g., GitHub Environment protection rules).

### 4. [HIGH] Deploy cutover failure recovery leaves `kredit.service` deleted, swallows backup-schedule failure, omits rollback config state, and leaks remote upload artifacts

- **File**: `scripts/deploy-production.sh` (lines `59-74, 98-112, 131-147, 171, 187-196`)
- **Category**: `Infra / Reliability / Recovery Safety`
- **Evidence**: `scripts/deploy-production.sh:144-146` moves `/etc/systemd/system/kredit.service` to `/opt/kredit/kredit.service.unit` and runs `systemctl mask kredit.service` (creating a `/dev/null` symlink). If cutover fails, `on_exit` (`line 135`) instructs operators: `To recover by hand, run: systemctl unmask kredit.service` — running only `unmask` removes the symlink and leaves no unit file in `/etc/systemd/system/kredit.service`. Lines 187-193 keep `cutover=1` through `systemctl unmask`, `mv`, `daemon-reload`, and `systemctl enable`, so a unit-enable error stops already-healthy migrated `api` and `worker` containers. Lines 195-196 run `install-backup-schedule.sh || printf 'WARNING...'`, exiting 0 even when off-host backups are inactive. Lines 98-112 omit prior `docker-compose.release.yml`, `env.release`, and `release.conf` from `rollback_dir`. Line 171 uses `ps -q caddy` (without `-a`), skipping stopped Caddy containers. Lines 59-74 leak `$upload` and `source.tar.gz` remotely if `scp` or validation fails before `rmdir "$upload"`.
- **Impact**: Operators following printed recovery instructions lose the systemd service unit silently. A late `systemctl enable` failure shuts down a healthy live release. Production can deploy cleanly (exit 0) with off-host backups disabled. Rollback lacks prior release compose/env artifacts, and failed uploads leave stale source tarballs on the VPS.
- **Recommendation**: Update `on_exit` recovery instructions to include restoring `/opt/kredit/kredit.service.unit` and running `systemctl daemon-reload && systemctl enable kredit.service`; move `cutover=0` before `systemctl enable` or avoid stopping healthy containers on unit-enable failures; fail non-zero (or require an explicit waiver) if `install-backup-schedule.sh` fails; snapshot prior `docker-compose.release.yml`, `env.release`, and `release.conf`; use `ps -aq caddy`; add remote cleanup trap for `$upload`.

### 5. [HIGH] RLS policy-shape check misses `USING (true)`, `WITH CHECK`, `kredit_worker`, single-policy ORs, `INSERT`/`UPDATE` policies, and key tenant columns

- **File**: `scripts/rls-policy-shape-check.sh` (lines `55-115`)
- **Category**: `Tenant Isolation & RLS / Security Verification`
- **Evidence**: Gate 1 (`scripts/rls-policy-shape-check.sh:55-67`, specifically line 64) checks only `b.qual ILIKE '%current_user%kredit_app%' AND b.qual NOT ILIKE '%current_organization_id%' AND b.qual NOT ILIKE '%current_user_id%'`. It completely misses: (1) permissive `USING (true)` policies, (2) `current_user = 'kredit_worker'`, `session_user`, `current_role`, `current_setting('role', true)`, and `pg_has_role` policies (e.g., migrations `019`, `052`, `076`, `138`, `140`, `153`, `170`, `182`, `184`), (3) single policies that internally OR a tenant predicate with a blanket role bypass (e.g., `USING (supplier_organization_id = app.current_organization_id() OR current_user = 'kredit_worker')` in `db/migrations/140_split_fee_allocation.sql:11` and `138_collection_settlement_routes.sql:11,27`), and (4) `WITH CHECK` expressions for `INSERT`/`UPDATE`. Gate 2 (`lines 76-97`, line 80) inspects only `c.relkind = 'r'` (skipping partitioned tables `'p'`), only `p.polcmd IN ('r','*')` (ignoring `INSERT`/`UPDATE`/`DELETE`), only 6 column names (missing `owner_user_id`, `business_id`, `buyer_subject_id`, `subject_id`, `owner_id`, `seller_organization_id`, `distributor_organization_id`), and uses substring `ILIKE` matching. Gate 3 (`lines 103-110`) omits `jobs` and `public`.
- **Impact**: Cross-tenant RLS bypasses via `USING (true)`, `WITH CHECK (true)`, `kredit_worker` policies, single-policy ORs, `INSERT`/`UPDATE` policies, or tenant columns such as `business_id`/`owner_user_id` pass CI with false assurance.
- **Recommendation**: Audit both `qual` and `with_check` across all commands (`SELECT`, `INSERT`, `UPDATE`, `DELETE`, `ALL`); detect `true`, `current_user`, `session_user`, `current_role`, `pg_has_role`, and `current_setting('role', true)` even inside single OR'd policies; include `relkind IN ('r','p')`, schemas `jobs` and `public`, and expanded tenant-column name patterns; backstop catalog checks with automated cross-tenant negative SQL tests.

### 6. [MEDIUM] API contract and coverage checkers ignore OpenAPI YAML sections, omit `/api/v1/health`, skip dynamic routes, and ignore HTTP method in `directPaths`

- **File**: `scripts/api-operation-inventory.mjs; scripts/frontend-api-coverage.mjs` (lines `api-operation-inventory.mjs:64-84, 158, 210, 223-231; frontend-api-coverage.mjs:485`)
- **Category**: `API Contract & Coverage Assurance`
- **Evidence**: `scripts/api-operation-inventory.mjs:70` hardcodes `/api/v1/healthz`, `/api/v1/readyz`, `/api/v1/meta`, omitting `/api/v1/health` (registered in `internal/web/server.go:420`). Lines 223-231 parse `api/openapi.yaml` via line regex without tracking top-level section boundaries (`paths:` vs `components:`/`webhooks:`), so `currentPath` persists past the end of `paths:` and can misattribute later 4-space HTTP-method keys. Line 66 matches only literal `HandleFunc("METHOD /path"`. Lines 73-84 (`hasDynamicRouteChoice`) silently exclude template paths using expressions other than `id`/`token`/`public_token`/`*ID`. In `scripts/frontend-api-coverage.mjs:485`, `if (directPaths.has(path)) return false;` ignores HTTP method entirely, so calling `GET` on a path marks `POST`/`DELETE` on that path as covered.
- **Impact**: API contract mismatches (missing `/api/v1/health`, misparsed OpenAPI methods, uncovered HTTP methods on shared paths, uninspected dynamic URLs) silently pass `pnpm run audit`.
- **Recommendation**: Parse `api/openapi.yaml` with a real YAML parser (or strictly stop at the next top-level key after `paths:`), include `GET /api/v1/health`, inventory/flag unresolved dynamic route expressions rather than dropping them, and match `${method} ${path}` instead of bare `path` in `frontend-api-coverage.mjs`.

### 7. [MEDIUM] Ten shell scripts expose PostgreSQL credentials via command-line URI arguments to `psql`/`pg_dump`/`pg_restore`

- **File**: `scripts/backup.sh (and 9 other DB scripts)` (lines `backup.sh:20; configure-development-database.sh:22-23; data-inventory-check.sh:13; data-inventory-generate.sh:15; db-check.sh:10; db-grant-check.sh:33; db-grant-inventory.sh:11; db-reset.sh:21,24; restore-drill.sh:17,38-40; rls-policy-shape-check.sh:55,76,103`)
- **Category**: `Security & Secret Exposure`
- **Evidence**: Ten shell scripts pass raw PostgreSQL URIs (embedding passwords) as CLI arguments to `psql`, `pg_dump`, or `pg_restore`: `scripts/backup.sh:20`, `scripts/configure-development-database.sh:22-23`, `scripts/data-inventory-check.sh:13`, `scripts/data-inventory-generate.sh:15`, `scripts/db-check.sh:10`, `scripts/db-grant-check.sh:33`, `scripts/db-grant-inventory.sh:11`, `scripts/db-reset.sh:21,24`, `scripts/restore-drill.sh:17,38-40`, and `scripts/rls-policy-shape-check.sh:55,76,103`. By contrast, `scripts/recovery_fingerprint.py:21-45` explicitly converts URIs into `PG*` environment variables to avoid exposing credentials in command arguments.
- **Impact**: Concurrent local users, process telemetry, or auditd logs can capture plaintext database credentials (including owner/admin and backup roles) from `/proc/<pid>/cmdline` or `ps`.
- **Recommendation**: Extract a shared helper (e.g., `scripts/pg-exec.sh` reusing `recovery_fingerprint.py:connection_environment`) that strips `PG*`, parses the URI into `PGHOST`/`PGPORT`/`PGUSER`/`PGPASSWORD`/`PGDATABASE`/`PGSSL*` env vars (or a `0600` `PGPASSFILE`), and invokes `psql`/`pg_dump`/`pg_restore` with no credentials on argv.

### 8. [MEDIUM] `bootstrap.sh` creates `.env` without `0600` mode and migrates/seeds before checking `APP_ENV`; `run-migrations.sh` loads `.env` even in production

- **File**: `scripts/bootstrap.sh; scripts/run-migrations.sh` (lines `bootstrap.sh:7-13, 24-26; run-migrations.sh:14-17`)
- **Category**: `Security / Environment Handling`
- **Evidence**: `scripts/bootstrap.sh:8` runs `cp .env.example .env` without `umask 077` or `chmod 600 .env`. Lines 24-26 invoke `go run ./cmd/migrate` before `configure-development-database.sh` validates `APP_ENV=development|test`, and invoke `go run ./cmd/seed` without validating `APP_ENV` or loopback DB host. `scripts/run-migrations.sh:14-17` loads `$root_dir/.env` defaults unconditionally even if `APP_ENV=production`.
- **Impact**: Local `.env` secrets are created with default world-readable permissions (typically `0644`); accidental remote `DATABASE_URL` or stray `.env` values can trigger unintended migrations or demo seeding.
- **Recommendation**: Use `install -m 0600 .env.example .env` in `bootstrap.sh`, assert `APP_ENV=development|test` and a loopback DB host before `migrate`/`seed`, and skip loading `.env` in `run-migrations.sh` when `APP_ENV=production` (or require an explicit `--env-file`).

### 9. [MEDIUM] `ci.sh` runs `-race` on only 4 packages (no integration race checks) and omits offline script/evidence self-tests

- **File**: `scripts/ci.sh` (lines `24-25, 47-51`)
- **Category**: `CI / Concurrency & Regression Coverage`
- **Evidence**: `scripts/ci.sh:25` runs `go test -race ./internal/collections ./internal/credit ./internal/payments ./internal/reports`, omitting `-race` on `internal/ledger`, `internal/web`, `internal/auth`, `internal/disputes`, `internal/tradelines`, `internal/outbox`, `internal/jobs`, `internal/mandates`, `internal/paymentclaims`, `internal/providers/*`, `internal/fees`, `internal/consumer`, and `internal/dsa` (contrast `Taskfile.yml`, which runs `go test -race ./...`), and omitting `-tags=integration`. Furthermore, `scripts/ci.sh` never invokes `scripts/database-safety-test.sh`, `scripts/security-exit-test.sh`, `scripts/trivy-fixture-test.sh`, `scripts/data-inventory-test.py`, `scripts/test_phase5_*.py`, or `scripts/test_provider_evidence.py` (and `.github/workflows/phase5-production-assurance.yml` only triggers on path-filtered PRs, not pushes to `main`).
- **Impact**: Data races in core auth, web, ledger, dispute, outbox, and payment-claim code — and regressions in DB safety guards or evidence verifiers — can merge to `main` undetected.
- **Recommendation**: Run `go test -race ./...` in `ci.sh` (plus `-race -tags=integration` on concurrent DB packages), and invoke the fast offline script test suite (`database-safety-test.sh`, `security-exit-test.sh`, `data-inventory-test.py`, `test_phase5_*.py`, `test_provider_evidence.py`) on every CI run.

### 10. [MEDIUM] Destructive DB, password-reset, and integration-test scripts lack DB-host isolation guards (`db-reset.sh` also omits `-X`, `test-integration.sh` allows owner `APP_DATABASE_URL`)

- **File**: `scripts/configure-development-database.sh; scripts/db-reset.sh; scripts/db-rollback.sh; scripts/test-integration.sh` (lines `configure-development-database.sh:9-27; db-reset.sh:14-24; db-rollback.sh:14-21; test-integration.sh:7-39`)
- **Category**: `Security & Destructive Operation Safety`
- **Evidence**: `scripts/configure-development-database.sh:9-27` checks only `APP_ENV=development|test`, does not verify the DB host is loopback/isolated, and passes `-v app_login_password="$app_password"`, `-v worker_login_password=...`, `-v backup_login_password=...` plus `$role_admin_url` directly on `psql` argv. `scripts/db-reset.sh:14-24` drops `app`, `ledger`, `jobs`, `public CASCADE` gated only on `ALLOW_DB_RESET=true` and `APP_ENV=development|test` (no host guard), and omits `-X` on lines 21 and 24 (executing `~/.psqlrc`). `scripts/db-rollback.sh:14-21` likewise lacks a non-production/loopback host guard. `scripts/test-integration.sh:7-39` has no `APP_ENV` check, no loopback/test-DB guard before running `go run ./cmd/seed` twice and destructive tests, and does not reject `APP_DATABASE_URL == DATABASE_URL` (passing the owner DSN silently bypasses RLS enforcement).
- **Impact**: A misconfigured shell (`APP_ENV=development`, or unset in `test-integration.sh`) with a remote/production `DATABASE_URL` can drop all production schemas, overwrite runtime login passwords with development defaults, or seed demo fixtures into production. Passwords passed in `psql` `-v` argv are exposed to local `/proc` inspection.
- **Recommendation**: Require parsed DB hosts to be loopback (`127.0.0.1`, `::1`, `localhost`) or explicitly allowlisted isolated test hosts; add `APP_ENV` and `APP_DATABASE_URL != DATABASE_URL` / `RIVER_DATABASE_URL != DATABASE_URL` checks (plus non-owner role assertion) in `test-integration.sh`; add `-X` to `db-reset.sh`; pass passwords via stdin/env instead of `psql -v` argv.

### 11. [MEDIUM] `dev.sh` logs to predictable shared `/tmp/kredit-dev` (symlink/disclosure risk) and leaves orphaned `api`/`worker` child processes on exit

- **File**: `scripts/dev.sh` (lines `12-22`)
- **Category**: `Security & Reliability / Local Dev Hygiene`
- **Evidence**: `scripts/dev.sh:12-13` uses a predictable shared directory `tmp_dir="${TMPDIR:-/tmp}/kredit-dev"; mkdir -p "$tmp_dir"` with no `umask 077` or `mktemp -d`, redirecting `api.log` and `worker.log` (which can hold dev OTPs/tokens/traces) into predictable filenames. Line 16 runs `jobs -pr | xargs -r kill 2>/dev/null || true`, which kills `go run` parent PIDs rather than the spawned compiled `api`/`worker` child processes (and `xargs -r` is non-portable on older BSD/macOS).
- **Impact**: On multi-user hosts, local attackers can read dev logs or perform symlink attacks against `/tmp/kredit-dev/{api,worker}.log`. Exiting `dev.sh` can leave orphaned `api`/`worker` processes bound to `:8080` and executing background jobs with stale code.
- **Recommendation**: Set `umask 077` and allocate a private directory with `mktemp -d "${TMPDIR:-/tmp}/kredit-dev.XXXXXX"` (or `.tmp/kredit-dev`), and either build binaries into `$tmp_dir` and run them directly (tracking real PIDs) or signal child process groups on exit.

### 12. [MEDIUM] Recovery fingerprint allows TLS downgrade default, splits snapshot across sessions, omits `SET LOCAL row_security=off` on ledger check, and skips triggers/sequences/non-PUBLIC ACLs

- **File**: `scripts/recovery_fingerprint.py` (lines `25-45, 70-118, 143`)
- **Category**: `Financial & Ledger Correctness / Recovery Verification`
- **Evidence**: `scripts/recovery_fingerprint.py:28-36` strips all `PG*` env vars and sets no default `PGSSLMODE` when `?sslmode=` is absent from the URI (libpq defaults to `prefer`, allowing plaintext fallback on remote hosts); `parsed.path[1:]` is not checked for extra slashes. Line 70 (catalog), lines 74-86 (row digests), and line 117 (unbalanced ledger query) execute in three separate `psql` sessions instead of one `REPEATABLE READ READ ONLY` snapshot. Line 117 also omits `SET LOCAL row_security=off` (so `FORCE ROW LEVEL SECURITY` on a ledger table would silently undercount) and uses `sum(p.debit_kobo)<>sum(p.credit_kobo)` without `COALESCE` or non-negativity checks. Lines 74-86 omit triggers (`pg_trigger`), constraints, indexes, views, sequence `last_value`s, function bodies/`proconfig` (`search_path`), non-PUBLIC ACLs, default privileges, and `public` schema functions. Line 143 calls `json.loads` without duplicate-key rejection.
- **Impact**: Remote fingerprint connections can downgrade to unencrypted TLS; schema/trigger/function/ACL/sequence drift can escape restore verification; ledger balance checks can return false positives if `FORCE RLS` or `NULL` postings occur, or read inconsistent snapshots.
- **Recommendation**: Default `PGSSLMODE=verify-full` (allowing `disable` only on loopback), execute catalog + row digests + ledger invariants inside one `REPEATABLE READ READ ONLY` session with `SET LOCAL row_security=off`, assert `COALESCE(sum(debit_kobo),0)=COALESCE(sum(credit_kobo),0)` and non-negative amounts, include triggers/constraints/indexes/sequences/`prosrc`/`proconfig`/full ACLs/`public` schema, and parse JSON with `object_pairs_hook` rejecting duplicates.

### 13. [MEDIUM] Cloudflare proxy-range updater accepts private/broad CIDRs, uses stale-prone `mkdir` lock, omits `curl` size/TLS flags, and truncates `Caddyfile.prod` in place

- **File**: `scripts/refresh-cloudflare-ranges.sh` (lines `24-45, 67-72`)
- **Category**: `Security / Availability / Proxy Configuration`
- **Evidence**: `scripts/refresh-cloudflare-ranges.sh:24` creates a directory lock (`mkdir "$lock_dir"`) with no staleness recovery — `SIGKILL` or reboot deadlocks future runs indefinitely. Lines 28-29 call `curl` without `--proto '=https' --tlsv1.2 --max-filesize`. Line 43 checks only `network.version != family or network.prefixlen == 0`, allowing RFC1918/loopback/link-local/reserved or overly broad prefixes (e.g., `10.0.0.0/8`, `1.0.0.0/1`, `fc00::/7`). Line 69 truncates `Caddyfile.prod` in place (`cat "$tmp_dir/candidate" > "$caddyfile"`), leaving an empty file if killed mid-write or out of disk. Line 67 creates `$caddyfile.backup.<timestamp>` files with no retention pruning.
- **Impact**: A poisoned upstream response could mark private/broad CIDRs as `trusted_proxies`, enabling spoofed `CF-Connecting-IP`/`X-Forwarded-For` headers and bypassing auth/OTP IP rate limits. A stale lock prevents future range refreshes, collapsing all users behind new Cloudflare ranges onto one rate-limit key. Mid-write failure leaves `Caddyfile.prod` truncated.
- **Recommendation**: Replace `mkdir` locking with `flock` on a lockfile FD; add `--proto '=https' --tlsv1.2 --max-filesize 65536` to `curl`; require `network.is_global` and sensible minimum prefix lengths (e.g., IPv4 `>=12`, IPv6 `>=28`); mount the Caddy config directory so updates can use atomic `mv -f` instead of in-place truncation; prune old backups.

### 14. [MEDIUM] Restore drill masks archive ACL drift by applying `roles.sql` before fingerprinting, lacks `--single-transaction`, writes decrypted dump to disk, and has incomplete empty-target checks

- **File**: `scripts/restore-drill.sh` (lines `9, 17, 23-33, 38-44`)
- **Category**: `Infra / Disaster Recovery & Security Verification`
- **Evidence**: `scripts/restore-drill.sh:38` runs `pg_restore --exit-on-error --no-owner` without `--single-transaction`, then line 39 runs `infra/postgres/roles.sql`, and only then (line 42) captures `recovery_fingerprint.py`. Running `roles.sql` before fingerprinting repairs missing grants/revocations that `roles.sql` re-applies, weakening line 34's guarantee that ACL-stripped archives fail comparison; meanwhile on a fresh cluster without pre-created roles, line 38 fails on ACL grants (CI in `.github/workflows/phase5-production-assurance.yml:133` reuses the source cluster where roles already exist). Line 17 checks only `c.relkind IN ('r','p','v','m','f')`, missing existing schemas, functions, types, and sequences. Line 9 compares `$RESTORE_DATABASE_URL` and `$DATABASE_URL` as raw strings. Lines 23-33 write decrypted `.dump.gz.age` plaintext dumps to temp disk instead of streaming, and accept unencrypted `.dump` files silently. Line 40 spot-checks only one table and one function rather than running `db-grant-check.sh` and `rls-policy-shape-check.sh`.
- **Impact**: Backup ACL omissions can be masked during restore drills; fresh-cluster drills fail unexpectedly; partial restores persist on mid-restore failure; plaintext decrypted archives land on temp disk; an alias DSN string or DB containing functions/schemas/sequences can bypass empty-target checks.
- **Recommendation**: Pre-create bare `NOLOGIN` roles (without blanket grants), stream `age --decrypt | gzip -dc | pg_restore --single-transaction`, capture/compare the security fingerprint BEFORE applying `roles.sql`, expand empty-target checks to `pg_namespace`/`pg_proc`/`pg_type`/sequences, normalize parsed URI host/port/db against `DATABASE_URL`, require an explicit flag for unencrypted archives, and invoke `db-grant-check.sh` and `rls-policy-shape-check.sh`.

### 15. [MEDIUM] Secret-scan fallback silently ignores `rg`/`grep` exit code 2, misses PKCS#8/EC/PGP keys, drifts on `.pem`/`.key`, leaks temp files, and depends on CWD

- **File**: `scripts/security.sh; scripts/trivy-source-scan.sh` (lines `security.sh:26, 50-88; trivy-source-scan.sh:8-16`)
- **Category**: `Security Scanning / Fail-Closed Reliability`
- **Evidence**: `scripts/security.sh:76` and `85` run `if rg ...; then ... exit 1; fi` and `if grep ...; then ... exit 1; fi`, treating exit code `2` (unreadable file, invalid regex, I/O error) as "no secrets found" and silently passing. Both regexes check only `BEGIN (RSA|OPENSSH) PRIVATE KEY|AKIA[0-9A-Z]{16}|password\s*=\s*"[^"$]+"`, missing PKCS#8 `BEGIN PRIVATE KEY`, `BEGIN EC PRIVATE KEY`, `BEGIN PGP PRIVATE KEY BLOCK`, single-quoted passwords, YAML `password:`, `sk_live_`, `ghp_`, and excluding `README.md`/`IMPLEMENTATION_PLAN.md`. The `grep` branch unconditionally excludes `*.pem`/`*.key` (so tracked keys pass without `rg`). Line 26 creates `output_file="$(mktemp)"` without a cleanup trap. Lines 50-87 run in `$PWD` instead of `cd "$root_dir"`. `scripts/trivy-source-scan.sh:16` omits explicit `--secret-config "$root_dir/trivy-secret.yaml"` (unlike `scripts/trivy-fixture-test.sh:19`).
- **Impact**: Scanner I/O/regex errors silently pass the secret check; running `security.sh` from a subdirectory scans only that subtree; fallback scanning misses PKCS#8/EC/PGP private keys and tracked `.pem`/`.key` files when `rg` is absent.
- **Recommendation**: `cd "$root_dir"` in `security.sh`, trap-clean `$output_file`, explicitly fail on `rg`/`grep` exit codes `> 1`, remove unconditional `*.pem`/`*.key` exclusions in `grep`, expand secret regexes (PKCS#8, EC, DSA, PGP, provider tokens), and pass `--secret-config "$root_dir/trivy-secret.yaml"` explicitly in `trivy-source-scan.sh`.

### 16. [MEDIUM] VPS bootstrap leaves TLS key dirs world-traversable, skips Docker GPG fingerprint/version pinning, opens ports 80/443 globally (UFW bypassed by Docker), and sets `TimeoutStartSec=0`

- **File**: `scripts/setup-vps.sh` (lines `14-46, 59-62, 80`)
- **Category**: `Infra / Container & Host Hardening`
- **Evidence**: `scripts/setup-vps.sh:45-46` creates `/opt/kredit/infra/environments/certs` and `db-certs` with `mkdir -p` (default umask `0755`, world-traversable) and omits `/opt/kredit/backups` and `/opt/kredit/releases` (`0700`). Lines 20-23 download `https://download.docker.com/linux/ubuntu/gpg` without verifying a pinned fingerprint/SHA-256, and line 31 installs unpinned `docker-ce`/`containerd.io`/`docker-compose-plugin` packages. Lines 40-41 open `80/tcp` and `443/tcp` to all sources in UFW (and Docker's iptables chains bypass UFW for published ports `80:80`/`443:443` in `infra/environments/docker-compose.prod.yml:162-164`). Lines 59-61 omit `-f docker-compose.release.yml` (drifting from `deploy-production.sh`'s drop-in) and set `TimeoutStartSec=0` (unbounded boot hang). Line 80 references `/opt/kredit/scripts/install-backup-schedule.sh kredit-api:current` which may not exist before the first release archive is deployed.
- **Impact**: Weakened key-directory permissions, unverified supply-chain install during host bootstrap, potential direct-to-origin bypass of Cloudflare WAF/rate limiting, and boot-time hangs if Docker stalls.
- **Recommendation**: Use `install -d -m 0700` for `certs`, `db-certs`, `backups`, and `releases`; verify the Docker APT key fingerprint and pin package versions; restrict origin ports 80/443 via `DOCKER-USER` iptables rules (or Cloudflare Tunnel / Authenticated Origin Pulls); set a bounded `TimeoutStartSec=300` in `kredit.service`.

### 17. [MEDIUM] Sub-processor gate misses non-HTTPS/dynamic/frontend egress and matches backticked hosts anywhere in prose (including non-processor sections)

- **File**: `scripts/sub-processor-check.sh` (lines `16-36`)
- **Category**: `Compliance / Cross-Border Data Transfer Gate`
- **Evidence**: `scripts/sub-processor-check.sh:20` scans only `https://[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}` inside `*.go` under `internal` and `cmd`, missing `http://` outbound calls, IP-literal endpoints, URLs assembled via `fmt.Sprintf`/env vars, and outbound calls in `web/src/` or `scripts/`. Line 32 checks `grep -Fq -- "\`$host\`" "$register"` against the entire `docs/compliance/sub-processors.md`, which also contains backticked hosts in `## Hosts that are not sub-processors` (`docs/compliance/sub-processors.md:48-54`) and could match hosts mentioned in deprecated/prohibited notes.
- **Impact**: Unapproved outbound endpoints (or hosts explicitly listed as prohibited/removed in markdown prose) can silently pass the NDPA cross-border sub-processor check.
- **Recommendation**: Parse only the markdown register table's first column (requiring populated processor, data-sent, and transfer-basis cells), expand scanning to `http://` and server-side `web/src/` code, and pair static checks with runtime egress allowlisting.

### 18. [MEDIUM] Supply-chain pinning ratchet misses mutable images in Compose files, CI services, `docker run`, `# syntax=`, and `COPY --from=`

- **File**: `scripts/supply-chain-pin-check.sh` (lines `29-40`)
- **Category**: `Supply-Chain Security / CI Gates`
- **Evidence**: `scripts/supply-chain-pin-check.sh:31-37` inspects only `uses:` lines in `.github/workflows/*.yml` and `^FROM` lines in `infra/containers/Dockerfile.*`. Verified mutable unpinned image tags missed by the ratchet include: `postgres:18` (`.github/workflows/ci.yml:22`, `.github/workflows/phase5-production-assurance.yml:62,102`, `infra/environments/docker-compose.prod.yml:11,52,65`), `caddy:2.9-alpine` (`infra/environments/docker-compose.prod.yml:157`), `prom/prometheus:v3.14.0` (`.github/workflows/phase5-production-assurance.yml:55,58`), and `# syntax=docker/dockerfile:1.7` (`infra/containers/Dockerfile.api:1`, `Dockerfile.web:1`). Case-insensitive `from`, `FROM --platform=...`, and `COPY --from=<image:tag>` are also unhandled.
- **Impact**: Production database (`postgres:18`) and ingress proxy (`caddy:2.9-alpine`) images silently float to mutable upstream tags, bypassing the pinning ratchet meant to prevent unreviewed upstream changes.
- **Recommendation**: Extend the ratchet to scan `image:` in `.github/workflows/*.yml` and `infra/environments/docker-compose*.yml`, `docker run` image args in workflows, `# syntax=` directives, and case-insensitive `FROM` / `COPY --from=` (stripping `--platform=...`), baselining existing unpinned images until digest-pinned.

### 19. [MEDIUM] Release and provider evidence verifiers allow duplicate JSON keys, unbounded pre-read / TOCTOU, non-string/whitespace reviewers, 0-byte evidence files, and stale provider evidence

- **File**: `scripts/verify_release_evidence.py; scripts/verify_provider_evidence.py` (lines `verify_release_evidence.py:71-97, 109, 139-142; verify_provider_evidence.py:30-35, 53-76, 90-100`)
- **Category**: `Security / Compliance Evidence Integrity`
- **Evidence**: `scripts/verify_release_evidence.py:142` and `scripts/verify_provider_evidence.py:92` call `json.loads` without duplicate-key rejection (unlike `scripts/data-inventory.py:87`, which uses `object_pairs_hook=unique_json`). `verify_release_evidence.py:139` calls `args.manifest.read_bytes()` before checking the 1 MiB limit, and neither script checks `stat.S_ISREG` before reading. `verify_release_evidence.py:71-78` allows open `medium` findings and `accepted_risk` without approver/expiry, and lines 93-97 check only `reviewer != preparer` (not distinct reviewers across independent gates). `verify_provider_evidence.py:30` checks truthiness (`not pack.get("reviewer")`) instead of non-empty stripped strings (same for `expected`/`actual`); line 33 enforces no max-age freshness bound on `completed_at`; lines 72-74 omit `st_size > 0` and have a `stat()`-to-`read_bytes()` TOCTOU; lines 93-100 print `BLOCKED:` messages to stdout instead of stderr.
- **Impact**: Duplicate JSON keys (e.g., duplicate `findings` overwriting an unresolved critical finding), whitespace/non-string reviewer entries, 0-byte evidence files, or multi-year-old provider sandbox packs can pass release/provider evidence gates; unbounded manifest reads or non-regular files can hang/OOM verifiers.
- **Recommendation**: Share `unique_json` (`object_pairs_hook`), verify `stat.S_ISREG` and bounded size before reading, stream SHA-256 with a running byte cap, require `st_size > 0` and non-empty stripped strings, enforce max-age freshness on `provider_evidence.completed_at`, print errors to stderr, and require approver/expiry on `accepted_risk`.

### 20. [LOW] Review-register generator cites missing audit docs, double-hashes files, overwrites its input non-atomically, and skips clean-tree verification

- **File**: `scripts/build-review-register.py` (lines `21, 30-32, 97, 113-114, 132`)
- **Category**: `Audit Traceability & File Safety`
- **Evidence**: `scripts/build-review-register.py:30-32` cites `docs/launch-audit-2026-09-21/FINDINGS.md` and `FILE-BY-FILE.md`, neither of which exists in `docs/launch-audit-2026-09-21/`. Lines 113-114 compute `hashlib.sha256(raw).hexdigest()` twice per file. Line 132 overwrites `DEFAULT_EVIDENCE` (`file-review-index.json`) directly and non-atomically via `write_text`, and line 97 records `commit: head` without checking that the working tree is clean.
- **Impact**: Dirty working-tree file hashes can be misattributed to `HEAD`; missing cited files weaken audit provenance; interrupted writes can corrupt `file-review-index.json`.
- **Recommendation**: Require a clean git working tree (or mark `dirty: true`), compute SHA-256 once per file, write via temp file + atomic `os.replace`, and reconcile or remove citations to missing report files.

### 21. [LOW] Content audit accepts rolled-over dates (`2026-02-31`), exits early before legal/unfinished checks, and misses shared components

- **File**: `scripts/content-audit.mjs` (lines `18, 98, 101-156`)
- **Category**: `Content & Compliance Audit Correctness`
- **Evidence**: `scripts/content-audit.mjs:18` uses `Number.isNaN(Date.parse(date))`, which accepts impossible calendar dates such as `2026-02-31` in V8 (rolls over to March 3) — unlike `scripts/legal-publication-check.mjs:39-42`, which round-trips `toISOString().slice(0, 10)`. Line 98 exits immediately on earlier failures, preventing `unfinishedPhrases` (`lines 101-116`) and `detailedPages` (`lines 125-156`) from running in the same pass. Line 113 scans only `+page.svelte` (missing imported components, `+layout.svelte`, and `blog/articles.ts`). Line 151 matches required legal headings anywhere in source including HTML comments.
- **Impact**: Impossible editorial dates pass silently, and earlier blog errors mask missing legal sections or unfinished wording until subsequent reruns.
- **Recommendation**: Use ISO round-trip validation matching `legal-publication-check.mjs`, remove the premature `process.exit(1)` on line 98, include shared components/layouts in unfinished-phrase scanning, and strip HTML comments before checking legal headings.

### 22. [LOW] Assorted script hygiene gaps: silent missing `go`/`SSH_KEY`, CWD sensitivity, `0600` generated TSV, missing tool checks, and root/hardcoded-IP defaults

- **File**: `scripts/generate.sh; scripts/check-tools.sh; scripts/lint.sh; scripts/test-e2e.sh; scripts/web-test.sh; scripts/data-inventory-generate.sh; scripts/deploy-production.sh` (lines `generate.sh:15; check-tools.sh:5-18; lint.sh:7; test-e2e.sh:4; web-test.sh:4; data-inventory-generate.sh:11,48; deploy-production.sh:14-15,57`)
- **Category**: `Script Hygiene, Portability & Least Privilege`
- **Evidence**: `scripts/generate.sh:15` exits 0 silently if `go` is missing. `scripts/check-tools.sh:5` omits `python3`, `rg`, `age`, `curl`, `jq` and checks no minimum tool versions. `scripts/lint.sh:7`, `scripts/test-e2e.sh:4`, and `scripts/web-test.sh:4` operate relative to CWD instead of `cd "$root_dir"` (`web-test.sh` also omits the `playwright --version` check). `scripts/data-inventory-generate.sh:11,48` writes `docs/compliance/data-inventory.proposed.tsv` via `mktemp` (`0600`) and `mv`, leaving it mode `0600` instead of `0644`. `scripts/deploy-production.sh:14-15,57` hardcodes VPS IP `117.55.235.58`, defaults `VPS_USER` to `root`, and silently drops `-i "$SSH_KEY"` if a caller-supplied key path does not exist.
- **Impact**: Environment-dependent failures, silent SSH key fallback, root-by-default SSH operations, inconsistent file modes, and silently skipped code generation.
- **Recommendation**: Fail loudly when `go` or an explicitly specified `SSH_KEY` is missing; `cd "$root_dir"` in `lint.sh`/`test-e2e.sh`/`web-test.sh`; `chmod 644` before `mv` in `data-inventory-generate.sh`; verify minimum versions and add `python3`/`age` in `check-tools.sh`; move VPS host out of source defaults and use a non-root deploy user with scoped sudoers.

### 23. [LOW] Conformance loop drops trailing row without newline, `data-inventory.py` hardcodes 3-digit migrations, and `database-safety-test.sh` assumes `shasum`

- **File**: `scripts/implementation-plan-conformance.sh; scripts/data-inventory.py; scripts/database-safety-test.sh` (lines `implementation-plan-conformance.sh:43, 77; data-inventory.py:23; database-safety-test.sh:15`)
- **Category**: `Portability & Conformance Edge Cases`
- **Evidence**: `scripts/implementation-plan-conformance.sh:43` uses `while IFS=$'\t' read -r ...; do` without `|| [[ -n "${id:-}" ]]`, silently skipping a final TSV row lacking a trailing newline; line 77 checks `[[ ! -e "$evidence_path" ]]`, accepting empty files or directories. `scripts/data-inventory.py:23` pins `MIGRATION = re.compile(r'[0-9]{3}_[a-z0-9_]+\Z')`, which breaks once migrations reach `1000_`. `scripts/database-safety-test.sh:15` calls `shasum -a 256` directly without `sha256sum` fallback (fails on minimal Linux containers without Perl `shasum`).
- **Impact**: Minor portability and boundary failures on Linux containers, missing-newline TSVs, empty evidence files, and future 4-digit migrations.
- **Recommendation**: Add `|| [[ -n "${id:-}" ]]` and `-s` non-empty check in `implementation-plan-conformance.sh`, widen `MIGRATION` regex to `[0-9]{3,}_[a-z0-9_]+\Z`, and add `sha256sum`/`shasum` fallback in `database-safety-test.sh`.

### 24. [LOW] Launch browser/outage checks overwrite tracked screenshots, treat arbitrary `href`s as CSS selectors, miss query-string `/api/v1/me`, and lack loopback/pageerror guards

- **File**: `scripts/launch-browser-check.mjs; scripts/launch-outage-check.mjs` (lines `launch-browser-check.mjs:1, 5-6, 15, 23-24; launch-outage-check.mjs:1, 4, 21`)
- **Category**: `Frontend QA / Script Safety`
- **Evidence**: `scripts/launch-browser-check.mjs:23` passes every `href` from `.document nav a` directly into `page.locator(link).count()` without verifying it is a `#fragment` anchor. Lines 15 and 24 (and `scripts/launch-outage-check.mjs:21`) overwrite committed `docs/launch-readiness/evidence/*.png` files without `mkdir({ recursive: true })`. Line 6 checks `r.url().endsWith('/api/v1/me')`, missing query-string requests (`/api/v1/me?...`). Neither script restricts `PLAYWRIGHT_BASE_URL` to loopback, imports Playwright via hardcoded relative path `../web/node_modules/@playwright/test/index.mjs`, or fails on `console.error`/`pageerror`.
- **Impact**: Running these scripts mutates committed historical evidence or crashes on non-anchor `href`s/missing directories; query-string `/api/v1/me` calls bypass the guest-session check.
- **Recommendation**: Write screenshots to `.tmp/evidence/` with `mkdir({ recursive: true })`, verify `href.startsWith('#')` and look up via `getElementById`, compare `new URL(r.url()).pathname === '/api/v1/me'`, default/restrict `PLAYWRIGHT_BASE_URL` to loopback, and assert zero `pageerror`s.

### 25. [LOW] Unbounded `.sha256` sidecar read in `verify_backup.py` and fragile constant regex/date check in `legal-publication-check.mjs`

- **File**: `scripts/legal-publication-check.mjs; scripts/verify_backup.py` (lines `legal-publication-check.mjs:14, 27-42; verify_backup.py:15`)
- **Category**: `Validation Hygiene`
- **Evidence**: `scripts/legal-publication-check.mjs:14` matches only `const ${constant} = "([^"]+)"` (fragile against grouped Go `const (...)` blocks) and omits checking `effectiveDate <= today` or verifying rendered legal pages contain published `entityName`/`registrationNumber`/`serviceAddress`/emails. `scripts/verify_backup.py:15` calls `sidecar.read_text(encoding='utf-8')` with no `stat.S_ISREG` or byte-size cap.
- **Impact**: Formatting changes in `versions.go` break the check unnecessarily, and an oversized or FIFO `.sha256` sidecar can OOM/hang `verify_backup.py`.
- **Recommendation**: Check `stat.S_ISREG` and `st_size <= 4096` before reading sidecar in `verify_backup.py`; validate `effectiveDate <= today` and consider exporting legal constants via JSON/Go check in `legal-publication-check.mjs`.

### 26. [LOW] Dotenv loader mishandles indented `export`, malformed lines, inline comments/quotes, and does not block dangerous env vars

- **File**: `scripts/load-env.sh` (lines `14-39`)
- **Category**: `Security & Reliability / Dotenv Parsing`
- **Evidence**: `scripts/load-env.sh:16` uses `line="${line#export }"` (fails on indented `  export KEY=val` or tabs); line 17 (`[[ "$line" == *=* ]] || continue`) silently ignores malformed lines; lines 30-34 strip outer quotes whenever first and last chars match (mangling `"a" "b"` and `"val\"`), leave leading spaces after `=` (`KEY = val`), and do not strip unquoted inline `# comments`; line 23 allows setting arbitrary variables including `PATH`, `LD_PRELOAD`, `DYLD_INSERT_LIBRARIES`, `BASH_ENV`, `IFS`, `GOFLAGS`, `NODE_OPTIONS` (and lowercase keys collide with locals `line`, `key`, `value`, `env_file`).
- **Impact**: Config typos or inline comments silently corrupt environment variables across all 8 callers; no defense-in-depth blocks loader/shell injection variables if an `.env` file is unexpected.
- **Recommendation**: Trim leading whitespace before stripping `export[[:space:]]+`, fail on malformed lines, parse quotes strictly with escape handling, prefix local vars (`__kredit_*`), and reject dangerous loader/shell variable names.

### 27. [LOW] `phase5_load.py` disables keep-alive and misses `HTTPException`; `load-smoke.sh` lacks a production-target guard

- **File**: `scripts/phase5_load.py; scripts/load-smoke.sh` (lines `phase5_load.py:116, 121, 160; load-smoke.sh:4-6`)
- **Category**: `Load Testing Safety & Accuracy`
- **Evidence**: `scripts/phase5_load.py:116` builds a fresh `urllib.request.build_opener(...)` per request (disabling HTTP keep-alive and skewing latency percentiles with TCP setup overhead); lines 121 and 160 catch `(OSError, ValueError)` / `(OSError, ValueError, KeyError, TypeError)`, missing `http.client.HTTPException` subclasses like `BadStatusLine` or `IncompleteRead`. `scripts/load-smoke.sh:4-6` accepts any `BASE_URL` with no guard preventing accidental `k6` execution against production (unlike `phase5_load.py:30`).
- **Impact**: Noisy latency baselines and uncaught tracebacks on malformed HTTP responses; accidental load testing against non-local/production endpoints via `load-smoke.sh`.
- **Recommendation**: Reuse per-worker `http.client.HTTPConnection` objects and catch `http.client.HTTPException` in `phase5_load.py`; enforce loopback-only (or explicit `ALLOW_REMOTE_LOAD=1`) in `load-smoke.sh`.

### 28. [LOW] Phase 6 context and governance audits rely on bypassable line/comment regexes and non-POSIX `grep` extensions

- **File**: `scripts/phase6-context-audit.py; scripts/phase6-governance-test.sh` (lines `phase6-context-audit.py:28-36, 66; phase6-governance-test.sh:22, 27, 41, 53`)
- **Category**: `Static Analysis / Portability`
- **Evidence**: `scripts/phase6-context-audit.py:28,34-36` skips an entire line whenever `Rollback(context.Background())` appears anywhere on it (even if another `context.Background()` call occurs on the same line), excludes `internal/web/runtime.go` entirely, and does not recurse into subdirectories or check `Reports.Track(` outside `internal/web/*.go`. `scripts/phase6-governance-test.sh:22` uses `\s` inside `grep -E` and line 41 uses `\+` inside basic `grep` (non-POSIX GNU extensions); lines 27, 34-36, 41-44, 48 use substring greps satisfiable by comments; line 53 checks only `<lastmod>2026-08-31</lastmod>`.
- **Impact**: Line-level and comment-level heuristics can be bypassed inadvertently, and non-POSIX `grep` patterns risk inconsistent behavior across macOS/BusyBox/GNU environments.
- **Recommendation**: Replace regex scanning in `phase6-context-audit.py` with a small `go/ast` analyzer covering all HTTP handler packages; switch `phase6-governance-test.sh` to POSIX `[[:space:]]`/`grep -E` and strip comments or check AST/config output directly.

### 29. [LOW] Post-deploy check does not validate `API_URL` is non-local HTTPS and omits CSP, `Referrer-Policy`, and API header checks

- **File**: `scripts/post-deploy-check.sh` (lines `7-10, 35-40, 55-64`)
- **Category**: `Infra / Post-Deploy Verification`
- **Evidence**: `scripts/post-deploy-check.sh:7` enforces non-local `https://` on `BASE_URL`, but lines 55-64 apply no scheme/host validation to `API_URL` and omit `--proto '=https' --tlsv1.2` on `curl`. Lines 35-40 assert only `strict-transport-security:`, `x-content-type-options: nosniff`, and `x-frame-options: DENY` on `/` — omitting `content-security-policy:`, `referrer-policy:`, legal pages, and `API_URL` headers. `grep -qF "$LEGAL_ENTITY_NAME"` matches anywhere in raw HTML including comments/meta tags.
- **Impact**: Misconfigured plaintext or local `API_URL` passes silently; regressions in CSP, `Referrer-Policy`, or API security headers go undetected post-deploy.
- **Recommendation**: Apply the non-local HTTPS check to `API_URL`, pass `--proto '=https' --tlsv1.2` to `curl`, and assert `content-security-policy:`, `referrer-policy:`, and API security headers consistent with `infra/environments/Caddyfile.prod`.

### 30. [LOW] Repository audit diverges between `rg` and `git ls-files`, scans Markdown code blocks for links, and misses single-quoted `href`s

- **File**: `scripts/repository-audit.mjs` (lines `14-28, 44-62`)
- **Category**: `Repository Hygiene / Static Check Consistency`
- **Evidence**: `scripts/repository-audit.mjs:14-24` excludes `!.tmp/**`, `!node_modules/**`, etc. for `rg`, whereas the `git ls-files` fallback omits matching pathspec exclusions. `checkMarkdownLinks` (`lines 44-53`) parses raw markdown including fenced/inline code blocks and breaks on URLs with balanced parentheses. `checkStaticRouteLinks` (`lines 55-62`) matches only double-quoted `href="/..."`, missing single-quoted attributes.
- **Impact**: Audit scope varies depending on whether `rg` is installed; code examples trigger false link errors while single-quoted broken links slip past.
- **Recommendation**: Use `git ls-files` as the single canonical file list (or align exclusions across both branches), strip fenced/inline code before Markdown link checking, and match both single- and double-quoted `href` attributes.

## World-Class Recommendations

- Replace ad-hoc shell URI handling with a single shared `scripts/pg-exec.sh` helper (or `pgpass`/libpq env translation matching `recovery_fingerprint.py`) that enforces `sslmode=verify-full` for non-loopback hosts, eliminates all passwords from `/proc/<pid>/cmdline`, and centralizes loopback/disposable-host safety guards for destructive and test scripts.
- Unify `scripts/backup.sh` and `cmd/backup-r2` so every backup (including pre-deploy snapshots) is compressed, `age`-encrypted before touching disk, checksummed, retention-managed, and tested end-to-end via streaming restore (`age --decrypt | gzip -dc | pg_restore --single-transaction`) into a truly isolated empty PostgreSQL cluster before `roles.sql` runs.
- Upgrade database security gates from substring/table-only SQL checks to authoritative catalog + behavioral verification: inventory column grants, `SECURITY DEFINER` `EXECUTE` ACLs (highlighting `PUBLIC`), triggers, sequences, default privileges, and `WITH CHECK` / single-policy OR RLS shapes, paired with automated cross-tenant negative integration tests running strictly as `kredit_app_login` / `kredit_worker_login`.
- Move production deployment from SSH-as-root + single-operator `DEPLOY_OVERRIDE_REASON` to GitHub Actions / signed immutable release artifacts with required named checks, Environment approval gates (dual control for emergencies), dedicated non-root deploy user, immutable off-host audit logging, atomic directory-mounted Caddy config reloads, and digest-pinned base/service/CI images verified by an expanded supply-chain ratchet covering Compose and workflow images.
- Replace brittle regex-based audits (`api-operation-inventory.mjs`, `phase6-context-audit.py`, `sub-processor-check.sh`, `phase6-governance-test.sh`) with parser-backed checks (YAML parser for OpenAPI, `go/ast` analyzer for `context.Background()` and outbound URLs, Markdown AST table parser for `sub-processors.md`), and run `go test -race ./...` plus all offline script/evidence test suites on every push to `main`.
- Decompose `scripts/` into clear, reusable libraries with strict `shellcheck` + `shfmt` + `ruff`/`mypy` + `node --check` enforcement in CI so quoting, portability (GNU vs BSD), CWD independence, and temp-file cleanup are guaranteed systematically rather than reviewed per script.

## Files Assigned

- `scripts/api-lint.sh`
- `scripts/api-operation-inventory.mjs`
- `scripts/backup.sh`
- `scripts/bootstrap.sh`
- `scripts/build-review-register.py`
- `scripts/check-tools.sh`
- `scripts/ci.sh`
- `scripts/configure-development-database.sh`
- `scripts/content-audit.mjs`
- `scripts/data-inventory-check.sh`
- `scripts/data-inventory-generate.sh`
- `scripts/data-inventory-test.py`
- `scripts/data-inventory.py`
- `scripts/database-safety-test.sh`
- `scripts/db-check.sh`
- `scripts/db-grant-check.sh`
- `scripts/db-grant-inventory.sh`
- `scripts/db-reset.sh`
- `scripts/db-rollback.sh`
- `scripts/deploy-gate-test.sh`
- `scripts/deploy-production.sh`
- `scripts/dev.sh`
- `scripts/frontend-api-coverage.mjs`
- `scripts/fuzz.sh`
- `scripts/generate.sh`
- `scripts/implementation-plan-conformance-test.sh`
- `scripts/implementation-plan-conformance.sh`
- `scripts/install-backup-schedule.sh`
- `scripts/launch-browser-check.mjs`
- `scripts/launch-outage-check.mjs`
- `scripts/legal-publication-check.mjs`
- `scripts/lint.sh`
- `scripts/load-env-test.sh`
- `scripts/load-env.sh`
- `scripts/load-smoke.sh`
- `scripts/phase5-evidence-gate.sh`
- `scripts/phase5_load.py`
- `scripts/phase6-context-audit.py`
- `scripts/phase6-governance-test.sh`
- `scripts/post-deploy-check.sh`
- `scripts/prepare-local-infrastructure.sh`
- `scripts/product-contract-sync.mjs`
- `scripts/readme-conformance.sh`
- `scripts/recovery_fingerprint.py`
- `scripts/refresh-cloudflare-ranges.sh`
- `scripts/release-certify.sh`
- `scripts/repository-audit.mjs`
- `scripts/restore-drill.sh`
- `scripts/rls-policy-shape-check.sh`
- `scripts/run-migrations.sh`
- `scripts/security-exit-test.sh`
- `scripts/security.sh`
- `scripts/setup-vps.sh`
- `scripts/sub-processor-check-test.sh`
- `scripts/sub-processor-check.sh`
- `scripts/supply-chain-pin-check.sh`
- `scripts/test-e2e.sh`
- `scripts/test-integration.sh`
- `scripts/test_phase5_backup.py`
- `scripts/test_phase5_fingerprint.py`
- `scripts/test_phase5_load.py`
- `scripts/test_phase5_release_evidence.py`
- `scripts/test_provider_evidence.py`
- `scripts/trivy-fixture-test.sh`
- `scripts/trivy-source-scan.sh`
- `scripts/verify_backup.py`
- `scripts/verify_provider_evidence.py`
- `scripts/verify_release_evidence.py`
- `scripts/web-test.sh`
