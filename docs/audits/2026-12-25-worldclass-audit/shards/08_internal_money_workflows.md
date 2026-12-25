# Audit Shard: `08_internal_money_workflows`

- **Wave**: 2
- **Base commit**: `dfc97d6`
- **Files in shard**: 40 (8068 lines)
- **Files inspected**: 40
- **Findings**: 29 (critical: 0, high: 8, medium: 13, low: 8)

## Summary

Completed exhaustive read-only audit of all 40 Go source and test files in shard `08_internal_money_workflows` at commit `dfc97d6` (cross-checked against migrations `007`–`221`, `internal/db`, `internal/access`, `internal/payments`, `internal/ledger`, `internal/reports`, and `internal/web` callers, excluding issues already fixed in `18f799d`..`dfc97d6`). Overall architecture shows strong intent on row locking, append-only evidence, and transactional credit-note/dispute balance writers (`orders/integrity.go` `lockSupplierOrder` and migration `216`/`219` are notably solid). However, **8 high**, **12 medium**, and **8 low** concrete issues remain, concentrated in four themes: (1) repository methods overwriting or skipping PostgreSQL RLS `app.current_user_id` / `app.current_organization_id` from caller inputs or target rows (`disputes`, `paymentclaims`, `corrections`, `settlement`, `orders`), (2) missing in-transaction authority locks and separation-of-duties/role enforcement (`disputes.Decide`, `paymentclaims.Decide`/`Confirm`, `corrections.StartReview`/`Decide`, `settlement.ReceiptStore.List`), (3) financial correctness and exposure gaps (`postDisputeLedgerTx` silently ignoring `pgx.ErrNoRows` on conflict, `tradelines.CreateLine` pilot cap summing exposure instead of limits under supplier-scoped RLS, `settlement/receipts.go` unnormalized bank reference replay check + unchecked arithmetic/over-payout clamping, `schedules.ReverseAllocations` collected/state/deadlock bugs, punctuation-only transfer references bypassing `paymentclaims` dedup, unvalidated `evidence_document_id`), and (4) reliability gaps (`paymentclaims.ListFor*` panicking, `disputes.list`/`tradelines.list`/`schedules.evaluatePostgres` swallowing DB errors, `settlement.readPayout` querying inside open `rows` lifecycle + N+1 tx loop, `tradelines.ForContext` data race and O(N) write amplification).

## Findings

### 1. [HIGH] Corrections ReadForBuyer overwrites app.current_user_id with caller-supplied userID

- **File**: `internal/corrections/history.go` (lines `37-50`)
- **Category**: `tenant_isolation`
- **Evidence**: In internal/corrections/history.go:37-48, ReadForBuyer calls `s.pool.Begin(ctx)` and immediately executes `SELECT set_config('app.current_user_id', $1, true)` with the caller-supplied `userID` without checking `db.TenantFromContext(ctx)` and without clearing `app.current_organization_id` from `ctx`.
- **Impact**: Any direct caller of ReadForBuyer(ctx, victimUserID) switches PostgreSQL's `app.current_user_id` to `victimUserID` and reads that user's correction requests and decisions (and retains `ctx`'s organization scope for `correction_org_access`). The integration test at internal/corrections/postgres_test.go:86 relies on this bypass (reading `reviewerID`'s requests through a store scoped to `requesterID`).
- **Recommendation**: Verify `identity, ok := db.TenantFromContext(ctx)` matches `userID` (and clear or reject mismatched organization context) instead of calling `set_config` with the parameter. Update postgres_test.go to switch context via `ForContext(db.WithTenantContext(...))`.

### 2. [HIGH] Corrections StartReview/Decide lack actor-identity check, in-tx authority lock, and RLS role enforcement

- **File**: `internal/corrections/postgres.go` (lines `28-102`)
- **Category**: `security_authz`
- **Evidence**: In internal/corrections/postgres.go:43-102, StartReview never checks `reviewerID != request.RequestedBy`, never verifies `reviewerID == identity.UserID` from `s.ctx`, never checks org membership/role, and discards `reviewerID` without storing it. Decide never verifies `reviewerID == identity.UserID` and never calls `access.LockOrganizationAuthority` (or checks membership/role). Meanwhile `db/migrations/011_milestone10_reporting_history.sql:33-35` policy `correction_org_access` checks only `app.current_organization_id` with no membership, role, or `reviewer_id <> requested_by` check. Also `internal/corrections/store.go:144-160` transition() allows a requester to move their own request to UNDER_REVIEW.
- **Impact**: Membership revocation or role downgrade is not serialized against correction decisions; at the DB/repository boundary, any caller with `app.current_organization_id` set can open, start review on, or approve/reject correction requests under an arbitrary `reviewerID` (and any requester can start review on their own request).
- **Recommendation**: Enforce `identity.UserID == requestedBy`/`reviewerID` from `s.ctx`, call `access.LockOrganizationAuthority(ctx, tx, reviewerID, request.OrganizationID, access.PermissionManageFinancial)` inside StartReview and Decide, forbid `reviewerID == request.RequestedBy` in StartReview (and record reviewer/started_at), and harden RLS/trigger rules on `app.correction_requests` and `app.correction_decisions` to enforce active org role and `reviewer_id = app.current_user_id()` with `reviewer_id <> requested_by`.

### 3. [HIGH] Dispute Decide lacks in-tx authority lock, separation of duties, and outcome/amount bounds

