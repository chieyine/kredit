# Audit Shard: `01_cmd_all`

- **Wave**: 1
- **Base commit**: `dfc97d6`
- **Files in shard**: 20 (2464 lines)
- **Files inspected**: 20
- **Findings**: 20 (critical: 0, high: 3, medium: 8, low: 9)

## Summary

Completed a file-by-file audit of all 20 files in shard `01_cmd_all` at commit `dfc97d6` (verifying recent fixes in `18f799d`..`dfc97d6` so none are re-reported, including migration 220's `backup_runs` `.age` constraint update, `backup-r2` age encryption and `backupEvidence`, `configcheck` WhatsApp resolution, and `provider-simulator` `/collections/by-reference`). Found 3 high, 8 medium, and 8 low issues (19 total) across startup gating, seed safety, background-job poison pills and DB amplification, backup verification/scalability, outbox lease stranding, immutable audit PII, reconcile/migrate timeouts and locking, release-gate completeness, graceful shutdown signal handling, observability attribution, and test coverage. No critical exploitable RCE/auth-bypass or SQL-injection vulnerability was found within `cmd/` itself (all `backup-r2` docker/psql arguments are strictly regex-validated without a shell; `bootstrap-owner` locks and enforces fresh AAL2 MFA; API/worker open pools via `db.OpenAsRole`).

## Findings

### 1. [HIGH] Demo seed guard relies on defaulted APP_ENV and allows accidental seeding of non-development databases

- **File**: `cmd/seed/main.go` (lines `24-56`)
- **Category**: `Security & Data Integrity / Operational Safety`
- **Evidence**: cmd/seed/main.go:25-31 calls `config.Load()` and then checks `if cfg.Environment != "development"`. In internal/config/config.go:138, `loadEnvironment` defaults an unset `APP_ENV` to `"development"`. Lines 32-54 then open `DATABASE_DIRECT_URL` or `DATABASE_URL` with `pgxpool.New` (no host validation, no runtime timeouts, no transaction wrapper around `Ensure` + `seedSQL`) and execute `db/seeds/001_demo.sql`.
- **Impact**: Running `DATABASE_URL=<prod-url> go run ./cmd/seed` (or `DATABASE_DIRECT_URL=<prod-url>`) with `APP_ENV` omitted silently passes the guard and writes synthetic verified users, active mandates, trade lines, ledger transactions/postings, recognized payments, and processed webhook records (and executes `DELETE FROM app.credit_aggregate_snapshots`) into the target database.
- **Recommendation**: Require an explicit `strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) == "development"` check before calling `config.Load()`, reject non-loopback/non-local database hosts unless an explicit dev-seed confirmation flag is provided, bind a `signal.NotifyContext` timeout, and execute policy initialization plus seed SQL atomically inside a single transaction via `db.Open`.

### 2. [HIGH] Worker skips DurableDomainReady() startup gate and ignores policy validation failures

- **File**: `cmd/worker/main.go` (lines `100-110`)
- **Category**: `Financial & Policy Safety / Reliability`
- **Evidence**: cmd/worker/main.go:108-110 checks only `if len(runtime.ProviderFailures) > 0`, whereas cmd/api/main.go:68-70 checks `if (cfg.Environment == "production" || cfg.Environment == "staging") && !runtime.DurableDomainReady()`. In internal/web/runtime.go:128-133, `DurableDomainReady()` requires `r.policyInitializationError == nil`, populated by `policies.ValidateStartup(context.Background())` (internal/web/runtime.go:462; internal/businesspolicy/store.go:348-377).
- **Impact**: In staging or production, if an active or scheduled business policy exceeds tightened deployment approval limits (or policy initialization fails), the API refuses to start while the worker starts normally and continues executing autonomous collections, credit activations, and maintenance jobs against the violating or unverified policy.
- **Recommendation**: Mirror cmd/api/main.go by blocking worker startup in production and staging when `!runtime.DurableDomainReady()`, so tightened policy/approval limits cannot be bypassed by background processing.

### 3. [HIGH] Infinite document-scan retry and dead-letter loop when DocumentScanner is nil

- **File**: `cmd/worker/main.go` (lines `136-145, 299-311`)
- **Category**: `Reliability / Background Jobs`
- **Evidence**: Production config allows running without a document scanner (internal/config/config.go:494-496), leaving `runtime.DocumentScanner == nil` (internal/web/runtime.go:788-794, which also drops `NewWebhookScanner` errors without adding to `ProviderFailures`). `enqueuePendingDocuments` (cmd/worker/main.go:299-311) calls `runtime.Documents.PendingScanIDs(ctx, 100)` every 30s without checking `runtime.DocumentScanner != nil`, while the `Document` handler (cmd/worker/main.go:138-145) returns `errors.New("document scanner is not configured")` before calling `Documents.Scan`, so `app.documents.scan_attempts` is never incremented (internal/documents/scanner.go:103). Because `DocumentArgs.InsertOpts()` uses `unfinishedOnly()` (internal/jobs/client.go:118), exhausted jobs are re-enqueued indefinitely after discarding.
- **Impact**: Any completed upload remaining in `scan_state='PENDING'` when the scanner is disabled or misconfigured triggers an infinite retry and dead-letter storm every 30 seconds, polluting `app.job_dead_letters` and firing discarded-job alerts continuously.
- **Recommendation**: Skip enqueueing in `enqueuePendingDocuments` (with a throttled warning log) and omit registering the `Document` worker when `runtime.DocumentScanner == nil`. Record `NewWebhookScanner` construction errors in `runtime.ProviderFailures` when scanner env vars are partially or invalidly configured.

### 4. [MEDIUM] Encrypted R2 backup skips pg_restore integrity check before recording success and pruning

- **File**: `cmd/backup-r2/main.go` (lines `76-86, 118-129`)
- **Category**: `Reliability / Backup Integrity`
- **Evidence**: cmd/backup-r2/main.go:76-86 pipes `docker exec ... pg_dump --format=custom` straight through `gzip` and `age.Encrypt`, then uploads to R2, inserts into `app.backup_runs`, and calls `pruneBackups`. Unlike scripts/backup.sh:24-25, it never validates the dump archive with `pg_restore --list` and `pg_restore --file=/dev/null` before encrypting, uploading, recording success, and pruning older local archives.
- **Impact**: A truncated or malformed custom-format dump that exits 0 would be encrypted (rendering server-side post-encryption checks impossible because only the public key is on-host), uploaded to R2, recorded as a valid backup in `app.backup_runs` (suppressing `KreditBackupOverdue`), and allow retention to delete older valid local backups.
- **Recommendation**: Validate the dump stream before encrypting (for example by capturing to an owner-only 0600 temp file inside the pinned 0700 root with guaranteed removal via defer, verifying with `pg_restore --list` and `pg_restore --file=/dev/null`, and then compressing/encrypting), or validate against an off-host automated restore drill before marking the backup verified.

### 5. [MEDIUM] backup-r2 uses single-shot PutObject (5 GiB limit) and fixed 5-minute upload timeout

- **File**: `cmd/backup-r2/main.go` (lines `90, 103-116`)
- **Category**: `Reliability / Scalability`
- **Evidence**: cmd/backup-r2/main.go:90 applies a fixed `5 * time.Minute` `uploadCtx` regardless of archive size, and lines 106-111 use single-shot `store.PutObject` instead of multipart upload. When upload fails, `pruneBackups` is skipped (lines 110, 127). Also `PutObject` stores `sha256` only in custom `Metadata` rather than passing `ChecksumSHA256` for server-side transit verification.
- **Impact**: Once the encrypted compressed dump exceeds Cloudflare R2's 5 GiB single-`PutObject` limit or takes longer than 5 minutes to upload, every 6-hour backup fails permanently, `KreditBackupOverdue` fires, and unpruned local archives accumulate every 6 hours until disk exhaustion.
- **Recommendation**: Use AWS SDK v2 S3 multipart upload (`feature/s3/manager.Uploader`) with bounded part size/concurrency, derive or configure the upload timeout proportionally to archive size, and pass `ChecksumSHA256` (base64 digest) or verify the uploaded object checksum/size before recording `app.backup_runs`.

### 6. [MEDIUM] bootstrap-owner writes raw platform-owner email/phone PII into immutable audit_events metadata

- **File**: `cmd/bootstrap-owner/main.go` (lines `98-107`)
- **Category**: `Privacy / Security & RLS`
- **Evidence**: cmd/bootstrap-owner/main.go:98-102 inserts `organization_id = NULL` and `metadata = jsonb_build_object('identifier', $2::text, 'reason', $3::text)` into immutable append-only `app.audit_events`, and line 107 prints `normID` to stdout. The RLS policy `audit_tenant_isolation` (db/migrations/002_milestone1_auth_org.sql:159-161) permits `SELECT` on rows with `organization_id IS NULL` under any tenant context, and `app.admin_audit_directory` (db/migrations/120_admin_read_projections.sql:16-18) returns full `metadata` to `compliance_reviewer`.
- **Impact**: The platform owner's raw email or phone login identifier is permanently persisted in an immutable audit table (violating data minimization and complicating contact-change/erasure requests) and readable at the database RLS layer whenever `organization_id IS NULL`, even though `actor_user_id` and `resource_id` already identify the user UUID.
- **Recommendation**: Remove the raw `identifier` from `app.audit_events.metadata` (keep only `reason` or a non-reversible fingerprint if strictly required) and from stdout output, and tighten `audit_tenant_isolation` so `organization_id IS NULL` rows are readable only through explicitly authorized platform-admin functions.

### 7. [MEDIUM] configcheck --stored omits schema, worker DB, policy, and provider checks and accepts positional typos or dev APP_ENV

- **File**: `cmd/configcheck/main.go` (lines `19-61`)
- **Category**: `Release Gates / Configuration Validation`
- **Evidence**: scripts/release-certify.sh:61 invokes `go run ./cmd/configcheck --stored` as the production runtime configuration gate. In cmd/configcheck/main.go:20, `flag.Parse()` does not reject `flag.NArg() > 0` (e.g., `configcheck stored` silently skips `--stored`). Lines 29-33 allow `APP_ENV` to default to `"development"` (skipping production-only checks in internal/readiness/readiness.go:61-86), yet line 59 prints `"production configuration accepted for <env>..."`. Lines 38-55 omit `database.CheckSchema`, `database.CheckPersistenceContract`, `cfg.RiverDatabaseURL` verification as `kredit_worker`, `businesspolicy.ValidateStartup`, and `web.NewRuntimeWithDB` provider-failure/durability checks.
- **Impact**: Release certification can report success even when the worker database URL/role is broken, schema migrations are behind/ahead, saved provider adapters fail initialization, or an active policy violates deployment limits; a missing `--` flag prefix or unset `APP_ENV` yields a misleading `"production configuration accepted"` output.
- **Recommendation**: Reject unexpected positional arguments (`flag.NArg() > 0`), require `cfg.Environment == "production"` unless an explicit non-production mode flag is passed (and print the actual environment accurately), and in `--stored` mode also verify `CheckSchema`, `CheckPersistenceContract`, `RiverDatabaseURL` (`kredit_worker`), `businesspolicy.ValidateStartup`, and zero `runtime.ProviderFailures` / `DurableDomainReady()`.

### 8. [MEDIUM] migrate lacks timeouts, signal handling, and goose locking, and checks DB options only after goose.Up

- **File**: `cmd/migrate/main.go` (lines `63-119`)
- **Category**: `Reliability / Migrations`
- **Evidence**: cmd/migrate/main.go:76-80 applies a 30s timeout only to `PingContext`. Subsequent calls to `goose.Down` (line 86), `runtimeRoleBootstrap` (line 96), `goose.Up` (line 99), `dbpool` (line 102), and `rivermigrate.Migrate` (line 111) run without `signal.NotifyContext` or context deadlines, and `goose.Up` uses no PostgreSQL advisory/session locker. In addition, line 70 uses `sql.Open("pgx", databaseURL)` (which does not reject `options`/`PGOPTIONS`), whereas `dbpool` on line 102 calls `db.Open`, which rejects `options`/`PGOPTIONS` (internal/db/runtime_guards.go:24).
- **Impact**: A contended table lock or stalled network after initial ping hangs deploy migrations indefinitely; concurrent invocations can race `goose.Up` (notably around `NO TRANSACTION` index migration 221); and a URL containing `options` can apply app migrations and then fail before River `jobs` migrations run.
- **Recommendation**: Attach `signal.NotifyContext` and explicit timeouts (plus sensible `lock_timeout` for non-concurrent DDL) to all migration steps, validate/reject `options`/`PGOPTIONS` before `goose.Up`, trim `databaseURL`, and configure a goose session advisory lock (`goose.WithSessionLocker` / provider) so concurrent runs serialize cleanly.

### 9. [MEDIUM] reconcile's 10-minute timeout is defeated by OpenAsRole's default 30-second statement_timeout

- **File**: `cmd/reconcile/main.go` (lines `29-58`)
- **Category**: `Reliability / Financial Operations`
- **Evidence**: cmd/reconcile/main.go:29 sets `reconcileTimeout = 10 * time.Minute`, then calls `db.OpenAsRole(ctx, databaseURL, "kredit_worker")` (line 38). `configureRuntimeTimeouts` (internal/db/runtime_guards.go:27-35) enforces `statement_timeout = 30000` (30s) by default unless `DATABASE_STATEMENT_TIMEOUT_MS` is set. `ledger.Reconcile` (internal/ledger/reconcile.go:36-46) executes one full-table `GROUP BY` over `ledger.transactions` and `ledger.postings` and scans `SUM(debit)`/`SUM(credit)` into `int64`. Also `cmd/reconcile/main.go` lacks `signal.NotifyContext`.
- **Impact**: Once the full-table reconciliation query exceeds 30 seconds, scheduled runs fail with SQLSTATE `57014` (`statement_timeout`) long before the 10-minute `reconcileTimeout`, exiting 1 unless operators explicitly override `DATABASE_STATEMENT_TIMEOUT_MS`. Cumulative totals scanned into `int64` also risk overflow above `math.MaxInt64` kobo (~₦92.2 trillion).
- **Recommendation**: Set an explicit, bounded `statement_timeout` appropriate for reconciliation (below `reconcileTimeout`, without disabling timeouts), wire `signal.NotifyContext`, and scan cumulative debit/credit totals as `numeric`/text or `math/big` (plus optionally run `app.financial_discrepancies` checks beyond double-entry balance).

### 10. [MEDIUM] Outbox reconciliation enqueueing triggers unbounded full-table ledger scans under bursts

- **File**: `cmd/worker/main.go` (lines `167-172`)
- **Category**: `Reliability / Database Performance`
- **Evidence**: cmd/worker/main.go:171 enqueues `jobs.ReconciliationArgs{Operation: jobs.OpReconcileLedger, ResourceID: event.AggregateType + ":" + event.AggregateID}` for every non-notification outbox event. In internal/jobs/client.go:344-358, `ReconciliationWorker.Work` ignores `job.Args.ResourceID` and runs a full-table `GROUP BY` across all `ledger.transactions` and `ledger.postings` on up to 4 concurrent workers (`QueueReconciliation: {MaxWorkers: 4}`, client.go:520), duplicating the 5-minute scheduled `ledger_reconciliation` job (main.go:185-187).
- **Impact**: Because unique-job deduplication (`unfinishedOnly()`) keys on `ByArgs: true`, distinct `ResourceID` values bypass coalescing. A burst of N financial outbox events schedules N concurrent full-table ledger scans, amplifying database CPU/I/O load and delaying real money-movement queries.
- **Recommendation**: Either omit `ResourceID` when enqueueing `OpReconcileLedger` so River coalesces concurrent bursts into a single queued full scan, or implement targeted single-transaction/single-aggregate reconciliation when `ResourceID` is set and reserve the full scan for the periodic job.

### 11. [MEDIUM] Outbox batch of 100 sequential events in a 30s budget strands claimed rows for 10 minutes on timeout

- **File**: `cmd/worker/main.go` (lines `188-190`)
- **Category**: `Reliability / Concurrency`
- **Evidence**: cmd/worker/main.go:188-190 runs `outbox` every 2s with a 30s budget calling `dispatcher.DispatchOnce(ctx, 100)`. In internal/outbox/store.go:88-137, `Claim` sets a 10-minute `processing` lease on all 100 rows upfront. In internal/outbox/dispatcher.go:46-63, `MarkPublished` and `MarkFailed` use the caller's `ctx` (the 30s `runCtx`), so if `runCtx` expires mid-batch, remaining rows fail to release and stay stuck in `processing` for 10 minutes.
- **Impact**: Under slow database or notification-enqueue bursts, a single 30s timeout strands up to 99 outbox events (including pre-debit and payment notices) for 10 minutes and trips `workerSchedule.Ready()` after 34s (`2*interval + budget`), causing readiness flapping.
- **Recommendation**: Use a smaller outbox batch (e.g., 20-25 events) with per-event sub-timeouts, and update `internal/outbox/dispatcher.go` to execute `MarkPublished`/`MarkFailed` (and release unattempted claimed rows on context cancellation) with a short `context.WithoutCancel(ctx)` cleanup context.

### 12. [LOW] API self-healthcheck hardcodes port 8080 with no readiness mode; minor bootstrap-owner CLI hygiene gaps

- **File**: `cmd/api/main.go` (lines `21, 117-143`)
- **Category**: `Operational Hygiene / Consistency`
- **Evidence**: cmd/api/main.go:21 hardcodes `selfHealthcheckURL = "http://127.0.0.1:8080/api/v1/healthz"`. While fixed loopback prevents SSRF (and docker-compose.prod.yml pins `API_ADDR: :8080`), any deployment changing `API_ADDR` breaks `-healthcheck`, and unlike `cmd/worker/main.go:291` (which probes `/readyz`), `cmd/api` exposes no `-readycheck` flag. Also note `cmd/bootstrap-owner/main.go:20, 53, 81-87`: passing `-identifier` puts PII in process args (env var is safer), `pgxpool.New` omits runtime timeouts, and `ON CONFLICT ... DO UPDATE SET reason = EXCLUDED.reason` leaves any pre-existing expiring `platform_admin` row's `expires_at` unchanged.
- **Impact**: Minor operational fragility when running the API binary on a non-8080 local port and inconsistent healthcheck/bootstrap-owner hardening.
- **Recommendation**: Keep the loopback host fixed while documenting port 8080 as immutable for `-healthcheck` (or safely parsing only a validated numeric port from `API_ADDR` for loopback), add an optional `-readycheck` flag for readiness probes, and prefer `OWNER_BOOTSTRAP_IDENTIFIER` env input + `db.Open` timeouts + `expires_at = NULL` upsert check in `cmd/bootstrap-owner`.

### 13. [LOW] WatchConnections calls signal stop() directly, restoring hard-exit signal behavior before shutdown drain

- **File**: `cmd/api/main.go` (lines `35, 84-93`)
- **Category**: `Reliability / Graceful Shutdown`
- **Evidence**: Both cmd/api/main.go:89 and cmd/worker/main.go:209 pass `stop` (from `signal.NotifyContext`) directly as the `restart` callback to `config.WatchConnections`. On auto-apply config drift, internal/config/watch_connections.go:94 calls `stop()`, which simultaneously cancels `ctx` AND unregisters OS signal interception (restoring default immediate-exit behavior), and its defer writes `state='stopped'` to `app.runtime_process_instances` before `server.Shutdown` / `schedule.Stop` / `jobClient.Stop` finish draining.
- **Impact**: If a `SIGTERM` arrives while the API or worker is draining in-flight HTTP requests or River jobs after an auto-apply config restart, the process terminates abruptly mid-drain instead of finishing shutdown. The instance registry also marks the process `stopped` while it is still serving/draining.
- **Recommendation**: Introduce a child `appCtx, requestRestart := context.WithCancel(sigCtx)` for server/worker/watcher lifecycles and pass `requestRestart` to `WatchConnections`, keeping `defer stop()` registered until exit. (Same fix applies to cmd/worker/main.go:74, 205-211.)

### 14. [LOW] backup-r2 lacks root UID ownership check on backup dir, self-validated backupEvidence SQL, and explicit AWS config

- **File**: `cmd/backup-r2/archive.go` (lines `38-60, 212-214`)
- **Category**: `Security Hardening / Defense in Depth`
- **Evidence**: infra/systemd/kredit-backup.service runs `kredit-backup` as `root`, yet `openBackupRoot` (cmd/backup-r2/archive.go:41-52) calls `os.MkdirAll` (which follows parent symlinks) and checks `IsDir()` and `Perm()&0077 == 0` without verifying the directory owner UID matches `os.Geteuid()`. `backupEvidence` (archive.go:212-214) uses `fmt.Sprintf` to construct SQL without validating its arguments locally (safe today only because `main.go` generates `name` and hex `checksum`). `main.go:95-98` calls `awsconfig.LoadDefaultConfig` (reads ambient AWS env/files/IMDS), line 109 hardcodes `"environment": "production"`, and `infra/environments/env.backup.example` omits `BACKUP_POSTGRES_CONTAINER`/`USER`/`DB`.
- **Impact**: Defense-in-depth exposure if `-local-dir` is pointed under a symlinked parent or non-root `0700` directory while executing as root, if `backupEvidence` is reused with unvalidated inputs, or if ambient AWS config interferes with R2 uploads.
- **Recommendation**: Verify `stat.Uid == uint32(os.Geteuid())` (and optionally reject symlinked parent path components) in `openBackupRoot`, validate `backupName`/hex format inside `backupEvidence` (or pass values via `psql -v` / bound input), construct an explicit `aws.Config` without `LoadDefaultConfig` ambient discovery, and make `environment` metadata configurable.

### 15. [LOW] runtime_roles.sql does not detect pre-existing privileged role drift before migrations grant privileges

- **File**: `cmd/migrate/runtime_roles.sql` (lines `5-15`)
- **Category**: `Security Hardening / Role Governance`
- **Evidence**: cmd/migrate/runtime_roles.sql:8-13 only runs `CREATE ROLE ...` inside `IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = ...)`. Unlike infra/postgres/roles.sql:23-29, it does not fail if pre-existing `kredit_app` or `kredit_worker` roles have drifted to `LOGIN`, `SUPERUSER`, `CREATEDB`, `CREATEROLE`, `REPLICATION`, or `BYPASSRLS`.
- **Impact**: If runtime role drift exists prior to running migrations, migrations execute and grant function privileges to over-privileged roles before `role-init` runs `infra/postgres/roles.sql` to catch the drift.
- **Recommendation**: Include the same role-drift assertion from `infra/postgres/roles.sql:23-29` inside `cmd/migrate/runtime_roles.sql` so migrations fail fast before granting privileges to drifted roles.

### 16. [LOW] provider-simulator lacks production refusal, context-aware timeout sleep, and strict scenario/ID hygiene

- **File**: `cmd/provider-simulator/main.go` (lines `35-39, 83-84, 120, 183, 200, 361, 395-398`)
- **Category**: `Security & Reliability / Dev Tooling`
- **Evidence**: cmd/provider-simulator/main.go:35-39 has no `APP_ENV=production` refusal guard and no graceful shutdown. `scenario()` (line 361) calls `time.Sleep(1500 * time.Millisecond)` ignoring `r.Context().Done()`. `createVerification` (line 83) hashes `fmt.Sprint(input)` instead of canonical JSON; lines 84 and 120 accept arbitrary unvalidated scenario strings as `state`; `restoreMandate` (line 183) derives IDs from `RFC3339Nano` without idempotency keys; `createCollection`/`createMandate` check `== ""` without trimming whitespace; `runSelfHealthcheck` (lines 395-398, same in cmd/worker/main.go:286-289) rewrites only leading `:` addresses.
- **Impact**: If accidentally launched with `APP_ENV=production`, the simulator binds all interfaces (`:8090`) and serves mock responses; cancelled timeout requests keep goroutines blocked for 1.5s; and subtle ID/scenario edge cases weaken contract-test fidelity.
- **Recommendation**: Refuse startup when `APP_ENV=production`, add `signal.NotifyContext` shutdown, replace `time.Sleep` with a context-aware timer, serialize verification inputs via `json.Marshal` for `stableID`, allowlist verification/mandate scenarios, trim IDs/references, and use `net.SplitHostPort` in self-healthcheck helpers.

### 17. [LOW] Operational CLI entrypoints and scheduler lack targeted automated tests

- **File**: `cmd/reconcile/main_test.go` (lines `1-27`)
- **Category**: `Testing & Verification`
- **Evidence**: No test files exist for `cmd/migrate` or `cmd/worker/scheduler.go` or `cmd/backup-r2/main.go`. `cmd/backup-r2/archive_test.go:226-232` checks only the literal SQL text string rather than executing it against `app.backup_runs`'s CHECK constraint. `cmd/bootstrap-owner/main_test.go` tests only `eligibleOwner` (not `run()`). `cmd/configcheck/main_test.go` omits `--stored`, positional args, and non-prod `APP_ENV`. `cmd/reconcile/main_test.go:8` has a stale message `"missing DATABASE_URL"` while testing `RIVER_DATABASE_URL` and never tests exit codes 0/1/2. `cmd/seed/main_test.go` only checks that `001_demo.sql` is non-empty.
- **Impact**: Critical operational paths (migrations, backup orchestration & DB constraint compatibility, scheduler readiness/panic recovery, owner bootstrap idempotency, seed safety gate, configcheck `--stored`, reconcile exit codes) lack automated regression coverage.
- **Recommendation**: Add focused unit and integration tests for `cmd/worker/scheduler.go` (overlap, panic recovery, backoff, `Ready()`, `Stop()`), `cmd/migrate` (flags, rollback guard, `options` rejection, locking), `cmd/backup-r2` (integration insert against `app.backup_runs` plus `runBackup` error/retention ordering), `cmd/seed` (unset `APP_ENV` and remote host refusal), `cmd/configcheck` (`--stored` and positional arg rejection), `cmd/bootstrap-owner` (`run()` one-shot/audit/governance), and `cmd/reconcile` (exit codes 0/1/2 and accurate test messaging).

### 18. [LOW] Worker emits OpenTelemetry spans mislabeled as service kredit-api

- **File**: `cmd/worker/main.go` (lines `100-107`)
- **Category**: `Observability`
- **Evidence**: cmd/worker/main.go:100 constructs runtime dependencies via `web.NewRuntimeWithDB(cfg, database)`. Inside internal/web/runtime.go:500, `observability.NewTracer(context.Background(), cfg.OTelEndpoint, "kredit-api")` hardcodes `"kredit-api"` as the OTel `service.name` (and silently drops initialization errors).
- **Impact**: All background worker River job spans emitted via `TelemetryMiddleware` are mislabeled as `kredit-api`, obscuring latency/error attribution between API and worker processes.
- **Recommendation**: Parameterize the OpenTelemetry service name in `web.NewRuntimeWithDB` (passing `"kredit-worker"` from `cmd/worker/main.go` and honoring `OTEL_SERVICE_NAME`) and log tracer initialization failures.

### 19. [LOW] Worker shutdown timeout uses cancelJobs + second Stop instead of StopAndCancel, and notification loop double-logs

- **File**: `cmd/worker/main.go` (lines `155-166, 244-261`)
- **Category**: `Reliability / Concurrency & Logging`
- **Evidence**: In cmd/worker/main.go:155-166, after `jobClient.Stop(shutdownCtx)` times out, the defer calls `cancelJobs()` and then calls `jobClient.Stop(cleanupCtx)` again. Per River's `Client.Stop` contract, `StopAndCancel(ctx)` is the API that cancels active job contexts and waits for completion; calling `Stop` again after cancelling `jobCtx` is redundant/unsupported. Additionally, `enqueueDueNotifications` (lines 244-261) logs errors that `scheduler.go:63` logs again and continues looping through remaining channels even when `ctx.Err() != nil`.
- **Impact**: During a slow worker drain, timeout recovery does not follow River's documented hard-cancel shutdown path; notification outages generate duplicate error log entries and unnecessary cancelled-context calls.
- **Recommendation**: Replace the post-timeout `cancelJobs()` + second `Stop` with `jobClient.StopAndCancel(cleanupCtx)`, short-circuit `enqueueDueNotifications` on `ctx.Err()`, and let the scheduler handle error logging once.

### 20. [LOW] Scheduler ticker causes zero-backoff retries after slow failures; critical collections task couples unrelated jobs

- **File**: `cmd/worker/scheduler.go` (lines `42-70, 95-113`)
- **Category**: `Reliability / Availability`
- **Evidence**: cmd/worker/scheduler.go:42, 67-70 uses a fixed `time.NewTicker(task.interval)`. When a run exceeds `task.interval` and fails (e.g., `outbox` budget 30s vs interval 2s; `notifications` budget 90s vs interval 30s), the buffered tick triggers the next attempt immediately with zero pause. Separately, cmd/worker/main.go:182 marks `collections` as `critical: true`, while `internal/web/collection_jobs.go:41-47` returns joined errors from non-collection work (`EnqueueReminders`, `referrals.Refresh`, `RefreshFinancialReviews`).
- **Impact**: Slow failing activities retry back-to-back with zero backoff, adding pressure during database or provider outages; unrelated failures in referral refreshes or customer reminders can flip worker `/readyz` to 503 after 2m45s.
- **Recommendation**: Switch to `time.NewTimer` reset after each pass (with bounded failure backoff) and split non-collection refreshes out of the `critical: true` `collections` task.

## World-Class Recommendations

- Unify startup/configcheck/worker preflight checks behind a single shared `internal/preflight` package covering `CheckSchema`, `CheckPersistenceContract`, `kredit_app` and `kredit_worker` role checks, `businesspolicy.ValidateStartup`, `DurableDomainReady()`, provider initialization, and `readiness.EvaluateWith` so `api`, `worker`, and `configcheck --stored` enforce identical invariants with zero drift.
- Replace direct `docker exec` PostgreSQL shelling in `cmd/backup-r2` with a least-privilege sidecar/container backup runner (or dedicated non-superuser backup role plus restricted evidence-recording RPC function), add multipart R2 uploads with SHA-256 verification and pre-encryption `pg_restore` verification, and schedule automated isolated restore drills that decrypt, restore, fingerprint-compare, and publish verifiable metrics.
- Harden `cmd/worker` scheduling and outbox execution: separate critical money/outbox lanes from best-effort analytics/reminder tasks, add jittered exponential backoff on task failures, decouple per-event cleanup contexts (`context.WithoutCancel`) from batch timeouts in `outbox.Dispatcher`, coalesce `OpReconcileLedger` jobs instead of scanning the full ledger per outbox event, and label worker OTel traces as `kredit-worker`.
- Add deterministic migration and CLI safety guardrails: serialize `goose` migrations with a PostgreSQL advisory session lock and explicit `signal.NotifyContext`/timeouts, require explicit `APP_ENV=development` plus loopback-host checks (or confirmation token) in `cmd/seed`, and enforce role-drift assertions inside `cmd/migrate/runtime_roles.sql`.
- Emit `platform_owner.bootstrapped` without raw email/phone PII (referencing UUIDs and keyed fingerprints if needed), add process-level integration tests against the real migrated PostgreSQL schema for `cmd/backup-r2`, `cmd/bootstrap-owner`, `cmd/migrate`, `cmd/reconcile`, `cmd/seed`, and `cmd/worker/scheduler.go`, and wire `cmd/reconcile` to check `app.financial_discrepancies` in addition to double-entry journal balance.

## Files Assigned

- `cmd/api/main.go`
- `cmd/api/main_test.go`
- `cmd/backup-r2/archive.go`
- `cmd/backup-r2/archive_test.go`
- `cmd/backup-r2/main.go`
- `cmd/bootstrap-owner/main.go`
- `cmd/bootstrap-owner/main_test.go`
- `cmd/configcheck/main.go`
- `cmd/configcheck/main_test.go`
- `cmd/migrate/main.go`
- `cmd/migrate/runtime_roles.sql`
- `cmd/provider-simulator/main.go`
- `cmd/provider-simulator/main_test.go`
- `cmd/reconcile/main.go`
- `cmd/reconcile/main_test.go`
- `cmd/seed/main.go`
- `cmd/seed/main_test.go`
- `cmd/worker/main.go`
- `cmd/worker/main_test.go`
- `cmd/worker/scheduler.go`
