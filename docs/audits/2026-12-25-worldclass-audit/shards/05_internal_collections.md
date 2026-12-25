# Audit Shard: `05_internal_collections`

- **Wave**: 1
- **Base commit**: `dfc97d6`
- **Files in shard**: 34 (6930 lines)
- **Files inspected**: 34
- **Findings**: 19 (critical: 1, high: 5, medium: 7, low: 6)

## Summary

Completed exhaustive inspection of all 34 files in internal/collections at commit dfc97d6 (excluding issues already fixed in f5c66eb..dfc97d6). Identified 1 critical, 5 high, 7 medium, and 6 low findings spanning production database role permissions (kredit_app missing EXECUTE on collection identity functions), two-connection deadlock/non-atomic commits between mutate and payments.RecordContext, out-of-order ProcessWebhook state clobbering and conflict bypasses, SignalWebhook/ProcessWebhook event deduplication poisoning and unbounded JSONB growth, ResilientProvider circuit breaker false trips on local/pre-flight errors, RetryNotSubmitted retry-budget reset, DB transactions held across outbound HTTP, generic HTTP 400/404 misclassification, hardcoded NGN reconciliation currency and skipped settled-amount verification, routing/approval/settlement-provider mismatches, non-deterministic attempt ordering, shallow slice cloning, transport/mock hardening, and test hygiene.

## Findings

### 1. [CRITICAL] Runtime role kredit_app lacks EXECUTE on collection identity lookup functions used by API paths

- **File**: `internal/collections/postgres.go` (lines `480-495`)
- **Category**: `Security & Auth / Database Permissions`
- **Evidence**: internal/collections/postgres.go:482 and :490 invoke app.collection_identity_by_attempt($1::uuid) and app.collection_identity_by_external($1) directly on e.pool from SignalWebhook (:155/:172), ProcessWebhook, Reconcile/ResolveNotReceived (:195), Retry (:212), Cancel (:224), and GetAttemptContext (:243). db/migrations/084_phase2_collection_worker_boundaries.sql:151-152 revokes EXECUTE on both functions from PUBLIC, and infra/postgres/roles.sql:176-177 grants EXECUTE only to kredit_worker—never to kredit_app. cmd/api/main.go:43 opens the API server pool as kredit_app. Integration tests in postgres_test.go and sweep_postgres_test.go:258 run as admin or SET ROLE kredit_worker, leaving kredit_app untested.
- **Impact**: Every API-server call to POST /api/v1/webhooks/collection/{provider} (internal/web/credit_collection_handlers.go:146), supplier retry/reconcile (credit_collection_handlers.go:100,126), and platform operations resolve_unknown_submission, retry_collection, and cancel_collection (internal/web/platform_operations_handlers.go:236,245) fails in production with PostgreSQL permission denied.
- **Recommendation**: Grant EXECUTE on app.collection_identity_by_attempt(UUID) and app.collection_identity_by_external(TEXT) to kredit_app in infra/postgres/roles.sql (or pass already-verified (obligationID, organizationID) from authenticated tenant handlers while keeping narrow EXECUTE grants for webhook/admin lookups), and add an integration test executing all PostgresEngine operations under SET ROLE kredit_app.

### 2. [HIGH] RetryNotSubmitted attempt allows a new idempotency key to reset AttemptNumber and bypass maxRetries

- **File**: `internal/collections/engine.go` (lines `408-426`)
- **Category**: `Financial & Ledger Correctness / Retry Budget`
- **Evidence**: Attempt.SeriesEnded (outcome.go:120-125) returns false when RetryClassification==RetryNotSubmitted. In Engine.Start (engine.go:411-426), if attempt a1 failed with a retryable bank decline (AttemptNumber=1) and retry a2 (key 'retry:'+a1.ID, AttemptNumber=2) fails with ErrNotSubmitted (NextRetryAt=t+30m), a caller invoking Start after NextRetryAt with a new key 'fresh-key' evaluates ended=false and retrying=false, passing the guard at line 414, and line 421 resets number := 1 instead of carrying forward a2.AttemptNumber=2.
- **Impact**: Whenever an ErrNotSubmitted occurs after real bank declines, callers using a new idempotency key reset AttemptNumber back to 1 and bypass maxRetries, defeating the invariant checked by TestRetryBudgetAndDelayCannotBeBypassedWithNewKeys.
- **Recommendation**: Require retrying := idempotencyKey == 'retry:'+latest.ID when latest.RetryClassification==RetryNotSubmitted (just like normal retryable failures), or carry forward latest.AttemptNumber when superseding a RetryNotSubmitted attempt so only SeriesEnded, a new mandate, or newly due debt resets AttemptNumber to 1.

