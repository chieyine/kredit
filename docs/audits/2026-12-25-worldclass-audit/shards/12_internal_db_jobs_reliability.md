# Audit Shard: `12_internal_db_jobs_reliability`

- **Wave**: 3
- **Base commit**: `dfc97d6`
- **Files in shard**: 58 (6946 lines)
- **Files inspected**: 58
- **Findings**: 18 (critical: 0, high: 5, medium: 9, low: 4)

## Summary

Exhaustively audited all 58 files across billing, db, erp, idempotency, jobs, outbox, and referrals (plus cross-checked supporting migrations, roles.sql, ledger callers, and worker wiring at commit dfc97d6). Found 0 critical, 5 high, 9 medium, and 4 low concrete, verified issues. The codebase demonstrates strong foundational engineering (strict RLS enforcement tests, startup runtime role/timeout verification, write-once idempotency, advisory-locked outbox fencing, integer-exact JSON decoding, and comprehensive fixes already landed in f5c66eb..dfc97d6). The highest-leverage risks concentrate in: (1) outbound provider HTTP calls inside open DB transactions holding FOR UPDATE locks and nested transactions in FeeService.Notice; (2) DeadLetterHandler log redaction, cancelled-context persistence, and unpurged raw payload storage; (3) ReviewDebit('not_received') permitting closure on arbitrary provider errors; (4) River's default 1m JobTimeout conflicting with the 2m webhook budget and 43 workers vs default 20-connection pool; and (5) poison-pill head-of-line starvation, outbox N+1/backoff bypass, and fee state lifecycle inconsistencies.

## Findings

### 1. [HIGH] Outbound HTTPS provider calls execute inside open DB transactions holding FOR UPDATE locks

- **File**: `internal/billing/authorized.go` (lines `211-255, 394-415, 485-503, 530-550`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: External HTTP provider calls execute inside open PostgreSQL transactions holding FOR UPDATE row locks and authority locks: internal/billing/authorized.go lines 230 & 252 (Review holds FOR UPDATE on fee_authorizations and LockPlatformAuthority), line 409 (issueAndCollect holds FOR UPDATE on fee_authorizations), line 495 (reconcile holds FOR UPDATE OF d on fee_debits), line 544 (Resume holds FOR UPDATE on fee_authorizations and lockFeeOwner); internal/billing/bank.go lines 185 & 213 (ReviewDebit holds FOR UPDATE OF d and LockPlatformAuthority). Meanwhile internal/db/runtime_guards.go:38 sets idle_in_transaction_session_timeout to 30000ms and internal/billing/connector.go:32 sets HTTP timeout to 25s.
- **Impact**: Slow or stalled provider responses block concurrent API requests, pauses, and admin operations behind row/authority locks for up to 25s (exceeding lock_timeout of 5s for waiters), exhaust the DB pool under load, and risk PostgreSQL killing the session at idle_in_transaction_session_timeout (30s) before local state is saved after a provider call.
- **Recommendation**: Split each workflow into three phases: (1) short tx to lock/validate and read immutable parameters (or transition to a pending/checking state), then commit/rollback; (2) perform the outbound HTTP call with no open DB transaction; (3) short tx to re-verify row state/version (optimistic guard) and commit the result. Apply the same split to internal/billing/bank.go:173-216.

### 2. [HIGH] FeeService.Notice holds a nested DB transaction across HTTP reconcile and marks review_required too late

- **File**: `internal/billing/authorized.go` (lines `572-604`)
- **Category**: `Financial Correctness & Concurrency`
- **Evidence**: In internal/billing/authorized.go:572-604, FeeService.Notice starts tx (line 572), keeps it open while calling s.reconcile(ctx, org, *debit) (line 585), which opens a second transaction and performs an outbound HTTPS call (ReadFeeDebit, 25s timeout in connector.go:32). Only after s.reconcile commits independently does Notice execute UPDATE app.fee_debits SET review_required=true WHERE id=$1::uuid (line 596).
- **Impact**: 1) If s.reconcile fails during a dispute or reversal webhook (e.g., provider outage), Notice returns early and rolls back tx without setting review_required=true, leaving a disputed debit eligible for new debits, manual receipts, and DSA commissions (app.dsa_facts filters NOT d.review_required). 2) If s.reconcile succeeds, it commits state='succeeded' before review_required=true is committed, creating a race window. 3) Holding an outer DB connection while acquiring a second connection inside reconcile causes self-deadlock/pool exhaustion under concurrent webhook deliveries.
- **Recommendation**: Validate the authorization and commit review_required=true (scoped with AND organization_id=$2::uuid) in its own short transaction first, release the connection, then call s.reconcile without holding an outer transaction. Append the notification outbox event in a final short transaction or inside the appropriate committed state transition.

