# Audit Shard: `02_internal_web_core`

- **Wave**: 1
- **Base commit**: `dfc97d6`
- **Files in shard**: 34 (6174 lines)
- **Files inspected**: 34
- **Findings**: 21 (critical: 0, high: 6, medium: 9, low: 6)

## Summary

Exhaustively inspected all 34 files in shard 02_internal_web_core (alongside their backing SQL migrations and domain stores to verify every finding against commit dfc97d6 without duplicating fixes from 18f799d..dfc97d6). Found 21 verifiable issues: 6 High, 9 Medium, and 6 Low. The highest-risk issues are: (1) reviewMoneyReturn silently dropping signed refund/dispute/chargeback webhooks when SucceededAmountKobo <= 0; (2) consumerSales bypassing requireOrganizationAccess (skipping suspension, risk holds, and account-recovery cooling-off); (3) GET reconcilePayments mutating obligation balances without CSRF, step-up MFA, write permission, or idempotency; (4) createTradeLine failing to enforce unused mandate capacity; (5) verifyTOTP calling error-swallowing IsMFAEnrolled outside StepUpSession's transaction and risking silent revocation of all recovery codes; and (6) enqueueCollectionRechecks committing claimed rows before enqueueing jobs outside the transaction. Note that both reviewMoneyReturn and enqueueCollectionRechecks were newly introduced in commit f5c66eb.

## Findings

### 1. [HIGH] verifyTOTP revokes all recovery codes if error-swallowing IsMFAEnrolled transiently fails

- **File**: `internal/web/auth_handlers.go` (lines `165-193`)
- **Category**: `Security & Auth / Reliability`
- **Evidence**: In internal/web/auth_handlers.go:165-193, verifyTOTP calls wasEnrolled := s.runtime.Auth.IsMFAEnrolled(user.ID) outside the StepUpSession transaction. internal/auth/postgres.go:631-648 swallows all DB/transaction errors and returns false. When !wasEnrolled, verifyTOTP calls GenerateRecoveryCodes (internal/usercontrol/store.go:137), which executes UPDATE app.account_recovery_codes SET state='REVOKED' WHERE user_id=$1::uuid AND state='ACTIVE' before inserting replacement codes.
- **Impact**: Any transient database error during IsMFAEnrolled on a routine AAL2 step-up causes verifyTOTP to treat an already-enrolled user as newly enrolling and silently revoke all of their existing backup recovery codes. On a normal step-up screen that does not render recovery_codes, the user permanently loses their backup codes.
- **Recommendation**: Determine whether MFA is being verified for the first time atomically inside StepUpSession (checking verified_at IS NULL under the FOR UPDATE lock on app.mfa_methods) and return a firstEnrollment bool alongside the rotated session; only call GenerateRecoveryCodes when firstEnrollment is true.

### 2. [HIGH] Signed money-return webhooks silently dropped when SucceededAmountKobo <= 0

