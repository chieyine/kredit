# Batch 04 — Backend Reliability, Concurrency, Jobs & Observability

- **Scope**: Go concurrency, transaction boundaries, River background jobs, outbox/idempotency, error handling, context/timeouts, and observability.
- **Total findings**: 127 (`critical`: 0, `high`: 18, `medium`: 69, `low`: 40)

## Findings

### 1. [HIGH] Worker skips DurableDomainReady() startup gate and ignores policy validation failures

- [x] **Status**: fixed (`cmd/worker/main.go` blocks startup in production and staging when `!runtime.DurableDomainReady()`)
- **Shard**: `01_cmd_all`
- **File**: `cmd/worker/main.go` (lines `100-110`)
- **Category**: `Financial & Policy Safety / Reliability`
- **Evidence**: cmd/worker/main.go:108-110 checks only `if len(runtime.ProviderFailures) > 0`, whereas cmd/api/main.go:68-70 checks `if (cfg.Environment == "production" || cfg.Environment == "staging") && !runtime.DurableDomainReady()`. In internal/web/runtime.go:128-133, `DurableDomainReady()` requires `r.policyInitializationError == nil`, populated by `policies.ValidateStartup(context.Background())` (internal/web/runtime.go:462; internal/businesspolicy/store.go:348-377).
- **Impact**: In staging or production, if an active or scheduled business policy exceeds tightened deployment approval limits (or policy initialization fails), the API refuses to start while the worker starts normally and continues executing autonomous collections, credit activations, and maintenance jobs against the violating or unverified policy.
- **Recommendation**: Mirror cmd/api/main.go by blocking worker startup in production and staging when `!runtime.DurableDomainReady()`, so tightened policy/approval limits cannot be bypassed by background processing.

### 2. [HIGH] Infinite document-scan retry and dead-letter loop when DocumentScanner is nil

- [x] **Status**: fixed (`cmd/worker/main.go` returns early from `enqueuePendingDocuments` when `runtime.DocumentScanner == nil`)
- **Shard**: `01_cmd_all`
- **File**: `cmd/worker/main.go` (lines `136-145, 299-311`)
- **Category**: `Reliability / Background Jobs`
- **Evidence**: Production config allows running without a document scanner (internal/config/config.go:494-496), leaving `runtime.DocumentScanner == nil` (internal/web/runtime.go:788-794, which also drops `NewWebhookScanner` errors without adding to `ProviderFailures`). `enqueuePendingDocuments` (cmd/worker/main.go:299-311) calls `runtime.Documents.PendingScanIDs(ctx, 100)` every 30s without checking `runtime.DocumentScanner != nil`, while the `Document` handler (cmd/worker/main.go:138-145) returns `errors.New("document scanner is not configured")` before calling `Documents.Scan`, so `app.documents.scan_attempts` is never incremented (internal/documents/scanner.go:103). Because `DocumentArgs.InsertOpts()` uses `unfinishedOnly()` (internal/jobs/client.go:118), exhausted jobs are re-enqueued indefinitely after discarding.
- **Impact**: Any completed upload remaining in `scan_state='PENDING'` when the scanner is disabled or misconfigured triggers an infinite retry and dead-letter storm every 30 seconds, polluting `app.job_dead_letters` and firing discarded-job alerts continuously.
- **Recommendation**: Skip enqueueing in `enqueuePendingDocuments` (with a throttled warning log) and omit registering the `Document` worker when `runtime.DocumentScanner == nil`. Record `NewWebhookScanner` construction errors in `runtime.ProviderFailures` when scanner env vars are partially or invalidly configured.

### 3. [HIGH] Separation-of-duties collapse in platform RBAC (PlatformApprover, PlatformAdministrator, PlatformComplianceReviewer)

- [x] **Status**: partially fixed (`internal/access/roles.go` removes `PermissionManagePolicies`/`PermissionAdminFinancial` from `PlatformApprover` and `PermissionProviderOperations` from `PlatformComplianceReviewer`; tests expanded in `admin_roles_test.go`)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/access/roles.go` (lines `76-104`)
- **Category**: `Access Control & Separation of Duties`
- **Evidence**: In internal/access/roles.go: (1) PlatformApprover is granted both PermissionApproveChanges (line 94) and maker/mutator permissions PermissionManagePolicies (line 92) and PermissionAdminFinancial (line 98). (2) PlatformAdministrator is granted every non-owner permission (lines 76-103), including PermissionManagePolicies, PermissionApproveChanges, PermissionAdminFinancial, PermissionManageAccess (including granting/revoking platform_admin and access_administrator via internal/platformops/store.go:500,546), PermissionBreakGlass, PermissionOperateCollections, PermissionSuspendAccounts, PermissionRecoverAccounts, PermissionReviewPrivacy, PermissionReviewCompliance, PermissionReviewDisputes, PermissionManageCases, PermissionOperateJobs, PermissionProviderOperations, and PermissionSupportSearch. (3) PlatformComplianceReviewer is granted PermissionProviderOperations (line 85), even though internal/access/admin_roles_test.go:22-28 asserts compliance cannot execute operational commands; across internal/providers/bankdebit/recovery.go:20,49,81, internal/mandates/recovery.go:25,57, internal/mandates/routing.go:111, internal/buyers/verification_recovery.go:26,58,88, and internal/platformops/financial_review.go:87, PermissionProviderOperations authorizes executing bank-debit, mandate, verification, and financial-review recovery actions.
- **Impact**: Collapses maker-checker and least-privilege boundaries: a single PlatformApprover can modify and approve policies or financial administration changes, any PlatformAdministrator can unilaterally exercise every operational, IAM, compliance, and break-glass privilege, and a compliance reviewer can execute operational provider/bank-debit recovery commands rather than remaining independent read/review only.
- **Recommendation**: Remove PermissionManagePolicies and PermissionAdminFinancial from PlatformApprover so approvers are strictly checkers. Split PlatformAdministrator privileges so break-glass, IAM administration, financial execution, and approval require distinct assignments or time-boxed audited break-glass sessions. Move operational provider/mandate/bank-debit recovery commands off PlatformComplianceReviewer to a dedicated operations role. Expand admin_roles_test.go to assert every maker/checker exclusion and compliance exclusion including PermissionProviderOperations.

### 4. [HIGH] Lock-order inversion deadlock between StepUpSession and CompleteRecovery on app.mfa_methods and app.sessions

- [x] **Status**: fixed (`internal/auth/postgres.go` and `internal/usercontrol/store.go` lock users, MFA methods and sessions in one order. No test races the two paths)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/auth/postgres.go` (lines `572-621`)
- **Category**: `Concurrency & Deadlock`
- **Evidence**: auth.PostgresStore.StepUpSession locks app.users FOR SHARE (line 572), then app.sessions FOR UPDATE (line 577), then app.mfa_methods FOR UPDATE (line 585), then updates app.mfa_methods (line 616) and app.sessions (line 619). Conversely, usercontrol.Store.CompleteRecovery updates app.account_recovery_requests (line 436), then updates app.mfa_methods (line 444), and then updates app.sessions (line 447), without locking app.users first.
- **Impact**: Concurrent TOTP step-up and account-recovery completion for the same user acquire row locks on app.mfa_methods and app.sessions in opposite orders, causing PostgreSQL deadlock (40P01) aborts on security-critical authentication and recovery transactions.
- **Recommendation**: Standardize a single canonical lock acquisition order across auth and usercontrol (e.g., app.users FOR SHARE -> app.mfa_methods FOR UPDATE -> app.sessions FOR UPDATE -> app.account_recovery_codes), locking rows explicitly in that order in both StepUpSession and CompleteRecovery (also add a concurrent integration test covering both racing paths).

### 5. [HIGH] Outbound HTTPS provider calls execute inside open DB transactions holding FOR UPDATE locks

- [x] **Status**: fixed (`internal/billing/authorized.go` and `bank.go` call providers with no open transaction, then recheck the row before saving)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/billing/authorized.go` (lines `211-255, 394-415, 485-503, 530-550`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: External HTTP provider calls execute inside open PostgreSQL transactions holding FOR UPDATE row locks and authority locks: internal/billing/authorized.go lines 230 & 252 (Review holds FOR UPDATE on fee_authorizations and LockPlatformAuthority), line 409 (issueAndCollect holds FOR UPDATE on fee_authorizations), line 495 (reconcile holds FOR UPDATE OF d on fee_debits), line 544 (Resume holds FOR UPDATE on fee_authorizations and lockFeeOwner); internal/billing/bank.go lines 185 & 213 (ReviewDebit holds FOR UPDATE OF d and LockPlatformAuthority). Meanwhile internal/db/runtime_guards.go:38 sets idle_in_transaction_session_timeout to 30000ms and internal/billing/connector.go:32 sets HTTP timeout to 25s.
- **Impact**: Slow or stalled provider responses block concurrent API requests, pauses, and admin operations behind row/authority locks for up to 25s (exceeding lock_timeout of 5s for waiters), exhaust the DB pool under load, and risk PostgreSQL killing the session at idle_in_transaction_session_timeout (30s) before local state is saved after a provider call.
- **Recommendation**: Split each workflow into three phases: (1) short tx to lock/validate and read immutable parameters (or transition to a pending/checking state), then commit/rollback; (2) perform the outbound HTTP call with no open DB transaction; (3) short tx to re-verify row state/version (optimistic guard) and commit the result. Apply the same split to internal/billing/bank.go:173-216.

### 6. [HIGH] FeeService.Notice holds a nested DB transaction across HTTP reconcile and marks review_required too late

- [x] **Status**: fixed (`internal/billing/authorized.go` saves the review flag first and reconciles outside the transaction)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/billing/authorized.go` (lines `572-604`)
- **Category**: `Financial Correctness & Concurrency`
- **Evidence**: In internal/billing/authorized.go:572-604, FeeService.Notice starts tx (line 572), keeps it open while calling s.reconcile(ctx, org, *debit) (line 585), which opens a second transaction and performs an outbound HTTPS call (ReadFeeDebit, 25s timeout in connector.go:32). Only after s.reconcile commits independently does Notice execute UPDATE app.fee_debits SET review_required=true WHERE id=$1::uuid (line 596).
- **Impact**: 1) If s.reconcile fails during a dispute or reversal webhook (e.g., provider outage), Notice returns early and rolls back tx without setting review_required=true, leaving a disputed debit eligible for new debits, manual receipts, and DSA commissions (app.dsa_facts filters NOT d.review_required). 2) If s.reconcile succeeds, it commits state='succeeded' before review_required=true is committed, creating a race window. 3) Holding an outer DB connection while acquiring a second connection inside reconcile causes self-deadlock/pool exhaustion under concurrent webhook deliveries.
- **Recommendation**: Validate the authorization and commit review_required=true (scoped with AND organization_id=$2::uuid) in its own short transaction first, release the connection, then call s.reconcile without holding an outer transaction. Append the notification outbox event in a final short transaction or inside the appropriate committed state transition.

### 7. [HIGH] SignalWebhook and ProcessWebhook share one unnamespaced, unbounded events deduplication set