- **File**: `internal/disputes/postgres.go` (lines `103-163`)
- **Category**: `security_authz`
- **Evidence**: In internal/disputes/postgres.go:103-163, Decide never sets `app.current_user_id` before locking `app.disputes ... FOR UPDATE` (line 113), never validates `input.ReviewerID == identity.UserID` from `s.ctx`, never calls `access.LockPlatformAuthority(ctx, tx, input.ReviewerID, access.PermissionReviewDisputes)`, never checks `input.ReviewerID != dispute.OpenedBy` / `dispute.BuyerUserID` / supplier org membership, never checks `input.Outcome` against an allowlist, and never bounds `input.ValidPrincipalKobo` against `dispute.TotalDisputedKobo`. Same missing separation-of-duties and outcome/valid-principal checks exist in internal/disputes/store.go:154-209.
- **Impact**: A dispute reviewer role revocation or user suspension is not serialized against the decision transaction (unlike internal/settlement/receipts.go:136 which calls access.LockPlatformAuthority). A platform reviewer who is also the opener, buyer, or supplier member can unilaterally approve an adjustment reducing buyer debt; arbitrary outcome strings and unbounded ValidPrincipalKobo values corrupt decision evidence.
- **Recommendation**: Require an authenticated TenantContext in Decide whose UserID matches input.ReviewerID, call `access.LockPlatformAuthority(ctx, tx, input.ReviewerID, access.PermissionReviewDisputes)` before querying the dispute, reject self-review (reviewer equals OpenedBy, BuyerUserID, or active member of SupplierOrganizationID), trim and allowlist Outcome, and enforce `ValidPrincipalKobo <= dispute.TotalDisputedKobo` with explicit consistency checks across ValidPrincipalKobo, AdjustmentKobo, and RemainingDisputedKobo.

### 4. [HIGH] Dispute adjustment silently skips ledger posting on idempotency-key conflict