### 3. [HIGH] ReviewDebit('not_received') marks pending debits failed on any provider error, risking double debit

- **File**: `internal/billing/bank.go` (lines `167-199`)
- **Category**: `Financial Correctness`
- **Evidence**: In internal/billing/bank.go:185-198, ReviewDebit with action=="not_received" calls p.ReadFeeDebit and only rejects closure when answer == nil. Any non-nil error (provider timeout, 502/503, HTML 404, malformed JSON, or network error) lets the handler update app.fee_debits SET state='failed' and emit FeeDebitfailed, recording provider_confirmed_absence as false only in audit metadata (line 192).
- **Impact**: During a transient provider outage or proxy failure after 24 hours, a pending debit that the provider actually settled can be closed as failed. The invoice then becomes payable by bank transfer, exposing the seller to double debit (bank transfer plus settled authorized debit) and ledger/commission drift.
- **Recommendation**: When errors.Is(answer, ErrDebitNotFound) is false, require explicit dual-control / break-glass confirmation (or separate override action with a mandatory written-confirmation document ID and secondary reviewer) rather than allowing single-step closure on arbitrary network/5xx errors.

### 4. [HIGH] River default 1m JobTimeout truncates 2m webhook budget and 43 workers oversubscribe default 20-conn pool

- **File**: `internal/jobs/client.go` (lines `437, 516-530`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: In internal/jobs/client.go:516-530, NewClientWithHandlers configures River queues totaling 43 concurrent workers (1+8+12+4+12+4+2) without setting river.Config.JobTimeout. River v0.22.0 applies JobTimeoutDefault = 1 * time.Minute (river@v0.22.0/client.go:46,386), silently capping ProviderWebhookWorker's context.WithTimeout(ctx, 2*time.Minute) at line 437. Meanwhile internal/db/postgres.go:46 defaults DATABASE_MAX_CONNS to 20.
- **Impact**: Slow webhook reconciliations are abruptly cancelled at 60s instead of the intended 120s, causing avoidable retries and webhook inbox churn. Under burst load, 43 concurrent workers plus River internal pollers/leader and the periodic outbox loop contend for a default pool of 20 connections, triggering acquire timeouts and cascading job failures.
- **Recommendation**: Set JobTimeout explicitly on river.Config (e.g., 3 * time.Minute) so it exceeds ProviderWebhookWorker's 2m budget while remaining inside the 5m inbox lease, and either size DATABASE_MAX_CONNS above total worker concurrency plus River/scheduler overhead in worker startup or lower queue MaxWorkers to match the pool budget.

### 5. [HIGH] DeadLetterHandler logs unredacted errors, drops dead letters on cancelled contexts, and misses cancelled security events

- **File**: `internal/jobs/dead_letter.go` (lines `24-39`)
- **Category**: `Security & Reliability`
- **Evidence**: In internal/jobs/dead_letter.go:24-39, HandleError executes h.pool.Exec(ctx, ...) with the job context (line 26), gates dead-lettering on job.Attempt >= job.MaxAttempts (line 25), stores raw string(job.EncodedArgs) into app.job_dead_letters (which uses current_user IN ('kredit_app','kredit_worker') without tenant RLS or retention purge in db/migrations/019_runtime_role_policies.sql:13-14 and 220_access_and_privacy_boundaries.sql:80-85), and logs raw err without logging.Redact at line 32 (even though line 26 redacts err for DB storage). HandlePanic (line 38) routes panicVal and stack trace through the same unredacted logger path.
- **Impact**: 1) Secrets, tokens, BVN/account numbers, or credential URLs in job errors or panic payloads can leak unredacted into application logs. 2) Terminal failures caused by DeadlineExceeded or shutdown cancellation fail to persist to app.job_dead_letters because ctx is already cancelled. 3) Security/integrity cancellations via river.JobCancel (e.g., invalid webhook signature or reused event_id with altered payload in jobs/client.go:397,417) occur before MaxAttempts and are never dead-lettered. 4) Unpurged raw webhook/job arguments accumulate cross-tenant data indefinitely in app.job_dead_letters.
- **Recommendation**: Use context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second) for dead-letter persistence; redact err via logging.Redact before calling h.logger.Error; persist cancelled jobs that signal integrity/signature anomalies (or log/alert to a separate security audit sink); scrub/minimize or apply retention purging to app.job_dead_letters.encoded_args.