- **File**: `internal/web/collection_jobs.go` (lines `149-160`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In internal/web/collection_jobs.go:151-160, reviewMoneyReturn returns nil immediately whenever attempt.SucceededAmountKobo <= 0, without calling flagCollectionDispute or recheckCollection. It is called from internal/web/bank_authorization_handlers.go:134-135 and internal/web/paystack_provider.go:82-83 for signed refund/dispute/chargeback/reversal webhooks (introduced in commit f5c66eb).
- **Impact**: If a signed refund, dispute, chargeback, or reversal webhook arrives out of order before Reconcile has recorded SucceededAmountKobo > 0 locally, the webhook is permanently acknowledged and discarded without reconciling or flagging the attempt for review. Reversed or disputed debits can go undetected until the daily recheck (or indefinitely if outside the 120-day window).
- **Recommendation**: Never silently return nil on a signed money-return event. Always invoke r.recheckCollection(ctx, attempt.ID) first (or flag the dispute unconditionally whenever providerMoneyReturn(eventType) is true and then reconcile), returning any error so the webhook job remains retryable.

### 3. [HIGH] enqueueCollectionRechecks marks 200 rows claimed before enqueueing outside the transaction

- **File**: `internal/web/collection_jobs.go` (lines `99-119`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: In internal/web/collection_jobs.go:99-119, enqueueCollectionRechecks runs SELECT attempt_id,organization_id FROM app.claim_collection_rechecks(200), which immediately commits checked_at=now() on up to 200 attempts (db/migrations/219_payment_evidence_and_commitments.sql:55-64). It then loops calling r.WebhookJobs.EnqueueCollection(...) outside any transaction and returns on the first error (added in commit f5c66eb).
- **Impact**: If EnqueueCollection fails on item k of a batch, items k..len(items)-1 have already had checked_at updated to now() in PostgreSQL and are silently skipped for 24 hours, delaying detection of reversed or disputed bank debits.
- **Recommendation**: Enqueue the recheck jobs inside the same database transaction as claim_collection_rechecks (using transactional enqueue), or only advance checked_at per attempt once its job enqueue succeeds (or store a short claim lease finalized by the worker).

### 4. [HIGH] consumerSales bypasses requireOrganizationAccess, skipping suspension, risk holds, and cooling-off

- **File**: `internal/web/consumer_handlers.go` (lines `13-149`)
- **Category**: `Security & Auth`
- **Evidence**: In internal/web/consumer_handlers.go:13-149, supplier-scoped routes (org != "" && !admin) — including POST /consumer-bank, POST /consumer-sales, and POST /consumer-sales/{saleID} — call only requireAuth, requireCSRF, and requireFreshMFA, never requireOrganizationAccess. Neither internal/consumer/store.go nor app.consumer_retailer_ready (db/migrations/152_consumer_automatic_activation.sql) checks app.organizations.status='suspended', app.risk_holds, or UserControl.SensitiveActionsBlocked (account-recovery cooling-off).
- **Impact**: A suspended supplier organization, a supplier under an active platform risk hold, or a recovering/compromised owner within the account-recovery cooling-off period can still attach consumer receiving bank metadata, create new consumer credit sales, release goods, confirm or reverse payments, reduce prices, and record refunds.
- **Recommendation**: Route supplier requests (org != "" && !admin) through requireOrganizationAccess using the action-specific permission (PermissionReadConsumerSales for GET, PermissionManageFinancial for /consumer-bank and payment/refund/reversal/price-reduction actions, PermissionCreateCredit for sale creation, PermissionReleaseGoods for release), so suspension, risk holds, and account-recovery cooling-off are enforced uniformly.

### 5. [HIGH] HTTP GET reconcilePayments mutates authoritative balances without CSRF, step-up, or write permission

- **File**: `internal/web/credit_payment_handlers.go` (lines `91-135`)
- **Category**: `Security & Auth / Financial Correctness`
- **Evidence**: internal/web/credit_payment_handlers.go:91-135 is registered as GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}/reconciliation (internal/web/server.go:536). It checks only PermissionReadFinancial (no RequiresStepUp, no fresh MFA, no suspension/risk-hold/cooling-off gate, no CSRF, no Idempotency-Key), yet calls rebuilder.RebuildContext(r.Context(), v.Obligation.ID), which updates app.obligations, app.credit_requests, and inserts obligation.balance_rebuilt into app.outbox_events whenever expected != current (internal/payments/postgres.go:467-516).
- **Impact**: A safe HTTP GET endpoint mutates authoritative obligation balances and emits outbox events without write authorization, CSRF protection, step-up MFA, idempotency, or an audit record. It can be triggered inadvertently by read-only monitors, prefetches, or cross-site top-level GET navigations (SameSite=Lax).
- **Recommendation**: Make GET .../reconciliation strictly read-only (compute cached vs expected balance without writing). Move balance rebuild to a dedicated POST .../reconciliation/rebuild route protected by PermissionManageFinancial, requireCSRF, fresh MFA, Idempotency-Key, and an explicit audit event.

### 6. [HIGH] createTradeLine does not enforce unused mandate capacity, allowing over-committed trade lines

- **File**: `internal/web/credit_trade_line_handlers.go` (lines `37-53`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In internal/web/credit_trade_line_handlers.go:46-50, createTradeLine checks only if mandate.AmountCeiling < in.ApprovedLimitKobo. Neither internal/tradelines/postgres.go:53-91 (CreateLine) nor any DB trigger on app.trade_lines locks app.payment_mandates or checks app.mandate_unused_capacity(mandate.ID); the credit_mandate_commitment trigger added in db/migrations/219_payment_evidence_and_commitments.sql:118 covers only app.credit_requests, not app.trade_lines.
- **Impact**: A supplier can open multiple active trade lines (or a trade line sharing a mandate with active credit requests or previously collected amounts) whose combined commitments exceed mandate.AmountCeiling. Because guard_collection_reservation only enforces the remaining ceiling at debit time, goods can be released against trade lines that are not actually backed by remaining mandate capacity.
- **Recommendation**: Add a trigger on app.trade_lines (INSERT and UPDATE OF mandate_id, approved_limit_kobo, state) that locks app.payment_mandates FOR UPDATE and rejects negative app.mandate_unused_capacity(NEW.mandate_id). Also verify mandate unused capacity and validity window (StartsAt/EndsAt) inside createTradeLine.

### 7. [MEDIUM] Synchronous DB audit writes on every unauthenticated/CSRF rejection enable audit-table flooding

- **File**: `internal/web/auth_handlers.go` (lines `202-255,288-293`)
- **Category**: `Security & Auth / Reliability`
- **Evidence**: requireAuth (lines 202, 210), requireCSRF (line 238), and requireSameOrigin (line 248) in internal/web/auth_handlers.go call recordSecurityEvent (lines 288-293), which invokes audit.PostgresStore.Append. In internal/audit/store.go:131-170, Append opens a synchronous PostgreSQL transaction (with a 10s timeout) and inserts into app.audit_events for every rejected request.
- **Impact**: Unauthenticated or CSRF-failing floods (up to 120 req/min per IP, higher across distributed callers) generate one synchronous database write transaction per rejected request, bloating the append-only audit table and competing for DB connections with legitimate financial traffic.
- **Recommendation**: Record unauthenticated/CSRF failures via counters and rate-limited structured logs (or an asynchronous bounded buffer) rather than synchronous per-request PostgreSQL transactions, reserving synchronous audit_events writes for authenticated denials, lockouts, and state mutations.

### 8. [MEDIUM] acceptBuyerInvitation omits requireSameOrigin check and UserControl.BindUser

- **File**: `internal/web/buyer_handlers.go` (lines `122-160`)
- **Category**: `Security & Auth`
- **Evidence**: internal/web/buyer_handlers.go:122-160 does not call s.requireSameOrigin(w, r) before verifying the OTP and setting session cookies via setSessionCookies (compare verifyOTP at internal/web/auth_handlers.go:82, which explicitly enforces requireSameOrigin because establishing a session grants browser authority). It also omits s.runtime.UserControl.BindUser(user.ID, user.Email, user.Phone) (present in verifyOTP at line 96).
- **Impact**: Weakens the cross-origin / login-CSRF boundary on invitation acceptance relative to normal login. In in-memory mode, skipping BindUser leaves newly invited buyers unbound in UserControl. (Also note /api/v1/buyer-invitations/*/accept is absent from sensitiveRateLimitRoute in internal/web/server.go:57-70, relying only on per-challenge attempt lockout.)
- **Recommendation**: Add if !s.requireSameOrigin(w, r) { return } at the start of acceptBuyerInvitation, call s.runtime.UserControl.BindUser(user.ID, user.Email, user.Phone) after OTP verification, and include invitation acceptance in sensitiveRateLimitRoute.

### 9. [MEDIUM] Live bearer invitation tokens returned unconditionally even when notification delivery succeeded

- **File**: `internal/web/buyer_handlers.go` (lines `66-73`)
- **Category**: `Security & Auth`
- **Evidence**: createBuyerInvitation (internal/web/buyer_handlers.go:66-73) and distributorImports (internal/web/distributor_import_handlers.go:103-117) always return invitation_url containing the raw live bearer token result.RawToken in the JSON response, even when notification delivery succeeded (deliveryState == "sent") and on replays.
- **Impact**: Increases exposure of live onboarding bearer tokens across browser history, client logs, telemetry, and repeated API responses even when out-of-band delivery already succeeded.
- **Recommendation**: Only include invitation_url in the response when deliveryState == "manual_handoff_required" (or via an explicit, audited manual-handoff endpoint/action) rather than echoing live raw tokens on routine sent responses.

### 10. [MEDIUM] TOCTOU race allows attaching evidence to resolved or withdrawn disputes

- **File**: `internal/web/credit_dispute_handlers.go` (lines `105-118,164-176`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: In internal/web/credit_dispute_handlers.go:106-114 (addBuyerDisputeEvidence) and 165-172 (addDisputeEvidence), dispute.State is checked against StateResolved/StateWithdrawn in a prior read transaction before AddEvidence opens a separate transaction and inserts into app.dispute_evidence without locking app.disputes or re-checking state (internal/disputes/postgres.go:79-97).
- **Impact**: Under concurrent dispute resolution and evidence submission, a party can attach new evidence to an already resolved or withdrawn dispute, compromising the integrity of the dispute decision record.
- **Recommendation**: Lock the parent dispute row (SELECT state FROM app.disputes WHERE id=$1::uuid FOR UPDATE) inside disputes.PostgresStore.AddEvidence and reject inserts when state IN ('RESOLVED','WITHDRAWN').

### 11. [MEDIUM] validateCreditInvoice allows PENDING unscanned invoices into sent and accepted credit obligations

- **File**: `internal/web/credit_handlers.go` (lines `614-626`)
- **Category**: `Security & Auth / Financial Correctness`
- **Evidence**: validateCreditInvoice (internal/web/credit_handlers.go:614-626) rejects only documents.ScanRejected and documents.ScanQuarantine, allowing documents.ScanPending invoices to be attached on create/update (lines 163, 234). Neither sendCreditRequest (lines 251-280) nor acceptCreditRequest (lines 479-520) re-checks document scan state. By contrast, dispute_document_handlers.go:148 strictly requires documents.ScanClean.
- **Impact**: An unscanned (potentially malicious or corrupt) invoice can be sent to a buyer and locked into an accepted credit agreement and active obligation; if the scanner later rejects or quarantines the file, the active sale references an unavailable invoice.
- **Recommendation**: Allow ScanPending only on drafts if needed for upload UX, and enforce doc.ScanState == documents.ScanClean in sendCreditRequest and acceptCreditRequest (or require ScanClean directly in validateCreditInvoice).

### 12. [MEDIUM] Unbounded N+1 query loops across dashboard, due worklist, reconciliation, and error-swallowing notifications

- **File**: `internal/web/dashboard_handlers.go` (lines `19-109`)
- **Category**: `Reliability & Performance`
- **Evidence**: listOrganizationPayments, listOrganizationCollections, and listOrganizationOverdue (internal/web/dashboard_handlers.go:19-109) and listOrganizationDue (internal/web/due_worklist.go:13-76) load all supplier credit requests without pagination and issue one DB query per obligation in a loop. reconcilePayments (internal/web/credit_payment_handlers.go:117-125) calls s.runtime.Ledger.GetByReference(payment.ID) once per payment with no context. myNotifications (internal/web/credit_notice_handlers.go:57-63) calls ListDeliveries (internal/notifications/store.go:548-568), which runs an unbounded query with no LIMIT and swallows all DB/scan errors returning []Delivery{}.
- **Impact**: Latency and database pool usage scale linearly/quadratically with supplier sales volume, allowing active distributors to trigger timeouts or pool exhaustion. Notification database failures silently masquerade as empty notification lists.
- **Recommendation**: Replace N+1 loops with set-based SQL projections (like reports.CustomerBalances) using cursor pagination and bounded limits, add a context-aware batched GetByReferences(ctx, ids) in internal/ledger, and return (items, error) with pagination from ListDeliveries (emitting HTTP 503 on failure).

### 13. [MEDIUM] Generic document uploads lack purpose/retention allowlists and magic-byte verification

- **File**: `internal/web/document_handlers.go` (lines `24-60`)
- **Category**: `Security & Auth`
- **Evidence**: uploadDocument (internal/web/document_handlers.go:24-60) and createDocumentUploadSlot (internal/web/document_upload_slot_handlers.go:59-80) forward caller-supplied input.Purpose and input.RetentionClass directly to Documents.Add/CreateUpload. internal/documents/store.go:606-625 validates only slug syntax and length, with no purpose or retention_class allowlist. Neither Add (store.go:118-175) nor completeUpload (store.go:314-354) sniffs content magic bytes; completeUpload compares HeadObject Content-Type against the client-declared Content-Type sent in the presigned PUT.
- **Impact**: Callers with PermissionCreateCredit can upload directly into reserved purpose namespaces (such as dispute_<id>, kyb, identity, or director_*), bypassing disputeDocumentAccess closed-dispute/permission gates during upload, assign arbitrary retention classes, or persist disguised/polyglot payloads labeled as PDF/PNG/JPEG.
- **Recommendation**: Enforce strict server-side allowlists for purpose (rejecting dispute_* and identity_* prefixes on generic org upload routes in both document_handlers.go and document_upload_slot_handlers.go) and retention_class. Sniff actual file magic bytes (%PDF-, PNG, JPEG signatures) in Add and completeUpload before marking uploads complete.

### 14. [MEDIUM] Over-broad 409 mapping in policyFailure, keyword-based redaction, and fail-open rolledBack() default

- **File**: `internal/web/http_helpers.go` (lines `85-137`)
- **Category**: `Reliability & Security`
- **Evidence**: policyFailure (internal/web/business_policy_handlers.go:15-22) maps every error — including pgconn.PgError, DB outages, LockPlatformAuthority denials, and validation errors — to HTTP 409 policy_conflict. safeProblemDetail (internal/web/http_helpers.go:117-137) uses a 14-word blocklist that lets Go JSON struct/field names (e.g. from decodeJSONRequest) and non-keyword internal strings pass through on 4xx while censoring valid user messages containing words like "provider" or "token". rolledBack (http_helpers.go:85-100) defaults to true ("executed": false) for any unrecognized error type or string.
- **Impact**: Clients cannot distinguish outages (503), permission denials (403), validation errors (400/422), and conflicts (409); legitimate messages can be replaced with generic text while Go field names leak; and unrecognized wrapped network/commit errors passed to writeRefusal can falsely signal executed: false, encouraging unsafe retry after clearing idempotency keys.
- **Recommendation**: Classify errors properly in policyFailure using typed errors. Replace the keyword blocklist in safeProblemDetail with explicit public error types/messages (allowlist). Make rolledBack fail closed (return false) unless the error is explicitly recognized as a pre-commit rollback/validation error.

### 15. [MEDIUM] restoreBuyerMandate lacks fresh MFA and mandate sync fan-out is non-atomic after provider mutation

- **File**: `internal/web/mandate_handlers.go` (lines `18-142`)
- **Category**: `Security & Auth / Reliability`
- **Evidence**: restoreBuyerMandate (internal/web/mandate_handlers.go:56-86) re-enables direct-debit permission on a buyer bank account with only requireAuth and requireCSRF (no requireFreshMFA). Both cancelBuyerMandate (lines 18-54) and restoreBuyerMandate mutate the external provider first and then fan out sequentially over credit requests and trade lines inside applyMandateToBuyerResources (lines 124-142) using r.Context(). Also, findBuyerMandate (line 98) collects matching credit views by ID/ProviderID without verifying view.Mandate.Provider == current.Provider.
- **Impact**: A hijacked AAL1 session (with CSRF token) can restore cancelled bank debit authority without step-up MFA. If the client disconnects or a DB write fails midway through applyMandateToBuyerResources, the provider mandate state diverges from Kredit's local credit requests and trade lines. ProviderID collisions across providers would match unrelated views in findBuyerMandate.
- **Recommendation**: Require fresh MFA (s.requireFreshMFA) in restoreBuyerMandate. Record an outbox/reconciliation task when provider mutation succeeds so partial DB fan-out failures self-heal rather than leaving stale local mandate state, and check view.Mandate.Provider == current.Provider in findBuyerMandate.

### 16. [LOW] nativeBankWebhook does not return 413 on oversize body; buyerBankEnrollment checks CSRF only for POST

- **File**: `internal/web/bank_authorization_handlers.go` (lines `23,93-102`)
- **Category**: `Security & Auth`
- **Evidence**: nativeBankWebhook (internal/web/bank_authorization_handlers.go:93-102) reads (1<<20)+1 bytes to detect oversize bodies but never checks len(raw) > 1<<20 before calling client.ParseNotice (which returns 401 invalid_event instead of 413). buyerBankEnrollment (line 23) enforces requireCSRF only when r.Method == "POST" rather than for all non-safe methods.
- **Impact**: Oversize webhook bodies return 401 instead of 413 (potentially triggering unnecessary provider retries/alerts on auth failure), and future non-GET/HEAD methods added to buyerBankEnrollment would skip CSRF protection.
- **Recommendation**: Reject len(raw) > 1<<20 with HTTP 413 before calling ParseNotice, and check r.Method != http.MethodGet && r.Method != http.MethodHead for CSRF.

### 17. [LOW] collectionWebhook leaks full Attempt object and retryCollection omits requireSupplierReady

- **File**: `internal/web/credit_collection_handlers.go` (lines `90-152`)
- **Category**: `Security & Auth / Reliability`
- **Evidence**: In internal/web/credit_collection_handlers.go:140-152, collectionWebhook returns the full internal collections.Attempt struct in the 202 JSON response to the external webhook caller. At lines 90-114, retryCollection does not call s.requireSupplierReady (unlike startCollection at line 42; note runtime.go:899 still disables CollectionEnabled when readiness lapses, mitigating actual debit execution).
- **Impact**: Echoes internal attempt metadata (obligation ID, internal state, amounts, failure details) back to external webhook senders unnecessarily, and produces inconsistent readiness errors/UX between startCollection and retryCollection.
- **Recommendation**: Return only {"received": true, "reconciliation_required": true} from collectionWebhook, and call s.requireSupplierReady in retryCollection for parity with startCollection.

### 18. [LOW] Ignored/rejected API input fields, chunked empty-body handling, unthrottled verification refresh, and 365-day receipt links

- **File**: `internal/web/credit_dispute_handlers.go` (lines `36,66,200-236`)
- **Category**: `API Contract & Security Hygiene`
- **Evidence**: openDispute/openBuyerDispute (internal/web/credit_dispute_handlers.go:36,66) accept in.CollectionEffect even though disputes.PostgresStore.Open (internal/disputes/postgres.go:68) hardcodes EffectContestedOnly. writeOffObligation (credit_dispute_handlers.go:200-236) accepts in.ApprovedBy even though operations.PostgresStore.adjust (internal/operations/postgres.go:54) always rejects non-empty approvedBy (and adjust uses context.Background()). authorizeCreditMandate (credit_handlers.go:451-470) checks r.ContentLength != 0, rejecting empty chunked bodies (ContentLength == -1). recordPayment (credit_payment_handlers.go:66) issues a 365-day unauthenticated public receipt link with no revocation mechanism. refreshBuyerVerification (buyer_handlers.go:180) has no per-business cooldown for external KYB/identity provider calls. Buyer-side credit handlers (credit_handlers.go:518,539,565) log empty orgID in auditCredit, dropping supplier-side audit correlation.
- **Impact**: Misleading API contracts cause valid-looking client requests (with CollectionEffect or ApprovedBy) to be silently ignored or rejected. Empty chunked requests fail unnecessarily. Long-lived unrevocable receipt URLs increase accidental disclosure exposure, and unthrottled verification refreshes can burn paid provider quota.
- **Recommendation**: Remove or explicitly reject unused CollectionEffect and ApprovedBy request fields, pass request context into operations.adjust, accept io.EOF for empty bodies in authorizeCreditMandate, add a per-business cooldown on refreshBuyerVerification, shorten or make revocable public receipt tokens, and clarify/fix supplier audit orgID linkage on buyer actions.

### 19. [LOW] Missing platform audit events, missing UUID validation, and silent CSV truncation

- **File**: `internal/web/customer_registration_recovery.go` (lines `23-67,106-182`)
- **Category**: `Security & Auth / Auditability`
- **Evidence**: listCustomerRegistrations (internal/web/customer_registration_recovery.go:23-67), adminChanges (internal/web/admin_workflow_handlers.go:265-284), and financialReviews (internal/web/financial_review_handlers.go:10-25) omit s.auditPlatformRead. resolveCustomerRegistration (customer_registration_recovery.go:68-182) updates app.customer_registration_attempts without inserting an immutable app.audit_events record, switches app.current_user_id to the buyer mid-transaction (lines 151-168), and ignores pathID error/UUID parsing (line 110, producing 503 instead of 400). adminHistory CSV export (admin_workflow_handlers.go:337-350) silently drops row 101 from LIMIT 101 without a truncation header and omits '|' from CSV formula neutralization.
- **Impact**: Gaps in read/write audit coverage for sensitive platform operations, misleading 503 on malformed UUID path params, buyer-attributed GUC context during operator transactions, silent CSV truncation at 100 rows, and incomplete CSV formula-injection neutralization.
- **Recommendation**: Add auditPlatformRead calls to platform read handlers and an append-only app.audit_events entry in resolveCustomerRegistration. Validate UUID format in a pathUUID helper returning 400. Add an X-Truncated header on capped CSV exports and also neutralize leading '|' and '%' characters.

### 20. [LOW] dueNow lacks OutstandingKobo cap; listOrganizationCustomers omits PermissionReadFinancial check in DB mode

- **File**: `internal/web/dashboard_handlers.go` (lines `112-137,188`)
- **Category**: `Financial & Ledger Correctness / Defense in Depth`
- **Evidence**: In internal/web/dashboard_handlers.go:113-127, dueNow sums remaining schedule amounts without capping at view.Obligation.OutstandingKobo (unlike due_worklist.go:54-56 and internal/reports/customers.go:53). In listOrganizationCustomers (lines 129-135), the PostgreSQL branch returns outstanding_kobo and overdue_kobo (as JSON strings) without gating on access.Can(membership.Role, access.PermissionReadFinancial), unlike the in-memory branch (lines 195-209, which gates on PermissionReadFinancial and returns int64). Line 188 also uses time.Now() instead of time.Now().UTC().
- **Impact**: Overdue display can temporarily exceed OutstandingKobo if schedule allocation lags. While RoleOwner is currently the only org role, adding any non-owner role would immediately expose customer financial balances via Postgres mode, and JSON consumers must handle string vs number drift between modes.
- **Recommendation**: Cap dueNow at view.Obligation.OutstandingKobo, gate financial fields in listOrganizationCustomers on PermissionReadFinancial in both Postgres and in-memory modes, standardize kobo JSON serialization, and use time.Now().UTC().

### 21. [LOW] Error-swallowing Membership lookup, non-deterministic attempt tie-break, and optional TimingMode bypass

- **File**: `internal/web/feedback_handlers.go` (lines `25-30`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: submitProductFeedback (internal/web/feedback_handlers.go:26) calls s.runtime.Organizations.Membership(input.OrganizationID, user.ID), which uses context.Background() and swallows DB errors (internal/organizations/postgres.go:213-216). In internal/web/collection_jobs.go:356-360, nextAutomaticCollection picks the latest attempt solely via RequestedAt.After(...), leaving identical timestamps non-deterministic; HandleCollectionJob (line 250) does not nil-check r.Mandates on reconcile_mandate. In internal/web/credit_handlers.go:129, omitting TimingMode skips canonical Lagos CollectionInstant validation.
- **Impact**: Transient DB errors on feedback submission return 403 organization_forbidden instead of 503. Identical attempt timestamps can cause non-deterministic scheduler decisions. Missing r.Mandates causes a panic on reconcile_mandate. Callers omitting timing_mode can bypass server-side Lagos cutoff canonicalization.
- **Recommendation**: Use s.runtime.readMembership(r.Context(), input.OrganizationID, user.ID) in submitProductFeedback. Tie-break nextAutomaticCollection by (RequestedAt, AttemptNumber, ID), nil-check r.Mandates, and always canonicalize/validate CollectionAt against Lagos rules in createCreditRequest and updateDraftCreditRequest.

## World-Class Recommendations

- Eliminate runtime interface assertions in internal/web/financial_reads.go by unifying every domain Service interface to accept context.Context and return error, removing all error-swallowing List*/Membership/IsMFAEnrolled/ListDeliveries fallbacks.
- Introduce declarative route-level authorization wrappers that bind pathUUID validation, requireOrganizationAccess/requirePlatformAccess, suspension/risk-hold/cooling-off enforcement, fresh MFA, CSRF/same-origin checks, and auditPlatformRead so handlers like consumerSales, reconcilePayments, restoreBuyerMandate, and acceptBuyerInvitation cannot drift from the security baseline.
- Make all cross-boundary side effects transactional or outbox-driven: enqueue claim_collection_rechecks atomically inside its claim transaction, drive mandate state fan-out via a durable reconciliation/outbox task, lock app.disputes FOR UPDATE on evidence inserts, and enforce app.mandate_unused_capacity on app.trade_lines via a DB trigger matching credit_requests.
- Replace keyword-blocklist error filtering (safeProblemDetail) and fail-open rolledBack() heuristics with structured typed domain errors carrying explicit HTTPStatus, Code, PublicMessage, and PreCommitRollback flags.
- Eliminate unbounded N+1 query loops in dashboard_handlers.go, due_worklist.go, credit_payment_handlers.go, and notifications.ListDeliveries by migrating to set-based SQL projections with cursor pagination (limit <= 100) backed by query-count regression tests.
- Decouple unauthenticated/CSRF rejection telemetry from synchronous PostgreSQL audit transactions (use counters and rate-limited structured logs), while enforcing strict purpose/retention allowlists, magic-byte sniffing, clean-scan checks before send/accept, and opt-in manual handoff for raw invitation URLs.

## Files Assigned

- `internal/web/admin_insight_handlers.go`
- `internal/web/admin_workflow_handlers.go`
- `internal/web/auth_handlers.go`
- `internal/web/bank_authorization_handlers.go`
- `internal/web/billing_handlers.go`
- `internal/web/business_policy_handlers.go`
- `internal/web/buyer_handlers.go`
- `internal/web/buyer_workspace_scope.go`
- `internal/web/collection_jobs.go`
- `internal/web/collection_notice_handlers.go`
- `internal/web/consumer_handlers.go`
- `internal/web/credit_collection_handlers.go`
- `internal/web/credit_dispute_handlers.go`
- `internal/web/credit_handlers.go`
- `internal/web/credit_notice_handlers.go`
- `internal/web/credit_payment_handlers.go`
- `internal/web/credit_terms_handlers.go`
- `internal/web/credit_trade_line_handlers.go`
- `internal/web/customer_registration_recovery.go`
- `internal/web/dashboard_handlers.go`
- `internal/web/dispute_document_handlers.go`
- `internal/web/distributor_import_handlers.go`
- `internal/web/document_handlers.go`
- `internal/web/document_upload_slot_handlers.go`
- `internal/web/domain_services.go`
- `internal/web/due_worklist.go`
- `internal/web/erp_handlers.go`
- `internal/web/fee_authorization_handlers.go`
- `internal/web/fee_operations_handlers.go`
- `internal/web/feedback_handlers.go`
- `internal/web/financial_reads.go`
- `internal/web/financial_review_handlers.go`
- `internal/web/http_helpers.go`
- `internal/web/mandate_handlers.go`