### 3. [HIGH] SignalWebhook and ProcessWebhook share one unnamespaced, unbounded events deduplication set

- **File**: `internal/collections/engine.go` (lines `488, 507, 563, 573, 587, 601, 651, 666`)
- **Category**: `Reliability & Concurrency / Webhook Deduplication`
- **Evidence**: SignalWebhook (engine.go:488) writes event.EventID to the exact same e.events map that ProcessWebhook (engine.go:507) uses to skip already-processed financial events, even though SignalWebhook intentionally makes no financial, identity, or settlement updates. e.events is keyed only by raw event.EventID (not scoped by provider or attemptID). In PostgresEngine, persistedCollection.Events (postgres.go:268, 298-315, 404-411) serializes every event ID ever observed—including every Reconcile SHA-256 digest (engine.go:727), every SignalWebhook ID, and synthetic 'provider-event-<id>' IDs generated during reserveProvider (engine.go:449)—into a single JSONB blob rewritten on every mutate.
- **Impact**: Any event ID previously received via SignalWebhook causes a subsequent ProcessWebhook call with that ID to be silently dropped without recording payment or failure state. Cross-provider/cross-attempt event ID reuse collides in the in-memory Engine (and across attempts on one obligation in PostgresEngine). Unbounded Events growth causes escalating JSONB/WAL/memory overhead on every obligation mutation.
- **Recommendation**: Maintain separate deduplication sets for signal callbacks vs processed financial events, namespace keys by (provider, event_id) (or (provider, attempt_id, event_id)), and persist deduplication keys in an indexed table (such as app.collection_provider_events with UNIQUE(provider, event_id)) instead of an unbounded JSONB array inside app.collection_aggregate_snapshots.

### 4. [HIGH] Out-of-order ProcessWebhook events erase reversed/settled state and bypass terminal conflict checks

- **File**: `internal/collections/engine.go` (lines `532-591, 638-639, 656-666`)
- **Category**: `Financial & Ledger Correctness / Webhook Ordering`
- **Evidence**: (1) engine.go:532-549: when attempt.SettlementState is ProviderReversed (or ProviderSettled) while attempt.State is still unresolved (PENDING/SUBMITTED/UNKNOWN), a later event with State==ProviderSucceeded or ProviderPartial blanks event.SettlementState and event.SettlementReference (:533-534, :542-543) and falls through to lines 638-639, unconditionally assigning attempt.SettlementState = event.SettlementState and attempt.SettlementReference = event.SettlementReference—erasing 'reversed'/'settled' and the reference to ''. (2) engine.go:560-567 handles ProviderSettled/ProviderSettlementPending/ProviderReversed BEFORE the AttemptCancelled (:568-577) and AttemptSucceeded/AttemptPartial/AttemptFailed (:578-591) conflict checks and without checking event.SucceededAmountKobo: a settled event with SucceededAmountKobo>0 on a cancelled/failed attempt or mismatched amount on a succeeded attempt silently succeeds. (3) engine.go:562 and :585 unconditionally overwrite attempt.SettlementReference even when event.SettlementReference is ''. (4) engine.go:536 and :545 return early without marking e.events[event.EventID]=true. (5) ProviderFailed (:656-666) never persists a non-empty event.ProviderCollectionID.
- **Impact**: Erasing settlement_state='reversed' removes the provider_reversal discrepancy (db/migrations/219_payment_evidence_and_commitments.sql:79), causes payments.Reverse to fail with ErrCollectionNotReversed, and re-enables automatic collection (internal/web/collection_jobs.go:359) for a debt whose payment the bank returned. Bypassing conflict checks silently masks post-cancellation or mismatched-amount settlements, and losing ProviderCollectionID on failed lookups hurts audit/dispute correlation.
- **Recommendation**: Never downgrade or blank existing SettlementState/SettlementReference (treat reversed as terminal, never regress settled to settlement_pending or '', and only overwrite SettlementReference when non-empty). Evaluate AttemptCancelled, AttemptFailed, and SucceededAmountKobo conflict checks before applying settlement-only state transitions, record e.events[event.EventID]=true on ignored out-of-order settlement events, and persist non-empty event.ProviderCollectionID in the ProviderFailed branch.