### 6. [MEDIUM] Inconsistent app.fees.state updates across debit reconciliation/reversal and app-clock 24h check

- **File**: `internal/billing/authorized.go` (lines `495-521`)
- **Category**: `Financial Correctness`
- **Evidence**: internal/billing/invoices.go:355-359 sets app.fees.state='paid', paid_at=$2 when a bank-transfer receipt settles v.Outstanding. However, internal/billing/authorized.go:510-521 (reconcile) sets app.fee_debits.state='succeeded' and posts PostFeeProviderDebitTx without ever updating app.fees.state='paid' when the debit pays off the invoice. Conversely, reversing a debit in internal/billing/bank.go:245 does not restore previously marked 'paid' fees back to 'accrued'. Also authorized.go:496 compares time.Since(created) >= debitNotReceivedAfter using app-server clock against DB created_at (unlike bank.go:174 which uses DB now()).
- **Impact**: app.fees.state is inconsistent across payment methods: fees paid in full via authorized debit remain 'accrued' and remain eligible for fee waivers in internal/operations/postgres.go:271 (which only blocks on pending debits, not succeeded ones), creating accidental credit/refund liabilities; reversed debits leave fees stuck in 'paid'. App-vs-DB clock skew can also mark a debit failed prematurely before 24h on DB time if the provider returns ErrDebitNotFound.
- **Recommendation**: Drive app.fees.state transitions consistently from the computed invoice balance (under the fee-invoice advisory lock) for both RecordReceipt and reconcile, and revert 'paid' fees back to 'accrued' when a debit reversal reopens an invoice balance. Replace time.Since(created) >= debitNotReceivedAfter with a SQL expression (d.created_at <= now() - $3::interval) matching bank.go:174.

### 7. [MEDIUM] Cross-org duplicate bank_reference slips past RLS pre-check and leaks raw SQLSTATE 23505 error

- **File**: `internal/billing/bank.go` (lines `112-118`)
- **Category**: `Security & Error Handling`
- **Evidence**: app.fee_bank_receipts.bank_reference (db/migrations/142_fee_bank_reconciliation.sql:4) and app.fee_invoice_receipts.bank_reference (db/migrations/135_fee_billing.sql:36) are globally UNIQUE, while both tables enforce tenant-scoped RLS (organization_id = app.current_organization_id()). In internal/billing/bank.go:112-118 and internal/billing/invoices.go:317-327, the idempotency pre-check query is scoped by RLS (and bank.go also filters organization_id=$1::uuid), so a duplicate reference belonging to another org returns ErrNoRows, the INSERT throws PostgreSQL SQLSTATE 23505, and internal/web/fee_operations_handlers.go:67 returns err.Error() directly in the 409 HTTP body.
- **Impact**: Cross-organization duplicate bank references bypass the friendly idempotency error message and return raw PostgreSQL constraint violation text (schema/constraint details) to API callers.
- **Recommendation**: Catch pgconn.PgError code 23505 on INSERT in both BankReceipt and RecordReceipt (invoices.go:343) and map it to a clean domain error ("bank reference already used for another receipt") instead of propagating raw database errors; also avoid returning raw err.Error() in HTTP handlers.

### 8. [MEDIUM] Fee debit reversal omits invoice advisory lock and provider verification, allowing refund race

