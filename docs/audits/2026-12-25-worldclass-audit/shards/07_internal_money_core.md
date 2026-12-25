# Audit Shard: `07_internal_money_core`

- **Wave**: 2
- **Base commit**: `dfc97d6`
- **Files in shard**: 40 (7355 lines)
- **Files inspected**: 40
- **Findings**: 25 (critical: 0, high: 5, medium: 12, low: 8)

## Summary

Exhaustively audited all 40 files in shard `07_internal_money_core` (`internal/credit`, `internal/ledger`, `internal/payments`) plus supporting database migrations, grant templates, and callers (`internal/billing`, `internal/db`, `internal/schedules`, `internal/web`, `internal/paymentclaims`, `internal/orders`, `internal/referrals`). The money core has strong foundational controls (double-entry enforcement with deferred DB trigger, overflow-safe integer fee arithmetic, explicit deemed-acceptance system evidence, canonical agreement byte preservation, optimistic versioning, and atomic payment transactions). However, 5 high, 12 medium, and 8 low verifiable defects were identified—most notably cross-tenant payment idempotency-key collision/probing, unverified `buyer_payment_claim` and `adjustment` payment sources, absent RLS and tenant/type scoping on `ledger.*` and `GetByReference`, inverted snapshot/request lock order risking deadlocks in `recordReceiptTransaction`, missing state/ceiling/expiry guards in `SetMandate`/`AuthorizeMandate`, cache-dependent write routing in `mutateAs`, stale/non-atomic fallback mutators in `credit.PostgresStore`, `ReverseContext` overwriting paid/invoiced collection fees to `refunded`, activation ledger `reference_type='obligation'` mismatch storing `credit_request_id`, and `payments.postLedgerTx` bypassing `ledger.PostgresStore` outbox emission.

## Findings

### 1. [HIGH] Inverted lock order between recordReceiptTransaction and persistViewAs risks deadlocks

- **File**: `internal/credit/postgres.go` (lines `461, 493, 505`)
- **Category**: `Concurrency & Deadlock Risk`
- **Evidence**: In `internal/credit/postgres.go:461`, `recordReceiptTransaction` acquires `FOR UPDATE` on `app.credit_aggregate_snapshots` first, then calls `INSERT INTO app.system_acceptances` (whose trigger `guard_system_acceptance` in `db/migrations/112_system_acceptance_evidence.sql:76` locks `app.credit_requests FOR UPDATE`) and `syncNormalizedCreditWithEvidence` (line 505, which upserts/updates `app.credit_requests`). By contrast, `persistViewAs` (`internal/credit/postgres_persistence.go:61-68`) and `db.UpdateObligationBalanceTx` (`internal/db/schedule_adjustment.go:116-123`) update/lock `app.credit_requests` first and `app.credit_aggregate_snapshots` second.
- **Impact**: Concurrent buyer receipt confirmation or worker `AutoActivateMatured` racing against another credit-request mutation can deadlock (PostgreSQL SQLSTATE `40P01`) because row locks are acquired in opposite order.
- **Recommendation**: Establish a single canonical lock order across all credit mutations: lock `app.credit_requests` (`FOR UPDATE`) before `app.credit_aggregate_snapshots` (`FOR UPDATE`). In `recordReceiptTransaction`, lock the `app.credit_requests` row (matching `supplier_organization_id` and `buyer_business_id`) first, then lock and reload the snapshot row, and ensure `syncNormalizedCreditWithEvidence` preserves that order.

### 2. [HIGH] SetMandate and AuthorizeMandate omit state, ceiling, validity-window, and returned-mandate checks

- **File**: `internal/credit/store.go` (lines `492-525`)
- **Category**: `Financial & State-Machine Integrity`
- **Evidence**: `credit.Store.SetMandate` (internal/credit/store.go:508-525) performs no check on `r.State`, `mandate.AmountCeiling`, `mandate.StartsAt`, or `mandate.EndsAt`. It overwrites `r.MandateID` even when `r.State` is `CANCELLED`, `DECLINED`, `READY_TO_RELEASE`, or `ACTIVE`, and transitions `BuyerAccepted` to `ReadyToRelease` whenever `mandate.Status == mandates.Active` regardless of ceiling or expiry (unlike `Accept` at lines 545,558 and `Release` at line 570). Moreover, `db/migrations/219_payment_evidence_and_commitments.sql:117` skips `guard_mandate_commitment` capacity enforcement when `NEW.state='ACTIVE'`. Separately, `AuthorizeMandate` (internal/credit/store.go:492-505) promotes `r.State` to `ReadyToRelease` without verifying that the provider-returned mandate's `AmountCeiling`, ownership fields, and validity window satisfy the request.
- **Impact**: A buyer or mandate-sync flow can attach an under-ceiling or expired mandate and prematurely mark an accepted request `READY_TO_RELEASE`, swap `r.MandateID` on terminal (`CANCELLED`/`DECLINED`) requests, or replace a mandate on an `ACTIVE` obligation without capacity validation.
- **Recommendation**: In `SetMandate`, distinguish status refreshes of the currently attached mandate (`mandate.ID == r.MandateID`) from mandate replacement: reject replacement on terminal states (`CANCELLED`, `DECLINED`) and gate replacement on `ACTIVE`/released obligations explicitly; only transition `BuyerAccepted -> ReadyToRelease` when `AmountCeiling >= int64(r.PrincipalKobo)` and `StartsAt`/`EndsAt` cover `s.now()`. In `AuthorizeMandate`, validate the returned mandate's ownership, ceiling, and validity window before saving or transitioning state.