- [x] **Status**: partially fixed (`internal/collections/engine.go` namespaces `e.events` by `signal:<attemptID>:<eventID>` and `webhook:<attemptID>:<eventID>`; bounded eviction remains)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/engine.go` (lines `488, 507, 563, 573, 587, 601, 651, 666`)
- **Category**: `Reliability & Concurrency / Webhook Deduplication`
- **Evidence**: SignalWebhook (engine.go:488) writes event.EventID to the exact same e.events map that ProcessWebhook (engine.go:507) uses to skip already-processed financial events, even though SignalWebhook intentionally makes no financial, identity, or settlement updates. e.events is keyed only by raw event.EventID (not scoped by provider or attemptID). In PostgresEngine, persistedCollection.Events (postgres.go:268, 298-315, 404-411) serializes every event ID ever observed—including every Reconcile SHA-256 digest (engine.go:727), every SignalWebhook ID, and synthetic 'provider-event-<id>' IDs generated during reserveProvider (engine.go:449)—into a single JSONB blob rewritten on every mutate.
- **Impact**: Any event ID previously received via SignalWebhook causes a subsequent ProcessWebhook call with that ID to be silently dropped without recording payment or failure state. Cross-provider/cross-attempt event ID reuse collides in the in-memory Engine (and across attempts on one obligation in PostgresEngine). Unbounded Events growth causes escalating JSONB/WAL/memory overhead on every obligation mutation.
- **Recommendation**: Maintain separate deduplication sets for signal callbacks vs processed financial events, namespace keys by (provider, event_id) (or (provider, attempt_id, event_id)), and persist deduplication keys in an indexed table (such as app.collection_provider_events with UNIQUE(provider, event_id)) instead of an unbounded JSONB array inside app.collection_aggregate_snapshots.

### 8. [HIGH] Two-connection pool deadlock and non-atomic split-brain commit between mutate and payments.RecordContext

- [x] **Status**: fixed (`internal/collections/postgres.go` records the payment inside the collection transaction)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/engine.go` (lines `623-635`)
- **Category**: `Financial & Ledger Correctness / Concurrency`
- **Evidence**: PostgresEngine.mutate (postgres.go:323) begins tx (connection #1) and holds pg_try_advisory_xact_lock(hashtextextended($1,73421)) (:349). Inside mutate, Engine.ProcessWebhook (engine.go:631) calls e.payments.RecordContext(ctx, ...), which calls s.pool.Begin(ctx) (internal/payments/postgres.go:46, connection #2) and commits independently (:54) before mutate writes app.collection_aggregate_snapshots (:409), runs syncCollectionTx (:412), and commits tx1 (:434).
- **Impact**: (1) Pool exhaustion deadlock whenever MaxConns==1 or concurrent collection mutations equal pool.MaxConns, because every caller holds connection #1 and waits for connection #2. (2) Split-brain state if tx1 fails/rolls back after tx2 commits (DB error, syncCollectionTx failure, context cancel, crash): payment, ledger postings, fees, schedule allocations, and payment.recognized outbox event are permanently committed while the attempt remains PENDING/SUBMITTED/UNKNOWN and the reservation remains PROCESSING, creating collection_payment discrepancies until reconciled.
- **Recommendation**: Add a transaction-scoped payment hook (leveraging the existing payments.PostgresStore.RecordTx at internal/payments/postgres.go:72) so PostgresEngine.ProcessWebhook records the payment, ledger postings, fees, snapshot, attempt row, reservation release, and outbox events inside the single mutate transaction on one database connection.

### 9. [HIGH] ResilientProvider trips circuit breaker on ErrNotSubmitted, caller cancellations, and ApprovedAdapter local errors

- [x] **Status**: partially fixed (`internal/collections/resilient.go` skips `p.failure` on `ErrNotSubmitted` and `context.Canceled` in `Submit`; remaining paths tracked)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/resilient.go` (lines `87-98, 116-134, 181-188, 231-254`)
- **Category**: `Reliability & Availability / Circuit Breaker`
- **Evidence**: ResilientProvider.Submit (resilient.go:93) calls p.failure(generation, err) on every error from p.inner.Submit, including ErrNotSubmitted returned by ApprovedAdapter.gate (adapter.go:87, e.g., pilot limit exceeded or disabled approval) and by provider pre-flight checks (flutterwave.go:226-239, monnify.go:292, mono.go:244, paystack.go:169), as well as caller context.Canceled. ResilientProvider.Cancel (resilient.go:129) likewise counts ApprovedAdapter's local policy error ('collection cancellation is not approved', adapter.go:99) as a transport failure. In ResilientProvider.GetByReference (resilient.go:232-250), the guard against missing ReferenceLookupProvider is bypassed whenever ApprovedAdapter is wrapped inside ResilientProvider (the exact production wiring in internal/web/runtime.go:855,870), because ApprovedAdapter itself implements GetByReference (adapter.go:139) and returns 'provider reference lookup is unavailable' (:149) for empty CollectionReference, triggering p.lookupFailure -> p.failure. Also allow() sets halfOpenProbe=true (:185) without a defer cleanup if p.inner panics.
- **Impact**: Three obligations exceeding PilotLimitKobo, three misconfigured seller splits or expired mandates, three cancelled HTTP requests, three unapproved cancellations, or three reference lookups lacking CollectionReference open the circuit breaker and halt collections for every buyer on that provider. A panic inside p.inner during a half-open probe permanently wedges the breaker open.
- **Recommendation**: Exclude errors.Is(err, ErrNotSubmitted), caller-initiated context.Canceled, and typed local approval/capability errors from p.failure(). Unwrap wrappers (or add a capability check) before deciding whether ReferenceLookupProvider is supported in GetByReference. Clear halfOpenProbe in a defer guard on panic before re-panicking (or record a failure).

### 10. [HIGH] Inverted lock order between recordReceiptTransaction and persistViewAs risks deadlocks

- [x] **Status**: fixed (`internal/credit/postgres.go` locks the sale before its snapshot. No test races the two paths)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/postgres.go` (lines `461, 493, 505`)
- **Category**: `Concurrency & Deadlock Risk`
- **Evidence**: In `internal/credit/postgres.go:461`, `recordReceiptTransaction` acquires `FOR UPDATE` on `app.credit_aggregate_snapshots` first, then calls `INSERT INTO app.system_acceptances` (whose trigger `guard_system_acceptance` in `db/migrations/112_system_acceptance_evidence.sql:76` locks `app.credit_requests FOR UPDATE`) and `syncNormalizedCreditWithEvidence` (line 505, which upserts/updates `app.credit_requests`). By contrast, `persistViewAs` (`internal/credit/postgres_persistence.go:61-68`) and `db.UpdateObligationBalanceTx` (`internal/db/schedule_adjustment.go:116-123`) update/lock `app.credit_requests` first and `app.credit_aggregate_snapshots` second.
- **Impact**: Concurrent buyer receipt confirmation or worker `AutoActivateMatured` racing against another credit-request mutation can deadlock (PostgreSQL SQLSTATE `40P01`) because row locks are acquired in opposite order.
- **Recommendation**: Establish a single canonical lock order across all credit mutations: lock `app.credit_requests` (`FOR UPDATE`) before `app.credit_aggregate_snapshots` (`FOR UPDATE`). In `recordReceiptTransaction`, lock the `app.credit_requests` row (matching `supplier_organization_id` and `buyer_business_id`) first, then lock and reload the snapshot row, and ensure `syncNormalizedCreditWithEvidence` preserves that order.

### 11. [HIGH] Dispute Open and AddEvidence overwrite tenant and actor RLS context from input parameters

- [x] **Status**: fixed (`internal/disputes/postgres.go` uses only the signed-in identity; `app.lock_buyer_dispute_obligation` in migration 229 covers buyers)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/disputes/postgres.go` (lines `37-55, 81-96, 118`)
- **Category**: `tenant_isolation`
- **Evidence**: In internal/disputes/postgres.go:37-43, Open discovers `supplierID` via a query or accepts `input.SupplierOrganizationID`, then overwrites `ctx = db.WithTenantContext(ctx, input.OpenedBy, supplierID)` before calling `db.SetObligationContext` (line 50). In internal/web/credit_dispute_handlers.go:66, buyer requests pass `v.Request.SupplierOrganizationID`, causing a buyer session to run the transaction with the supplier's `app.current_organization_id`. Similarly, AddEvidence (internal/disputes/postgres.go:88) blindly executes `set_config('app.current_user_id', $1, true)` with caller-supplied `submittedBy`, and Decide (line 118) switches `ctx` into `dispute.SupplierOrganizationID`.
- **Impact**: Any direct/internal caller of Open or AddEvidence bypasses RLS tenant and actor boundaries: Open grants supplier org scope without verifying membership or buyer relationship against `s.ctx`, and AddEvidence neutralizes the DB trigger `guard_dispute_document_evidence` (migration 127) `NEW.submitted_by IS DISTINCT FROM app.current_user_id()` check because it sets the session user ID to the caller-supplied `submittedBy`.
- **Recommendation**: Never derive or overwrite `app.current_user_id` or `app.current_organization_id` from input parameters or target rows. Require `db.TenantFromContext(s.ctx)` and assert `identity.UserID` equals `OpenedBy`/`submittedBy`/`ReviewerID`. Use a narrow SECURITY DEFINER lock function (matching `app.lock_buyer_payment_claim` in migration 210/213) for buyer dispute creation and evidence submission so buyer requests never adopt supplier org scope.

### 12. [HIGH] River default 1m JobTimeout truncates 2m webhook budget and 43 workers oversubscribe default 20-conn pool

- [x] **Status**: fixed (`internal/jobs/client.go` sets a 3 minute job limit and sizes workers to the connection pool)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/jobs/client.go` (lines `437, 516-530`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: In internal/jobs/client.go:516-530, NewClientWithHandlers configures River queues totaling 43 concurrent workers (1+8+12+4+12+4+2) without setting river.Config.JobTimeout. River v0.22.0 applies JobTimeoutDefault = 1 * time.Minute (river@v0.22.0/client.go:46,386), silently capping ProviderWebhookWorker's context.WithTimeout(ctx, 2*time.Minute) at line 437. Meanwhile internal/db/postgres.go:46 defaults DATABASE_MAX_CONNS to 20.
- **Impact**: Slow webhook reconciliations are abruptly cancelled at 60s instead of the intended 120s, causing avoidable retries and webhook inbox churn. Under burst load, 43 concurrent workers plus River internal pollers/leader and the periodic outbox loop contend for a default pool of 20 connections, triggering acquire timeouts and cascading job failures.
- **Recommendation**: Set JobTimeout explicitly on river.Config (e.g., 3 * time.Minute) so it exceeds ProviderWebhookWorker's 2m budget while remaining inside the 5m inbox lease, and either size DATABASE_MAX_CONNS above total worker concurrency plus River/scheduler overhead in worker startup or lower queue MaxWorkers to match the pool budget.

### 13. [HIGH] Mandate reuse misses ends_at > now() and GetMandate can reactivate locally Paused mandates

- [x] **Status**: partially fixed (`internal/mandates/provider.go` now enforces `ends_at > now()` on mandate reuse; `GetMandate` paused guard remaining)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/mandates/provider.go` (lines `147, 272-315`)
- **Category**: `Financial & Ledger Correctness / Reliability`
- **Evidence**: (1) In `PostgresProvider.CreateAuthorizationSession` (internal/mandates/provider.go:147), reuse queries `state IN ('active','pending') ... AND (ends_at IS NULL OR ends_at >= $5)` without checking `ends_at > now()` (so if `input.RequiredUntil` is zero or in the past, an already-expired mandate not yet transitioned by background sweep is reused) and omits `buyer_subject_type='business'`. (2) In `GetMandate` (lines 296-315), only local `Cancelled`/`Expired` are protected from remote overwrite; a locally `Paused` mandate without `CancellationRequested` (e.g., paused by webhook) is reactivated if a stale `Active` remote lookup completes. (3) `GetMandate` does not verify `remoteMandate.ProviderID == providerID`, swallows `json.Unmarshal` error on `metadata` (line 293), and skips `ends_at` expiry check when `p.remote == nil` (lines 272-277).
- **Impact**: New credit obligations can be bound to an already-expired mandate if `RequiredUntil` is unset, and an in-flight stale `GetMandate` lookup can overwrite a `Paused` block back to `Active` and permit unwanted debits. A misbehaving remote adapter returning a different `ProviderID` can also mutate the wrong local mandate row.
- **Recommendation**: Add `AND buyer_subject_type='business' AND (ends_at IS NULL OR ends_at > now())` to mandate reuse and validate live columns instead of returning raw `metadata` JSON. In `GetMandate`, enforce `remoteMandate.ProviderID == providerID`, validate `remoteMandate.Status` against known enum values, prevent stale lookups from clearing a local `Paused` state without explicit unpause verification, return JSON unmarshal errors, and enforce `ends_at <= now()` expiry even when `p.remote == nil`.

### 14. [HIGH] RestoreAuthorization lacks a durable intent fence and allows silent mandate ceiling increases

- [x] **Status**: partially fixed (`internal/mandates/provider.go` caps `restored.AmountCeiling` to `previous.AmountCeiling`; durable intent fence remains)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/mandates/provider.go` (lines `408-451`)
- **Category**: `Financial & Ledger Correctness / Reliability`
- **Evidence**: `PostgresProvider.RestoreAuthorization` (internal/mandates/provider.go:408-451) calls `p.remote.RestoreAuthorization(ctx, providerID)` directly (line 417) without first recording a durable `app.mandate_authorization_intents` row (unlike `CreateAuthorizationSession` at lines 158-174). When the remote returns a mandate, line 424 sets `restored.AmountCeiling = previous.AmountCeiling` only if `<= 0` and does NOT reject `restored.AmountCeiling > previous.AmountCeiling` (unlike `saveAuthorization` at line 189). The subsequent `INSERT` uses caller `ctx` (not `context.WithoutCancel`), and the non-remote fallback (line 450) calls `CreateAuthorizationSession` without `RequiredUntil`.
- **Impact**: A crash, cancellation, or DB error after the provider creates a restored mandate leaves a live bank debit authorization with no local record and no reconciliation intent. A provider returning a larger ceiling silently raises the buyer's authorized debit limit.
- **Recommendation**: Record a `STARTED` `app.mandate_authorization_intents` fence before invoking `p.remote.RestoreAuthorization`, reject `restored.AmountCeiling > previous.AmountCeiling` and `restored.ProviderID == previous.ProviderID`, persist the confirmed mandate using a bounded `context.WithoutCancel(ctx)`, and propagate `RequiredUntil` on the fallback path.

### 15. [HIGH] BlockMandate replay can re-pause reactivated mandates, lacks nil guard, and emits duplicate revocation events

- [x] **Status**: fixed (`internal/mandates/provider.go` adds nil/eventID guards, inserts `mandate_events` first and returns early on conflict before mutating state or emitting outbox)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/mandates/provider.go` (lines `533-575`)
- **Category**: `Financial & Ledger Correctness / Reliability`
- **Evidence**: In `PostgresProvider.BlockMandate` (internal/mandates/provider.go:533-575): (1) line 538 dereferences `p.pool` without a nil guard; (2) line 555 silently ignores `json.Unmarshal` errors on `metadata`; (3) lines 550-560 unconditionally overwrite `app.payment_mandates.state` with `status` (except when `old` is `cancelled`/`expired`) before checking `ON CONFLICT(mandate_id,provider_event_id) DO NOTHING` on `app.mandate_events` at line 562; (4) `outbox_events` inserts `'MANDATE_REVOKED'` at line 572 even when the event is a duplicate or `old == new`; and (5) out-of-order `Paused` and `Failed` signals overwrite one another without precedence.
- **Impact**: Replaying an old authenticated `Paused` webhook after a mandate has been legitimately reactivated silently re-pauses the mandate and blocks valid collections. Duplicate deliveries emit redundant `MANDATE_REVOKED` notifications, and calling `BlockMandate` on a nil-pool provider panics.
- **Recommendation**: Guard `p == nil || p.pool == nil`, return JSON unmarshal errors, insert into `app.mandate_events ... ON CONFLICT DO NOTHING RETURNING id` FIRST and return early (without updating `payment_mandates` or emitting an outbox event) when the event was already processed. Preserve terminal precedence (`cancelled`/`expired` > `failed` > `paused`) and emit `MANDATE_REVOKED` only when the state actually transitions.

### 16. [HIGH] PaymentClaims ReadForBuyer/ReadForSupplier overwrite authenticated RLS context with target ID

- [x] **Status**: fixed (`internal/paymentclaims/postgres.go` verifies authenticated `TenantFromContext` matches target ID)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/paymentclaims/postgres.go` (lines `35-38, 319-325`)
- **Category**: `tenant_isolation`
- **Evidence**: In internal/paymentclaims/postgres.go:319-325, ReadForBuyer calls `s.readList(db.WithTenantContext(ctx, id, ""), "buyer_user_id=$1::uuid", id)` and ReadForSupplier calls `s.readList(db.WithOrganizationContext(ctx, id), "supplier_organization_id=$1::uuid", id)`. In internal/paymentclaims/postgres.go:35, Create skips the `identity.UserID != input.BuyerUserID` check when `db.TenantFromContext(ctx)` is absent (`ok == false`).
- **Impact**: Any repository caller passing another user's or organization's UUID to ReadForBuyer/ReadForSupplier switches the PostgreSQL RLS session identity to the target tenant and returns that tenant's payment claims (IDOR at the repository boundary). Calling Create without a tenant context trusts the caller-supplied BuyerUserID.
- **Recommendation**: Validate `identity, ok := db.TenantFromContext(ctx)` strictly in Create, ReadForBuyer, ReadForSupplier, and ReadForObligation. Reject calls where `!ok`, where `ReadForBuyer` `id != identity.UserID`, or where `ReadForSupplier` `id != identity.OrganizationID`, rather than rewriting the transaction context.

### 17. [HIGH] ReviewRecovery holds global exclusive advisory lock and DB transaction across second DB query and external HTTP notification delivery

- [x] **Status**: fixed (`internal/usercontrol/store.go` saves the approval, then sends outside the transaction; undelivered approvals return to the review list)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/usercontrol/store.go` (lines `351-383`)
- **Category**: `Concurrency & Reliability`
- **Evidence**: In internal/usercontrol/store.go:351, ReviewRecovery calls access.LockPlatformAuthority(ctx, tx, reviewerID, access.PermissionRecoverAccounts), which executes SELECT pg_advisory_xact_lock(746219830045::bigint) (internal/access/authority.go:16). While still holding that global exclusive advisory lock and the FOR UPDATE row lock on app.account_recovery_requests (line 356), line 370 calls s.SendRecoveryInstructions(ctx, r, token). In internal/web/runtime.go:1007-1021, that callback calls authStore.UserByID (acquiring a second pool connection/transaction) and then notificationStore.SendRecoveryInstructions, which performs an external HTTP provider.Send call (internal/notifications/store.go:132). The UPDATE and tx.Commit occur only after external delivery returns (lines 374-383).
- **Impact**: A slow or hung email/WhatsApp provider stalls every platform-admin operation, role grant/revocation, account suspension, and solo-owner governance check across the entire platform. Concurrent reviews can also deadlock on pgxpool exhaustion (holding one connection inside tx while waiting on a second connection for UserByID). If tx.Commit fails after SendRecoveryInstructions succeeds, the user receives a live completion token for a recovery request that was rolled back.
- **Recommendation**: Never perform external I/O or acquire a second DB connection while holding LockPlatformAuthority or an open DB transaction. Persist the approved state (or a durable outbox row carrying an encrypted/ephemeral delivery reference or a separate send-pending substate) inside the short DB transaction, release the global advisory lock and commit, and dispatch recovery instructions asynchronously via the durable outbox worker with idempotent retry and delivery-status tracking.

### 18. [HIGH] enqueueCollectionRechecks marks 200 rows claimed before enqueueing outside the transaction

- [x] **Status**: partially fixed (`internal/web/collection_jobs.go` aggregates enqueue errors across the batch via `errors.Join` instead of dropping remaining items on first error)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/collection_jobs.go` (lines `99-119`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: In internal/web/collection_jobs.go:99-119, enqueueCollectionRechecks runs SELECT attempt_id,organization_id FROM app.claim_collection_rechecks(200), which immediately commits checked_at=now() on up to 200 attempts (db/migrations/219_payment_evidence_and_commitments.sql:55-64). It then loops calling r.WebhookJobs.EnqueueCollection(...) outside any transaction and returns on the first error (added in commit f5c66eb).
- **Impact**: If EnqueueCollection fails on item k of a batch, items k..len(items)-1 have already had checked_at updated to now() in PostgreSQL and are silently skipped for 24 hours, delaying detection of reversed or disputed bank debits.
- **Recommendation**: Enqueue the recheck jobs inside the same database transaction as claim_collection_rechecks (using transactional enqueue), or only advance checked_at per attempt once its job enqueue succeeds (or store a short claim lease finalized by the worker).

### 19. [MEDIUM] Encrypted R2 backup skips pg_restore integrity check before recording success and pruning

- [x] **Status**: fixed (cmd/backup-r2/main.go passes the dump through pg_restore while it is made, and nothing is uploaded, recorded or pruned if that check fails)
- **Shard**: `01_cmd_all`
- **File**: `cmd/backup-r2/main.go` (lines `76-86, 118-129`)
- **Category**: `Reliability / Backup Integrity`
- **Evidence**: cmd/backup-r2/main.go:76-86 pipes `docker exec ... pg_dump --format=custom` straight through `gzip` and `age.Encrypt`, then uploads to R2, inserts into `app.backup_runs`, and calls `pruneBackups`. Unlike scripts/backup.sh:24-25, it never validates the dump archive with `pg_restore --list` and `pg_restore --file=/dev/null` before encrypting, uploading, recording success, and pruning older local archives.
- **Impact**: A truncated or malformed custom-format dump that exits 0 would be encrypted (rendering server-side post-encryption checks impossible because only the public key is on-host), uploaded to R2, recorded as a valid backup in `app.backup_runs` (suppressing `KreditBackupOverdue`), and allow retention to delete older valid local backups.
- **Recommendation**: Validate the dump stream before encrypting (for example by capturing to an owner-only 0600 temp file inside the pinned 0700 root with guaranteed removal via defer, verifying with `pg_restore --list` and `pg_restore --file=/dev/null`, and then compressing/encrypting), or validate against an off-host automated restore drill before marking the backup verified.

### 20. [MEDIUM] configcheck --stored omits schema, worker DB, policy, and provider checks and accepts positional typos or dev APP_ENV

- [x] **Status**: fixed (cmd/configcheck/main.go refuses stray arguments and non-production settings and checks both databases, saved policy and providers)
- **Shard**: `01_cmd_all`
- **File**: `cmd/configcheck/main.go` (lines `19-61`)
- **Category**: `Release Gates / Configuration Validation`
- **Evidence**: scripts/release-certify.sh:61 invokes `go run ./cmd/configcheck --stored` as the production runtime configuration gate. In cmd/configcheck/main.go:20, `flag.Parse()` does not reject `flag.NArg() > 0` (e.g., `configcheck stored` silently skips `--stored`). Lines 29-33 allow `APP_ENV` to default to `"development"` (skipping production-only checks in internal/readiness/readiness.go:61-86), yet line 59 prints `"production configuration accepted for <env>..."`. Lines 38-55 omit `database.CheckSchema`, `database.CheckPersistenceContract`, `cfg.RiverDatabaseURL` verification as `kredit_worker`, `businesspolicy.ValidateStartup`, and `web.NewRuntimeWithDB` provider-failure/durability checks.
- **Impact**: Release certification can report success even when the worker database URL/role is broken, schema migrations are behind/ahead, saved provider adapters fail initialization, or an active policy violates deployment limits; a missing `--` flag prefix or unset `APP_ENV` yields a misleading `"production configuration accepted"` output.
- **Recommendation**: Reject unexpected positional arguments (`flag.NArg() > 0`), require `cfg.Environment == "production"` unless an explicit non-production mode flag is passed (and print the actual environment accurately), and in `--stored` mode also verify `CheckSchema`, `CheckPersistenceContract`, `RiverDatabaseURL` (`kredit_worker`), `businesspolicy.ValidateStartup`, and zero `runtime.ProviderFailures` / `DurableDomainReady()`.

### 21. [MEDIUM] migrate lacks timeouts, signal handling, and goose locking, and checks DB options only after goose.Up

- [x] **Status**: fixed (cmd/migrate/main.go checks options before migrating, stops on signals, and has a time limit, a lock wait limit and a single-runner lock)
- **Shard**: `01_cmd_all`
- **File**: `cmd/migrate/main.go` (lines `63-119`)
- **Category**: `Reliability / Migrations`
- **Evidence**: cmd/migrate/main.go:76-80 applies a 30s timeout only to `PingContext`. Subsequent calls to `goose.Down` (line 86), `runtimeRoleBootstrap` (line 96), `goose.Up` (line 99), `dbpool` (line 102), and `rivermigrate.Migrate` (line 111) run without `signal.NotifyContext` or context deadlines, and `goose.Up` uses no PostgreSQL advisory/session locker. In addition, line 70 uses `sql.Open("pgx", databaseURL)` (which does not reject `options`/`PGOPTIONS`), whereas `dbpool` on line 102 calls `db.Open`, which rejects `options`/`PGOPTIONS` (internal/db/runtime_guards.go:24).
- **Impact**: A contended table lock or stalled network after initial ping hangs deploy migrations indefinitely; concurrent invocations can race `goose.Up` (notably around `NO TRANSACTION` index migration 221); and a URL containing `options` can apply app migrations and then fail before River `jobs` migrations run.
- **Recommendation**: Attach `signal.NotifyContext` and explicit timeouts (plus sensible `lock_timeout` for non-concurrent DDL) to all migration steps, validate/reject `options`/`PGOPTIONS` before `goose.Up`, trim `databaseURL`, and configure a goose session advisory lock (`goose.WithSessionLocker` / provider) so concurrent runs serialize cleanly.

### 22. [MEDIUM] reconcile's 10-minute timeout is defeated by OpenAsRole's default 30-second statement_timeout

- [x] **Status**: fixed (internal/ledger/reconcile.go sets the database time limit from the command's own deadline, and cmd/reconcile/main.go stops on signals)
- **Shard**: `01_cmd_all`
- **File**: `cmd/reconcile/main.go` (lines `29-58`)
- **Category**: `Reliability / Financial Operations`
- **Evidence**: cmd/reconcile/main.go:29 sets `reconcileTimeout = 10 * time.Minute`, then calls `db.OpenAsRole(ctx, databaseURL, "kredit_worker")` (line 38). `configureRuntimeTimeouts` (internal/db/runtime_guards.go:27-35) enforces `statement_timeout = 30000` (30s) by default unless `DATABASE_STATEMENT_TIMEOUT_MS` is set. `ledger.Reconcile` (internal/ledger/reconcile.go:36-46) executes one full-table `GROUP BY` over `ledger.transactions` and `ledger.postings` and scans `SUM(debit)`/`SUM(credit)` into `int64`. Also `cmd/reconcile/main.go` lacks `signal.NotifyContext`.
- **Impact**: Once the full-table reconciliation query exceeds 30 seconds, scheduled runs fail with SQLSTATE `57014` (`statement_timeout`) long before the 10-minute `reconcileTimeout`, exiting 1 unless operators explicitly override `DATABASE_STATEMENT_TIMEOUT_MS`. Cumulative totals scanned into `int64` also risk overflow above `math.MaxInt64` kobo (~₦92.2 trillion).
- **Recommendation**: Set an explicit, bounded `statement_timeout` appropriate for reconciliation (below `reconcileTimeout`, without disabling timeouts), wire `signal.NotifyContext`, and scan cumulative debit/credit totals as `numeric`/text or `math/big` (plus optionally run `app.financial_discrepancies` checks beyond double-entry balance).

### 23. [MEDIUM] Outbox reconciliation enqueueing triggers unbounded full-table ledger scans under bursts

- [x] **Status**: fixed (cmd/worker/main.go queues one shared ledger check instead of one for each event)
- **Shard**: `01_cmd_all`
- **File**: `cmd/worker/main.go` (lines `167-172`)
- **Category**: `Reliability / Database Performance`
- **Evidence**: cmd/worker/main.go:171 enqueues `jobs.ReconciliationArgs{Operation: jobs.OpReconcileLedger, ResourceID: event.AggregateType + ":" + event.AggregateID}` for every non-notification outbox event. In internal/jobs/client.go:344-358, `ReconciliationWorker.Work` ignores `job.Args.ResourceID` and runs a full-table `GROUP BY` across all `ledger.transactions` and `ledger.postings` on up to 4 concurrent workers (`QueueReconciliation: {MaxWorkers: 4}`, client.go:520), duplicating the 5-minute scheduled `ledger_reconciliation` job (main.go:185-187).
- **Impact**: Because unique-job deduplication (`unfinishedOnly()`) keys on `ByArgs: true`, distinct `ResourceID` values bypass coalescing. A burst of N financial outbox events schedules N concurrent full-table ledger scans, amplifying database CPU/I/O load and delaying real money-movement queries.
- **Recommendation**: Either omit `ResourceID` when enqueueing `OpReconcileLedger` so River coalesces concurrent bursts into a single queued full scan, or implement targeted single-transaction/single-aggregate reconciliation when `ResourceID` is set and reserve the full scan for the periodic job.

### 24. [MEDIUM] Outbox batch of 100 sequential events in a 30s budget strands claimed rows for 10 minutes on timeout

- [x] **Status**: fixed (internal/outbox/dispatcher.go uses small batches with a time limit for each event and returns events it did not reach)
- **Shard**: `01_cmd_all`
- **File**: `cmd/worker/main.go` (lines `188-190`)
- **Category**: `Reliability / Concurrency`
- **Evidence**: cmd/worker/main.go:188-190 runs `outbox` every 2s with a 30s budget calling `dispatcher.DispatchOnce(ctx, 100)`. In internal/outbox/store.go:88-137, `Claim` sets a 10-minute `processing` lease on all 100 rows upfront. In internal/outbox/dispatcher.go:46-63, `MarkPublished` and `MarkFailed` use the caller's `ctx` (the 30s `runCtx`), so if `runCtx` expires mid-batch, remaining rows fail to release and stay stuck in `processing` for 10 minutes.
- **Impact**: Under slow database or notification-enqueue bursts, a single 30s timeout strands up to 99 outbox events (including pre-debit and payment notices) for 10 minutes and trips `workerSchedule.Ready()` after 34s (`2*interval + budget`), causing readiness flapping.
- **Recommendation**: Use a smaller outbox batch (e.g., 20-25 events) with per-event sub-timeouts, and update `internal/outbox/dispatcher.go` to execute `MarkPublished`/`MarkFailed` (and release unattempted claimed rows on context cancellation) with a short `context.WithoutCancel(ctx)` cleanup context.

### 25. [MEDIUM] Global exclusive advisory lock serializes read-only platform operations

- [x] **Status**: fixed (Read-only operator pages share the authority lock instead of waiting for each other; internal/access/authority.go)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/access/authority.go` (lines `12-21`)
- **Category**: `Concurrency & Scalability`
- **Evidence**: internal/access/authority.go:16 unconditionally acquires an exclusive transaction-scoped advisory lock: SELECT pg_advisory_xact_lock(746219830045::bigint). Read-only endpoints and queries—such as NativeLookup.List (internal/identity/native.go:182), bankdebit.Store.Pending (internal/providers/bankdebit/recovery.go:20), and platformops.requestRecovery (internal/platformops/request_recovery.go:29)—all invoke LockPlatformAuthority, holding that global exclusive lock for the entire transaction.
- **Impact**: Every platform operator read across the entire application serializes behind one global exclusive lock and blocks (and is blocked by) all role revocations, suspensions, and platform mutations—even when concurrent readers could safely run in parallel. Combined with unbounded list queries (e.g., NativeLookup.List), large queues amplify lock-hold latency platform-wide.
- **Recommendation**: Split LockPlatformAuthority into exclusive (writes/revocations/suspensions) and shared read (pg_advisory_xact_lock_shared(746219830045::bigint)) variants so concurrent operator reads do not block each other while still serializing cleanly against exclusive lifecycle changes. Add strict statement timeouts and pagination to all locked reads.

### 26. [MEDIUM] Exported ListForOrganization and ListForUser methods panic on database errors

- [x] **Status**: fixed (The panicking list methods were removed; internal/audit/store.go and internal/organizations/store.go)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/audit/store.go` (lines `181-189`)
- **Category**: `Reliability & Error Handling`
- **Evidence**: internal/audit/store.go:181-189 (PostgresStore.ListForOrganization) calls panic(fmt.Errorf("audit: failed to read audit events for organization %s: %w", org, err)) on any DB error, and internal/organizations/postgres.go:154-160 (PostgresStore.ListForUser) calls panic(fmt.Errorf("organizations: failed to read organizations for user %s: %w", userID, err)). Both methods remain part of the exported audit.Service and organizations.Service interfaces. (Current HTTP handlers call ReadForOrganization/ReadForUser.)
- **Impact**: Any future caller or job invoking the panicking Service interface methods will crash the goroutine or process on transient database errors and expose raw error/UUID context in stack traces.
- **Recommendation**: Remove ListForOrganization and ListForUser from the Service interfaces (migrating audit/audit_postgres_test.go and any remaining callers to ReadForOrganization/ReadForUser), or change their signatures to return ([]T, error) so infrastructure failures never panic.

### 27. [MEDIUM] Silent audit event loss in Append, mid-rune UTF-8 truncation, and incomplete sensitive-metadata blocklist

- [ ] **Status**: open (Text cutting, private metadata, reader identity, retry with full logging and fail-closed export downloads are in internal/audit/store.go; other events saved after a commit still need an outbox to be guaranteed)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/audit/store.go` (lines `88-114,131-139,190-209`)
- **Category**: `Audit Integrity & Data Protection`
- **Evidence**: In internal/audit/store.go: (1) PostgresStore.Append (lines 131-139) logs Record failures with slog.Error and silently returns the unpersisted Event (ID == ""); HTTP handlers across internal/web/auth_handlers.go, user_control_handlers.go, and native_identity_documents.go call Append instead of Record. (2) cloneMetadata (lines 98-100) truncates value[:512] by raw bytes, which can split multi-byte UTF-8 characters (e.g., Naira sign U+20A6, 3 bytes) mid-rune, producing invalid UTF-8 that json.Marshal silently replaces with U+FFFD. (3) sensitiveMetadataKey (lines 106-114) misses fragments such as api_key, apikey, private_key, credential, session, jwt, bearer, signature, recovery, passphrase, card, pan, cvv, iban, and ssn. (4) ReadForOrganization (lines 203-206) passes an empty string for app.current_user_id if db.TenantFromContext(ctx) is absent instead of failing closed.
- **Impact**: Security-critical audit events (logins, MFA changes, recovery actions, document/export downloads) can be silently dropped on DB errors; Nigerian currency/text metadata gets corrupted on truncation; unlisted secret/payment keys could leak into audit JSONB; missing reader context in ReadForOrganization fails silently instead of surfacing a misconfiguration.
- **Recommendation**: Use Record(ctx, event) (or atomic domain-transaction triggers / durable outbox) for mandatory security and financial audit events. Truncate metadata on valid UTF-8 rune boundaries (preserving <= 512 bytes or runes without splitting). Expand sensitiveMetadataKey and transition toward explicit per-action metadata allowlists. Require non-empty identity.UserID in ReadForOrganization.

### 28. [MEDIUM] Missing active-user checks, swallowed wrong-attempt commit error, and RLS-blind uniqueness check in VerifyAndAttachIdentifier and organization Create

- [x] **Status**: fixed (Active-user locks, commit errors and duplicate contacts are handled and the replaced contact is warned; internal/auth/postgres.go and internal/web/onboarding_handlers.go)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/auth/postgres.go` (lines `43-98`)
- **Category**: `Access Control & Error Handling`
- **Evidence**: (1) internal/organizations/postgres.go:111-114 queries app.users for normalized_email/normalized_phone during Create without checking status='active' or taking FOR SHARE to serialize against suspension (contrast LockOrganizationAuthority at internal/access/authority.go:48 and auth.BeginTOTPEnrollment at internal/auth/postgres.go:478). (2) internal/auth/postgres.go:43-98 (VerifyAndAttachIdentifier) likewise omits an active-user check, swallows the commit error on wrong OTP (_ = tx.Commit(ctx) at line 79, risking lost attempt_count increments), and executes SELECT EXISTS(SELECT 1 FROM app.users WHERE column=$1 AND id<>$2) at line 87 under app.current_user_id RLS (users_context_isolation in db/migrations/002_milestone1_auth_org.sql:163 hides other users' rows, so conflict returns false and the UPDATE at line 93 returns a raw unique-constraint error wrapped via fmt.Errorf("attach verified contact: %w", err)). It also does not revoke existing sessions or notify the replaced contact. (3) In-memory internal/auth/store.go:377-403 (BeginTOTPEnrollment, VerifyTOTP) also omits checking user.Status == "active".
- **Impact**: Suspended or closed users can attach/change login contacts or create active onboarding organizations if invoked concurrently with suspension or via store methods; wrong-OTP attempt counts can be lost silently on commit failure; RLS causes duplicate-contact checks to fall through to raw PostgreSQL unique-constraint errors instead of a clean conflict response.
- **Recommendation**: Lock app.users WHERE id=$1::uuid AND status='active' FOR SHARE in VerifyAndAttachIdentifier and organizations.PostgresStore.Create (and check user.Status == "active" in auth.Store). Check and handle the tx.Commit error on wrong OTP attempts. Map PostgreSQL SQLSTATE 23505 (or use a narrow SECURITY DEFINER existence check) to a clean domain conflict error, and notify the old contact / consider rotating sessions when a primary login identifier changes.

### 29. [MEDIUM] Fee debit reversal omits invoice advisory lock and provider verification, allowing refund race

- [x] **Status**: fixed (internal/billing/bank.go reversal takes the invoice locks in receipt order and records the provider's answer; agreement is not required because no provider has a confirmed reversal status)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/billing/bank.go` (lines `228-257`)
- **Category**: `Financial Correctness & Concurrency`
- **Evidence**: In internal/billing/bank.go:228-257, ReviewDebit with action=="reversed" never queries p.ReadFeeDebit to confirm reversal at the provider, and only takes advisory lock hashtextextended(org, 92841) (line 231), omitting the invoice lock pg_advisory_xact_lock(hashtextextended("fee-invoice:"+invoice, 0)) used by RecordReceipt (internal/billing/invoices.go:300) and issueAndCollect (internal/billing/authorized.go:424). RecordReceipt only blocks on fee_debits WHERE state='pending' OR review_required (invoices.go:308) and sums state='succeeded' without locking the debit row.
- **Impact**: A reversal executed concurrently with RecordReceipt(direction="refunded") or RecordReceipt(direction="received") can race on the invoice's CreditBalance/Outstanding balance: a refund could be approved against a succeeded debit that is simultaneously being reversed, leaving an over-refunded invoice. Without provider verification, human error can also reverse an unreversed debit.
- **Recommendation**: Read invoice_id alongside state/amount, acquire the matching fee-invoice:<invoice_id> advisory lock (following the same lock order as RecordReceipt: obligations -> fee-invoice -> org lock 92841 -> fee_debits) before checking/updating state, and verify reversal status with the provider where supported. Also commit or explicitly document idempotent replay when state=='reversed' (line 239).

### 30. [MEDIUM] Fee connector sends JSON body on HTTP GET requests and uses loose case-sensitive Content-Type matching

- [x] **Status**: fixed (internal/billing/connector.go sends no body on GET and parses the content type properly)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/billing/connector.go` (lines `41-58, 86, 108-127`)
- **Category**: `Reliability & Interoperability`
- **Evidence**: In internal/billing/connector.go:124-125, ReadFeeDebit calls c.debit(ctx, "GET", "/fee-debits/"+url.PathEscape(in.Reference), in), which passes non-nil in into c.call (lines 41-52), JSON-marshaling in into the HTTP GET request body with Content-Type: application/json. Line 58 checks strings.HasPrefix(res.Header.Get("Content-Type"), "application/") && strings.Contains(..., "json") case-sensitively without mime.ParseMediaType. Line 86 checks len(out.BVN) != 11 without verifying digits only.
- **Impact**: HTTP proxies, WAFs, CDNs, and compliant servers commonly reject (400) or strip bodies on GET requests, causing ReadFeeDebit reconciliation to fail or hang in 'pending' indefinitely. Case-sensitive header matching misclassifies valid Application/JSON 404 responses (or matches non-JSON subtypes containing 'json'), and non-digit 11-byte BVN strings pass client validation.
- **Recommendation**: Pass nil body (and omit Content-Type header) when method == http.MethodGet in c.debit/c.call. Parse Content-Type via mime.ParseMediaType and check strings.ToLower(mediaType) == "application/json" || strings.HasSuffix(..., "+json"). Validate BVN bytes are all ASCII digits in FeeCustomerIdentity.

### 31. [MEDIUM] InvitationPipeline lacks in-transaction membership verification and in-memory parity

- [x] **Status**: fixed (internal/buyers/invitation_pipeline.go checks the inviter's authority inside the transaction, and the development store records the same source and business)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/invitation_pipeline.go` (lines `22-79`)
- **Category**: `Tenant Isolation / Reliability`
- **Evidence**: `PostgresStore.InvitationPipeline` (internal/buyers/invitation_pipeline.go:22-55) executes `s.beginTxContext(ctx, userID, organizationID)` and reads `app.buyer_invitations` without verifying active membership, role, or org status (`buyer_invitation_tenant_isolation` checks only `app.current_organization_id()`). Meanwhile, in-memory `Store.InvitationPipeline` (lines 57-79) leaves `SourceReference`, `BusinessID`, `Trades`, and `ZeroBalanceObligations` always empty/zero.
- **Impact**: Any direct caller or mis-scoped handler passing a foreign `organizationID` can read up to 500 invitations (proposed legal names, source references, states, timestamps, accepted business IDs) without being an active member. Development tests against the in-memory store also miss pipeline fields.
- **Recommendation**: Verify active membership and `access.PermissionReadOrganization` inside the `InvitationPipeline` transaction (and tighten RLS on `app.buyer_invitations` to require active membership), and populate parity fields in the in-memory store.

### 32. [MEDIUM] ListCustomers swallows DB errors and customer directory queries omit actor membership checks

- [x] **Status**: fixed (internal/buyers/postgres.go has one customer read that takes the actor, checks their authority and returns errors; the version that hid errors is gone)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/postgres.go` (lines `360-385, 645-672`)
- **Category**: `Reliability / Tenant Isolation`
- **Evidence**: `PostgresStore.ListCustomers` (internal/buyers/postgres.go:360-385) swallows every DB/scan/row error and returns `[]Customer{}`. Both `ListCustomers` and `ReadCustomers` (lines 645-672) call `s.beginTx("", organizationID)` with an empty `userID`, and `app.supplier_customers` (db/migrations/213_single_owner_business.sql:111-130) is `SECURITY DEFINER` checking only `app.current_organization_id()`. Both also ignore caller `ctx`.
- **Impact**: Database failures silently render as "no customers" to callers of `ListCustomers`. Any internal caller passing an `organizationID` without prior membership checks can read that supplier's customer list because neither Go nor SQL validates `app.current_user_id()`.
- **Recommendation**: Deprecate `ListCustomers` in favor of a context-aware `ReadCustomers(ctx, actorUserID, organizationID)` that sets `app.current_user_id` and checks active membership (`FOR SHARE`) inside the transaction (and inside `app.supplier_customers`), propagating all errors explicitly.

### 33. [MEDIUM] ResolveVerificationAttempt scans nullable started_at as non-pointer and omits audit_events logging

- [x] **Status**: fixed (internal/buyers/verification_recovery.go accepts an attempt with no start time and writes its audit record in the same transaction)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/verification_recovery.go` (lines `19-120`)
- **Category**: `Reliability / Auditability`
- **Evidence**: In `PostgresStore.ResolveVerificationAttempt` (internal/buyers/verification_recovery.go:63-119): (1) line 63 scans nullable column `started_at` (db/migrations/125_buyer_verification_intents.sql:7) into non-pointer `time.Time`, which fails on NULL; (2) lines 80-118 persist the post-remote recovery result using caller `ctx` instead of `context.WithoutCancel(ctx)`; (3) line 115 does not check `RowsAffected()` and neither the store nor `resolveVerificationRequest` (internal/web/verification_recovery_handlers.go:32-55) writes an `app.audit_events` row; and (4) `reason` is stored untrimmed. `ListVerificationAttempts` also lacks a nil-pool guard and pagination beyond 100 rows.
- **Impact**: Manual provider-recovery decisions lack structured immutable entries in `app.audit_events`, and a NULL `started_at` blocks recovery permanently with a scan error. A disconnect after remote confirmation can abort persistence.
- **Recommendation**: Scan `started_at` into `*time.Time` (failing cleanly if nil), use `context.WithoutCancel(ctx)` with timeout for the final transaction, verify `RowsAffected() == 1`, trim `reason`, insert an explicit `app.audit_events` record in the same transaction, add nil-pool guards, and add cursor pagination to `ListVerificationAttempts`.

### 34. [MEDIUM] latestAttemptLocked breaks RequestedAt ties via randomized Go map iteration order

- [x] **Status**: fixed (internal/collections/outcome.go gives attempts with equal times one fixed order)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/outcome.go` (lines `108-116`)
- **Category**: `Reliability & Determinism / Financial Correctness`
- **Evidence**: latestAttemptLocked (outcome.go:108-116) iterates over the Go map e.attempts and updates latest only when attempt.RequestedAt.After(latest.RequestedAt), leaving equal-timestamp ties dependent on randomized map iteration order.
- **Impact**: When two attempts share the same RequestedAt (microsecond truncation, coarse clock, NTP step, or fixed clock), seriesExhausted (:130), Start's retry/series check (engine.go:408-417), and AttemptNumber sequencing (engine.go:421-426) become non-deterministic and can select an older attempt.
- **Recommendation**: Break RequestedAt ties deterministically by AttemptNumber, then FinalAt, then lexicographic ID (and mirror the same tie-break in internal/web/collection_jobs.go:362).

### 35. [MEDIUM] Reconcile, ResolveNotReceived, and Cancel hold DB transactions and locks during outbound HTTP calls

- [x] **Status**: fixed (internal/collections/postgres.go calls the provider with no transaction open for reconcile, not-received and cancel, then saves the answer under lock)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/postgres.go` (lines `152, 191-238, 317-435`)
- **Category**: `Reliability & Concurrency / Transaction Boundaries`
- **Evidence**: Unlike submitPrepared (postgres.go:108-153), which commits the reservation before calling provider.Submit, PostgresEngine.resolve (used by Reconcile and ResolveNotReceived, :191-210) and Cancel (:222-238) run local.Reconcile, local.ResolveNotReceived, and local.Cancel inside e.mutate, holding an open PostgreSQL transaction, pool connection, and advisory lock across outbound HTTP calls (20s timeout per request in WebhookProvider). Additionally, submitPrepared (:152) and Cancel (:234) pass the caller's cancellable ctx rather than a bounded context.WithoutCancel(ctx) when persisting confirmed provider outcomes, unlike the ErrNotSubmitted release path (:133-134).
- **Impact**: Slow or unresponsive providers exhaust database pool connections and trigger idle-in-transaction timeouts. If a transaction or client context cancels right after provider.Cancel confirms reversal or provider.Submit returns a debit result, the database rolls back while the provider has already acted, leaving reservations stuck PROCESSING until reconciled.
- **Recommendation**: Refactor Reconcile, ResolveNotReceived, and Cancel into the same prepare -> outbound HTTP (no DB tx held) -> persist pattern as submitPrepared, and persist confirmed provider responses using a bounded context.WithoutCancel(ctx) timeout (e.g., 15s).

### 36. [MEDIUM] Unlinked payment matching an open claim reference silences consumer due reminders forever

- [x] **Status**: fixed (internal/consumer/actions.go links a payment to the customer's open report with the same reference, or refuses it when the amount or time differ)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/consumer/actions.go` (lines `90-100`)
- **Category**: `Financial & Ledger Correctness / Reliability`
- **Evidence**: In `Sale.Apply` (internal/consumer/actions.go:94-100), matching a `payment` to a `claim` is enforced only when `in.RelatedID != ""`. A retailer can confirm a payment with the exact same `Reference` and amount as an open `claim` without passing `RelatedID`. `DueAmount` (internal/consumer/notices.go:142-155) and `Summaries` (internal/consumer/summary.go:55) check only `d.RelatedID == ev.ID && d.Action IN ('payment','reject_claim')`.
- **Impact**: If the retailer records the transfer directly without linking `RelatedID`, the customer's claim remains stuck as unresolved forever—permanently silencing all future payment due reminders (`DueAmount` returns 0) and leaving `pending_claim_count` inflated.
- **Recommendation**: In `case "payment"`, reject when an unresolved `claim` exists with the same `Reference` and `in.RelatedID == ""`, prompting the retailer to resolve that claim (or auto-link it when amount, reference, and timestamp match exactly).

### 37. [MEDIUM] EnqueueReminders performs an unbounded scan and halts on the first failing sale

- [x] **Status**: fixed (internal/consumer/notices.go reads reminders 200 at a time through a paged function in migration 236 and continues past a purchase that fails)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/consumer/notices.go` (lines `80-106`)
- **Category**: `Reliability / Concurrency`
- **Evidence**: `Store.EnqueueReminders` (internal/consumer/notices.go:80-106) executes `SELECT ... FROM app.consumer_reminder_work()`, which returns every active consumer sale in the database with no `LIMIT` or cursor (db/migrations/149_consumer_sales.sql:84-86). It then calls `s.enqueueDue` sequentially and aborts immediately on the first returned error (line 102).
- **Impact**: As active consumer sales grow, the scan consumes unbounded memory and holds a long DB loop. One corrupt row (e.g., malformed `terms` JSON) or transient error acts as a poison pill, stopping reminders for every subsequent sale in the queue.
- **Recommendation**: Paginate `consumer_reminder_work` with a cursor and batch limit (e.g., 100-500 rows), continue past per-sale errors while accumulating them via `errors.Join`, and log/alert on poison-pill sale IDs.

### 38. [MEDIUM] Consumer List omits Role, Act locks platform authority twice, and consumer_events errors are masked

- [x] **Status**: fixed (internal/consumer/store.go sets the role on listed purchases, locks platform authority once and reports only a real duplicate as a duplicate; other database errors are logged, not shown)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/consumer/store.go` (lines `257-296, 308-322, 363-366`)
- **Category**: `Reliability / Code Correctness`
- **Evidence**: In internal/consumer/store.go: `List` (lines 257-296) calls `histories(ctx, tx, items)` and never sets `items[i].Role` (unlike `Get`, `Create`, and `Act`). `Act` calls `access.LockPlatformAuthority` twice when `admin == true` (lines 308 and 318). Line 363-366 replaces every Postgres error on `INSERT INTO app.consumer_events` (including RLS/trigger errors) with a generic duplicate-reference message.
- **Impact**: UI clients consuming `List` receive empty `role` fields, making role-based rendering inconsistent with `Get`. Duplicate `LockPlatformAuthority` adds unnecessary lock/query overhead, and swallowed DB errors hinder incident diagnosis when permission/trigger failures occur.
- **Recommendation**: Set `items[i].Role` to `"admin"`, `"seller"`, or `"buyer"` in `List`, remove the duplicate `LockPlatformAuthority` call at line 318, and map only SQLSTATE `23505` (`pgconn.PgError`) to the duplicate-reference message while returning/logging unexpected errors cleanly.

### 39. [MEDIUM] Consumer Summaries is unbounded, all-or-nothing on row errors, and exposes raw customer Target

- [ ] **Status**: open (internal/consumer/summary.go now takes its role rule from the access package; still open: the endpoint promises complete totals and never partial ones, so paging it needs a separate totals endpoint; the contact stays because pages group purchases by it)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/consumer/summary.go` (lines `12-18, 46-86`)
- **Category**: `Performance / Privacy / Reliability`
- **Evidence**: `Store.Summaries` (internal/consumer/summary.go:37-87) runs an unbounded aggregation over all consumer sales in an organization (no `LIMIT`/cursor), fails the entire response if any single row fails JSON unmarshal or balance sanity checks (lines 74-78), hardcodes `m.role='owner'` (line 46) instead of `access.Can(role, access.PermissionReadConsumerSales)`, and includes raw customer `Target` (email/WhatsApp number) at line 17 despite the doc comment (lines 12-13) describing a minimized balance summary.
- **Impact**: Large retailers can trigger slow/oversized responses and a single corrupt sale takes down the whole workspace summary. Raw customer contact PII is unnecessarily broadcast on a summary endpoint.
- **Recommendation**: Add keyset pagination (`before` cursor + `LIMIT`), evaluate authorization via `access.Can(role, access.PermissionReadConsumerSales)`, mask or omit `Target` unless required by the UI, and isolate/flag malformed rows rather than failing all healthy sales.

### 40. [MEDIUM] mutateAs depends on an evictable 512-entry process-local cache for tenant routing

- [x] **Status**: fixed (A change to a sale now finds its supplier through row security in PostgreSQL instead of the process cache; internal/credit/postgres.go)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/postgres.go` (lines `144-188, 719-747`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: `PostgresStore.mutateAs` (internal/credit/postgres.go:719-747) reads `organizationID` exclusively from the process-local `s.requests[requestID]` cache and returns `ErrRequestNotFound` if absent. `markLoaded` (lines 144-188) evicts entries once the cache exceeds `projectionLimit = 512`, and `InvalidateObligation` (postgres_persistence.go:157-174) also deletes entries. Mutations do not receive `supplierOrganizationID` from the caller or look up authorized scope directly in PostgreSQL.
- **Impact**: Under >512 active credit requests, across multi-replica deployments where read and write land on different API processes, or right after a payment/dispute invalidation, legitimate mutations (`UpdateDraft`, `Send`, `Cancel`, `Review`, `Decline`, `AuthorizeMandate`, `SetMandate`, `Accept`, `Release`) fail spuriously with `ErrRequestNotFound` (404).
- **Recommendation**: Stop relying on the process-local projection cache as a routing requirement for writes. Pass explicit tenant context (`supplierOrganizationID` for supplier mutations; resolve buyer-authorized request scope directly inside the transaction via RLS/SQL for buyer mutations) into `mutateAs` / `loadViewForTenant`, keeping the projection purely as an optional read optimization or removing it entirely.

### 41. [MEDIUM] AuthorizeMandate calls external provider before version lock and skips expiry/ceiling checks on existing mandates

- [x] **Status**: fixed (An expired or too small mandate is no longer reused; the saved intent before the provider call already existed in internal/mandates (PostgresProvider), so only internal/credit/store.go changed)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/store.go` (lines `482-506`)
- **Category**: `Reliability & External Side Effects`
- **Evidence**: `PostgresStore.AuthorizeMandate` (`internal/credit/postgres.go:376-383`) calls `mutateAs`, which executes `local.AuthorizeMandate` -> `s.mandates.CreateAuthorizationSession(ctx, ...)` (`internal/credit/store.go:492`) **before** `persistViewAs` checks the optimistic version lock (`version = version - 1`). In addition, lines 482-487 return an existing `Pending`/`Active` mandate without checking whether `existing.EndsAt` has expired or whether the requested `ceiling` exceeds `existing.AmountCeiling`.
- **Impact**: Concurrent edits (or two browser tabs clicking authorize) create orphaned mandate authorization sessions at the external bank provider when `persistViewAs` fails with a version conflict. Once a mandate expires while still marked `Active` (or has too low a ceiling), `AuthorizeMandate` keeps returning the unusable mandate instead of starting renewal.
- **Recommendation**: Check `existing.EndsAt` (and requested ceiling) before short-circuiting on an existing mandate. Persist a pending authorization-intent row (or claim a deterministic idempotency key per request/version) before calling `CreateAuthorizationSession`, and reconcile the intent after the provider call so retries reuse the provider session rather than orphaning it on optimistic-lock conflicts.

### 42. [MEDIUM] Disputes list helper swallows DB errors, causing reports to falsely show zero disputes

- [x] **Status**: fixed (internal/disputes/postgres.go no longer has the helper that hid errors, and internal/reports/store.go fails the report when disputes cannot be read)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/disputes/postgres.go` (lines `284-301`)
- **Category**: `reliability`
- **Evidence**: In internal/disputes/postgres.go:284-301, `list` silently returns an empty `[]Dispute{}` on Query error, Scan error, or `rows.Err()`. `internal/web/runtime.go:706,708` wires `disputeStore.ListForObligation` directly into `reports.Source.Disputes`, consumed by `internal/reports/store.go:421` and `667` to compute `DisputeCount` and `OpenDisputeCount`.
- **Impact**: Any database outage, query timeout, or RLS error when generating buyer/supplier history reports silently reports zero disputes and zero open disputes instead of surfacing an error.
- **Recommendation**: Change `reports.Source.Disputes` (and callers) to use the error-returning `ReadForObligation` / `ReadForOrganization` / `ReadForBuyer` methods and fail closed with an error instead of returning `[]Dispute{}`.

### 43. [MEDIUM] Empty-name auto-verification bypass and inconsistent name matching in NativeLookup.Act

- [x] **Status**: fixed (Empty names never match and one name comparison is used everywhere; internal/identity/native_actions.go)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/identity/native_actions.go` (lines `130-137,155-162,224`)
- **Category**: `Identity Verification Logic`
- **Evidence**: In phone_verify (lines 131-136) and business_lookup (lines 156-162), auto-verification compares normalName(name) == normalName(verifiedName) (or b.Name) without checking that either normalized name is non-empty. db/migrations/137_native_identity.sql:8 defines full_name text NOT NULL DEFAULT ''. Meanwhile, internal/identity/names.go:10-18 already defines NamesMatch, which guards a != "" && a == b and normalizes token order, yet native_actions.go defines its own order-sensitive normalName (line 224) instead.
- **Impact**: If a session has an empty full_name and the provider returns empty name fields alongside a valid NIN or active RC record, "" == "" evaluates true and auto-verifies the entity without confirming any name. Using order-sensitive normalName also sends valid reordered Nigerian names (e.g., surname-first vs given-name-first) to unnecessary manual review.
- **Recommendation**: Replace normalName equality checks with NamesMatch(name, verifiedName) (or explicitly require non-empty normalized names on both sides) so empty names never auto-verify and name-order variations behave consistently across the identity package.

### 44. [MEDIUM] CAC prefix stripping collides across separate Nigerian legal entity registries (RC, BN, IT)

- [x] **Status**: fixed (RC, BN and IT numbers from different registers no longer match; internal/identity/native_actions.go)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/identity/native_actions.go` (lines `150-168,225-231`)
- **Category**: `Identity Verification Logic`
- **Evidence**: normalRegistration (lines 225-231) uppercases and strips spaces/hyphens, then runs: for _, prefix := range []string{"RC", "BN", "IT"} { s = strings.TrimPrefix(s, prefix) }. business_lookup (line 156) compares normalRegistration(b.RC) == normalRegistration(value) && b.Active && b.Approved and auto-verifies when !requiresReview and names match (lines 159-161).
- **Impact**: Nigeria's Corporate Affairs Commission uses distinct registries for Limited Companies (RC), Business Names (BN), and Incorporated Trustees (IT). Stripping prefixes discards the entity-type namespace, so RC 12345, BN 12345, and IT 12345 all collapse to "12345". Sequential trimming also strips stacked prefixes like "RCBNIT12345". A lookup for one entity type can match and auto-verify a different entity type.
- **Recommendation**: Parse registration numbers into a typed (prefix, digits) value, stripping at most one recognized prefix. Require matching prefixes when both query and provider response include one, and route prefix-absent ambiguous responses to manual compliance review instead of auto-verifying.

### 45. [MEDIUM] Unconditional schedule updates cause MVCC bloat and unbounded full-ledger reconciliation storms on outbox events

- [x] **Status**: fixed (internal/jobs/client.go saves the repayment schedule only when its state changes and shares one ledger check across a burst)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/jobs/client.go` (lines `217-225, 356-378`)
- **Category**: `Reliability & Scalability`
- **Evidence**: In internal/jobs/client.go:217-225, OpEvaluateSchedules runs every minute (cmd/worker/main.go:175) executing UPDATE app.schedule_items SET state = CASE ... END WHERE state NOT IN ('PAID','CANCELLED','PARTIALLY_PAID') AND allocated_kobo = 0 without checking that state actually changed. In jobs/client.go:356-378, ReconciliationWorker runs an unbounded full-table aggregation across all ledger.transactions and ledger.postings (reconciliationSQL), ignoring job.Args.ResourceID, both every 5 minutes and on every non-notification outbox event (cmd/worker/main.go:172) where distinct ResourceIDs bypass ByArgs deduplication. reconcileLedger also stops at the first bad transaction (if rows.Next()).
- **Impact**: Rewriting every open/in-grace/overdue schedule row every 60 seconds causes severe MVCC bloat, index churn, and unnecessary trigger execution, eventually hitting the 30s statement_timeout. Concurrent full-ledger scans on every outbox event saturate DB CPU/IO as ledger volume grows, and single-row reporting masks additional imbalances during incident triage.
- **Recommendation**: Add AND state IS DISTINCT FROM (CASE WHEN now() < due_at THEN 'OPEN' WHEN now() < collection_at THEN 'IN_GRACE' ELSE 'OVERDUE' END) to OpEvaluateSchedules (and consider batching/partial indexing). Deduplicate OpReconcileLedger jobs globally (omit ResourceID on periodic/full scans or scope SQL to ResourceID when provided), collect multiple exceptions (up to a bounded limit) in reconcileLedger, and consider watermarked incremental reconciliation paired with a less-frequent full audit.

### 46. [MEDIUM] Head-of-line poison-pill starvation in ExpireDrawdownReservations, IssueDue, and referrals.Refresh

- [x] **Status**: fixed (internal/jobs/client.go, internal/billing/invoices.go and internal/referrals/rewards.go continue past a failing record and report every failure)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/jobs/client.go` (lines `278-284`)
- **Category**: `Reliability & Availability`
- **Evidence**: Three cursor/batch loops abort on the very first error and never advance past the failing item: (1) ExpireDrawdownReservations in internal/jobs/client.go:278-284 returns immediately on the first failing organization; (2) Store.IssueDue in internal/billing/invoices.go:104-108 returns immediately on the first failing organization; (3) Store.Refresh in internal/referrals/rewards.go:45-58 returns immediately on the first failing referral.
- **Impact**: A single poisoned organization or referral record (lock timeout, constraint mismatch, or bad data) permanently starves all subsequent UUID-ordered tenants/referrals from drawdown limit releases, platform fee invoice issuance, and DSA reward accruals/clawbacks until manually fixed.
- **Recommendation**: Advance cursor for each attempted item, collect per-item errors into a slice, continue processing the remaining batch/pages, and return errors.Join(failures...) at the end—matching the pattern already adopted in FeeService.Run and MaintenanceWorker.Work. Apply identically to internal/billing/invoices.go:104-108 and internal/referrals/rewards.go:45-58.

### 47. [MEDIUM] ledger.Reconcile uses unbounded array_agg and scans numeric sums into int64

- [x] **Status**: fixed (internal/ledger/reconcile.go adds totals without overflow and lists at most 100 unbalanced entries plus the full count)
- **Shard**: `07_internal_money_core`
- **File**: `internal/ledger/reconcile.go` (lines `15-17, 36-47`)
- **Category**: `Reliability & Scale`
- **Evidence**: `ledger.reconcileQuery` (`internal/ledger/reconcile.go:36-47`) aggregates all unbalanced transaction IDs with `array_agg(id::text ORDER BY id)` with no limit/pagination, and scans PostgreSQL `numeric` `sum(debit)` / `sum(credit)` results into Go `int64` fields (`ReconciliationReport.DebitKobo`, `CreditKobo`).
- **Impact**: If ledger corruption or a bug produces many unbalanced transactions, `array_agg` can cause excessive memory usage or query failure precisely during incident response. Additionally, cumulative journal volume exceeding `math.MaxInt64` kobo (~₦92.2 trillion) will fail scanning into `int64` rather than reporting exact totals.
- **Recommendation**: Cap `UnbalancedIDs` returned (e.g., first 100 IDs plus a separate `UnbalancedCount int64`), and either scan totals as `pgtype.Numeric`/decimal strings or explicitly guard against `int64` overflow in SQL.

### 48. [MEDIUM] saveAuthorization uses cancellable ctx after remote call and leaves buyer as current_user_id during ops resolution

- [x] **Status**: fixed (internal/mandates/provider.go saves a created permission even if the caller has left and checks the encoding error; the reviewer identity was already restored)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/mandates/provider.go` (lines `179-252`)
- **Category**: `Reliability / Auditability`
- **Evidence**: In `PostgresProvider.saveAuthorization` (internal/mandates/provider.go:188-252): (1) after `p.remote.CreateAuthorizationSession` (line 179) returns a live mandate, `saveAuthorization` runs with caller `ctx` instead of `context.WithoutCancel(ctx)` with a bounded timeout; (2) line 238 discards `json.Marshal(mandate)` error; and (3) during operator recovery (`len(review) == 2`), line 197 runs `access.LockPlatformAuthority` (setting `app.current_user_id = review[0]`), but line 201 immediately overwrites `app.current_user_id` to `input.UserID` (the buyer) and never restores `review[0]` before updating `resolved_by` on `app.mandate_authorization_intents` (line 242).
- **Impact**: If the client disconnects right after the provider creates a mandate, persistence fails and strands the intent in `STARTED`. During operator recovery, any trigger/audit inspecting `app.current_user_id()` sees the buyer rather than the resolving operator.
- **Recommendation**: Use `context.WithoutCancel(ctx)` with a bounded timeout when calling `saveAuthorization` after remote creation, check the `json.Marshal` error, and restore `app.current_user_id` to `review[0]` before updating `app.mandate_authorization_intents` (mirroring internal/buyers/verification_recovery.go:112).

### 49. [MEDIUM] Mandate recovery omits nil-pool guards, audit_events logging, and non-cancellable commit context

- [x] **Status**: fixed (internal/mandates/recovery.go guards a missing database, trims the reason and writes an audit event in the same transaction for both outcomes)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/mandates/recovery.go` (lines `19-110`)
- **Category**: `Reliability / Auditability`
- **Evidence**: `ListAuthorizationAttempts` (internal/mandates/recovery.go:19) and `ResolveAuthorizationAttempt` (line 44) dereference `p.pool` without nil guards. On `not_created` (lines 72-78) and `link` (line 109), neither `recovery.go` nor `internal/web/mandate_recovery_handlers.go:80-85` writes an `app.audit_events` record (unlike the native bank path at line 71 of `mandate_recovery_handlers.go`). `ResolveAuthorizationAttempt` also stores `reason` untrimmed and runs the post-remote `saveAuthorization` under caller `ctx`.
- **Impact**: Manual authorization recovery actions lack immutable entries in `app.audit_events`, inconsistent with native bank recovery. Nil-pool calls panic, and client disconnects right after remote lookup drop the recovery write.
- **Recommendation**: Add `p == nil || p.pool == nil` checks, trim `reason`, use a bounded `context.WithoutCancel(ctx)` for `saveAuthorization`, and record an `app.audit_events` entry in the same DB transaction for both `not_created` and `link` resolutions.

### 50. [MEDIUM] ListDeliveries swallows database errors and masks outages as an empty inbox

- [x] **Status**: fixed (internal/notifications/store.go returns database errors and the notification list answers 503 instead of an empty inbox)
- **Shard**: `13_internal_comms_docs_misc`
- **File**: `internal/notifications/store.go` (lines `548-575`)
- **Category**: `Reliability & Error Handling`
- **Evidence**: ListDeliveries(recipient string) []Delivery (lines 548-575) executes s.pool.Query(db.WithTenantContext(context.Background(), recipient, ""), ...) and returns []Delivery{} when err != nil, scanErr != nil, or rows.Err() != nil. In internal/web/credit_notice_handlers.go:61, myNotifications writes HTTP 200 {"notifications": s.runtime.Notifications.ListDeliveries(user.ID)}.
- **Impact**: A database outage, connection error, or scan failure is silently swallowed and returned to the user as HTTP 200 with an empty notification list, hiding critical payment/collection/dispute notices without any error signal.
- **Recommendation**: Replace or supplement ListDeliveries with ListDeliveriesContext(ctx context.Context, recipient string) ([]Delivery, error) that propagates the request context and returns query/scan/rows errors, and update myNotifications to return 503 Service Unavailable on failure.

### 51. [MEDIUM] Prometheus exporter can emit duplicate metric families when dotted and underscored names collide

- [x] **Status**: fixed (internal/observability/store.go gives dotted and underscored names one metric, so no family is exported twice)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/observability/store.go` (lines `74-142`)
- **Category**: `observability`
- **Evidence**: metricName (lines 74-88) permits both '.' and '_', while Prometheus() (lines 124, 134) maps '.' to '_' via strings.ReplaceAll(key, ".", "_") without merging duplicate keys.
- **Impact**: If both a dotted and underscored metric name (e.g., http.requests and http_requests) are recorded, Prometheus() emits two separate # TYPE blocks for the same metric name, causing Prometheus/OpenMetrics scrapers to reject the entire scrape payload.
- **Recommendation**: Normalize '.' to '_' inside metricName() (or merge colliding counters and duration summaries before rendering in Prometheus()).

### 52. [MEDIUM] Onboarding Reconcile swallows all errors and DB reconciliation overwrites rejected state with expired

- [x] **Status**: fixed (internal/onboarding/postgres.go returns reconciliation errors, and migration 236 keeps a refused business refused when its bank check expires)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/onboarding/postgres.go` (lines `265-295`)
- **Category**: `Reliability / State Machine`
- **Evidence**: `PostgresStore.Reconcile` (internal/onboarding/postgres.go:265-295) returns `nil` on every error (`s.pool.Query`, `rows.Scan`, `rows.Err`, and `s.Get`), making failures indistinguishable from zero expired profiles. In addition, `app.reconcile_supplier_onboarding` (db/migrations/047_supplier_onboarding_readiness.sql:84-94) unconditionally sets `readiness_state = 'expired'`, even when `kyb_state` is `'rejected'`, contradicting `summarize` (internal/onboarding/store.go:431), which prioritizes `'rejected'` over `'expired'`.
- **Impact**: Transient database failures silently suppress onboarding reconciliation reporting and callers cannot alert or retry. Businesses rejected during KYB can have their displayed readiness downgraded from `rejected` to `expired` after 72 hours of pending settlement verification.
- **Recommendation**: Return `([]Profile, error)` (or log/metric errors explicitly) from `Reconcile` so worker/caller monitoring catches failures, and update `app.reconcile_supplier_onboarding` to preserve `readiness_state = 'rejected'` when `kyb_state = 'rejected' OR settlement_state = 'rejected'`.

### 53. [MEDIUM] Onboarding decision helpers allow unversioned/non-expiring approvals and omit billing rejection state

- [x] **Status**: fixed (internal/onboarding/store.go requires a reference, a version and, for approvals, a future expiry, and counts a billing refusal as refused)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/onboarding/store.go` (lines `252-304, 379-396, 418-436`)
- **Category**: `Reliability / State Machine`
- **Evidence**: In internal/onboarding/store.go: `RecordKYBDecision` (line 252) and `RecordSettlementDecision` (line 289) delegate with `providerReference=""` and `expectedVersion=0`, bypassing both optimistic locking and provider-reference binding. `RecordKYBDecisionForReference` (lines 256-270) accepts `state == "approved"` with a zero or past `expires` timestamp; `summarize` (line 418) and `app.consumer_retailer_ready` treat `NULL`/zero `kyb_expires_at` as never expiring. `Store.Reconcile` (lines 379-396) does not expire pending settlement verifications after 72 hours (diverging from PostgreSQL). `summarize` (line 431) omits `p.BillingState == "rejected"` from the `"rejected"` state check (while line 433 checks `p.BillingState == "expired"`).
- **Impact**: Stale/unversioned decision calls can overwrite newer verification submissions; missing `expiresAt` grants indefinite KYB approval; a rejected billing setup displays as `incomplete`/`provider_review` instead of `rejected`; and in-memory tests miss 72-hour settlement expiry behavior.
- **Recommendation**: Require `providerReference != ""` and `expectedVersion > 0` for decision updates, require a future non-zero `expiresAt` when approving KYB, expire stale pending settlement checks after 72 hours in `Store.Reconcile`, and include `p.BillingState == "rejected"` in `summarize`.

### 54. [MEDIUM] ProposeChange locks active obligation before idempotency check and skips microsecond truncation

- [x] **Status**: fixed (internal/operations/approvals.go answers a retry before locking the active sale and compares times to the microsecond)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/operations/approvals.go` (lines `173-187`)
- **Category**: `reliability_concurrency`
- **Evidence**: ProposeChange invokes financialSnapshot(ctx, tx, in.ObligationID, true) on line 173 (locking the obligation and schedule rows and rejecting non-ACTIVE obligations) before checking idempotency in app.admin_change_requests on line 178. Line 178 also compares expires_at=$7 against untruncated in.ExpiresAt (unlike businesspolicy/store.go:196, which truncates to time.Microsecond to match PostgreSQL timestamptz precision).
- **Impact**: Exact retries fail with "proposal ID was reused with different details" when in.ExpiresAt contains sub-microsecond nanoseconds, and fail with "only an active obligation can be changed" if the obligation closed/settled after the original proposal succeeded — breaking safe idempotent retry semantics.
- **Recommendation**: Truncate in.ExpiresAt = in.ExpiresAt.Truncate(time.Microsecond) at function entry and perform the idempotency lookup against app.admin_change_requests before calling financialSnapshot(..., true).

### 55. [MEDIUM] operations/postgres.go drops caller context, omits ActionType on replay, and leaves ListForOrganization unbounded

- [x] **Status**: fixed (internal/operations/postgres.go keeps the caller's context for write-offs, compares the action type on a retry and lists 200 actions per page)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/operations/postgres.go` (lines `57-62`)
- **Category**: `reliability_concurrency`
- **Evidence**: adjust (line 57) ignores caller context and creates db.WithTenantContext(context.Background(), actor, org); loadOperationTx replay comparison (line 96) omits existing.ActionType != kind; ListForOrganization (lines 226-247) executes an unbounded SELECT without LIMIT or db.SetTenantContext.
- **Impact**: Cancelled or timed-out adjustments cannot abort DB work and continue holding row locks on app.obligations and app.fees. Organizations with large operational histories trigger unbounded memory usage on ListForOrganization (invoked by feeWaivers in internal/web/runtime.go:692).
- **Recommendation**: Add context-aware WriteOff/WaiveFee methods so HTTP request cancellation propagates cleanly, verify existing.ActionType != kind on replay, and add bounded pagination (plus a dedicated SUM SQL query for feeWaivers instead of loading every row).

### 56. [MEDIUM] app.outbox_events lacks RLS while granting kredit_app broad cross-tenant SELECT/UPDATE

- [x] **Status**: fixed (db/migrations/245_outbox_append_only_for_api.sql lets the API add events but not read their contents or change them)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/outbox/store.go` (lines `52-60`)
- **Category**: `Tenant Isolation & Defense-in-Depth`
- **Evidence**: app.outbox_events (created in db/migrations/016_financial_core_hardening.sql:60) has no RLS enabled in any migration, while infra/postgres/roles.sql:50-51 grants SELECT, INSERT, UPDATE on ALL TABLES in app to both kredit_app and kredit_worker. Separately, internal/jobs/client.go:405-409 inserts job.Args.Payload::jsonb without validating JSON first, retrying malformed payloads 10 times instead of cancelling.
- **Impact**: Because app.outbox_events stores cross-tenant notification, billing, and operation payloads without RLS, any API-side SQL/repository flaw or compromised query path running as kredit_app can read or mutate outbox events across all tenants even though the API only needs to append events. Malformed webhook JSON payloads consume 10 retry attempts before discarding.
- **Recommendation**: Restrict kredit_app to INSERT (or scoped AppendTx via SECURITY DEFINER) on app.outbox_events—revoking SELECT and UPDATE from kredit_app—or add tenant ownership and RLS policies if API reads are ever needed. In ProviderWebhookWorker.Work, validate json.Valid(job.Args.Payload) up front and return river.JobCancel on invalid JSON.

### 57. [MEDIUM] Outbox Claim uses N+1 updates, bypasses backoff on lease expiry, and DispatchOnce strands rows on cancellation

- [x] **Status**: fixed (internal/outbox/store.go claims a batch in one statement, delays events that keep outliving their lease, and saves results after cancellation)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/outbox/store.go` (lines `86-135`)
- **Category**: `Reliability & Performance`
- **Evidence**: In internal/outbox/dispatcher.go:48-65, DispatchOnce loops sequentially over up to 500 claimed events without checking ctx.Err(); on mid-batch cancellation, remaining events still call Publish and MarkFailed/MarkPublished with the cancelled ctx. In internal/outbox/store.go:126-132, Claim issues one UPDATE ... RETURNING query per event inside the locking transaction (up to 500 round trips). At lines 86-100, expired-lease recovery resets state='failed', available_at=now() regardless of attempts, bypassing Dispatcher's 24h extended backoff at attempts>=10 (dispatcher.go:50-53).
- **Impact**: A cancelled shutdown/budget mid-batch leaves remaining claimed outbox rows stuck in 'processing' for the full 10-minute lease instead of returning promptly to pending. Claim's N+1 update loop holds row locks unnecessarily long under load (risking lock/statement timeouts). A poison-pill event that crashes or hangs past 10 minutes retries every 10 minutes forever with no backoff cap or dead-lettering.
- **Recommendation**: Break out of DispatchOnce when ctx.Err() != nil and release remaining unclaimed events (and perform MarkPublished/MarkFailed using a short context.WithoutCancel context). Replace Claim's per-row UPDATE loop with a single CTE bulk UPDATE ... FROM claimed RETURNING. In expired-lease recovery, apply exponential/extended backoff when attempts >= 10 instead of resetting available_at=now().

### 58. [MEDIUM] PaymentClaims ListFor* methods panic on any database or context error

- [x] **Status**: fixed (internal/paymentclaims/postgres.go replaces the reads that panicked with reads that return errors)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/paymentclaims/postgres.go` (lines `155-172`)
- **Category**: `reliability`
- **Evidence**: In internal/paymentclaims/postgres.go:155-172, ListForObligation, ListForBuyer, and ListForSupplier panic with `panic(fmt.Errorf(...))` on any error returned by ReadForObligation/ReadForBuyer/ReadForSupplier (including transient DB errors, context cancellation, or missing tenant context).
- **Impact**: Any database blip, timeout, client disconnect, or unauthenticated internal call to those interface methods triggers a runtime panic instead of returning a controlled error (risking process crash in background workers or non-recovered goroutines).
- **Recommendation**: Migrate callers to the error-returning `ReadFor*` methods and retire or change the panicking `ListFor*` signatures on `paymentclaims.Service` to return `([]Claim, error)`.

### 59. [MEDIUM] ReverseContext overwrites paid/invoiced collection fees to refunded without refund evidence

- [x] **Status**: fixed (Reversing a payment whose fee was billed or paid now leaves a credit balance on the bill with an audit event, and the settlement state check ignores case; internal/billing/splits.go)
- **Shard**: `07_internal_money_core`
- **File**: `internal/payments/postgres.go` (lines `358, 434-444`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In `internal/payments/postgres.go:434-444`, reversing a payment with `CollectionFeeKobo > 0` runs `UPDATE app.fees SET state='refunded' WHERE payment_id=$1::uuid AND fee_type='collection' RETURNING amount_kobo-waived_kobo` without checking `state = 'accrued'`, `collected_kobo`, or `app.fee_invoice_lines`, and posts `DR PLATFORM_COLLECTION_REVENUE / CR SUPPLIER_FEE_RECEIVABLE` for `remainingFee`. Meanwhile `internal/billing/invoices.go:355` sets invoiced fees to `state = 'paid'`. Separately, line 358 checks `a.settlement_state='reversed'` case-sensitively whereas `db/migrations/219_payment_evidence_and_commitments.sql:79` uses `lower(COALESCE(a.settlement_state,''))='reversed'`.
- **Impact**: Reversing a collected payment whose collection fee was already invoiced and paid silently overwrites the `'paid'` fee row to `'refunded'` without creating a refund/credit-note record, potentially driving `SUPPLIER_FEE_RECEIVABLE` negative with no operator reconciliation trail. A provider writing `'REVERSED'` in uppercase would also block legitimate reversal.
- **Recommendation**: Guard the `app.fees` update with `state = 'accrued'` and handle already-invoiced or `'paid'` collection fees explicitly via a credit-balance/refund ledger workflow (or fail closed with an explicit operator-review error requiring a refund receipt). Align `ReverseContext` line 358 to `lower(COALESCE(a.settlement_state,''))='reversed'`.

### 60. [MEDIUM] retry_job and retry_webhook requeue discarded River jobs without raising max_attempts

- [x] **Status**: fixed (internal/platformops/controls.go raises max_attempts when it requeues a discarded job)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformops/controls.go` (lines `326-344`)
- **Category**: `reliability_concurrency`
- **Evidence**: Both case "retry_job" (line 327) and case "retry_webhook" (line 339) execute UPDATE jobs.river_job SET state='available',scheduled_at=now(),finalized_at=NULL WHERE ... AND state IN ('retryable','discarded','cancelled') without updating max_attempts.
- **Impact**: Discarded jobs have typically already reached attempt == max_attempts. Resetting only state='available' without raising max_attempts causes River retry handling to exhaust immediately or fail silently after the command records state='APPLIED', leaving failed webhooks and jobs permanently stuck.
- **Recommendation**: Bump max_attempts (e.g., max_attempts = GREATEST(max_attempts, attempt + 1) up to a bounded cap) when requeuing discarded/cancelled jobs, and include attempt and max_attempts in preview impact and command result metadata.

### 61. [MEDIUM] Resolving one financial review acquires SHARE table locks on 11 core financial tables

- [x] **Status**: fixed (internal/platformops/financial_review.go resolves a review without locking the money tables; a later difference reopens it at the next refresh)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformops/financial_review.go` (lines `111-125`)
- **Category**: `reliability_concurrency`
- **Evidence**: Line 116 invokes app.financial_review_differences(true), which (db/migrations/119_launch_financial_boundaries.sql:81) runs LOCK TABLE app.obligations,app.credit_requests,app.payments,app.collection_attempts,app.settlement_events,app.repayment_schedules,app.schedule_items,app.disputes,ledger.transactions,ledger.postings,ledger.accounts IN SHARE MODE while the transaction already holds advisory locks ('financial-review-refresh' and 746219830045) plus row locks on platform_role_assignments, users, and financial_review_cases.
- **Impact**: Resolving any single financial review case stalls all concurrent tenant writes (payments, collections, activations, disputes, ledger postings) across the entire platform until the full discrepancy view completes, creating severe lock-contention and availability risk as data volume grows.
- **Recommendation**: Verify resolution against targeted per-case queries with row-level FOR SHARE locks scoped to (kind, target_id) rather than platform-wide SHARE table locks on all 11 tables, or run full-portfolio consistency checks asynchronously with a bounded lock_timeout.

### 62. [MEDIUM] RefreshFinancialReviews retains stale owner_id on reopen and queries discrepancies twice

- [x] **Status**: fixed (internal/platformops/financial_review.go clears the owner on reopening and reads the differences once)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformops/financial_review.go` (lines `16-57`)
- **Category**: `reliability_concurrency`
- **Evidence**: RefreshFinancialReviews (lines 25-29) runs ON CONFLICT(kind,target_id) DO UPDATE SET expected=EXCLUDED.expected,actual=EXCLUDED.actual,last_seen_at=now(),state='OPEN',resolved_at=NULL — leaving owner_id populated from the prior resolved case and always recording action='DETECTED' (line 48). Line 52 calls app.financial_review_differences(false) a second time in the same Read Committed transaction. Line 16 also omits a nil check on s/s.pool and a context timeout.
- **Impact**: A reappearing financial discrepancy stays locked to the previous (possibly revoked or inactive) reviewer, preventing others from claiming it without platform-owner takeover. Double evaluation of the multi-table discrepancy view doubles DB cost and can observe inconsistent snapshots.
- **Recommendation**: Reset owner_id = NULL (and emit 'REOPENED' when OLD state was 'RESOLVED') on reopen, materialize app.financial_review_differences(false) once into a CTE/slice within the transaction, and add a nil guard plus context.WithTimeout.

### 63. [MEDIUM] bankdebit recovery methods panic on nil or uninitialized Store and lack absent-storage test coverage

- [x] **Status**: fixed (internal/providers/bankdebit/recovery.go returns unavailable instead of crashing when storage is absent)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/bankdebit/recovery.go` (lines `14-15, 43-44, 72-77`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: Pending (line 15), Review (line 44), and Resolve (line 77) call s.pool.Begin(ctx) directly without checking s == nil || s.pool == nil, unlike Store.tx (enrollment.go:93), Create (line 106), and Load (line 125). enrollment_storage_test.go covers absent storage only for Create, Load, Begin, Confirm, and CancelDraft.
- **Impact**: Invoking Pending, Review, or Resolve on a nil or zero-value Store causes an unhandled nil-pointer dereference panic instead of returning ErrEnrollmentUnavailable.
- **Recommendation**: Guard Pending, Review, and Resolve with if s == nil || s.pool == nil { return ..., ErrEnrollmentUnavailable } (matching enrollment.go) and add those three methods to TestEnrollmentAbsentStorageReturnsUnavailable in enrollment_storage_test.go.

### 64. [MEDIUM] bankdebit Store.Pending truncates stuck enrollments at 100 rows without pagination or COALESCE

- [x] **Status**: fixed (internal/providers/bankdebit/recovery.go and internal/mandates/recovery.go page through interrupted requests with a cursor and tolerate a missing business id)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/bankdebit/recovery.go` (lines `26-38`)
- **Category**: `Reliability & Operations`
- **Evidence**: Pending executes SELECT provider,reference,input->>'BusinessID',created_at FROM app.bank_debit_enrollments WHERE state='STARTED' ORDER BY created_at LIMIT 100 with no pagination cursor, offset, or total count, and no COALESCE around input->>'BusinessID'.
- **Impact**: During a provider outage or burst of failed enrollments producing more than 100 STARTED rows, newer stuck authorizations are silently hidden from operators until older rows are resolved. A NULL BusinessID in JSON also fails scanning the entire page.
- **Recommendation**: Add cursor pagination (e.g., (created_at, provider, reference)), return a has_more flag or total count, and use COALESCE(input->>'BusinessID',''). Consider also exposing updated_at so operators can see which entries have passed the 2-minute review cooldown.

### 65. [MEDIUM] Hardcoded 23-bank Flutterwave direct-debit list is reused for seller settlement payouts

- [x] **Status**: fixed (internal/providers/flutterwave/settlement.go loads the payout bank list from Flutterwave; the direct-debit list in banks.go stays a documented fixed list)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/flutterwave/banks.go` (lines `8-14`)
- **Category**: `Reliability & Domain Separation`
- **Evidence**: Banks returns a hardcoded list of 23 direct-debit banks dated 2026-09-16 (mixing 3-digit CBN codes and 6-digit NIP codes). internal/web/runtime.go:337 reuses the native collector directly as settlement.Provider when Flutterwave is the configured settlement provider.
- **Impact**: When Flutterwave is used for seller settlement, sellers are restricted to only those 23 direct-debit banks rather than Flutterwave's full payout bank directory, and the hardcoded list will silently drift out of date as bank support changes.
- **Recommendation**: Separate direct-debit bank eligibility from settlement payout banks (fetch GET /banks/NG for settlement.Provider.Banks, keeping the direct-debit list scoped to CompleteEnrollment and refreshing it via config/API rather than a static literal).

### 66. [MEDIUM] ValidateCustomerInput omits email/phone format and field-length bounds, causing preventable PENDING registration lockouts

- [x] **Status**: fixed (internal/providers/mono/customer.go checks email, phone and lengths in letters before the registration is saved)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/customer.go` (lines `47-57`)
- **Category**: `Reliability & Input Validation`
- **Evidence**: ValidateCustomerInput only checks non-empty Email and Phone with no format check, imposes no max length on FirstName, LastName, Email, Phone, or ConsentVersion, and validates len(in.Address) > 100 in UTF-8 bytes rather than rune count. internal/web/mono_handlers.go commits a PENDING row in app.customer_registration_attempts before calling CreateCustomer.
- **Impact**: A malformed email/phone or multibyte address passes pre-flight validation, commits a PENDING registration fence, gets rejected by Mono with HTTP 400, and locks the business out of registration until an administrator manually reviews and clears the attempt.
- **Recommendation**: Validate Email format (net/mail + domain check + max length), Phone format (digit/E.164 regex matching bankdebit), max rune lengths for all string fields, and utf8.RuneCountInString(in.Address) <= 100 before committing the PENDING fence.

### 67. [MEDIUM] Mono CancelMandate rejects "successful" envelope status unlike every other Mono method

- [x] **Status**: fixed (internal/providers/mono/mono.go CancelMandate accepts both success words)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/mono.go` (lines `214-226`)
- **Category**: `Reliability & API Contract`
- **Evidence**: CancelMandate checks if out.Status != "success" instead of !successfulEnvelope(out.Status) ("success" or "successful"), unlike every other method in internal/providers/mono/.
- **Impact**: If Mono returns "status": "successful" (consistent with its other v2/v3 endpoints) from PATCH /v3/payments/mandates/{id}/cancel, CancelMandate fails after the remote cancellation already succeeded, leaving local state out of sync.
- **Recommendation**: Use !successfulEnvelope(out.Status) in CancelMandate (and optionally follow up with GetMandate verification or test both "success" and "successful" responses).

### 68. [MEDIUM] Mono Banks fails the entire directory if any provider entry lacks a valid unique nip_code

- [x] **Status**: fixed (internal/settlement/provider.go UsableBanks drops unusable or repeated bank rows; Mono uses it in internal/providers/mono/settlement.go)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/settlement.go` (lines `14-32`)
- **Category**: `Reliability & Availability`
- **Evidence**: Banks appends every entry's NIPCode verbatim and passes the slice to settlement.ValidateBanks, which rejects the entire list if any single item has an empty, non-3-to-6-digit, or duplicate bank code.
- **Impact**: If Mono's /v3/banks/list contains even one wallet/fintech row with a missing or duplicate nip_code, the entire bank directory fails and blocks bank selection for every seller.
- **Recommendation**: Filter out entries with empty/invalid nip_code and deduplicate deterministically (or report anomalies via metrics/logs) before calling settlement.ValidateBanks, failing only when the resulting valid list is empty.

### 69. [MEDIUM] Paystack Banks hardcodes perPage=100 without pagination, silently dropping Nigerian banks

- [x] **Status**: fixed (internal/providers/paystack/settlement.go follows every page of the bank list and refuses an endless one)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/paystack/settlement.go` (lines `13-19`)
- **Category**: `Reliability & Completeness`
- **Evidence**: Banks queries "/bank?country=nigeria&currency=NGN&perPage=100" once without following Paystack pagination metadata or cursors.
- **Impact**: Nigeria has more than 100 commercial banks, MFBs, and fintechs in Paystack's directory; banks beyond the first page of 100 are silently omitted, blocking sellers at those institutions from registering settlement accounts.
- **Recommendation**: Use cursor pagination (use_cursor=true&next=...) or page iteration with a bounded page limit until all banks are collected, deduplicating if needed before calling settlement.ValidateBanks.

### 70. [MEDIUM] Settlement CreateDestination omits email validation and misclassifies pre-creation resolve errors as unknown

- [x] **Status**: fixed (internal/providers/paystack and flutterwave settlement.go check email first, report lookup failures as not created, and Paystack compares names ignoring case and spacing)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/paystack/settlement.go` (lines `25-58`)
- **Category**: `Reliability & Error Classification`
- **Evidence**: paystack.CreateDestination does not validate in.Email before posting "primary_contact_email": in.Email, and rejects the already-created subaccount with settlement.ErrUnknown if out.Name != holder.Name (case/whitespace sensitive). flutterwave/settlement.go:17-38 similarly omits in.Email == "" validation and maps errors from the read-only POST /accounts/resolve call (before /subaccounts is invoked) to settlement.ErrUnknown.
- **Impact**: Missing emails trigger avoidable remote 400 failures that strand registrations as settlement.ErrUnknown; Flutterwave pre-creation resolve errors falsely imply a subaccount may have been created; and harmless name normalization on Paystack strands an already-created subaccount.
- **Recommendation**: Validate required email format before making any external call in both Paystack and Flutterwave CreateDestination, return a distinct non-ambiguous error for read-only account-resolve failures prior to subaccount creation, and compare normalized (trimmed/case-folded) account names when validating Paystack's response.

### 71. [MEDIUM] Schedule evaluatePostgres swallows all DB errors and mixes DB now() with caller timestamp

- [x] **Status**: fixed (Schedule evaluation returns its errors and uses the caller's time throughout; internal/schedules/store.go)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/schedules/store.go` (lines `801-822`)
- **Category**: `reliability`
- **Evidence**: In internal/schedules/store.go:801-822, `evaluatePostgres` discards the `UPDATE` error (`_, _ = s.pool.Exec(...)`), returns `nil` on `Query` error or `rows.Err()`, and silently drops rows that fail `Scan`. It also compares `due_at <= $1` (caller-supplied `now`) in `WHERE` while computing `CASE WHEN now() < due_at ...` using PostgreSQL `now()`.
- **Impact**: Failures evaluating overdue schedules are completely invisible and return `nil` (indistinguishable from no open items). Calling `evaluatePostgres` with a timestamp different from DB wall clock produces inconsistent state transitions.
- **Recommendation**: Return `([]Item, error)` (or add an error-returning `EvaluateContext` and migrate callers), propagate Exec/Query/Scan/Err failures, and use `$1` consistently in both the `CASE` expression and `WHERE` clause.

### 72. [MEDIUM] Settlement readPayout queries inside open rows lifecycle, ignores overflow, and clamps over-payouts

- [x] **Status**: fixed (internal/settlement/receipts.go reads a payout in one statement with overflow checks and reports an overpayment instead of hiding it)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/settlement/receipts.go` (lines `102-121`)
- **Category**: `reliability`
- **Evidence**: In internal/settlement/receipts.go:102-121, `readPayout` iterates `rows` from `app.seller_settlement_receipts` with `defer rows.Close()`, then immediately runs `tx.QueryRow(... app.split_fee_allocations ...)` on the same transaction before closing `rows` or checking `rows.Err()`. Additionally, lines 110-114 unmarshal `raw` a second time into an unused `frozen` struct, and lines 106-119 accumulate `v.Paid`, `v.Returned`, and `v.Outstanding` with unchecked `int64` arithmetic and `max(0, ...)`.
- **Impact**: If scanning `app.seller_settlement_receipts` encounters a mid-stream error, the subsequent `tx.QueryRow` executes before `rows.Err()` is inspected (resulting in a misleading `conn busy` or shadowed error); unchecked arithmetic and `max(0, ...)` can silently mask integer overflow or an over-payout (`v.Paid - v.Returned > v.Collected - allocated`).
- **Recommendation**: Explicitly call `rows.Close()` and check `rows.Err()` before issuing the `split_fee_allocations` query. Use `ledger.CheckedAdd`/`CheckedSub`, return an explicit anomaly error if net payout exceeds collectible proceeds instead of clamping to zero, and either verify the frozen fee against `allocated` or remove the dead `frozen` unmarshal.

### 73. [MEDIUM] support.Store omits tenant/RLS context and organization scoping on case mutations and reads

- [x] **Status**: fixed (Support cases are read and changed with the tenant and organization set; internal/support/store.go)
- **Shard**: `13_internal_comms_docs_misc`
- **File**: `internal/support/store.go` (lines `76-283`)
- **Category**: `Tenant Isolation & Reliability`
- **Evidence**: OpenWithNoteEvents (lines 76-117), TransitionContext (lines 136-176), Timeline (lines 195-217), Get (lines 219-231), Read (lines 234-250), and ReadForOrganization (lines 261-283) execute queries against app.support_cases and app.support_case_events without setting app.current_user_id or app.current_organization_id, and TransitionContext/Read/Get/Timeline take only caseID without an organizationID or db.TenantFromContext check. Timeline also returns nil on DB error and Get returns (Case, bool) conflating DB errors with missing cases.
- **Impact**: Because app.support_cases currently uses a permissive runtime RLS policy (current_user IN ('kredit_app','kredit_worker')), tenant isolation depends entirely on caller-side checks before calling support.Store; any caller omitting an explicit organizationID check can read or transition another tenant's case. Also, callers of Get/Timeline cannot distinguish DB outages from missing records.
- **Recommendation**: Require tenant context (set_config for app.current_user_id and app.current_organization_id) and explicit organizationID scoping in TransitionContext and Read alongside migrating app.support_cases to tenant-scoped RLS, and return explicit errors from Timeline and Get (or remove them in favor of Read).

### 74. [MEDIUM] Data race in tradelines PostgresStore.ForContext reading transactionalActivationHandler

- [x] **Status**: fixed (ForContext holds the read lock while copying the activation handler; internal/tradelines/postgres.go)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/tradelines/postgres.go` (lines `40-44, 604-606`)
- **Category**: `concurrency`
- **Evidence**: In internal/tradelines/postgres.go:604-606, `ForContext` copies `s.transactionalActivationHandler` without holding `s.mu.RLock()`, whereas `SetTransactionalActivationHandler` (lines 40-44) writes it under `s.mu.Lock()` and `RecordDrawdownReceipt` (lines 222-224) reads it under `s.mu.RLock()`.
- **Impact**: A data race occurs if `ForContext` runs concurrently with `SetTransactionalActivationHandler` during startup or reconfiguration.
- **Recommendation**: Hold `s.mu.RLock()` inside `ForContext` when reading `s.transactionalActivationHandler` (and any mutable hook fields copied onto the facade).

### 75. [MEDIUM] Trade-line mutations rewrite all historical drawdowns/reservations/outbox rows and mutate org context mid-tx

- [x] **Status**: fixed (Only changed drawdowns and reservations are written and announced, and the business identity is restored right after the dispute audit row; internal/tradelines/postgres.go)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/tradelines/postgres.go` (lines `439-538`)
- **Category**: `concurrency`
- **Evidence**: In internal/tradelines/postgres.go:439-538, `persistAggregateTx` iterates over every drawdown and every reservation on `trade_line_id` and executes `INSERT ... ON CONFLICT DO UPDATE` for each row on every single mutation (even Suspend/Resume/ReduceLimit), and `appendAggregateEventsTx` attempts to insert outbox events for every drawdown's current state on every mutation. Line 476 also calls `set_config('app.current_organization_id', line.SupplierOrganizationID, true)` mid-loop when a buyer resolves a receipt dispute.
- **Impact**: O(N) write amplification and row-lock churn per mutation on active trade lines degrades performance and increases lock contention/deadlock risk as drawdown history grows. Changing `app.current_organization_id` mid-transaction unexpectedly widens the remaining statements of a buyer-scoped transaction into supplier scope.
- **Recommendation**: Track dirty drawdown/reservation IDs and upsert/emit outbox events only for the specific records modified by the operation, and emit receipt-dispute audit events via a narrow SECURITY DEFINER function or at the very end of the transaction without altering `app.current_organization_id` mid-loop.

### 76. [MEDIUM] Trade-lines PostgresStore masks DB outages as not-found, empty lists, or buyer mismatch

- [x] **Status**: fixed (Database failures are returned as errors instead of missing lines, empty lists or buyer mismatch, and the web answers 503; internal/tradelines/postgres.go)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/tradelines/postgres.go` (lines `90-122, 155-158, 213-216, 320-325`)
- **Category**: `reliability`
- **Evidence**: In internal/tradelines/postgres.go:90-122, `Get` returns `false` on any DB/tx error and `list` returns `[]TradeLine{}` on any error from `readList`. In `loadForMutation` (lines 320-325), any error looking up `trade_line_id` from `drawdowns` returns `"drawdown not found"`. In `ConfirmDrawdown` (line 155) and `RecordDrawdownReceipt` (line 213), `_ = tx.QueryRow(... app.can_purchase ...).Scan(&allowed)` discards DB errors.
- **Impact**: Database outages, timeouts, and permission errors are masked as missing trade lines, empty lists, or `"buyer mismatch"` errors instead of surfacing retryable service errors.
- **Recommendation**: Propagate database errors explicitly via error-returning `GetContext`/`ReadFor*` methods, distinguish `pgx.ErrNoRows` from operational errors in `loadForMutation`, and check/return errors from `app.can_purchase` queries before continuing in the transaction.

### 77. [MEDIUM] Privacy export leaks unfiltered support_case_events.note and leaves app.current_user_id set to the requester

- [x] **Status**: fixed (Staff notes are withheld from the export and the reviewer identity is restored afterwards; internal/usercontrol/export.go)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/usercontrol/export.go` (lines `55`)
- **Category**: `Privacy & Tenant Context Hygiene`
- **Evidence**: (1) internal/usercontrol/export.go:55 exports support_history with SELECT e.id,e.case_id,e.action,e.note,e.created_at FROM app.support_case_events e JOIN app.support_cases c ON c.id=e.case_id WHERE c.opened_by=$1::uuid. In internal/support/store.go:106,168, app.support_case_events has no visibility column and stores free-text operator notes from state transitions directly in note. (2) In internal/usercontrol/store.go:838-860, CompletePrivacyWithReason switches app.current_user_id to r.RequesterUserID to build the export (line 840) and then inserts into app.privacy_exports (line 851) and app.privacy_request_events (line 856) without resetting app.current_user_id back to secondApprover (contrast internal/identity/native_actions.go:293 which explicitly resets app.current_user_id back to actor).
- **Impact**: Any internal operator triage remarks, risk/fraud notes, or third-party references written into support_case_events.note are disclosed directly to the requester inside their downloadable privacy export. Leaving app.current_user_id set to the data subject after building the export creates a latent misattribution/RLS hazard for any future trigger or policy inserted after export generation.
- **Recommendation**: Add an explicit visibility column ('customer' vs 'internal') to app.support_case_events and filter support_history to visibility='customer' in privacyExportPayload (with a migration defaulting historical ambiguous notes to internal review). Wrap the subject scope switch in CompletePrivacyWithReason so app.current_user_id is immediately restored to secondApprover via defer before writing privacy_exports and privacy_request_events.

### 78. [MEDIUM] Unbounded SQL list queries, pre-cap full-table jsonb_agg in privacy export, and unbounded in-memory maps/slices

- [x] **Status**: fixed (Every named list is bounded and has older pages, and the export stops at its size limit; `internal/usercontrol/store.go`)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/usercontrol/export.go` (lines `59-70`)
- **Category**: `Reliability & Resource Exhaustion`
- **Evidence**: Multiple store list queries omit LIMIT/pagination completely: internal/audit/store.go:207 (ReadForOrganization), internal/identity/native.go:186 (NativeLookup.List), internal/relationships/store.go:147-152 (PostgresStore.List), internal/usercontrol/store.go:511 (ListRecoveries), and internal/usercontrol/store.go:639 (listPrivacy for both ListPrivacyForUser and ListPrivacyReview). Additionally, internal/usercontrol/export.go:60-68 aggregates entire tables via jsonb_agg into Go memory before checking if total > 10*1024*1024. In-memory stores also grow without bounds: internal/audit/store.go:65 appends to Store.events indefinitely, and internal/usercontrol/store.go:218-228 never evicts expired fingerprint keys from Store.rate.
- **Impact**: Active suppliers, long-lived accounts, or large export subjects can cause query timeouts, excessive PostgreSQL memory usage, or Go API OOMs. The privacy export 10 MB guard runs too late to prevent allocating oversized JSONB payloads in Postgres and Go. Unbounded Store.rate leaks memory per unique fingerprint in memory-store mode.
- **Recommendation**: Add keyset pagination with bounded page sizes (e.g., default 50, max 200) to all list endpoints and store methods. In privacyExportPayload, enforce a row cap or SQL-side cumulative byte check before aggregating large sections into Go memory. Periodically prune expired keys in Store.rate and bound Store.events with a ring buffer or max capacity.

### 79. [MEDIUM] TOCTOU race allows attaching evidence to resolved or withdrawn disputes

- [x] **Status**: fixed (internal/disputes/postgres.go holds the dispute row while adding evidence and refuses evidence on a closed dispute)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/credit_dispute_handlers.go` (lines `105-118,164-176`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: In internal/web/credit_dispute_handlers.go:106-114 (addBuyerDisputeEvidence) and 165-172 (addDisputeEvidence), dispute.State is checked against StateResolved/StateWithdrawn in a prior read transaction before AddEvidence opens a separate transaction and inserts into app.dispute_evidence without locking app.disputes or re-checking state (internal/disputes/postgres.go:79-97).
- **Impact**: Under concurrent dispute resolution and evidence submission, a party can attach new evidence to an already resolved or withdrawn dispute, compromising the integrity of the dispute decision record.
- **Recommendation**: Lock the parent dispute row (SELECT state FROM app.disputes WHERE id=$1::uuid FOR UPDATE) inside disputes.PostgresStore.AddEvidence and reject inserts when state IN ('RESOLVED','WITHDRAWN').

### 80. [MEDIUM] Unbounded N+1 query loops across dashboard, due worklist, reconciliation, and error-swallowing notifications

- [ ] **Status**: open (The per-sale query loops are now single batched reads (internal/web/financial_reads.go); still open: cursor pagination, which changes the API and pages, and ListDeliveries errors and limit, which belong to the notifications batch)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/dashboard_handlers.go` (lines `19-109`)
- **Category**: `Reliability & Performance`
- **Evidence**: listOrganizationPayments, listOrganizationCollections, and listOrganizationOverdue (internal/web/dashboard_handlers.go:19-109) and listOrganizationDue (internal/web/due_worklist.go:13-76) load all supplier credit requests without pagination and issue one DB query per obligation in a loop. reconcilePayments (internal/web/credit_payment_handlers.go:117-125) calls s.runtime.Ledger.GetByReference(payment.ID) once per payment with no context. myNotifications (internal/web/credit_notice_handlers.go:57-63) calls ListDeliveries (internal/notifications/store.go:548-568), which runs an unbounded query with no LIMIT and swallows all DB/scan errors returning []Delivery{}.
- **Impact**: Latency and database pool usage scale linearly/quadratically with supplier sales volume, allowing active distributors to trigger timeouts or pool exhaustion. Notification database failures silently masquerade as empty notification lists.
- **Recommendation**: Replace N+1 loops with set-based SQL projections (like reports.CustomerBalances) using cursor pagination and bounded limits, add a context-aware batched GetByReferences(ctx, ids) in internal/ledger, and return (items, error) with pagination from ListDeliveries (emitting HTTP 503 on failure).

### 81. [MEDIUM] Missing audit logs for mandate/verification recovery mutations, correction review start, and privileged read queues

- [x] **Status**: fixed (Recovery decisions, correction review starts and five staff queues are audited, on top of the existing transactional database trigger; internal/web/mandate_recovery_handlers.go)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/mandate_recovery_handlers.go` (lines `18-42, 75-84`)
- **Category**: `Auditability & Compliance`
- **Evidence**: resolveMandateAuthorization appends an audit event for the native: path (line 71) but none for the non-native ResolveAuthorizationAttempt path (line 80). resolveVerificationRequest (internal/web/verification_recovery_handlers.go:50) appends no audit event. Verified via grep that neither internal/mandates/recovery.go nor internal/buyers/verification_recovery.go inserts into app.audit_events. decideCorrection (internal/web/reports_handlers.go:320) audits Decide (line 337) but omits auditing StartReview. Privileged read handlers listMandateAuthorizations (mandate_recovery_handlers.go:18), listVerificationRequests (verification_recovery_handlers.go:15), getPlatformGovernance (platform_settings_handlers.go:257), listRecoveryReviews (user_control_handlers.go:200), and listPrivacyReviews (user_control_handlers.go:327) omit s.auditPlatformRead.
- **Impact**: High-privilege operator decisions linking or discarding bank-mandate authorization attempts and buyer identity verification intents leave no entry in app.audit_events, and several privileged queue reads go unlogged, creating gaps for incident response and regulatory audits.
- **Recommendation**: Insert app.audit_events records transactionally inside ResolveAuthorizationAttempt, ResolveVerificationAttempt, and corrections.StartReview. Call s.auditPlatformRead in listMandateAuthorizations, listVerificationRequests, getPlatformGovernance, listRecoveryReviews, and listPrivacyReviews. Related files: internal/web/verification_recovery_handlers.go:15-55, internal/web/reports_handlers.go:319-329, internal/web/platform_settings_handlers.go:257, internal/web/user_control_handlers.go:200, 327.

### 82. [MEDIUM] metaWebhook returns retryable 503 on permanent ErrInvalidDeliveryReceipt and defers cancel() inside nested loop

- [x] **Status**: fixed (Voice notes now run in a background job after the webhook has answered, and a bad status no longer blocks its batch; `internal/web/meta_handlers.go`, `internal/jobs/client.go`)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/meta_handlers.go` (lines `100-137`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: Lines 117-120 return HTTP 503 delivery_unconfirmed for every RecordMetaStatus error other than ErrDeliveryReceiptPending, including notifications.ErrInvalidDeliveryReceipt (returned by internal/notifications/meta_receipts.go:26-34 for invalid status values or invalid/future timestamps). Lines 135-136 call work, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 90*time.Second) followed by defer cancel() inside the nested entry/change loop, retaining timer contexts until metaWebhook returns. Voice-note download and AI transcription execute synchronously inside the webhook HTTP request.
- **Impact**: A single malformed or clock-skewed status callback in a Meta webhook batch triggers perpetual 503 retry storms and blocks processing of subsequent valid statuses/messages in that batch. Nested defer cancel() leaks timers for the request lifetime; synchronous voice-note processing can saturate API worker goroutines during bursts.
- **Recommendation**: Map notifications.ErrInvalidDeliveryReceipt to a non-retryable 400 (or log and continue after signature verification so one bad status cannot poison valid messages in the batch). Move change processing into a helper function (or call cancel() explicitly per iteration). Dispatch voice-note download/transcription and replies asynchronously via the durable job queue.

### 83. [MEDIUM] submitSupplierKYB calls external identity provider without a pre-committed send fence

- [ ] **Status**: open (Nothing changed: in production Mono creation is a local repeat-safe insert (internal/identity/native.go:59), so only the generic connector is exposed; closing it needs a stored attempt record and an administrator recovery step)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/onboarding_handlers.go` (lines `189-216`)
- **Category**: `Reliability & External Consistency`
- **Evidence**: submitSupplierKYB verifies profile.Version != in.ExpectedVersion outside any lock, invokes CreatePersonVerification / CreateBusinessVerification against the external identity provider (lines 204, 206), and only afterwards calls s.runtime.Onboarding.SubmitKYB (line 212) to persist the provider reference. Contrast with createRepaymentCustomer (mono_handlers.go) and settlement.Register, which persist a PENDING/STARTED send fence before calling the provider.
- **Impact**: If profile.Version advances while the external identity call is in flight (or SubmitKYB fails transiently after the provider responds), the created external verification session is orphaned with no local reference, allowing duplicate billable provider checks or manual reconciliation gaps.
- **Recommendation**: Persist an idempotent KYB submission attempt fence (PENDING/STARTED) with expected_version before calling the external identity provider, and attach the returned provider reference on completion with an admin recovery path for unconfirmed attempts.

### 84. [MEDIUM] Post-commit EmitNotification errors are silently swallowed across onboarding, payment-claim, correction, and user-control handlers

- [x] **Status**: fixed (Every message that cannot be queued is logged and counted centrally; internal/web/notification_recipients.go)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/onboarding_handlers.go` (lines `406-413`)
- **Category**: `Reliability & Financial UX`
- **Evidence**: Post-commit EmitNotification errors are discarded with _, _ = across finishOnboardingChange (internal/web/onboarding_handlers.go:406, 409, 412), createBuyerPaymentClaim and decidePaymentClaim (internal/web/payment_claim_handlers.go:89, 210), decideCorrection (internal/web/reports_handlers.go:346), and updateNotificationPreferences / createPrivacyRequest / notifyUser (internal/web/user_control_handlers.go:68, 287, 399), without logging or transactional outbox persistence.
- **Impact**: If the notification store or DB briefly fails right after a committed state transition, critical security and financial notices (verification outcomes, payment claims/decisions, privacy requests, preference changes, recovery alerts) are silently dropped with no retry or operator visibility.
- **Recommendation**: Enqueue critical notifications into app.outbox_events inside the same transaction as the state mutation (matching settlement receipts and ledger events), or at minimum log EmitNotification failures with structured request_id, event_type, and resource ID and expose failure metrics. Related files: internal/web/payment_claim_handlers.go:89, 210; internal/web/reports_handlers.go:346; internal/web/user_control_handlers.go:68, 287, 399.

### 85. [MEDIUM] Stuck PREVIEWED external commands permanently block retries; critical ownership/settings audits are non-transactional

- [x] **Status**: fixed (internal/platformops/external_commands.go lets an unfinished command be retried after 5 minutes, and ownership and settings audits are saved in the same transaction as the change)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/platform_operations_handlers.go` (lines `226-279`)
- **Category**: `Financial & Operations Reliability`
- **Evidence**: BeginExternalCommand commits a PREVIEWED row before calling Collections.Retry/Cancel (internal/web/platform_operations_handlers.go:226-248). Verified in internal/platformops/external_commands.go:59-64 that any unfinished PREVIEWED row for retry_collection or cancel_collection blocks future commands of that type for that target_id indefinitely (only resolve_unknown_submission expires after 5 minutes), with no recovery handler to resolve stuck rows. Separately, transferOwnership (internal/web/platform_settings_handlers.go:468), setPlatformGovernance (line 302), updatePlatformSetting (line 215), and soloOwnerApprove (line 390) call s.runtime.Audit.Append after tx.Commit and ignore failures.
- **Impact**: A pre-submission failure or network error during retry_collection or cancel_collection leaves the command permanently stuck in PREVIEWED and locks operators out of retrying/cancelling that collection. A crash or DB error between Commit and Audit.Append loses the audit record for critical ownership transfers, governance switches, settings changes, and solo-owner self-approvals.
- **Recommendation**: Insert immutable app.audit_events rows inside the same DB transaction for transferOwnership, setPlatformGovernance, updatePlatformSetting, and soloOwnerApprove (matching message_recovery_handlers.go:130 and internal/settlement/receipts.go:196). Add an audited reconciliation flow for stuck PREVIEWED external commands (or clear them automatically only on typed pre-submission refusals proving no provider call occurred). Related file: internal/web/platform_settings_handlers.go:215, 302, 390, 468.

### 86. [MEDIUM] NewRuntimeWithDB silently swallows DocumentScanner and notification fallback adapter init failures

- [x] **Status**: fixed (Scanner and fallback message connection failures now make the replica not ready, and saved collectors are parsed once; internal/web/runtime.go)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/runtime.go` (lines `239, 274, 309, 402, 790-793, 818, 942`)
- **Category**: `Reliability & Readiness`
- **Evidence**: At lines 790-792, documents.NewWebhookScanner errors are silently dropped, leaving documentScanner == nil without appending to providerFailures (unlike objectStore at lines 777-783). At line 818, fallback, _ = notifications.NewAdapter(...) discards construction errors without appending to providerFailures. cfg.RetainedCollections() is also called repeatedly (lines 239, 274, 309, 402, 942), silently skipping errors at lines 274 and 309 while recording duplicates at lines 239, 402, and 942.
- **Impact**: Misconfigured document scanner or fallback notification adapters do not fail /readyz (len(s.runtime.ProviderFailures) > 0), allowing production/staging replicas to accept traffic with broken scanning or fallback messaging.
- **Recommendation**: Record safe initialization failure entries in providerFailures whenever a configured DocumentScanner or fallback notification adapter fails to construct. Parse cfg.RetainedCollections() once into a local variable and append its error once.

### 87. [MEDIUM] Idempotency middleware omits critical authority routes, corrupts CSV export replays, and makes 413 check unreachable

- [x] **Status**: fixed (Missing routes need a key and repeated CSV downloads keep their headers; the 413 claim was wrong because the key check runs before the body limit; internal/web/server.go)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/server.go` (lines `192-199, 281-295, 351-380, 778-783`)
- **Category**: `Financial & Reliability`
- **Evidence**: requiresIdempotencyKey (lines 351-379) omits POST /api/v1/ops/platform-settings, POST /api/v1/ops/governance, POST /api/v1/ops/solo-owner/approve, POST /api/v1/ops/ownership/transfer, POST /api/v1/ops/website/{page}, POST /api/v1/buyer/relationships/consents, POST /api/v1/organizations/{organizationID}/distributor-imports (and subroutes), and POST /api/v1/buyer/me/verification/refresh. On replay (line 292), withIdempotency hardcodes Content-Type: application/json and drops Content-Disposition; meanwhile POST /api/v1/organizations/{organizationID}/reports/exports matches "/exports" and returns text/csv (internal/web/reports_handlers.go:134-136), which internal/idempotency/store.go:187-189 wraps into {"body": "...csv..."}. Also withBodyLimit (line 780) wraps withIdempotency with MaxBytesReader(3<<20), so oversized bodies hit io.ReadAll error (400 invalid_request, line 192) and never reach the 413 request_too_large check at line 197.
- **Impact**: Retried CSV export requests return JSON-wrapped CSV text with Content-Type: application/json and no attachment header, breaking downloads. Missing Idempotency-Key enforcement on critical authority and config routes prevents safe timeout replay after commit. Oversized uploads return HTTP 400 instead of 413.
- **Recommendation**: Add the missing mutating routes (especially /ops/platform-settings, /ops/governance, /ops/solo-owner/approve, /ops/ownership/transfer, /ops/website/, distributor-imports, and relationships/consents) to requiresIdempotencyKey. Exclude file/CSV export responses from JSON idempotency replay (or persist and restore response Content-Type and Content-Disposition with raw bytes). Check errors.As(err, &maxBytesErr) at line 193 to return 413 request_too_large.

### 88. [LOW] API self-healthcheck hardcodes port 8080 with no readiness mode; minor bootstrap-owner CLI hygiene gaps

- [x] **Status**: partially fixed (`cmd/api/main.go` now supports `-readycheck` probing fixed loopback `selfReadycheckURL` alongside `-healthcheck`)
- **Shard**: `01_cmd_all`
- **File**: `cmd/api/main.go` (lines `21, 117-143`)
- **Category**: `Operational Hygiene / Consistency`
- **Evidence**: cmd/api/main.go:21 hardcodes `selfHealthcheckURL = "http://127.0.0.1:8080/api/v1/healthz"`. While fixed loopback prevents SSRF (and docker-compose.prod.yml pins `API_ADDR: :8080`), any deployment changing `API_ADDR` breaks `-healthcheck`, and unlike `cmd/worker/main.go:291` (which probes `/readyz`), `cmd/api` exposes no `-readycheck` flag. Also note `cmd/bootstrap-owner/main.go:20, 53, 81-87`: passing `-identifier` puts PII in process args (env var is safer), `pgxpool.New` omits runtime timeouts, and `ON CONFLICT ... DO UPDATE SET reason = EXCLUDED.reason` leaves any pre-existing expiring `platform_admin` row's `expires_at` unchanged.
- **Impact**: Minor operational fragility when running the API binary on a non-8080 local port and inconsistent healthcheck/bootstrap-owner hardening.
- **Recommendation**: Keep the loopback host fixed while documenting port 8080 as immutable for `-healthcheck` (or safely parsing only a validated numeric port from `API_ADDR` for loopback), add an optional `-readycheck` flag for readiness probes, and prefer `OWNER_BOOTSTRAP_IDENTIFIER` env input + `db.Open` timeouts + `expires_at = NULL` upsert check in `cmd/bootstrap-owner`.

### 89. [LOW] WatchConnections calls signal stop() directly, restoring hard-exit signal behavior before shutdown drain

- [x] **Status**: fixed (`cmd/api/main.go` and `cmd/worker/main.go` now pass child `requestRestart` cancel func to `config.WatchConnections`, keeping `signal.NotifyContext` `defer stop()` active until exit)
- **Shard**: `01_cmd_all`
- **File**: `cmd/api/main.go` (lines `35, 84-93`)
- **Category**: `Reliability / Graceful Shutdown`
- **Evidence**: Both cmd/api/main.go:89 and cmd/worker/main.go:209 pass `stop` (from `signal.NotifyContext`) directly as the `restart` callback to `config.WatchConnections`. On auto-apply config drift, internal/config/watch_connections.go:94 calls `stop()`, which simultaneously cancels `ctx` AND unregisters OS signal interception (restoring default immediate-exit behavior), and its defer writes `state='stopped'` to `app.runtime_process_instances` before `server.Shutdown` / `schedule.Stop` / `jobClient.Stop` finish draining.
- **Impact**: If a `SIGTERM` arrives while the API or worker is draining in-flight HTTP requests or River jobs after an auto-apply config restart, the process terminates abruptly mid-drain instead of finishing shutdown. The instance registry also marks the process `stopped` while it is still serving/draining.
- **Recommendation**: Introduce a child `appCtx, requestRestart := context.WithCancel(sigCtx)` for server/worker/watcher lifecycles and pass `requestRestart` to `WatchConnections`, keeping `defer stop()` registered until exit. (Same fix applies to cmd/worker/main.go:74, 205-211.)

### 90. [LOW] Worker emits OpenTelemetry spans mislabeled as service kredit-api

- [x] **Status**: fixed (`cmd/worker/main.go` initializes its own tracer with service name `kredit-worker` and shuts down the replaced tracer)
- **Shard**: `01_cmd_all`
- **File**: `cmd/worker/main.go` (lines `100-107`)
- **Category**: `Observability`
- **Evidence**: cmd/worker/main.go:100 constructs runtime dependencies via `web.NewRuntimeWithDB(cfg, database)`. Inside internal/web/runtime.go:500, `observability.NewTracer(context.Background(), cfg.OTelEndpoint, "kredit-api")` hardcodes `"kredit-api"` as the OTel `service.name` (and silently drops initialization errors).
- **Impact**: All background worker River job spans emitted via `TelemetryMiddleware` are mislabeled as `kredit-api`, obscuring latency/error attribution between API and worker processes.
- **Recommendation**: Parameterize the OpenTelemetry service name in `web.NewRuntimeWithDB` (passing `"kredit-worker"` from `cmd/worker/main.go` and honoring `OTEL_SERVICE_NAME`) and log tracer initialization failures.

### 91. [LOW] Worker shutdown timeout uses cancelJobs + second Stop instead of StopAndCancel, and notification loop double-logs

- [x] **Status**: partially fixed (added `jobs.Client.StopAndCancel` delegating to River and replaced post-timeout `cancelJobs()` + second `Stop` in `cmd/worker/main.go`; `enqueueDueNotifications` double-log check remains low priority)
- **Shard**: `01_cmd_all`
- **File**: `cmd/worker/main.go` (lines `155-166, 244-261`)
- **Category**: `Reliability / Concurrency & Logging`
- **Evidence**: In cmd/worker/main.go:155-166, after `jobClient.Stop(shutdownCtx)` times out, the defer calls `cancelJobs()` and then calls `jobClient.Stop(cleanupCtx)` again. Per River's `Client.Stop` contract, `StopAndCancel(ctx)` is the API that cancels active job contexts and waits for completion; calling `Stop` again after cancelling `jobCtx` is redundant/unsupported. Additionally, `enqueueDueNotifications` (lines 244-261) logs errors that `scheduler.go:63` logs again and continues looping through remaining channels even when `ctx.Err() != nil`.
- **Impact**: During a slow worker drain, timeout recovery does not follow River's documented hard-cancel shutdown path; notification outages generate duplicate error log entries and unnecessary cancelled-context calls.
- **Recommendation**: Replace the post-timeout `cancelJobs()` + second `Stop` with `jobClient.StopAndCancel(cleanupCtx)`, short-circuit `enqueueDueNotifications` on `ctx.Err()`, and let the scheduler handle error logging once.

### 92. [LOW] Scheduler ticker causes zero-backoff retries after slow failures; critical collections task couples unrelated jobs

- [x] **Status**: partially fixed (`cmd/worker/scheduler.go` now uses a reset-after-run `time.NewTimer(task.interval)` instead of a fixed `time.NewTicker`, guaranteeing full interval spacing after slow failing runs)
- **Shard**: `01_cmd_all`
- **File**: `cmd/worker/scheduler.go` (lines `42-70, 95-113`)
- **Category**: `Reliability / Availability`
- **Evidence**: cmd/worker/scheduler.go:42, 67-70 uses a fixed `time.NewTicker(task.interval)`. When a run exceeds `task.interval` and fails (e.g., `outbox` budget 30s vs interval 2s; `notifications` budget 90s vs interval 30s), the buffered tick triggers the next attempt immediately with zero pause. Separately, cmd/worker/main.go:182 marks `collections` as `critical: true`, while `internal/web/collection_jobs.go:41-47` returns joined errors from non-collection work (`EnqueueReminders`, `referrals.Refresh`, `RefreshFinancialReviews`).
- **Impact**: Slow failing activities retry back-to-back with zero backoff, adding pressure during database or provider outages; unrelated failures in referral refreshes or customer reminders can flip worker `/readyz` to 503 after 2m45s.
- **Recommendation**: Switch to `time.NewTimer` reset after each pass (with bounded failure backoff) and split non-collection refreshes out of the `critical: true` `collections` task.

### 93. [LOW] app.audit_events RLS policy permits reading organization_id IS NULL rows under any tenant context

- [x] **Status**: fixed (`db/migrations/240_remaining_sql_guards.sql` splits `audit_tenant_isolation` so SELECT on `organization_id IS NULL` rows requires an authorized platform role)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/audit/store.go` (lines `159-165,207`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: internal/audit/store.go:164 inserts global security events with NULLIF($2,'')::uuid (organization_id IS NULL). In db/migrations/002_milestone1_auth_org.sql:159-161, the audit_tenant_isolation policy uses USING (organization_id IS NULL OR organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID). Current ReadForOrganization (store.go:207) explicitly filters WHERE organization_id=$1::uuid so it does not leak NULL-org rows today, but the underlying RLS policy does not restrict NULL-org rows to platform roles (and migration 213 dropped branch_boundary).
- **Impact**: Any future query against app.audit_events running under a tenant context that omits an explicit organization_id = $1 predicate would read global platform/authentication audit events (organization_id IS NULL).
- **Recommendation**: Tighten audit_tenant_isolation in a forward migration so SELECT on organization_id IS NULL rows requires an active authorized platform role (keeping INSERT allowed only via narrowly scoped policies), providing defense-in-depth independent of Go WHERE clauses.

### 94. [LOW] Authorize ignores RowsAffected() on concurrent cancel; Start/Review input and nil-guard gaps

- [x] **Status**: fixed (`internal/billing/authorized.go` now trims and rune-counts `Address` in `Start`, checks `tag.RowsAffected() != 1` in `Authorize`, guards `s.Fingerprint == nil`, and uses `hmac.Equal` in `Review`)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/billing/authorized.go` (lines `94, 186-190, 238`)
- **Category**: `Correctness & Defense-in-Depth`
- **Evidence**: In internal/billing/authorized.go:186-190, Authorize executes UPDATE app.fee_authorizations ... WHERE id=$1::uuid AND state='mandate_pending' AND mandate_reference='' without checking RowsAffected(), then unconditionally sets a.Mandate, a.URL, a.State = v.ID, v.URL, "mandate_pending" and returns nil error. At line 94, Start checks len(in.Address) == 0 || len(in.Address) > 100 on untrimmed byte length and only checks == "" for Email/Phone. At line 238, Review("customer") calls s.Fingerprint(identity) without checking s.Fingerprint != nil and compares digests with !=.
- **Impact**: If an admin calls Review("cancel") while CreateFeeAuthorization is in flight, Authorize updates 0 rows yet still returns a live bank authorization_url to the seller as "mandate_pending", letting the seller authorize a cancelled setup. Whitespace-only addresses pass validation when using the generic connector. A nil Fingerprint panics in Review("customer").
- **Recommendation**: Check tag.RowsAffected() != 1 in Authorize and return a clear conflict error (instructing the seller not to open the link) if the row was cancelled concurrently. Trim and validate Address (rune length), Email, and Phone in Start. Guard s.Fingerprint == nil and compare fingerprints with hmac.Equal in Review.

### 95. [LOW] Batch import skips inviteGuard at save time and regex-checks untrimmed targets

- [x] **Status**: partially fixed (`internal/buyers/import_batches.go` trims `SourceReference`, `TargetType`, and `Target` before regex checks)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/import_batches.go` (lines `79, 128-167, 288`)
- **Category**: `Reliability / Validation`
- **Evidence**: In internal/buyers/import_batches.go:79, `validateImport` matches `importEmail`/`importPhone` against raw `c.Target` before trimming whitespace. `SaveImport` (lines 128-167) does not invoke `s.inviteGuard` (only `CreateImportInvitation` at line 288 does).
- **Impact**: Contacts with leading/trailing spaces fail validation unexpectedly, and import batches containing disallowed pilot industries can be saved and approved before failing one row at a time during issuance.
- **Recommendation**: Trim `c.Target` before regex validation (preserving normalized comparisons) and evaluate `s.inviteGuard` during `SaveImport` (while retaining it in `CreateImportInvitation` in case policy tightens later).

### 96. [LOW] Import invitation fingerprint hashes raw untrimmed/case-sensitive input

- [x] **Status**: fixed (`internal/buyers/import_replay.go` trims/normalizes fields before hashing `invitationFingerprint`)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/import_replay.go` (lines `14-41`)
- **Category**: `Reliability / Idempotency`
- **Evidence**: `invitationFingerprint` (internal/buyers/import_replay.go:14-18) marshals raw untrimmed, un-normalized `CreateInvitationInput` and ignores the `json.Marshal` error. `replayImport` (line 40) checks `i.ExpiresAt.After(time.Now())` rather than UTC/injectable clock. In-memory `Store.CreateInvitation` (internal/buyers/store.go:315) compares raw `prior.input != input`.
- **Impact**: Retrying the same imported roster row with benign whitespace or email-casing differences fails as a conflicting payload instead of replaying cleanly.
- **Recommendation**: Normalize `SourceReference`, `TargetType`, `normalizeTarget(Target)`, and trim all text fields before computing `invitationFingerprint` (and return any marshal error), using an explicit UTC/injectable clock.

### 97. [LOW] Buyers PostgresStore lacks context propagation, pairs subject_id without subject_type, and swallows CountBusinesses errors

- [x] **Status**: partially fixed (`internal/buyers/postgres.go:405` now pairs `(subject_type, subject_id)` explicitly in `ReadBusinessPortal`; interface-wide `context.Context` threading deferred)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/postgres.go` (lines `67-76, 336, 421, 545`)
- **Category**: `Reliability / Query Precision`
- **Evidence**: `ReadBusinessPortal` (internal/buyers/postgres.go:421) queries `app.verification_cases WHERE subject_id IN ($1::uuid, $2::uuid, $3::uuid)` without pairing each `subject_id` with its `subject_type`. `CountBusinesses` (lines 67-76) swallows DB errors returning `0`. `CountBusinesses`, `CreateInvitation`, `Preview`, `InvitationTarget`, `AddBankAccountReference`, `lookup`, `ListCustomers`, and `ReadCustomers` hardcode `context.Background()` instead of accepting caller `ctx`. Same-user concurrent `Accept` calls hit `RowsAffected() != 1` (line 336) and return `"invitation was accepted by another session"`.
- **Impact**: Hardcoded background contexts prevent cancellation/deadline propagation; swallowed `CountBusinesses` errors mask DB failures as zero businesses; concurrent same-user double-clicks report a misleading conflict error; and unpaired `subject_id` matching relies entirely on UUID uniqueness and RLS.
- **Recommendation**: Pair `(subject_type, subject_id)` in `ReadBusinessPortal`, expose context-accepting variants on `buyers.Service`, return errors from `CountBusinesses`, and re-read the accepted portal when `UPDATE` affects 0 rows for the same `userID`.

### 98. [LOW] cloneAttempt shallow-copies SettlementRoute.BaseFees slice

- [x] **Status**: fixed (`internal/collections/engine.go` deep-copies `SettlementRoute.BaseFees` via `slices.Clone` in `cloneAttempt`)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/engine.go` (lines `835-841`)
- **Category**: `Concurrency & Data Integrity`
- **Evidence**: cloneAttempt (engine.go:835-841) copies *v.SettlementRoute by value without cloning its BaseFees slice ([]billing.SplitFee), unlike adapter.go:59,78 which uses slices.Clone on AllowedCapabilities.
- **Impact**: Callers inspecting or mutating attempt.SettlementRoute.BaseFees share the engine's internal slice backing array, risking mutation of frozen settlement fee metadata and data races under concurrent access.
- **Recommendation**: Clone the slice with route.BaseFees = slices.Clone(route.BaseFees) inside cloneAttempt.

### 99. [LOW] Contextless PostgresEngine methods fail (ListAttempts swallows error) and MaxRetries lacks >0 guard

- [x] **Status**: partially fixed (`internal/collections/postgres.go` now guards `policy.Values.MaxRetries > 0` in both `mutate` and `load`; changing contextless `Service.ListAttempts` signature deferred to avoid breaking callers)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/postgres.go` (lines `48-50, 257-263, 333-341, 392, 459, 562-564`)
- **Category**: `Reliability / API Contract`
- **Evidence**: PostgresEngine.Eligibility (:48-50), ListAttempts (:257-263), and ReadAttempts (:562-564) call context.Background() without tenant context, so db.SetObligationContext always rejects them. ListAttempts swallows the error and silently returns []Attempt{}. Additionally, postgres.go:392 and :459 assign local.maxRetries = int(policy.Values.MaxRetries) without SetMaxRetries's >0 guard, and :333 skips policy.Values.NoticeHours when e.noticeMinimum==0.
- **Impact**: Direct callers of Service.ListAttempts on PostgresEngine silently get an empty history instead of an error; a zero policy.Values.MaxRetries would disable retry caps (SeriesEnded(0) returns false for attempt counts).
- **Recommendation**: Remove or deprecate contextless Service methods in favor of explicit context-accepting signatures (never swallow load errors in ListAttempts), and guard policy.Values.MaxRetries>0 (or fail closed when <=0).

### 100. [LOW] WatchConnections shares timeout between config reload and heartbeat and overrides APP_REVISION

- [x] **Status**: partially fixed (`internal/config/watch_connections.go` uses a separate 5s context for heartbeat writes)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/config/watch_connections.go` (lines `40-94`)
- **Category**: `reliability_concurrency`
- **Evidence**: Line 70 creates a single 5s checkCtx shared by ApplyStoredConnections (line 71) and the heartbeat UPSERT (line 82). Line 71 passes applied rather than the immutable env-only base config. Lines 42-48 let vcs.revision overwrite an explicit APP_REVISION environment variable.
- **Impact**: A slow settings read/decrypt near 5s starves the instance heartbeat write, causing false stale/offline diagnostics and blocking AdminConfigAutoApply restarts (line 91 requires writeErr == nil). Passing applied leaves deleted settings populated in memory during watch validation (though version diff still catches removal).
- **Recommendation**: Give the heartbeat write its own bounded context (e.g., 2s), pass the immutable env-only base config to ApplyStoredConnections, and only fall back to vcs.revision when APP_REVISION is unset.

### 101. [LOW] Corrections Open stores JSON null evidence, Get has torn reads, and list queries are unbounded

- [x] **Status**: partially fixed (`internal/corrections/postgres.go` serializes nil evidence as `[]` instead of JSON `null`)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/corrections/postgres.go` (lines `28-41, 104-135`)
- **Category**: `reliability`
- **Evidence**: In internal/corrections/postgres.go:32, `json.Marshal(evidence)` encodes a `nil` slice as JSON `'null'`, bypassing the column `DEFAULT '[]'::jsonb` (`NOT NULL` permits JSON `'null'`). Lines 104-114 (`Get`) fetch the request and decisions in separate transactions (torn read). Lines 116-135 (`ListForOrganization`) and `history.go:48` (`ReadForBuyer`) lack `LIMIT` (and `ListForOrganization` lacks a timeout). `Open` also lacks a `subjectType` allowlist and length caps on `reason`, `sourceEventID`, and `evidence`.
- **Impact**: Unbounded history reads can exhaust memory or stall connections; `Get` can return `State: OPEN` alongside a committed decision; malformed/null JSON evidence and huge inputs degrade data quality and auditability.
- **Recommendation**: Default `nil` evidence to `[]string{}`, validate `subjectType` against an allowlist plus length/count caps, read request + decisions inside a single `RepeatableRead` transaction in `Get`, and add pagination (`LIMIT`) and a context timeout to `ListForOrganization`.

### 102. [LOW] PostgresStore.ListForSupplier and ListForBuyer panic on database errors

- [ ] **Status**: pending fix
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/postgres.go` (lines `611-624`)
- **Category**: `Reliability & Availability`
- **Evidence**: `PostgresStore.ListForSupplier` and `PostgresStore.ListForBuyer` (`internal/credit/postgres.go:611-624`) call `ReadForSupplier`/`ReadForBuyer` with `context.Background()` and `panic(err)` on any error.
- **Impact**: Any caller hitting the `Service` interface's `ListForSupplier`/`ListForBuyer` methods (such as reports or fallback paths in `internal/web/financial_reads.go:40,48`) during a transient DB failure or RLS error crashes the goroutine/request instead of surfacing a retryable error.
- **Recommendation**: Replace `panic` calls by migrating callers to `ReadForSupplier(ctx, id)` / `ReadForBuyer(ctx, id)` (and adding context/error returns to the `Service` interface in a clean refactor), and propagate the caller's `ctx` instead of `context.Background()`.

### 103. [LOW] scopedRows.Close commits on client-side scan errors; ReduceSchedulePrincipalTx lacks negative-remainder guard

- [x] **Status**: reviewed / verified safe (`internal/db/schedule_adjustment.go:82` rejects `remaining != 0` and `scopedRows.Close` checks `r.Rows.Err()` before committing)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/db/scoped_database.go` (lines `93-104`)
- **Category**: `Reliability & Financial Safety`
- **Evidence**: In internal/db/scoped_database.go:93-104, scopedRows.Close() calls r.tx.Commit(r.ctx) whenever r.Rows.Err() == nil; if a caller breaks early or hits a client-side rows.Scan error, defer rows.Close() commits the transaction rather than rolling back. ScopedDatabase.Begin/BeginTx also lacks nil-pool checks (unlike Pool). In internal/db/schedule_adjustment.go:32,61, ReduceSchedulePrincipalTx computes i.principal - i.allocated without validating i.principal >= i.allocated && i.allocated >= 0.
- **Impact**: Using ScopedDatabase.Query for any INSERT/UPDATE/DELETE ... RETURNING statement would silently commit on client-side scan failure or early return. In ReduceSchedulePrincipalTx, a corrupted schedule item with allocated_kobo > principal_due_kobo would yield a negative take and increase principal_due_kobo instead of failing closed.
- **Recommendation**: Document ScopedDatabase.Query as strictly read-only (or roll back in Close unless iteration reached EOF cleanly and no error occurred) and add nil-pool guards. In internal/db/schedule_adjustment.go:31, add if i.principal < 0 || i.allocated < 0 || i.principal < i.allocated { return errors.New("invalid schedule item principal/allocation") }.

### 104. [LOW] Disputes non-atomic Get / missing timeouts, missing zero-adjustment event, and minor orders hygiene gaps

- [ ] **Status**: pending fix
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/disputes/postgres.go` (lines `245-263`)
- **Category**: `reliability`
- **Evidence**: In internal/disputes/postgres.go, Open/AddEvidence/Decide/BlockedAmount/Get/list/readList/evidence/decisions execute without `context.WithTimeout`, and `Get` (lines 245-263) issues 3 separate queries outside a transaction. `applyDisputeAdjustmentTx` emits an outbox event only when `AdjustmentKobo > 0`, leaving zero-adjustment resolutions with no outbox event. In `internal/orders/orders.go`, `CreateCreditNote` (lines 488-524) accepts draft notes exceeding order principal/outstanding, `CreateLineItems` (line 346) does not cap aggregate line-item total against order principal, `MemoryStore.CreateCreditNote` / `List*` ignore `ctx.Err()`, and `internal/orders/orders_test.go:75` retains a stale `(dual control)` comment contradicting single-owner confirmation in migrations 213/216.
- **Impact**: Long-running DB queries can pin pool connections; `Get` can show inconsistent dispute state vs decisions under concurrent resolution; zero-adjustment dispute closures do not trigger outbox-driven notifications/projections; noisy oversized draft credit notes and mismatched line-item totals can accumulate until rejected at approval.
- **Recommendation**: Use a single `RepeatableRead` transaction for `disputes.Get`, apply bounded timeouts to repository calls, emit a `dispute.decided` / `dispute.resolved` outbox event on every decision, warn or cap draft credit notes against order principal (allowing only pre-activation drafts up to principal), check `ctx.Err()` in `orders.MemoryStore`, and update the stale dual-control comment in `orders_test.go`.

### 105. [LOW] ERP CSV sanitizer omits Unicode Cf chars; ComputeIntegrityHash swallows marshal error; unused timing-drift check

- [x] **Status**: partially fixed (`internal/erp/csv_text.go` now trims all Unicode `Cf` format characters; marshal/timing-drift cleanup low priority)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/erp/csv_text.go` (lines `12-28`)
- **Category**: `Correctness & Defense-in-Depth`
- **Evidence**: In internal/erp/contracts.go:77, ComputeIntegrityHash ignores the json.Marshal error (raw, _ := json.Marshal(copyPkg)). In internal/erp/csv_text.go:13, spreadsheetText trims Unicode space/control plus \ufeff and \u200b, omitting other invisible Unicode Cf format characters (e.g., \u200c, \u200d, \u2060, \u00ad). In internal/erp/reconciler.go:24, DiscrepancyTimingDrift is declared but never emitted when matched records have different dates.
- **Impact**: Invisible format characters ahead of '=' or '+' can bypass formula-prefix detection in some spreadsheet importers. Ignored marshal errors in ComputeIntegrityHash could hash empty bytes silently on future non-JSON-safe field additions. Unused DiscrepancyTimingDrift means date mismatches on identical-reference entries go unreported.
- **Recommendation**: Replace explicit \ufeff/\u200b checks with unicode.Is(unicode.Cf, r) in spreadsheetText; return (string, error) from ComputeIntegrityHash (or panic/log on impossible marshal failure); either implement date-window drift detection for DiscrepancyTimingDrift or remove the unused constant.

### 106. [LOW] Rejected native identity checks receive 1-year expires_at, GetVerification masks non-verified states as expired, and minor cleanup gaps

- [x] **Status**: partially fixed (`internal/identity/native_actions.go` now sets `expires_at` only when `state='verified'`, leaving rejected checks with `NULL` expiry)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/identity/native_actions.go` (lines `304-312`)
- **Category**: `State Machine & HTTP Client Hygiene`
- **Evidence**: In internal/identity/native_actions.go:304-308, NativeLookup.review sets expires_at=now()+interval '1 year' even when decision == "failed" (reject). In internal/identity/native.go:101-106, GetVerification sets v.State = "expired" whenever expiry != nil && time.Now().After(*expiry), regardless of current state (whereas List at native.go:186 checks state='verified' AND expires_at<=now()). In internal/identity/native_actions.go:190-196, phone_reference is not cleared after phone_verify completes. In internal/identity/native.go:136-138, non-2xx error bodies are not drained (contrast webhook.go:121 draining up to 4096 bytes).
- **Impact**: Rejected identity verifications unexpectedly turn into "expired" in GetVerification after one year, losing failure history on point lookups; stale Mono OTP references remain stored unnecessarily after verification; undrained error response bodies prevent HTTP keep-alive connection reuse.
- **Recommendation**: Set expires_at = CASE WHEN $2='verified' THEN now()+interval '1 year' ELSE NULL END in NativeLookup.review, guard GetVerification expiry transition with v.State == "verified", clear phone_reference once phone_verify completes, and drain up to 4096 bytes of non-2xx response bodies in NativeLookup.request.

### 107. [LOW] Mandate read helpers drop validity/reference fields and MockProvider IDs can collide

- [ ] **Status**: pending fix
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/mandates/provider.go` (lines `372-385, 459-469`)
- **Category**: `Reliability / Data Completeness`
- **Evidence**: `PostgresProvider.ResolveTradeLineMandate` (internal/mandates/provider.go:372-385) does not load `StartsAt`, `EndsAt`, `Variable`, `ActivatedAt`, or `CancellationRequested`. `PostgresProvider.ReadForBuyer` (internal/mandates/reads.go:44-47) omits copying `stored.Reference`. `MockProvider.CreateAuthorizationSession` (internal/mandates/provider.go:459-469) builds IDs with `now.UnixNano()`, colliding under concurrent calls or fixed test clocks.
- **Impact**: Callers of `ResolveTradeLineMandate` receive zeroed validity dates and `Variable=false`, requiring separate queries to enforce expiry or cancellation-pending flags; `ReadForBuyer` hides client references; concurrent tests using `MockProvider` can silently overwrite each other's mandates.
- **Recommendation**: Return validity window and `metadata` flags from `app.trade_line_mandate` / `ResolveTradeLineMandate`, copy `m.Reference = stored.Reference` in `ReadForBuyer` (internal/mandates/reads.go:45), and use an atomic counter or `uuid.NewString()` in `MockProvider.CreateAuthorizationSession`.

### 108. [LOW] Mandate Router performs N sequential lookups and PausedProvider skips ID/active checks on recovery

- [ ] **Status**: pending fix
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/mandates/routing.go` (lines `45-67, 105-126`)
- **Category**: `Reliability / Performance`
- **Evidence**: `Router.selectAccount` (internal/mandates/routing.go:45-67) loops over `r.accounts` in random map order issuing one `app.payment_mandate_by_provider` query per account. `Router.ResolveAuthorizationAttempt` (lines 105-126) omits nil-pool and UUID checks. `PausedProvider.RecoverAuthorization` (internal/mandates/paused.go:22-35) does not check `m.ProviderID != id` or `m.Status == Active`.
- **Impact**: Lookup latency scales linearly with the number of retained mandate accounts; malformed UUIDs hit PostgreSQL directly; and `PausedProvider.RecoverAuthorization` relies wholly on its caller to reject mismatched IDs or non-active mandates.
- **Recommendation**: Resolve mandate ownership in a single SQL query across configured provider names (or require `WithProvider` for hot paths), validate `r != nil && r.pool != nil` and `uuid.Parse(id)` in `ResolveAuthorizationAttempt`, and verify `m.ProviderID == id && m.Status == Active` inside `PausedProvider.RecoverAuthorization`.

### 109. [LOW] Onboarding inputs lack maximum string length and credit-limit upper bounds

- [x] **Status**: partially fixed (`internal/onboarding/store.go` now enforces 200-character max bounds on representative, settlement, and billing string inputs; `CreditLimitKobo` ceiling deferred to avoid conflicting with tenant pilot limits)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/onboarding/store.go` (lines `209-342`)
- **Category**: `Validation / Abuse Prevention`
- **Evidence**: In internal/onboarding/store.go: `UpdateRepresentative` (lines 209-221) imposes no max length on `Name` or `Title`; `UpdateSettlement` (lines 272-287) imposes no max length on `Provider`, `ProviderReference`, `BankName`, or `AccountName`; `UpdateBilling` (lines 307-328) imposes no max length on `authorized_debit` `ProviderReference`; and `UpdateCreditPolicy` (lines 331-342) has no upper bound on `CreditLimitKobo`.
- **Impact**: Arbitrarily large strings can bloat `supplier_onboarding_profiles` and every subsequent immutable JSONB snapshot in `supplier_onboarding_revisions`, and extreme `CreditLimitKobo` values (e.g., `math.MaxInt64`) risk downstream arithmetic surprises.
- **Recommendation**: Enforce bounded lengths (e.g., 200 chars for names/titles/references, matching `import_batches.go` and `consumer/model.go`) and enforce a sensible positive upper bound on `CreditLimitKobo` (aligned with configured pilot/platform ceilings).

### 110. [LOW] Miscellaneous correctness, resilience, key-rotation, and RBAC-helper hygiene gaps across shard packages

- [ ] **Status**: pending fix
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/organizations/postgres.go` (lines `46-52,79,134,173,226,252,262-274`)
- **Category**: `Hygiene, Resilience & Minor Logic Bugs`
- **Evidence**: Verified concrete low issues: (1) internal/relationships/store.go:49-50 increments s.counter++ without including it in Consent.ID, allowing nanosecond timestamp ID collisions; PostgresStore.List (lines 135-169) and AllowsReminders (lines 182-200) open transactions without calling tx.Commit(ctx); suppliers.go:50 duplicates defer rows.Close(). (2) internal/organizations/postgres.go:46-52 (Count) swallows DB errors and returns 0; lines 79,134,173,226,252,274 call tx.Rollback(context.Background()) with no timeout; newUUID (line 262) silently falls back to UUIDv4; organizations/store.go:212-220 (validateCreateInput) lacks max-length, business_type enum, and IANA timezone validation, and newIdentifier (line 229-235) falls back to timestamp on rand.Read error. (3) internal/identity/safe_result.go:18-41 resets hasLongDigitRun on non-digits (so "123 4567 8901" passes), checks byte len<=200 rather than runes, and allows control characters. (4) internal/publictoken/token.go:24-76 lacks key-ID (kid) versioning for zero-downtime key rotation. (5) internal/access/roles.go:76-78 grants PermissionSupportSearch to PlatformAccessAdministrator instead of PlatformSupportAgent, and RequiresStepUp (lines 130-141) omits PermissionProviderOperations, PermissionOperateJobs, and PermissionReviewDisputes despite its doc comment. (6) internal/usercontrol/store.go:714-725 has a dead duplicate if err != nil check and returns DecidePrivacy struct with empty OrganizationID/Details/IdentityVerified; lines 819-826 validate CORRECTION/DELETION reason length after executing the UPDATE (byte len vs runes). (7) Missing //go:build integration tags in internal/audit/domain_activity_postgres_test.go:1, internal/identity/native_test.go:1, internal/organizations/limit_postgres_test.go:1, and internal/relationships/suppliers_test.go:1.
- **Impact**: Silent Count()==0 obscures DB outages; unbounded Rollback(context.Background()) can leak goroutines on stalled DB links; duplicate in-memory consent IDs break test determinism; formatted digit runs bypass safe_result filtering; rotating publictoken signing keys immediately invalidates all outstanding receipt/payment links; RequiresStepUp drift could omit step-up MFA if future callers consult it directly.
- **Recommendation**: Return (int, error) from Count; use bounded rollback contexts (e.g., 5s timeout or txcleanup.Finish); include s.counter in in-memory Consent.ID and commit read-only txs in relationships; tighten validateCreateInput length/enum/timezone checks; count digits ignoring separators and strip control chars in SafeVerificationResult; add kid/key-ring support to publictoken; align PermissionSupportSearch and RequiresStepUp with policy; clean dead code and add //go:build integration tags consistently.

### 111. [LOW] Minor consistency and observability gaps across paymentclaims and schedules

- [x] **Status**: partially fixed (`internal/paymentclaims/postgres.go` now maps `pgx.ErrNoRows` to `ErrNotFound` in `Confirm` and logs via `slog.Warn` when `ActiveHold` fails closed)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/paymentclaims/postgres.go` (lines `207-220, 255-267`)
- **Category**: `reliability`
- **Evidence**: In internal/paymentclaims/store.go:114 and 269, `Store.Create` holds `s.mu.Lock()` across `s.lookup(input.ObligationID)` and `Store.Confirm` holds `s.mu.Lock()` across `recorder.Record(...)`. In internal/paymentclaims/postgres.go:255, `Confirm` returns raw `pgx.ErrNoRows` instead of `ErrNotFound`, line 264 ignores `RowsAffected()` on `SELECT ... FOR UPDATE`, and `ActiveHold` (lines 207-220) silently returns `math.MaxInt64` on any error without logging or emitting a metric. In `internal/schedules/adjustment.go:53`, cancelling a fully forgiven item sets `PrincipalDueKobo = 0`, whereas `internal/db/schedule_adjustment.go:64` preserves the original `PrincipalDueKobo`.
- **Impact**: Slow callbacks in the in-memory store serialize all claim operations and risk reentrant deadlocks; silent fail-closed `ActiveHold` can halt collections site-wide with zero diagnostic signal during a DB/RLS issue; divergent `PrincipalDueKobo` on cancelled items complicates parity tests between memory and Postgres schedules.
- **Recommendation**: Call `s.lookup` before locking in `Store.Create` (and avoid reentrancy in `Confirm`), map `pgx.ErrNoRows` to `ErrNotFound` and verify the locked obligation row exists in `Confirm`, log/increment a metric (without leaking PII) when `ActiveHold` fails closed, and align `schedules/adjustment.go` to preserve original `PrincipalDueKobo` on `CANCELLED` items.

### 112. [LOW] RebuildContext does not cross-check app.payments against ledger payment postings

- [x] **Status**: partially fixed (`internal/credit/reads.go` now fails clearly when `credit_aggregate_snapshots` returns empty/NULL instead of surfacing an opaque JSON decode error; `balanceFromHistory` left intact)
- **Shard**: `07_internal_money_core`
- **File**: `internal/payments/postgres.go` (lines `507-522`)
- **Category**: `Reconciliation Completeness`
- **Evidence**: `payments.PostgresStore.RebuildContext` (`internal/payments/postgres.go:507-522`) calculates `paid` from `app.payments WHERE state='recognized'` and `forgiven` from `ledger.postings` (`write_off`, `dispute_adjustment`, `credit_note`), then sets `expected := principal - paid - forgiven`. It does not cross-check that `paid` agrees with `payment_recognized`/`payment_reversed` postings on `TRADE_RECEIVABLE_CONTROL` in `ledger.postings`. In addition, `internal/credit/reads.go:51` uses `LEFT JOIN app.credit_aggregate_snapshots` with `jsonb_set(s.aggregate, ...)` so a missing snapshot row yields SQL NULL and fails with an opaque JSON unmarshal error.
- **Impact**: If a recognized payment row and its `ledger.postings` entry ever diverge (e.g., via manual repair or a bug bypassing `RecordTx`), `RebuildContext` silently trusts `app.payments` without flagging the journal discrepancy. Missing snapshot rows in `ReadForSupplier`/`ReadForBuyer` also surface confusing JSON decode errors rather than a clear domain error.
- **Recommendation**: In `RebuildContext`, compare `paid` from `app.payments` against the net `payment_recognized`/`payment_reversed` movement on `TRADE_RECEIVABLE_CONTROL` (and fail closed if they diverge), so balance rebuilds reconcile subledger and general ledger together. In `internal/credit/reads.go:51`, switch to `INNER JOIN` or explicitly handle `encoded == nil` with a clear reconciliation error.

### 113. [LOW] PublicReceiptContext lacks nil receiver/pool checks

- [x] **Status**: fixed (`internal/payments/receipt.go` now guards `s == nil || s.pool == nil` before querying)
- **Shard**: `07_internal_money_core`
- **File**: `internal/payments/receipt.go` (lines `23-28`)
- **Category**: `Reliability & Panic Safety`
- **Evidence**: `PostgresStore.PublicReceiptContext` (`internal/payments/receipt.go:23-28`) calls `s.pool.QueryRow(...)` without checking `s == nil || s.pool == nil`, unlike every other method on `payments.PostgresStore`.
- **Impact**: Calling `PublicReceiptContext` on a misconfigured store with a nil receiver or nil pool panics the HTTP handler goroutine instead of returning an error.
- **Recommendation**: Guard `if s == nil || s.pool == nil || id == "" { return Receipt{}, errors.New("payment database or receipt id unavailable") }` before querying.

### 114. [LOW] SafeError byte-slices at 512 bytes and can split multi-byte UTF-8 characters

- [x] **Status**: fixed (`internal/platform/logging/logging.go` `SafeError` now truncates on rune boundaries)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platform/logging/logging.go` (lines `119-121`)
- **Category**: `observability`
- **Evidence**: SafeError line 120 truncates using detail[:512] (byte slicing).
- **Impact**: Multi-byte UTF-8 characters (such as the 3-byte Naira sign ₦) straddling byte 512 are split mid-sequence, emitting invalid UTF-8 in structured JSON logs.
- **Recommendation**: Truncate at a valid UTF-8 rune boundary before returning.

### 115. [LOW] ExecuteCommand replay query lacks deterministic id DESC tie-breaker

- [x] **Status**: fixed (`internal/platformops/controls.go` replay query now orders by `occurred_at DESC,id DESC`)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformops/controls.go` (lines `285-287`)
- **Category**: `reliability_concurrency`
- **Evidence**: ExecuteCommand line 286 orders LATERAL operations_command_events by ORDER BY occurred_at DESC LIMIT 1 without the , id DESC tie-breaker used in ReplayCommand (line 76) and FinishExternalCommand (internal/platformops/external_commands.go:115).
- **Impact**: If two command events share the same occurred_at timestamp, idempotent replay in ExecuteCommand can nondeterministically return the earlier event state instead of the latest event.
- **Recommendation**: Add , id DESC to the ORDER BY clause in ExecuteCommand's replay query.

### 116. [LOW] Unreachable external-command branches remain in ExecuteCommand

- [x] **Status**: fixed (removed unreachable `resolve_unknown_submission`, `retry_collection`, and `cancel_collection` switch cases from `ExecuteCommand` in `internal/platformops/controls.go`)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformops/controls.go` (lines `305-399`)
- **Category**: `maintainability`
- **Evidence**: ExecuteCommand immediately delegates ExternalCommand(in.Type) to FinishExternalCommand at lines 251-253, leaving lines 305-307 (PreflightVersion override) and lines 386-399 (resolve_unknown_submission, retry_collection, cancel_collection switch cases) unreachable.
- **Impact**: Dead code obscures the real execution path for external bank commands and risks future security or audit fixes being applied to the wrong branch.
- **Recommendation**: Remove the unreachable external-command branches and PreflightVersion override from ExecuteCommand.

### 117. [LOW] Swallowed solo-owner query errors and missing expiry/type guard on lift_risk_hold UPDATE

- [x] **Status**: fixed (`internal/platformops/controls.go` adds `AND target_type=$5 AND expires_at>now()` to `lift_risk_hold`; `internal/businesspolicy/store.go` and `internal/operations/approvals.go` now propagate solo-owner query errors)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformops/controls.go` (lines `378-381`)
- **Category**: `reliability_concurrency`
- **Evidence**: internal/businesspolicy/store.go:307 and internal/operations/approvals.go:281 ignore errors returned by the solo_owner mode lookup (_ = tx.QueryRow(...).Scan(&isSoloOwner)). internal/platformops/controls.go:380 updates app.risk_holds without repeating AND target_type=$5 AND expires_at>now() (checked unlocked earlier at line 233).
- **Impact**: Transient DB errors during solo-owner verification fail closed (safe) but surface misleading authorization errors; a hold expiring concurrently between preview and update can still be marked lifted.
- **Recommendation**: Propagate unexpected DB errors from the solo_owner queries in businesspolicy/store.go and operations/approvals.go, and add AND target_type=$5 AND expires_at>now() to lift_risk_hold's UPDATE predicate.

### 118. [LOW] Diagnostics can emit negative webhook age and executes unbounded full-ledger scan

- [x] **Status**: fixed (`internal/platformops/controls.go` wraps webhook age in `GREATEST(0, ...)` and bounds `Diagnostics` with a 15s `context.WithTimeout`)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformops/controls.go` (lines `452-496`)
- **Category**: `reliability_concurrency`
- **Evidence**: Diagnostics line 452 omits GREATEST(0, ...) when calculating oldest_unprocessed_seconds (unlike line 471 for queues), and line 490 scans all rows of ledger.transactions LEFT JOIN ledger.postings without a per-query statement timeout.
- **Impact**: Clock skew can emit negative webhook ages, and full-ledger drift aggregation can degrade database responsiveness during incident diagnostics as ledger volume grows.
- **Recommendation**: Wrap the webhook age calculation in GREATEST(0, ...), apply a bounded context/statement_timeout inside Diagnostics, and consider an incremental/materialized ledger-drift check.

### 119. [LOW] External command queries fail to COALESCE nullable request_hash

- [x] **Status**: fixed (`internal/platformops/external_commands.go` now uses `COALESCE(request_hash,'')` in both `BeginExternalCommand` and `closeExternalCommand`)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformops/external_commands.go` (lines `50-55`)
- **Category**: `reliability_concurrency`
- **Evidence**: BeginExternalCommand (line 50) and FinishExternalCommand (line 115) scan nullable column request_hash (db/migrations/058_operations_intent_integrity.sql:2) directly into a plain Go string, unlike ReplayCommand (controls.go:76) and ExecuteCommand (controls.go:286) which use COALESCE(c.request_hash,'').
- **Impact**: Any legacy operations_commands row with NULL request_hash causes a pgx NULL scan error instead of cleanly reporting an unverifiable command mismatch.
- **Recommendation**: Use COALESCE(request_hash,'') in both BeginExternalCommand and FinishExternalCommand.

### 120. [LOW] Settings crypto retains AAD-less legacy fallback, reuses AES key for HMAC, and reads env implicitly

- [ ] **Status**: pending fix
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformsettings/crypto.go` (lines `38-160`)
- **Category**: `cryptography`
- **Evidence**: Decrypt (lines 127-130) permits unprefixed ciphertexts to decrypt with aad = nil (no setting-key binding). SecretFingerprint (lines 154-160) reuses e.key directly as the HMAC key instead of deriving a dedicated subkey. NewEncryptor (lines 38-41) implicitly reads os.Getenv("SETTINGS_ENCRYPTION_KEY") when key == "".
- **Impact**: Un-migrated legacy ciphertexts without the k1. prefix remain transferable across setting rows without failing GCM authentication, and reusing the AES key directly for HMAC departs from strict subkey separation. Implicit env fallback can surprise callers/tests passing an intentionally empty key.
- **Recommendation**: Re-encrypt any remaining legacy unprefixed rows and remove the aad = nil fallback; derive a dedicated HMAC subkey for SecretFingerprint; and split env loading into NewEncryptorFromEnv().

### 121. [LOW] Monnify CreateDestination skips email format check and pre-flight account validation

- [x] **Status**: no change needed (`internal/providers/monnify/settlement.go` already calls `settlement.ValidateInput` and `settlement.ValidEmail`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/monnify/settlement.go` (lines `17-36`)
- **Category**: `Reliability & Operations`
- **Evidence**: Unlike paystack/settlement.go and flutterwave/settlement.go, Monnify CreateDestination performs no pre-flight account-name resolution before calling POST /api/v1/sub-accounts, and checks only in.Email == "" without format validation.
- **Impact**: Invalid account numbers or malformed emails fail directly on the mutating sub-account creation endpoint and return settlement.ErrUnknown, forcing unnecessary manual review.
- **Recommendation**: Validate email format and call Monnify's account validation endpoint before creating a sub-account, mapping pre-creation failures to a non-ambiguous error.

### 122. [LOW] Mono Submit ignores unknown SettlementRoute.Method and request duplicates httpjson.Decode

- [x] **Status**: partially fixed (`internal/providers/mono/mono.go` rejects unknown `SettlementRoute.Method`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/mono.go` (lines `151, 242-249, 381-384`)
- **Category**: `Reliability & Code Hygiene`
- **Evidence**: (1) Submit (lines 242-249) ignores any non-empty SettlementRoute.Method other than "provider_split" without rejecting unknown methods. (2) CreateAuthorizationSession (line 151) computes fallback reference from BusinessID+":"+Purpose without UserID/SupplierOrganizationID or escaping. (3) request (lines 381-384) duplicates internal/platform/httpjson.Decode instead of reusing it.
- **Impact**: A typo in SettlementRoute.Method silently submits an unsplit collection instead of failing closed; fallback reference derivation lacks full tenant/buyer disambiguation.
- **Recommendation**: Reject unknown non-empty SettlementRoute.Method values in Submit with collections.NotSubmitted, include UserID and SupplierOrganizationID with safe framing if fallback reference generation is kept, and reuse httpjson.Decode in request.

### 123. [LOW] EvaluateWith cannot represent an unreadable saved WhatsApp setting (fails open to env)

- [x] **Status**: fixed (`internal/readiness/readiness.go` adds `EvaluateWithErr` failing `phone_sign_in_channel` closed on lookup errors; `internal/web/runtime.go:497` now passes `connectorErr`)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/readiness/readiness.go` (lines `41-86`)
- **Category**: `reliability_concurrency`
- **Evidence**: EvaluateWith (lines 41-47) treats nil as "no saved override, use env config", giving callers (such as internal/web/runtime.go:496-500) no way to signal that reading/decrypting the saved WhatsApp setting failed. Line 86 preallocates len(checks)+1 instead of len(checks)+7.
- **Impact**: If a saved disabled WhatsApp configuration becomes unreadable or fails decryption, readiness falls back to stale deployment env variables and can falsely report phone_sign_in_channel as passed.
- **Recommendation**: Pass an explicit lookup error/state into EvaluateWith so an unreadable saved WhatsApp connector fails phone_sign_in_channel closed, and preallocate gates with len(checks)+7.

### 124. [LOW] Referral pagination omits ORDER BY in jsonb_agg; enrol/paid audit metadata and regex hoisting gaps

- [x] **Status**: partially fixed (`internal/referrals/read.go` adds explicit `ORDER BY v.id DESC` inside `jsonb_agg`)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/referrals/read.go` (lines `49-68`)
- **Category**: `Correctness & Auditability`
- **Evidence**: In internal/referrals/read.go:61, paginated queries wrap ordered subqueries with SELECT COALESCE(jsonb_agg(to_jsonb(v)),'[]') FROM (`+q+`) v without an ORDER BY inside jsonb_agg(...). In internal/referrals/store.go:135, Act("enrol") uses ON CONFLICT(user_id) DO NOTHING without checking RowsAffected(), yet line 149 logs a dsa.enrol audit event with the newly supplied account_last4 and returns saved:true. At line 207, Act("paid") omits bank_reference and amount_kobo from the audit metadata. At line 101, validBank compiles two regexes on every call.
- **Impact**: Without an inner ORDER BY inside jsonb_agg, SQL does not guarantee preserved row order across query plans, which could corrupt rows[99]'s cursor in decodeReadPage (skipping/duplicating rows). Replay enrolments write misleading audit entries with unpersisted account_last4 values. Payout completion audits lack the bank reference and amount needed for standalone audit review.
- **Recommendation**: Add explicit ORDER BY v.id DESC inside jsonb_agg(to_jsonb(v) ORDER BY v.id DESC), validate UUID format on agent and cursor parameters before querying, check RowsAffected() in Act("enrol"), include bank_reference and amount_kobo in dsa.paid audit metadata, and hoist validBank regexes to package-level vars.

### 125. [LOW] Settlement connector returns invalid banks on error, weak whitespace validation, and overwrites created_at

- [x] **Status**: fixed (`internal/settlement/connector.go` returns nil banks on `ValidateBanks` failure and propagates `json.Marshal` errors)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/settlement/connector.go` (lines `25-30, 51-54, 66`)
- **Category**: `reliability`
- **Evidence**: In internal/settlement/connector.go:53, `Banks` returns `out.Banks, ValidateBanks(out.Banks)` — returning a non-nil slice alongside a validation error. Line 66 ignores `json.Marshal(in)` error. In `internal/settlement/provider.go:47,56,65`, `ValidateBanks`, `ValidateInput`, and `ValidateDestination` check `== ""` instead of `strings.TrimSpace(...) == ""`. In `internal/settlement/store.go:29,50,75`, `Register` sets `app.current_organization_id` from `in.OrganizationID` without checking `db.TenantFromContext(ctx)`, never sets `app.current_user_id`, and overwrites `created_at=now()` on `READY -> STARTED`.
- **Impact**: Callers that fail to discard `Banks` on error may receive invalid bank entries; whitespace-only provider references or account names pass destination validation; `Register` loses original creation timestamp during recovery and trusts `in.OrganizationID` without checking caller context.
- **Recommendation**: Return `nil, err` when `ValidateBanks` fails, check `json.Marshal` errors, use `strings.TrimSpace` in `provider.go` validators, verify `db.TenantFromContext(ctx)` in `settlement.Register`, preserve `created_at` (add a `started_at` column) on `READY -> STARTED`, and configure explicit transport dial/TLS/header timeouts plus private/loopback IP rejection as defense in depth on `NewConnector`.

### 126. [LOW] Error-swallowing Membership lookup, non-deterministic attempt tie-break, and optional TimingMode bypass

- [x] **Status**: partially fixed (`internal/web/feedback_handlers.go` now uses `readMembership` returning 503 on DB error; `internal/web/collection_jobs.go` nil-checks `r.Mandates` on `reconcile_mandate` and already uses `RequestedAfter` tie-breaking)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/feedback_handlers.go` (lines `25-30`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: submitProductFeedback (internal/web/feedback_handlers.go:26) calls s.runtime.Organizations.Membership(input.OrganizationID, user.ID), which uses context.Background() and swallows DB errors (internal/organizations/postgres.go:213-216). In internal/web/collection_jobs.go:356-360, nextAutomaticCollection picks the latest attempt solely via RequestedAt.After(...), leaving identical timestamps non-deterministic; HandleCollectionJob (line 250) does not nil-check r.Mandates on reconcile_mandate. In internal/web/credit_handlers.go:129, omitting TimingMode skips canonical Lagos CollectionInstant validation.
- **Impact**: Transient DB errors on feedback submission return 403 organization_forbidden instead of 503. Identical attempt timestamps can cause non-deterministic scheduler decisions. Missing r.Mandates causes a panic on reconcile_mandate. Callers omitting timing_mode can bypass server-side Lagos cutoff canonicalization.
- **Recommendation**: Use s.runtime.readMembership(r.Context(), input.OrganizationID, user.ID) in submitProductFeedback. Tie-break nextAutomaticCollection by (RequestedAt, AttemptNumber, ID), nil-check r.Mandates, and always canonicalize/validate CollectionAt against Lagos rules in createCreditRequest and updateDraftCreditRequest.

### 127. [LOW] providerWork ignores Paystack, Flutterwave, Monnify, and multi-account Mono connections

- [x] **Status**: fixed (`internal/web/provider_work.go` includes all configured `NativeBankAccounts` connections alongside Mono)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/provider_work.go` (lines `46-55`)
- **Category**: `Operations & Observability`
- **Evidence**: providerWork checks only if s.runtime.Mono != nil (line 49) and emits a single "Mono" status entry, ignoring s.runtime.MonoAccounts, s.runtime.PaystackAccounts, and s.runtime.NativeBankAccounts (Flutterwave/Monnify).
- **Impact**: Deployments using Paystack, Flutterwave, Monnify, or retained Mono accounts see only "Mono: not_configured", obscuring active and reconciliation-only bank collection rails in the admin console.
- **Recommendation**: Iterate over s.runtime.monoAccountClients(), s.runtime.PaystackAccounts, and s.runtime.NativeBankAccounts to report every configured provider account and its operational mode.
