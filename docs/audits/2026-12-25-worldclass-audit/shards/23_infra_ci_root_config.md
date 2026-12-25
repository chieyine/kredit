# Audit Shard: `23_infra_ci_root_config`

- **Wave**: 3
- **Base commit**: `dfc97d6`
- **Files in shard**: 54 (6267 lines)
- **Files inspected**: 54
- **Findings**: 22 (critical: 1, high: 7, medium: 10, low: 4)

## Summary

Completed an exhaustive file-by-file audit of all 54 files in shard `23_infra_ci_root_config` at commit `dfc97d6` (verifying against commits `18f799d`..`dfc97d6` to avoid reporting already-fixed items, and cross-checking against `internal/config/config.go`, `internal/observability/`, `internal/web/server.go`, `web/src/`, `cmd/backup-r2/`, `infra/postgres/`, and `scripts/`). Identified 22 verifiable findings: 1 critical (`.dockerignore` root-only `.env.*` patterns failing to exclude `infra/environments/.env.*` secrets from Docker build contexts/layers), 7 high (broken `phase5-rules.test.yaml` missing `kredit_backup_last_success_timestamp_seconds`, Kubernetes `web` missing `ADDRESS_HEADER` and Ingress missing `proxy-body-size`, Kubernetes NetworkPolicy blocking Prometheus scrapes and leaving egress unrestricted, unencrypted/unpruned deploy backups in `docker-compose.prod.yml`/`scripts/backup.sh`, `role-init` exposing DB passwords in argv and running `development-logins.sql` in production, missing container hardening and resource limits across `docker-compose.prod.yml`, and `Caddyfile.prod` missing Cloudflare AOP mTLS / body cap / public metrics restriction), 10 medium (shared API/worker secret bundles, HPA vs `terraform apply` conflict and missing PDBs, unvalidated Terraform variables, `kredit-backup.service` hardening/locking/alerting gaps, OTel collector auth/TLS/privacy gaps, Prometheus stale p95/missing env scoping/missing worker-down alert, 12 `actions/checkout` steps persisting `GITHUB_TOKEN`, CI trigger/path/encrypted-backup test gaps, unpinned images outside `supply-chain-pin-check.sh`, and parallel `task test` database race), and 4 low (env template drift, over-bundled container images & doc contradictions, workflow hygiene/duplication, and linter/dependency/`osv-scanner.toml` expiry hygiene). Note: `trivy-secret.yaml` allow-rules are tightly anchored exact matches and `osv-scanner.toml` reachability claims currently hold against `web/src/`.

## Findings

### 1. [CRITICAL] `.dockerignore` fails to exclude subdirectory `.env.*` secrets, Terraform state, and database dumps

- **File**: `.dockerignore` (lines `19-26`)
- **Category**: `Security & Secret Hygiene`
- **Evidence**: .dockerignore lines 19-21 specify `.env`, `.env.*`, and `!.env.example` without `**/`, unlike lines 4-7 (`**/ssh`, `**/.ssh`, `**/id_ed25519`, `**/id_rsa`) and lines 25-26 (`**/*.pem`, `**/*.key`). In Docker/BuildKit `.dockerignore` syntax, unprefixed patterns match only the build-context root, so `infra/environments/.env.production`, `infra/environments/.env.runtime`, `infra/environments/.env.backup`, and `web/.env*` are NOT excluded. `.dockerignore` also omits `*.tfstate`, `*.tfstate.*`, `.terraform`, `infra/environments/backend.hcl`, `*.dump`, `*.dump.gz`, `*.dump.age`, `*.sql.gz`, `**/id_ecdsa`, `**/id_dsa`, `**/*.p12`, `**/*.pfx`, and `**/*.jks`. `infra/containers/Dockerfile.api` line 15 runs `COPY . .` with context `../..` (`infra/environments/docker-compose.prod.yml` lines 33-34, 95-96, 130-131), and `scripts/setup-vps.sh` line 79 directs initial bootstrap via `docker compose --env-file .env.production -f docker-compose.prod.yml up -d --build`.
- **Impact**: On initial VPS bootstrap (where `.env.production`, `.env.runtime`, and `.env.backup` are real files inside `infra/environments/`) and on any developer host holding local `.env.*`, Terraform state, or database dumps in subdirectories, production database passwords, encryption/signing keys, provider credentials, and backups are sent into the Docker build context and copied into the `build` stage image layers and BuildKit cache. Under `scripts/deploy-production.sh` (which symlinks `.env.*` into `infra/environments/`), the broken symlinks and host secret paths are copied into the build stage.
- **Recommendation**: Replace root-only rules with recursive patterns: `**/.env`, `**/.env.*`, `!**/.env.example`, `**/*.tfstate`, `**/*.tfstate.*`, `**/.terraform`, `infra/environments/backend.hcl`, `**/*.dump`, `**/*.dump.gz`, `**/*.dump.age`, `**/*.sql.gz`, `**/id_ecdsa`, `**/id_dsa`, `**/*.p12`, `**/*.pfx`, `**/*.jks`, and `**/*.log`. Also exclude non-build directories (`docs`, `tests`, `web/tests`, `scripts`) and prefer explicit `COPY` lists in `Dockerfile.api` instead of `COPY . .`.

### 2. [HIGH] `Caddyfile.prod` allows direct-to-origin Cloudflare bypass (no mTLS), omits body size cap, and exposes metrics paths publicly