- **File**: `internal/billing/bank.go` (lines `228-257`)
- **Category**: `Financial Correctness & Concurrency`
- **Evidence**: In internal/billing/bank.go:228-257, ReviewDebit with action=="reversed" never queries p.ReadFeeDebit to confirm reversal at the provider, and only takes advisory lock hashtextextended(org, 92841) (line 231), omitting the invoice lock pg_advisory_xact_lock(hashtextextended("fee-invoice:"+invoice, 0)) used by RecordReceipt (internal/billing/invoices.go:300) and issueAndCollect (internal/billing/authorized.go:424). RecordReceipt only blocks on fee_debits WHERE state='pending' OR review_required (invoices.go:308) and sums state='succeeded' without locking the debit row.
- **Impact**: A reversal executed concurrently with RecordReceipt(direction="refunded") or RecordReceipt(direction="received") can race on the invoice's CreditBalance/Outstanding balance: a refund could be approved against a succeeded debit that is simultaneously being reversed, leaving an over-refunded invoice. Without provider verification, human error can also reverse an unreversed debit.
- **Recommendation**: Read invoice_id alongside state/amount, acquire the matching fee-invoice:<invoice_id> advisory lock (following the same lock order as RecordReceipt: obligations -> fee-invoice -> org lock 92841 -> fee_debits) before checking/updating state, and verify reversal status with the provider where supported. Also commit or explicitly document idempotent replay when state=='reversed' (line 239).

### 9. [MEDIUM] Fee connector sends JSON body on HTTP GET requests and uses loose case-sensitive Content-Type matching

- **File**: `internal/billing/connector.go` (lines `41-58, 86, 108-127`)
- **Category**: `Reliability & Interoperability`
- **Evidence**: In internal/billing/connector.go:124-125, ReadFeeDebit calls c.debit(ctx, "GET", "/fee-debits/"+url.PathEscape(in.Reference), in), which passes non-nil in into c.call (lines 41-52), JSON-marshaling in into the HTTP GET request body with Content-Type: application/json. Line 58 checks strings.HasPrefix(res.Header.Get("Content-Type"), "application/") && strings.Contains(..., "json") case-sensitively without mime.ParseMediaType. Line 86 checks len(out.BVN) != 11 without verifying digits only.
- **Impact**: HTTP proxies, WAFs, CDNs, and compliant servers commonly reject (400) or strip bodies on GET requests, causing ReadFeeDebit reconciliation to fail or hang in 'pending' indefinitely. Case-sensitive header matching misclassifies valid Application/JSON 404 responses (or matches non-JSON subtypes containing 'json'), and non-digit 11-byte BVN strings pass client validation.
- **Recommendation**: Pass nil body (and omit Content-Type header) when method == http.MethodGet in c.debit/c.call. Parse Content-Type via mime.ParseMediaType and check strings.ToLower(mediaType) == "application/json" || strings.HasSuffix(..., "+json"). Validate BVN bytes are all ASCII digits in FeeCustomerIdentity.

### 10. [MEDIUM] Idempotency HashRequest permits empty HMAC key and Complete mutates empty bodies into JSON objects

- **File**: `internal/idempotency/store.go` (lines `45-51, 194-196`)
- **Category**: `Security & Correctness`
- **Evidence**: In internal/idempotency/store.go:45-51, HashRequest(method, path, body, key) does not reject an empty HMAC key. In PostgresStore.Complete (lines 194-196), when body is empty (e.g., HTTP 204 No Content), json.Valid(body) is false, so Complete silently rewrites the stored body to {"body":""} and discards the json.Marshal error.
- **Impact**: If a caller misconfigures an empty key, HashRequest degenerates to an unkeyed HMAC, exposing low-entropy private request fields (such as 10-digit account numbers) to offline dictionary guessing against app.idempotency_records.request_hash. Rewriting empty responses to {"body":""} corrupts 204/empty response replays.
- **Recommendation**: Fail closed when key == "" (or return an error / require startup validation) in HashRequest, and length-prefix method/path/body fields. In PostgresStore.Complete, store an explicit JSON null or handle len(body)==0 distinctly from invalid JSON, and check the error returned by json.Marshal.