- **File**: `internal/disputes/postgres.go` (lines `183-236`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/disputes/postgres.go:212-218, postDisputeLedgerTx executes `INSERT INTO ledger.transactions(...) VALUES('dispute_adjustment','dispute',$1,$2,now()) ON CONFLICT(idempotency_key) DO NOTHING RETURNING id::text` and returns `nil` when `errors.Is(err, pgx.ErrNoRows)` without checking the existing transaction's amount, reference_id, or event_type. Callers in applyDisputeAdjustmentTx (lines 183-192) then unconditionally execute db.ReduceSchedulePrincipalTx and db.UpdateObligationBalanceTx.
- **Impact**: If a ledger transaction already exists under the derived idempotency key (`dispute-adjustment:<disputeID>:<remainingKobo>`), the obligation balance and repayment schedule are still reduced while no matching ledger posting is created (or verified), producing a silent permanent ledger-vs-balance discrepancy.
- **Recommendation**: Key the adjustment journal on the unique decision.ID (not RemainingDisputedKobo), reject `amount <= 0` inside postDisputeLedgerTx, and on `pgx.ErrNoRows` load and verify the existing transaction's event_type, reference_id, and posted debit/credit amount (returning a conflict error if anything differs).

### 5. [HIGH] Dispute Open and AddEvidence overwrite tenant and actor RLS context from input parameters

- **File**: `internal/disputes/postgres.go` (lines `37-55, 81-96, 118`)
- **Category**: `tenant_isolation`
- **Evidence**: In internal/disputes/postgres.go:37-43, Open discovers `supplierID` via a query or accepts `input.SupplierOrganizationID`, then overwrites `ctx = db.WithTenantContext(ctx, input.OpenedBy, supplierID)` before calling `db.SetObligationContext` (line 50). In internal/web/credit_dispute_handlers.go:66, buyer requests pass `v.Request.SupplierOrganizationID`, causing a buyer session to run the transaction with the supplier's `app.current_organization_id`. Similarly, AddEvidence (internal/disputes/postgres.go:88) blindly executes `set_config('app.current_user_id', $1, true)` with caller-supplied `submittedBy`, and Decide (line 118) switches `ctx` into `dispute.SupplierOrganizationID`.
- **Impact**: Any direct/internal caller of Open or AddEvidence bypasses RLS tenant and actor boundaries: Open grants supplier org scope without verifying membership or buyer relationship against `s.ctx`, and AddEvidence neutralizes the DB trigger `guard_dispute_document_evidence` (migration 127) `NEW.submitted_by IS DISTINCT FROM app.current_user_id()` check because it sets the session user ID to the caller-supplied `submittedBy`.
- **Recommendation**: Never derive or overwrite `app.current_user_id` or `app.current_organization_id` from input parameters or target rows. Require `db.TenantFromContext(s.ctx)` and assert `identity.UserID` equals `OpenedBy`/`submittedBy`/`ReviewerID`. Use a narrow SECURITY DEFINER lock function (matching `app.lock_buyer_payment_claim` in migration 210/213) for buyer dispute creation and evidence submission so buyer requests never adopt supplier org scope.

### 6. [HIGH] PaymentClaims Create accepts unverified, unscanned, or cross-tenant evidence_document_id

- **File**: `internal/paymentclaims/postgres.go` (lines `104-110`)
- **Category**: `security_authz`
- **Evidence**: In internal/paymentclaims/postgres.go:105-109, Create inserts caller-supplied `input.EvidenceDocumentID` directly into `app.payment_claims.evidence_document_id` with no check that the document exists for this buyer/obligation/supplier or has `scan_state = 'CLEAN'`. Migration 044 (`db/migrations/044_payment_sources_and_claims.sql:30`) only defines `REFERENCES app.documents(id)` with no trigger (unlike disputes in migration 127), and PostgreSQL FK validation bypasses RLS.
- **Impact**: A buyer can bind an arbitrary document UUID belonging to another tenant or an unscanned/infected/incomplete upload to a payment claim (and probe document UUID existence via FK error vs success). When a supplier reviews the claim, they may be presented with unverified or cross-tenant document references.
- **Recommendation**: Verify inside the Create transaction (and enforce via a BEFORE INSERT trigger on app.payment_claims mirroring migration 127's `guard_dispute_document_evidence`) that any non-empty `evidence_document_id` was uploaded by `buyer_user_id`, matches the obligation/supplier context, has `upload_completed_at IS NOT NULL`, and has `scan_state = 'CLEAN'`.

### 7. [HIGH] PaymentClaims ReadForBuyer/ReadForSupplier overwrite authenticated RLS context with target ID

- **File**: `internal/paymentclaims/postgres.go` (lines `35-38, 319-325`)
- **Category**: `tenant_isolation`
- **Evidence**: In internal/paymentclaims/postgres.go:319-325, ReadForBuyer calls `s.readList(db.WithTenantContext(ctx, id, ""), "buyer_user_id=$1::uuid", id)` and ReadForSupplier calls `s.readList(db.WithOrganizationContext(ctx, id), "supplier_organization_id=$1::uuid", id)`. In internal/paymentclaims/postgres.go:35, Create skips the `identity.UserID != input.BuyerUserID` check when `db.TenantFromContext(ctx)` is absent (`ok == false`).
- **Impact**: Any repository caller passing another user's or organization's UUID to ReadForBuyer/ReadForSupplier switches the PostgreSQL RLS session identity to the target tenant and returns that tenant's payment claims (IDOR at the repository boundary). Calling Create without a tenant context trusts the caller-supplied BuyerUserID.
- **Recommendation**: Validate `identity, ok := db.TenantFromContext(ctx)` strictly in Create, ReadForBuyer, ReadForSupplier, and ReadForObligation. Reject calls where `!ok`, where `ReadForBuyer` `id != identity.UserID`, or where `ReadForSupplier` `id != identity.OrganizationID`, rather than rewriting the transaction context.

### 8. [HIGH] Trade-line pilot exposure cap misses cross-supplier exposure (RLS) and sums usage instead of limits

- **File**: `internal/tradelines/postgres.go` (lines `70-82`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/tradelines/postgres.go:74-81, CreateLine enforces `local.maxActiveExposureKobo` with `SELECT COALESCE(SUM(current_exposure_kobo+reserved_pending_kobo),0) FROM app.trade_lines WHERE buyer_business_id=$1::uuid AND state NOT IN('CLOSED','EXPIRED')`. Two bugs occur: (1) it sums only current/reserved exposure rather than `approved_limit_kobo` on existing lines, and (2) `app.trade_lines` is constrained by RLS policy `trade_line_runtime_tenant` (`db/migrations/081_phase2_tenant_isolation.sql:140-147`) to `supplier_organization_id = app.current_organization_id()`.
- **Impact**: A buyer can exceed the configured pilot active-exposure cap both by opening multiple unutilized trade lines with the same supplier (each contributing 0 to `current_exposure_kobo + reserved_pending_kobo` while being granted full `approved_limit_kobo`) and by opening trade lines across multiple suppliers whose exposure is hidden by RLS.
- **Recommendation**: Use a narrow SECURITY DEFINER PostgreSQL function (with a domain-prefixed advisory lock on `buyer_business_id`) to sum `approved_limit_kobo` (or max of limit and exposure) across all non-closed/non-expired trade lines for the buyer business across all suppliers, and enforce the cap consistently in both Store.CreateLine and PostgresStore.CreateLine.

### 9. [MEDIUM] Disputes list helper swallows DB errors, causing reports to falsely show zero disputes

- **File**: `internal/disputes/postgres.go` (lines `284-301`)
- **Category**: `reliability`
- **Evidence**: In internal/disputes/postgres.go:284-301, `list` silently returns an empty `[]Dispute{}` on Query error, Scan error, or `rows.Err()`. `internal/web/runtime.go:706,708` wires `disputeStore.ListForObligation` directly into `reports.Source.Disputes`, consumed by `internal/reports/store.go:421` and `667` to compute `DisputeCount` and `OpenDisputeCount`.
- **Impact**: Any database outage, query timeout, or RLS error when generating buyer/supplier history reports silently reports zero disputes and zero open disputes instead of surfacing an error.
- **Recommendation**: Change `reports.Source.Disputes` (and callers) to use the error-returning `ReadForObligation` / `ReadForOrganization` / `ReadForBuyer` methods and fail closed with an error instead of returning `[]Dispute{}`.

### 10. [MEDIUM] PaymentClaims ListFor* methods panic on any database or context error

- **File**: `internal/paymentclaims/postgres.go` (lines `155-172`)
- **Category**: `reliability`
- **Evidence**: In internal/paymentclaims/postgres.go:155-172, ListForObligation, ListForBuyer, and ListForSupplier panic with `panic(fmt.Errorf(...))` on any error returned by ReadForObligation/ReadForBuyer/ReadForSupplier (including transient DB errors, context cancellation, or missing tenant context).
- **Impact**: Any database blip, timeout, client disconnect, or unauthenticated internal call to those interface methods triggers a runtime panic instead of returning a controlled error (risking process crash in background workers or non-recovered goroutines).
- **Recommendation**: Migrate callers to the error-returning `ReadFor*` methods and retire or change the panicking `ListFor*` signatures on `paymentclaims.Service` to return `([]Claim, error)`.

### 11. [MEDIUM] PaymentClaims Decide/Confirm lack in-tx organization authority locks and role checks

- **File**: `internal/paymentclaims/postgres.go` (lines `174-205, 235-287`)
- **Category**: `security_authz`
- **Evidence**: In internal/paymentclaims/postgres.go:174-205 (Decide) and 235-287 (Confirm), neither method calls `access.LockOrganizationAuthority` inside the transaction. `payment_claims_supplier_access` (db/migrations/044_payment_sources_and_claims.sql:47-51) only checks `status = 'active'` with no role check, `payment_claims_runtime_tenant` (db/migrations/081_phase2_tenant_isolation.sql:120-132) checks only `supplier_organization_id = app.current_organization_id()`, and `internal/payments/postgres.go:72-119` RecordTx does not lock supplier membership/role either. Additionally, Decide does not lock `app.obligations` before updating `app.payment_claims` (unlike Confirm).
- **Impact**: Concurrent membership removal, role downgrade, or organization suspension can race past the HTTP pre-check and allow a revoked actor to confirm a buyer payment claim (recording a real payment and reducing debt) or reject a valid claim. At the repository/DB boundary, any active non-financial org member can decide claims.
- **Recommendation**: Call `access.LockOrganizationAuthority(ctx, tx, actor, orgID, access.PermissionManageFinancial)` at the start of both Decide and Confirm (before obligation/claim row locks), lock the obligation row before updating the claim in Decide to match the common lock order, and restrict write RLS/triggers on `app.payment_claims` decisions to authorized financial roles matching `app.current_user_id()`.

### 12. [MEDIUM] Punctuation-only transfer reference bypasses PaymentClaims duplicate-reference check

- **File**: `internal/paymentclaims/postgres.go` (lines `32-42, 91-102`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/paymentclaims/postgres.go:91-99 and internal/paymentclaims/store.go:135-143, `payments.NormalizeReference` strips all characters outside `[A-Za-z0-9]`, and the duplicate check explicitly skips empty normalized values (`AND $2<>''` / `reference != ""`). Create only checks `input.TransferReference == ""` (trimmed), so a reference such as `"---"` or `"..."` passes validation yet normalizes to `""`.
- **Impact**: A buyer can repeatedly submit claims using punctuation-only transfer references and bypass the duplicate-transfer guard (`ErrReferenceUsed`), potentially obtaining duplicate collection holds up to `maxUnconfirmedClaims` or creating confusing duplicate claims for supplier review.
- **Recommendation**: Require `payments.NormalizeReference(input.TransferReference) != ""` (and minimum alphanumeric length, e.g. >= 3) plus reasonable maximum length caps on TransferReference, SourceAccountMasked, and IdempotencyKey in both postgres.go and store.go.

### 13. [MEDIUM] Schedule capacity checks use unchecked int64 addition and fabricate empty-ID targets when unscheduled

- **File**: `internal/schedules/store.go` (lines `320-335, 459-465, 495-501, 675-678, 712-718`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/schedules/store.go:327 (`Store.Allocate`), 461 (`Store.MarkCollected`), 497 (`Store.ReverseCollected`), and 714 (`allocatePostgres`), `capacity` is accumulated with plain `+` on `ledger.Money` (`int64`) instead of `ledger.CheckedAdd`. Also lines 320 and 676 return `[]AllocationTarget{{AmountKobo: amount}}, nil` with empty `ScheduleItemID` when no schedule exists.
- **Impact**: Large schedule totals can overflow `int64` to negative and falsely reject valid allocations/collections (or corrupt capacity checks). Returning a fake empty-ID `AllocationTarget` on missing schedule succeeds during `Allocate` but fails during a subsequent `ReverseAllocations`.
- **Recommendation**: Replace all `capacity += ...` additions with `ledger.CheckedAdd` and either return a clear `ErrScheduleNotFound` or explicitly represent unscheduled allocations with a documented sentinel so `ReverseAllocations` handles them symmetrically.

### 14. [MEDIUM] Schedule ReverseAllocations allows collected > allocated, reopens overdue items, and risks deadlock

- **File**: `internal/schedules/store.go` (lines `370-405, 740-776`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/schedules/store.go:370-405 (`Store.ReverseAllocations`) and 740-776 (`reverseAllocationsPostgres`), reversing an allocation: (1) never checks that `newAllocated >= collected_kobo`, (2) unconditionally sets `state = ItemOpen` when `newAllocated == 0` regardless of `due_at`, `collection_at`, or `CANCELLED`, and (3) in Postgres locks `schedule_items` in caller-supplied slice order without sorting by `ScheduleItemID`.
- **Impact**: Reversing an allocation on an already-collected item breaks the `collected_kobo <= allocated_kobo` invariant; past-due items silently regress to `OPEN` (and cancelled items could reopen); concurrent reversals passing the same items in opposite orders can deadlock on `FOR UPDATE` row locks.
- **Recommendation**: Sort targets by `ScheduleItemID` before locking (and aggregate duplicate IDs cleanly), reject reversing `allocated_kobo` below `collected_kobo` (requiring `ReverseCollected` first), refuse to modify `CANCELLED` items, and when `newAllocated == 0` recompute `OPEN`/`IN_GRACE`/`OVERDUE` using current DB time against `due_at` and `collection_at`.

### 15. [MEDIUM] Schedule evaluatePostgres swallows all DB errors and mixes DB now() with caller timestamp

- **File**: `internal/schedules/store.go` (lines `801-822`)
- **Category**: `reliability`
- **Evidence**: In internal/schedules/store.go:801-822, `evaluatePostgres` discards the `UPDATE` error (`_, _ = s.pool.Exec(...)`), returns `nil` on `Query` error or `rows.Err()`, and silently drops rows that fail `Scan`. It also compares `due_at <= $1` (caller-supplied `now`) in `WHERE` while computing `CASE WHEN now() < due_at ...` using PostgreSQL `now()`.
- **Impact**: Failures evaluating overdue schedules are completely invisible and return `nil` (indistinguishable from no open items). Calling `evaluatePostgres` with a timestamp different from DB wall clock produces inconsistent state transitions.
- **Recommendation**: Return `([]Item, error)` (or add an error-returning `EvaluateContext` and migrate callers), propagate Exec/Query/Scan/Err failures, and use `$1` consistently in both the `CASE` expression and `WHERE` clause.

### 16. [MEDIUM] Settlement readPayout queries inside open rows lifecycle, ignores overflow, and clamps over-payouts

- **File**: `internal/settlement/receipts.go` (lines `102-121`)
- **Category**: `reliability`
- **Evidence**: In internal/settlement/receipts.go:102-121, `readPayout` iterates `rows` from `app.seller_settlement_receipts` with `defer rows.Close()`, then immediately runs `tx.QueryRow(... app.split_fee_allocations ...)` on the same transaction before closing `rows` or checking `rows.Err()`. Additionally, lines 110-114 unmarshal `raw` a second time into an unused `frozen` struct, and lines 106-119 accumulate `v.Paid`, `v.Returned`, and `v.Outstanding` with unchecked `int64` arithmetic and `max(0, ...)`.
- **Impact**: If scanning `app.seller_settlement_receipts` encounters a mid-stream error, the subsequent `tx.QueryRow` executes before `rows.Err()` is inspected (resulting in a misleading `conn busy` or shadowed error); unchecked arithmetic and `max(0, ...)` can silently mask integer overflow or an over-payout (`v.Paid - v.Returned > v.Collected - allocated`).
- **Recommendation**: Explicitly call `rows.Close()` and check `rows.Err()` before issuing the `split_fee_allocations` query. Use `ledger.CheckedAdd`/`CheckedSub`, return an explicit anomaly error if net payout exceeds collectible proceeds instead of clamping to zero, and either verify the frozen fee against `allocated` or remove the dead `frozen` unmarshal.

### 17. [MEDIUM] Settlement receipt replay check does not normalize bank references (double-posting risk)

- **File**: `internal/settlement/receipts.go` (lines `150-172`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/settlement/receipts.go:150-156, Record checks replay by comparing raw `old.Reference == in.Reference` rather than normalizing case/punctuation (unlike `payments.NormalizeReference`). Also, `app.seller_settlement_receipts.bank_reference` is globally `UNIQUE` (db/migrations/138_collection_settlement_routes.sql:18), so reusing a reference across different attempts/orgs hits an unmapped PostgreSQL unique error instead of a clear conflict. Record also does not verify that a `returned` receipt's `OccurredAt` is not earlier than the earliest `paid` receipt (lines 170-172 only compare against customer `paid_at`).
- **Impact**: Entering the same bank transfer reference with different casing or separators (e.g., `REF-123` vs `ref 123`) bypasses the replay check, inserts a second receipt, and double-posts `PostSellerSettlementTx` to the ledger (inflating paid or returned totals until hitting the cap).
- **Recommendation**: Compare and enforce uniqueness on normalized bank references (matching `payments.NormalizeReference`), map PostgreSQL SQLSTATE `23505` to a clean domain conflict error, and validate that a `returned` receipt does not predate any recorded `paid` receipt.

### 18. [MEDIUM] Settlement ReceiptStore.List lacks in-tx org authority check and performs unbounded N+1 transactions

- **File**: `internal/settlement/receipts.go` (lines `42-92`)
- **Category**: `security_authz`
- **Evidence**: In internal/settlement/receipts.go:52-58, `List(ctx, actor, org)` calls `access.LockPlatformAuthority` only when `org == ""`. When `org != ""`, it sets `app.current_user_id` and `app.current_organization_id` without calling `access.LockOrganizationAuthority`. Migration 138 (`db/migrations/138_collection_settlement_routes.sql:10,27`) RLS policies `collection_route_access` and `seller_receipt_read` allow reads whenever `supplier_organization_id = app.current_organization_id()` with no membership check. List also commits the first query (line 75) and then opens a separate transaction per row (lines 79-89) with no LIMIT.
- **Impact**: At the store/DB layer, any caller providing an `org` ID can read that supplier's payout routes and settlement receipts without active membership verification (HTTP currently checks `requireOrganizationAccess`). Under load, List causes an N+1 transaction storm (1+N transactions per page load) with unbounded rows and non-atomic snapshots across payouts.
- **Recommendation**: Call `access.LockOrganizationAuthority(ctx, tx, actor, org, access.PermissionReadFinancial)` when `org != ""` (and tighten RLS policies on `collection_settlement_routes` and `seller_settlement_receipts` to check active membership), add pagination (`LIMIT`), and read payouts + receipts + split allocations in a single `REPEATABLE READ` transaction using batched SQL (`ANY($1::uuid[])`).

### 19. [MEDIUM] Data race in tradelines PostgresStore.ForContext reading transactionalActivationHandler

- **File**: `internal/tradelines/postgres.go` (lines `40-44, 604-606`)
- **Category**: `concurrency`
- **Evidence**: In internal/tradelines/postgres.go:604-606, `ForContext` copies `s.transactionalActivationHandler` without holding `s.mu.RLock()`, whereas `SetTransactionalActivationHandler` (lines 40-44) writes it under `s.mu.Lock()` and `RecordDrawdownReceipt` (lines 222-224) reads it under `s.mu.RLock()`.
- **Impact**: A data race occurs if `ForContext` runs concurrently with `SetTransactionalActivationHandler` during startup or reconfiguration.
- **Recommendation**: Hold `s.mu.RLock()` inside `ForContext` when reading `s.transactionalActivationHandler` (and any mutable hook fields copied onto the facade).

### 20. [MEDIUM] Trade-line mutations rewrite all historical drawdowns/reservations/outbox rows and mutate org context mid-tx

- **File**: `internal/tradelines/postgres.go` (lines `439-538`)
- **Category**: `concurrency`
- **Evidence**: In internal/tradelines/postgres.go:439-538, `persistAggregateTx` iterates over every drawdown and every reservation on `trade_line_id` and executes `INSERT ... ON CONFLICT DO UPDATE` for each row on every single mutation (even Suspend/Resume/ReduceLimit), and `appendAggregateEventsTx` attempts to insert outbox events for every drawdown's current state on every mutation. Line 476 also calls `set_config('app.current_organization_id', line.SupplierOrganizationID, true)` mid-loop when a buyer resolves a receipt dispute.
- **Impact**: O(N) write amplification and row-lock churn per mutation on active trade lines degrades performance and increases lock contention/deadlock risk as drawdown history grows. Changing `app.current_organization_id` mid-transaction unexpectedly widens the remaining statements of a buyer-scoped transaction into supplier scope.
- **Recommendation**: Track dirty drawdown/reservation IDs and upsert/emit outbox events only for the specific records modified by the operation, and emit receipt-dispute audit events via a narrow SECURITY DEFINER function or at the very end of the transaction without altering `app.current_organization_id` mid-loop.

### 21. [MEDIUM] Trade-lines PostgresStore masks DB outages as not-found, empty lists, or buyer mismatch

- **File**: `internal/tradelines/postgres.go` (lines `90-122, 155-158, 213-216, 320-325`)
- **Category**: `reliability`
- **Evidence**: In internal/tradelines/postgres.go:90-122, `Get` returns `false` on any DB/tx error and `list` returns `[]TradeLine{}` on any error from `readList`. In `loadForMutation` (lines 320-325), any error looking up `trade_line_id` from `drawdowns` returns `"drawdown not found"`. In `ConfirmDrawdown` (line 155) and `RecordDrawdownReceipt` (line 213), `_ = tx.QueryRow(... app.can_purchase ...).Scan(&allowed)` discards DB errors.
- **Impact**: Database outages, timeouts, and permission errors are masked as missing trade lines, empty lists, or `"buyer mismatch"` errors instead of surfacing retryable service errors.
- **Recommendation**: Propagate database errors explicitly via error-returning `GetContext`/`ReadFor*` methods, distinguish `pgx.ErrNoRows` from operational errors in `loadForMutation`, and check/return errors from `app.can_purchase` queries before continuing in the transaction.

### 22. [LOW] Corrections Open stores JSON null evidence, Get has torn reads, and list queries are unbounded

- **File**: `internal/corrections/postgres.go` (lines `28-41, 104-135`)
- **Category**: `reliability`
- **Evidence**: In internal/corrections/postgres.go:32, `json.Marshal(evidence)` encodes a `nil` slice as JSON `'null'`, bypassing the column `DEFAULT '[]'::jsonb` (`NOT NULL` permits JSON `'null'`). Lines 104-114 (`Get`) fetch the request and decisions in separate transactions (torn read). Lines 116-135 (`ListForOrganization`) and `history.go:48` (`ReadForBuyer`) lack `LIMIT` (and `ListForOrganization` lacks a timeout). `Open` also lacks a `subjectType` allowlist and length caps on `reason`, `sourceEventID`, and `evidence`.
- **Impact**: Unbounded history reads can exhaust memory or stall connections; `Get` can return `State: OPEN` alongside a committed decision; malformed/null JSON evidence and huge inputs degrade data quality and auditability.
- **Recommendation**: Default `nil` evidence to `[]string{}`, validate `subjectType` against an allowlist plus length/count caps, read request + decisions inside a single `RepeatableRead` transaction in `Get`, and add pagination (`LIMIT`) and a context timeout to `ListForOrganization`.

### 23. [LOW] Disputes non-atomic Get / missing timeouts, missing zero-adjustment event, and minor orders hygiene gaps

- **File**: `internal/disputes/postgres.go` (lines `245-263`)
- **Category**: `reliability`
- **Evidence**: In internal/disputes/postgres.go, Open/AddEvidence/Decide/BlockedAmount/Get/list/readList/evidence/decisions execute without `context.WithTimeout`, and `Get` (lines 245-263) issues 3 separate queries outside a transaction. `applyDisputeAdjustmentTx` emits an outbox event only when `AdjustmentKobo > 0`, leaving zero-adjustment resolutions with no outbox event. In `internal/orders/orders.go`, `CreateCreditNote` (lines 488-524) accepts draft notes exceeding order principal/outstanding, `CreateLineItems` (line 346) does not cap aggregate line-item total against order principal, `MemoryStore.CreateCreditNote` / `List*` ignore `ctx.Err()`, and `internal/orders/orders_test.go:75` retains a stale `(dual control)` comment contradicting single-owner confirmation in migrations 213/216.
- **Impact**: Long-running DB queries can pin pool connections; `Get` can show inconsistent dispute state vs decisions under concurrent resolution; zero-adjustment dispute closures do not trigger outbox-driven notifications/projections; noisy oversized draft credit notes and mismatched line-item totals can accumulate until rejected at approval.
- **Recommendation**: Use a single `RepeatableRead` transaction for `disputes.Get`, apply bounded timeouts to repository calls, emit a `dispute.decided` / `dispute.resolved` outbox event on every decision, warn or cap draft credit notes against order principal (allowing only pre-activation drafts up to principal), check `ctx.Err()` in `orders.MemoryStore`, and update the stale dual-control comment in `orders_test.go`.

### 24. [LOW] Orders beginTx trusts explicit actor/org inputs when TenantContext is missing

- **File**: `internal/orders/orders.go` (lines `280-283, 326-341`)
- **Category**: `security_authz`
- **Evidence**: In internal/orders/orders.go:326-341, `beginTx` fills `identity.UserID` / `identity.OrganizationID` from caller-supplied `explicitUser` / `explicitOrg` whenever `db.TenantFromContext(ctx)` is empty. In `MemoryStore.ApproveCreditNote` (line 280), tenant/reviewer matching is skipped whenever `db.TenantFromContext(ctx)` returns `!ok`.
- **Impact**: Direct/internal callers that pass an unscoped context bypass the tenant-context invariant and can execute order writes under arbitrary actor/org IDs (mitigated on HTTP endpoints by middleware, though inconsistent with the repository's fail-closed contract).
- **Recommendation**: Require `db.TenantFromContext(ctx)` to be present in `beginTx` (returning `ErrAuthority` when missing) and assert equality against any explicit input actor/org IDs; fail closed similarly in `MemoryStore.ApproveCreditNote` when tenant context is required.

### 25. [LOW] Minor consistency and observability gaps across paymentclaims and schedules

- **File**: `internal/paymentclaims/postgres.go` (lines `207-220, 255-267`)
- **Category**: `reliability`
- **Evidence**: In internal/paymentclaims/store.go:114 and 269, `Store.Create` holds `s.mu.Lock()` across `s.lookup(input.ObligationID)` and `Store.Confirm` holds `s.mu.Lock()` across `recorder.Record(...)`. In internal/paymentclaims/postgres.go:255, `Confirm` returns raw `pgx.ErrNoRows` instead of `ErrNotFound`, line 264 ignores `RowsAffected()` on `SELECT ... FOR UPDATE`, and `ActiveHold` (lines 207-220) silently returns `math.MaxInt64` on any error without logging or emitting a metric. In `internal/schedules/adjustment.go:53`, cancelling a fully forgiven item sets `PrincipalDueKobo = 0`, whereas `internal/db/schedule_adjustment.go:64` preserves the original `PrincipalDueKobo`.
- **Impact**: Slow callbacks in the in-memory store serialize all claim operations and risk reentrant deadlocks; silent fail-closed `ActiveHold` can halt collections site-wide with zero diagnostic signal during a DB/RLS issue; divergent `PrincipalDueKobo` on cancelled items complicates parity tests between memory and Postgres schedules.
- **Recommendation**: Call `s.lookup` before locking in `Store.Create` (and avoid reentrancy in `Confirm`), map `pgx.ErrNoRows` to `ErrNotFound` and verify the locked obligation row exists in `Confirm`, log/increment a metric (without leaking PII) when `ActiveHold` fails closed, and align `schedules/adjustment.go` to preserve original `PrincipalDueKobo` on `CANCELLED` items.

### 26. [LOW] PaymentClaims idempotency key trimming, global collision scope, and clock skew on hold_expires_at

- **File**: `internal/paymentclaims/postgres.go` (lines `32-65, 105-108`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/paymentclaims/postgres.go:32, Create checks `input.IdempotencyKey == ""` without `strings.TrimSpace` (unlike store.go:104 which trims during validation yet keys `s.byKey[input.IdempotencyKey]` untrimmed at line 108/152). Additionally, the advisory lock and unique key (`"payment-claim:" + input.IdempotencyKey`) are global across all buyers and obligations. Create also mixes Go clock `s.now().Add(24*time.Hour)` for `hold_expires_at` with PostgreSQL `now()` for `created_at` (line 107).
- **Impact**: Whitespace-only keys are accepted in Postgres; `"key"` and `"key "` collide or diverge in memory; one buyer using a predictable idempotency key blocks another buyer from using that same string; clock skew >24h between app server and DB can violate `CHECK (hold_expires_at > created_at)`.
- **Recommendation**: Trim `input.IdempotencyKey` before validation and lookup in both stores, scope idempotency keys per buyer/obligation (or document and validate high-entropy keys), and compute `hold_expires_at` in PostgreSQL using `now() + interval '24 hours'` so it is consistent with `created_at`.

### 27. [LOW] Schedule CreateDefault fails on FixedZone locations and CreateTx ignores conflicting terms on replay

- **File**: `internal/schedules/store.go` (lines `119-121, 213-217, 237, 623-638`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/schedules/store.go:237, `CreateDefault` passes `Timezone: collectionAt.Location().String()` to `Create`, which calls `time.LoadLocation(input.Timezone)` (line 119). If `collectionAt` uses a `time.FixedZone("WAT", 3600)` (e.g., from `tradelines.lagosLocation()` fallback), `Location().String()` is `"WAT"`, which `time.LoadLocation` rejects. Also `CreateTx` (lines 623-638) returns an existing schedule on conflict without checking whether the stored terms match `input`, and `Create` (line 213) checks `collection` against midnight of `due` rather than `due` itself when `FirstCollectionAt` is provided.
- **Impact**: `CreateDefault` fails unexpectedly when given a fixed-zone `time.Time`; replaying `CreateTx` with different principal/dates silently returns a mismatched schedule; `FirstCollectionAt` can schedule collection earlier on the due date than `DueAt`.
- **Recommendation**: Map fixed `+01:00` (`WAT`) or blank locations explicitly to `"Africa/Lagos"` (or `"UTC"`), verify existing schedule attributes in `CreateTx` on conflict, and ensure `collection` cannot precede `due` unless explicitly intended and documented.

### 28. [LOW] Settlement connector returns invalid banks on error, weak whitespace validation, and overwrites created_at

- **File**: `internal/settlement/connector.go` (lines `25-30, 51-54, 66`)
- **Category**: `reliability`
- **Evidence**: In internal/settlement/connector.go:53, `Banks` returns `out.Banks, ValidateBanks(out.Banks)` — returning a non-nil slice alongside a validation error. Line 66 ignores `json.Marshal(in)` error. In `internal/settlement/provider.go:47,56,65`, `ValidateBanks`, `ValidateInput`, and `ValidateDestination` check `== ""` instead of `strings.TrimSpace(...) == ""`. In `internal/settlement/store.go:29,50,75`, `Register` sets `app.current_organization_id` from `in.OrganizationID` without checking `db.TenantFromContext(ctx)`, never sets `app.current_user_id`, and overwrites `created_at=now()` on `READY -> STARTED`.
- **Impact**: Callers that fail to discard `Banks` on error may receive invalid bank entries; whitespace-only provider references or account names pass destination validation; `Register` loses original creation timestamp during recovery and trusts `in.OrganizationID` without checking caller context.
- **Recommendation**: Return `nil, err` when `ValidateBanks` fails, check `json.Marshal` errors, use `strings.TrimSpace` in `provider.go` validators, verify `db.TenantFromContext(ctx)` in `settlement.Register`, preserve `created_at` (add a `started_at` column) on `READY -> STARTED`, and configure explicit transport dial/TLS/header timeouts plus private/loopback IP rejection as defense in depth on `NewConnector`.

### 29. [LOW] TradeLines Store timezone mismatch, CancelDrawdown delegate gap, and missing input/state guards

- **File**: `internal/tradelines/store.go` (lines `250-295, 409-415, 610-618, 682-708, 798-810`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/tradelines/store.go:409-415, `ReserveDrawdown` parses `input.DueDate` via `time.Parse("2006-01-02", input.DueDate)` (UTC midnight) while defaulting `input.DueDate` using `lagosLocation()` (WAT, UTC+1). Line 614 (`CancelDrawdown`) checks `resolvingIssue && actorID == line.BuyerUserID`, missing delegated buyers and accepting any non-empty `actorID` when `PENDING`/`CONFIRMED`. Line 682 (`SetMandateState`) permits updating mandate/version on `CLOSED`/`EXPIRED` lines. Line 801 (`expireReservationsLocked`) silently clamps negative `ReservedPendingKobo` to `0`. Lines 250-295 (`CreateLine`) lack an upper bound (`maxOrderMoney`) on `ApprovedLimitKobo` and format/length checks on `Cadence`/`TermsVersion`/`InvoiceDocumentHash`.
- **Impact**: Off-by-one-hour due-date validation for WAT schedules (`00:30 WAT` on the due date is rejected as before due date); delegated buyers could bypass the `resolvingIssue` buyer-cancel restriction in `MemoryStore` or direct calls; closed lines remain mutable via `SetMandateState`; negative reserved exposure is silently hidden instead of alerting.
- **Recommendation**: Parse `DueDate` with `time.ParseInLocation("2006-01-02", input.DueDate, lagosLocation())`, check `s.isAuthorizedBuyer` (and party identity for all states) in `CancelDrawdown`, refuse `SetMandateState` on `CLOSED`/`EXPIRED` lines, return/alert on negative `ReservedPendingKobo` rather than clamping, and enforce `maxOrderMoney` plus string format/length validation.

## World-Class Recommendations

- Eliminate all repository-level `set_config('app.current_user_id'/'app.current_organization_id', ...)` calls driven by method arguments or target rows: enforce one strict `db.RequireTenantContext(ctx)` helper across every Postgres store, and route cross-party locks (buyer dispute open/evidence, buyer payment claim lock, buyer/platform exposure check) exclusively through narrow `SECURITY DEFINER` PostgreSQL functions with `SET search_path = pg_catalog, app, pg_temp`.
- Standardize an in-transaction authority-lock contract matching `orders/integrity.go` `lockSupplierOrder`: every mutating workflow (`corrections`, `disputes`, `paymentclaims`, `settlement`, `tradelines`) should call `access.LockOrganizationAuthority` or `access.LockPlatformAuthority` *before* financial row locks, and enforce matching membership/role/self-review invariants in PostgreSQL RLS or BEFORE triggers so no caller can bypass them.
- Unify all money-adjustment and ledger-posting idempotency semantics: never return `nil` on `ON CONFLICT DO NOTHING` without asserting exact intent/amount equality with the existing `ledger.transactions`/`postings` row, key adjustment journals on immutable decision/receipt IDs, normalize all external transfer/bank references consistently with a minimum alphanumeric length check, and check `ledger.CheckedAdd`/`CheckedSub` everywhere (replacing silent clamping like `max(0, ...)` and `ReservedPendingKobo = 0` with explicit anomaly errors and metrics).
- Retire all error-swallowing and panicking `List*`/`Get`/`Evaluate` methods (`paymentclaims.ListFor*`, `disputes.list`, `tradelines.list`/`Get`, `schedules.evaluatePostgres`) in favor of context-aware, error-returning, paginated (`LIMIT`/cursor) `Read*` methods so DB outages always surface as 503/errors rather than panics or false empty histories/zero dispute counts.
- Add automated negative PostgreSQL integration tests under `kredit_app` (using `APP_DATABASE_URL`, never owner connections) covering: (a) cross-tenant ID/context spoofing for every `Read*`/`Open`/`AddEvidence`/`Decide`, (b) concurrent revocation during `disputes.Decide`, `paymentclaims.Confirm`/`Decide`, and `corrections.Decide`, (c) `postDisputeLedgerTx` conflict with mismatched amount, (d) cross-supplier `maxActiveExposureKobo` enforcement, (e) `evidence_document_id` ownership/CLEAN enforcement on `payment_claims`, (f) normalized duplicate bank references in `settlement/receipts.go`, and (g) `-race` coverage on `tradelines.PostgresStore.ForContext`.
- Eliminate O(N) write amplification in `tradelines/postgres.go` by tracking dirty drawdowns/reservations per operation and issuing targeted single-row upserts and outbox appends, and collapse `settlement/receipts.go` `List` from 1+N transactions into a single paginated `REPEATABLE READ` snapshot with batched queries.
- Adopt a shared `money.ValidateNonEmpty(s, minAlnum, maxBytes)` and `maxOrderMoney` (`2^53 - 1`) validation layer across `orders`, `paymentclaims`, `disputes`, `corrections`, `settlement`, and `tradelines` so whitespace-only strings, punctuation-only references, JSON `null` slices, oversized payloads, and JS-unsafe integers are rejected uniformly at both service and DB boundaries.

## Files Assigned

- `internal/corrections/history.go`
- `internal/corrections/postgres.go`
- `internal/corrections/postgres_test.go`
- `internal/corrections/store.go`
- `internal/corrections/store_test.go`
- `internal/disputes/ledger_posting_test.go`
- `internal/disputes/postgres.go`
- `internal/disputes/postgres_test.go`
- `internal/disputes/store.go`
- `internal/disputes/store_test.go`
- `internal/orders/audit_erp_postgres_test.go`
- `internal/orders/audit_postgres_test.go`
- `internal/orders/audit_split_reversal_postgres_test.go`
- `internal/orders/credit_note_binding_postgres_test.go`
- `internal/orders/integrity.go`
- `internal/orders/integrity_test.go`
- `internal/orders/orders.go`
- `internal/orders/orders_test.go`
- `internal/paymentclaims/postgres.go`
- `internal/paymentclaims/postgres_test.go`
- `internal/paymentclaims/review_replay.go`
- `internal/paymentclaims/review_replay_postgres_test.go`
- `internal/paymentclaims/review_replay_test.go`
- `internal/paymentclaims/store.go`
- `internal/paymentclaims/store_test.go`
- `internal/schedules/adjustment.go`
- `internal/schedules/adjustment_test.go`
- `internal/schedules/fuzz_test.go`
- `internal/schedules/postgres_test.go`
- `internal/schedules/store.go`
- `internal/schedules/store_test.go`
- `internal/settlement/audit_response_boundary_test.go`
- `internal/settlement/connector.go`
- `internal/settlement/provider.go`
- `internal/settlement/receipts.go`
- `internal/settlement/store.go`
- `internal/tradelines/postgres.go`
- `internal/tradelines/postgres_test.go`
- `internal/tradelines/store.go`
- `internal/tradelines/store_test.go`
