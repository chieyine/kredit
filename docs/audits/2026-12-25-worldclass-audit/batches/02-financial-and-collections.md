# Batch 02 — Financial Correctness, Ledger, Collections & Providers

- **Scope**: Double-entry ledger invariants, kobo rounding/overflow, collections engine, payment providers (Mono/Paystack/Flutterwave/Monnify), mandates, settlements, credit notes, disputes, and fee policies.
- **Total findings**: 55 (`critical`: 0, `high`: 17, `medium`: 23, `low`: 15)

## Findings

### 1. [HIGH] ReviewDebit('not_received') marks pending debits failed on any provider error, risking double debit

- [x] **Status**: fixed (`internal/billing/bank.go` now requires `errors.Is(answer, ErrDebitNotFound)` before closing a pending debit as failed)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/billing/bank.go` (lines `167-199`)
- **Category**: `Financial Correctness`
- **Evidence**: In internal/billing/bank.go:185-198, ReviewDebit with action=="not_received" calls p.ReadFeeDebit and only rejects closure when answer == nil. Any non-nil error (provider timeout, 502/503, HTML 404, malformed JSON, or network error) lets the handler update app.fee_debits SET state='failed' and emit FeeDebitfailed, recording provider_confirmed_absence as false only in audit metadata (line 192).
- **Impact**: During a transient provider outage or proxy failure after 24 hours, a pending debit that the provider actually settled can be closed as failed. The invoice then becomes payable by bank transfer, exposing the seller to double debit (bank transfer plus settled authorized debit) and ledger/commission drift.
- **Recommendation**: When errors.Is(answer, ErrDebitNotFound) is false, require explicit dual-control / break-glass confirmation (or separate override action with a mandatory written-confirmation document ID and secondary reviewer) rather than allowing single-step closure on arbitrary network/5xx errors.

### 2. [HIGH] RetryNotSubmitted attempt allows a new idempotency key to reset AttemptNumber and bypass maxRetries

- [x] **Status**: fixed (`internal/collections/engine.go` carries forward `latest.AttemptNumber` when superseding a `RetryNotSubmitted` attempt with a new key)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/engine.go` (lines `408-426`)
- **Category**: `Financial & Ledger Correctness / Retry Budget`
- **Evidence**: Attempt.SeriesEnded (outcome.go:120-125) returns false when RetryClassification==RetryNotSubmitted. In Engine.Start (engine.go:411-426), if attempt a1 failed with a retryable bank decline (AttemptNumber=1) and retry a2 (key 'retry:'+a1.ID, AttemptNumber=2) fails with ErrNotSubmitted (NextRetryAt=t+30m), a caller invoking Start after NextRetryAt with a new key 'fresh-key' evaluates ended=false and retrying=false, passing the guard at line 414, and line 421 resets number := 1 instead of carrying forward a2.AttemptNumber=2.
- **Impact**: Whenever an ErrNotSubmitted occurs after real bank declines, callers using a new idempotency key reset AttemptNumber back to 1 and bypass maxRetries, defeating the invariant checked by TestRetryBudgetAndDelayCannotBeBypassedWithNewKeys.
- **Recommendation**: Require retrying := idempotencyKey == 'retry:'+latest.ID when latest.RetryClassification==RetryNotSubmitted (just like normal retryable failures), or carry forward latest.AttemptNumber when superseding a RetryNotSubmitted attempt so only SeriesEnded, a new mandate, or newly due debt resets AttemptNumber to 1.

### 3. [HIGH] Out-of-order ProcessWebhook events erase reversed/settled state and bypass terminal conflict checks