### 11. [MEDIUM] Unconditional schedule updates cause MVCC bloat and unbounded full-ledger reconciliation storms on outbox events

- **File**: `internal/jobs/client.go` (lines `217-225, 356-378`)
- **Category**: `Reliability & Scalability`
- **Evidence**: In internal/jobs/client.go:217-225, OpEvaluateSchedules runs every minute (cmd/worker/main.go:175) executing UPDATE app.schedule_items SET state = CASE ... END WHERE state NOT IN ('PAID','CANCELLED','PARTIALLY_PAID') AND allocated_kobo = 0 without checking that state actually changed. In jobs/client.go:356-378, ReconciliationWorker runs an unbounded full-table aggregation across all ledger.transactions and ledger.postings (reconciliationSQL), ignoring job.Args.ResourceID, both every 5 minutes and on every non-notification outbox event (cmd/worker/main.go:172) where distinct ResourceIDs bypass ByArgs deduplication. reconcileLedger also stops at the first bad transaction (if rows.Next()).
- **Impact**: Rewriting every open/in-grace/overdue schedule row every 60 seconds causes severe MVCC bloat, index churn, and unnecessary trigger execution, eventually hitting the 30s statement_timeout. Concurrent full-ledger scans on every outbox event saturate DB CPU/IO as ledger volume grows, and single-row reporting masks additional imbalances during incident triage.
- **Recommendation**: Add AND state IS DISTINCT FROM (CASE WHEN now() < due_at THEN 'OPEN' WHEN now() < collection_at THEN 'IN_GRACE' ELSE 'OVERDUE' END) to OpEvaluateSchedules (and consider batching/partial indexing). Deduplicate OpReconcileLedger jobs globally (omit ResourceID on periodic/full scans or scope SQL to ResourceID when provided), collect multiple exceptions (up to a bounded limit) in reconcileLedger, and consider watermarked incremental reconciliation paired with a less-frequent full audit.

### 12. [MEDIUM] Head-of-line poison-pill starvation in ExpireDrawdownReservations, IssueDue, and referrals.Refresh

- **File**: `internal/jobs/client.go` (lines `278-284`)
- **Category**: `Reliability & Availability`
- **Evidence**: Three cursor/batch loops abort on the very first error and never advance past the failing item: (1) ExpireDrawdownReservations in internal/jobs/client.go:278-284 returns immediately on the first failing organization; (2) Store.IssueDue in internal/billing/invoices.go:104-108 returns immediately on the first failing organization; (3) Store.Refresh in internal/referrals/rewards.go:45-58 returns immediately on the first failing referral.
- **Impact**: A single poisoned organization or referral record (lock timeout, constraint mismatch, or bad data) permanently starves all subsequent UUID-ordered tenants/referrals from drawdown limit releases, platform fee invoice issuance, and DSA reward accruals/clawbacks until manually fixed.
- **Recommendation**: Advance cursor for each attempted item, collect per-item errors into a slice, continue processing the remaining batch/pages, and return errors.Join(failures...) at the end—matching the pattern already adopted in FeeService.Run and MaintenanceWorker.Work. Apply identically to internal/billing/invoices.go:104-108 and internal/referrals/rewards.go:45-58.

### 13. [MEDIUM] app.outbox_events lacks RLS while granting kredit_app broad cross-tenant SELECT/UPDATE

- **File**: `internal/outbox/store.go` (lines `52-60`)
- **Category**: `Tenant Isolation & Defense-in-Depth`
- **Evidence**: app.outbox_events (created in db/migrations/016_financial_core_hardening.sql:60) has no RLS enabled in any migration, while infra/postgres/roles.sql:50-51 grants SELECT, INSERT, UPDATE on ALL TABLES in app to both kredit_app and kredit_worker. Separately, internal/jobs/client.go:405-409 inserts job.Args.Payload::jsonb without validating JSON first, retrying malformed payloads 10 times instead of cancelling.
- **Impact**: Because app.outbox_events stores cross-tenant notification, billing, and operation payloads without RLS, any API-side SQL/repository flaw or compromised query path running as kredit_app can read or mutate outbox events across all tenants even though the API only needs to append events. Malformed webhook JSON payloads consume 10 retry attempts before discarding.
- **Recommendation**: Restrict kredit_app to INSERT (or scoped AppendTx via SECURITY DEFINER) on app.outbox_events—revoking SELECT and UPDATE from kredit_app—or add tenant ownership and RLS policies if API reads are ever needed. In ProviderWebhookWorker.Work, validate json.Valid(job.Args.Payload) up front and return river.JobCancel on invalid JSON.