- **File**: `infra/environments/Caddyfile.prod` (lines `23-56`)
- **Category**: `Network & Edge Security`
- **Evidence**: `infra/environments/Caddyfile.prod` line 26 configures `tls /etc/caddy/certs/origin.pem /etc/caddy/certs/origin.key` without `client_auth` (Cloudflare Authenticated Origin Pulls mTLS), while `scripts/setup-vps.sh` lines 39-40 open TCP 80 and 443 to `0.0.0.0/0`. Line 37 proxies all paths under `api.kredit.ng` to `api:8080` with no `request_body { max_size ... }` limit and no path restriction on `/api/v1/ops/metrics*` (publicly reachable, relying solely on app-layer token/RBAC checks).
- **Impact**: Anyone who discovers the VPS origin IP can bypass Cloudflare WAF, bot protection, and DDoS mitigation by connecting directly to ports 80/443. Unbounded edge request bodies pass through Caddy until hitting Go handlers, and privileged metrics endpoints remain exposed to internet probing on `api.kredit.ng`.
- **Recommendation**: Enable Cloudflare Authenticated Origin Pulls (mTLS `client_auth` with Cloudflare's AOP CA certificate) in `Caddyfile.prod` and/or restrict UFW ingress on 80/443 to Cloudflare IP ranges (updated via `scripts/refresh-cloudflare-ranges.sh`). Add `request_body { max_size 6MB }` to cover the largest permitted upload and respond `404` for `/api/v1/ops/metrics*` at the public gateway if Prometheus scrapes `127.0.0.1:8080` directly.

### 3. [HIGH] Production Compose `backup` service stores unencrypted, unpruned plaintext database dumps indefinitely

- **File**: `infra/environments/docker-compose.prod.yml` (lines `51-64`)
- **Category**: `Data Protection & Backup Reliability`
- **Evidence**: `infra/environments/docker-compose.prod.yml` lines 51-64 define the `backup` service running `scripts/backup.sh` inside `postgres:18`, writing to `${KREDIT_BACKUP_DIR:-/opt/kredit/backups}` without loading `.env.backup` or setting `BACKUP_AGE_RECIPIENT`. `scripts/backup.sh` lines 18-36 run plain `pg_dump --format=custom --no-owner --file="$output"` (no encryption, no compression, no retention pruning). `scripts/deploy-production.sh` line 153 invokes this service before every migration cutover.
- **Impact**: Every deployment leaves another full, unencrypted PostgreSQL dump containing customer PII, financial ledgers, and operational records permanently on the database host's disk. Host or backup-volume compromise immediately exposes plaintext data, and unbounded accumulation will eventually exhaust disk space on the PostgreSQL host and cause a database outage.
- **Recommendation**: Encrypt pre-migration backups with the same `BACKUP_AGE_RECIPIENT` public key used by `cmd/backup-r2` (or run `cmd/backup-r2` directly before migration), and enforce an explicit retention/pruning policy with disk-space preflight checks on `/opt/kredit/backups`. Keep unencrypted dumps off persistent disk.

### 4. [HIGH] Production `role-init` exposes all DB login passwords in process argv and executes `development-logins.sql`

- **File**: `infra/environments/docker-compose.prod.yml` (lines `66-88`)
- **Category**: `Security & Secret Hygiene`
- **Evidence**: `infra/environments/docker-compose.prod.yml` lines 66-88 run `infra/postgres/development-logins.sql` with `-v demote_owner=false` and pass all three database credentials directly on the `psql` command line: `-v app_login_password="$${KREDIT_APP_DB_PASSWORD...}" -v worker_login_password="$${KREDIT_WORKER_DB_PASSWORD...}" -v backup_login_password="$${KREDIT_BACKUP_DB_PASSWORD...}"`. `infra/postgres/development-logins.sql` lines 1-2 explicitly describe the file as "Development-only login wrappers" and lines 46-47 grant `kredit_app` and `kredit_worker` membership to `kredit`.
- **Impact**: All three production runtime/backup database passwords appear in plaintext in the `psql` process argument list (`/proc/<pid>/cmdline`) while `role-init` executes, and production relies on a script labeled development-only that mixes owner membership setup with runtime login creation.
- **Recommendation**: Replace argv `-v *_password=...` arguments with a dedicated production SQL bootstrap script reading credentials from stdin (e.g., via psql `\\getenv` in PostgreSQL 18 or piped `ALTER ROLE` statements without echoing to argv), and separate production login provisioning from `development-logins.sql`.

### 5. [HIGH] Production Compose stack lacks container hardening (`cap_drop`, `no-new-privileges`, `read_only`) and resource limits

- **File**: `infra/environments/docker-compose.prod.yml` (lines `9-185`)
- **Category**: `Container Hardening & Reliability`
- **Evidence**: In `infra/environments/docker-compose.prod.yml` lines 9-185, none of the services (`postgres`, `migrate`, `backup`, `role-init`, `api`, `worker`, `caddy`) declare `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, `read_only: true`, or memory/CPU limits (`mem_limit`/`cpus` or `deploy.resources.limits`). By contrast, `infra/environments/main.tf` applies `allow_privilege_escalation = false`, `read_only_root_filesystem = true`, `capabilities.drop = ["ALL"]`, and explicit CPU/memory limits to all three workloads.
- **Impact**: The VPS Compose deployment (which is the active production target) runs all containers with default Docker Linux capabilities, mutable root filesystems, and unbounded CPU/memory. A memory spike in `api`, `worker`, or `caddy` can trigger OOM kills of PostgreSQL on the same host, and any container compromise retains a broader kernel/filesystem privilege surface than necessary.
- **Recommendation**: Add `security_opt: ["no-new-privileges:true"]`, `cap_drop: ["ALL"]`, `read_only: true` (with explicit `tmpfs` mounts where required by PostgreSQL/Caddy), and `mem_limit`/`cpus` (plus `pids_limit`) to every service in `docker-compose.prod.yml`. Re-add only the minimum required capabilities for `postgres` and `caddy` (e.g., `NET_BIND_SERVICE` if Caddy binds 80/443 without unprivileged ports).

### 6. [HIGH] Kubernetes `web` omits `ADDRESS_HEADER` and Ingress omits `proxy-body-size`, collapsing rate limits and breaking uploads

- **File**: `infra/environments/main.tf` (lines `201-285,314-345`)
- **Category**: `Kubernetes Security & Availability`
- **Evidence**: In `infra/environments/main.tf`, `kubernetes_deployment_v1.web` (lines 201-285) sets `ORIGIN`, `APP_ENV`, `FRONTEND_PROXY_SIGNING_KEY`, and `API_INTERNAL_URL`, but never sets `ADDRESS_HEADER` (or `XFF_DEPTH`). `web/src/hooks.server.ts` lines 13-16 explicitly warns at startup that without `ADDRESS_HEADER` all visitors behind a reverse proxy share one rate limit. In addition, `kubernetes_ingress_v1.web` (lines 314-345) sets no `nginx.ingress.kubernetes.io/proxy-body-size` annotation, even though `infra/containers/Dockerfile.web` line 25 sets `BODY_SIZE_LIMIT=5M` and `web/src/hooks.server.ts` line 91 permits 4 MiB base64 document uploads.
- **Impact**: In the Kubernetes deployment, every browser visitor and webhook caller appears to `web` as the `ingress-nginx` pod IP, which `web` signs into `X-Kredit-Client-IP`. All users collapse onto a single sign-in, OTP, and recovery rate-limit bucket (allowing trivial lockout DoS across all tenants). Meanwhile, NGINX Ingress's default 1 MiB body limit rejects 2 MB base64-encoded document uploads (~2.7 MB) with HTTP 413 before they reach the application.
- **Recommendation**: Configure `ADDRESS_HEADER` (e.g., `X-Forwarded-For` with an accurate `XFF_DEPTH` matching trusted hops, or a header overwritten strictly by the ingress controller) on `kubernetes_deployment_v1.web` and ensure `ingress-nginx` overwrites client-supplied forwarding headers. Add `annotations = { "nginx.ingress.kubernetes.io/proxy-body-size" = "5m" }` (or the equivalent for the target ingress controller) to `kubernetes_ingress_v1.web`.

### 7. [HIGH] Kubernetes NetworkPolicy blocks metrics scraping and leaves all pod egress unrestricted

- **File**: `infra/environments/main.tf` (lines `383-439`)
- **Category**: `Kubernetes Network Isolation`
- **Evidence**: `infra/environments/main.tf` lines 383-439 define `default-deny-ingress`, `api-from-web` (allowing only pods labeled `component = "web"` to reach `api:8080`), and `web-from-ingress`. There is no NetworkPolicy allowing a monitoring/Prometheus namespace to scrape `api:8080/api/v1/ops/metrics/prometheus` or `worker:8081/readyz`, and no `Egress` policy exists on any pod (`policy_types` is `["Ingress"]` everywhere).
- **Impact**: An in-cluster Prometheus scraper is blocked from scraping `api` metrics, leaving `KreditAPIUnavailable` and `KreditFinancialTelemetryMissing` permanently firing and blinding financial alerting. Simultaneously, unrestricted pod egress allows any compromised `web`, `api`, or `worker` pod to reach cloud instance metadata endpoints (`169.254.169.254`), internal cluster services, or arbitrary external destinations for SSRF/exfiltration.
- **Recommendation**: Add a parameterized `monitoring_namespace` ingress NetworkPolicy permitting Prometheus to reach `api:8080` (and `worker:8081` if scraped), and add explicit `Egress` NetworkPolicies: `web` only to DNS and `api:8080`; `api`/`worker` only to DNS, PostgreSQL, configured HTTPS object storage/OTLP/provider endpoints, blocking link-local metadata (`169.254.169.254/32`) and private RFC1918 ranges other than PostgreSQL/internal services.

### 8. [HIGH] Broken Prometheus rule unit test: `kredit_backup_last_success_timestamp_seconds` missing from healthy-telemetry fixture

- **File**: `infra/monitoring/phase5-rules.test.yaml` (lines `99-126`)
- **Category**: `Monitoring & CI Correctness`
- **Evidence**: `infra/monitoring/prometheus-rules.yaml` line 24 includes `or absent(kredit_backup_last_success_timestamp_seconds)` in `KreditFinancialTelemetryMissing` (with `for: 5m`). In `infra/monitoring/phase5-rules.test.yaml` lines 99-126, the test `healthy complete financial telemetry` supplies only 19 series and omits `kredit_backup_last_success_timestamp_seconds`, yet line 122 asserts `{eval_time: 11m, alertname: KreditFinancialTelemetryMissing, exp_alerts: []}`. Because the metric is absent for the full 0m-11m window (> 5m hold), `KreditFinancialTelemetryMissing` fires at 11m. This regression was introduced in commit `18f799d` and was not fixed in `18f799d`..`dfc97d6`.
- **Impact**: `promtool test rules phase5-rules.test.yaml` fails on the committed repository state, breaking the `monitoring-rules` job in `.github/workflows/phase5-production-assurance.yml` whenever it runs and undermining trust in alert-rule verification.
- **Recommendation**: Add `{series: kredit_backup_last_success_timestamp_seconds, values: '0+0x12'}` (or a non-zero recent timestamp series) to `input_series` in `healthy complete financial telemetry` in `infra/monitoring/phase5-rules.test.yaml`, and also assert `exp_alerts: []` for `KreditBackupOverdue` with a fresh timestamp (plus run `promtool test rules` in `ci.yml` when `promtool` or Docker is available).

### 9. [MEDIUM] 12 of 17 `actions/checkout` steps leave `GITHUB_TOKEN` persisted in `.git/config`

- **File**: `.github/workflows/ci.yml` (lines `35-36`)
- **Category**: `CI/CD Security`
- **Evidence**: 12 of 17 `actions/checkout` steps omit `persist-credentials: false`: `.github/workflows/ci.yml:35`, `phase2-tenant-isolation.yml:50`, `phase3-financial-proof.yml:53,108`, `phase4-provider-verification.yml:40,58,95`, `phase5-production-assurance.yml:31,49,88`, `phase6-context-audit.yml:21`, and `product-audit.yml:18`. Only the five `audit-*.yml` workflows set `persist-credentials: false`.
- **Impact**: The runner leaves the workflow's `GITHUB_TOKEN` persisted inside `.git/config` throughout subsequent steps including `pnpm install`, `npm install`, `playwright install`, `go install`, `docker build`, and test execution, increasing the blast radius if any dependency script or test step is compromised.
- **Recommendation**: Add `with: { persist-credentials: false }` to all 12 remaining `actions/checkout` steps across `ci.yml`, `phase2-tenant-isolation.yml`, `phase3-financial-proof.yml`, `phase4-provider-verification.yml`, `phase5-production-assurance.yml`, `phase6-context-audit.yml`, and `product-audit.yml`.

### 10. [MEDIUM] CI path filters and triggers skip encrypted backup recovery, `main` pushes, and grant checks

- **File**: `.github/workflows/phase5-production-assurance.yml` (lines `3-18,117-143`)
- **Category**: `CI/CD Coverage Gaps`
- **Evidence**: (a) `.github/workflows/audit-behaviour.yml`, `audit-infrastructure.yml`, `audit-remediation.yml`, and `audit-security.yml` trigger only on `pull_request` (no `push: branches: [main]` or `workflow_dispatch`); (b) `phase5-production-assurance.yml` path filters (lines 6-17) omit `cmd/backup-r2/**`, `infra/systemd/**`, `infra/environments/**`, `go.mod`, and `go.sum`, and lines 117-143 exercise only unencrypted `scripts/backup.sh` — never `cmd/backup-r2` encryption or `restore-drill.sh`'s `.gz.age` decryption path; (c) `phase3-financial-proof.yml` path filters (lines 6-15) omit `db/migrations/**`, `infra/postgres/**`, `internal/db/**`, `internal/credit/**`, `internal/orders/**`, `internal/settlement/**`, and `internal/billing/**`; (d) `audit-behaviour.yml` omits `scripts/db-grant-check.sh` (only called in `ci.yml` via `scripts/ci.sh:51`).
- **Impact**: Direct pushes to `main` bypass Terraform validation and `trivy-fixture-test.sh`. Changes to encrypted backup code (`cmd/backup-r2`), systemd units, or Compose configs do not trigger Phase 5 assurance, and the production `.dump.gz.age` encrypt/decrypt restore path has zero end-to-end CI verification (meaning broken encryption or restore regressions can reach production undetected).
- **Recommendation**: Add `push: branches: [main]` and `workflow_dispatch` to the four `audit-*.yml` workflows; expand `phase5-production-assurance.yml` and `phase3-financial-proof.yml` path filters to cover all backup, migration, infra, and financial packages; add a synthetic age-keypair round-trip test covering `cmd/backup-r2` capture and `scripts/restore-drill.sh` `.gz.age` restoration in `phase5-production-assurance.yml`; and add `scripts/db-grant-check.sh` to `audit-behaviour.yml`.

### 11. [MEDIUM] `task test` runs `test:unit` and `test:integration` in parallel, racing on the shared database

- **File**: `Taskfile.yml` (lines `26-27`)
- **Category**: `Test Reliability & Concurrency`
- **Evidence**: `Taskfile.yml` lines 26-27 define `test: { deps: ['test:unit', 'test:integration', 'web:test'] }`. In Task v3, `deps` execute concurrently. Several PostgreSQL tests such as `internal/orders/audit_erp_postgres_test.go`, `internal/orders/audit_postgres_test.go`, and `internal/orders/audit_split_reversal_postgres_test.go` have no `//go:build integration` build tag, so `go test ./...` (`test:unit`) executes them against `DATABASE_URL` when set while `test:integration` simultaneously runs `cmd/seed` twice and `go test -p 1 -tags=integration ./...`.
- **Impact**: Running `task test` with `DATABASE_URL` configured causes concurrent mutations, fixture truncation/re-seeding races, and spurious failures between `test:unit` and `test:integration`.
- **Recommendation**: Change `test` in `Taskfile.yml` to run Go test stages sequentially using `cmds` (e.g., `task: test:unit`, then `task: test:integration`, then `task: web:test`), and gate PostgreSQL-dependent `TestAudit*` tests or run `go test -p 1` when a database URL is active.

### 12. [MEDIUM] Mutable image tags (`postgres:18`, `caddy:2.9-alpine`, `*:latest`) bypass supply-chain pin checks

- **File**: `infra/environments/docker-compose.prod.yml` (lines `11,52,67,160`)
- **Category**: `Supply Chain Pinning`
- **Evidence**: `scripts/supply-chain-pin-check.sh` inspects only `.github/workflows/*.yml` `uses:` and `infra/containers/Dockerfile.*` `FROM` lines. It misses unpinned images in `docker-compose.yml` (`postgres:18`, `minio/minio:latest`, `minio/mc:latest`, `axllent/mailpit:latest`), `infra/environments/docker-compose.prod.yml` (`postgres:18`, `caddy:2.9-alpine`), `phase5-production-assurance.yml:54,57` (`prom/prometheus:v3.14.0`) and `:97` (`postgres:18`), and 9 `services.postgres.image: postgres:18` entries across CI workflows. Additionally, `actions/setup-node@v4`, `pnpm/action-setup@v4`, `golang:1.26.10-alpine`, `node:24.20.0-alpine`, and `gcr.io/distroless/static-debian12:nonroot` remain tag-pinned (tracked in `docs/compliance/supply-chain-unpinned-baseline.txt`), and `ci.yml:44` runs `npm install --global @redocly/cli@2.51.2` without `--ignore-scripts` or a lockfile/integrity check.
- **Impact**: Mutable `:latest` and major/minor tags silently pull altered upstream images into CI and production deployments without a repository change or review, bypassing the repository's own supply-chain pinning ratchet. Unchecked global `npm install` runs transitive install scripts with full runner access.
- **Recommendation**: Pin all production, CI, and Dockerfile images by `@sha256:` digest (especially `postgres:18` and `caddy:2.9-alpine` in `docker-compose.prod.yml`, plus `prom/prometheus:v3.14.0` in `phase5-production-assurance.yml`), SHA-pin `actions/setup-node` and `pnpm/action-setup`, extend `scripts/supply-chain-pin-check.sh` to cover Compose files and workflow `services.*.image` / `docker run` references, and pass `--ignore-scripts` (or use a locked dev dependency) for `@redocly/cli`.

### 13. [MEDIUM] Kubernetes HPA fights `terraform apply` and `web`/`worker` lack PDBs, graceful drain, and anti-affinity

- **File**: `infra/environments/main.tf` (lines `44-123,201-285,346-382`)
- **Category**: `Kubernetes Reliability & Availability`
- **Evidence**: `infra/environments/main.tf` sets `replicas = var.api_replicas` on `kubernetes_deployment_v1.api` (line 51) alongside `kubernetes_horizontal_pod_autoscaler_v2.api` (lines 346-370) without `lifecycle { ignore_changes = [spec[0].replicas] }`. It defines `PodDisruptionBudget` only for `api` (lines 371-382), omitting PDBs for `web` and `worker`. `kubernetes_deployment_v1.web` (lines 201-285) lacks `strategy.rolling_update.max_unavailable = 0` and `termination_grace_period_seconds`, `api` probes (lines 95-106) lack `startup_probe` or `initial_delay_seconds`, and no Deployment configures pod anti-affinity or `topology_spread_constraints`.
- **Impact**: Every `terraform apply` resets HPA-scaled API replicas back to `var.api_replicas`, causing sudden capacity drops under load. Node drains or rolling deploys can drop `web` availability below 100% or prematurely restart slow-starting `api` pods before DB migrations/readiness checks finish, and all replicas can co-locate on a single node.
- **Recommendation**: Add `lifecycle { ignore_changes = [spec[0].replicas] }` to `kubernetes_deployment_v1.api`, add `PodDisruptionBudget` resources for `web` (and `worker` when `worker_replicas > 1`), configure `max_unavailable = 0` and `termination_grace_period_seconds = 30` on `web`, add a `startup_probe` (or `initial_delay_seconds`) to `api`, and add `topology_spread_constraints` across zones/nodes.

### 14. [MEDIUM] `api` and `worker` share identical full-secret bundles in Kubernetes and Compose, violating least privilege

- **File**: `infra/environments/main.tf` (lines `86-90,159-163`)
- **Category**: `Least Privilege & Secret Scoping`
- **Evidence**: In `infra/environments/main.tf`, both `kubernetes_deployment_v1.api` (lines 86-90) and `kubernetes_deployment_v1.worker` (lines 159-163) inject the entire `var.runtime_secret_name` via `env_from`, unlike `web` which uses a single `secret_key_ref` for `FRONTEND_PROXY_SIGNING_KEY` (lines 240-247). Similarly, `infra/environments/docker-compose.prod.yml` lines 103-105 and 138-140 mount the identical `.env.runtime` into both `api` and `worker`.
- **Impact**: The background `worker` process unnecessarily holds web-tier secrets such as `SESSION_SIGNING_KEY`, `FRONTEND_PROXY_SIGNING_KEY`, and `METRICS_SCRAPE_TOKEN`, expanding the blast radius if a worker job or dependency is compromised (for example, allowing forged user sessions or forged proxy client-IP signatures).
- **Recommendation**: Split runtime secrets into role-scoped secrets/env files (e.g., `api` gets `SESSION_SIGNING_KEY`, `FRONTEND_PROXY_SIGNING_KEY`, `METRICS_SCRAPE_TOKEN`; `worker` omits them and receives only DB, storage, encryption, and notification/provider credentials it actually uses).

### 15. [MEDIUM] Terraform variables lack validation for image digests, HTTPS endpoints, replica floors, and pull policy

- **File**: `infra/environments/variables.tf` (lines `19-69`)
- **Category**: `Infrastructure Validation & Supply Chain`
- **Evidence**: `infra/environments/variables.tf` lines 1-69 validate only `environment` (`staging`/`production`). `api_image`, `worker_image`, and `web_image` (lines 19-27) accept mutable tags; `public_base_url` (line 32) and `otel_endpoint` (line 67) accept `http://` URLs; `api_replicas` and `web_replicas` (lines 35-42) accept `0` or `1` (breaking `min_available = "50%"` zero-downtime assumptions); `image_pull_policy` (lines 28-31) accepts arbitrary strings.
- **Impact**: Misconfigured Terraform inputs can deploy mutable image tags, transmit `OBSERVABILITY_OTLP_TOKEN` and traces over plaintext HTTP, disable HA, or fail mid-apply at the Kubernetes API instead of during `terraform plan`.
- **Recommendation**: Add `validation` blocks requiring `@sha256:[a-f0-9]{64}` digests on `*_image`, `https://` prefixes on `public_base_url` and `otel_endpoint`, `>= 2` replicas in production for `api_replicas`/`web_replicas`, and `contains(["Always", "IfNotPresent", "Never"], var.image_pull_policy)`.

### 16. [MEDIUM] OTel Collector receiver lacks TLS/auth and privacy processor misses sensitive headers and token-bearing URLs

- **File**: `infra/monitoring/otel-collector.yaml` (lines `1-21`)
- **Category**: `Observability Security & Privacy`
- **Evidence**: `infra/monitoring/otel-collector.yaml` line 4 binds the OTLP HTTP receiver to `0.0.0.0:4318` without TLS or an authentication extension. Lines 8-12 (`attributes/privacy`) delete only `http.request.header.authorization`, `http.request.header.cookie`, and `db.statement`. It does not strip `http.response.header.set-cookie`, `http.request.header.x-kredit-client-signature`, `x-csrf-token`, `x-api-key`, webhook signature headers, or URL fields (`url.full`, `url.query`, `http.target`). Line 6 omits `spike_limit_mib`, lines 14-16 omit `sending_queue`/`retry_on_failure` and TLS verification constraints on `OBSERVABILITY_OTLP_ENDPOINT`, and no `health_check` extension is enabled.
- **Impact**: Any peer on the private network can inject forged telemetry or flood the collector (DoS). Sensitive cookies, CSRF/webhook secrets, or bearer-style URL tokens (such as `/pay/{token}`, `/receipt/{public_token}`, `/buyer-invitations/{token}`, `/c/{token}`) could be exported to the third-party OTLP backend if emitted by instrumented clients or middleware, creating a PII/credential leakage risk.
- **Recommendation**: Bind OTLP to a loopback/private interface with TLS and `bearertokenauth` (or mTLS), expand `attributes/privacy` to delete `set-cookie`, proxy/CSRF/webhook signature headers, and `url.query`/redact token path segments, configure `spike_limit_mib` (e.g., `64`) and bounded `sending_queue`/`retry_on_failure`, add a `health_check` extension, and ensure `OBSERVABILITY_OTLP_ENDPOINT` uses `https://` with TLS 1.2+.

### 17. [MEDIUM] Alert rules suffer stale p95 latency alerts, missing env/job scoping, and no direct worker-down alert

- **File**: `infra/monitoring/prometheus-rules.yaml` (lines `4-27`)
- **Category**: `Monitoring & Alerting Accuracy`
- **Evidence**: In `infra/monitoring/prometheus-rules.yaml`: (a) line 15 (`KreditHighRequestLatency`) queries `kredit_http_request_duration_milliseconds{quantile="0.95"} > 1000`, which reads `internal/observability/store.go` lines 62-66's fixed ring-like buffer of the last 1024-2048 requests rather than a time window; (b) line 10 (`KreditHighServerErrorRate`) and line 24 (`KreditFinancialTelemetryMissing`) omit `job`/`environment` label filters (comment on line 22 relies purely on operator separation); (c) line 5 (`KreditAPIUnavailable`) checks `up{job="kredit-api"}`, while no rule checks worker availability (`:8081/readyz`).
- **Impact**: During low traffic, a brief latency spike keeps p95 above 1s for hours until 1,024 new requests flush the buffer, causing prolonged false-positive pages. In any Prometheus scraping more than one environment, a healthy staging instance silences `absent(...)` for a broken production API and skews error-rate math. A crashed idle worker generates no direct downtime alert.
- **Recommendation**: Replace the sample-buffer summary with a time-windowed histogram (or reset/expire samples by timestamp), scope error-rate and `absent(...)` alerts by explicit environment/`job` matchers (or `on (env)` vector matching), and add a `KreditWorkerUnavailable` alert scraping `kredit-worker` `:8081/readyz` (and verifying recent heartbeats from `app.runtime_process_instances`).

### 18. [MEDIUM] `kredit-backup.service` lacks deploy-lock coordination, failure alerting, and systemd hardening

- **File**: `infra/systemd/kredit-backup.service` (lines `1-13`)
- **Category**: `Backup Operations & Concurrency`
- **Evidence**: `infra/systemd/kredit-backup.service` lines 1-13 run `/opt/kredit/bin/kredit-backup` as `root` with only `UMask=0077` and `TimeoutStartSec=45min`. There are no systemd sandboxing directives (`ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, `NoNewPrivileges=yes`, `ReadWritePaths=/opt/kredit/offsite-backups`, `CapabilityBoundingSet=`, `MemoryMax=`), no `OnFailure=` alerting hook, no `flock` coordination with `/opt/kredit/deploy.lock` used by `scripts/deploy-production.sh` line 66, and no explicit `BACKUP_POSTGRES_CONTAINER`/`BACKUP_POSTGRES_USER`/`BACKUP_POSTGRES_DB` configuration (relying on hardcoded defaults in `cmd/backup-r2/main.go` lines 59-61). `infra/systemd/kredit-backup.timer` line 5 has no `RandomizedDelaySec=`.
- **Impact**: If the backup binary or its Docker invocation fails, the only signal is `KreditBackupOverdue` firing 8 hours later (assuming Prometheus is up). If the 6-hour timer fires at `00/6:23:00 UTC` during a deployment cutover, `pg_dump` runs concurrently with forward-only migrations, risking failed or inconsistent snapshots. Unhardened root execution maximizes blast radius on binary compromise.
- **Recommendation**: Wrap `ExecStart` with `flock -n /opt/kredit/deploy.lock` (or retry/defer cleanly when a deploy is active), add `OnFailure=` pointing to a lightweight alert unit, pin `BACKUP_POSTGRES_CONTAINER`/`USER`/`DB` in `.env.backup`, and apply compatible systemd hardening (`NoNewPrivileges=yes`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, `ReadWritePaths=/opt/kredit/offsite-backups`, `RestrictRealtime=yes`, `MemoryMax=`).

### 19. [LOW] Workflow hygiene gaps: missing timeouts/concurrency, duplicated gosec exclusions, inline `${{ }}`, floating runners

- **File**: `.github/workflows/product-audit.yml` (lines `41-46`)
- **Category**: `CI/CD Hygiene & Maintainability`
- **Evidence**: Four workflows (5 jobs) omit `timeout-minutes` (`.github/workflows/ci.yml:17-19`, `phase2-tenant-isolation.yml:29-30`, `phase3-financial-proof.yml:27-28,82`, `phase6-context-audit.yml:18-19`), defaulting to 360 minutes. `audit-infrastructure.yml` and `phase6-context-audit.yml` omit `concurrency` cancellation. `product-audit.yml:45` interpolates `${{ github.event.pull_request.head.sha || github.sha }}` directly inside a shell `run:` block instead of via `env:`. `audit-security.yml:54` duplicates `GOSEC_PATH_EXCLUSIONS` verbatim from `scripts/security.sh:66`. Fourteen CI jobs still use floating `runs-on: ubuntu-latest` (unlike `ci.yml`, `phase3-financial-proof.yml:83`, and `product-audit.yml:15`, which pin `ubuntu-24.04`).
- **Impact**: Hung jobs consume up to 6 hours of runner time; future edits to gosec exclusions can silently drift between `scripts/security.sh` and `audit-security.yml`; inline `${{ ... }}` in `run:` is a bad practice pattern even though SHAs are hex; floating `ubuntu-latest` can silently break CI when GitHub promotes the image (as already happened with Ubuntu 26.04 and Playwright).
- **Recommendation**: Set explicit `timeout-minutes` on every job, add `concurrency` groups to `audit-infrastructure.yml` and `phase6-context-audit.yml`, pass `CANDIDATE_COMMIT` via `env:` in `product-audit.yml`, source `GOSEC_PATH_EXCLUSIONS` from one shared file across `scripts/security.sh` and `audit-security.yml`, and pin `runs-on: ubuntu-24.04` consistently.

### 20. [LOW] Missing high-leverage Go linters, expiring `osv-scanner.toml` waivers, deprecated ESLint 9, and minor Compose/Task hygiene

- **File**: `.golangci.yml` (lines `1-19`)
- **Category**: `Tooling, Dependencies & Hygiene`
- **Evidence**: (a) `.golangci.yml` lines 6-12 explicitly enable `errcheck`, `govet`, `ineffassign`, `staticcheck`, and `unused`, which are already enabled by `default: standard`, while omitting high-value financial/reliability linters (`bodyclose`, `sqlclosecheck`, `rowserrcheck`, `noctx`, `contextcheck`, `errorlint`, `durationcheck`, `nilerr`). (b) `pnpm-lock.yaml` resolves deprecated `eslint@9.39.5` ("This version is no longer supported") and two `esbuild` versions (`0.28.1` via override for Vite, `0.28.2` for `@sveltejs/adapter-vercel`). (c) `osv-scanner.toml` carries three `ignoreUntil = 2027-01-31` exemptions (verified currently unreachable in `web/src/`: no `use:enhance`, no catch-all routes, `prerender = false`, literal `cache-control`), expiring in ~37 days from `2026-12-25`. (d) `Taskfile.yml` lines 3-5 declare unused `GO` and `PNPM` vars. (e) `docker-compose.yml` relies on implicit `minioadmin` defaults in `api`/`worker` (lines 112, 141), waits for `provider-simulator: service_started` in `api` (line 133) vs `service_healthy` in `worker` (line 159), and omits `security_opt`/`cap_drop`/`read_only`. (f) `infra/environments/backend.hcl.example` does not note enabling R2 bucket versioning or client-side state encryption.
- **Impact**: Resource leaks (unclosed HTTP bodies/SQL rows, unchecked `rows.Err()`), missing request contexts, and broken error-wrapping comparisons are not caught by `golangci-lint`. On `2027-01-31`, `osv-scanner` will abruptly fail CI until the SvelteKit/deepmerge advisories are re-reviewed or upgraded. Minor local dev Compose drift can mask startup-ordering bugs.
- **Recommendation**: Enable `bodyclose`, `sqlclosecheck`, `rowserrcheck`, `noctx`, `contextcheck`, `errorlint`, `durationcheck`, and `nilerr` in `.golangci.yml`; plan SvelteKit 3 / ESLint 10 migration before `osv-scanner.toml` exemptions expire on `2027-01-31`; unify `esbuild` override range if desired; remove unused `Taskfile.yml` vars; make `docker-compose.yml` explicit and consistent (`service_healthy`, `cap_drop`, `no-new-privileges`); and note R2 bucket versioning and state-encryption best practices in `backend.hcl.example`.

### 21. [LOW] API and worker images bundle all admin binaries; container and environment READMEs contradict the build

- **File**: `infra/containers/Dockerfile.api` (lines `22-45`)
- **Category**: `Container Minimization & Docs`
- **Evidence**: In `infra/containers/Dockerfile.api`, `runtime-base` (lines 22-30) copies `kredit-api`, `kredit-worker`, `kredit-migrate`, `kredit-reconcile`, and `db/migrations` into every runtime image (`api` and `worker`). Lines 43-44 additionally copy `/app/kredit-backup` into the `api` image solely so `scripts/install-backup-schedule.sh` can `docker cp` it to the host. `infra/containers/README.md` lines 6-13 state that `/app/kredit-provider-simulator` can be invoked by overriding the entrypoint on the `api` target (contradicting `Dockerfile.api` lines 55-65 which isolate it in `--target simulator`), omit `/app/kredit-backup`, and retain stale text (lines 15-17) about waiting "until every domain aggregate is PostgreSQL-backed." `infra/environments/README.md` line 11 refers to validated variables "documented in `README.md`", which `README.md` no longer documents.
- **Impact**: The internet-facing `api` container carries unnecessary administrative binaries (`kredit-migrate`, `kredit-reconcile`, `kredit-worker`, `kredit-backup`) and raw SQL migrations, slightly increasing attack utility after any RCE and bloating image size. Contradictory README instructions waste operator time during deployments and incident response.
- **Recommendation**: Give each target (`api`, `worker`, `migrate`, `reconcile`, `backup`) its own minimal distroless stage containing only the binary (and `db/migrations` for `migrate`) that it needs. Update `infra/containers/README.md` to match the actual targets and binaries, and update `infra/environments/README.md` to point to `internal/config/config.go` and `.env.example` / `env.runtime.example`.

### 22. [LOW] Dead/misnamed env vars (`TIMEZONE`, `CURRENCY`, `MONEY_UNIT`, `ORIGIN`) and template drift vs `config.go`

- **File**: `infra/environments/env.runtime.example` (lines `6,10-12,59`)
- **Category**: `Configuration Drift & Docs`
- **Evidence**: `infra/environments/env.runtime.example` sets `TIMEZONE=Africa/Lagos` (line 10) while `internal/config/config.go:174` reads `BUSINESS_TIMEZONE`; sets `CURRENCY=NGN` and `MONEY_UNIT=kobo` (lines 11-12) which `config.go:175-176` hardcodes and ignores; sets `ORIGIN=https://kredit.ng` (line 6) which is a SvelteKit `adapter-node` var unused by API/worker; and defaults `ADMIN_SURFACES=all` (line 59) instead of guiding pilots to a minimal list (though allowed as an explicit choice in `docs/operations/admin-surface-enablement.md`). `.env.example` omits `OFF_PLATFORM_PAYMENT_CLAIMS_ENABLED`, `SETTLEMENT_*`, `BUSINESS_TIMEZONE`, `MONO_ACCOUNT_NAME`, and `IDENTITY_ADAPTER`, while `env.runtime.example` omits `COLLECTION_NOTICE_MIN_HOURS`, `DEEMED_ACCEPTANCE_MIN_HOURS`, `METRICS_SCRAPE_TOKEN`, and `DOCUMENT_SCANNER_*`.
- **Impact**: Operators following `env.runtime.example` can edit `TIMEZONE` expecting business-day cutoffs to change with zero effect, overlook `METRICS_SCRAPE_TOKEN`/`DOCUMENT_SCANNER_*`/`OFF_PLATFORM_PAYMENT_CLAIMS_ENABLED` during production setup, or leave all ~20 privileged `/api/v1/ops/` surfaces enabled by default on a limited pilot.
- **Recommendation**: Rename `TIMEZONE` to `BUSINESS_TIMEZONE` (or remove it), remove dead `CURRENCY`, `MONEY_UNIT`, and `ORIGIN` entries from `env.runtime.example`, document `OFF_PLATFORM_PAYMENT_CLAIMS_ENABLED`, `SETTLEMENT_*`, `METRICS_SCRAPE_TOKEN`, `DOCUMENT_SCANNER_*`, `COLLECTION_NOTICE_MIN_HOURS`, and `DEEMED_ACCEPTANCE_MIN_HOURS` consistently across `.env.example` and `env.runtime.example`, and consider adding an explicit commented pilot `ADMIN_SURFACES` template.

## World-Class Recommendations

- Move to digest-pinned, minimal, single-binary distroless images (`api`, `worker`, `migrate`, `reconcile`, `backup`) built with explicit `COPY` lists (no `COPY . .`) and automated Renovate/Dependabot digest bumps for Dockerfiles, Compose files, Terraform providers, and GitHub Actions; expand `scripts/supply-chain-pin-check.sh` to cover every image reference repo-wide.
- Add automated disaster-recovery CI in `phase5-production-assurance.yml` that runs the real `cmd/backup-r2` age-encryption path (using an ephemeral test age keypair and local HTTPS S3 fixture) and decrypts/restores via `scripts/restore-drill.sh`, plus schedule periodic automated offsite restore drills and verify WAL/PITR if RPO < 6h is required.
- Unify production edge and container hardening: enforce Cloudflare Authenticated Origin Pulls (mTLS) plus Cloudflare-only UFW ingress on the VPS, move `role-init` credentials off process argv into a dedicated production SQL bootstrap, split API vs worker secrets in both Compose and Kubernetes, and add `cap_drop: [ALL]`, `no-new-privileges`, `read_only`, and explicit memory/CPU limits to `docker-compose.prod.yml` so Postgres can never be OOM-killed by application workloads.
- Upgrade observability from fixed-buffer summaries to true time-windowed Prometheus histograms, add direct `worker` readiness + heartbeat alerts, isolate alert queries by `job`/`env` labels, add strict OTel Collector auth/TLS/PII-redaction (including token-bearing URL paths), and gate `promtool test rules` in `ci.yml` on every commit so monitoring regressions like the broken `phase5-rules.test.yaml` cannot land silently.
- Harden Kubernetes deployment manifests to production-grade readiness: set `ADDRESS_HEADER`/`XFF_DEPTH` and `proxy-body-size`, allow Prometheus ingress via NetworkPolicy, add deny-by-default Egress policies blocking metadata endpoints, protect HPA with `ignore_changes`, add `web`/`worker` PDBs and topology spread constraints, enforce `@sha256:` image digests and `https://` URLs via Terraform variable validations, and enable R2 bucket versioning + encrypted remote state.
- Consolidate CI gates with `persist-credentials: false` on all checkouts, explicit `timeout-minutes` and `concurrency`, pinned `ubuntu-24.04` runners, shared `gosec` exclusion config, sequential DB test execution in `Taskfile.yml`, and expand `.golangci.yml` with `bodyclose`, `sqlclosecheck`, `rowserrcheck`, `noctx`, `contextcheck`, `errorlint`, `durationcheck`, and `nilerr`.

## Files Assigned

- `.dockerignore`
- `.env.example`
- `.github/workflows/audit-behaviour.yml`
- `.github/workflows/audit-infrastructure.yml`
- `.github/workflows/audit-remediation.yml`
- `.github/workflows/audit-security.yml`
- `.github/workflows/audit-storage-boundaries.yml`
- `.github/workflows/ci.yml`
- `.github/workflows/phase2-tenant-isolation.yml`
- `.github/workflows/phase3-financial-proof.yml`
- `.github/workflows/phase4-provider-verification.yml`
- `.github/workflows/phase5-production-assurance.yml`
- `.github/workflows/phase6-context-audit.yml`
- `.github/workflows/product-audit.yml`
- `.gitignore`
- `.go-version`
- `.golangci.yml`
- `.node-version`
- `.pnpm-version`
- `Taskfile.yml`
- `docker-compose.yml`
- `go.mod`
- `go.sum`
- `infra/containers/.gitkeep`
- `infra/containers/Dockerfile.api`
- `infra/containers/Dockerfile.web`
- `infra/containers/README.md`
- `infra/environments/.gitkeep`
- `infra/environments/.terraform.lock.hcl`
- `infra/environments/Caddyfile.prod`
- `infra/environments/README.md`
- `infra/environments/backend.hcl.example`
- `infra/environments/backend.tf`
- `infra/environments/docker-compose.prod.yml`
- `infra/environments/env.backup.example`
- `infra/environments/env.production.example`
- `infra/environments/env.release`
- `infra/environments/env.runtime.example`
- `infra/environments/main.tf`
- `infra/environments/outputs.tf`
- `infra/environments/variables.tf`
- `infra/environments/versions.tf`
- `infra/monitoring/.gitkeep`
- `infra/monitoring/README.md`
- `infra/monitoring/otel-collector.yaml`
- `infra/monitoring/phase5-rules.test.yaml`
- `infra/monitoring/prometheus-rules.yaml`
- `infra/systemd/kredit-backup.service`
- `infra/systemd/kredit-backup.timer`
- `osv-scanner.toml`
- `package.json`
- `pnpm-lock.yaml`
- `pnpm-workspace.yaml`
- `trivy-secret.yaml`
