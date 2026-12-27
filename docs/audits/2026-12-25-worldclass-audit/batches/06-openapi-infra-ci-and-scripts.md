# Batch 06 — OpenAPI Spec, Infrastructure, CI Workflows & Scripts

- **Scope**: OpenAPI 3.1 spec & Redocly warnings, GitHub Actions pinning, Docker/Terraform/systemd hardening, backup/restore/deploy scripts, and local security tooling.
- **Total findings**: 49 (`critical`: 1, `high`: 10, `medium`: 23, `low`: 15)

## Findings

### 1. [CRITICAL] `.dockerignore` fails to exclude subdirectory `.env.*` secrets, Terraform state, and database dumps

- [x] **Status**: fixed (`.dockerignore` now excludes `**/.env`, `**/.env.*`, `!**/.env.example`, `**/certs`, `**/db-certs`, `backups`, `**/backups`, `**/*.tfstate*`, `**/.terraform`, `**/backend.hcl`, `**/*.dump`, `**/*.sql.gz`, `**/*.age`, `**/*.bak`)
- **Shard**: `23_infra_ci_root_config`
- **File**: `.dockerignore` (lines `19-26`)
- **Category**: `Security & Secret Hygiene`
- **Evidence**: .dockerignore lines 19-21 specify `.env`, `.env.*`, and `!.env.example` without `**/`, unlike lines 4-7 (`**/ssh`, `**/.ssh`, `**/id_ed25519`, `**/id_rsa`) and lines 25-26 (`**/*.pem`, `**/*.key`). In Docker/BuildKit `.dockerignore` syntax, unprefixed patterns match only the build-context root, so `infra/environments/.env.production`, `infra/environments/.env.runtime`, `infra/environments/.env.backup`, and `web/.env*` are NOT excluded. `.dockerignore` also omits `*.tfstate`, `*.tfstate.*`, `.terraform`, `infra/environments/backend.hcl`, `*.dump`, `*.dump.gz`, `*.dump.age`, `*.sql.gz`, `**/id_ecdsa`, `**/id_dsa`, `**/*.p12`, `**/*.pfx`, and `**/*.jks`. `infra/containers/Dockerfile.api` line 15 runs `COPY . .` with context `../..` (`infra/environments/docker-compose.prod.yml` lines 33-34, 95-96, 130-131), and `scripts/setup-vps.sh` line 79 directs initial bootstrap via `docker compose --env-file .env.production -f docker-compose.prod.yml up -d --build`.
- **Impact**: On initial VPS bootstrap (where `.env.production`, `.env.runtime`, and `.env.backup` are real files inside `infra/environments/`) and on any developer host holding local `.env.*`, Terraform state, or database dumps in subdirectories, production database passwords, encryption/signing keys, provider credentials, and backups are sent into the Docker build context and copied into the `build` stage image layers and BuildKit cache. Under `scripts/deploy-production.sh` (which symlinks `.env.*` into `infra/environments/`), the broken symlinks and host secret paths are copied into the build stage.
- **Recommendation**: Replace root-only rules with recursive patterns: `**/.env`, `**/.env.*`, `!**/.env.example`, `**/*.tfstate`, `**/*.tfstate.*`, `**/.terraform`, `infra/environments/backend.hcl`, `**/*.dump`, `**/*.dump.gz`, `**/*.dump.age`, `**/*.sql.gz`, `**/id_ecdsa`, `**/id_dsa`, `**/*.p12`, `**/*.pfx`, `**/*.jks`, and `**/*.log`. Also exclude non-build directories (`docs`, `tests`, `web/tests`, `scripts`) and prefer explicit `COPY` lists in `Dockerfile.api` instead of `COPY . .`.

### 2. [HIGH] Production Compose `backup` service stores unencrypted, unpruned plaintext database dumps indefinitely

- [x] **Status**: fixed (`infra/environments/docker-compose.prod.yml` forwards `BACKUP_AGE_RECIPIENT` and `BACKUP_RETENTION_DAYS` to `backup.sh`)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/docker-compose.prod.yml` (lines `51-64`)
- **Category**: `Data Protection & Backup Reliability`
- **Evidence**: `infra/environments/docker-compose.prod.yml` lines 51-64 define the `backup` service running `scripts/backup.sh` inside `postgres:18`, writing to `${KREDIT_BACKUP_DIR:-/opt/kredit/backups}` without loading `.env.backup` or setting `BACKUP_AGE_RECIPIENT`. `scripts/backup.sh` lines 18-36 run plain `pg_dump --format=custom --no-owner --file="$output"` (no encryption, no compression, no retention pruning). `scripts/deploy-production.sh` line 153 invokes this service before every migration cutover.
- **Impact**: Every deployment leaves another full, unencrypted PostgreSQL dump containing customer PII, financial ledgers, and operational records permanently on the database host's disk. Host or backup-volume compromise immediately exposes plaintext data, and unbounded accumulation will eventually exhaust disk space on the PostgreSQL host and cause a database outage.
- **Recommendation**: Encrypt pre-migration backups with the same `BACKUP_AGE_RECIPIENT` public key used by `cmd/backup-r2` (or run `cmd/backup-r2` directly before migration), and enforce an explicit retention/pruning policy with disk-space preflight checks on `/opt/kredit/backups`. Keep unencrypted dumps off persistent disk.

### 3. [HIGH] Production `role-init` exposes all DB login passwords in process argv and executes `development-logins.sql`

- [x] **Status**: fixed (`infra/environments/docker-compose.prod.yml` passes `role-init` DB passwords via `psql` stdin heredoc instead of command-line argv)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/docker-compose.prod.yml` (lines `66-88`)
- **Category**: `Security & Secret Hygiene`
- **Evidence**: `infra/environments/docker-compose.prod.yml` lines 66-88 run `infra/postgres/development-logins.sql` with `-v demote_owner=false` and pass all three database credentials directly on the `psql` command line: `-v app_login_password="$${KREDIT_APP_DB_PASSWORD...}" -v worker_login_password="$${KREDIT_WORKER_DB_PASSWORD...}" -v backup_login_password="$${KREDIT_BACKUP_DB_PASSWORD...}"`. `infra/postgres/development-logins.sql` lines 1-2 explicitly describe the file as "Development-only login wrappers" and lines 46-47 grant `kredit_app` and `kredit_worker` membership to `kredit`.
- **Impact**: All three production runtime/backup database passwords appear in plaintext in the `psql` process argument list (`/proc/<pid>/cmdline`) while `role-init` executes, and production relies on a script labeled development-only that mixes owner membership setup with runtime login creation.
- **Recommendation**: Replace argv `-v *_password=...` arguments with a dedicated production SQL bootstrap script reading credentials from stdin (e.g., via psql `\\getenv` in PostgreSQL 18 or piped `ALTER ROLE` statements without echoing to argv), and separate production login provisioning from `development-logins.sql`.

### 4. [HIGH] Production Compose stack lacks container hardening (`cap_drop`, `no-new-privileges`, `read_only`) and resource limits

- [x] **Status**: partially fixed (`api` and `worker` now set `no-new-privileges:true`, `cap_drop: [ALL]`, `read_only: true`, and `tmpfs: [/tmp]`; resource limits & `postgres`/`caddy` hardening remaining)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/docker-compose.prod.yml` (lines `9-185`)
- **Category**: `Container Hardening & Reliability`
- **Evidence**: In `infra/environments/docker-compose.prod.yml` lines 9-185, none of the services (`postgres`, `migrate`, `backup`, `role-init`, `api`, `worker`, `caddy`) declare `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, `read_only: true`, or memory/CPU limits (`mem_limit`/`cpus` or `deploy.resources.limits`). By contrast, `infra/environments/main.tf` applies `allow_privilege_escalation = false`, `read_only_root_filesystem = true`, `capabilities.drop = ["ALL"]`, and explicit CPU/memory limits to all three workloads.
- **Impact**: The VPS Compose deployment (which is the active production target) runs all containers with default Docker Linux capabilities, mutable root filesystems, and unbounded CPU/memory. A memory spike in `api`, `worker`, or `caddy` can trigger OOM kills of PostgreSQL on the same host, and any container compromise retains a broader kernel/filesystem privilege surface than necessary.
- **Recommendation**: Add `security_opt: ["no-new-privileges:true"]`, `cap_drop: ["ALL"]`, `read_only: true` (with explicit `tmpfs` mounts where required by PostgreSQL/Caddy), and `mem_limit`/`cpus` (plus `pids_limit`) to every service in `docker-compose.prod.yml`. Re-add only the minimum required capabilities for `postgres` and `caddy` (e.g., `NET_BIND_SERVICE` if Caddy binds 80/443 without unprivileged ports).

### 5. [HIGH] Kubernetes `web` omits `ADDRESS_HEADER` and Ingress omits `proxy-body-size`, collapsing rate limits and breaking uploads

- [x] **Status**: partially fixed (`infra/environments/main.tf` now sets `nginx.ingress.kubernetes.io/proxy-body-size = "6m"` on `kubernetes_ingress_v1.web`; `ADDRESS_HEADER` remaining)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/main.tf` (lines `201-285,314-345`)
- **Category**: `Kubernetes Security & Availability`
- **Evidence**: In `infra/environments/main.tf`, `kubernetes_deployment_v1.web` (lines 201-285) sets `ORIGIN`, `APP_ENV`, `FRONTEND_PROXY_SIGNING_KEY`, and `API_INTERNAL_URL`, but never sets `ADDRESS_HEADER` (or `XFF_DEPTH`). `web/src/hooks.server.ts` lines 13-16 explicitly warns at startup that without `ADDRESS_HEADER` all visitors behind a reverse proxy share one rate limit. In addition, `kubernetes_ingress_v1.web` (lines 314-345) sets no `nginx.ingress.kubernetes.io/proxy-body-size` annotation, even though `infra/containers/Dockerfile.web` line 25 sets `BODY_SIZE_LIMIT=5M` and `web/src/hooks.server.ts` line 91 permits 4 MiB base64 document uploads.
- **Impact**: In the Kubernetes deployment, every browser visitor and webhook caller appears to `web` as the `ingress-nginx` pod IP, which `web` signs into `X-Kredit-Client-IP`. All users collapse onto a single sign-in, OTP, and recovery rate-limit bucket (allowing trivial lockout DoS across all tenants). Meanwhile, NGINX Ingress's default 1 MiB body limit rejects 2 MB base64-encoded document uploads (~2.7 MB) with HTTP 413 before they reach the application.
- **Recommendation**: Configure `ADDRESS_HEADER` (e.g., `X-Forwarded-For` with an accurate `XFF_DEPTH` matching trusted hops, or a header overwritten strictly by the ingress controller) on `kubernetes_deployment_v1.web` and ensure `ingress-nginx` overwrites client-supplied forwarding headers. Add `annotations = { "nginx.ingress.kubernetes.io/proxy-body-size" = "5m" }` (or the equivalent for the target ingress controller) to `kubernetes_ingress_v1.web`.

### 6. [HIGH] Kubernetes NetworkPolicy blocks metrics scraping and leaves all pod egress unrestricted

- [ ] **Status**: pending (network policies written in `infra/environments/main.tf`, but Terraform is not installed here, so they have not been validated or planned)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/main.tf` (lines `383-439`)
- **Category**: `Kubernetes Network Isolation`
- **Evidence**: `infra/environments/main.tf` lines 383-439 define `default-deny-ingress`, `api-from-web` (allowing only pods labeled `component = "web"` to reach `api:8080`), and `web-from-ingress`. There is no NetworkPolicy allowing a monitoring/Prometheus namespace to scrape `api:8080/api/v1/ops/metrics/prometheus` or `worker:8081/readyz`, and no `Egress` policy exists on any pod (`policy_types` is `["Ingress"]` everywhere).
- **Impact**: An in-cluster Prometheus scraper is blocked from scraping `api` metrics, leaving `KreditAPIUnavailable` and `KreditFinancialTelemetryMissing` permanently firing and blinding financial alerting. Simultaneously, unrestricted pod egress allows any compromised `web`, `api`, or `worker` pod to reach cloud instance metadata endpoints (`169.254.169.254`), internal cluster services, or arbitrary external destinations for SSRF/exfiltration.
- **Recommendation**: Add a parameterized `monitoring_namespace` ingress NetworkPolicy permitting Prometheus to reach `api:8080` (and `worker:8081` if scraped), and add explicit `Egress` NetworkPolicies: `web` only to DNS and `api:8080`; `api`/`worker` only to DNS, PostgreSQL, configured HTTPS object storage/OTLP/provider endpoints, blocking link-local metadata (`169.254.169.254/32`) and private RFC1918 ranges other than PostgreSQL/internal services.

