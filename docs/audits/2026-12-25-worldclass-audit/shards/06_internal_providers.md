# Audit Shard: `06_internal_providers`

- **Wave**: 1
- **Base commit**: `dfc97d6`
- **Files in shard**: 36 (4735 lines)
- **Files inspected**: 36
- **Findings**: 38 (critical: 0, high: 4, medium: 22, low: 12)

## Summary

Exhaustively inspected all 36 files in shard 06_internal_providers (bankdebit, flutterwave, monnify, mono, paystack) and verified cross-package interactions against collections, mandates, billing, settlement, platformsettings, web handlers, and PostgreSQL migrations 026/154/155, excluding items already fixed in commits 18f799d..dfc97d6. Found 4 high, 22 medium, and 12 low verified issues (38 total). Top priorities: (1) mono/fee_billing.go maps partial fee debits to "pending" with nonzero amounts, stranding collected seller funds forever; (2) mono/fee_billing.go formats mandate dates without Africa/Lagos timezone conversion, breaking midnight-to-1am WAT billing checks; (3) bankdebit/money.go passes unbounded JSON numbers into big.Rat.SetString, enabling tiny-payload OOM/CPU DoS; (4) Flutterwave case-sensitive status checks diverge from GetMandate, stalling debits/reconciliation; (5) Paystack GetMandate marks unactivated PENDING authorizations PAUSED and triggers spurious MANDATE_REVOKED notices; plus reversal-handling gaps (Mono/Flutterwave), account.tokenize poison-pill webhook handling (Flutterwave), dot-segment path traversal guards before url.PathEscape, nil-store panics and raw DB error leaks in bankdebit/recovery.go, Monnify token-lock/401 resilience, Mono live_mode webhook gap and fuzz-test drift, and bank-directory truncation/fragility in Paystack and Mono.

## Findings

### 1. [HIGH] Unbounded big.Rat.SetString in bankdebit.Kobo allows OOM/CPU DoS via JSON scientific notation and accepts fractions

- **File**: `internal/providers/bankdebit/money.go` (lines `12-22`)
- **Category**: `Reliability & Security (DoS / Input Validation)`
- **Evidence**: Kobo parses value via new(big.Rat).SetString(string(value)) with no format or exponent bound before calling n.Mul(n, big.NewRat(100, 1)) and n.Num().IsInt64(). Scientific-notation JSON numbers such as "1e999999999" (11 bytes, well within the 1 MiB httpjson.Decode cap) are valid JSON and force math/big to materialize huge integers. SetString also accepts non-JSON rationals like "1/2" (returning 50 kobo) and leading "+" signs.
- **Impact**: A single malformed, buggy, or compromised provider response containing a large exponent in an amount field can exhaust memory or stall CPU (OOM crash DoS) for the entire API/worker process; direct callers can also silently convert fractions like "1/2" into kobo amounts.
- **Recommendation**: Parse strictly with a tight decimal grammar (e.g., ^[0-9]+(\.[0-9]{1,2})?$ after checking no leading sign/exponent/slash), convert integer and fractional digits directly into int64 with overflow checks instead of big.Rat, and add adversarial tests for "1e99999999", "1/2", and "+1.00" in money_test.go.

### 2. [HIGH] Case-sensitive status checks in Flutterwave Submit, Recover, and GetByReference diverge from GetMandate

- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `238, 283-291, 366`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: GetMandate (line 184) normalizes status via switch strings.ToUpper(t.Status), whereas Submit (line 238) checks t.Status != "ACTIVE" (exact case), Recover (line 366) checks t.Status != "ACTIVE" && t.Status != "APPROVED" (exact case), and GetByReference (line 283) switches on raw data.Status ("successful", "failed").
- **Impact**: If Flutterwave returns lowercase "active" or differently cased "SUCCESSFUL"/"FAILED", GetMandate marks the mandate active while Submit refuses every debit with ErrNotSubmitted in a repeated 30m-to-24h retry loop, and GetByReference leaves settled or failed debits stuck in ProviderPending.
- **Recommendation**: Normalize status strings consistently with strings.ToUpper in Submit and Recover, and strings.ToLower in GetByReference. Add unit tests covering lowercase/mixed-case statuses across all three methods.

### 3. [HIGH] Fee mandate dates omit Africa/Lagos timezone conversion and fail billing day checks between 00:00 and 01:00 WAT