### 14. [MEDIUM] Outbox Claim uses N+1 updates, bypasses backoff on lease expiry, and DispatchOnce strands rows on cancellation

- **File**: `internal/outbox/store.go` (lines `86-135`)
- **Category**: `Reliability & Performance`
- **Evidence**: In internal/outbox/dispatcher.go:48-65, DispatchOnce loops sequentially over up to 500 claimed events without checking ctx.Err(); on mid-batch cancellation, remaining events still call Publish and MarkFailed/MarkPublished with the cancelled ctx. In internal/outbox/store.go:126-132, Claim issues one UPDATE ... RETURNING query per event inside the locking transaction (up to 500 round trips). At lines 86-100, expired-lease recovery resets state='failed', available_at=now() regardless of attempts, bypassing Dispatcher's 24h extended backoff at attempts>=10 (dispatcher.go:50-53).
- **Impact**: A cancelled shutdown/budget mid-batch leaves remaining claimed outbox rows stuck in 'processing' for the full 10-minute lease instead of returning promptly to pending. Claim's N+1 update loop holds row locks unnecessarily long under load (risking lock/statement timeouts). A poison-pill event that crashes or hangs past 10 minutes retries every 10 minutes forever with no backoff cap or dead-lettering.
- **Recommendation**: Break out of DispatchOnce when ctx.Err() != nil and release remaining unclaimed events (and perform MarkPublished/MarkFailed using a short context.WithoutCancel context). Replace Claim's per-row UPDATE loop with a single CTE bulk UPDATE ... FROM claimed RETURNING. In expired-lease recovery, apply exponential/extended backoff when attempts >= 10 instead of resetting available_at=now().

### 15. [LOW] Authorize ignores RowsAffected() on concurrent cancel; Start/Review input and nil-guard gaps

- **File**: `internal/billing/authorized.go` (lines `94, 186-190, 238`)
- **Category**: `Correctness & Defense-in-Depth`
- **Evidence**: In internal/billing/authorized.go:186-190, Authorize executes UPDATE app.fee_authorizations ... WHERE id=$1::uuid AND state='mandate_pending' AND mandate_reference='' without checking RowsAffected(), then unconditionally sets a.Mandate, a.URL, a.State = v.ID, v.URL, "mandate_pending" and returns nil error. At line 94, Start checks len(in.Address) == 0 || len(in.Address) > 100 on untrimmed byte length and only checks == "" for Email/Phone. At line 238, Review("customer") calls s.Fingerprint(identity) without checking s.Fingerprint != nil and compares digests with !=.
- **Impact**: If an admin calls Review("cancel") while CreateFeeAuthorization is in flight, Authorize updates 0 rows yet still returns a live bank authorization_url to the seller as "mandate_pending", letting the seller authorize a cancelled setup. Whitespace-only addresses pass validation when using the generic connector. A nil Fingerprint panics in Review("customer").
- **Recommendation**: Check tag.RowsAffected() != 1 in Authorize and return a clear conflict error (instructing the seller not to open the link) if the row was cancelled concurrently. Trim and validate Address (rune length), Email, and Phone in Start. Guard s.Fingerprint == nil and compare fingerprints with hmac.Equal in Review.

### 16. [LOW] scopedRows.Close commits on client-side scan errors; ReduceSchedulePrincipalTx lacks negative-remainder guard