### 7. [HIGH] Broken Prometheus rule unit test: `kredit_backup_last_success_timestamp_seconds` missing from healthy-telemetry fixture

- [x] **Status**: fixed (`infra/monitoring/phase5-rules.test.yaml` adds `kredit_backup_last_success_timestamp_seconds` to the healthy telemetry fixture)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/monitoring/phase5-rules.test.yaml` (lines `99-126`)
- **Category**: `Monitoring & CI Correctness`
- **Evidence**: `infra/monitoring/prometheus-rules.yaml` line 24 includes `or absent(kredit_backup_last_success_timestamp_seconds)` in `KreditFinancialTelemetryMissing` (with `for: 5m`). In `infra/monitoring/phase5-rules.test.yaml` lines 99-126, the test `healthy complete financial telemetry` supplies only 19 series and omits `kredit_backup_last_success_timestamp_seconds`, yet line 122 asserts `{eval_time: 11m, alertname: KreditFinancialTelemetryMissing, exp_alerts: []}`. Because the metric is absent for the full 0m-11m window (> 5m hold), `KreditFinancialTelemetryMissing` fires at 11m. This regression was introduced in commit `18f799d` and was not fixed in `18f799d`..`dfc97d6`.
- **Impact**: `promtool test rules phase5-rules.test.yaml` fails on the committed repository state, breaking the `monitoring-rules` job in `.github/workflows/phase5-production-assurance.yml` whenever it runs and undermining trust in alert-rule verification.
- **Recommendation**: Add `{series: kredit_backup_last_success_timestamp_seconds, values: '0+0x12'}` (or a non-zero recent timestamp series) to `input_series` in `healthy complete financial telemetry` in `infra/monitoring/phase5-rules.test.yaml`, and also assert `exp_alerts: []` for `KreditBackupOverdue` with a fresh timestamp (plus run `promtool test rules` in `ci.yml` when `promtool` or Docker is available).

### 8. [HIGH] Deployment backups are stored unencrypted on the VPS, lack retention cleanup, and expose DB credentials in `pg_dump` argv

- [x] **Status**: fixed (`scripts/backup.sh` adds optional `BACKUP_AGE_RECIPIENT` age encryption with plaintext deletion and `BACKUP_RETENTION_DAYS` pruning)
- **Shard**: `24_scripts_all`
- **File**: `scripts/backup.sh` (lines `1-36`)
- **Category**: `Security & Data Protection / Backup Encryption`
- **Evidence**: scripts/backup.sh:20 executes `pg_dump "${dump_args[@]}" "$backup_database_url"` and writes a plaintext custom-format `backup.dump` to `$backup_dir/kredit-$timestamp-XXXXXX/backup.dump` (used on production deploys via `infra/environments/docker-compose.prod.yml:51-62` with `KREDIT_BACKUP_DIR=/opt/kredit/backups` from `scripts/deploy-production.sh:84`). No `age` encryption is applied (unlike `cmd/backup-r2/main.go`), no retention/pruning exists, no row is recorded in `app.backup_runs`, and the database URI containing credentials is passed directly on the `pg_dump` command line. Note: `docs/runbooks/backup-restore.md:18` documents that deploy backups are unencrypted, but the risk remains active.
- **Impact**: VPS disk compromise, snapshot leakage, or host backup exposure discloses the full production database in plaintext (financial ledger, customer PII, verification metadata, encrypted credential blobs). Local processes can read backup database credentials from `/proc/<pid>/cmdline` while `pg_dump` runs. Unbounded deploy backups can exhaust VPS disk space.
- **Recommendation**: Stream `pg_dump` through `gzip` and `age --recipient "$BACKUP_AGE_RECIPIENT"` (matching `cmd/backup-r2/main.go`), pass connection parameters via `PGHOST`/`PGPORT`/`PGUSER`/`PGPASSWORD`/`PGDATABASE`/`PGSSLMODE`/`PGSSLROOTCERT` environment variables instead of a CLI URI, and prune old local deploy archives once verified.

### 9. [HIGH] Runtime grant gate silently omits column-level grants, `SECURITY DEFINER` function `EXECUTE` grants, sequence/schema grants, `PUBLIC`, and `kredit_backup`

- [x] **Status**: fixed (`scripts/db-grant-snapshot.sql` covers column, function, sequence, schema, default and PUBLIC grants and all roles; both scripts use it)
- **Shard**: `24_scripts_all`
- **File**: `scripts/db-grant-check.sh; scripts/db-grant-inventory.sh` (lines `db-grant-check.sh:33-41; db-grant-inventory.sh:10-16`)
- **Category**: `Tenant Isolation & RLS / Privilege Auditing`
- **Evidence**: Both `scripts/db-grant-check.sh:33-41` and `scripts/db-grant-inventory.sh:11-16` query only `information_schema.role_table_grants WHERE grantee IN ('kredit_app','kredit_worker') AND table_schema IN ('app','ledger','jobs')`. Verified concrete omissions in this repo: `infra/postgres/roles.sql:271` grants `UPDATE(approved_at) ON app.fee_authorizations TO kredit_worker`, yet `docs/compliance/runtime-grant-inventory.txt:205` lists only `select`; `infra/postgres/roles.sql:354` grants `UPDATE(status,approved_by,approved_at,obligation_id) ON app.order_credit_notes TO kredit_app`, yet `docs/compliance/runtime-grant-inventory.txt:103` lists only `insert,select`. Neither script inspects `role_column_grants`, `pg_proc.proacl` (including `SECURITY DEFINER` `EXECUTE` grants to runtime roles or `PUBLIC`), sequence grants, `public.goose_db_version`, `kredit_backup`, login wrappers, or `pg_default_acl`. Additionally, `scripts/db-grant-inventory.sh:10` runs `sed -n '1,/^# Regenerate/p' "$out"`, which duplicates the entire previous file into the new output if the sentinel comment is missing.
- **Impact**: Migrations can silently introduce column-level write privileges on sensitive financial records or grant `EXECUTE` on `SECURITY DEFINER` functions to runtime roles or `PUBLIC` without failing the grant-review gate.
- **Recommendation**: Extend both scripts to inventory and diff column-level grants (`role_column_grants`), routine `EXECUTE` grants (`pg_proc.proacl`, annotated with `SECURITY DEFINER` and `PUBLIC`), sequence grants, schema grants (including `public`), `kredit_backup`, login wrappers, and `pg_default_acl`. In `db-grant-inventory.sh`, fail explicitly if `# Regenerate` is not found.

### 10. [HIGH] Deployment gate accepts skipped/neutral/unrelated check runs and allows single-operator bypass of all release gates with raw override logging

- [x] **Status**: fixed (`scripts/deploy-production.sh` requires the named checks to succeed and a structured, logged override. One operator can still override: a second approver needs GitHub environment protection)
- **Shard**: `24_scripts_all`
- **File**: `scripts/deploy-production.sh` (lines `24-46, 116-118`)
- **Category**: `Infra / CI / Deployment Gate Security`
- **Evidence**: `scripts/deploy-production.sh:39-44` queries `gh api --paginate "repos/{owner}/{repo}/commits/$revision/check-runs"` and checks only `if [[ -z "$checks" ]] || grep -qvE '^(success|neutral|skipped)$' <<<"$checks"`. It never verifies that required workflows (e.g., CI `verify`) exist and concluded `success`, nor checks commit statuses. Lines 24-30 allow `DEPLOY_OVERRIDE_REASON` (any single-line string of >=20 chars, even repeated characters) to bypass `origin/main`, GitHub checks, and `scripts/phase5-evidence-gate.sh` (all 14 approvals). Line 116 writes `override` verbatim to `/opt/kredit/deploy-overrides.log` without rejecting tabs, carriage returns, or ANSI/control characters.
- **Impact**: A commit whose checks were only `skipped`/`neutral` or contains only an unrelated passing check passes the deploy gate. Any single operator can bypass all CI, branch, pentest, legal, and DPIA gates with an arbitrary 20-char string and forge/corrupt tab-delimited override log entries without external alerting or dual control.
- **Recommendation**: Require explicitly named CI check runs (e.g., `verify`) with `conclusion == "success"` and reject commits with zero `success` checks; validate `DEPLOY_OVERRIDE_REASON` rejects `[[:cntrl:]]` and tabs, require a structured incident reference plus out-of-band immutable logging/alerting and secondary approval (e.g., GitHub Environment protection rules).

### 11. [HIGH] Deploy cutover failure recovery leaves `kredit.service` deleted, swallows backup-schedule failure, omits rollback config state, and leaks remote upload artifacts

- [x] **Status**: fixed (`scripts/deploy-production.sh` restores the service unit and release config, fails if the backup schedule fails, and removes its uploads)
- **Shard**: `24_scripts_all`
- **File**: `scripts/deploy-production.sh` (lines `59-74, 98-112, 131-147, 171, 187-196`)
- **Category**: `Infra / Reliability / Recovery Safety`
- **Evidence**: `scripts/deploy-production.sh:144-146` moves `/etc/systemd/system/kredit.service` to `/opt/kredit/kredit.service.unit` and runs `systemctl mask kredit.service` (creating a `/dev/null` symlink). If cutover fails, `on_exit` (`line 135`) instructs operators: `To recover by hand, run: systemctl unmask kredit.service` — running only `unmask` removes the symlink and leaves no unit file in `/etc/systemd/system/kredit.service`. Lines 187-193 keep `cutover=1` through `systemctl unmask`, `mv`, `daemon-reload`, and `systemctl enable`, so a unit-enable error stops already-healthy migrated `api` and `worker` containers. Lines 195-196 run `install-backup-schedule.sh || printf 'WARNING...'`, exiting 0 even when off-host backups are inactive. Lines 98-112 omit prior `docker-compose.release.yml`, `env.release`, and `release.conf` from `rollback_dir`. Line 171 uses `ps -q caddy` (without `-a`), skipping stopped Caddy containers. Lines 59-74 leak `$upload` and `source.tar.gz` remotely if `scp` or validation fails before `rmdir "$upload"`.
- **Impact**: Operators following printed recovery instructions lose the systemd service unit silently. A late `systemctl enable` failure shuts down a healthy live release. Production can deploy cleanly (exit 0) with off-host backups disabled. Rollback lacks prior release compose/env artifacts, and failed uploads leave stale source tarballs on the VPS.
- **Recommendation**: Update `on_exit` recovery instructions to include restoring `/opt/kredit/kredit.service.unit` and running `systemctl daemon-reload && systemctl enable kredit.service`; move `cutover=0` before `systemctl enable` or avoid stopping healthy containers on unit-enable failures; fail non-zero (or require an explicit waiver) if `install-backup-schedule.sh` fails; snapshot prior `docker-compose.release.yml`, `env.release`, and `release.conf`; use `ps -aq caddy`; add remote cleanup trap for `$upload`.