### 3. [HIGH] No RLS or tenant/reference_type scoping on ledger journal tables and GetByReference

- **File**: `internal/ledger/postgres.go` (lines `231-294`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: `infra/postgres/roles.sql:135` grants `SELECT, INSERT ON ALL TABLES IN SCHEMA ledger TO kredit_app, kredit_worker`, and no migration enables RLS on `ledger.transactions` or `ledger.postings`. `PostgresStore.GetByReference` (internal/ledger/postgres.go:231-294) accepts no `context.Context`, no tenant scope, and no `reference_type` filter; it executes `SELECT ... FROM ledger.transactions WHERE reference_id = $1` directly on `s.pool` and loads postings via `ANY($1::uuid[])`.
- **Impact**: Database-layer tenant isolation does not exist for the financial journal. Any future caller or bug passing an unvalidated or colliding `reference_id` can read cross-tenant ledger postings or merge entries belonging to different `reference_type` values sharing an identifier. Currently `internal/web/credit_payment_handlers.go:125` relies solely on pre-checking obligation ownership in Go.
- **Recommendation**: Add a tenant-scoped `GetByReferenceContext(ctx context.Context, referenceType, referenceID string)` method that validates `db.TenantFromContext(ctx)` and filters by `reference_type`, and migrate `ledger.transactions` / `ledger.postings` to include `supplier_organization_id` (or enforce RLS via SECURITY INVOKER joins / restricted SELECT grants plus SECURITY DEFINER scoped lookup functions) so `kredit_app` cannot freely read arbitrary tenant journals.

### 4. [HIGH] Global payment idempotency keys allow cross-tenant collision DoS and existence probing

- **File**: `internal/payments/postgres.go` (lines `99-107, 183-201, 216-226`)
- **Category**: `Tenant Isolation & Security`
- **Evidence**: db/migrations/005_milestone4_payments.sql:17 defines `idempotency_key text NOT NULL UNIQUE` globally (not per organization), and `postLedgerTx` writes global `"payment:"+input.IdempotencyKey` and `"collection-fee:"+input.IdempotencyKey` keys to `ledger.transactions` (internal/payments/postgres.go:216,224). In `RecordTx` (internal/payments/postgres.go:100-107,183-201), `loadByIdempotency` runs under RLS, so a collision with another tenant's key returns `found == false`, `INSERT ... ON CONFLICT (idempotency_key) DO NOTHING` affects 0 rows, and the follow-up `loadByIdempotency` fails with `"concurrent idempotent payment could not be loaded"`. `internal/web/credit_payment_handlers.go:32-35,55` passes caller-supplied `in.IdempotencyKey` / `Idempotency-Key` directly into `RecordInput.IdempotencyKey` without tenant scoping.
- **Impact**: Any supplier using a common or predictable idempotency key (e.g., `pay-1`, `inv-100`) already used by another tenant suffers a permanent payment-recording denial of service, and an attacker can probe whether another tenant has recorded a payment under a guessed idempotency key.
- **Recommendation**: Scope caller-supplied idempotency keys by tenant (e.g., migrate `app.payments` to `UNIQUE (supplier_organization_id, idempotency_key)` for manual sources or namespace manual keys internally as `org:<supplier_org_id>:<client_key>`) while preserving global uniqueness for worker/claim-owned keys (`collection-attempt:<attempt_id>`, `payment-claim:<claim_id>`). Never leak raw cross-tenant collision errors.

### 5. [HIGH] Unverified buyer_payment_claim and adjustment sources allow provenance spoofing and misposted settlements

- **File**: `internal/payments/store.go` (lines `343-357`)
- **Category**: `Security & Financial Provenance`
- **Evidence**: In `internal/payments/store.go:343-357`, `reservedKey` blocks `"payment-claim:"` only when `input.SourceType != SourceBuyerClaim`, and `validSource` accepts both `SourceBuyerClaim` and `SourceAdjustment`. In `internal/payments/postgres.go:82-90`, `RecordTx` enforces provenance checks only for `SourceCollected` — it does not verify that a `SourceBuyerClaim` payment references an actual pending `app.payment_claims` row, nor does it block `SourceAdjustment` (which posts to `ledger.AccountVoluntarySettlement` at lines 212-218 instead of `RETURNS_ADJUSTMENT_CONTROL` or `WRITE_OFF_CONTROL`). Meanwhile `internal/web/credit_payment_handlers.go:38` blocks only `SourceCollected`.
- **Impact**: A supplier calling the manual payment endpoint can pass `source_type: "buyer_payment_claim"` with `idempotency_key: "payment-claim:<claim_id>"` to spoof buyer-claim provenance or squat on a claim key before `paymentclaims.Confirm` runs, or pass `source_type: "adjustment"` to record a non-cash adjustment as a voluntary cash settlement in `VOLUNTARY_SETTLEMENT_CONTROL` (corrupting settlement reconciliation).
- **Recommendation**: Reject `SourceBuyerClaim` and `SourceAdjustment` on manual payment recording (and in `internal/web/credit_payment_handlers.go`, allowlist only `integrated_voluntary`, `supplier_recorded_transfer`, and `cash_recorded`). In `RecordTx` and a DB trigger mirroring `guard_collected_payment_provenance`, require `SourceBuyerClaim` payments to match an existing `app.payment_claims` row for the same obligation, amount, currency, and `payment-claim:<claim.id>` key, and restrict `SourceAdjustment` away from settlement cash accounts.

### 6. [MEDIUM] mutateAs depends on an evictable 512-entry process-local cache for tenant routing

- **File**: `internal/credit/postgres.go` (lines `144-188, 719-747`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: `PostgresStore.mutateAs` (internal/credit/postgres.go:719-747) reads `organizationID` exclusively from the process-local `s.requests[requestID]` cache and returns `ErrRequestNotFound` if absent. `markLoaded` (lines 144-188) evicts entries once the cache exceeds `projectionLimit = 512`, and `InvalidateObligation` (postgres_persistence.go:157-174) also deletes entries. Mutations do not receive `supplierOrganizationID` from the caller or look up authorized scope directly in PostgreSQL.
- **Impact**: Under >512 active credit requests, across multi-replica deployments where read and write land on different API processes, or right after a payment/dispute invalidation, legitimate mutations (`UpdateDraft`, `Send`, `Cancel`, `Review`, `Decline`, `AuthorizeMandate`, `SetMandate`, `Accept`, `Release`) fail spuriously with `ErrRequestNotFound` (404).
- **Recommendation**: Stop relying on the process-local projection cache as a routing requirement for writes. Pass explicit tenant context (`supplierOrganizationID` for supplier mutations; resolve buyer-authorized request scope directly inside the transaction via RLS/SQL for buyer mutations) into `mutateAs` / `loadViewForTenant`, keeping the projection purely as an optional read optimization or removing it entirely.

### 7. [MEDIUM] Trade-line drawdown activation records UUIDs as legal names/person_id, skips replay validation, and overwrites caller GUC

- **File**: `internal/credit/postgres.go` (lines `258-276`)
- **Category**: `Evidence Integrity & Idempotency`
- **Evidence**: In `internal/credit/store.go:205-210, 224-234`, `ActivateTradeLineDrawdown` writes raw UUIDs into `SupplierLegalName` (`input.SupplierOrganizationID`) and `BuyerLegalName` (`input.BuyerBusinessID`) in the canonical agreement JSON, writes `input.BuyerUserID` into `Acceptance.PersonID` (unlike `PostgresStore.Accept` at `internal/credit/postgres.go:397`, which resolves `app.persons.id`), and on replay returns the existing snapshot without verifying matching terms. In `internal/credit/postgres.go:262-276`, `ActivateTradeLineDrawdownTx` executes `set_config('app.current_user_id', input.BuyerUserID, true)`, overwriting the caller's `app.current_user_id` for the remainder of the caller's transaction, and also returns `existing` without verifying `SupplierOrganizationID`, `BuyerBusinessID`, `PrincipalKobo`, or `DrawdownAgreementHash`.
- **Impact**: Trade-line drawdown agreements embed raw UUIDs instead of legal party names, corrupt `app.agreement_acceptances.person_id` with a user ID, risk silently accepting a conflicting replay under an existing `DrawdownID`, and leave the caller's transaction running under the buyer's user identity instead of the supplier/actor who invoked `ActivateTradeLineDrawdownTx`.
- **Recommendation**: Pass actual supplier/buyer legal names and the verified `app.persons.id` into `TradeLineActivationInput` (and reject missing values). On replay of an existing drawdown snapshot, verify all materially identical fields (`SupplierOrganizationID`, `BuyerBusinessID`, `PrincipalKobo`, `DueDate`, `CollectionAt`, `DrawdownAgreementHash`). Save and restore the caller's `app.current_user_id` / `app.current_organization_id` GUCs (or avoid overwriting them if already set to an authorized actor).

### 8. [MEDIUM] PaymentSnapshot, ApplyPayment, and ApplyAdjustment use stale cache, leak failed mutations, and skip authority locks

- **File**: `internal/credit/postgres.go` (lines `626-649`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In `internal/credit/postgres_projection.go:66-76`, `hydrateByObligation` returns `nil` immediately whenever an obligation exists in the process-local cache without reloading PostgreSQL. `PostgresStore.PaymentSnapshot`, `ApplyPayment`, and `ApplyAdjustment` (`internal/credit/postgres.go:626-649`) rely on it. On a DB write failure inside `persistByObligation` (`internal/credit/postgres_persistence.go:142-153`), `s.Store.ApplyPayment` has already mutated `s.obligations[obligationID]` and bumped `request.Version` in memory without calling `s.discard(requestID)`. Additionally, `persistByObligation` calls `s.persist(requestID)` -> `persistAs(requestID, "", "")` with empty actor ID and empty permission, skipping `LockOrganizationAuthority` and `lock_purchase_permission`.
- **Impact**: Any caller using `PostgresStore.PaymentSnapshot`, `ApplyPayment`, or `ApplyAdjustment` can read stale cached balances (including after worker collections or payments in another process), corrupt in-memory state when a DB write conflicts or fails, and bypass explicit application-level authority locking. (In `internal/web/runtime.go:623-667`, these paths are wired for non-Postgres fallback, and `claimSnapshot` still references `creditRuntime.PaymentSnapshot`.)
- **Recommendation**: Always load fresh state from PostgreSQL inside a caller-owned transaction (or require explicit tenant context via `CollectionStateContext` / `payments.PostgresStore`), discard the cached aggregate on any persistence failure, and forbid `persistAs` with empty actor/permission on `PostgresStore` mutations. Remove `ApplyPayment`/`ApplyAdjustment` mutating the shared cache directly.

### 9. [MEDIUM] Standard activation journals store credit_request_id under reference_type 'obligation'

- **File**: `internal/credit/store.go` (lines `242, 708`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: `ledger.activationTransaction` (`internal/ledger/fee_terms.go:88-96`) always tags activation journals with `ReferenceType: "obligation"` and `ReferenceID: id`. `Store.ActivateTradeLineDrawdown` (`internal/credit/store.go:242`) passes `obligation.ID`, whereas `Store.recordReceiptLocked` (`internal/credit/store.go:708`) passes `r.ID` (the `credit_request.ID`) and idempotency key `r.ID + ":activation"`.
- **Impact**: Every standard credit activation journal stored in `ledger.transactions` falsely asserts `reference_type = 'obligation'` while containing a `credit_request_id` in `reference_id`, breaking `GetByReference(obligation.ID)`, audit tracing, and any reconciliation query joining `ledger.transactions.reference_id` to `app.obligations.id`.
- **Recommendation**: Pass `prospective.ID` (`obligation.ID`) to `ledger.ActivateWithFee` in `recordReceiptLocked` for new activations (while keeping a compatibility check or preserving historical idempotency keys during migration if replaying legacy activations). Add a reconciliation check or migration documenting historical rows that stored `credit_request_id`.

### 10. [MEDIUM] Grace period cutoff is not enforced on create/update outside timing_mode, and UpdateDraft skips live enhanced-review policy

- **File**: `internal/credit/store.go` (lines `301-342, 731-759`)
- **Category**: `Financial & Business-Rule Enforcement`
- **Evidence**: `validateCreateInput` (`internal/credit/store.go:731-759`) only checks `in.CollectionAt.IsZero()` and `in.GraceHours` in `[0, 720]`. `ValidateRepaymentSchedule` (`internal/credit/schedule_validation.go:11-53`) delegates to `schedules.Create`, which only verifies `collection` is not before `00:00` of `DueDate` — it never enforces `CollectionAt >= CollectionInstant(DueDate, GraceHours)`. In `internal/web/credit_handlers.go:138`, that check runs only when `in.TimingMode != ""` and is completely absent on `updateDraftCreditRequest`. Additionally, `PostgresStore.UpdateDraft` (`internal/credit/postgres.go:343-351`) never calls `businesspolicy.ReadTx` to recompute `RequiresEnhancedReview` (unlike `Create` at lines 201-214), using only the static startup `s.enhancedReviewThreshold`.
- **Impact**: API callers omitting `timing_mode` on create or amending a draft can persist a `CollectionAt` earlier than the agreed `DueDate` cutoff plus `GraceHours` (even midnight on the due date with `GraceHours: 72`), shortening the promised grace period. Amending a draft's principal upward after an operator lowers `enhanced_review_kobo` in live business policy also fails to set `RequiresEnhancedReview = true`.
- **Recommendation**: Enforce `!CollectionAt.Before(earliest)` inside `validateCreateInput` and `ValidateRepaymentSchedule` (using `CollectionInstant(DueDate, GraceHours)`), and reject drafts amended to violate it. In `PostgresStore.UpdateDraft`, read `businesspolicy.ReadTx` (or recompute `RequiresEnhancedReview` inside the write transaction) so live policy changes apply consistently to draft amendments.

### 11. [MEDIUM] AuthorizeMandate calls external provider before version lock and skips expiry/ceiling checks on existing mandates

- **File**: `internal/credit/store.go` (lines `482-506`)
- **Category**: `Reliability & External Side Effects`
- **Evidence**: `PostgresStore.AuthorizeMandate` (`internal/credit/postgres.go:376-383`) calls `mutateAs`, which executes `local.AuthorizeMandate` -> `s.mandates.CreateAuthorizationSession(ctx, ...)` (`internal/credit/store.go:492`) **before** `persistViewAs` checks the optimistic version lock (`version = version - 1`). In addition, lines 482-487 return an existing `Pending`/`Active` mandate without checking whether `existing.EndsAt` has expired or whether the requested `ceiling` exceeds `existing.AmountCeiling`.
- **Impact**: Concurrent edits (or two browser tabs clicking authorize) create orphaned mandate authorization sessions at the external bank provider when `persistViewAs` fails with a version conflict. Once a mandate expires while still marked `Active` (or has too low a ceiling), `AuthorizeMandate` keeps returning the unusable mandate instead of starting renewal.
- **Recommendation**: Check `existing.EndsAt` (and requested ceiling) before short-circuiting on an existing mandate. Persist a pending authorization-intent row (or claim a deterministic idempotency key per request/version) before calling `CreateAuthorizationSession`, and reconcile the intent after the provider call so retries reuse the provider session rather than orphaning it on optimistic-lock conflicts.

### 12. [MEDIUM] ledger.Reconcile uses unbounded array_agg and scans numeric sums into int64

- **File**: `internal/ledger/reconcile.go` (lines `15-17, 36-47`)
- **Category**: `Reliability & Scale`
- **Evidence**: `ledger.reconcileQuery` (`internal/ledger/reconcile.go:36-47`) aggregates all unbalanced transaction IDs with `array_agg(id::text ORDER BY id)` with no limit/pagination, and scans PostgreSQL `numeric` `sum(debit)` / `sum(credit)` results into Go `int64` fields (`ReconciliationReport.DebitKobo`, `CreditKobo`).
- **Impact**: If ledger corruption or a bug produces many unbalanced transactions, `array_agg` can cause excessive memory usage or query failure precisely during incident response. Additionally, cumulative journal volume exceeding `math.MaxInt64` kobo (~₦92.2 trillion) will fail scanning into `int64` rather than reporting exact totals.
- **Recommendation**: Cap `UnbalancedIDs` returned (e.g., first 100 IDs plus a separate `UnbalancedCount int64`), and either scan totals as `pgtype.Numeric`/decimal strings or explicitly guard against `int64` overflow in SQL.

### 13. [MEDIUM] Supplier payment writes skip LockOrganizationAuthority inside DB transactions; ReadForSupplier allows empty tenant context

- **File**: `internal/payments/postgres.go` (lines `109, 341`)
- **Category**: `Security & Tenant Defense-in-Depth`
- **Evidence**: Unlike `credit.PostgresStore` (which calls `access.LockOrganizationAuthority` inside `persistViewAs`), `payments.PostgresStore.RecordTx` (`internal/payments/postgres.go:109`) and `ReverseContext` (`internal/payments/postgres.go:341`) do not hold `FOR SHARE` on the supplier's `app.memberships`/`app.users`/`app.organizations` rows. `db/migrations/171_lock_purchasing_authority.sql:9` only locks buyer purchasing authority when `actor == buyer.owner_user_id`. Similarly, `credit.PostgresStore.ReadForSupplier` (`internal/credit/reads.go:32-44`) only checks `identity.OrganizationID != id` when `identity.OrganizationID != ""`, and `GetForSupplier` (`internal/credit/postgres.go:568-574`) passes empty `userID = ""`, relying strictly on HTTP middleware for user-level org authorization.
- **Impact**: A concurrent supplier owner suspension or organization suspension occurring between HTTP auth middleware and the payment/reversal transaction commit will not block the financial write. `ReadForSupplier` with a blank tenant context also bypasses Go-layer org matching.
- **Recommendation**: For human-originated supplier payment recording and reversal, lock the actor's organization authority inside the transaction with `access.LockOrganizationAuthority` (skipping only for verified `CollectionRecorder` worker calls). In `credit.PostgresStore.ReadForSupplier` and `GetForSupplierContext`, require non-empty tenant identity when called from user-facing paths.

### 14. [MEDIUM] Duplicate manual transfer-reference check is scoped only per obligation, not per supplier

- **File**: `internal/payments/postgres.go` (lines `141-149`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In `internal/payments/postgres.go:141-149`, duplicate transfer-reference detection queries `WHERE obligation_id=$1::uuid AND state='recognized' AND upper(regexp_replace(COALESCE(provider_reference,''),'[^A-Za-z0-9]','','g'))=$2` (and `internal/payments/store.go:188-194` matches only `other.ObligationID == input.ObligationID`). `db/migrations/220_access_and_privacy_boundaries.sql:55` intentionally scoped the unique index to exclude manual sources across suppliers.
- **Impact**: One bank transfer reference (e.g., `TRF-123456`) can be mistakenly entered against two different obligations belonging to the same supplier (especially when a buyer has multiple open invoices), crediting both debts with the same payment without triggering `ErrReferenceUsed` or requiring `ConfirmDuplicateReference`.
- **Recommendation**: Extend the manual duplicate-reference check (when `!input.ConfirmDuplicateReference`) to check `supplier_organization_id = $1::uuid AND state = 'recognized'`, allowing intentional multi-invoice splits only when explicitly confirmed with `ConfirmDuplicateReference = true` (and keeping cross-supplier independence intact).

### 15. [MEDIUM] ReverseContext overwrites paid/invoiced collection fees to refunded without refund evidence

- **File**: `internal/payments/postgres.go` (lines `358, 434-444`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In `internal/payments/postgres.go:434-444`, reversing a payment with `CollectionFeeKobo > 0` runs `UPDATE app.fees SET state='refunded' WHERE payment_id=$1::uuid AND fee_type='collection' RETURNING amount_kobo-waived_kobo` without checking `state = 'accrued'`, `collected_kobo`, or `app.fee_invoice_lines`, and posts `DR PLATFORM_COLLECTION_REVENUE / CR SUPPLIER_FEE_RECEIVABLE` for `remainingFee`. Meanwhile `internal/billing/invoices.go:355` sets invoiced fees to `state = 'paid'`. Separately, line 358 checks `a.settlement_state='reversed'` case-sensitively whereas `db/migrations/219_payment_evidence_and_commitments.sql:79` uses `lower(COALESCE(a.settlement_state,''))='reversed'`.
- **Impact**: Reversing a collected payment whose collection fee was already invoiced and paid silently overwrites the `'paid'` fee row to `'refunded'` without creating a refund/credit-note record, potentially driving `SUPPLIER_FEE_RECEIVABLE` negative with no operator reconciliation trail. A provider writing `'REVERSED'` in uppercase would also block legitimate reversal.
- **Recommendation**: Guard the `app.fees` update with `state = 'accrued'` and handle already-invoiced or `'paid'` collection fees explicitly via a credit-balance/refund ledger workflow (or fail closed with an explicit operator-review error requiring a refund receipt). Align `ReverseContext` line 358 to `lower(COALESCE(a.settlement_state,''))='reversed'`.

### 16. [MEDIUM] payments.postLedgerTx bypasses ledger.PostgresStore and omits ledger.* outbox events

- **File**: `internal/payments/postgres.go` (lines `581-603`)
- **Category**: `Architecture & Event Consistency`
- **Evidence**: `payments.postLedgerTx` (`internal/payments/postgres.go:581-603`) inserts directly into `ledger.transactions` and `ledger.postings` via raw SQL instead of delegating to `ledger.PostgresStore`. Consequently, `ledger.PostgresStore.appendOutbox` (`internal/ledger/postgres.go:190-206`) is never invoked for `payment_recognized`, `payment_reversed`, `collection_fee_accrued`, or `collection_fee_reversed`.
- **Impact**: Downstream consumers or analytics/audit subscribers listening for `ledger.*` outbox events never see payment or collection-fee journal postings, creating an inconsistent event contract between ledger-posted entries (activations, adjustments, fee receipts, split fees, DSA, consumer events) and payment postings.
- **Recommendation**: Route payment and collection-fee journal postings through transactional methods on `ledger.PostgresStore` (e.g., `PostPaymentTx`, `PostPaymentReversalTx`, `PostCollectionFeeTx`, `PostCollectionFeeReversalTx`) so validation, intent replay checking, and `ledger.*` outbox emission live in one authoritative place.

### 17. [MEDIUM] In-memory payments.Store.Reverse calls unmarkCollected even when Record never called markCollected

- **File**: `internal/payments/store.go` (lines `249-255, 387, 405-410`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In `internal/payments/store.go:249-255`, `Record` calls `s.markCollected` only when `payment.SourceType == SourceCollected && !paidAt.Before(snapshot.CollectionAt) && s.markCollected != nil`. However, `Reverse` (lines 387, 405-410) checks only `p.SourceType == SourceCollected` and calls `s.unmarkCollected` unconditionally without checking whether `markCollected` ran for that payment.
- **Impact**: In the in-memory store (used in development and tests), reversing a collected payment whose `PaidAt` was earlier than `CollectionAt` calls `ReverseCollected` even though `MarkCollected` was never called, failing mid-reversal after posting the reversal journal and permanently blocking the obligation with `ErrReconciliationRequired`.
- **Recommendation**: Persist a boolean flag on the in-memory payment (or check whether `markCollected` actually executed — e.g., record `collectedMarked` alongside the payment) and call `unmarkCollected` in `Reverse` only when `markCollected` was called for that payment.

### 18. [LOW] Legacy agreement hash mismatch fails silently on unmarshal and PrintableAgreement omits signed schedule/policy terms

- **File**: `internal/credit/agreement_bytes.go` (lines `31-49`)
- **Category**: `Evidence Verification & Completeness`
- **Evidence**: In `internal/credit/agreement_bytes.go:31-49`, when `CanonicalBytes` is empty and neither `a.CanonicalJSON` nor the re-marshaled `agreementCanonical` matches `a.DocumentHash`, `UnmarshalJSON` returns `nil` silently. In `internal/credit/store.go:830-842`, `PrintableAgreement` verifies the hash and formats principal/due date/grace/collection/goods/fees, but omits `ScheduleType`, `ScheduleCount`, `ScheduleCadence`, `MonthEndPolicy`, `CustomScheduleItems`, `CollectionPolicy`, `InvoiceReference`, and `InvoiceDocumentHash`.
- **Impact**: Damaged or tampered legacy snapshots lacking `CanonicalBytes` unmarshal without error (deferring failure until printing or rendering), and the plain-text printable agreement omits signed instalment and collection-policy terms.
- **Recommendation**: Return an explicit verification error (or set an unverified flag checked before acceptance/activation) if a legacy agreement snapshot fails hash recovery, and include schedule terms, collection policy, and invoice reference/hash in `PrintableAgreement` so rendered terms match the signed payload.

### 19. [LOW] PostgresStore.ListForSupplier and ListForBuyer panic on database errors

- **File**: `internal/credit/postgres.go` (lines `611-624`)
- **Category**: `Reliability & Availability`
- **Evidence**: `PostgresStore.ListForSupplier` and `PostgresStore.ListForBuyer` (`internal/credit/postgres.go:611-624`) call `ReadForSupplier`/`ReadForBuyer` with `context.Background()` and `panic(err)` on any error.
- **Impact**: Any caller hitting the `Service` interface's `ListForSupplier`/`ListForBuyer` methods (such as reports or fallback paths in `internal/web/financial_reads.go:40,48`) during a transient DB failure or RLS error crashes the goroutine/request instead of surfacing a retryable error.
- **Recommendation**: Replace `panic` calls by migrating callers to `ReadForSupplier(ctx, id)` / `ReadForBuyer(ctx, id)` (and adding context/error returns to the `Service` interface in a clean refactor), and propagate the caller's `ctx` instead of `context.Background()`.

### 20. [LOW] AutoActivateMatured reads platform_settings directly instead of system_acceptance_settings() and leaves dead evidence helper

- **File**: `internal/credit/postgres_persistence.go` (lines `183-195`)
- **Category**: `Least Privilege & Code Hygiene`
- **Evidence**: `PostgresStore.AutoActivateMatured` (`internal/credit/postgres_persistence.go:183-195`) ignores its `asOf` parameter (intentionally using DB time, though undocumented in the interface) and queries `app.platform_settings` directly for `features.system_acceptance` instead of reading `enabled` from `app.system_acceptance_settings()` (introduced in `db/migrations/116_system_acceptance_settings_access.sql` specifically so workers do not need settings-table access). Meanwhile `assertDeemedAcceptanceEvidence` (`internal/credit/postgres.go:93-140`) is never called by `PostgresStore.AutoActivateMatured` (which overrides `Store.AutoActivateMatured`).
- **Impact**: Workers continue reading `app.platform_settings` directly, blocking revocation of direct table access from `kredit_worker`, and maintainers face dead/divergent deemed-acceptance logic (`assertDeemedAcceptanceEvidence` uses a slightly looser prior-response check than `app.deemed_acceptance_evidence`).
- **Recommendation**: Read both `enabled` and `hours` from `app.system_acceptance_settings()`, then revoke `SELECT` on `app.platform_settings` from `kredit_worker` in a follow-up migration. Remove or consolidate the unused `assertDeemedAcceptanceEvidence` method and document that `PostgresStore.AutoActivateMatured` always evaluates against database `now()`.

### 21. [LOW] Swallowed marshal errors, bypassed s.newID(), unreserved human issue_reason, and partial invoice overwrite in credit.Store

- **File**: `internal/credit/store.go` (lines `343-347, 386-388, 551, 585, 669-691`)
- **Category**: `Error Handling & Determinism`
- **Evidence**: `credit.Store.sendWithLegalVersions` (`internal/credit/store.go:386`) ignores the `json.Marshal(canonical)` error (`data, _ :=`), and `feeTermsJSON` (`internal/credit/postgres_persistence.go:176`) ignores `json.Marshal(f)` (`b, _ :=`). Additionally, `sendWithLegalVersions` (line 388), `Accept` (line 551), `Release` (line 585), and `recordReceiptLocked` (lines 676, 691) call `newIdentifier()` directly instead of `s.newID()`. `credit.Store.recordReceiptLocked` (lines 669-676) does not reject an explicit caller passing `issueReason == deemedAcceptanceReason`, which causes `hasRespondedToAReleaseLocked` (line 164) and `assertDeemedAcceptanceEvidence` (`internal/credit/postgres.go:127`) to treat that human receipt as non-response. `credit.Store.UpdateDraft` (lines 343-347) clears `InvoiceReference` and `InvoiceDocumentHash` when only `InvoiceDocumentID` is provided with `ReplaceInvoice == false`.
- **Impact**: Marshaling errors would silently hash empty bytes; bypassing `s.newID()` breaks deterministic ID injection in tests; a caller supplying the reserved `deemedAcceptanceReason` string could skew prior-response tracking; and partial invoice updates in `Store.UpdateDraft` can accidentally wipe invoice metadata.
- **Recommendation**: Handle `json.Marshal` errors explicitly in `sendWithLegalVersions` and `feeTermsJSON`; use `s.newID()` consistently across `credit.Store`; reject `issueReason == deemedAcceptanceReason` on human receipt calls; and only overwrite individual invoice fields in `UpdateDraft` when `ReplaceInvoice` is true or each field is explicitly supplied.

### 22. [LOW] FeeTerms.Base ignores negative MinFeeKobo and applies floor even when BaseBPS is zero

- **File**: `internal/ledger/fee_terms.go` (lines `41-56`)
- **Category**: `Financial & Fee Metadata`
- **Evidence**: `FeeTerms.Base` (`internal/ledger/fee_terms.go:41-56`) does not call `Validate()`, so a negative `MinFeeKobo` is silently ignored rather than rejected; it also applies `MinFeeKobo` even when `BaseBPS == 0`. When `BaseFeeKobo > 0`, `syncNormalizedCreditWithEvidence` (`internal/credit/postgres_persistence.go:132-136`) inserts `rate_basis_points = baseRate` into `app.fees` with no floor indicator, and `db/migrations/062_policy_enforcement_and_fee_terms.sql:19` does not validate `min_fee_kobo`.
- **Impact**: If `MinFeeKobo` is ever enabled or corrupted in persisted JSONB, negative values pass silently, zero-bps waivers still charge `MinFeeKobo`, and `app.fees.rate_basis_points` will not reconcile directly against `amount_kobo / basis_amount_kobo`.
- **Recommendation**: Check `f != nil && f.MinFeeKobo < 0` in `FeeTerms.Base` and clarify/enforce whether `MinFeeKobo` applies when `BaseBPS == 0`. Validate `min_fee_kobo` in `app.guard_offer_policy()` and record the applied floor or fee policy snapshot in `app.fees` if minimum fees are rolled out.

### 23. [LOW] Ledger validation omits ReferenceType/whitespace checks and VerifyChain depends on random UUID posting order

- **File**: `internal/ledger/store.go` (lines `259-279, 299-316`)
- **Category**: `Ledger Integrity & Determinism`
- **Evidence**: `ledger.validateTransaction` (`internal/ledger/store.go:259-279`) does not require `transaction.ReferenceType != ""`. `PostFeeReceiptTx`, `PostFeeRefundTx`, `PostSellerSettlementTx`, `PostSplitFeeTx`, `PostFeeProviderDebitTx`, `PostFeeBankTx`, and `PostFeeDebitReversalTx` (`internal/ledger/postgres.go:330-378`) do not reject leading/trailing whitespace in `id` (unlike `PostConsumerEventTx` and `PostDSATx`). `VerifyChain` (`internal/ledger/store.go:299-316`) hashes postings in slice order, while `loadTransaction` (`internal/ledger/postgres.go:213`) sorts by `postings.id` (random `gen_random_uuid()` in migration 004).
- **Impact**: Whitespace-padded reference IDs can bypass caller expectations or produce distinct idempotency keys for the same logical record, empty `reference_type` can enter the journal, and `VerifyChain` returns different digests for an in-memory transaction versus the same transaction reloaded from PostgreSQL.
- **Recommendation**: Require non-empty trimmed `ReferenceType` and trimmed `ReferenceID` in `validateTransaction` (and reject whitespace-padded IDs in the tx posting helpers), and sort postings canonically inside `VerifyChain` (e.g., by `(Account, Debit, Credit)`) before hashing so digests are invariant to DB UUID ordering.

### 24. [LOW] RebuildContext does not cross-check app.payments against ledger payment postings

- **File**: `internal/payments/postgres.go` (lines `507-522`)
- **Category**: `Reconciliation Completeness`
- **Evidence**: `payments.PostgresStore.RebuildContext` (`internal/payments/postgres.go:507-522`) calculates `paid` from `app.payments WHERE state='recognized'` and `forgiven` from `ledger.postings` (`write_off`, `dispute_adjustment`, `credit_note`), then sets `expected := principal - paid - forgiven`. It does not cross-check that `paid` agrees with `payment_recognized`/`payment_reversed` postings on `TRADE_RECEIVABLE_CONTROL` in `ledger.postings`. In addition, `internal/credit/reads.go:51` uses `LEFT JOIN app.credit_aggregate_snapshots` with `jsonb_set(s.aggregate, ...)` so a missing snapshot row yields SQL NULL and fails with an opaque JSON unmarshal error.
- **Impact**: If a recognized payment row and its `ledger.postings` entry ever diverge (e.g., via manual repair or a bug bypassing `RecordTx`), `RebuildContext` silently trusts `app.payments` without flagging the journal discrepancy. Missing snapshot rows in `ReadForSupplier`/`ReadForBuyer` also surface confusing JSON decode errors rather than a clear domain error.
- **Recommendation**: In `RebuildContext`, compare `paid` from `app.payments` against the net `payment_recognized`/`payment_reversed` movement on `TRADE_RECEIVABLE_CONTROL` (and fail closed if they diverge), so balance rebuilds reconcile subledger and general ledger together. In `internal/credit/reads.go:51`, switch to `INNER JOIN` or explicitly handle `encoded == nil` with a clear reconciliation error.

### 25. [LOW] PublicReceiptContext lacks nil receiver/pool checks

- **File**: `internal/payments/receipt.go` (lines `23-28`)
- **Category**: `Reliability & Panic Safety`
- **Evidence**: `PostgresStore.PublicReceiptContext` (`internal/payments/receipt.go:23-28`) calls `s.pool.QueryRow(...)` without checking `s == nil || s.pool == nil`, unlike every other method on `payments.PostgresStore`.
- **Impact**: Calling `PublicReceiptContext` on a misconfigured store with a nil receiver or nil pool panics the HTTP handler goroutine instead of returning an error.
- **Recommendation**: Guard `if s == nil || s.pool == nil || id == "" { return Receipt{}, errors.New("payment database or receipt id unavailable") }` before querying.

## World-Class Recommendations

- Unify all journal writes behind `ledger.PostgresStore` transactional methods (`PostPaymentTx`, `PostPaymentReversalTx`, `PostCollectionFeeTx`, `PostCollectionFeeReversalTx`, `PostActivationWithFeeTx`), eliminating `payments.postLedgerTx` so every financial event enforces identical validation, whitespace/intent rules, and `ledger.*` outbox emission.
- Remove the process-local mutable aggregate cache from `credit.PostgresStore` (or demote it strictly to an immutable read-through cache never consulted for routing, permissions, or writes), passing explicit tenant identity into every command and eliminating `mutateAs` cache-eviction 404s, stale `PaymentSnapshot` reads, and `ListFor*` panics.
- Scope manual payment idempotency keys per `supplier_organization_id` and enforce database-level provenance triggers for `buyer_payment_claim` and `adjustment` sources matching `guard_collected_payment_provenance`, making cross-tenant DoS, key-existence probing, and source spoofing structurally impossible.
- Add tenant-aware RLS (or explicit `supplier_organization_id` columns + SECURITY DEFINER read views) to `ledger.transactions` and `ledger.postings`, and upgrade `ledger.Reconcile` to cap returned exception IDs, avoid `int64` overflow on `numeric` sums, and continuously assert 3-way agreement across `app.obligations`, `app.payments`, `app.schedule_items`, and `ledger.postings`.
- Codify and test a single repository-wide lock acquisition order (`app.obligations` -> `app.credit_requests` -> `app.credit_aggregate_snapshots` -> `app.schedule_items` -> `app.payments`) enforced by helper functions and concurrency integration tests covering receipt confirmation, payment recognition/reversal, mandate changes, and credit notes.
- Introduce a transactional outbox/intent pattern around external mandate authorization sessions (`AuthorizeMandate`) so provider session creation is durable and idempotent across concurrent requests and version conflicts, preventing orphaned provider sessions.

## Files Assigned

- `internal/credit/agreement_bytes.go`
- `internal/credit/agreement_bytes_test.go`
- `internal/credit/calendar.go`
- `internal/credit/calendar_test.go`
- `internal/credit/errors.go`
- `internal/credit/model.go`
- `internal/credit/postgres.go`
- `internal/credit/postgres_persistence.go`
- `internal/credit/postgres_projection.go`
- `internal/credit/postgres_test.go`
- `internal/credit/purchasing_authority_test.go`
- `internal/credit/reads.go`
- `internal/credit/schedule_validation.go`
- `internal/credit/schedule_validation_test.go`
- `internal/credit/store.go`
- `internal/credit/store_test.go`
- `internal/credit/system_acceptance_postgres_test.go`
- `internal/credit/views.go`
- `internal/ledger/audit_regression_test.go`
- `internal/ledger/consumer.go`
- `internal/ledger/consumer_projection_test.go`
- `internal/ledger/fee_terms.go`
- `internal/ledger/fee_terms_test.go`
- `internal/ledger/postgres.go`
- `internal/ledger/reconcile.go`
- `internal/ledger/reconcile_test.go`
- `internal/ledger/referrals.go`
- `internal/ledger/referrals_validation_test.go`
- `internal/ledger/store.go`
- `internal/ledger/store_test.go`
- `internal/payments/audit_journal_replay_test.go`
- `internal/payments/journal_replay.go`
- `internal/payments/ledger_posting_test.go`
- `internal/payments/memory_recovery.go`
- `internal/payments/postgres.go`
- `internal/payments/postgres_test.go`
- `internal/payments/receipt.go`
- `internal/payments/receipt_postgres_test.go`
- `internal/payments/store.go`
- `internal/payments/store_test.go`