- **File**: `internal/db/scoped_database.go` (lines `93-104`)
- **Category**: `Reliability & Financial Safety`
- **Evidence**: In internal/db/scoped_database.go:93-104, scopedRows.Close() calls r.tx.Commit(r.ctx) whenever r.Rows.Err() == nil; if a caller breaks early or hits a client-side rows.Scan error, defer rows.Close() commits the transaction rather than rolling back. ScopedDatabase.Begin/BeginTx also lacks nil-pool checks (unlike Pool). In internal/db/schedule_adjustment.go:32,61, ReduceSchedulePrincipalTx computes i.principal - i.allocated without validating i.principal >= i.allocated && i.allocated >= 0.
- **Impact**: Using ScopedDatabase.Query for any INSERT/UPDATE/DELETE ... RETURNING statement would silently commit on client-side scan failure or early return. In ReduceSchedulePrincipalTx, a corrupted schedule item with allocated_kobo > principal_due_kobo would yield a negative take and increase principal_due_kobo instead of failing closed.
- **Recommendation**: Document ScopedDatabase.Query as strictly read-only (or roll back in Close unless iteration reached EOF cleanly and no error occurred) and add nil-pool guards. In internal/db/schedule_adjustment.go:31, add if i.principal < 0 || i.allocated < 0 || i.principal < i.allocated { return errors.New("invalid schedule item principal/allocation") }.

### 17. [LOW] ERP CSV sanitizer omits Unicode Cf chars; ComputeIntegrityHash swallows marshal error; unused timing-drift check

- **File**: `internal/erp/csv_text.go` (lines `12-28`)
- **Category**: `Correctness & Defense-in-Depth`
- **Evidence**: In internal/erp/contracts.go:77, ComputeIntegrityHash ignores the json.Marshal error (raw, _ := json.Marshal(copyPkg)). In internal/erp/csv_text.go:13, spreadsheetText trims Unicode space/control plus \ufeff and \u200b, omitting other invisible Unicode Cf format characters (e.g., \u200c, \u200d, \u2060, \u00ad). In internal/erp/reconciler.go:24, DiscrepancyTimingDrift is declared but never emitted when matched records have different dates.
- **Impact**: Invisible format characters ahead of '=' or '+' can bypass formula-prefix detection in some spreadsheet importers. Ignored marshal errors in ComputeIntegrityHash could hash empty bytes silently on future non-JSON-safe field additions. Unused DiscrepancyTimingDrift means date mismatches on identical-reference entries go unreported.
- **Recommendation**: Replace explicit \ufeff/\u200b checks with unicode.Is(unicode.Cf, r) in spreadsheetText; return (string, error) from ComputeIntegrityHash (or panic/log on impossible marshal failure); either implement date-window drift detection for DiscrepancyTimingDrift or remove the unused constant.

### 18. [LOW] Referral pagination omits ORDER BY in jsonb_agg; enrol/paid audit metadata and regex hoisting gaps

- **File**: `internal/referrals/read.go` (lines `49-68`)
- **Category**: `Correctness & Auditability`
- **Evidence**: In internal/referrals/read.go:61, paginated queries wrap ordered subqueries with SELECT COALESCE(jsonb_agg(to_jsonb(v)),'[]') FROM (`+q+`) v without an ORDER BY inside jsonb_agg(...). In internal/referrals/store.go:135, Act("enrol") uses ON CONFLICT(user_id) DO NOTHING without checking RowsAffected(), yet line 149 logs a dsa.enrol audit event with the newly supplied account_last4 and returns saved:true. At line 207, Act("paid") omits bank_reference and amount_kobo from the audit metadata. At line 101, validBank compiles two regexes on every call.
- **Impact**: Without an inner ORDER BY inside jsonb_agg, SQL does not guarantee preserved row order across query plans, which could corrupt rows[99]'s cursor in decodeReadPage (skipping/duplicating rows). Replay enrolments write misleading audit entries with unpersisted account_last4 values. Payout completion audits lack the bank reference and amount needed for standalone audit review.
- **Recommendation**: Add explicit ORDER BY v.id DESC inside jsonb_agg(to_jsonb(v) ORDER BY v.id DESC), validate UUID format on agent and cursor parameters before querying, check RowsAffected() in Act("enrol"), include bank_reference and amount_kobo in dsa.paid audit metadata, and hoist validBank regexes to package-level vars.

## World-Class Recommendations