- **File**: `internal/providers/mono/fee_billing.go` (lines `25-30`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: CreateFeeAuthorization sends "start_date": in.StartsAt.Format("2006-01-02") and "end_date": in.EndsAt.Format("2006-01-02") instead of lagosDate(...), unlike CreateAuthorizationSession in internal/providers/mono/mono.go:154. Meanwhile internal/billing/authorized.go:195-200 (sameFeeDay / sameFeeAuthorization) compares mandate dates in Africa/Lagos (UTC+1).
- **Impact**: For fee authorizations created between 00:00 and 01:00 WAT (23:00-00:00 UTC) with UTC timestamps, Mono receives the previous Lagos calendar day, causing sameFeeAuthorization to reject the mandate permanently during approval, resume, and debit execution.
- **Recommendation**: Use lagosDate(in.StartsAt) and lagosDate(in.EndsAt) in CreateFeeAuthorization and verify lagosDate(in.EndsAt) > lagosDate(in.StartsAt). Add a boundary test covering 23:30 UTC (00:30 WAT).

### 4. [HIGH] Partial fee debits are mapped to "pending" with a nonzero amount and stranded forever

- **File**: `internal/providers/mono/fee_billing.go` (lines `77-88`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: feeResult(out collections.Response) maps ProviderSucceeded, ProviderFailed, and ProviderReversed, but omits case collections.ProviderPartial, returning billing.FeeDebitResult{State: "pending", Amount: int64(out.SucceededAmountKobo)}. In internal/billing/authorized.go:500, reconcile ignores every state except "succeeded" and "failed", and internal/billing/bank.go:213 blocks clear_review while result.State == "pending".
- **Impact**: Any partial sweep (partial-debit-successful) or failed fee debit with collected_amount > 0 leaves real money taken from a seller's bank account stranded in "pending" indefinitely with no ledger posting, no notification, and no path to clear review.
- **Recommendation**: Handle collections.ProviderPartial explicitly in feeResult (return a distinct "partial" state with the collected amount) and update internal/billing/authorized.go and bank.go to post the partial collection, adjust the remaining invoice balance, and notify the seller/operator. Also add unit tests in fee_billing_test.go covering partial-debit-successful and failed-with-collected_amount.

### 5. [MEDIUM] bankdebit recovery methods panic on nil or uninitialized Store and lack absent-storage test coverage

- **File**: `internal/providers/bankdebit/recovery.go` (lines `14-15, 43-44, 72-77`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: Pending (line 15), Review (line 44), and Resolve (line 77) call s.pool.Begin(ctx) directly without checking s == nil || s.pool == nil, unlike Store.tx (enrollment.go:93), Create (line 106), and Load (line 125). enrollment_storage_test.go covers absent storage only for Create, Load, Begin, Confirm, and CancelDraft.
- **Impact**: Invoking Pending, Review, or Resolve on a nil or zero-value Store causes an unhandled nil-pointer dereference panic instead of returning ErrEnrollmentUnavailable.
- **Recommendation**: Guard Pending, Review, and Resolve with if s == nil || s.pool == nil { return ..., ErrEnrollmentUnavailable } (matching enrollment.go) and add those three methods to TestEnrollmentAbsentStorageReturnsUnavailable in enrollment_storage_test.go.

### 6. [MEDIUM] bankdebit Store.Pending truncates stuck enrollments at 100 rows without pagination or COALESCE

- **File**: `internal/providers/bankdebit/recovery.go` (lines `26-38`)
- **Category**: `Reliability & Operations`
- **Evidence**: Pending executes SELECT provider,reference,input->>'BusinessID',created_at FROM app.bank_debit_enrollments WHERE state='STARTED' ORDER BY created_at LIMIT 100 with no pagination cursor, offset, or total count, and no COALESCE around input->>'BusinessID'.
- **Impact**: During a provider outage or burst of failed enrollments producing more than 100 STARTED rows, newer stuck authorizations are silently hidden from operators until older rows are resolved. A NULL BusinessID in JSON also fails scanning the entire page.
- **Recommendation**: Add cursor pagination (e.g., (created_at, provider, reference)), return a has_more flag or total count, and use COALESCE(input->>'BusinessID',''). Consider also exposing updated_at so operators can see which entries have passed the 2-minute review cooldown.

### 7. [MEDIUM] bankdebit Store.Review leaks raw database errors instead of using classifyEnrollmentLookupError

- **File**: `internal/providers/bankdebit/recovery.go` (lines `54-56`)
- **Category**: `Security & Privacy (Information Disclosure)`
- **Evidence**: Review returns the raw pgx error from SELECT buyer_user_id FROM app.payment_mandate_by_provider($1,$2) instead of classifyEnrollmentLookupError(e) (used in enrollment.go:129). The HTTP handler internal/web/mandate_recovery_handlers.go:67 writes err.Error() directly in its 409 response body.
- **Impact**: Internal database diagnostics, connection errors, or SQL error messages from enrollment lookup can leak directly to HTTP API callers via the recovery endpoint.
- **Recommendation**: Wrap the lookup error with classifyEnrollmentLookupError(e) (and map not-found vs unavailable cleanly), and have mandate_recovery_handlers.go return sanitized user-facing messages rather than raw err.Error().

### 8. [MEDIUM] Hardcoded 23-bank Flutterwave direct-debit list is reused for seller settlement payouts

- **File**: `internal/providers/flutterwave/banks.go` (lines `8-14`)
- **Category**: `Reliability & Domain Separation`
- **Evidence**: Banks returns a hardcoded list of 23 direct-debit banks dated 2026-09-16 (mixing 3-digit CBN codes and 6-digit NIP codes). internal/web/runtime.go:337 reuses the native collector directly as settlement.Provider when Flutterwave is the configured settlement provider.
- **Impact**: When Flutterwave is used for seller settlement, sellers are restricted to only those 23 direct-debit banks rather than Flutterwave's full payout bank directory, and the hardcoded list will silently drift out of date as bank support changes.
- **Recommendation**: Separate direct-debit bank eligibility from settlement payout banks (fetch GET /banks/NG for settlement.Provider.Banks, keeping the direct-debit list scoped to CompleteEnrollment and refreshing it via config/API rather than a static literal).

### 9. [MEDIUM] Missing dot-segment path-traversal validation before url.PathEscape in Flutterwave, Monnify, and Paystack URL builders

- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `154, 206`)
- **Category**: `Security & Input Validation`
- **Evidence**: flutterwave.go interpolates v.Result.Reference into "/accounts/token/" + url.PathEscape(v.Result.Reference) without checking for "." or ".."; url.PathEscape("..") returns "..". The same pattern appears in monnify.go:272 ("/api/v1/direct-debit/mandate/cancel-mandate/" + url.PathEscape(m.Code)) and paystack.go:135,211 ("/customer/authorization/verify/" + url.PathEscape(id), "/transaction/verify/" + url.PathEscape(in.ExternalReference)). Compare mono.validReference in mono/mono.go:323-325.
- **Impact**: A malformed or manipulated reference value equal to "." or ".." traverses the outbound provider API URL path (resolving to a parent endpoint) when escaped only with url.PathEscape.
- **Recommendation**: Extract a shared safe path-segment validator (modeled on mono.validReference: non-empty, <=256 bytes, trimmed, not "." or "..", no "/\\?#\x00\r\n") and enforce it in Flutterwave readToken/CancelMandate/CompleteEnrollment, Monnify CancelMandate, and Paystack authorization/GetByReference before building URLs.

### 10. [MEDIUM] Flutterwave GetByReference does not handle reversed or refunded transaction statuses

- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `283-291`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: GetByReference switches only on "successful" and "failed". Even though commit f5c66eb updated ParseNotice to forward refund/chargeback notices for kredit- references, GetByReference never maps "reversed" or "refunded" to collections.ProviderReversed (unlike paystack.go:237 and monnify.go:350).
- **Impact**: When a Flutterwave refund or chargeback triggers reviewMoneyReturn -> recheckCollection, GetByReference returns ProviderPending, so collections reconciliation fails with ErrPaymentNotConfirmed instead of recording ProviderReversed automatically (safe against clearing the dispute, but leaves settlement state permanently unconfirmed).
- **Recommendation**: Map Flutterwave's documented reversed/refunded statuses to collections.ProviderReversed (and also consider verifying Flutterwave's refunds endpoint when a refund event arrives, since /transactions/verify_by_reference may still report "successful" after a refund).

### 11. [MEDIUM] Flutterwave account.tokenize uses TrimPrefix instead of CutPrefix, creating poison-pill webhook jobs for non-Kredit narrations

- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `337-341`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: For event "account.tokenize", ParseNotice runs n.MandateReference = strings.TrimPrefix(data.Data.Narration, "Kredit bank permission ") and only errors when the result is "". Unlike the default branch (which skips non-kredit- tx_ref events), it does not require the prefix to be present.
- **Impact**: Any unrelated account.tokenize webhook on a shared Flutterwave account (whose narration does not start with "Kredit bank permission ") passes ParseNotice, gets enqueued into River, and fails client.LocalReference's 32-hex regex forever, creating poison-pill job retries and queue noise.
- **Recommendation**: Use ref, ok := strings.CutPrefix(data.Data.Narration, "Kredit bank permission "); if !ok { return bankdebit.Notice{}, nil }, mirroring the prefix filtering already used for non-charge events in the default branch.

### 12. [MEDIUM] Flutterwave CompleteEnrollment adds 24h to RequiredUntil without re-checking the 364-day ceiling

- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `78, 104-106, 375`)
- **Category**: `Financial & API Contract`
- **Evidence**: CreateAuthorizationSession (line 78) and ValidateAuthorization (line 375) reject RequiredUntil > now + 364 days, but CompleteEnrollment (line 104) computes end := v.Input.RequiredUntil.Add(24 * time.Hour) without re-checking the 364-day maximum.
- **Impact**: An authorization with RequiredUntil between 363 and 364 days out (or created and completed shortly before expiry) sends an end_date up to 365 days out, potentially violating Flutterwave's mandate duration cap after the STARTED fence has already been committed.
- **Recommendation**: Check against 363 days (or clamp end to min(RequiredUntil+24h, now+364d) only when it still covers RequiredUntil, failing before Begin if it cannot).