### 12. [MEDIUM] 12 of 17 `actions/checkout` steps leave `GITHUB_TOKEN` persisted in `.git/config`

- [x] **Status**: fixed (Every checkout step in `.github/workflows` sets `persist-credentials: false`)
- **Shard**: `23_infra_ci_root_config`
- **File**: `.github/workflows/ci.yml` (lines `35-36`)
- **Category**: `CI/CD Security`
- **Evidence**: 12 of 17 `actions/checkout` steps omit `persist-credentials: false`: `.github/workflows/ci.yml:35`, `phase2-tenant-isolation.yml:50`, `phase3-financial-proof.yml:53,108`, `phase4-provider-verification.yml:40,58,95`, `phase5-production-assurance.yml:31,49,88`, `phase6-context-audit.yml:21`, and `product-audit.yml:18`. Only the five `audit-*.yml` workflows set `persist-credentials: false`.
- **Impact**: The runner leaves the workflow's `GITHUB_TOKEN` persisted inside `.git/config` throughout subsequent steps including `pnpm install`, `npm install`, `playwright install`, `go install`, `docker build`, and test execution, increasing the blast radius if any dependency script or test step is compromised.
- **Recommendation**: Add `with: { persist-credentials: false }` to all 12 remaining `actions/checkout` steps across `ci.yml`, `phase2-tenant-isolation.yml`, `phase3-financial-proof.yml`, `phase4-provider-verification.yml`, `phase5-production-assurance.yml`, `phase6-context-audit.yml`, and `product-audit.yml`.

### 13. [MEDIUM] CI path filters and triggers skip encrypted backup recovery, `main` pushes, and grant checks

- [x] **Status**: fixed (Workflow triggers and path filters now cover the encrypted recovery drill, pushes to main and the grant check)
- **Shard**: `23_infra_ci_root_config`
- **File**: `.github/workflows/phase5-production-assurance.yml` (lines `3-18,117-143`)
- **Category**: `CI/CD Coverage Gaps`
- **Evidence**: (a) `.github/workflows/audit-behaviour.yml`, `audit-infrastructure.yml`, `audit-remediation.yml`, and `audit-security.yml` trigger only on `pull_request` (no `push: branches: [main]` or `workflow_dispatch`); (b) `phase5-production-assurance.yml` path filters (lines 6-17) omit `cmd/backup-r2/**`, `infra/systemd/**`, `infra/environments/**`, `go.mod`, and `go.sum`, and lines 117-143 exercise only unencrypted `scripts/backup.sh` — never `cmd/backup-r2` encryption or `restore-drill.sh`'s `.gz.age` decryption path; (c) `phase3-financial-proof.yml` path filters (lines 6-15) omit `db/migrations/**`, `infra/postgres/**`, `internal/db/**`, `internal/credit/**`, `internal/orders/**`, `internal/settlement/**`, and `internal/billing/**`; (d) `audit-behaviour.yml` omits `scripts/db-grant-check.sh` (only called in `ci.yml` via `scripts/ci.sh:51`).
- **Impact**: Direct pushes to `main` bypass Terraform validation and `trivy-fixture-test.sh`. Changes to encrypted backup code (`cmd/backup-r2`), systemd units, or Compose configs do not trigger Phase 5 assurance, and the production `.dump.gz.age` encrypt/decrypt restore path has zero end-to-end CI verification (meaning broken encryption or restore regressions can reach production undetected).
- **Recommendation**: Add `push: branches: [main]` and `workflow_dispatch` to the four `audit-*.yml` workflows; expand `phase5-production-assurance.yml` and `phase3-financial-proof.yml` path filters to cover all backup, migration, infra, and financial packages; add a synthetic age-keypair round-trip test covering `cmd/backup-r2` capture and `scripts/restore-drill.sh` `.gz.age` restoration in `phase5-production-assurance.yml`; and add `scripts/db-grant-check.sh` to `audit-behaviour.yml`.

### 14. [MEDIUM] `task test` runs `test:unit` and `test:integration` in parallel, racing on the shared database

- [x] **Status**: fixed (`Taskfile.yml` runs unit and integration tests one after the other)
- **Shard**: `23_infra_ci_root_config`
- **File**: `Taskfile.yml` (lines `26-27`)
- **Category**: `Test Reliability & Concurrency`
- **Evidence**: `Taskfile.yml` lines 26-27 define `test: { deps: ['test:unit', 'test:integration', 'web:test'] }`. In Task v3, `deps` execute concurrently. Several PostgreSQL tests such as `internal/orders/audit_erp_postgres_test.go`, `internal/orders/audit_postgres_test.go`, and `internal/orders/audit_split_reversal_postgres_test.go` have no `//go:build integration` build tag, so `go test ./...` (`test:unit`) executes them against `DATABASE_URL` when set while `test:integration` simultaneously runs `cmd/seed` twice and `go test -p 1 -tags=integration ./...`.
- **Impact**: Running `task test` with `DATABASE_URL` configured causes concurrent mutations, fixture truncation/re-seeding races, and spurious failures between `test:unit` and `test:integration`.
- **Recommendation**: Change `test` in `Taskfile.yml` to run Go test stages sequentially using `cmds` (e.g., `task: test:unit`, then `task: test:integration`, then `task: web:test`), and gate PostgreSQL-dependent `TestAudit*` tests or run `go test -p 1` when a database URL is active.

### 15. [MEDIUM] Inconsistent and unbounded kobo money schemas risk JS precision loss and type drift

- [x] **Status**: fixed (`api/openapi.yaml` uses one bounded kobo definition that JavaScript can represent exactly)
- **Shard**: `22_api_openapi`
- **File**: `api/openapi.yaml` (lines `1009-1015, 3594-3602, 4640-4970, 5230-5480`)
- **Category**: `Financial & Money Schema Precision`
- **Evidence**: Only createOrderLineItems, createOrderCreditNote, and BusinessPolicyValues bound integer kobo fields to JS safe integers (maximum: 9007199254740991 or 9000000000000000). Most other *_kobo fields (e.g., CreditRequestInput.principal_kobo, PaymentInput.amount_kobo, TradeLineInput.approved_limit_kobo, ConsumerPurchase.*_kobo, DSAOverview.wallet.*_kobo, AdminChangeProposal.values.amount_kobo, FeeBankCommand.amount_kobo, SellerBankReceipt.amount_kobo) are unconstrained integer/int64 (or plain integer without format: int64). Meanwhile, CustomerBalance.outstanding_kobo and overdue_kobo (lines 4910-4920) use oneOf [string, int64], and listSupplierFeeInvoices (line 1009) and financialReviews (line 3594) describe monetary values in prose without any response schema.
- **Impact**: TypeScript clients generated via openapi-typescript map int64 to IEEE-754 number, risking silent precision loss above 2^53-1 (~90 trillion kobo) or type mismatches where the backend emits decimal kobo strings.
- **Recommendation**: Standardize money representation across api/openapi.yaml using a shared KoboAmount component schema (either integer int64 with maximum: 9007199254740991 where JS numbers are expected, or decimal kobo string ^[0-9]+$ for arbitrary-precision aggregates) and add explicit response schemas to listSupplierFeeInvoices and financialReviews.

### 16. [MEDIUM] 228 of 297 2xx responses lack schemas and 127 operations omit 4xx Problem responses

- [ ] **Status**: open (Every operation in `api/openapi.yaml` now declares its error responses; about 228 success responses still have no schema. Clients do not generate types from the contract (ADR 0005))
- **Shard**: `22_api_openapi`
- **File**: `api/openapi.yaml` (lines `24-48, 200-210, 462-470, 1730-1920`)
- **Category**: `Untyped Responses & Missing Error Contracts`
- **Evidence**: Across 297 2xx responses (excluding 204) in api/openapi.yaml, 228 omit content/schema entirely, and several others use untyped type: object / additionalProperties: true (e.g., getOrderDeliveries, dispatchOrderShipment, reconcileERPRecords, adminCapabilities, getPlatformSettings, listAdminChanges). Additionally, 127 operations lack 4xx responses, and components.schemas.Problem (application/problem+json) is only referenced on 5 operations despite writeProblem being the universal Go error format.
- **Impact**: Generated TypeScript types (web/src/lib/api/generated/schema.ts) collapse to unknown/never for ~77% of endpoints, undermining contract-first type safety and requiring manual response shape validation in SvelteKit.
- **Recommendation**: Define typed component schemas for all 2xx responses and a reusable ProblemResponse (application/problem+json) for 4xx/5xx responses across operations.

### 17. [MEDIUM] Undocumented /api/v1/health and root /webhooks/mono routes, plus untyped UUID path parameters

- [x] **Status**: fixed (`api/openapi.yaml` documents the health and Mono webhook routes and types identifier parameters)
- **Shard**: `22_api_openapi`
- **File**: `api/openapi.yaml` (lines `6-7, 2505-2520, 3262-3276, 4580-4628`)
- **Category**: `Route & Path Parameter Drift`
- **Evidence**: internal/web/server.go:420 registers GET /api/v1/health (s.mux.HandleFunc(prefix+"/health", s.health)), which is absent from api/openapi.yaml (masked because scripts/api-operation-inventory.mjs:70 only hardcodes /healthz, /readyz, /meta). Also server.go:567 registers POST /webhooks/mono at root outside /api/v1, while api/openapi.yaml:6-7 only declares servers: [{url: /api/v1}]. Reusable path parameters in components.parameters (OrganizationID, UserID, RequestID, PaymentID, LineID, DrawdownID, AttemptID, DisputeID at lines 4580-4628) omit format: uuid even though inline path parameters (lines 12-23, 61-72) specify format: uuid.
- **Impact**: Undocumented /api/v1/health and root /webhooks/mono endpoints create contract drift, and loose string path parameters weaken client/linter validation.
- **Recommendation**: Document GET /health (or deprecate/remove it in server.go if /healthz is canonical), document the root /webhooks/mono server override or path, and add format: uuid to UUID parameters in components.parameters.

### 18. [MEDIUM] Mutable image tags (`postgres:18`, `caddy:2.9-alpine`, `*:latest`) bypass supply-chain pin checks