- [x] **Status**: fixed (`internal/collections/engine.go` preserves terminal `SettlementState`/`SettlementReference`, records `e.events[event.EventID]`, checks terminal conflicts before settlement updates, and saves `ProviderCollectionID` on failure)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/engine.go` (lines `532-591, 638-639, 656-666`)
- **Category**: `Financial & Ledger Correctness / Webhook Ordering`
- **Evidence**: (1) engine.go:532-549: when attempt.SettlementState is ProviderReversed (or ProviderSettled) while attempt.State is still unresolved (PENDING/SUBMITTED/UNKNOWN), a later event with State==ProviderSucceeded or ProviderPartial blanks event.SettlementState and event.SettlementReference (:533-534, :542-543) and falls through to lines 638-639, unconditionally assigning attempt.SettlementState = event.SettlementState and attempt.SettlementReference = event.SettlementReference—erasing 'reversed'/'settled' and the reference to ''. (2) engine.go:560-567 handles ProviderSettled/ProviderSettlementPending/ProviderReversed BEFORE the AttemptCancelled (:568-577) and AttemptSucceeded/AttemptPartial/AttemptFailed (:578-591) conflict checks and without checking event.SucceededAmountKobo: a settled event with SucceededAmountKobo>0 on a cancelled/failed attempt or mismatched amount on a succeeded attempt silently succeeds. (3) engine.go:562 and :585 unconditionally overwrite attempt.SettlementReference even when event.SettlementReference is ''. (4) engine.go:536 and :545 return early without marking e.events[event.EventID]=true. (5) ProviderFailed (:656-666) never persists a non-empty event.ProviderCollectionID.
- **Impact**: Erasing settlement_state='reversed' removes the provider_reversal discrepancy (db/migrations/219_payment_evidence_and_commitments.sql:79), causes payments.Reverse to fail with ErrCollectionNotReversed, and re-enables automatic collection (internal/web/collection_jobs.go:359) for a debt whose payment the bank returned. Bypassing conflict checks silently masks post-cancellation or mismatched-amount settlements, and losing ProviderCollectionID on failed lookups hurts audit/dispute correlation.
- **Recommendation**: Never downgrade or blank existing SettlementState/SettlementReference (treat reversed as terminal, never regress settled to settlement_pending or '', and only overwrite SettlementReference when non-empty). Evaluate AttemptCancelled, AttemptFailed, and SucceededAmountKobo conflict checks before applying settlement-only state transitions, record e.events[event.EventID]=true on ignored out-of-order settlement events, and persist non-empty event.ProviderCollectionID in the ProviderFailed branch.

### 4. [HIGH] Consumer claim and payment validate against unreduced Total-Paid instead of Outstanding

- [x] **Status**: fixed (`internal/consumer/actions.go` requires `active` state for claims and caps both claims and payments at `s.Outstanding`)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/consumer/actions.go` (lines `78-102`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In internal/consumer/actions.go, `case "claim"` (lines 78-89) does not reject `s.State == "cancelled"` or `s.State == "completed"` and validates `ev.Amount > s.Terms.Total - s.Paid` (line 82). `case "payment"` (lines 90-93) likewise checks `ev.Amount > s.Terms.Total - s.Paid` (line 91) instead of `s.Outstanding`. Both ignore `s.Reduction` (which reduces the effective sale price in `calculateBalances` at internal/consumer/model.go:200).
- **Impact**: Buyers can submit payment claims on cancelled or completed sales, and after a price reduction (e.g., Total=100k, Paid=50k, Reduction=60k -> Outstanding=0, RefundDue=10k), a retailer can still record an additional 50k payment, inflating `RefundDue` to 60k rather than capping receipts against the remaining price owed.
- **Recommendation**: Reject `claim` unless `s.State == "active"`, and cap both `claim` and active-sale `payment` amounts at `s.Outstanding` (preserving an explicit late-transfer path only if intentionally desired on cancelled sales with dedicated labeling).

### 5. [HIGH] Corrections ReadForBuyer overwrites app.current_user_id with caller-supplied userID

- [x] **Status**: fixed (`internal/corrections/history.go` verifies `db.TenantFromContext(ctx).UserID == userID` and clears `app.current_organization_id`)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/corrections/history.go` (lines `37-50`)
- **Category**: `tenant_isolation`
- **Evidence**: In internal/corrections/history.go:37-48, ReadForBuyer calls `s.pool.Begin(ctx)` and immediately executes `SELECT set_config('app.current_user_id', $1, true)` with the caller-supplied `userID` without checking `db.TenantFromContext(ctx)` and without clearing `app.current_organization_id` from `ctx`.
- **Impact**: Any direct caller of ReadForBuyer(ctx, victimUserID) switches PostgreSQL's `app.current_user_id` to `victimUserID` and reads that user's correction requests and decisions (and retains `ctx`'s organization scope for `correction_org_access`). The integration test at internal/corrections/postgres_test.go:86 relies on this bypass (reading `reviewerID`'s requests through a store scoped to `requesterID`).
- **Recommendation**: Verify `identity, ok := db.TenantFromContext(ctx)` matches `userID` (and clear or reject mismatched organization context) instead of calling `set_config` with the parameter. Update postgres_test.go to switch context via `ForContext(db.WithTenantContext(...))`.

### 6. [HIGH] SetMandate and AuthorizeMandate omit state, ceiling, validity-window, and returned-mandate checks

- [x] **Status**: partially fixed (`internal/credit/store.go` rejects mandate replacement on closed requests and requires valid ceiling/window in `SetMandate`; `AuthorizeMandate` returned-mandate check remaining)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/store.go` (lines `492-525`)
- **Category**: `Financial & State-Machine Integrity`
- **Evidence**: `credit.Store.SetMandate` (internal/credit/store.go:508-525) performs no check on `r.State`, `mandate.AmountCeiling`, `mandate.StartsAt`, or `mandate.EndsAt`. It overwrites `r.MandateID` even when `r.State` is `CANCELLED`, `DECLINED`, `READY_TO_RELEASE`, or `ACTIVE`, and transitions `BuyerAccepted` to `ReadyToRelease` whenever `mandate.Status == mandates.Active` regardless of ceiling or expiry (unlike `Accept` at lines 545,558 and `Release` at line 570). Moreover, `db/migrations/219_payment_evidence_and_commitments.sql:117` skips `guard_mandate_commitment` capacity enforcement when `NEW.state='ACTIVE'`. Separately, `AuthorizeMandate` (internal/credit/store.go:492-505) promotes `r.State` to `ReadyToRelease` without verifying that the provider-returned mandate's `AmountCeiling`, ownership fields, and validity window satisfy the request.
- **Impact**: A buyer or mandate-sync flow can attach an under-ceiling or expired mandate and prematurely mark an accepted request `READY_TO_RELEASE`, swap `r.MandateID` on terminal (`CANCELLED`/`DECLINED`) requests, or replace a mandate on an `ACTIVE` obligation without capacity validation.
- **Recommendation**: In `SetMandate`, distinguish status refreshes of the currently attached mandate (`mandate.ID == r.MandateID`) from mandate replacement: reject replacement on terminal states (`CANCELLED`, `DECLINED`) and gate replacement on `ACTIVE`/released obligations explicitly; only transition `BuyerAccepted -> ReadyToRelease` when `AmountCeiling >= int64(r.PrincipalKobo)` and `StartsAt`/`EndsAt` cover `s.now()`. In `AuthorizeMandate`, validate the returned mandate's ownership, ceiling, and validity window before saving or transitioning state.

### 7. [HIGH] Dispute adjustment silently skips ledger posting on idempotency-key conflict

- [x] **Status**: fixed (`internal/disputes/postgres.go` rejects `amount <= 0` and verifies existing ledger transaction metadata and debit/credit sums on `pgx.ErrNoRows`)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/disputes/postgres.go` (lines `183-236`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/disputes/postgres.go:212-218, postDisputeLedgerTx executes `INSERT INTO ledger.transactions(...) VALUES('dispute_adjustment','dispute',$1,$2,now()) ON CONFLICT(idempotency_key) DO NOTHING RETURNING id::text` and returns `nil` when `errors.Is(err, pgx.ErrNoRows)` without checking the existing transaction's amount, reference_id, or event_type. Callers in applyDisputeAdjustmentTx (lines 183-192) then unconditionally execute db.ReduceSchedulePrincipalTx and db.UpdateObligationBalanceTx.
- **Impact**: If a ledger transaction already exists under the derived idempotency key (`dispute-adjustment:<disputeID>:<remainingKobo>`), the obligation balance and repayment schedule are still reduced while no matching ledger posting is created (or verified), producing a silent permanent ledger-vs-balance discrepancy.
- **Recommendation**: Key the adjustment journal on the unique decision.ID (not RemainingDisputedKobo), reject `amount <= 0` inside postDisputeLedgerTx, and on `pgx.ErrNoRows` load and verify the existing transaction's event_type, reference_id, and posted debit/credit amount (returning a conflict error if anything differs).

### 8. [HIGH] No RLS or tenant/reference_type scoping on ledger journal tables and GetByReference

- [x] **Status**: fixed (`db/migrations/227_journal_ownership.sql` records the owning business on each journal entry and adds row rules; `internal/ledger/postgres.go` reads by business and reference type)
- **Shard**: `07_internal_money_core`
- **File**: `internal/ledger/postgres.go` (lines `231-294`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: `infra/postgres/roles.sql:135` grants `SELECT, INSERT ON ALL TABLES IN SCHEMA ledger TO kredit_app, kredit_worker`, and no migration enables RLS on `ledger.transactions` or `ledger.postings`. `PostgresStore.GetByReference` (internal/ledger/postgres.go:231-294) accepts no `context.Context`, no tenant scope, and no `reference_type` filter; it executes `SELECT ... FROM ledger.transactions WHERE reference_id = $1` directly on `s.pool` and loads postings via `ANY($1::uuid[])`.
- **Impact**: Database-layer tenant isolation does not exist for the financial journal. Any future caller or bug passing an unvalidated or colliding `reference_id` can read cross-tenant ledger postings or merge entries belonging to different `reference_type` values sharing an identifier. Currently `internal/web/credit_payment_handlers.go:125` relies solely on pre-checking obligation ownership in Go.
- **Recommendation**: Add a tenant-scoped `GetByReferenceContext(ctx context.Context, referenceType, referenceID string)` method that validates `db.TenantFromContext(ctx)` and filters by `reference_type`, and migrate `ledger.transactions` / `ledger.postings` to include `supplier_organization_id` (or enforce RLS via SECURITY INVOKER joins / restricted SELECT grants plus SECURITY DEFINER scoped lookup functions) so `kredit_app` cannot freely read arbitrary tenant journals.

### 9. [HIGH] financialSnapshot overstates accrued_kobo by ignoring collected_kobo

- [x] **Status**: fixed (`internal/operations/approvals.go` subtracts `collected_kobo` when computing accrued uncollected fees)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/operations/approvals.go` (lines `79-91`)
- **Category**: `financial_correctness`
- **Evidence**: Line 79 computes accrued fees as COALESCE((SELECT sum(amount_kobo-waived_kobo) FROM app.fees WHERE obligation_id=$1::uuid AND state='accrued'),0) without subtracting collected_kobo, whereas internal/operations/postgres.go:270 computes amount_kobo-waived_kobo-collected_kobo and db/migrations/140_split_fee_allocation.sql:2 constrains collected_kobo+waived_kobo<=amount_kobo.
- **Impact**: For obligations with partially collected split-settlement fees, financialSnapshot records an inflated accrued_kobo balance, allowing fee_waiver proposals that exceed the actually uncollected fee amount to pass validateChange (line 90) and only fail at final approval inside waiveFeeLinesTx, creating unapprovable pending proposals and misleading immutable snapshots.
- **Recommendation**: Compute accrued available fees as COALESCE((SELECT sum(amount_kobo-waived_kobo-collected_kobo) FROM app.fees WHERE obligation_id=$1::uuid AND state='accrued' AND amount_kobo>waived_kobo+collected_kobo),0) and add a regression test with partially collected fees.

### 10. [HIGH] Waiving remainder of a partially collected fee leaves state stuck in 'accrued'

- [x] **Status**: fixed (`internal/operations/postgres.go` checks `collected_kobo+waived_kobo+$2>=amount_kobo`)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/operations/postgres.go` (lines `305-315`)
- **Category**: `financial_correctness`
- **Evidence**: Line 310 updates app.fees with: UPDATE app.fees SET waived_kobo=waived_kobo+$2,state=CASE WHEN waived_kobo+$2=amount_kobo THEN 'waived' ELSE state END WHERE id=$1::uuid — ignoring collected_kobo when checking whether the fee line is settled.
- **Impact**: When a fee line was partially collected (collected_kobo > 0) and the remaining uncollected balance is waived, waived_kobo+$2 is strictly less than amount_kobo, so state remains 'accrued' indefinitely instead of transitioning to a terminal state, distorting operational queries and billing state machines that filter on state='accrued'.
- **Recommendation**: Check waived_kobo+$2+collected_kobo=amount_kobo when transitioning state (for example, setting 'waived' when collected_kobo=0 and 'paid' or a dedicated 'settled' status when collected_kobo>0, aligning with the app.fees state CHECK constraint and downstream reporting).

### 11. [HIGH] Case-sensitive status checks in Flutterwave Submit, Recover, and GetByReference diverge from GetMandate

- [x] **Status**: fixed (`internal/providers/flutterwave/flutterwave.go` uses `strings.EqualFold` and `strings.ToLower` on provider statuses)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `238, 283-291, 366`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: GetMandate (line 184) normalizes status via switch strings.ToUpper(t.Status), whereas Submit (line 238) checks t.Status != "ACTIVE" (exact case), Recover (line 366) checks t.Status != "ACTIVE" && t.Status != "APPROVED" (exact case), and GetByReference (line 283) switches on raw data.Status ("successful", "failed").
- **Impact**: If Flutterwave returns lowercase "active" or differently cased "SUCCESSFUL"/"FAILED", GetMandate marks the mandate active while Submit refuses every debit with ErrNotSubmitted in a repeated 30m-to-24h retry loop, and GetByReference leaves settled or failed debits stuck in ProviderPending.
- **Recommendation**: Normalize status strings consistently with strings.ToUpper in Submit and Recover, and strings.ToLower in GetByReference. Add unit tests covering lowercase/mixed-case statuses across all three methods.

### 12. [HIGH] Fee mandate dates omit Africa/Lagos timezone conversion and fail billing day checks between 00:00 and 01:00 WAT

- [x] **Status**: fixed (`internal/providers/mono/fee_billing.go` converts `StartsAt`/`EndsAt` to `WAT` (`UTC+1`) before formatting dates)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/fee_billing.go` (lines `25-30`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: CreateFeeAuthorization sends "start_date": in.StartsAt.Format("2006-01-02") and "end_date": in.EndsAt.Format("2006-01-02") instead of lagosDate(...), unlike CreateAuthorizationSession in internal/providers/mono/mono.go:154. Meanwhile internal/billing/authorized.go:195-200 (sameFeeDay / sameFeeAuthorization) compares mandate dates in Africa/Lagos (UTC+1).
- **Impact**: For fee authorizations created between 00:00 and 01:00 WAT (23:00-00:00 UTC) with UTC timestamps, Mono receives the previous Lagos calendar day, causing sameFeeAuthorization to reject the mandate permanently during approval, resume, and debit execution.
- **Recommendation**: Use lagosDate(in.StartsAt) and lagosDate(in.EndsAt) in CreateFeeAuthorization and verify lagosDate(in.EndsAt) > lagosDate(in.StartsAt). Add a boundary test covering 23:30 UTC (00:30 WAT).

### 13. [HIGH] Partial fee debits are mapped to "pending" with a nonzero amount and stranded forever

- [x] **Status**: fixed (`internal/providers/mono/fee_billing.go` maps `collections.ProviderPartial` to `"partial"`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/fee_billing.go` (lines `77-88`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: feeResult(out collections.Response) maps ProviderSucceeded, ProviderFailed, and ProviderReversed, but omits case collections.ProviderPartial, returning billing.FeeDebitResult{State: "pending", Amount: int64(out.SucceededAmountKobo)}. In internal/billing/authorized.go:500, reconcile ignores every state except "succeeded" and "failed", and internal/billing/bank.go:213 blocks clear_review while result.State == "pending".
- **Impact**: Any partial sweep (partial-debit-successful) or failed fee debit with collected_amount > 0 leaves real money taken from a seller's bank account stranded in "pending" indefinitely with no ledger posting, no notification, and no path to clear review.
- **Recommendation**: Handle collections.ProviderPartial explicitly in feeResult (return a distinct "partial" state with the collected amount) and update internal/billing/authorized.go and bank.go to post the partial collection, adjust the remaining invoice balance, and notify the seller/operator. Also add unit tests in fee_billing_test.go covering partial-debit-successful and failed-with-collected_amount.

### 14. [HIGH] Trade-line pilot exposure cap misses cross-supplier exposure (RLS) and sums usage instead of limits

- [x] **Status**: fixed (`db/migrations/224_mandate_capacity.sql` `app.trade_line_cap_allows` sums limits across all suppliers under a lock; `internal/tradelines` uses it)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/tradelines/postgres.go` (lines `70-82`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/tradelines/postgres.go:74-81, CreateLine enforces `local.maxActiveExposureKobo` with `SELECT COALESCE(SUM(current_exposure_kobo+reserved_pending_kobo),0) FROM app.trade_lines WHERE buyer_business_id=$1::uuid AND state NOT IN('CLOSED','EXPIRED')`. Two bugs occur: (1) it sums only current/reserved exposure rather than `approved_limit_kobo` on existing lines, and (2) `app.trade_lines` is constrained by RLS policy `trade_line_runtime_tenant` (`db/migrations/081_phase2_tenant_isolation.sql:140-147`) to `supplier_organization_id = app.current_organization_id()`.
- **Impact**: A buyer can exceed the configured pilot active-exposure cap both by opening multiple unutilized trade lines with the same supplier (each contributing 0 to `current_exposure_kobo + reserved_pending_kobo` while being granted full `approved_limit_kobo`) and by opening trade lines across multiple suppliers whose exposure is hidden by RLS.
- **Recommendation**: Use a narrow SECURITY DEFINER PostgreSQL function (with a domain-prefixed advisory lock on `buyer_business_id`) to sum `approved_limit_kobo` (or max of limit and exposure) across all non-closed/non-expired trade lines for the buyer business across all suppliers, and enforce the cap consistently in both Store.CreateLine and PostgresStore.CreateLine.

### 15. [HIGH] Signed money-return webhooks silently dropped when SucceededAmountKobo <= 0

- [x] **Status**: fixed (`internal/web/collection_jobs.go` removes early `SucceededAmountKobo <= 0` return in `reviewMoneyReturn`)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/collection_jobs.go` (lines `149-160`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In internal/web/collection_jobs.go:151-160, reviewMoneyReturn returns nil immediately whenever attempt.SucceededAmountKobo <= 0, without calling flagCollectionDispute or recheckCollection. It is called from internal/web/bank_authorization_handlers.go:134-135 and internal/web/paystack_provider.go:82-83 for signed refund/dispute/chargeback/reversal webhooks (introduced in commit f5c66eb).
- **Impact**: If a signed refund, dispute, chargeback, or reversal webhook arrives out of order before Reconcile has recorded SucceededAmountKobo > 0 locally, the webhook is permanently acknowledged and discarded without reconciling or flagging the attempt for review. Reversed or disputed debits can go undetected until the daily recheck (or indefinitely if outside the 120-day window).
- **Recommendation**: Never silently return nil on a signed money-return event. Always invoke r.recheckCollection(ctx, attempt.ID) first (or flag the dispute unconditionally whenever providerMoneyReturn(eventType) is true and then reconcile), returning any error so the webhook job remains retryable.

### 16. [HIGH] createTradeLine does not enforce unused mandate capacity, allowing over-committed trade lines

- [x] **Status**: fixed (`db/migrations/224_mandate_capacity.sql` checks the unused bank permission on every trade-line change; `createTradeLine` also checks its validity period)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/credit_trade_line_handlers.go` (lines `37-53`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In internal/web/credit_trade_line_handlers.go:46-50, createTradeLine checks only if mandate.AmountCeiling < in.ApprovedLimitKobo. Neither internal/tradelines/postgres.go:53-91 (CreateLine) nor any DB trigger on app.trade_lines locks app.payment_mandates or checks app.mandate_unused_capacity(mandate.ID); the credit_mandate_commitment trigger added in db/migrations/219_payment_evidence_and_commitments.sql:118 covers only app.credit_requests, not app.trade_lines.
- **Impact**: A supplier can open multiple active trade lines (or a trade line sharing a mandate with active credit requests or previously collected amounts) whose combined commitments exceed mandate.AmountCeiling. Because guard_collection_reservation only enforces the remaining ceiling at debit time, goods can be released against trade lines that are not actually backed by remaining mandate capacity.
- **Recommendation**: Add a trigger on app.trade_lines (INSERT and UPDATE OF mandate_id, approved_limit_kobo, state) that locks app.payment_mandates FOR UPDATE and rejects negative app.mandate_unused_capacity(NEW.mandate_id). Also verify mandate unused capacity and validity window (StartsAt/EndsAt) inside createTradeLine.

### 17. [HIGH] Settlement approval skips unregistered-business identity checks and registration calls provider before verifying account name

- [x] **Status**: fixed (`internal/settlement/store.go` checks the holder name before a destination can be used; `internal/onboarding/postgres.go` `ApproveSettlement` checks identity, name and registration in the approval transaction)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/settlement_review_handlers.go` (lines `66-103`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In internal/web/onboarding_handlers.go:269-274, updateSupplierSettlement checks KYBState=='approved', KYBReasonCode=='owner_identity_approved', !KYBExpiresAt.IsZero(), and KYBExpiresAt.After(now) for unregistered_business, yet calls settlement.Register(...) at line 310 (creating a live provider destination and marking app.settlement_registrations state='REGISTERED') before checking identity.NamesMatch(profile.AuthorizedRepresentativeName, result.AccountName) at line 317. In internal/web/settlement_review_handlers.go:77, reviewSettlementDestination checks only p.KYBState!='approved' || (!p.KYBExpiresAt.IsZero() && !time.Now().Before(p.KYBExpiresAt)), omitting the unregistered_business owner_identity_approved, non-zero KYBExpiresAt, and NamesMatch checks; it also reads onboarding state outside the transaction that checks app.settlement_registrations and commits before calling RecordSettlementDecisionForReference.
- **Impact**: Unregistered businesses can create orphaned REGISTERED bank destinations at the payment provider for mismatched third-party accounts before the name check rejects onboarding persistence. During manual admin review, a destination for an unregistered trader with a zero KYB expiry, non-owner_identity_approved reason, or mismatched account name can be marked verified, routing sales payouts to the wrong account.
- **Recommendation**: In updateSupplierSettlement (internal/web/onboarding_handlers.go:269-319), resolve/verify the bank account name against AuthorizedRepresentativeName before calling provider destination creation (or ensure mismatched registrations cannot enter review/be reused). In reviewSettlementDestination, load the organization, enforce the exact same unregistered_business checks (owner_identity_approved, non-zero future KYBExpiresAt, NamesMatch), and run the registration evidence lookup, KYB check, and onboarding decision in one transaction with LockPlatformAuthority.

### 18. [MEDIUM] Inconsistent app.fees.state updates across debit reconciliation/reversal and app-clock 24h check

- [x] **Status**: fixed (internal/billing/invoices.go settleFeeStates sets fee states on receipt, reconcile and reversal, and the 24h check uses the database clock; existing rows are not backfilled)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/billing/authorized.go` (lines `495-521`)
- **Category**: `Financial Correctness`
- **Evidence**: internal/billing/invoices.go:355-359 sets app.fees.state='paid', paid_at=$2 when a bank-transfer receipt settles v.Outstanding. However, internal/billing/authorized.go:510-521 (reconcile) sets app.fee_debits.state='succeeded' and posts PostFeeProviderDebitTx without ever updating app.fees.state='paid' when the debit pays off the invoice. Conversely, reversing a debit in internal/billing/bank.go:245 does not restore previously marked 'paid' fees back to 'accrued'. Also authorized.go:496 compares time.Since(created) >= debitNotReceivedAfter using app-server clock against DB created_at (unlike bank.go:174 which uses DB now()).
- **Impact**: app.fees.state is inconsistent across payment methods: fees paid in full via authorized debit remain 'accrued' and remain eligible for fee waivers in internal/operations/postgres.go:271 (which only blocks on pending debits, not succeeded ones), creating accidental credit/refund liabilities; reversed debits leave fees stuck in 'paid'. App-vs-DB clock skew can also mark a debit failed prematurely before 24h on DB time if the provider returns ErrDebitNotFound.
- **Recommendation**: Drive app.fees.state transitions consistently from the computed invoice balance (under the fee-invoice advisory lock) for both RecordReceipt and reconcile, and revert 'paid' fees back to 'accrued' when a debit reversal reopens an invoice balance. Replace time.Since(created) >= debitNotReceivedAfter with a SQL expression (d.created_at <= now() - $3::interval) matching bank.go:174.

### 19. [MEDIUM] Reconcile hardcodes Currency 'NGN' and skips amount check on settled/settlement_pending responses

- [x] **Status**: fixed (internal/collections/engine.go uses the attempt's recorded currency and refuses a settled or pending amount that does not match)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/engine.go` (lines `706-708, 722-724`)
- **Category**: `Financial & Ledger Correctness / Multi-Currency & Settlement`
- **Evidence**: Engine.Reconcile (engine.go:707) hardcodes Currency: 'NGN' in the ReferenceLookupProvider request because Attempt does not persist Currency; WebhookProvider.GetByReference (webhook_provider.go:85) rejects mismatched Currency. Line 722 checks saved.SucceededAmountKobo>0 with short-circuit exclusions response.State!=ProviderSettled && response.State!=ProviderSettlementPending && response.State!=ProviderReversed, so a settled or settlement_pending response carrying a different SucceededAmountKobo (e.g., 50,000 vs recorded 100,000) bypasses ErrPaymentNotConfirmed.
- **Impact**: Non-NGN obligations cannot reconcile via GetByReference. Settled/pending-settlement lookup responses with wrong SucceededAmountKobo silently confirm settlement without raising ErrPaymentNotConfirmed.
- **Recommendation**: Persist Currency on Attempt (defaulting to 'NGN' only for legacy rows lacking it), and verify response.SucceededAmountKobo==0 || response.SucceededAmountKobo==saved.SucceededAmountKobo (or strict equality when present) for ProviderSettled and ProviderSettlementPending responses in Reconcile.

### 20. [MEDIUM] ResponseError misclassifies generic HTTP 400/404 'not found' errors as missing debit records

- [x] **Status**: fixed (`internal/collections/outcome.go` requires debit/transaction/collection-specific missing phrases and ignores mandate/customer/account/endpoint/route/api-key/url errors)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/outcome.go` (lines `55-89`)
- **Category**: `Financial & Ledger Correctness / Double-Debit Risk`
- **Evidence**: ResponseError (outcome.go:55-80) sets missing=true whenever an HTTP 400 or 404 JSON body's message, responseMessage, detail, error, or code contains bare 'not found', 'no transaction was found', or 'could not find', without verifying the missing entity is actually a debit/transaction/collection. CollectionLookupError (:84-89) converts ErrRecordMissing to ErrCollectionNotFound.
- **Impact**: HTTP 400/404 responses such as 'Mandate not found', 'Customer not found', 'Account not found', 'Endpoint not found', or 'Route not found' during a reference lookup are misclassified as ErrCollectionNotFound. After NotReceivedAfter (24h), ResolveNotReceived (engine.go:676-688) can release a reservation for an actually-sent debit (risking double-debit), and ResilientProvider.lookupFailure (resilient.go:208-211) treats the error as healthy and closes an open circuit.
- **Recommendation**: Restrict ErrRecordMissing classification to explicit debit/transaction/collection-not-found phrases (or provider-specific structured error codes from each adapter), and reject messages referencing mandate, customer, authorization, account, endpoint, route, url, api, key, or resource.

### 21. [MEDIUM] freezeSettlementRoute does not match settlement_provider to the mandate's collection provider

- [x] **Status**: fixed (internal/collections/settlement_route.go splits only when the seller's account is registered with the provider making the debit)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/settlement_route.go` (lines `32-39`)
- **Category**: `Financial & Ledger Correctness / Multi-Provider Routing`
- **Evidence**: freezeSettlementRoute (settlement_route.go:32-39) selects p.settlement_provider, r.connection_identity, and p.settlement_provider_reference purely by obligation ID and verified profile state—it does not verify p.settlement_provider matches the mandate's debiting provider. PostgresEngine.mutate (postgres.go:382) then resolves capabilities via e.base.activeRegistration(route.Provider) instead of the debiting provider to set route.Method='provider_split'.
- **Impact**: When multiple providers exist or a seller migrates their verified settlement bank while older mandates remain pinned to the prior provider, debits can either fail pre-flight with ErrNotSubmitted on mono.go:244 (which also trips ResilientProvider's circuit breaker) or forward another provider's destination account ID inside WebhookProvider.Submit.
- **Recommendation**: Pass the debiting provider name into settlementRouteLoader/freezeSettlementRoute, evaluate ProviderSplit capabilities on the debiting provider, and either fall back to reviewed_transfer or refuse collection whenever route.Provider != debitingProvider.

### 22. [MEDIUM] Consumer sale transitions to completed even when RefundDue > 0

- [x] **Status**: fixed (`internal/consumer/actions.go` requires `RefundDue == 0` for `completed` and reopens `completed` to `active` when `RefundDue > 0`)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/consumer/actions.go` (lines `156-175`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In internal/consumer/actions.go:156-159, `reduce_price` does not reject `s.State == "completed"` and never reopens a completed sale when `s.RefundDue > 0`. Further, line 172-174 transitions `s.State` from `"active"` to `"completed"` solely on `s.ReceivedAt != nil && s.Outstanding == 0 && s.CaseState != "requested" && s.CaseState != "escalated"`, ignoring `s.RefundDue > 0`.
- **Impact**: A sale where the retailer owes the customer a refund after a price reduction is marked `completed`, obscuring open refund liabilities in operational dashboards and customer views.
- **Recommendation**: Add `&& s.RefundDue == 0` to the completion condition at line 172, and transition `completed` back to `active` if `reduce_price` creates a positive `s.RefundDue`.

### 23. [MEDIUM] Trade-line drawdown activation records UUIDs as legal names/person_id, skips replay validation, and overwrites caller GUC

- [x] **Status**: fixed (Drawdown agreements now carry the real legal names and person record, a replay with different terms is refused, and the caller's database identity is restored; internal/credit/postgres.go)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/postgres.go` (lines `258-276`)
- **Category**: `Evidence Integrity & Idempotency`
- **Evidence**: In `internal/credit/store.go:205-210, 224-234`, `ActivateTradeLineDrawdown` writes raw UUIDs into `SupplierLegalName` (`input.SupplierOrganizationID`) and `BuyerLegalName` (`input.BuyerBusinessID`) in the canonical agreement JSON, writes `input.BuyerUserID` into `Acceptance.PersonID` (unlike `PostgresStore.Accept` at `internal/credit/postgres.go:397`, which resolves `app.persons.id`), and on replay returns the existing snapshot without verifying matching terms. In `internal/credit/postgres.go:262-276`, `ActivateTradeLineDrawdownTx` executes `set_config('app.current_user_id', input.BuyerUserID, true)`, overwriting the caller's `app.current_user_id` for the remainder of the caller's transaction, and also returns `existing` without verifying `SupplierOrganizationID`, `BuyerBusinessID`, `PrincipalKobo`, or `DrawdownAgreementHash`.
- **Impact**: Trade-line drawdown agreements embed raw UUIDs instead of legal party names, corrupt `app.agreement_acceptances.person_id` with a user ID, risk silently accepting a conflicting replay under an existing `DrawdownID`, and leave the caller's transaction running under the buyer's user identity instead of the supplier/actor who invoked `ActivateTradeLineDrawdownTx`.
- **Recommendation**: Pass actual supplier/buyer legal names and the verified `app.persons.id` into `TradeLineActivationInput` (and reject missing values). On replay of an existing drawdown snapshot, verify all materially identical fields (`SupplierOrganizationID`, `BuyerBusinessID`, `PrincipalKobo`, `DueDate`, `CollectionAt`, `DrawdownAgreementHash`). Save and restore the caller's `app.current_user_id` / `app.current_organization_id` GUCs (or avoid overwriting them if already set to an authorized actor).

### 24. [MEDIUM] PaymentSnapshot, ApplyPayment, and ApplyAdjustment use stale cache, leak failed mutations, and skip authority locks

- [x] **Status**: fixed (The database credit store no longer reads or changes balances from its cache; those three calls return an error because only the transactional payment store may do it; internal/credit/postgres.go)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/postgres.go` (lines `626-649`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In `internal/credit/postgres_projection.go:66-76`, `hydrateByObligation` returns `nil` immediately whenever an obligation exists in the process-local cache without reloading PostgreSQL. `PostgresStore.PaymentSnapshot`, `ApplyPayment`, and `ApplyAdjustment` (`internal/credit/postgres.go:626-649`) rely on it. On a DB write failure inside `persistByObligation` (`internal/credit/postgres_persistence.go:142-153`), `s.Store.ApplyPayment` has already mutated `s.obligations[obligationID]` and bumped `request.Version` in memory without calling `s.discard(requestID)`. Additionally, `persistByObligation` calls `s.persist(requestID)` -> `persistAs(requestID, "", "")` with empty actor ID and empty permission, skipping `LockOrganizationAuthority` and `lock_purchase_permission`.
- **Impact**: Any caller using `PostgresStore.PaymentSnapshot`, `ApplyPayment`, or `ApplyAdjustment` can read stale cached balances (including after worker collections or payments in another process), corrupt in-memory state when a DB write conflicts or fails, and bypass explicit application-level authority locking. (In `internal/web/runtime.go:623-667`, these paths are wired for non-Postgres fallback, and `claimSnapshot` still references `creditRuntime.PaymentSnapshot`.)
- **Recommendation**: Always load fresh state from PostgreSQL inside a caller-owned transaction (or require explicit tenant context via `CollectionStateContext` / `payments.PostgresStore`), discard the cached aggregate on any persistence failure, and forbid `persistAs` with empty actor/permission on `PostgresStore` mutations. Remove `ApplyPayment`/`ApplyAdjustment` mutating the shared cache directly.

### 25. [MEDIUM] Standard activation journals store credit_request_id under reference_type 'obligation'

- [x] **Status**: fixed (New activation journals reference the obligation id and keep their old idempotency key; existing rows are unchanged and still resolve through ledger.reference_organization; internal/credit/store.go)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/store.go` (lines `242, 708`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: `ledger.activationTransaction` (`internal/ledger/fee_terms.go:88-96`) always tags activation journals with `ReferenceType: "obligation"` and `ReferenceID: id`. `Store.ActivateTradeLineDrawdown` (`internal/credit/store.go:242`) passes `obligation.ID`, whereas `Store.recordReceiptLocked` (`internal/credit/store.go:708`) passes `r.ID` (the `credit_request.ID`) and idempotency key `r.ID + ":activation"`.
- **Impact**: Every standard credit activation journal stored in `ledger.transactions` falsely asserts `reference_type = 'obligation'` while containing a `credit_request_id` in `reference_id`, breaking `GetByReference(obligation.ID)`, audit tracing, and any reconciliation query joining `ledger.transactions.reference_id` to `app.obligations.id`.
- **Recommendation**: Pass `prospective.ID` (`obligation.ID`) to `ledger.ActivateWithFee` in `recordReceiptLocked` for new activations (while keeping a compatibility check or preserving historical idempotency keys during migration if replaying legacy activations). Add a reconciliation check or migration documenting historical rows that stored `credit_request_id`.

### 26. [MEDIUM] Grace period cutoff is not enforced on create/update outside timing_mode, and UpdateDraft skips live enhanced-review policy

- [x] **Status**: partially fixed (`internal/credit/schedule_validation.go` enforces `CollectionAt >= CollectionInstant(DueDate, GraceHours)` when `GraceHours > 0`; `UpdateDraft` live policy refresh remains)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/store.go` (lines `301-342, 731-759`)
- **Category**: `Financial & Business-Rule Enforcement`
- **Evidence**: `validateCreateInput` (`internal/credit/store.go:731-759`) only checks `in.CollectionAt.IsZero()` and `in.GraceHours` in `[0, 720]`. `ValidateRepaymentSchedule` (`internal/credit/schedule_validation.go:11-53`) delegates to `schedules.Create`, which only verifies `collection` is not before `00:00` of `DueDate` — it never enforces `CollectionAt >= CollectionInstant(DueDate, GraceHours)`. In `internal/web/credit_handlers.go:138`, that check runs only when `in.TimingMode != ""` and is completely absent on `updateDraftCreditRequest`. Additionally, `PostgresStore.UpdateDraft` (`internal/credit/postgres.go:343-351`) never calls `businesspolicy.ReadTx` to recompute `RequiresEnhancedReview` (unlike `Create` at lines 201-214), using only the static startup `s.enhancedReviewThreshold`.
- **Impact**: API callers omitting `timing_mode` on create or amending a draft can persist a `CollectionAt` earlier than the agreed `DueDate` cutoff plus `GraceHours` (even midnight on the due date with `GraceHours: 72`), shortening the promised grace period. Amending a draft's principal upward after an operator lowers `enhanced_review_kobo` in live business policy also fails to set `RequiresEnhancedReview = true`.
- **Recommendation**: Enforce `!CollectionAt.Before(earliest)` inside `validateCreateInput` and `ValidateRepaymentSchedule` (using `CollectionInstant(DueDate, GraceHours)`), and reject drafts amended to violate it. In `PostgresStore.UpdateDraft`, read `businesspolicy.ReadTx` (or recompute `RequiresEnhancedReview` inside the write transaction) so live policy changes apply consistently to draft amendments.

### 27. [MEDIUM] Punctuation-only transfer reference bypasses PaymentClaims duplicate-reference check

- [x] **Status**: fixed (`internal/paymentclaims/postgres.go` requires `len(payments.NormalizeReference(input.TransferReference)) >= 3`)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/paymentclaims/postgres.go` (lines `32-42, 91-102`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/paymentclaims/postgres.go:91-99 and internal/paymentclaims/store.go:135-143, `payments.NormalizeReference` strips all characters outside `[A-Za-z0-9]`, and the duplicate check explicitly skips empty normalized values (`AND $2<>''` / `reference != ""`). Create only checks `input.TransferReference == ""` (trimmed), so a reference such as `"---"` or `"..."` passes validation yet normalizes to `""`.
- **Impact**: A buyer can repeatedly submit claims using punctuation-only transfer references and bypass the duplicate-transfer guard (`ErrReferenceUsed`), potentially obtaining duplicate collection holds up to `maxUnconfirmedClaims` or creating confusing duplicate claims for supplier review.
- **Recommendation**: Require `payments.NormalizeReference(input.TransferReference) != ""` (and minimum alphanumeric length, e.g. >= 3) plus reasonable maximum length caps on TransferReference, SourceAccountMasked, and IdempotencyKey in both postgres.go and store.go.

### 28. [MEDIUM] Duplicate manual transfer-reference check is scoped only per obligation, not per supplier

- [x] **Status**: fixed (A manual transfer reference already used on any sale of the same supplier now needs explicit confirmation, while buyer claims keep their per-sale check because each is reviewed; internal/payments/postgres.go)
- **Shard**: `07_internal_money_core`
- **File**: `internal/payments/postgres.go` (lines `141-149`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In `internal/payments/postgres.go:141-149`, duplicate transfer-reference detection queries `WHERE obligation_id=$1::uuid AND state='recognized' AND upper(regexp_replace(COALESCE(provider_reference,''),'[^A-Za-z0-9]','','g'))=$2` (and `internal/payments/store.go:188-194` matches only `other.ObligationID == input.ObligationID`). `db/migrations/220_access_and_privacy_boundaries.sql:55` intentionally scoped the unique index to exclude manual sources across suppliers.
- **Impact**: One bank transfer reference (e.g., `TRF-123456`) can be mistakenly entered against two different obligations belonging to the same supplier (especially when a buyer has multiple open invoices), crediting both debts with the same payment without triggering `ErrReferenceUsed` or requiring `ConfirmDuplicateReference`.
- **Recommendation**: Extend the manual duplicate-reference check (when `!input.ConfirmDuplicateReference`) to check `supplier_organization_id = $1::uuid AND state = 'recognized'`, allowing intentional multi-invoice splits only when explicitly confirmed with `ConfirmDuplicateReference = true` (and keeping cross-supplier independence intact).

### 29. [MEDIUM] payments.postLedgerTx bypasses ledger.PostgresStore and omits ledger.* outbox events

- [x] **Status**: fixed (Payment and collection-fee journals now go through the ledger store, which checks them and emits the ledger events; internal/payments/postgres.go and internal/ledger/postgres.go)
- **Shard**: `07_internal_money_core`
- **File**: `internal/payments/postgres.go` (lines `581-603`)
- **Category**: `Architecture & Event Consistency`
- **Evidence**: `payments.postLedgerTx` (`internal/payments/postgres.go:581-603`) inserts directly into `ledger.transactions` and `ledger.postings` via raw SQL instead of delegating to `ledger.PostgresStore`. Consequently, `ledger.PostgresStore.appendOutbox` (`internal/ledger/postgres.go:190-206`) is never invoked for `payment_recognized`, `payment_reversed`, `collection_fee_accrued`, or `collection_fee_reversed`.
- **Impact**: Downstream consumers or analytics/audit subscribers listening for `ledger.*` outbox events never see payment or collection-fee journal postings, creating an inconsistent event contract between ledger-posted entries (activations, adjustments, fee receipts, split fees, DSA, consumer events) and payment postings.
- **Recommendation**: Route payment and collection-fee journal postings through transactional methods on `ledger.PostgresStore` (e.g., `PostPaymentTx`, `PostPaymentReversalTx`, `PostCollectionFeeTx`, `PostCollectionFeeReversalTx`) so validation, intent replay checking, and `ledger.*` outbox emission live in one authoritative place.

### 30. [MEDIUM] In-memory payments.Store.Reverse calls unmarkCollected even when Record never called markCollected

- [x] **Status**: fixed (`internal/payments/store.go` tracks `collectedMarked` so `Reverse` only calls `unmarkCollected` when `Record` called `markCollected`)
- **Shard**: `07_internal_money_core`
- **File**: `internal/payments/store.go` (lines `249-255, 387, 405-410`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In `internal/payments/store.go:249-255`, `Record` calls `s.markCollected` only when `payment.SourceType == SourceCollected && !paidAt.Before(snapshot.CollectionAt) && s.markCollected != nil`. However, `Reverse` (lines 387, 405-410) checks only `p.SourceType == SourceCollected` and calls `s.unmarkCollected` unconditionally without checking whether `markCollected` ran for that payment.
- **Impact**: In the in-memory store (used in development and tests), reversing a collected payment whose `PaidAt` was earlier than `CollectionAt` calls `ReverseCollected` even though `MarkCollected` was never called, failing mid-reversal after posting the reversal journal and permanently blocking the obligation with `ErrReconciliationRequired`.
- **Recommendation**: Persist a boolean flag on the in-memory payment (or check whether `markCollected` actually executed — e.g., record `collectedMarked` alongside the payment) and call `unmarkCollected` in `Reverse` only when `markCollected` was called for that payment.

### 31. [MEDIUM] Flutterwave GetByReference does not handle reversed or refunded transaction statuses

- [ ] **Status**: open (internal/providers/flutterwave/flutterwave.go unchanged: Flutterwave must confirm the status text or refund lookup for returned payments; an unknown status stays pending and is held for review)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `283-291`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: GetByReference switches only on "successful" and "failed". Even though commit f5c66eb updated ParseNotice to forward refund/chargeback notices for kredit- references, GetByReference never maps "reversed" or "refunded" to collections.ProviderReversed (unlike paystack.go:237 and monnify.go:350).
- **Impact**: When a Flutterwave refund or chargeback triggers reviewMoneyReturn -> recheckCollection, GetByReference returns ProviderPending, so collections reconciliation fails with ErrPaymentNotConfirmed instead of recording ProviderReversed automatically (safe against clearing the dispute, but leaves settlement state permanently unconfirmed).
- **Recommendation**: Map Flutterwave's documented reversed/refunded statuses to collections.ProviderReversed (and also consider verifying Flutterwave's refunds endpoint when a refund event arrives, since /transactions/verify_by_reference may still report "successful" after a refund).

### 32. [MEDIUM] Flutterwave CompleteEnrollment adds 24h to RequiredUntil without re-checking the 364-day ceiling

- [x] **Status**: fixed (internal/providers/flutterwave/flutterwave.go caps the end date at 364 days while still covering the repayment period)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `78, 104-106, 375`)
- **Category**: `Financial & API Contract`
- **Evidence**: CreateAuthorizationSession (line 78) and ValidateAuthorization (line 375) reject RequiredUntil > now + 364 days, but CompleteEnrollment (line 104) computes end := v.Input.RequiredUntil.Add(24 * time.Hour) without re-checking the 364-day maximum.
- **Impact**: An authorization with RequiredUntil between 363 and 364 days out (or created and completed shortly before expiry) sends an end_date up to 365 days out, potentially violating Flutterwave's mandate duration cap after the STARTED fence has already been committed.
- **Recommendation**: Check against 363 days (or clamp end to min(RequiredUntil+24h, now+364d) only when it still covers RequiredUntil, failing before Begin if it cannot).

### 33. [MEDIUM] Monnify naive mandateStartDate/mandateEndDate timestamps assume UTC instead of verifying WAT timezone semantics

- [ ] **Status**: open (internal/providers/monnify/monnify.go now reads dates without an offset the shorter way so no debit is sent past expiry; Monnify must still confirm whether such dates, including those Kredit sends, are UTC or Nigerian time)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/monnify/monnify.go` (lines `139, 201-207`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: CompleteEnrollment formats mandateStartDate and mandateEndDate in UTC without a timezone suffix ("2006-01-02T15:04:05"). date() parses naive "2006-01-02T15:04:05" timestamps as UTC via time.Parse.
- **Impact**: If Monnify interprets or returns naive timestamps in Africa/Lagos (WAT, UTC+1), mandate validity checks in GetMandate and Submit drift by 1 hour—potentially allowing debits up to 1 hour past real expiry or rejecting valid debits during the first hour.
- **Recommendation**: Verify Monnify's timezone contract for naive date strings; use time.ParseInLocation with Africa/Lagos if Monnify emits WAT, or send explicit ISO-8601 offsets if accepted, and add unit tests for naive date parsing in monnify_test.go.

### 34. [MEDIUM] ReadFeeAuthorization omits missing-start and date-order checks and uses case-sensitive status/type matching

- [x] **Status**: fixed (internal/providers/mono/fee_billing.go requires a start and a later end, and ignores letter case in type and status)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/fee_billing.go` (lines `64-75`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: ReadFeeAuthorization checks end.IsZero() (line 72) but does not check start.IsZero() or !end.After(start) (unlike mono.go:202). When start_date is missing, parseMandateDate returns time.Time{} so !c.now().Before(start) evaluates true. Line 64 and line 75 also use case-sensitive checks for d.MandateType != "emandate", d.DebitType != "variable", and d.Status == "approved".
- **Impact**: A provider response with a missing start_date is treated as immediately active, an inverted validity window (start_date > end_date) is accepted, and uppercase status/type values cause valid fee authorizations to be rejected as unconfirmed or not ready.
- **Recommendation**: Require !start.IsZero() && !end.IsZero() && end.After(start) in ReadFeeAuthorization and compare MandateType, DebitType, and Status using strings.ToLower. Add corresponding test cases in fee_billing_test.go.

### 35. [MEDIUM] Mono webhook fuzz test contradicts dispute and reversal notice contract (MandateID is empty)

- [x] **Status**: fixed (internal/providers/mono/fuzz_test.go accepts a reference instead of a mandate id for dispute and reversal events and seeds both)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/fuzz_test.go` (lines `36-38`)
- **Category**: `Testing & Contract Drift`
- **Evidence**: FuzzWebhookParsingAfterAuthentication fails whenever notice.MandateID == "". However, internal/providers/mono/webhook.go:68-73 legitimately returns Notice{EventID, Type, Reference, PayloadHash} with empty MandateID for mono.transaction.dispute_initiated and mono.transaction.reversal_completed.
- **Impact**: Running the fuzz target immediately fails on valid authenticated dispute/reversal payloads, breaking continuous fuzzing as a regression gate.
- **Recommendation**: Update the fuzz invariant to require MandateID != "" for mandate/debit events and Reference != "" (with empty MandateID allowed) for mono.transaction.dispute_initiated and mono.transaction.reversal_completed, and add both event types as seed corpus entries.

### 36. [MEDIUM] Mono debitResponse never emits ProviderReversed, leaving fee_billing reversal branch dead code

- [ ] **Status**: open (internal/providers/mono/mono.go unchanged: Mono must confirm its reversed and refunded status text; an unknown status stays pending and is held for review)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/mono.go` (lines `286-293`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: debitResponse only switches on "successful", "partial-debit-successful", and "failed". Unlike paystack.go:237 and monnify.go:350, it never maps "reversed" or "refunded" to collections.ProviderReversed, making fee_billing.go:84 (case collections.ProviderReversed) unreachable for Mono.
- **Impact**: If Mono reports a debit status of "reversed" or "refunded", GetByReference leaves it as ProviderPending rather than ProviderReversed, preventing automatic reversal-state recording during reconciliation (though collections/engine.go:722 stops silent overwrites via ErrPaymentNotConfirmed).
- **Recommendation**: Confirm Mono's exact reversal/refund status strings and map them explicitly to collections.ProviderReversed in debitResponse (with zero SucceededAmountKobo and no automatic retry), with contract test coverage in phase4_contract_test.go.

### 37. [MEDIUM] Paystack GetMandate reports unactivated PENDING authorizations as PAUSED, firing spurious MANDATE_REVOKED notices

- [x] **Status**: fixed (internal/mandates/provider.go keeps a never-approved Paystack permission pending and sends no revoked notice)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/paystack/paystack.go` (lines `141-150`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: GetMandate maps every authorization with a.Active == false to mandates.Paused. When PostgresProvider.GetMandate (internal/mandates/provider.go:298-330) refreshes an authorization whose local state is still PENDING, it transitions PENDING -> PAUSED and inserts a MANDATE_REVOKED outbox notification.
- **Impact**: Polling or refreshing a Paystack authorization before the buyer finishes bank activation incorrectly marks the mandate PAUSED and emits a spurious "mandate revoked" notification to the buyer.
- **Recommendation**: Distinguish never-activated authorizations from deactivated ones (either via Paystack API fields if available, or by updating PostgresProvider.GetMandate / the adapter contract so an unactivated PENDING mandate does not transition to PAUSED and emit MANDATE_REVOKED when active is still false prior to first activation).

### 38. [MEDIUM] Schedule capacity checks use unchecked int64 addition and fabricate empty-ID targets when unscheduled

- [x] **Status**: fixed (Capacity sums use checked addition and an unscheduled allocation is a documented empty id that reversal also accepts; internal/schedules/store.go)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/schedules/store.go` (lines `320-335, 459-465, 495-501, 675-678, 712-718`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/schedules/store.go:327 (`Store.Allocate`), 461 (`Store.MarkCollected`), 497 (`Store.ReverseCollected`), and 714 (`allocatePostgres`), `capacity` is accumulated with plain `+` on `ledger.Money` (`int64`) instead of `ledger.CheckedAdd`. Also lines 320 and 676 return `[]AllocationTarget{{AmountKobo: amount}}, nil` with empty `ScheduleItemID` when no schedule exists.
- **Impact**: Large schedule totals can overflow `int64` to negative and falsely reject valid allocations/collections (or corrupt capacity checks). Returning a fake empty-ID `AllocationTarget` on missing schedule succeeds during `Allocate` but fails during a subsequent `ReverseAllocations`.
- **Recommendation**: Replace all `capacity += ...` additions with `ledger.CheckedAdd` and either return a clear `ErrScheduleNotFound` or explicitly represent unscheduled allocations with a documented sentinel so `ReverseAllocations` handles them symmetrically.

### 39. [MEDIUM] Schedule ReverseAllocations allows collected > allocated, reopens overdue items, and risks deadlock

- [x] **Status**: fixed (Reversal locks items in id order, refuses collected or cancelled items and recomputes open, grace or overdue from the dates; internal/schedules/store.go)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/schedules/store.go` (lines `370-405, 740-776`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/schedules/store.go:370-405 (`Store.ReverseAllocations`) and 740-776 (`reverseAllocationsPostgres`), reversing an allocation: (1) never checks that `newAllocated >= collected_kobo`, (2) unconditionally sets `state = ItemOpen` when `newAllocated == 0` regardless of `due_at`, `collection_at`, or `CANCELLED`, and (3) in Postgres locks `schedule_items` in caller-supplied slice order without sorting by `ScheduleItemID`.
- **Impact**: Reversing an allocation on an already-collected item breaks the `collected_kobo <= allocated_kobo` invariant; past-due items silently regress to `OPEN` (and cancelled items could reopen); concurrent reversals passing the same items in opposite orders can deadlock on `FOR UPDATE` row locks.
- **Recommendation**: Sort targets by `ScheduleItemID` before locking (and aggregate duplicate IDs cleanly), reject reversing `allocated_kobo` below `collected_kobo` (requiring `ReverseCollected` first), refuse to modify `CANCELLED` items, and when `newAllocated == 0` recompute `OPEN`/`IN_GRACE`/`OVERDUE` using current DB time against `due_at` and `collection_at`.

### 40. [MEDIUM] Settlement receipt replay check does not normalize bank references (double-posting risk)

- [x] **Status**: fixed (internal/settlement/receipts.go normalizes the bank reference, locks on it across businesses and refuses a reuse)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/settlement/receipts.go` (lines `150-172`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/settlement/receipts.go:150-156, Record checks replay by comparing raw `old.Reference == in.Reference` rather than normalizing case/punctuation (unlike `payments.NormalizeReference`). Also, `app.seller_settlement_receipts.bank_reference` is globally `UNIQUE` (db/migrations/138_collection_settlement_routes.sql:18), so reusing a reference across different attempts/orgs hits an unmapped PostgreSQL unique error instead of a clear conflict. Record also does not verify that a `returned` receipt's `OccurredAt` is not earlier than the earliest `paid` receipt (lines 170-172 only compare against customer `paid_at`).
- **Impact**: Entering the same bank transfer reference with different casing or separators (e.g., `REF-123` vs `ref 123`) bypasses the replay check, inserts a second receipt, and double-posts `PostSellerSettlementTx` to the ledger (inflating paid or returned totals until hitting the cap).
- **Recommendation**: Compare and enforce uniqueness on normalized bank references (matching `payments.NormalizeReference`), map PostgreSQL SQLSTATE `23505` to a clean domain conflict error, and validate that a `returned` receipt does not predate any recorded `paid` receipt.

### 41. [LOW] agreementdocs money template helper does not handle negative kobo values

- [x] **Status**: fixed (`internal/agreementdocs/document.go` formats negative kobo values cleanly)
- **Shard**: `13_internal_comms_docs_misc`
- **File**: `internal/agreementdocs/document.go` (lines `102-113`)
- **Category**: `Financial Formatting`
- **Evidence**: The money template helper (lines 102-113) formats kobo with fmt.Sprintf("NGN %d.%02d", kobo/100, kobo%100) without handling negative values (in Go, -105 % 100 evaluates to -5, producing "NGN -1.-5").
- **Impact**: While RenderHTML validates PrincipalKobo > 0, any negative value passed to the template helper (e.g., an anomalous ceiling or schedule item) would render malformed currency text.
- **Recommendation**: Handle negative kobo values explicitly in the template money helper (matching notifications.formatAmount) by formatting the sign separately from absolute whole and fractional parts.

### 42. [LOW] Dead OptimizeCollectionWindow ignores Nigerian public holidays; minor test hygiene gaps

- [x] **Status**: partially fixed (parameterized SQL update in `internal/collections/fee_recovery_test.go`; `OptimizeCollectionWindow` kept for existing weekend-roll test `TestOptimizeCollectionWindowRollsWeekendToMonday0500WAT`)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/engine.go` (lines `843-871`)
- **Category**: `Maintainability / Test Hygiene`
- **Evidence**: OptimizeCollectionWindow (engine.go:847-871) is unreferenced outside engine_test.go:324-345 and skips only Saturday/Sunday without modeling Nigerian public holidays. In fee_recovery_test.go:99, the UPDATE statement concatenates f.organization directly into SQL instead of using a bound parameter. In postgres_test.go:83, financialFixture inserts rows without registering t.Cleanup deletion (unlike TestPostgresCollectionIsRestartSafeAndFinanciallyIdempotent).
- **Impact**: Dead scheduling helper risks misleading future callers about Nigerian banking days; minor test-hygiene/SQL-parameterization gaps in test files.
- **Recommendation**: Either remove OptimizeCollectionWindow or wire it into the scheduler backed by a maintained Nigerian banking-holiday calendar; parameterize the SQL in fee_recovery_test.go:99 and register cleanup hooks in financialFixture.

### 43. [LOW] Consumer model retains DeliveryDue on cancelled sales and unadjusted Schedule progress after reductions

- [x] **Status**: partially fixed (`internal/consumer/model.go` clears `DeliveryDue` on cancelled sales)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/consumer/model.go` (lines `150-212`)
- **Category**: `Financial & Ledger Correctness / UX`
- **Evidence**: `Prepare` (internal/consumer/model.go:150) ignores the `json.Marshal(t)` error. `Calculate` (lines 154-195) does not clear `s.DeliveryDue` when `s.State == "cancelled"`. `calculateBalances` (lines 198-212) copies `s.Terms.Schedule` and allocates `net` across unreduced scheduled amounts even after `reduce_price` or `cancel`.
- **Impact**: Cancelled sales continue displaying a `delivery_due_at` deadline, and installment progress bars can show remaining unpaid schedule items exceeding `outstanding_kobo` after price reductions or cancellations.
- **Recommendation**: Return the `json.Marshal` error in `Prepare`, keep `s.DeliveryDue = nil` when `s.State == "cancelled"`, and reflect cancelled/reduced states clearly in schedule progress (e.g., capping/clearing unpaid installments or exposing an adjusted schedule view).

### 44. [LOW] Legacy agreement hash mismatch fails silently on unmarshal and PrintableAgreement omits signed schedule/policy terms

- [x] **Status**: partially fixed (`internal/credit/agreement_bytes.go` now returns an explicit error when a non-empty `DocumentHash` fails legacy canonical recovery; `PrintableAgreement` field additions deferred)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/agreement_bytes.go` (lines `31-49`)
- **Category**: `Evidence Verification & Completeness`
- **Evidence**: In `internal/credit/agreement_bytes.go:31-49`, when `CanonicalBytes` is empty and neither `a.CanonicalJSON` nor the re-marshaled `agreementCanonical` matches `a.DocumentHash`, `UnmarshalJSON` returns `nil` silently. In `internal/credit/store.go:830-842`, `PrintableAgreement` verifies the hash and formats principal/due date/grace/collection/goods/fees, but omits `ScheduleType`, `ScheduleCount`, `ScheduleCadence`, `MonthEndPolicy`, `CustomScheduleItems`, `CollectionPolicy`, `InvoiceReference`, and `InvoiceDocumentHash`.
- **Impact**: Damaged or tampered legacy snapshots lacking `CanonicalBytes` unmarshal without error (deferring failure until printing or rendering), and the plain-text printable agreement omits signed instalment and collection-policy terms.
- **Recommendation**: Return an explicit verification error (or set an unverified flag checked before acceptance/activation) if a legacy agreement snapshot fails hash recovery, and include schedule terms, collection policy, and invoice reference/hash in `PrintableAgreement` so rendered terms match the signed payload.

### 45. [LOW] AutoActivateMatured reads platform_settings directly instead of system_acceptance_settings() and leaves dead evidence helper

- [x] **Status**: fixed (verified `internal/credit/postgres_persistence.go:162` already reads `enabled` and `hours` from `app.system_acceptance_settings()` and documents DB-time evaluation)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/postgres_persistence.go` (lines `183-195`)
- **Category**: `Least Privilege & Code Hygiene`
- **Evidence**: `PostgresStore.AutoActivateMatured` (`internal/credit/postgres_persistence.go:183-195`) ignores its `asOf` parameter (intentionally using DB time, though undocumented in the interface) and queries `app.platform_settings` directly for `features.system_acceptance` instead of reading `enabled` from `app.system_acceptance_settings()` (introduced in `db/migrations/116_system_acceptance_settings_access.sql` specifically so workers do not need settings-table access). Meanwhile `assertDeemedAcceptanceEvidence` (`internal/credit/postgres.go:93-140`) is never called by `PostgresStore.AutoActivateMatured` (which overrides `Store.AutoActivateMatured`).
- **Impact**: Workers continue reading `app.platform_settings` directly, blocking revocation of direct table access from `kredit_worker`, and maintainers face dead/divergent deemed-acceptance logic (`assertDeemedAcceptanceEvidence` uses a slightly looser prior-response check than `app.deemed_acceptance_evidence`).
- **Recommendation**: Read both `enabled` and `hours` from `app.system_acceptance_settings()`, then revoke `SELECT` on `app.platform_settings` from `kredit_worker` in a follow-up migration. Remove or consolidate the unused `assertDeemedAcceptanceEvidence` method and document that `PostgresStore.AutoActivateMatured` always evaluates against database `now()`.

### 46. [LOW] Swallowed marshal errors, bypassed s.newID(), unreserved human issue_reason, and partial invoice overwrite in credit.Store

- [x] **Status**: partially fixed (`internal/credit/store.go` now checks `json.Marshal(canonical)` error and uses `s.newID()` in `sendWithLegalVersions` and `recordReceiptLocked`)
- **Shard**: `07_internal_money_core`
- **File**: `internal/credit/store.go` (lines `343-347, 386-388, 551, 585, 669-691`)
- **Category**: `Error Handling & Determinism`
- **Evidence**: `credit.Store.sendWithLegalVersions` (`internal/credit/store.go:386`) ignores the `json.Marshal(canonical)` error (`data, _ :=`), and `feeTermsJSON` (`internal/credit/postgres_persistence.go:176`) ignores `json.Marshal(f)` (`b, _ :=`). Additionally, `sendWithLegalVersions` (line 388), `Accept` (line 551), `Release` (line 585), and `recordReceiptLocked` (lines 676, 691) call `newIdentifier()` directly instead of `s.newID()`. `credit.Store.recordReceiptLocked` (lines 669-676) does not reject an explicit caller passing `issueReason == deemedAcceptanceReason`, which causes `hasRespondedToAReleaseLocked` (line 164) and `assertDeemedAcceptanceEvidence` (`internal/credit/postgres.go:127`) to treat that human receipt as non-response. `credit.Store.UpdateDraft` (lines 343-347) clears `InvoiceReference` and `InvoiceDocumentHash` when only `InvoiceDocumentID` is provided with `ReplaceInvoice == false`.
- **Impact**: Marshaling errors would silently hash empty bytes; bypassing `s.newID()` breaks deterministic ID injection in tests; a caller supplying the reserved `deemedAcceptanceReason` string could skew prior-response tracking; and partial invoice updates in `Store.UpdateDraft` can accidentally wipe invoice metadata.
- **Recommendation**: Handle `json.Marshal` errors explicitly in `sendWithLegalVersions` and `feeTermsJSON`; use `s.newID()` consistently across `credit.Store`; reject `issueReason == deemedAcceptanceReason` on human receipt calls; and only overwrite individual invoice fields in `UpdateDraft` when `ReplaceInvoice` is true or each field is explicitly supplied.

### 47. [LOW] FeeTerms.Base ignores negative MinFeeKobo and applies floor even when BaseBPS is zero

- [x] **Status**: fixed (`internal/ledger/fee_terms.go` skips `MinFeeKobo` floor when `BaseBPS == 0`)
- **Shard**: `07_internal_money_core`
- **File**: `internal/ledger/fee_terms.go` (lines `41-56`)
- **Category**: `Financial & Fee Metadata`
- **Evidence**: `FeeTerms.Base` (`internal/ledger/fee_terms.go:41-56`) does not call `Validate()`, so a negative `MinFeeKobo` is silently ignored rather than rejected; it also applies `MinFeeKobo` even when `BaseBPS == 0`. When `BaseFeeKobo > 0`, `syncNormalizedCreditWithEvidence` (`internal/credit/postgres_persistence.go:132-136`) inserts `rate_basis_points = baseRate` into `app.fees` with no floor indicator, and `db/migrations/062_policy_enforcement_and_fee_terms.sql:19` does not validate `min_fee_kobo`.
- **Impact**: If `MinFeeKobo` is ever enabled or corrupted in persisted JSONB, negative values pass silently, zero-bps waivers still charge `MinFeeKobo`, and `app.fees.rate_basis_points` will not reconcile directly against `amount_kobo / basis_amount_kobo`.
- **Recommendation**: Check `f != nil && f.MinFeeKobo < 0` in `FeeTerms.Base` and clarify/enforce whether `MinFeeKobo` applies when `BaseBPS == 0`. Validate `min_fee_kobo` in `app.guard_offer_policy()` and record the applied floor or fee policy snapshot in `app.fees` if minimum fees are rolled out.

### 48. [LOW] Ledger validation omits ReferenceType/whitespace checks and VerifyChain depends on random UUID posting order

- [x] **Status**: partially fixed (`internal/ledger/store.go` rejects empty or whitespace-only `EventType`, `ReferenceType`, `ReferenceID`, and `IdempotencyKey`)
- **Shard**: `07_internal_money_core`
- **File**: `internal/ledger/store.go` (lines `259-279, 299-316`)
- **Category**: `Ledger Integrity & Determinism`
- **Evidence**: `ledger.validateTransaction` (`internal/ledger/store.go:259-279`) does not require `transaction.ReferenceType != ""`. `PostFeeReceiptTx`, `PostFeeRefundTx`, `PostSellerSettlementTx`, `PostSplitFeeTx`, `PostFeeProviderDebitTx`, `PostFeeBankTx`, and `PostFeeDebitReversalTx` (`internal/ledger/postgres.go:330-378`) do not reject leading/trailing whitespace in `id` (unlike `PostConsumerEventTx` and `PostDSATx`). `VerifyChain` (`internal/ledger/store.go:299-316`) hashes postings in slice order, while `loadTransaction` (`internal/ledger/postgres.go:213`) sorts by `postings.id` (random `gen_random_uuid()` in migration 004).
- **Impact**: Whitespace-padded reference IDs can bypass caller expectations or produce distinct idempotency keys for the same logical record, empty `reference_type` can enter the journal, and `VerifyChain` returns different digests for an in-memory transaction versus the same transaction reloaded from PostgreSQL.
- **Recommendation**: Require non-empty trimmed `ReferenceType` and trimmed `ReferenceID` in `validateTransaction` (and reject whitespace-padded IDs in the tx posting helpers), and sort postings canonically inside `VerifyChain` (e.g., by `(Account, Debit, Credit)`) before hashing so digests are invariant to DB UUID ordering.

### 49. [LOW] In-memory operations store uses timestamp idempotency keys and leaves orphan ledger entries on callback failure

- [x] **Status**: partially fixed (`internal/operations/store.go` uses `s.newID()` instead of `time.Now().UnixNano()` for ledger idempotency keys)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/operations/store.go` (lines `88-105`)
- **Category**: `financial_correctness`
- **Evidence**: Lines 91 and 93 generate ledger idempotency keys using fmt.Sprint(s.now().UnixNano()), and lines 98-102 do not compensate/reverse the committed ledger posting if s.applyAdjustment returns an error.
- **Impact**: In-memory/dev/test mode can collide on idempotency keys under rapid or fixed-clock execution, and a failing applyAdjustment callback leaves the in-memory ledger permanently out of sync with the obligation balance.
- **Recommendation**: Use identifier.New() (or caller-supplied key) for the ledger key and validate or run applyAdjustment before committing/with rollback compensation on failure.

### 50. [LOW] PaymentClaims idempotency key trimming, global collision scope, and clock skew on hold_expires_at

- [x] **Status**: partially fixed (`internal/paymentclaims/postgres.go` trims `IdempotencyKey` and rejects empty)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/paymentclaims/postgres.go` (lines `32-65, 105-108`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/paymentclaims/postgres.go:32, Create checks `input.IdempotencyKey == ""` without `strings.TrimSpace` (unlike store.go:104 which trims during validation yet keys `s.byKey[input.IdempotencyKey]` untrimmed at line 108/152). Additionally, the advisory lock and unique key (`"payment-claim:" + input.IdempotencyKey`) are global across all buyers and obligations. Create also mixes Go clock `s.now().Add(24*time.Hour)` for `hold_expires_at` with PostgreSQL `now()` for `created_at` (line 107).
- **Impact**: Whitespace-only keys are accepted in Postgres; `"key"` and `"key "` collide or diverge in memory; one buyer using a predictable idempotency key blocks another buyer from using that same string; clock skew >24h between app server and DB can violate `CHECK (hold_expires_at > created_at)`.
- **Recommendation**: Trim `input.IdempotencyKey` before validation and lookup in both stores, scope idempotency keys per buyer/obligation (or document and validate high-entropy keys), and compute `hold_expires_at` in PostgreSQL using `now() + interval '24 hours'` so it is consistent with `created_at`.

### 51. [LOW] bankdebit integration tests silently skip when env var is missing and omit recovery.go RLS coverage

- [x] **Status**: partially fixed (`internal/providers/bankdebit/enrollment_integration_test.go` now fails loudly with `t.Fatal` instead of `t.Skip` when `KREDIT_NATIVE_TEST_DB` is unset under `//go:build integration`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/bankdebit/enrollment_integration_test.go` (lines `22-25, 113-116`)
- **Category**: `Testing & Quality Gates`
- **Evidence**: Both integration tests silently call t.Skip when KREDIT_NATIVE_TEST_DB is unset (unlike mono/phase4_persistence_test.go which fails loudly under the integration build tag), and do not test recovery.go (Pending, Review, Resolve) or the bank_debit_operator_read RLS policy.
- **Impact**: CI runs with -tags=integration can silently skip native bank-debit RLS and late-response fencing tests if KREDIT_NATIVE_TEST_DB is misconfigured, leaving recovery.go untested against real PostgreSQL RLS.
- **Recommendation**: Fail rather than skip when the integration build tag is enabled and KREDIT_NATIVE_TEST_DB is unset, and add integration tests covering Pending, Review, Resolve (link and not_created), and bank_debit_operator_read RLS boundaries.

### 52. [LOW] bankdebit.Naira emits malformed decimals for negative kobo inputs

- [x] **Status**: fixed (`internal/providers/bankdebit/money.go` formats negative kobo values cleanly in `Naira`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/bankdebit/money.go` (lines `11`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: Naira(kobo int64) returns json.Number(fmt.Sprintf("%d.%02d", kobo/100, kobo%100)). For negative inputs such as -50 or -12345, Go's signed remainder produces malformed JSON numbers ("0.-50", "-123.-45"). Current callers guard kobo > 0, so the defect is latent.
- **Impact**: Any future caller passing a negative amount emits invalid JSON or corrupted monetary strings.
- **Recommendation**: Either reject negative kobo (or handle sign explicitly via abs/math.MinInt64 guard) and add tests for 0 and negative inputs in money_test.go.

### 53. [LOW] Schedule CreateDefault fails on FixedZone locations and CreateTx ignores conflicting terms on replay

- [x] **Status**: partially fixed (`internal/schedules/store.go` resolves FixedZone/invalid locations cleanly in `CreateDefault`)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/schedules/store.go` (lines `119-121, 213-217, 237, 623-638`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/schedules/store.go:237, `CreateDefault` passes `Timezone: collectionAt.Location().String()` to `Create`, which calls `time.LoadLocation(input.Timezone)` (line 119). If `collectionAt` uses a `time.FixedZone("WAT", 3600)` (e.g., from `tradelines.lagosLocation()` fallback), `Location().String()` is `"WAT"`, which `time.LoadLocation` rejects. Also `CreateTx` (lines 623-638) returns an existing schedule on conflict without checking whether the stored terms match `input`, and `Create` (line 213) checks `collection` against midnight of `due` rather than `due` itself when `FirstCollectionAt` is provided.
- **Impact**: `CreateDefault` fails unexpectedly when given a fixed-zone `time.Time`; replaying `CreateTx` with different principal/dates silently returns a mismatched schedule; `FirstCollectionAt` can schedule collection earlier on the due date than `DueAt`.
- **Recommendation**: Map fixed `+01:00` (`WAT`) or blank locations explicitly to `"Africa/Lagos"` (or `"UTC"`), verify existing schedule attributes in `CreateTx` on conflict, and ensure `collection` cannot precede `due` unless explicitly intended and documented.

### 54. [LOW] TradeLines Store timezone mismatch, CancelDrawdown delegate gap, and missing input/state guards

- [x] **Status**: partially fixed (`internal/tradelines/store.go` now parses `DueDate` in `lagosLocation()` and refuses `SetMandateState` on `CLOSED`/`EXPIRED` lines; delegate check and exposure bound follow-up noted)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/tradelines/store.go` (lines `250-295, 409-415, 610-618, 682-708, 798-810`)
- **Category**: `financial_integrity`
- **Evidence**: In internal/tradelines/store.go:409-415, `ReserveDrawdown` parses `input.DueDate` via `time.Parse("2006-01-02", input.DueDate)` (UTC midnight) while defaulting `input.DueDate` using `lagosLocation()` (WAT, UTC+1). Line 614 (`CancelDrawdown`) checks `resolvingIssue && actorID == line.BuyerUserID`, missing delegated buyers and accepting any non-empty `actorID` when `PENDING`/`CONFIRMED`. Line 682 (`SetMandateState`) permits updating mandate/version on `CLOSED`/`EXPIRED` lines. Line 801 (`expireReservationsLocked`) silently clamps negative `ReservedPendingKobo` to `0`. Lines 250-295 (`CreateLine`) lack an upper bound (`maxOrderMoney`) on `ApprovedLimitKobo` and format/length checks on `Cadence`/`TermsVersion`/`InvoiceDocumentHash`.
- **Impact**: Off-by-one-hour due-date validation for WAT schedules (`00:30 WAT` on the due date is rejected as before due date); delegated buyers could bypass the `resolvingIssue` buyer-cancel restriction in `MemoryStore` or direct calls; closed lines remain mutable via `SetMandateState`; negative reserved exposure is silently hidden instead of alerting.
- **Recommendation**: Parse `DueDate` with `time.ParseInLocation("2006-01-02", input.DueDate, lagosLocation())`, check `s.isAuthorizedBuyer` (and party identity for all states) in `CancelDrawdown`, refuse `SetMandateState` on `CLOSED`/`EXPIRED` lines, return/alert on negative `ReservedPendingKobo` rather than clamping, and enforce `maxOrderMoney` plus string format/length validation.

### 55. [LOW] dueNow lacks OutstandingKobo cap; listOrganizationCustomers omits PermissionReadFinancial check in DB mode

- [x] **Status**: partially fixed (`internal/web/dashboard_handlers.go` caps `dueNow` at `view.Obligation.OutstandingKobo`)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/dashboard_handlers.go` (lines `112-137,188`)
- **Category**: `Financial & Ledger Correctness / Defense in Depth`
- **Evidence**: In internal/web/dashboard_handlers.go:113-127, dueNow sums remaining schedule amounts without capping at view.Obligation.OutstandingKobo (unlike due_worklist.go:54-56 and internal/reports/customers.go:53). In listOrganizationCustomers (lines 129-135), the PostgreSQL branch returns outstanding_kobo and overdue_kobo (as JSON strings) without gating on access.Can(membership.Role, access.PermissionReadFinancial), unlike the in-memory branch (lines 195-209, which gates on PermissionReadFinancial and returns int64). Line 188 also uses time.Now() instead of time.Now().UTC().
- **Impact**: Overdue display can temporarily exceed OutstandingKobo if schedule allocation lags. While RoleOwner is currently the only org role, adding any non-owner role would immediately expose customer financial balances via Postgres mode, and JSON consumers must handle string vs number drift between modes.
- **Recommendation**: Cap dueNow at view.Obligation.OutstandingKobo, gate financial fields in listOrganizationCustomers on PermissionReadFinancial in both Postgres and in-memory modes, standardize kobo JSON serialization, and use time.Now().UTC().