### 13. [MEDIUM] Monnify naive mandateStartDate/mandateEndDate timestamps assume UTC instead of verifying WAT timezone semantics

- **File**: `internal/providers/monnify/monnify.go` (lines `139, 201-207`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: CompleteEnrollment formats mandateStartDate and mandateEndDate in UTC without a timezone suffix ("2006-01-02T15:04:05"). date() parses naive "2006-01-02T15:04:05" timestamps as UTC via time.Parse.
- **Impact**: If Monnify interprets or returns naive timestamps in Africa/Lagos (WAT, UTC+1), mandate validity checks in GetMandate and Submit drift by 1 hour—potentially allowing debits up to 1 hour past real expiry or rejecting valid debits during the first hour.
- **Recommendation**: Verify Monnify's timezone contract for naive date strings; use time.ParseInLocation with Africa/Lagos if Monnify emits WAT, or send explicit ISO-8601 offsets if accepted, and add unit tests for naive date parsing in monnify_test.go.

### 14. [MEDIUM] Monnify New lacks hostname/environment checks and CompleteEnrollment omits pre-fence bank-code validation

- **File**: `internal/providers/monnify/monnify.go` (lines `36-46, 124-142`)
- **Category**: `Security & Configuration Safety`
- **Evidence**: New accepts any non-empty key/secret regardless of live vs sandbox (unlike paystack.New and flutterwave.New) and checks u.Host == "" instead of u.Hostname() == "" (allowing "https://:443/"). CompleteEnrollment (line 124) also omits validating d.BankCode against c.Banks(ctx) before calling c.store.Begin (unlike flutterwave.CompleteEnrollment:89-99).
- **Impact**: Mismatched sandbox/live credentials can be paired with the wrong endpoint at construction time, and an unsupported bank code commits a STARTED enrollment fence before Monnify rejects it, forcing manual operator recovery.
- **Recommendation**: Validate u.Hostname() != "" (and reject fragment/empty path surprises), enforce Monnify key-prefix alignment with live if using standard Monnify key prefixes, and validate d.BankCode against c.Banks(ctx) before calling c.store.Begin in CompleteEnrollment (with caching so bank-list outages fail safely before fencing).

### 15. [MEDIUM] Monnify accessToken holds mutex across 20s login I/O and never refreshes early on HTTP 401

- **File**: `internal/providers/monnify/monnify.go` (lines `88-115`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: accessToken holds c.mu.Lock() across the entire POST /api/v1/auth/login HTTP call (20s client timeout), so waiting goroutines ignore their own context cancellation while stalled behind the mutex. In addition, call (lines 109-115) never invalidates or refreshes a cached token on HTTP 401.
- **Impact**: Slow or hung Monnify login requests stall all concurrent Monnify operations regardless of caller deadlines; if Monnify revokes or expires an access token early, every API call fails until c.expires elapses (up to ~59 minutes).
- **Recommendation**: Use singleflight (or a context-aware wait channel) with a bounded login timeout instead of holding c.mu across network I/O, and add a single token-invalidation + retry path in call for idempotent requests (or refresh proactively on 401 before retrying safe GETs / marking mutations carefully).

### 16. [MEDIUM] ValidateCustomerInput omits email/phone format and field-length bounds, causing preventable PENDING registration lockouts

- **File**: `internal/providers/mono/customer.go` (lines `47-57`)
- **Category**: `Reliability & Input Validation`
- **Evidence**: ValidateCustomerInput only checks non-empty Email and Phone with no format check, imposes no max length on FirstName, LastName, Email, Phone, or ConsentVersion, and validates len(in.Address) > 100 in UTF-8 bytes rather than rune count. internal/web/mono_handlers.go commits a PENDING row in app.customer_registration_attempts before calling CreateCustomer.
- **Impact**: A malformed email/phone or multibyte address passes pre-flight validation, commits a PENDING registration fence, gets rejected by Mono with HTTP 400, and locks the business out of registration until an administrator manually reviews and clears the attempt.
- **Recommendation**: Validate Email format (net/mail + domain check + max length), Phone format (digit/E.164 regex matching bankdebit), max rune lengths for all string fields, and utf8.RuneCountInString(in.Address) <= 100 before committing the PENDING fence.

### 17. [MEDIUM] ReadFeeAuthorization omits missing-start and date-order checks and uses case-sensitive status/type matching

- **File**: `internal/providers/mono/fee_billing.go` (lines `64-75`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: ReadFeeAuthorization checks end.IsZero() (line 72) but does not check start.IsZero() or !end.After(start) (unlike mono.go:202). When start_date is missing, parseMandateDate returns time.Time{} so !c.now().Before(start) evaluates true. Line 64 and line 75 also use case-sensitive checks for d.MandateType != "emandate", d.DebitType != "variable", and d.Status == "approved".
- **Impact**: A provider response with a missing start_date is treated as immediately active, an inverted validity window (start_date > end_date) is accepted, and uppercase status/type values cause valid fee authorizations to be rejected as unconfirmed or not ready.
- **Recommendation**: Require !start.IsZero() && !end.IsZero() && end.After(start) in ReadFeeAuthorization and compare MandateType, DebitType, and Status using strings.ToLower. Add corresponding test cases in fee_billing_test.go.

### 18. [MEDIUM] Mono webhook fuzz test contradicts dispute and reversal notice contract (MandateID is empty)

- **File**: `internal/providers/mono/fuzz_test.go` (lines `36-38`)
- **Category**: `Testing & Contract Drift`
- **Evidence**: FuzzWebhookParsingAfterAuthentication fails whenever notice.MandateID == "". However, internal/providers/mono/webhook.go:68-73 legitimately returns Notice{EventID, Type, Reference, PayloadHash} with empty MandateID for mono.transaction.dispute_initiated and mono.transaction.reversal_completed.
- **Impact**: Running the fuzz target immediately fails on valid authenticated dispute/reversal payloads, breaking continuous fuzzing as a regression gate.
- **Recommendation**: Update the fuzz invariant to require MandateID != "" for mandate/debit events and Reference != "" (with empty MandateID allowed) for mono.transaction.dispute_initiated and mono.transaction.reversal_completed, and add both event types as seed corpus entries.

### 19. [MEDIUM] Mono CancelMandate rejects "successful" envelope status unlike every other Mono method

- **File**: `internal/providers/mono/mono.go` (lines `214-226`)
- **Category**: `Reliability & API Contract`
- **Evidence**: CancelMandate checks if out.Status != "success" instead of !successfulEnvelope(out.Status) ("success" or "successful"), unlike every other method in internal/providers/mono/.
- **Impact**: If Mono returns "status": "successful" (consistent with its other v2/v3 endpoints) from PATCH /v3/payments/mandates/{id}/cancel, CancelMandate fails after the remote cancellation already succeeded, leaving local state out of sync.
- **Recommendation**: Use !successfulEnvelope(out.Status) in CancelMandate (and optionally follow up with GetMandate verification or test both "success" and "successful" responses).

### 20. [MEDIUM] Mono debitResponse never emits ProviderReversed, leaving fee_billing reversal branch dead code

- **File**: `internal/providers/mono/mono.go` (lines `286-293`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: debitResponse only switches on "successful", "partial-debit-successful", and "failed". Unlike paystack.go:237 and monnify.go:350, it never maps "reversed" or "refunded" to collections.ProviderReversed, making fee_billing.go:84 (case collections.ProviderReversed) unreachable for Mono.
- **Impact**: If Mono reports a debit status of "reversed" or "refunded", GetByReference leaves it as ProviderPending rather than ProviderReversed, preventing automatic reversal-state recording during reconciliation (though collections/engine.go:722 stops silent overwrites via ErrPaymentNotConfirmed).
- **Recommendation**: Confirm Mono's exact reversal/refund status strings and map them explicitly to collections.ProviderReversed in debitResponse (with zero SucceededAmountKobo and no automatic retry), with contract test coverage in phase4_contract_test.go.

### 21. [MEDIUM] mono.New and NewLive do not enforce key-prefix environment alignment, CRLF rejection, webhook secret length, or non-empty hostname

- **File**: `internal/providers/mono/mono.go` (lines `44-74`)
- **Category**: `Security & Configuration Safety`
- **Evidence**: Unlike paystack.New and flutterwave.New, mono.New and mono.NewLive accept any non-empty secret and webhookSecret without verifying test_sk_/live_sk_ prefix alignment with c.live, rejecting CR/LF in secret, enforcing a minimum webhookSecret length (e.g., >=32 bytes), or validating redirect.Hostname() != "" (redirect.Host accepts "https://:443/").
- **Impact**: While internal/config checks key prefixes on startup, direct constructor callers or future wiring can instantiate a live client with a sandbox key (or vice versa), undermining the live/sandbox boundary enforced by ParseWebhook and debitResponse. Weak webhook secrets also weaken static-header webhook authentication.
- **Recommendation**: Validate secret prefix against live (test_sk_ vs live_sk_), reject "\r\n" in secret and webhookSecret, enforce a minimum webhookSecret length in NewLive, and check u.Hostname() != "" and redirect.Hostname() != "". (Update unit tests that use placeholder secrets accordingly.)

### 22. [MEDIUM] Mono Banks fails the entire directory if any provider entry lacks a valid unique nip_code

- **File**: `internal/providers/mono/settlement.go` (lines `14-32`)
- **Category**: `Reliability & Availability`
- **Evidence**: Banks appends every entry's NIPCode verbatim and passes the slice to settlement.ValidateBanks, which rejects the entire list if any single item has an empty, non-3-to-6-digit, or duplicate bank code.
- **Impact**: If Mono's /v3/banks/list contains even one wallet/fintech row with a missing or duplicate nip_code, the entire bank directory fails and blocks bank selection for every seller.
- **Recommendation**: Filter out entries with empty/invalid nip_code and deduplicate deterministically (or report anomalies via metrics/logs) before calling settlement.ValidateBanks, failing only when the resulting valid list is empty.

### 23. [MEDIUM] Mono ParseWebhook allows missing live_mode even on the live adapter

- **File**: `internal/providers/mono/webhook.go` (lines `54-59`)
- **Category**: `Security & Environment Isolation`
- **Evidence**: ParseWebhook checks if event.Data.LiveMode != nil && *event.Data.LiveMode != c.live. When live_mode is omitted from the JSON payload (LiveMode == nil), the check passes even on the live adapter (c.live == true), unlike debitResponse in mono/mono.go:278 which fails closed when live_mode is missing in live mode.
- **Impact**: A live deployment accepts and enqueues webhooks lacking live_mode instead of failing closed; although server-to-server reconciliation protects ledger postings, unverified-mode traffic can trigger unnecessary reconciliation calls and inbox churn.
- **Recommendation**: Confirm whether Mono always populates live_mode on production webhooks; if so, require event.Data.LiveMode != nil && *event.Data.LiveMode == c.live when c.live is true (and log/count missing live_mode events).

### 24. [MEDIUM] Paystack GetMandate reports unactivated PENDING authorizations as PAUSED, firing spurious MANDATE_REVOKED notices

- **File**: `internal/providers/paystack/paystack.go` (lines `141-150`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: GetMandate maps every authorization with a.Active == false to mandates.Paused. When PostgresProvider.GetMandate (internal/mandates/provider.go:298-330) refreshes an authorization whose local state is still PENDING, it transitions PENDING -> PAUSED and inserts a MANDATE_REVOKED outbox notification.
- **Impact**: Polling or refreshing a Paystack authorization before the buyer finishes bank activation incorrectly marks the mandate PAUSED and emits a spurious "mandate revoked" notification to the buyer.
- **Recommendation**: Distinguish never-activated authorizations from deactivated ones (either via Paystack API fields if available, or by updating PostgresProvider.GetMandate / the adapter contract so an unactivated PENDING mandate does not transition to PAUSED and emit MANDATE_REVOKED when active is still false prior to first activation).

### 25. [MEDIUM] Paystack Banks hardcodes perPage=100 without pagination, silently dropping Nigerian banks

- **File**: `internal/providers/paystack/settlement.go` (lines `13-19`)
- **Category**: `Reliability & Completeness`
- **Evidence**: Banks queries "/bank?country=nigeria&currency=NGN&perPage=100" once without following Paystack pagination metadata or cursors.
- **Impact**: Nigeria has more than 100 commercial banks, MFBs, and fintechs in Paystack's directory; banks beyond the first page of 100 are silently omitted, blocking sellers at those institutions from registering settlement accounts.
- **Recommendation**: Use cursor pagination (use_cursor=true&next=...) or page iteration with a bounded page limit until all banks are collected, deduplicating if needed before calling settlement.ValidateBanks.

### 26. [MEDIUM] Settlement CreateDestination omits email validation and misclassifies pre-creation resolve errors as unknown

- **File**: `internal/providers/paystack/settlement.go` (lines `25-58`)
- **Category**: `Reliability & Error Classification`
- **Evidence**: paystack.CreateDestination does not validate in.Email before posting "primary_contact_email": in.Email, and rejects the already-created subaccount with settlement.ErrUnknown if out.Name != holder.Name (case/whitespace sensitive). flutterwave/settlement.go:17-38 similarly omits in.Email == "" validation and maps errors from the read-only POST /accounts/resolve call (before /subaccounts is invoked) to settlement.ErrUnknown.
- **Impact**: Missing emails trigger avoidable remote 400 failures that strand registrations as settlement.ErrUnknown; Flutterwave pre-creation resolve errors falsely imply a subaccount may have been created; and harmless name normalization on Paystack strands an already-created subaccount.
- **Recommendation**: Validate required email format before making any external call in both Paystack and Flutterwave CreateDestination, return a distinct non-ambiguous error for read-only account-resolve failures prior to subaccount creation, and compare normalized (trimmed/case-folded) account names when validating Paystack's response.

### 27. [LOW] bankdebit enrollment validation, ignored json.Marshal errors, AAD delimiter, and error-path return hygiene

- **File**: `internal/providers/bankdebit/enrollment.go` (lines `55-61, 114, 122, 162, 191, 196, 219`)
- **Category**: `Security & Data Hygiene`
- **Evidence**: (1) Details.Validate (line 57) checks UTF-8 byte lengths without trimming whitespace ("  " passes Name, "     " passes Address), lacks an email max length, and recompiles 3 regexes per call. (2) Create (line 114), Begin (line 196), and Confirm (line 219) ignore json.Marshal errors; if time.Time is out of RFC3339 year range, Begin encrypts "" and platformsettings.Encryptor.Encrypt returns "", nil. (3) Create (line 122) concatenates in.Reference into AuthorizationURL without validating path/query chars. (4) read (line 162) uses unescaped ":" in AAD "bank-debit:"+provider+":"+ref and silently leaves Details empty when cipher == "". (5) Begin (line 191) returns populated v on ownership/state error.
- **Impact**: Minor defense-in-depth, validation, and data-integrity weaknesses around encrypted bank-detail enrollment state.
- **Recommendation**: Trim and validate rune counts + package-level regexes + email bounds in Details.Validate; propagate json.Marshal errors; validate in.Reference before building AuthorizationURL; length-prefix or disallow ":" in AAD components; require non-empty cipher for STARTED/CONFIRMED states; and return Enrollment{} on Begin authorization errors.

### 28. [LOW] bankdebit integration tests silently skip when env var is missing and omit recovery.go RLS coverage

- **File**: `internal/providers/bankdebit/enrollment_integration_test.go` (lines `22-25, 113-116`)
- **Category**: `Testing & Quality Gates`
- **Evidence**: Both integration tests silently call t.Skip when KREDIT_NATIVE_TEST_DB is unset (unlike mono/phase4_persistence_test.go which fails loudly under the integration build tag), and do not test recovery.go (Pending, Review, Resolve) or the bank_debit_operator_read RLS policy.
- **Impact**: CI runs with -tags=integration can silently skip native bank-debit RLS and late-response fencing tests if KREDIT_NATIVE_TEST_DB is misconfigured, leaving recovery.go untested against real PostgreSQL RLS.
- **Recommendation**: Fail rather than skip when the integration build tag is enabled and KREDIT_NATIVE_TEST_DB is unset, and add integration tests covering Pending, Review, Resolve (link and not_created), and bank_debit_operator_read RLS boundaries.

### 29. [LOW] bankdebit.Naira emits malformed decimals for negative kobo inputs

- **File**: `internal/providers/bankdebit/money.go` (lines `11`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: Naira(kobo int64) returns json.Number(fmt.Sprintf("%d.%02d", kobo/100, kobo%100)). For negative inputs such as -50 or -12345, Go's signed remainder produces malformed JSON numbers ("0.-50", "-123.-45"). Current callers guard kobo > 0, so the defect is latent.
- **Impact**: Any future caller passing a negative amount emits invalid JSON or corrupted monetary strings.
- **Recommendation**: Either reject negative kobo (or handle sign explicitly via abs/math.MinInt64 guard) and add tests for 0 and negative inputs in money_test.go.

### 30. [LOW] bankdebit recovery clock-skew cooldown check, PII retention on not_created reset, and non-transactional audit

- **File**: `internal/providers/bankdebit/recovery.go` (lines `23, 67, 73, 95-102`)
- **Category**: `Reliability & Auditability`
- **Evidence**: Review (line 67) compares Go wall clock time.Since(started) against PostgreSQL updated_at instead of evaluating updated_at <= now() - interval '2 minutes' in SQL. Resolve (line 73) checks byte length of reason instead of rune count, leaves details_ciphertext populated after resetting state to DRAFT on action=="not_created" (lines 95-102), ignores json.Marshal error (line 101), and overwrites reviewed_by/review_note in place (while mandate_recovery_handlers.go:70 writes the audit log outside the transaction). Pending (line 23) also calls set_config redundantly.
- **Impact**: App/DB clock skew can shorten or lengthen the 2-minute cooldown; abandoned DRAFT rows retain encrypted bank details unnecessarily; and operator recovery decisions lack transactional immutable audit history.
- **Recommendation**: Check updated_at <= now() - interval '2 minutes' in SQL, use rune counts for reason, clear details_ciphertext on not_created resets, handle json.Marshal errors, and write an immutable audit_events row inside the Resolve transaction.

### 31. [LOW] Flutterwave consent-transfer validation, hardcoded expiry, empty-secret guard, and regex recompile

- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `125-128, 307-315, 332-336`)
- **Category**: `Security & Input Validation`
- **Evidence**: (1) CompleteEnrollment (line 125) validates len(data.Consent.AccountNumber) != 10 without checking all ASCII digits and allows empty data.Consent.AccountName; line 128 hardcodes ExpiresAt to time.Now().Add(10*time.Minute) rather than provider metadata. (2) ParseNotice (line 315) relies on New enforcing len(webhook)>=32 and lacks an explicit c.webhookSecret != "" guard (unlike mono.VerifySecret), and charge.completed (lines 332-336) does not filter for kredit- prefix on shared accounts. (3) LocalReference (line 307) recompiles regexp.MustCompile per call.
- **Impact**: Incomplete consent-transfer display validation, hardcoded expiry display, webhook misconfiguration fragility for zero-value clients, and potential queue noise on shared accounts.
- **Recommendation**: Validate 10 ASCII digits and non-empty AccountName for ConsentTransfer, populate ExpiresAt from provider data if returned, guard c.webhookSecret != "" in ParseNotice, hoist the hex32 regex to a package var, and confirm whether charge.completed should filter for kredit- references on shared accounts.

### 32. [LOW] Monnify safeURL port/host strictness, HMAC-before-size check, regex recompile, and unconditional retries on FAILED

- **File**: `internal/providers/monnify/monnify.go` (lines `175-180, 352-358, 372-384`)
- **Category**: `Security & Reliability`
- **Evidence**: (1) safeURL (lines 175-180) does not lowercase u.Hostname(), does not restrict port (allows non-443 ports like :8443), and allows bare monnify.com or any *.monnify.com subdomain. (2) ParseNotice (lines 378-383) computes HMAC-SHA512 over raw before checking len(raw) > 1<<20 or hex-decode errors. (3) LocalReference (line 373) recompiles regexp.MustCompile per call. (4) GetByReference (lines 352-358) marks every FAILED debit Retryable: true (documented trade-off because Monnify omits decline reasons, though closed/frozen accounts can incur repeated decline fees). (5) GetMandate/Submit/GetByReference status checks are case-sensitive.
- **Impact**: Broader-than-needed hosted redirect host/port policy, wasted HMAC work on oversized direct inputs, unnecessary regex compilation, and potential retry/fee waste on permanent Monnify failures.
- **Recommendation**: Tighten safeURL to lowercase exact hosted checkout host(s) with port empty or "443"; check len(raw) <= 1<<20 and hex signature decoding before hashing in ParseNotice; hoist the hex32 regex to a package var; normalize status casing; and consider surfacing Monnify failure reasons or tighter retry caps when available.

### 33. [LOW] Monnify CreateDestination skips email format check and pre-flight account validation

- **File**: `internal/providers/monnify/settlement.go` (lines `17-36`)
- **Category**: `Reliability & Operations`
- **Evidence**: Unlike paystack/settlement.go and flutterwave/settlement.go, Monnify CreateDestination performs no pre-flight account-name resolution before calling POST /api/v1/sub-accounts, and checks only in.Email == "" without format validation.
- **Impact**: Invalid account numbers or malformed emails fail directly on the mutating sub-account creation endpoint and return settlement.ErrUnknown, forcing unnecessary manual review.
- **Recommendation**: Validate email format and call Monnify's account validation endpoint before creating a sub-account, mapping pre-creation failures to a non-ambiguous error.

### 34. [LOW] Missing log/format redaction on sensitive CustomerInput (BVN) and masked-BVN fallback gap

- **File**: `internal/providers/mono/customer.go` (lines `15-23, 77-80`)
- **Category**: `Security & Privacy`
- **Evidence**: CustomerInput holds raw BVN with json:"bvn" and no String()/GoString()/LogValue() redaction (unlike Enrollment.Details which is json:"-" yet also lacks String/LogValue redaction). CustomerIdentity (lines 77-80) also skips falling back to IdentificationNo if out.Data.BVN is non-empty and masked.
- **Impact**: Any accidental fmt %+v or slog logging of CustomerInput can expose raw BVNs in logs/traces; masked BVN fields block recovery even when IdentificationNo holds the unmasked value.
- **Recommendation**: Implement String(), GoString(), and slog.LogValuer redactors on mono.CustomerInput and bankdebit.Details to mask BVN, account numbers, email, phone, and address, and consider checking bvnPattern.MatchString(out.Data.BVN) before falling back to IdentificationNo.

### 35. [LOW] Mono Submit ignores unknown SettlementRoute.Method and request duplicates httpjson.Decode

- **File**: `internal/providers/mono/mono.go` (lines `151, 242-249, 381-384`)
- **Category**: `Reliability & Code Hygiene`
- **Evidence**: (1) Submit (lines 242-249) ignores any non-empty SettlementRoute.Method other than "provider_split" without rejecting unknown methods. (2) CreateAuthorizationSession (line 151) computes fallback reference from BusinessID+":"+Purpose without UserID/SupplierOrganizationID or escaping. (3) request (lines 381-384) duplicates internal/platform/httpjson.Decode instead of reusing it.
- **Impact**: A typo in SettlementRoute.Method silently submits an unsplit collection instead of failing closed; fallback reference derivation lacks full tenant/buyer disambiguation.
- **Recommendation**: Reject unknown non-empty SettlementRoute.Method values in Submit with collections.NotSubmitted, include UserID and SupplierOrganizationID with safe framing if fallback reference generation is kept, and reuse httpjson.Decode in request.

### 36. [LOW] Mono ParseWebhook skips validReference check on event_id and drops outer event_id when unwrapping root.Data

- **File**: `internal/providers/mono/webhook.go` (lines `46-48, 62-67`)
- **Category**: `Security & Input Validation`
- **Evidence**: ParseWebhook checks only len(event.ID) > 256 (line 65) without validating event.ID with validReference (whitespace-only or control-char IDs pass). When root.Event == "" (lines 46-48), replacing normalized with root.Data drops any outer event_id, falling back to sha256(raw).
- **Impact**: Malformed event_id values containing whitespace/control characters enter the webhook inbox, and whitespace variations in payloads without event_id produce distinct fallback EventIDs.
- **Recommendation**: Validate supplied event.ID with validReference (trimming or rejecting whitespace/control chars), preserve outer event_id when unwrapping root.Data, and consider canonicalizing JSON when hashing fallback EventIDs.

### 37. [LOW] Paystack CancelMandate metadata, webhook pre-check/refund filtering, and URL validation hardening

- **File**: `internal/providers/paystack/paystack.go` (lines `39, 113-119, 152-160, 232, 262-265, 287`)
- **Category**: `Security & Reliability`
- **Evidence**: (1) CancelMandate (line 152-160) omits ProviderAdapter: "paystack" on the returned Mandate and does not re-verify deactivation via GetMandate (unlike Flutterwave and Monnify). (2) ParseWebhook (lines 262-265) computes HMAC-SHA512 before checking len(raw) > 1<<20 or hex-decode errors, and strings.HasPrefix(event.Event, "refund.") (line 287) matches refund.failed/refund.pending (triggering dispute review flags on failed refunds). (3) New (line 39) checks u.Host == "" instead of u.Hostname() == "" and omits u.Fragment == "". (4) hostedAuthorizationURL (lines 113-119) permits bare paystack.com and arbitrary *.paystack.com subdomains rather than exact documented checkout/link hosts. (5) GetByReference (line 232) treats "abandoned" as final ProviderFailed without checking if direct-debit charges ever transition out of "abandoned".
- **Impact**: Minor inconsistencies in return metadata, webhook pre-check ordering, noisy dispute flags on failed refunds, overly broad redirect host/callback checks, and potential premature finality on "abandoned".
- **Recommendation**: Set ProviderAdapter: "paystack" and verify deactivation in CancelMandate; check len(raw) and hex signature before computing HMAC and narrow refund. event matching to processed/created states (or verify via API without flagging failures); validate u.Hostname() != "" and u.Fragment == ""; restrict hostedAuthorizationURL to explicit hosts (link.paystack.co, checkout.paystack.com, link.paystack.com); and confirm Paystack's "abandoned" semantics for direct debit.

### 38. [LOW] ConnectionIdentity depends on mutable API secret keys across all four providers

- **File**: `internal/providers/paystack/settlement.go` (lines `20-24`)
- **Category**: `Reliability & Operations`
- **Evidence**: ConnectionIdentity computes HMAC(c.secret, "kredit-settlement-account:"+c.endpoint) (and monnify includes c.key+c.contract; mono uses c.baseURL). Rotating a provider API secret key changes ConnectionIdentity even though the underlying merchant account is unchanged.
- **Impact**: Routine API key rotation invalidates frozen SettlementRoute.Connection comparisons on Mono (mono/mono.go:244) and breaks settlement registration continuity across all four providers (flutterwave/settlement.go:12, monnify/settlement.go:12, mono/settlement.go:34, paystack/settlement.go:20).
- **Recommendation**: Derive ConnectionIdentity from a stable merchant/account identifier (or store an explicit account identity key / support a previous-key grace list during rotation) instead of tying identity solely to mutable API credentials.

## World-Class Recommendations

- Unify shared provider primitives in a small internal/providers/providerutil (or bankdebit/httpjson) helper: exact decimal kobo/naira parsing (zero big.Rat), strict path-segment validation (rejecting "."/".." and control chars), compiled hex32/phone/bank-code regexes, exact-host/port-443 redirect URL validators, and pre-HMAC body-length + hex checks, eliminating drift across Mono, Paystack, Flutterwave, and Monnify.
- Establish a single cross-adapter contract test suite run against all four collection providers (Mono, Paystack, Flutterwave, Monnify) covering: case-insensitive statuses, reversed/refunded/partial outcomes, missing vs mismatched environment/live_mode flags, dot-segment references, Nigeria midnight-to-01:00 WAT date boundaries, unrelated-event prefix filtering on shared merchant accounts, and HTTP 401 token refresh.
- Fix ConnectionIdentity key-rotation fragility by binding settlement routes to a stable, non-secret provider merchant/account ID (plus optional previous-key migration window) so routine API key rotation never breaks frozen SettlementRoute checks or active collection retries.
- Add Go slog.LogValuer / String() / GoString() redaction methods on mono.CustomerInput, bankdebit.Details, and provider client structs so BVNs, account numbers, API keys, and webhook secrets cannot leak via accidental %+v formatting or structured logs.
- Move Monnify OAuth login out of the global mutex into a context-aware singleflight refresh with a single safe 401 retry, and add circuit-breaker/per-provider latency metrics (status, decline code, latency, parse-skip rate) so provider outages and silent schema drift alert immediately without starving unrelated payment rails.
- Separate direct-debit bank eligibility lists from settlement payout bank directories, add full cursor pagination for Paystack /bank, and cache validated bank lists with stale-while-revalidate fallback so transient directory errors or single malformed rows cannot block customer onboarding.
- Ensure transactional audit logging inside bankdebit Store.Resolve, paginate Store.Pending with cursor + age visibility, clear details_ciphertext when resetting unsubmitted enrollments to DRAFT, and enforce strict fail-closed integration test execution (no silent t.Skip) for bankdebit RLS and recovery flows.
- Complete fee-billing lifecycle parity for partial sweeps and reversals end-to-end across mono/fee_billing.go, mono/mono.go, internal/billing/authorized.go, and internal/billing/bank.go, and run FuzzWebhookParsingAfterAuthentication plus new fuzzers for bankdebit.Kobo and Paystack/Flutterwave/Monnify ParseNotice in CI.

## Files Assigned

- `internal/providers/bankdebit/enrollment.go`
- `internal/providers/bankdebit/enrollment_integration_test.go`
- `internal/providers/bankdebit/enrollment_storage_test.go`
- `internal/providers/bankdebit/money.go`
- `internal/providers/bankdebit/money_test.go`
- `internal/providers/bankdebit/notice.go`
- `internal/providers/bankdebit/recovery.go`
- `internal/providers/flutterwave/audit_complete_json_test.go`
- `internal/providers/flutterwave/banks.go`
- `internal/providers/flutterwave/flutterwave.go`
- `internal/providers/flutterwave/flutterwave_test.go`
- `internal/providers/flutterwave/settlement.go`
- `internal/providers/monnify/audit_complete_json_test.go`
- `internal/providers/monnify/banks.go`
- `internal/providers/monnify/monnify.go`
- `internal/providers/monnify/monnify_test.go`
- `internal/providers/monnify/settlement.go`
- `internal/providers/mono/customer.go`
- `internal/providers/mono/export_phase4_test.go`
- `internal/providers/mono/fee_billing.go`
- `internal/providers/mono/fee_billing_test.go`
- `internal/providers/mono/fuzz_test.go`
- `internal/providers/mono/hosted_url.go`
- `internal/providers/mono/hosted_url_test.go`
- `internal/providers/mono/mono.go`
- `internal/providers/mono/mono_test.go`
- `internal/providers/mono/phase4_contract_test.go`
- `internal/providers/mono/phase4_persistence_test.go`
- `internal/providers/mono/settlement.go`
- `internal/providers/mono/settlement_test.go`
- `internal/providers/mono/webhook.go`
- `internal/providers/paystack/audit_authorization_url_test.go`
- `internal/providers/paystack/audit_complete_json_test.go`
- `internal/providers/paystack/paystack.go`
- `internal/providers/paystack/paystack_test.go`
- `internal/providers/paystack/settlement.go`