- [x] **Status**: fixed (Service images are pinned by digest in Compose, workflows and Dockerfiles; two development-only MinIO images stay in the recorded baseline)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/docker-compose.prod.yml` (lines `11,52,67,160`)
- **Category**: `Supply Chain Pinning`
- **Evidence**: `scripts/supply-chain-pin-check.sh` inspects only `.github/workflows/*.yml` `uses:` and `infra/containers/Dockerfile.*` `FROM` lines. It misses unpinned images in `docker-compose.yml` (`postgres:18`, `minio/minio:latest`, `minio/mc:latest`, `axllent/mailpit:latest`), `infra/environments/docker-compose.prod.yml` (`postgres:18`, `caddy:2.9-alpine`), `phase5-production-assurance.yml:54,57` (`prom/prometheus:v3.14.0`) and `:97` (`postgres:18`), and 9 `services.postgres.image: postgres:18` entries across CI workflows. Additionally, `actions/setup-node@v4`, `pnpm/action-setup@v4`, `golang:1.26.10-alpine`, `node:24.20.0-alpine`, and `gcr.io/distroless/static-debian12:nonroot` remain tag-pinned (tracked in `docs/compliance/supply-chain-unpinned-baseline.txt`), and `ci.yml:44` runs `npm install --global @redocly/cli@2.51.2` without `--ignore-scripts` or a lockfile/integrity check.
- **Impact**: Mutable `:latest` and major/minor tags silently pull altered upstream images into CI and production deployments without a repository change or review, bypassing the repository's own supply-chain pinning ratchet. Unchecked global `npm install` runs transitive install scripts with full runner access.
- **Recommendation**: Pin all production, CI, and Dockerfile images by `@sha256:` digest (especially `postgres:18` and `caddy:2.9-alpine` in `docker-compose.prod.yml`, plus `prom/prometheus:v3.14.0` in `phase5-production-assurance.yml`), SHA-pin `actions/setup-node` and `pnpm/action-setup`, extend `scripts/supply-chain-pin-check.sh` to cover Compose files and workflow `services.*.image` / `docker run` references, and pass `--ignore-scripts` (or use a locked dev dependency) for `@redocly/cli`.

### 19. [MEDIUM] Kubernetes HPA fights `terraform apply` and `web`/`worker` lack PDBs, graceful drain, and anti-affinity

- [x] **Status**: fixed (`infra/environments/main.tf` ignores autoscaled replica counts and adds disruption budgets, spreading and graceful rollout; Terraform is not installed here, so it is not validated)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/main.tf` (lines `44-123,201-285,346-382`)
- **Category**: `Kubernetes Reliability & Availability`
- **Evidence**: `infra/environments/main.tf` sets `replicas = var.api_replicas` on `kubernetes_deployment_v1.api` (line 51) alongside `kubernetes_horizontal_pod_autoscaler_v2.api` (lines 346-370) without `lifecycle { ignore_changes = [spec[0].replicas] }`. It defines `PodDisruptionBudget` only for `api` (lines 371-382), omitting PDBs for `web` and `worker`. `kubernetes_deployment_v1.web` (lines 201-285) lacks `strategy.rolling_update.max_unavailable = 0` and `termination_grace_period_seconds`, `api` probes (lines 95-106) lack `startup_probe` or `initial_delay_seconds`, and no Deployment configures pod anti-affinity or `topology_spread_constraints`.
- **Impact**: Every `terraform apply` resets HPA-scaled API replicas back to `var.api_replicas`, causing sudden capacity drops under load. Node drains or rolling deploys can drop `web` availability below 100% or prematurely restart slow-starting `api` pods before DB migrations/readiness checks finish, and all replicas can co-locate on a single node.
- **Recommendation**: Add `lifecycle { ignore_changes = [spec[0].replicas] }` to `kubernetes_deployment_v1.api`, add `PodDisruptionBudget` resources for `web` (and `worker` when `worker_replicas > 1`), configure `max_unavailable = 0` and `termination_grace_period_seconds = 30` on `web`, add a `startup_probe` (or `initial_delay_seconds`) to `api`, and add `topology_spread_constraints` across zones/nodes.

### 20. [MEDIUM] `api` and `worker` share identical full-secret bundles in Kubernetes and Compose, violating least privilege

- [x] **Status**: fixed (The worker drops and no longer needs the session, proxy and metrics keys (`internal/config/bootstrap.go`, `docker-compose.prod.yml`); Terraform accepts a separate worker secret)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/main.tf` (lines `86-90,159-163`)
- **Category**: `Least Privilege & Secret Scoping`
- **Evidence**: In `infra/environments/main.tf`, both `kubernetes_deployment_v1.api` (lines 86-90) and `kubernetes_deployment_v1.worker` (lines 159-163) inject the entire `var.runtime_secret_name` via `env_from`, unlike `web` which uses a single `secret_key_ref` for `FRONTEND_PROXY_SIGNING_KEY` (lines 240-247). Similarly, `infra/environments/docker-compose.prod.yml` lines 103-105 and 138-140 mount the identical `.env.runtime` into both `api` and `worker`.
- **Impact**: The background `worker` process unnecessarily holds web-tier secrets such as `SESSION_SIGNING_KEY`, `FRONTEND_PROXY_SIGNING_KEY`, and `METRICS_SCRAPE_TOKEN`, expanding the blast radius if a worker job or dependency is compromised (for example, allowing forged user sessions or forged proxy client-IP signatures).
- **Recommendation**: Split runtime secrets into role-scoped secrets/env files (e.g., `api` gets `SESSION_SIGNING_KEY`, `FRONTEND_PROXY_SIGNING_KEY`, `METRICS_SCRAPE_TOKEN`; `worker` omits them and receives only DB, storage, encryption, and notification/provider credentials it actually uses).

### 21. [MEDIUM] Terraform variables lack validation for image digests, HTTPS endpoints, replica floors, and pull policy

- [x] **Status**: fixed (`infra/environments/variables.tf` validates image digests, addresses, replica counts and pull policy; not validated with Terraform)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/variables.tf` (lines `19-69`)
- **Category**: `Infrastructure Validation & Supply Chain`
- **Evidence**: `infra/environments/variables.tf` lines 1-69 validate only `environment` (`staging`/`production`). `api_image`, `worker_image`, and `web_image` (lines 19-27) accept mutable tags; `public_base_url` (line 32) and `otel_endpoint` (line 67) accept `http://` URLs; `api_replicas` and `web_replicas` (lines 35-42) accept `0` or `1` (breaking `min_available = "50%"` zero-downtime assumptions); `image_pull_policy` (lines 28-31) accepts arbitrary strings.
- **Impact**: Misconfigured Terraform inputs can deploy mutable image tags, transmit `OBSERVABILITY_OTLP_TOKEN` and traces over plaintext HTTP, disable HA, or fail mid-apply at the Kubernetes API instead of during `terraform plan`.
- **Recommendation**: Add `validation` blocks requiring `@sha256:[a-f0-9]{64}` digests on `*_image`, `https://` prefixes on `public_base_url` and `otel_endpoint`, `>= 2` replicas in production for `api_replicas`/`web_replicas`, and `contains(["Always", "IfNotPresent", "Never"], var.image_pull_policy)`.

### 22. [MEDIUM] Alert rules suffer stale p95 latency alerts, missing env/job scoping, and no direct worker-down alert

- [x] **Status**: fixed (internal/observability/store.go drops old latency samples and reports worker heartbeat age, and infra/monitoring/prometheus-rules.yaml is scoped by job and environment with a worker-down alert (not validated with promtool))
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/monitoring/prometheus-rules.yaml` (lines `4-27`)
- **Category**: `Monitoring & Alerting Accuracy`
- **Evidence**: In `infra/monitoring/prometheus-rules.yaml`: (a) line 15 (`KreditHighRequestLatency`) queries `kredit_http_request_duration_milliseconds{quantile="0.95"} > 1000`, which reads `internal/observability/store.go` lines 62-66's fixed ring-like buffer of the last 1024-2048 requests rather than a time window; (b) line 10 (`KreditHighServerErrorRate`) and line 24 (`KreditFinancialTelemetryMissing`) omit `job`/`environment` label filters (comment on line 22 relies purely on operator separation); (c) line 5 (`KreditAPIUnavailable`) checks `up{job="kredit-api"}`, while no rule checks worker availability (`:8081/readyz`).
- **Impact**: During low traffic, a brief latency spike keeps p95 above 1s for hours until 1,024 new requests flush the buffer, causing prolonged false-positive pages. In any Prometheus scraping more than one environment, a healthy staging instance silences `absent(...)` for a broken production API and skews error-rate math. A crashed idle worker generates no direct downtime alert.
- **Recommendation**: Replace the sample-buffer summary with a time-windowed histogram (or reset/expire samples by timestamp), scope error-rate and `absent(...)` alerts by explicit environment/`job` matchers (or `on (env)` vector matching), and add a `KreditWorkerUnavailable` alert scraping `kredit-worker` `:8081/readyz` (and verifying recent heartbeats from `app.runtime_process_instances`).

### 23. [MEDIUM] `kredit-backup.service` lacks deploy-lock coordination, failure alerting, and systemd hardening

- [x] **Status**: fixed (The backup service is sandboxed, has a random delay and time limit, and reports failure through `infra/systemd/kredit-backup-failed.service`)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/systemd/kredit-backup.service` (lines `1-13`)
- **Category**: `Backup Operations & Concurrency`
- **Evidence**: `infra/systemd/kredit-backup.service` lines 1-13 run `/opt/kredit/bin/kredit-backup` as `root` with only `UMask=0077` and `TimeoutStartSec=45min`. There are no systemd sandboxing directives (`ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, `NoNewPrivileges=yes`, `ReadWritePaths=/opt/kredit/offsite-backups`, `CapabilityBoundingSet=`, `MemoryMax=`), no `OnFailure=` alerting hook, no `flock` coordination with `/opt/kredit/deploy.lock` used by `scripts/deploy-production.sh` line 66, and no explicit `BACKUP_POSTGRES_CONTAINER`/`BACKUP_POSTGRES_USER`/`BACKUP_POSTGRES_DB` configuration (relying on hardcoded defaults in `cmd/backup-r2/main.go` lines 59-61). `infra/systemd/kredit-backup.timer` line 5 has no `RandomizedDelaySec=`.
- **Impact**: If the backup binary or its Docker invocation fails, the only signal is `KreditBackupOverdue` firing 8 hours later (assuming Prometheus is up). If the 6-hour timer fires at `00/6:23:00 UTC` during a deployment cutover, `pg_dump` runs concurrently with forward-only migrations, risking failed or inconsistent snapshots. Unhardened root execution maximizes blast radius on binary compromise.
- **Recommendation**: Wrap `ExecStart` with `flock -n /opt/kredit/deploy.lock` (or retry/defer cleanly when a deploy is active), add `OnFailure=` pointing to a lightweight alert unit, pin `BACKUP_POSTGRES_CONTAINER`/`USER`/`DB` in `.env.backup`, and apply compatible systemd hardening (`NoNewPrivileges=yes`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, `ReadWritePaths=/opt/kredit/offsite-backups`, `RestrictRealtime=yes`, `MemoryMax=`).

### 24. [MEDIUM] Redocly reports 409 warnings including ambiguous /ops/team path and unused components

- [x] **Status**: fixed (Redocly reports no findings; two exceptions are listed in `.redocly.lint-ignore.yaml`)
- **Shard**: `22_api_openapi`
- **File**: `redocly.yaml` (lines `1-12`)
- **Category**: `Redocly Lint Hygiene (409 Warnings)`
- **Evidence**: Running redocly lint api/openapi.yaml --max-problems 1000 produces 409 warnings: operation-description (224), operation-4xx-response (127), operation-summary (52), no-unused-components (3: UserID, ProviderStatus, Membership), info-license (1), no-ambiguous-paths (1: /ops/team/{userID}/roles vs /ops/team/roles/{assignmentID}), and operation-2xx-response (1: deprecated POST /organizations/{organizationID}/credit-requests/{requestID}/schedule only has 409). redocly.yaml only sets operation-summary: warn and operation-description: warn while inheriting recommended defaults.
- **Impact**: High warning volume obscures genuine structural issues (such as the ambiguous /ops/team/ path and unused schemas) and prevents enforcing a clean lint gate in scripts/api-lint.sh.
- **Recommendation**: To reach 0 warnings: (1) add info.license to api/openapi.yaml; (2) remove or reference unused components UserID, ProviderStatus, Membership; (3) disambiguate /ops/team/{userID}/roles vs /ops/team/roles/{assignmentID} (e.g. /ops/team/users/{userID}/roles); (4) remove the deprecated 409-only schedule POST route or handle it via rule override; (5) add summaries, descriptions, and shared 4xx Problem responses to all operations; (6) tighten redocly.yaml rules to error once cleaned up.

### 25. [MEDIUM] API contract and coverage checkers ignore OpenAPI YAML sections, omit `/api/v1/health`, skip dynamic routes, and ignore HTTP method in `directPaths`

- [x] **Status**: fixed (The contract and coverage scripts read the whole contract, match the HTTP method, and count addresses chosen at run time)
- **Shard**: `24_scripts_all`
- **File**: `scripts/api-operation-inventory.mjs; scripts/frontend-api-coverage.mjs` (lines `api-operation-inventory.mjs:64-84, 158, 210, 223-231; frontend-api-coverage.mjs:485`)
- **Category**: `API Contract & Coverage Assurance`
- **Evidence**: `scripts/api-operation-inventory.mjs:70` hardcodes `/api/v1/healthz`, `/api/v1/readyz`, `/api/v1/meta`, omitting `/api/v1/health` (registered in `internal/web/server.go:420`). Lines 223-231 parse `api/openapi.yaml` via line regex without tracking top-level section boundaries (`paths:` vs `components:`/`webhooks:`), so `currentPath` persists past the end of `paths:` and can misattribute later 4-space HTTP-method keys. Line 66 matches only literal `HandleFunc("METHOD /path"`. Lines 73-84 (`hasDynamicRouteChoice`) silently exclude template paths using expressions other than `id`/`token`/`public_token`/`*ID`. In `scripts/frontend-api-coverage.mjs:485`, `if (directPaths.has(path)) return false;` ignores HTTP method entirely, so calling `GET` on a path marks `POST`/`DELETE` on that path as covered.
- **Impact**: API contract mismatches (missing `/api/v1/health`, misparsed OpenAPI methods, uncovered HTTP methods on shared paths, uninspected dynamic URLs) silently pass `pnpm run audit`.
- **Recommendation**: Parse `api/openapi.yaml` with a real YAML parser (or strictly stop at the next top-level key after `paths:`), include `GET /api/v1/health`, inventory/flag unresolved dynamic route expressions rather than dropping them, and match `${method} ${path}` instead of bare `path` in `frontend-api-coverage.mjs`.

### 26. [MEDIUM] Ten shell scripts expose PostgreSQL credentials via command-line URI arguments to `psql`/`pg_dump`/`pg_restore`

- [x] **Status**: fixed (`scripts/pg-url.sh` passes database passwords through the environment for every script)
- **Shard**: `24_scripts_all`
- **File**: `scripts/backup.sh (and 9 other DB scripts)` (lines `backup.sh:20; configure-development-database.sh:22-23; data-inventory-check.sh:13; data-inventory-generate.sh:15; db-check.sh:10; db-grant-check.sh:33; db-grant-inventory.sh:11; db-reset.sh:21,24; restore-drill.sh:17,38-40; rls-policy-shape-check.sh:55,76,103`)
- **Category**: `Security & Secret Exposure`
- **Evidence**: Ten shell scripts pass raw PostgreSQL URIs (embedding passwords) as CLI arguments to `psql`, `pg_dump`, or `pg_restore`: `scripts/backup.sh:20`, `scripts/configure-development-database.sh:22-23`, `scripts/data-inventory-check.sh:13`, `scripts/data-inventory-generate.sh:15`, `scripts/db-check.sh:10`, `scripts/db-grant-check.sh:33`, `scripts/db-grant-inventory.sh:11`, `scripts/db-reset.sh:21,24`, `scripts/restore-drill.sh:17,38-40`, and `scripts/rls-policy-shape-check.sh:55,76,103`. By contrast, `scripts/recovery_fingerprint.py:21-45` explicitly converts URIs into `PG*` environment variables to avoid exposing credentials in command arguments.
- **Impact**: Concurrent local users, process telemetry, or auditd logs can capture plaintext database credentials (including owner/admin and backup roles) from `/proc/<pid>/cmdline` or `ps`.
- **Recommendation**: Extract a shared helper (e.g., `scripts/pg-exec.sh` reusing `recovery_fingerprint.py:connection_environment`) that strips `PG*`, parses the URI into `PGHOST`/`PGPORT`/`PGUSER`/`PGPASSWORD`/`PGDATABASE`/`PGSSL*` env vars (or a `0600` `PGPASSFILE`), and invokes `psql`/`pg_dump`/`pg_restore` with no credentials on argv.

### 27. [MEDIUM] `bootstrap.sh` creates `.env` without `0600` mode and migrates/seeds before checking `APP_ENV`; `run-migrations.sh` loads `.env` even in production

- [x] **Status**: fixed (`scripts/bootstrap.sh` checks first and writes a private `.env`; `scripts/run-migrations.sh` ignores `.env` in staging and production)
- **Shard**: `24_scripts_all`
- **File**: `scripts/bootstrap.sh; scripts/run-migrations.sh` (lines `bootstrap.sh:7-13, 24-26; run-migrations.sh:14-17`)
- **Category**: `Security / Environment Handling`
- **Evidence**: `scripts/bootstrap.sh:8` runs `cp .env.example .env` without `umask 077` or `chmod 600 .env`. Lines 24-26 invoke `go run ./cmd/migrate` before `configure-development-database.sh` validates `APP_ENV=development|test`, and invoke `go run ./cmd/seed` without validating `APP_ENV` or loopback DB host. `scripts/run-migrations.sh:14-17` loads `$root_dir/.env` defaults unconditionally even if `APP_ENV=production`.
- **Impact**: Local `.env` secrets are created with default world-readable permissions (typically `0644`); accidental remote `DATABASE_URL` or stray `.env` values can trigger unintended migrations or demo seeding.
- **Recommendation**: Use `install -m 0600 .env.example .env` in `bootstrap.sh`, assert `APP_ENV=development|test` and a loopback DB host before `migrate`/`seed`, and skip loading `.env` in `run-migrations.sh` when `APP_ENV=production` (or require an explicit `--env-file`).

### 28. [MEDIUM] `ci.sh` runs `-race` on only 4 packages (no integration race checks) and omits offline script/evidence self-tests

- [x] **Status**: fixed (`scripts/ci.sh` runs the race detector on all packages and every offline script test)
- **Shard**: `24_scripts_all`
- **File**: `scripts/ci.sh` (lines `24-25, 47-51`)
- **Category**: `CI / Concurrency & Regression Coverage`
- **Evidence**: `scripts/ci.sh:25` runs `go test -race ./internal/collections ./internal/credit ./internal/payments ./internal/reports`, omitting `-race` on `internal/ledger`, `internal/web`, `internal/auth`, `internal/disputes`, `internal/tradelines`, `internal/outbox`, `internal/jobs`, `internal/mandates`, `internal/paymentclaims`, `internal/providers/*`, `internal/fees`, `internal/consumer`, and `internal/dsa` (contrast `Taskfile.yml`, which runs `go test -race ./...`), and omitting `-tags=integration`. Furthermore, `scripts/ci.sh` never invokes `scripts/database-safety-test.sh`, `scripts/security-exit-test.sh`, `scripts/trivy-fixture-test.sh`, `scripts/data-inventory-test.py`, `scripts/test_phase5_*.py`, or `scripts/test_provider_evidence.py` (and `.github/workflows/phase5-production-assurance.yml` only triggers on path-filtered PRs, not pushes to `main`).
- **Impact**: Data races in core auth, web, ledger, dispute, outbox, and payment-claim code — and regressions in DB safety guards or evidence verifiers — can merge to `main` undetected.
- **Recommendation**: Run `go test -race ./...` in `ci.sh` (plus `-race -tags=integration` on concurrent DB packages), and invoke the fast offline script test suite (`database-safety-test.sh`, `security-exit-test.sh`, `data-inventory-test.py`, `test_phase5_*.py`, `test_provider_evidence.py`) on every CI run.

### 29. [MEDIUM] Destructive DB, password-reset, and integration-test scripts lack DB-host isolation guards (`db-reset.sh` also omits `-X`, `test-integration.sh` allows owner `APP_DATABASE_URL`)

- [x] **Status**: fixed (Destructive scripts refuse any database that is not local or explicitly named; integration tests refuse an owner login)
- **Shard**: `24_scripts_all`
- **File**: `scripts/configure-development-database.sh; scripts/db-reset.sh; scripts/db-rollback.sh; scripts/test-integration.sh` (lines `configure-development-database.sh:9-27; db-reset.sh:14-24; db-rollback.sh:14-21; test-integration.sh:7-39`)
- **Category**: `Security & Destructive Operation Safety`
- **Evidence**: `scripts/configure-development-database.sh:9-27` checks only `APP_ENV=development|test`, does not verify the DB host is loopback/isolated, and passes `-v app_login_password="$app_password"`, `-v worker_login_password=...`, `-v backup_login_password=...` plus `$role_admin_url` directly on `psql` argv. `scripts/db-reset.sh:14-24` drops `app`, `ledger`, `jobs`, `public CASCADE` gated only on `ALLOW_DB_RESET=true` and `APP_ENV=development|test` (no host guard), and omits `-X` on lines 21 and 24 (executing `~/.psqlrc`). `scripts/db-rollback.sh:14-21` likewise lacks a non-production/loopback host guard. `scripts/test-integration.sh:7-39` has no `APP_ENV` check, no loopback/test-DB guard before running `go run ./cmd/seed` twice and destructive tests, and does not reject `APP_DATABASE_URL == DATABASE_URL` (passing the owner DSN silently bypasses RLS enforcement).
- **Impact**: A misconfigured shell (`APP_ENV=development`, or unset in `test-integration.sh`) with a remote/production `DATABASE_URL` can drop all production schemas, overwrite runtime login passwords with development defaults, or seed demo fixtures into production. Passwords passed in `psql` `-v` argv are exposed to local `/proc` inspection.
- **Recommendation**: Require parsed DB hosts to be loopback (`127.0.0.1`, `::1`, `localhost`) or explicitly allowlisted isolated test hosts; add `APP_ENV` and `APP_DATABASE_URL != DATABASE_URL` / `RIVER_DATABASE_URL != DATABASE_URL` checks (plus non-owner role assertion) in `test-integration.sh`; add `-X` to `db-reset.sh`; pass passwords via stdin/env instead of `psql -v` argv.

### 30. [MEDIUM] `dev.sh` logs to predictable shared `/tmp/kredit-dev` (symlink/disclosure risk) and leaves orphaned `api`/`worker` child processes on exit

- [x] **Status**: fixed (`scripts/dev.sh` uses a private temporary folder and stops the programs it started)
- **Shard**: `24_scripts_all`
- **File**: `scripts/dev.sh` (lines `12-22`)
- **Category**: `Security & Reliability / Local Dev Hygiene`
- **Evidence**: `scripts/dev.sh:12-13` uses a predictable shared directory `tmp_dir="${TMPDIR:-/tmp}/kredit-dev"; mkdir -p "$tmp_dir"` with no `umask 077` or `mktemp -d`, redirecting `api.log` and `worker.log` (which can hold dev OTPs/tokens/traces) into predictable filenames. Line 16 runs `jobs -pr | xargs -r kill 2>/dev/null || true`, which kills `go run` parent PIDs rather than the spawned compiled `api`/`worker` child processes (and `xargs -r` is non-portable on older BSD/macOS).
- **Impact**: On multi-user hosts, local attackers can read dev logs or perform symlink attacks against `/tmp/kredit-dev/{api,worker}.log`. Exiting `dev.sh` can leave orphaned `api`/`worker` processes bound to `:8080` and executing background jobs with stale code.
- **Recommendation**: Set `umask 077` and allocate a private directory with `mktemp -d "${TMPDIR:-/tmp}/kredit-dev.XXXXXX"` (or `.tmp/kredit-dev`), and either build binaries into `$tmp_dir` and run them directly (tracking real PIDs) or signal child process groups on exit.

### 31. [MEDIUM] Restore drill masks archive ACL drift by applying `roles.sql` before fingerprinting, lacks `--single-transaction`, writes decrypted dump to disk, and has incomplete empty-target checks

- [x] **Status**: fixed (The restore drill streams decryption, restores in one transaction, and compares the fingerprint before roles are reapplied; passed on a new server)
- **Shard**: `24_scripts_all`
- **File**: `scripts/restore-drill.sh` (lines `9, 17, 23-33, 38-44`)
- **Category**: `Infra / Disaster Recovery & Security Verification`
- **Evidence**: `scripts/restore-drill.sh:38` runs `pg_restore --exit-on-error --no-owner` without `--single-transaction`, then line 39 runs `infra/postgres/roles.sql`, and only then (line 42) captures `recovery_fingerprint.py`. Running `roles.sql` before fingerprinting repairs missing grants/revocations that `roles.sql` re-applies, weakening line 34's guarantee that ACL-stripped archives fail comparison; meanwhile on a fresh cluster without pre-created roles, line 38 fails on ACL grants (CI in `.github/workflows/phase5-production-assurance.yml:133` reuses the source cluster where roles already exist). Line 17 checks only `c.relkind IN ('r','p','v','m','f')`, missing existing schemas, functions, types, and sequences. Line 9 compares `$RESTORE_DATABASE_URL` and `$DATABASE_URL` as raw strings. Lines 23-33 write decrypted `.dump.gz.age` plaintext dumps to temp disk instead of streaming, and accept unencrypted `.dump` files silently. Line 40 spot-checks only one table and one function rather than running `db-grant-check.sh` and `rls-policy-shape-check.sh`.
- **Impact**: Backup ACL omissions can be masked during restore drills; fresh-cluster drills fail unexpectedly; partial restores persist on mid-restore failure; plaintext decrypted archives land on temp disk; an alias DSN string or DB containing functions/schemas/sequences can bypass empty-target checks.
- **Recommendation**: Pre-create bare `NOLOGIN` roles (without blanket grants), stream `age --decrypt | gzip -dc | pg_restore --single-transaction`, capture/compare the security fingerprint BEFORE applying `roles.sql`, expand empty-target checks to `pg_namespace`/`pg_proc`/`pg_type`/sequences, normalize parsed URI host/port/db against `DATABASE_URL`, require an explicit flag for unencrypted archives, and invoke `db-grant-check.sh` and `rls-policy-shape-check.sh`.

### 32. [MEDIUM] VPS bootstrap leaves TLS key dirs world-traversable, skips Docker GPG fingerprint/version pinning, opens ports 80/443 globally (UFW bypassed by Docker), and sets `TimeoutStartSec=0`

- [ ] **Status**: open (`scripts/setup-vps.sh` checks the Docker key, restricts key folders and limits run time; limiting ports 80 and 443 to Cloudflare needs the hosting provider's firewall, and package versions are not pinned)
- **Shard**: `24_scripts_all`
- **File**: `scripts/setup-vps.sh` (lines `14-46, 59-62, 80`)
- **Category**: `Infra / Container & Host Hardening`
- **Evidence**: `scripts/setup-vps.sh:45-46` creates `/opt/kredit/infra/environments/certs` and `db-certs` with `mkdir -p` (default umask `0755`, world-traversable) and omits `/opt/kredit/backups` and `/opt/kredit/releases` (`0700`). Lines 20-23 download `https://download.docker.com/linux/ubuntu/gpg` without verifying a pinned fingerprint/SHA-256, and line 31 installs unpinned `docker-ce`/`containerd.io`/`docker-compose-plugin` packages. Lines 40-41 open `80/tcp` and `443/tcp` to all sources in UFW (and Docker's iptables chains bypass UFW for published ports `80:80`/`443:443` in `infra/environments/docker-compose.prod.yml:162-164`). Lines 59-61 omit `-f docker-compose.release.yml` (drifting from `deploy-production.sh`'s drop-in) and set `TimeoutStartSec=0` (unbounded boot hang). Line 80 references `/opt/kredit/scripts/install-backup-schedule.sh kredit-api:current` which may not exist before the first release archive is deployed.
- **Impact**: Weakened key-directory permissions, unverified supply-chain install during host bootstrap, potential direct-to-origin bypass of Cloudflare WAF/rate limiting, and boot-time hangs if Docker stalls.
- **Recommendation**: Use `install -d -m 0700` for `certs`, `db-certs`, `backups`, and `releases`; verify the Docker APT key fingerprint and pin package versions; restrict origin ports 80/443 via `DOCKER-USER` iptables rules (or Cloudflare Tunnel / Authenticated Origin Pulls); set a bounded `TimeoutStartSec=300` in `kredit.service`.

### 33. [MEDIUM] Sub-processor gate misses non-HTTPS/dynamic/frontend egress and matches backticked hosts anywhere in prose (including non-processor sections)

- [x] **Status**: fixed (`scripts/sub-processor-check.sh` checks frontend, plain-HTTP and configured hosts against the processor tables only)
- **Shard**: `24_scripts_all`
- **File**: `scripts/sub-processor-check.sh` (lines `16-36`)
- **Category**: `Compliance / Cross-Border Data Transfer Gate`
- **Evidence**: `scripts/sub-processor-check.sh:20` scans only `https://[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}` inside `*.go` under `internal` and `cmd`, missing `http://` outbound calls, IP-literal endpoints, URLs assembled via `fmt.Sprintf`/env vars, and outbound calls in `web/src/` or `scripts/`. Line 32 checks `grep -Fq -- "\`$host\`" "$register"` against the entire `docs/compliance/sub-processors.md`, which also contains backticked hosts in `## Hosts that are not sub-processors` (`docs/compliance/sub-processors.md:48-54`) and could match hosts mentioned in deprecated/prohibited notes.
- **Impact**: Unapproved outbound endpoints (or hosts explicitly listed as prohibited/removed in markdown prose) can silently pass the NDPA cross-border sub-processor check.
- **Recommendation**: Parse only the markdown register table's first column (requiring populated processor, data-sent, and transfer-basis cells), expand scanning to `http://` and server-side `web/src/` code, and pair static checks with runtime egress allowlisting.

### 34. [MEDIUM] Supply-chain pinning ratchet misses mutable images in Compose files, CI services, `docker run`, `# syntax=`, and `COPY --from=`

- [x] **Status**: fixed (`scripts/supply-chain-pin-check.sh` also covers Compose, workflow services, `docker run`, syntax lines and `COPY --from`)
- **Shard**: `24_scripts_all`
- **File**: `scripts/supply-chain-pin-check.sh` (lines `29-40`)
- **Category**: `Supply-Chain Security / CI Gates`
- **Evidence**: `scripts/supply-chain-pin-check.sh:31-37` inspects only `uses:` lines in `.github/workflows/*.yml` and `^FROM` lines in `infra/containers/Dockerfile.*`. Verified mutable unpinned image tags missed by the ratchet include: `postgres:18` (`.github/workflows/ci.yml:22`, `.github/workflows/phase5-production-assurance.yml:62,102`, `infra/environments/docker-compose.prod.yml:11,52,65`), `caddy:2.9-alpine` (`infra/environments/docker-compose.prod.yml:157`), `prom/prometheus:v3.14.0` (`.github/workflows/phase5-production-assurance.yml:55,58`), and `# syntax=docker/dockerfile:1.7` (`infra/containers/Dockerfile.api:1`, `Dockerfile.web:1`). Case-insensitive `from`, `FROM --platform=...`, and `COPY --from=<image:tag>` are also unhandled.
- **Impact**: Production database (`postgres:18`) and ingress proxy (`caddy:2.9-alpine`) images silently float to mutable upstream tags, bypassing the pinning ratchet meant to prevent unreviewed upstream changes.
- **Recommendation**: Extend the ratchet to scan `image:` in `.github/workflows/*.yml` and `infra/environments/docker-compose*.yml`, `docker run` image args in workflows, `# syntax=` directives, and case-insensitive `FROM` / `COPY --from=` (stripping `--platform=...`), baselining existing unpinned images until digest-pinned.

### 35. [LOW] Workflow hygiene gaps: missing timeouts/concurrency, duplicated gosec exclusions, inline `${{ }}`, floating runners

- [x] **Status**: partially fixed (`.github/workflows/product-audit.yml` now passes `CANDIDATE_COMMIT` via `env:` instead of inline `${{ }}` interpolation in `run:`)
- **Shard**: `23_infra_ci_root_config`
- **File**: `.github/workflows/product-audit.yml` (lines `41-46`)
- **Category**: `CI/CD Hygiene & Maintainability`
- **Evidence**: Four workflows (5 jobs) omit `timeout-minutes` (`.github/workflows/ci.yml:17-19`, `phase2-tenant-isolation.yml:29-30`, `phase3-financial-proof.yml:27-28,82`, `phase6-context-audit.yml:18-19`), defaulting to 360 minutes. `audit-infrastructure.yml` and `phase6-context-audit.yml` omit `concurrency` cancellation. `product-audit.yml:45` interpolates `${{ github.event.pull_request.head.sha || github.sha }}` directly inside a shell `run:` block instead of via `env:`. `audit-security.yml:54` duplicates `GOSEC_PATH_EXCLUSIONS` verbatim from `scripts/security.sh:66`. Fourteen CI jobs still use floating `runs-on: ubuntu-latest` (unlike `ci.yml`, `phase3-financial-proof.yml:83`, and `product-audit.yml:15`, which pin `ubuntu-24.04`).
- **Impact**: Hung jobs consume up to 6 hours of runner time; future edits to gosec exclusions can silently drift between `scripts/security.sh` and `audit-security.yml`; inline `${{ ... }}` in `run:` is a bad practice pattern even though SHAs are hex; floating `ubuntu-latest` can silently break CI when GitHub promotes the image (as already happened with Ubuntu 26.04 and Playwright).
- **Recommendation**: Set explicit `timeout-minutes` on every job, add `concurrency` groups to `audit-infrastructure.yml` and `phase6-context-audit.yml`, pass `CANDIDATE_COMMIT` via `env:` in `product-audit.yml`, source `GOSEC_PATH_EXCLUSIONS` from one shared file across `scripts/security.sh` and `audit-security.yml`, and pin `runs-on: ubuntu-24.04` consistently.

### 36. [LOW] Missing high-leverage Go linters, expiring `osv-scanner.toml` waivers, deprecated ESLint 9, and minor Compose/Task hygiene

- [x] **Status**: partially fixed (`.golangci.yml` now enables `bodyclose`, `gosec`, `nilerr`, and `noctx` alongside the standard baseline; `osv-scanner.toml`/ESLint 10 upgrade tracked as maintenance)
- **Shard**: `23_infra_ci_root_config`
- **File**: `.golangci.yml` (lines `1-19`)
- **Category**: `Tooling, Dependencies & Hygiene`
- **Evidence**: (a) `.golangci.yml` lines 6-12 explicitly enable `errcheck`, `govet`, `ineffassign`, `staticcheck`, and `unused`, which are already enabled by `default: standard`, while omitting high-value financial/reliability linters (`bodyclose`, `sqlclosecheck`, `rowserrcheck`, `noctx`, `contextcheck`, `errorlint`, `durationcheck`, `nilerr`). (b) `pnpm-lock.yaml` resolves deprecated `eslint@9.39.5` ("This version is no longer supported") and two `esbuild` versions (`0.28.1` via override for Vite, `0.28.2` for `@sveltejs/adapter-vercel`). (c) `osv-scanner.toml` carries three `ignoreUntil = 2027-01-31` exemptions (verified currently unreachable in `web/src/`: no `use:enhance`, no catch-all routes, `prerender = false`, literal `cache-control`), expiring in ~37 days from `2026-12-25`. (d) `Taskfile.yml` lines 3-5 declare unused `GO` and `PNPM` vars. (e) `docker-compose.yml` relies on implicit `minioadmin` defaults in `api`/`worker` (lines 112, 141), waits for `provider-simulator: service_started` in `api` (line 133) vs `service_healthy` in `worker` (line 159), and omits `security_opt`/`cap_drop`/`read_only`. (f) `infra/environments/backend.hcl.example` does not note enabling R2 bucket versioning or client-side state encryption.
- **Impact**: Resource leaks (unclosed HTTP bodies/SQL rows, unchecked `rows.Err()`), missing request contexts, and broken error-wrapping comparisons are not caught by `golangci-lint`. On `2027-01-31`, `osv-scanner` will abruptly fail CI until the SvelteKit/deepmerge advisories are re-reviewed or upgraded. Minor local dev Compose drift can mask startup-ordering bugs.
- **Recommendation**: Enable `bodyclose`, `sqlclosecheck`, `rowserrcheck`, `noctx`, `contextcheck`, `errorlint`, `durationcheck`, and `nilerr` in `.golangci.yml`; plan SvelteKit 3 / ESLint 10 migration before `osv-scanner.toml` exemptions expire on `2027-01-31`; unify `esbuild` override range if desired; remove unused `Taskfile.yml` vars; make `docker-compose.yml` explicit and consistent (`service_healthy`, `cap_drop`, `no-new-privileges`); and note R2 bucket versioning and state-encryption best practices in `backend.hcl.example`.

### 37. [LOW] docs/api/README.md describes docs/api/openapi.yaml as an index pointer rather than a symlink

- [x] **Status**: fixed (`docs/api/README.md` clarifies `docs/api/openapi.yaml` is a mirrored copy)
- **Shard**: `22_api_openapi`
- **File**: `docs/api/README.md` (lines `1-6`)
- **Category**: `Documentation Accuracy`
- **Evidence**: docs/api/README.md:4 states "The adjacent openapi.yaml file is an index pointer only", whereas docs/api/openapi.yaml is a relative symlink (docs/api/openapi.yaml -> ../../api/openapi.yaml) rather than an index pointer document.
- **Impact**: Minor documentation mismatch; build/packaging environments that do not preserve symlinks (e.g., certain archives or Windows checkouts) may see a broken or plain-text pointer instead of the full spec.
- **Recommendation**: Clarify in docs/api/README.md that docs/api/openapi.yaml is a relative symlink to ../../api/openapi.yaml and that tooling/containers must preserve symlinks (or copy api/openapi.yaml).

### 38. [LOW] API and worker images bundle all admin binaries; container and environment READMEs contradict the build

- [x] **Status**: reviewed / no breaking change (`infra/containers/Dockerfile.api:44` intentionally keeps `/app/kredit-backup` because `install-backup-schedule.sh` extracts it for the host nightly backup timer; removing it would break backups)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/containers/Dockerfile.api` (lines `22-45`)
- **Category**: `Container Minimization & Docs`
- **Evidence**: In `infra/containers/Dockerfile.api`, `runtime-base` (lines 22-30) copies `kredit-api`, `kredit-worker`, `kredit-migrate`, `kredit-reconcile`, and `db/migrations` into every runtime image (`api` and `worker`). Lines 43-44 additionally copy `/app/kredit-backup` into the `api` image solely so `scripts/install-backup-schedule.sh` can `docker cp` it to the host. `infra/containers/README.md` lines 6-13 state that `/app/kredit-provider-simulator` can be invoked by overriding the entrypoint on the `api` target (contradicting `Dockerfile.api` lines 55-65 which isolate it in `--target simulator`), omit `/app/kredit-backup`, and retain stale text (lines 15-17) about waiting "until every domain aggregate is PostgreSQL-backed." `infra/environments/README.md` line 11 refers to validated variables "documented in `README.md`", which `README.md` no longer documents.
- **Impact**: The internet-facing `api` container carries unnecessary administrative binaries (`kredit-migrate`, `kredit-reconcile`, `kredit-worker`, `kredit-backup`) and raw SQL migrations, slightly increasing attack utility after any RCE and bloating image size. Contradictory README instructions waste operator time during deployments and incident response.
- **Recommendation**: Give each target (`api`, `worker`, `migrate`, `reconcile`, `backup`) its own minimal distroless stage containing only the binary (and `db/migrations` for `migrate`) that it needs. Update `infra/containers/README.md` to match the actual targets and binaries, and update `infra/environments/README.md` to point to `internal/config/config.go` and `.env.example` / `env.runtime.example`.

### 39. [LOW] Dead/misnamed env vars (`TIMEZONE`, `CURRENCY`, `MONEY_UNIT`, `ORIGIN`) and template drift vs `config.go`

- [x] **Status**: partially fixed (`infra/environments/env.runtime.example` removes unused `ORIGIN`, `TIMEZONE`, `CURRENCY`, and `MONEY_UNIT`)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/env.runtime.example` (lines `6,10-12,59`)
- **Category**: `Configuration Drift & Docs`
- **Evidence**: `infra/environments/env.runtime.example` sets `TIMEZONE=Africa/Lagos` (line 10) while `internal/config/config.go:174` reads `BUSINESS_TIMEZONE`; sets `CURRENCY=NGN` and `MONEY_UNIT=kobo` (lines 11-12) which `config.go:175-176` hardcodes and ignores; sets `ORIGIN=https://kredit.ng` (line 6) which is a SvelteKit `adapter-node` var unused by API/worker; and defaults `ADMIN_SURFACES=all` (line 59) instead of guiding pilots to a minimal list (though allowed as an explicit choice in `docs/operations/admin-surface-enablement.md`). `.env.example` omits `OFF_PLATFORM_PAYMENT_CLAIMS_ENABLED`, `SETTLEMENT_*`, `BUSINESS_TIMEZONE`, `MONO_ACCOUNT_NAME`, and `IDENTITY_ADAPTER`, while `env.runtime.example` omits `COLLECTION_NOTICE_MIN_HOURS`, `DEEMED_ACCEPTANCE_MIN_HOURS`, `METRICS_SCRAPE_TOKEN`, and `DOCUMENT_SCANNER_*`.
- **Impact**: Operators following `env.runtime.example` can edit `TIMEZONE` expecting business-day cutoffs to change with zero effect, overlook `METRICS_SCRAPE_TOKEN`/`DOCUMENT_SCANNER_*`/`OFF_PLATFORM_PAYMENT_CLAIMS_ENABLED` during production setup, or leave all ~20 privileged `/api/v1/ops/` surfaces enabled by default on a limited pilot.
- **Recommendation**: Rename `TIMEZONE` to `BUSINESS_TIMEZONE` (or remove it), remove dead `CURRENCY`, `MONEY_UNIT`, and `ORIGIN` entries from `env.runtime.example`, document `OFF_PLATFORM_PAYMENT_CLAIMS_ENABLED`, `SETTLEMENT_*`, `METRICS_SCRAPE_TOKEN`, `DOCUMENT_SCANNER_*`, `COLLECTION_NOTICE_MIN_HOURS`, and `DEEMED_ACCEPTANCE_MIN_HOURS` consistently across `.env.example` and `env.runtime.example`, and consider adding an explicit commented pilot `ADMIN_SURFACES` template.

### 40. [LOW] Review-register generator cites missing audit docs, double-hashes files, overwrites its input non-atomically, and skips clean-tree verification

- [x] **Status**: partially fixed (`scripts/build-review-register.py` now hashes each file once, records `dirty` from `git status --porcelain`, and writes JSON/CSV atomically via temp file + `replace`)
- **Shard**: `24_scripts_all`
- **File**: `scripts/build-review-register.py` (lines `21, 30-32, 97, 113-114, 132`)
- **Category**: `Audit Traceability & File Safety`
- **Evidence**: `scripts/build-review-register.py:30-32` cites `docs/launch-audit-2026-09-21/FINDINGS.md` and `FILE-BY-FILE.md`, neither of which exists in `docs/launch-audit-2026-09-21/`. Lines 113-114 compute `hashlib.sha256(raw).hexdigest()` twice per file. Line 132 overwrites `DEFAULT_EVIDENCE` (`file-review-index.json`) directly and non-atomically via `write_text`, and line 97 records `commit: head` without checking that the working tree is clean.
- **Impact**: Dirty working-tree file hashes can be misattributed to `HEAD`; missing cited files weaken audit provenance; interrupted writes can corrupt `file-review-index.json`.
- **Recommendation**: Require a clean git working tree (or mark `dirty: true`), compute SHA-256 once per file, write via temp file + atomic `os.replace`, and reconcile or remove citations to missing report files.

### 41. [LOW] Content audit accepts rolled-over dates (`2026-02-31`), exits early before legal/unfinished checks, and misses shared components

- [x] **Status**: partially fixed (`scripts/content-audit.mjs` round-trip validates calendar dates to reject rolled-over dates)
- **Shard**: `24_scripts_all`
- **File**: `scripts/content-audit.mjs` (lines `18, 98, 101-156`)
- **Category**: `Content & Compliance Audit Correctness`
- **Evidence**: `scripts/content-audit.mjs:18` uses `Number.isNaN(Date.parse(date))`, which accepts impossible calendar dates such as `2026-02-31` in V8 (rolls over to March 3) — unlike `scripts/legal-publication-check.mjs:39-42`, which round-trips `toISOString().slice(0, 10)`. Line 98 exits immediately on earlier failures, preventing `unfinishedPhrases` (`lines 101-116`) and `detailedPages` (`lines 125-156`) from running in the same pass. Line 113 scans only `+page.svelte` (missing imported components, `+layout.svelte`, and `blog/articles.ts`). Line 151 matches required legal headings anywhere in source including HTML comments.
- **Impact**: Impossible editorial dates pass silently, and earlier blog errors mask missing legal sections or unfinished wording until subsequent reruns.
- **Recommendation**: Use ISO round-trip validation matching `legal-publication-check.mjs`, remove the premature `process.exit(1)` on line 98, include shared components/layouts in unfinished-phrase scanning, and strip HTML comments before checking legal headings.

### 42. [LOW] Conformance loop drops trailing row without newline, `data-inventory.py` hardcodes 3-digit migrations, and `database-safety-test.sh` assumes `shasum`

- [x] **Status**: partially fixed (`scripts/implementation-plan-conformance.sh` processes trailing row even without final newline)
- **Shard**: `24_scripts_all`
- **File**: `scripts/implementation-plan-conformance.sh; scripts/data-inventory.py; scripts/database-safety-test.sh` (lines `implementation-plan-conformance.sh:43, 77; data-inventory.py:23; database-safety-test.sh:15`)
- **Category**: `Portability & Conformance Edge Cases`
- **Evidence**: `scripts/implementation-plan-conformance.sh:43` uses `while IFS=$'\t' read -r ...; do` without `|| [[ -n "${id:-}" ]]`, silently skipping a final TSV row lacking a trailing newline; line 77 checks `[[ ! -e "$evidence_path" ]]`, accepting empty files or directories. `scripts/data-inventory.py:23` pins `MIGRATION = re.compile(r'[0-9]{3}_[a-z0-9_]+\Z')`, which breaks once migrations reach `1000_`. `scripts/database-safety-test.sh:15` calls `shasum -a 256` directly without `sha256sum` fallback (fails on minimal Linux containers without Perl `shasum`).
- **Impact**: Minor portability and boundary failures on Linux containers, missing-newline TSVs, empty evidence files, and future 4-digit migrations.
- **Recommendation**: Add `|| [[ -n "${id:-}" ]]` and `-s` non-empty check in `implementation-plan-conformance.sh`, widen `MIGRATION` regex to `[0-9]{3,}_[a-z0-9_]+\Z`, and add `sha256sum`/`shasum` fallback in `database-safety-test.sh`.

### 43. [LOW] Launch browser/outage checks overwrite tracked screenshots, treat arbitrary `href`s as CSS selectors, miss query-string `/api/v1/me`, and lack loopback/pageerror guards

- [x] **Status**: partially fixed (`scripts/launch-browser-check.mjs` now enforces loopback host guard unless `ALLOW_REMOTE_BROWSER=1`, checks `new URL(r.url()).pathname === '/api/v1/me'`, verifies anchors with `getElementById`, and asserts zero `pageerror`s)
- **Shard**: `24_scripts_all`
- **File**: `scripts/launch-browser-check.mjs; scripts/launch-outage-check.mjs` (lines `launch-browser-check.mjs:1, 5-6, 15, 23-24; launch-outage-check.mjs:1, 4, 21`)
- **Category**: `Frontend QA / Script Safety`
- **Evidence**: `scripts/launch-browser-check.mjs:23` passes every `href` from `.document nav a` directly into `page.locator(link).count()` without verifying it is a `#fragment` anchor. Lines 15 and 24 (and `scripts/launch-outage-check.mjs:21`) overwrite committed `docs/launch-readiness/evidence/*.png` files without `mkdir({ recursive: true })`. Line 6 checks `r.url().endsWith('/api/v1/me')`, missing query-string requests (`/api/v1/me?...`). Neither script restricts `PLAYWRIGHT_BASE_URL` to loopback, imports Playwright via hardcoded relative path `../web/node_modules/@playwright/test/index.mjs`, or fails on `console.error`/`pageerror`.
- **Impact**: Running these scripts mutates committed historical evidence or crashes on non-anchor `href`s/missing directories; query-string `/api/v1/me` calls bypass the guest-session check.
- **Recommendation**: Write screenshots to `.tmp/evidence/` with `mkdir({ recursive: true })`, verify `href.startsWith('#')` and look up via `getElementById`, compare `new URL(r.url()).pathname === '/api/v1/me'`, default/restrict `PLAYWRIGHT_BASE_URL` to loopback, and assert zero `pageerror`s.

### 44. [LOW] Unbounded `.sha256` sidecar read in `verify_backup.py` and fragile constant regex/date check in `legal-publication-check.mjs`

- [x] **Status**: partially fixed (`scripts/verify_backup.py` rejects `.sha256` sidecars larger than 4 KiB)
- **Shard**: `24_scripts_all`
- **File**: `scripts/legal-publication-check.mjs; scripts/verify_backup.py` (lines `legal-publication-check.mjs:14, 27-42; verify_backup.py:15`)
- **Category**: `Validation Hygiene`
- **Evidence**: `scripts/legal-publication-check.mjs:14` matches only `const ${constant} = "([^"]+)"` (fragile against grouped Go `const (...)` blocks) and omits checking `effectiveDate <= today` or verifying rendered legal pages contain published `entityName`/`registrationNumber`/`serviceAddress`/emails. `scripts/verify_backup.py:15` calls `sidecar.read_text(encoding='utf-8')` with no `stat.S_ISREG` or byte-size cap.
- **Impact**: Formatting changes in `versions.go` break the check unnecessarily, and an oversized or FIFO `.sha256` sidecar can OOM/hang `verify_backup.py`.
- **Recommendation**: Check `stat.S_ISREG` and `st_size <= 4096` before reading sidecar in `verify_backup.py`; validate `effectiveDate <= today` and consider exporting legal constants via JSON/Go check in `legal-publication-check.mjs`.

### 45. [LOW] Dotenv loader mishandles indented `export`, malformed lines, inline comments/quotes, and does not block dangerous env vars

- [x] **Status**: partially fixed (`scripts/load-env.sh` handles indented `export` and rejects malformed lines without `=`)
- **Shard**: `24_scripts_all`
- **File**: `scripts/load-env.sh` (lines `14-39`)
- **Category**: `Security & Reliability / Dotenv Parsing`
- **Evidence**: `scripts/load-env.sh:16` uses `line="${line#export }"` (fails on indented `  export KEY=val` or tabs); line 17 (`[[ "$line" == *=* ]] || continue`) silently ignores malformed lines; lines 30-34 strip outer quotes whenever first and last chars match (mangling `"a" "b"` and `"val\"`), leave leading spaces after `=` (`KEY = val`), and do not strip unquoted inline `# comments`; line 23 allows setting arbitrary variables including `PATH`, `LD_PRELOAD`, `DYLD_INSERT_LIBRARIES`, `BASH_ENV`, `IFS`, `GOFLAGS`, `NODE_OPTIONS` (and lowercase keys collide with locals `line`, `key`, `value`, `env_file`).
- **Impact**: Config typos or inline comments silently corrupt environment variables across all 8 callers; no defense-in-depth blocks loader/shell injection variables if an `.env` file is unexpected.
- **Recommendation**: Trim leading whitespace before stripping `export[[:space:]]+`, fail on malformed lines, parse quotes strictly with escape handling, prefix local vars (`__kredit_*`), and reject dangerous loader/shell variable names.

### 46. [LOW] `phase5_load.py` disables keep-alive and misses `HTTPException`; `load-smoke.sh` lacks a production-target guard

- [x] **Status**: partially fixed (`scripts/load-smoke.sh` now refuses non-local `BASE_URL` unless `ALLOW_REMOTE_LOAD=1`; `phase5_load.py` keep-alive refactor deferred)
- **Shard**: `24_scripts_all`
- **File**: `scripts/phase5_load.py; scripts/load-smoke.sh` (lines `phase5_load.py:116, 121, 160; load-smoke.sh:4-6`)
- **Category**: `Load Testing Safety & Accuracy`
- **Evidence**: `scripts/phase5_load.py:116` builds a fresh `urllib.request.build_opener(...)` per request (disabling HTTP keep-alive and skewing latency percentiles with TCP setup overhead); lines 121 and 160 catch `(OSError, ValueError)` / `(OSError, ValueError, KeyError, TypeError)`, missing `http.client.HTTPException` subclasses like `BadStatusLine` or `IncompleteRead`. `scripts/load-smoke.sh:4-6` accepts any `BASE_URL` with no guard preventing accidental `k6` execution against production (unlike `phase5_load.py:30`).
- **Impact**: Noisy latency baselines and uncaught tracebacks on malformed HTTP responses; accidental load testing against non-local/production endpoints via `load-smoke.sh`.
- **Recommendation**: Reuse per-worker `http.client.HTTPConnection` objects and catch `http.client.HTTPException` in `phase5_load.py`; enforce loopback-only (or explicit `ALLOW_REMOTE_LOAD=1`) in `load-smoke.sh`.

### 47. [LOW] Phase 6 context and governance audits rely on bypassable line/comment regexes and non-POSIX `grep` extensions

- [x] **Status**: partially fixed (`scripts/phase6-governance-test.sh` now uses POSIX `grep -E` with `[[:space:]]` instead of `\s` and `\+`)
- **Shard**: `24_scripts_all`
- **File**: `scripts/phase6-context-audit.py; scripts/phase6-governance-test.sh` (lines `phase6-context-audit.py:28-36, 66; phase6-governance-test.sh:22, 27, 41, 53`)
- **Category**: `Static Analysis / Portability`
- **Evidence**: `scripts/phase6-context-audit.py:28,34-36` skips an entire line whenever `Rollback(context.Background())` appears anywhere on it (even if another `context.Background()` call occurs on the same line), excludes `internal/web/runtime.go` entirely, and does not recurse into subdirectories or check `Reports.Track(` outside `internal/web/*.go`. `scripts/phase6-governance-test.sh:22` uses `\s` inside `grep -E` and line 41 uses `\+` inside basic `grep` (non-POSIX GNU extensions); lines 27, 34-36, 41-44, 48 use substring greps satisfiable by comments; line 53 checks only `<lastmod>2026-08-31</lastmod>`.
- **Impact**: Line-level and comment-level heuristics can be bypassed inadvertently, and non-POSIX `grep` patterns risk inconsistent behavior across macOS/BusyBox/GNU environments.
- **Recommendation**: Replace regex scanning in `phase6-context-audit.py` with a small `go/ast` analyzer covering all HTTP handler packages; switch `phase6-governance-test.sh` to POSIX `[[:space:]]`/`grep -E` and strip comments or check AST/config output directly.

### 48. [LOW] Post-deploy check does not validate `API_URL` is non-local HTTPS and omits CSP, `Referrer-Policy`, and API header checks

- [x] **Status**: fixed (`scripts/post-deploy-check.sh` validates `API_URL` is a non-local HTTPS origin)
- **Shard**: `24_scripts_all`
- **File**: `scripts/post-deploy-check.sh` (lines `7-10, 35-40, 55-64`)
- **Category**: `Infra / Post-Deploy Verification`
- **Evidence**: `scripts/post-deploy-check.sh:7` enforces non-local `https://` on `BASE_URL`, but lines 55-64 apply no scheme/host validation to `API_URL` and omit `--proto '=https' --tlsv1.2` on `curl`. Lines 35-40 assert only `strict-transport-security:`, `x-content-type-options: nosniff`, and `x-frame-options: DENY` on `/` — omitting `content-security-policy:`, `referrer-policy:`, legal pages, and `API_URL` headers. `grep -qF "$LEGAL_ENTITY_NAME"` matches anywhere in raw HTML including comments/meta tags.
- **Impact**: Misconfigured plaintext or local `API_URL` passes silently; regressions in CSP, `Referrer-Policy`, or API security headers go undetected post-deploy.
- **Recommendation**: Apply the non-local HTTPS check to `API_URL`, pass `--proto '=https' --tlsv1.2` to `curl`, and assert `content-security-policy:`, `referrer-policy:`, and API security headers consistent with `infra/environments/Caddyfile.prod`.

### 49. [LOW] Repository audit diverges between `rg` and `git ls-files`, scans Markdown code blocks for links, and misses single-quoted `href`s

- [x] **Status**: fixed (`scripts/repository-audit.mjs` aligns `git ls-files` exclusions with `rg`, strips fenced/inline code blocks before Markdown link checking, and matches both single- and double-quoted `href` attributes)
- **Shard**: `24_scripts_all`
- **File**: `scripts/repository-audit.mjs` (lines `14-28, 44-62`)
- **Category**: `Repository Hygiene / Static Check Consistency`
- **Evidence**: `scripts/repository-audit.mjs:14-24` excludes `!.tmp/**`, `!node_modules/**`, etc. for `rg`, whereas the `git ls-files` fallback omits matching pathspec exclusions. `checkMarkdownLinks` (`lines 44-53`) parses raw markdown including fenced/inline code blocks and breaks on URLs with balanced parentheses. `checkStaticRouteLinks` (`lines 55-62`) matches only double-quoted `href="/..."`, missing single-quoted attributes.
- **Impact**: Audit scope varies depending on whether `rg` is installed; code examples trigger false link errors while single-quoted broken links slip past.
- **Recommendation**: Use `git ls-files` as the single canonical file list (or align exclusions across both branches), strip fenced/inline code before Markdown link checking, and match both single- and double-quoted `href` attributes.