- Extract all outbound HTTP calls (billing authorized.go and bank.go) out of PostgreSQL transactions using a strict reserve/claim -> remote call -> conditional-commit state machine, eliminating lock contention, pool self-deadlocks in Notice, and idle_in_transaction_session_timeout aborts.
- Adopt a single unified fee-settlement projection / state reconciler under the fee-invoice advisory lock so bank transfers, authorized debits, split settlements, waivers, and reversals maintain a single authoritative app.fees.state invariant.
- Harden background execution resilience: explicitly tune River JobTimeout and worker DB pool sizing together, convert all cursor loops (ExpireDrawdownReservations, IssueDue, referrals.Refresh) to non-starving per-item error aggregation, add circuit-breaking/poison-pill dead-lettering to outbox expired-lease recovery, and replace full-ledger scans on every outbox event with scoped/watermarked checks plus a scheduled full audit.
- Enforce uniform log/storage privacy across async failure paths by redacting DeadLetterHandler logs, encrypting or scrubbing dead-lettered EncodedArgs with a retention purge matching app.purge_expired_private_data(), and alerting separately on integrity cancellations (river.JobCancel).
- Tighten least-privilege boundaries on cross-tenant infrastructure tables by restricting kredit_app to INSERT-only (or SECURITY DEFINER append) on app.outbox_events and scoping app.job_dead_letters access to dedicated operations read paths with retention controls.
- Standardize HTTP connector hygiene (GET with nil body, RFC-compliant media-type parsing, strict BVN digit checks, and optional outbound IP egress filtering against private/link-local CIDRs to harden SSRF defense if connector endpoints ever become dynamically editable).

## Files Assigned

- `internal/billing/authorized.go`
- `internal/billing/bank.go`
- `internal/billing/connector.go`
- `internal/billing/connector_test.go`
- `internal/billing/invoices.go`
- `internal/billing/invoices_test.go`
- `internal/billing/provider.go`
- `internal/billing/splits.go`
- `internal/db/boundaries_test.go`
- `internal/db/financial_context.go`
- `internal/db/financial_locks.go`
- `internal/db/isolation_completion_test.go`
- `internal/db/notice_permissions_test.go`
- `internal/db/owner_permissions_test.go`
- `internal/db/persistence_contract.go`
- `internal/db/persistence_contract_test.go`
- `internal/db/postgres.go`
- `internal/db/postgres_test.go`
- `internal/db/relationship_permissions_test.go`
- `internal/db/rollback_failure.go`
- `internal/db/rollback_failure_test.go`
- `internal/db/runtime_guards.go`
- `internal/db/schedule_adjustment.go`
- `internal/db/scoped_database.go`
- `internal/db/scoped_database_test.go`
- `internal/db/tenant_context.go`
- `internal/db/tenant_context_test.go`
- `internal/erp/audit_reconciliation_test.go`
- `internal/erp/contracts.go`
- `internal/erp/csv_text.go`
- `internal/erp/csv_text_test.go`
- `internal/erp/postgres.go`
- `internal/erp/reconciler.go`
- `internal/erp/reconciler_test.go`
- `internal/idempotency/completion_integrity_test.go`
- `internal/idempotency/postgres_test.go`
- `internal/idempotency/store.go`
- `internal/idempotency/store_test.go`
- `internal/jobs/client.go`
- `internal/jobs/client_test.go`
- `internal/jobs/collection_requeue_test.go`
- `internal/jobs/dead_letter.go`
- `internal/jobs/provider_inbox_postgres_test.go`
- `internal/jobs/reconciliation_postgres_test.go`
- `internal/jobs/requeue_postgres_test.go`
- `internal/jobs/telemetry_test.go`
- `internal/outbox/dispatcher.go`
- `internal/outbox/dispatcher_postgres_test.go`
- `internal/outbox/dispatcher_test.go`
- `internal/outbox/store.go`
- `internal/referrals/audit_read_page_test.go`
- `internal/referrals/errors.go`
- `internal/referrals/lookup_errors_test.go`
- `internal/referrals/postgres_test.go`
- `internal/referrals/read.go`
- `internal/referrals/read_page.go`
- `internal/referrals/rewards.go`
- `internal/referrals/store.go`