### 5. [HIGH] Two-connection pool deadlock and non-atomic split-brain commit between mutate and payments.RecordContext

- **File**: `internal/collections/engine.go` (lines `623-635`)
- **Category**: `Financial & Ledger Correctness / Concurrency`
- **Evidence**: PostgresEngine.mutate (postgres.go:323) begins tx (connection #1) and holds pg_try_advisory_xact_lock(hashtextextended($1,73421)) (:349). Inside mutate, Engine.ProcessWebhook (engine.go:631) calls e.payments.RecordContext(ctx, ...), which calls s.pool.Begin(ctx) (internal/payments/postgres.go:46, connection #2) and commits independently (:54) before mutate writes app.collection_aggregate_snapshots (:409), runs syncCollectionTx (:412), and commits tx1 (:434).
- **Impact**: (1) Pool exhaustion deadlock whenever MaxConns==1 or concurrent collection mutations equal pool.MaxConns, because every caller holds connection #1 and waits for connection #2. (2) Split-brain state if tx1 fails/rolls back after tx2 commits (DB error, syncCollectionTx failure, context cancel, crash): payment, ledger postings, fees, schedule allocations, and payment.recognized outbox event are permanently committed while the attempt remains PENDING/SUBMITTED/UNKNOWN and the reservation remains PROCESSING, creating collection_payment discrepancies until reconciled.
- **Recommendation**: Add a transaction-scoped payment hook (leveraging the existing payments.PostgresStore.RecordTx at internal/payments/postgres.go:72) so PostgresEngine.ProcessWebhook records the payment, ledger postings, fees, snapshot, attempt row, reservation release, and outbox events inside the single mutate transaction on one database connection.

### 6. [HIGH] ResilientProvider trips circuit breaker on ErrNotSubmitted, caller cancellations, and ApprovedAdapter local errors

- **File**: `internal/collections/resilient.go` (lines `87-98, 116-134, 181-188, 231-254`)
- **Category**: `Reliability & Availability / Circuit Breaker`
- **Evidence**: ResilientProvider.Submit (resilient.go:93) calls p.failure(generation, err) on every error from p.inner.Submit, including ErrNotSubmitted returned by ApprovedAdapter.gate (adapter.go:87, e.g., pilot limit exceeded or disabled approval) and by provider pre-flight checks (flutterwave.go:226-239, monnify.go:292, mono.go:244, paystack.go:169), as well as caller context.Canceled. ResilientProvider.Cancel (resilient.go:129) likewise counts ApprovedAdapter's local policy error ('collection cancellation is not approved', adapter.go:99) as a transport failure. In ResilientProvider.GetByReference (resilient.go:232-250), the guard against missing ReferenceLookupProvider is bypassed whenever ApprovedAdapter is wrapped inside ResilientProvider (the exact production wiring in internal/web/runtime.go:855,870), because ApprovedAdapter itself implements GetByReference (adapter.go:139) and returns 'provider reference lookup is unavailable' (:149) for empty CollectionReference, triggering p.lookupFailure -> p.failure. Also allow() sets halfOpenProbe=true (:185) without a defer cleanup if p.inner panics.
- **Impact**: Three obligations exceeding PilotLimitKobo, three misconfigured seller splits or expired mandates, three cancelled HTTP requests, three unapproved cancellations, or three reference lookups lacking CollectionReference open the circuit breaker and halt collections for every buyer on that provider. A panic inside p.inner during a half-open probe permanently wedges the breaker open.
- **Recommendation**: Exclude errors.Is(err, ErrNotSubmitted), caller-initiated context.Canceled, and typed local approval/capability errors from p.failure(). Unwrap wrappers (or add a capability check) before deciding whether ReferenceLookupProvider is supported in GetByReference. Clear halfOpenProbe in a defer guard on panic before re-panicking (or record a failure).

### 7. [MEDIUM] ApprovedAdapter.gate checks only CapabilityOneTime on Submit and omits Health forwarding

- **File**: `internal/collections/adapter.go` (lines `23-39, 85-90, 117-137`)
- **Category**: `Security & Auth / Approval Gate`
- **Evidence**: ApprovedAdapter.gate (adapter.go:130) checks only a.approval.Allows(CapabilityOneTime) for every Submit call, ignoring CapabilityRecurring and CapabilityVariable even though mandate-based recurring/variable debits flow through Submit (and runtime.go:854 only lists CapabilityOneTime, CapabilitySettlement, CapabilityReversal). ApprovedAdapter also does not implement Health() HealthStatus when wrapping a HealthProvider. ApprovalRecord.Valid (:23-39) does not verify AllowedCapabilities entries are known constants or support approval expiry.
- **Impact**: An approval limited to CapabilityOneTime (excluding CapabilityRecurring/CapabilityVariable) still authorizes recurring variable-amount mandate debits, while an approval scoped strictly to CapabilityRecurring is blocked. Stacking ApprovedAdapter outside a HealthProvider hides open circuit state from routing and eligibility.
- **Recommendation**: Check required capabilities based on the request (e.g., CapabilityRecurring/CapabilityVariable when MandateReference is set), align AllowedCapabilities in runtime.go:854, forward Health() when a.inner implements HealthProvider, and validate AllowedCapabilities entries against known constants (plus optional approval expiry).

### 8. [MEDIUM] Engine.eligibilityForSnapshot duplicates routing policy and omits requireApproval and currency checks

- **File**: `internal/collections/engine.go` (lines `245-278`)
- **Category**: `Security & Policy Enforcement / Architecture Drift`
- **Evidence**: routing.go:126-128 claims evaluateCandidate is the single place routing policy lives for both Registry and Engine so eligibility cannot diverge. However, Engine.eligibilityForSnapshot (engine.go:254-277) never calls evaluateCandidate; it only checks approvalOf(entry.provider) (ignoring e.requireApproval when a provider carries no approval record), Health().State==CircuitOpen, and ValidatePolicy—silently omitting capabilities.SupportsCurrency(snapshot.Currency) and required debit capability checks.
- **Impact**: With SetRequireApproval(true), an unwrapped provider without an ApprovalRecord is refused by SelectProvider/ResolveMandateProvider yet passes Eligibility and Start. An obligation whose currency is unsupported by its mandate's provider also passes Eligibility and Start until rejected externally.
- **Recommendation**: Delegate provider evaluation in eligibilityForSnapshot to evaluateCandidate (passing e.requireApproval and Currency: snapshot.Currency, leaving amount bounds/capping handled explicitly afterward) so Registry and Engine enforce identical policy.

### 9. [MEDIUM] Reconcile hardcodes Currency 'NGN' and skips amount check on settled/settlement_pending responses

- **File**: `internal/collections/engine.go` (lines `706-708, 722-724`)
- **Category**: `Financial & Ledger Correctness / Multi-Currency & Settlement`
- **Evidence**: Engine.Reconcile (engine.go:707) hardcodes Currency: 'NGN' in the ReferenceLookupProvider request because Attempt does not persist Currency; WebhookProvider.GetByReference (webhook_provider.go:85) rejects mismatched Currency. Line 722 checks saved.SucceededAmountKobo>0 with short-circuit exclusions response.State!=ProviderSettled && response.State!=ProviderSettlementPending && response.State!=ProviderReversed, so a settled or settlement_pending response carrying a different SucceededAmountKobo (e.g., 50,000 vs recorded 100,000) bypasses ErrPaymentNotConfirmed.
- **Impact**: Non-NGN obligations cannot reconcile via GetByReference. Settled/pending-settlement lookup responses with wrong SucceededAmountKobo silently confirm settlement without raising ErrPaymentNotConfirmed.
- **Recommendation**: Persist Currency on Attempt (defaulting to 'NGN' only for legacy rows lacking it), and verify response.SucceededAmountKobo==0 || response.SucceededAmountKobo==saved.SucceededAmountKobo (or strict equality when present) for ProviderSettled and ProviderSettlementPending responses in Reconcile.

### 10. [MEDIUM] latestAttemptLocked breaks RequestedAt ties via randomized Go map iteration order

- **File**: `internal/collections/outcome.go` (lines `108-116`)
- **Category**: `Reliability & Determinism / Financial Correctness`
- **Evidence**: latestAttemptLocked (outcome.go:108-116) iterates over the Go map e.attempts and updates latest only when attempt.RequestedAt.After(latest.RequestedAt), leaving equal-timestamp ties dependent on randomized map iteration order.
- **Impact**: When two attempts share the same RequestedAt (microsecond truncation, coarse clock, NTP step, or fixed clock), seriesExhausted (:130), Start's retry/series check (engine.go:408-417), and AttemptNumber sequencing (engine.go:421-426) become non-deterministic and can select an older attempt.
- **Recommendation**: Break RequestedAt ties deterministically by AttemptNumber, then FinalAt, then lexicographic ID (and mirror the same tie-break in internal/web/collection_jobs.go:362).

### 11. [MEDIUM] ResponseError misclassifies generic HTTP 400/404 'not found' errors as missing debit records

- **File**: `internal/collections/outcome.go` (lines `55-89`)
- **Category**: `Financial & Ledger Correctness / Double-Debit Risk`
- **Evidence**: ResponseError (outcome.go:55-80) sets missing=true whenever an HTTP 400 or 404 JSON body's message, responseMessage, detail, error, or code contains bare 'not found', 'no transaction was found', or 'could not find', without verifying the missing entity is actually a debit/transaction/collection. CollectionLookupError (:84-89) converts ErrRecordMissing to ErrCollectionNotFound.
- **Impact**: HTTP 400/404 responses such as 'Mandate not found', 'Customer not found', 'Account not found', 'Endpoint not found', or 'Route not found' during a reference lookup are misclassified as ErrCollectionNotFound. After NotReceivedAfter (24h), ResolveNotReceived (engine.go:676-688) can release a reservation for an actually-sent debit (risking double-debit), and ResilientProvider.lookupFailure (resilient.go:208-211) treats the error as healthy and closes an open circuit.
- **Recommendation**: Restrict ErrRecordMissing classification to explicit debit/transaction/collection-not-found phrases (or provider-specific structured error codes from each adapter), and reject messages referencing mandate, customer, authorization, account, endpoint, route, url, api, key, or resource.

### 12. [MEDIUM] Reconcile, ResolveNotReceived, and Cancel hold DB transactions and locks during outbound HTTP calls

- **File**: `internal/collections/postgres.go` (lines `152, 191-238, 317-435`)
- **Category**: `Reliability & Concurrency / Transaction Boundaries`
- **Evidence**: Unlike submitPrepared (postgres.go:108-153), which commits the reservation before calling provider.Submit, PostgresEngine.resolve (used by Reconcile and ResolveNotReceived, :191-210) and Cancel (:222-238) run local.Reconcile, local.ResolveNotReceived, and local.Cancel inside e.mutate, holding an open PostgreSQL transaction, pool connection, and advisory lock across outbound HTTP calls (20s timeout per request in WebhookProvider). Additionally, submitPrepared (:152) and Cancel (:234) pass the caller's cancellable ctx rather than a bounded context.WithoutCancel(ctx) when persisting confirmed provider outcomes, unlike the ErrNotSubmitted release path (:133-134).
- **Impact**: Slow or unresponsive providers exhaust database pool connections and trigger idle-in-transaction timeouts. If a transaction or client context cancels right after provider.Cancel confirms reversal or provider.Submit returns a debit result, the database rolls back while the provider has already acted, leaving reservations stuck PROCESSING until reconciled.
- **Recommendation**: Refactor Reconcile, ResolveNotReceived, and Cancel into the same prepare -> outbound HTTP (no DB tx held) -> persist pattern as submitPrepared, and persist confirmed provider responses using a bounded context.WithoutCancel(ctx) timeout (e.g., 15s).

### 13. [MEDIUM] freezeSettlementRoute does not match settlement_provider to the mandate's collection provider

- **File**: `internal/collections/settlement_route.go` (lines `32-39`)
- **Category**: `Financial & Ledger Correctness / Multi-Provider Routing`
- **Evidence**: freezeSettlementRoute (settlement_route.go:32-39) selects p.settlement_provider, r.connection_identity, and p.settlement_provider_reference purely by obligation ID and verified profile state—it does not verify p.settlement_provider matches the mandate's debiting provider. PostgresEngine.mutate (postgres.go:382) then resolves capabilities via e.base.activeRegistration(route.Provider) instead of the debiting provider to set route.Method='provider_split'.
- **Impact**: When multiple providers exist or a seller migrates their verified settlement bank while older mandates remain pinned to the prior provider, debits can either fail pre-flight with ErrNotSubmitted on mono.go:244 (which also trips ResilientProvider's circuit breaker) or forward another provider's destination account ID inside WebhookProvider.Submit.
- **Recommendation**: Pass the debiting provider name into settlementRouteLoader/freezeSettlementRoute, evaluate ProviderSplit capabilities on the debiting provider, and either fall back to reviewed_transfer or refuse collection whenever route.Provider != debitingProvider.

### 14. [LOW] NUL-delimited byKey map key can collide in-memory and its test passes for the wrong reason

- **File**: `internal/collections/engine.go` (lines `357-362`)
- **Category**: `Security / Idempotency & Test Correctness`
- **Evidence**: e.byKey keys entries by obligationID + '\x00' + idempotencyKey (engine.go:357, postgres.go:288,295) without rejecting '\x00' in obligationID or idempotencyKey (mitigated in PostgresEngine by UUID obligation IDs and per-obligation snapshots, but reachable in the in-memory Engine). Moreover, TestCollectionRejectsKeyReuseForAnotherObligation (engine_test.go:60-68) passes only because testEngine's snapshot closure ignores the obligation ID and returns obl-1 with OutstandingKobo==0 (triggering no_outstanding_balance), never exercising the out.ObligationID != obligationID guard at engine.go:360.
- **Impact**: In-memory Engine allows delimiter collision when keys contain NUL bytes, and the regression test provides false confidence for cross-obligation idempotency isolation.
- **Recommendation**: Replace the string concatenation key with a typed struct map key (struct{ obligationID, key string }), reject control characters including '\x00' in idempotencyKey, and fix TestCollectionRejectsKeyReuseForAnotherObligation to use a per-obligation snapshot map.

### 15. [LOW] cloneAttempt shallow-copies SettlementRoute.BaseFees slice

- **File**: `internal/collections/engine.go` (lines `835-841`)
- **Category**: `Concurrency & Data Integrity`
- **Evidence**: cloneAttempt (engine.go:835-841) copies *v.SettlementRoute by value without cloning its BaseFees slice ([]billing.SplitFee), unlike adapter.go:59,78 which uses slices.Clone on AllowedCapabilities.
- **Impact**: Callers inspecting or mutating attempt.SettlementRoute.BaseFees share the engine's internal slice backing array, risking mutation of frozen settlement fee metadata and data races under concurrent access.
- **Recommendation**: Clone the slice with route.BaseFees = slices.Clone(route.BaseFees) inside cloneAttempt.

### 16. [LOW] Dead OptimizeCollectionWindow ignores Nigerian public holidays; minor test hygiene gaps

- **File**: `internal/collections/engine.go` (lines `843-871`)
- **Category**: `Maintainability / Test Hygiene`
- **Evidence**: OptimizeCollectionWindow (engine.go:847-871) is unreferenced outside engine_test.go:324-345 and skips only Saturday/Sunday without modeling Nigerian public holidays. In fee_recovery_test.go:99, the UPDATE statement concatenates f.organization directly into SQL instead of using a bound parameter. In postgres_test.go:83, financialFixture inserts rows without registering t.Cleanup deletion (unlike TestPostgresCollectionIsRestartSafeAndFinanciallyIdempotent).
- **Impact**: Dead scheduling helper risks misleading future callers about Nigerian banking days; minor test-hygiene/SQL-parameterization gaps in test files.
- **Recommendation**: Either remove OptimizeCollectionWindow or wire it into the scheduler backed by a maintained Nigerian banking-holiday calendar; parameterize the SQL in fee_recovery_test.go:99 and register cleanup hooks in financialFixture.

### 17. [LOW] Contextless PostgresEngine methods fail (ListAttempts swallows error) and MaxRetries lacks >0 guard

- **File**: `internal/collections/postgres.go` (lines `48-50, 257-263, 333-341, 392, 459, 562-564`)
- **Category**: `Reliability / API Contract`
- **Evidence**: PostgresEngine.Eligibility (:48-50), ListAttempts (:257-263), and ReadAttempts (:562-564) call context.Background() without tenant context, so db.SetObligationContext always rejects them. ListAttempts swallows the error and silently returns []Attempt{}. Additionally, postgres.go:392 and :459 assign local.maxRetries = int(policy.Values.MaxRetries) without SetMaxRetries's >0 guard, and :333 skips policy.Values.NoticeHours when e.noticeMinimum==0.
- **Impact**: Direct callers of Service.ListAttempts on PostgresEngine silently get an empty history instead of an error; a zero policy.Values.MaxRetries would disable retry caps (SeriesEnded(0) returns false for attempt counts).
- **Recommendation**: Remove or deprecate contextless Service methods in favor of explicit context-accepting signatures (never swallow load errors in ListAttempts), and guard policy.Values.MaxRetries>0 (or fail closed when <=0).

### 18. [LOW] MockProvider.VerifyWebhook fails open on empty secret and uses collision-prone UnixNano IDs

- **File**: `internal/collections/provider.go` (lines `189-192, 223-229`)
- **Category**: `Security / Fail-Open Default`
- **Evidence**: MockProvider.VerifyWebhook (provider.go:223-229) returns event.Signature=='' when len(p.secret)==0. MockProvider.Submit (:189,192) builds IDs with fmt.Sprint(p.now().UnixNano()), which can collide under coarse or fixed clocks.
- **Impact**: If a dev/staging caller accidentally passes an empty secret to NewMockProvider, unsigned webhooks pass verification (fail-open). Fast or fixed clocks in tests/dev produce duplicate ProviderCollectionIDs across distinct attempts.
- **Recommendation**: Return false in MockProvider.VerifyWebhook when len(p.secret)==0 and append a mutex-guarded monotonic counter to generated mock collection IDs.

### 19. [LOW] NewWebhookProvider permits plaintext HTTP endpoints and VerifyWebhook lacks empty-secret guard

- **File**: `internal/collections/webhook_provider.go` (lines `29-37, 108-110`)
- **Category**: `Security & Transport Hardening`
- **Evidence**: NewWebhookProvider (webhook_provider.go:31) accepts both https and plaintext http connector URLs, even though request (:122) sends Authorization: Bearer <token>, buyer IDs, mandate references, and debit instructions (only production config.validateProductionURL enforces https). VerifyWebhook (:108-110) checks event.Signature!='' without verifying p.secret!=''.
- **Impact**: Non-production or direct callers can transmit bearer credentials and financial instructions over plaintext HTTP; a struct-literal WebhookProvider with an empty secret verifies HMACs keyed with ''.
- **Recommendation**: Require https in NewWebhookProvider (providing an explicit test-only option/constructor for httptest servers), consider private/link-local/metadata IP blocking via DialContext if URLs can ever be admin-configured, and add p.secret!='' to VerifyWebhook.

## World-Class Recommendations

- Unify PostgresEngine mutations with payments.PostgresStore.RecordTx and normalized app.collection_provider_events deduplication so every state transition, payment, ledger journal, fee accrual, outbox notification, and webhook dedup record commits atomically on one database connection with bounded row/snapshot size.
- Separate external network I/O from database transactions across every PostgresEngine lifecycle method (Start, Retry, Reconcile, ResolveNotReceived, Cancel) using an explicit claim -> provider call -> finalize state machine with bounded context.WithoutCancel persistence for confirmed bank outcomes.
- Introduce typed domain errors for provider interactions (ErrNotSubmitted, ErrNotApproved, ErrCapabilityUnsupported, ErrDebitNotFound vs ErrRecordMissing) so ResilientProvider only counts genuine transport/5xx outages toward circuit health, and expose per-provider breaker/approval metrics and alerts.
- Model webhook/reconciliation state transitions as an explicit, table-driven monotonic state machine (covering pending -> submitted -> unknown -> succeeded/partial/failed/cancelled and settlement_pending -> settled -> reversed) with property-based/permutation tests over all out-of-order and duplicate event sequences.
- Add explicit json struct tags and wire-contract stability tests for Request, Response, and GetByReference payloads alongside webhook_format_test.go so connector contracts cannot drift silently during refactors.
- Add a full kredit_app role integration suite covering every HTTP-facing PostgresEngine method (GetAttemptContext, SignalWebhook, Retry, Reconcile, ResolveNotReceived, Cancel) and multi-provider/multi-currency settlement-route mismatch cases, plus go test -race coverage of concurrent cloneAttempt/Engine/ResilientProvider paths.
- Run an automated reconciliation sweep verifying app.collection_aggregate_snapshots stays strictly consistent with normalized app.collection_attempts, app.collection_reservations, app.payments, and app.collection_settlement_routes, or retire the redundant JSONB aggregate snapshot once normalized tables carry the invariants directly.

## Files Assigned

- `internal/collections/adapter.go`
- `internal/collections/adapter_test.go`
- `internal/collections/admin_workflows_postgres_test.go`
- `internal/collections/audit_complete_json_test.go`
- `internal/collections/audit_regression_test.go`
- `internal/collections/billing_postgres_test.go`
- `internal/collections/circuit_context_test.go`
- `internal/collections/completion_postgres_test.go`
- `internal/collections/engine.go`
- `internal/collections/engine_test.go`
- `internal/collections/fee_launch_test.go`
- `internal/collections/fee_policy_postgres_test.go`
- `internal/collections/fee_recovery_test.go`
- `internal/collections/financial_audit_postgres_test.go`
- `internal/collections/outcome.go`
- `internal/collections/outcome_postgres_test.go`
- `internal/collections/outcome_test.go`
- `internal/collections/policy.go`
- `internal/collections/policy_postgres_test.go`
- `internal/collections/postgres.go`
- `internal/collections/postgres_test.go`
- `internal/collections/provider.go`
- `internal/collections/provider_contract_test.go`
- `internal/collections/recheck_postgres_test.go`
- `internal/collections/registry.go`
- `internal/collections/resilient.go`
- `internal/collections/resilient_test.go`
- `internal/collections/routing.go`
- `internal/collections/routing_test.go`
- `internal/collections/settlement_postgres_test.go`
- `internal/collections/settlement_route.go`
- `internal/collections/sweep_postgres_test.go`
- `internal/collections/webhook_format_test.go`
- `internal/collections/webhook_provider.go`
