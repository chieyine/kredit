# Audit Shard: `11_internal_platform_ops_config`

- **Wave**: 2
- **Base commit**: `dfc97d6`
- **Files in shard**: 57 (8889 lines)
- **Files inspected**: 57
- **Findings**: 28 (critical: 0, high: 6, medium: 10, low: 12)

## Summary

Completed an exhaustive line-by-line audit of all 57 files in shard 11_internal_platform_ops_config at commit dfc97d6, cross-checking callers, access-control helpers, and SQL migrations to verify every finding and avoid false positives or duplicates of fixes in 18f799d..dfc97d6. Found 28 verified issues: 6 High, 10 Medium, and 12 Low — zero Critical issues. Highest-impact risks are: (1) fee waiver snapshot/state bugs ignoring collected_kobo in operations/approvals.go and operations/postgres.go; (2) suspend_user allowing platform_admin to suspend platform_owner or self; (3) incomplete credential clearing during connector endpoint/adapter retargeting in config/admin_connections.go; (4) SSRF and secret-validation gaps in notification connectors (platformsettings/registry.go) and unpinned Mono identity/retained endpoints (config/config.go, config/retained_providers.go); and (5) medium issues around River retry max_attempts, stale owner_id and 11-table SHARE locks in financial review, whitespace-padded JSON null bypasses, database/provider URL validation edge cases, log redaction gaps, and Prometheus metric name collisions.

## Findings

### 1. [HIGH] Connector retarget only clears tokenField and carries webhook secrets/API keys to new endpoints

- **File**: `internal/config/admin_connections.go` (lines `218-261`)
- **Category**: `security_authz`
- **Evidence**: When endpointChanged is true (lines 218-230), line 253 skips preserving previous credentials only for the single field matching tokenField. Other kind=="password" fields (CollectionWebhookSecret, CollectionAPIKey, IdentityWebhookSecret) are still copied from previous/base env on lines 256-260 when left blank. Additionally, line 219 detects adapter changes only for integrations.runtime.collections, omitting IdentityAdapter changes on integrations.runtime.identity.
- **Impact**: Retargeting a collection or identity connector to a new HTTPS endpoint (including via a disabled retarget followed by an enable) or switching IdentityAdapter can silently carry the previous recipient's webhook signing secret or API key to the new host/adapter, risking credential disclosure or broken signature boundaries.
- **Recommendation**: When endpointChanged is true, skip carrying forward all kind=="password" fields (not only tokenField), and also treat IdentityAdapter changes on integrations.runtime.identity as endpointChanged. Require explicit re-entry of all relevant secrets when enabling a retargeted connector.

### 2. [HIGH] Mono identity and non-active retained Mono endpoints are not pinned to api.withmono.com

- **File**: `internal/config/config.go` (lines `628-643`)
- **Category**: `security_authz`
- **Evidence**: internal/config/config.go:628-643 validates live_sk_ and validateProductionURL for IdentityAdapter=="mono" without requiring IdentityProviderEndpoint == "https://api.withmono.com". internal/config/retained_providers.go:96-107 (RetainedIdentities) likewise never pins a.Endpoint for a.Adapter=="mono", and lines 53-62 (RetainedCollections) pin "https://api.withmono.com" only when connection.Name == c.MonoAccount() && c.MonoSecretKey != "". Also retained_providers.go:33 reserves only literal "mono-sweep" rather than c.MonoAccount(), and line 66 skips adapter equality when connection.Adapter == "" while c.CollectionAdapter != "connector".
- **Impact**: A production live Mono secret key (live_sk_...) can be sent to an arbitrary HTTPS host for identity lookups or non-active retained accounts, enabling accidental or malicious exfiltration of live banking/identity credentials. Custom Mono account names can also collide with retained non-Mono connectors.
- **Recommendation**: Pin Endpoint == "https://api.withmono.com" whenever Adapter == "mono" in config.go:628-643, retained_providers.go:53-62, and retained_providers.go:96-107. In retained_providers.go, reserve c.MonoAccount() instead of only literal "mono-sweep" and normalize empty connection.Adapter to "connector" before comparing with c.CollectionAdapter.

### 3. [HIGH] financialSnapshot overstates accrued_kobo by ignoring collected_kobo

- **File**: `internal/operations/approvals.go` (lines `79-91`)
- **Category**: `financial_correctness`
- **Evidence**: Line 79 computes accrued fees as COALESCE((SELECT sum(amount_kobo-waived_kobo) FROM app.fees WHERE obligation_id=$1::uuid AND state='accrued'),0) without subtracting collected_kobo, whereas internal/operations/postgres.go:270 computes amount_kobo-waived_kobo-collected_kobo and db/migrations/140_split_fee_allocation.sql:2 constrains collected_kobo+waived_kobo<=amount_kobo.
- **Impact**: For obligations with partially collected split-settlement fees, financialSnapshot records an inflated accrued_kobo balance, allowing fee_waiver proposals that exceed the actually uncollected fee amount to pass validateChange (line 90) and only fail at final approval inside waiveFeeLinesTx, creating unapprovable pending proposals and misleading immutable snapshots.
- **Recommendation**: Compute accrued available fees as COALESCE((SELECT sum(amount_kobo-waived_kobo-collected_kobo) FROM app.fees WHERE obligation_id=$1::uuid AND state='accrued' AND amount_kobo>waived_kobo+collected_kobo),0) and add a regression test with partially collected fees.

### 4. [HIGH] Waiving remainder of a partially collected fee leaves state stuck in 'accrued'

- **File**: `internal/operations/postgres.go` (lines `305-315`)
- **Category**: `financial_correctness`
- **Evidence**: Line 310 updates app.fees with: UPDATE app.fees SET waived_kobo=waived_kobo+$2,state=CASE WHEN waived_kobo+$2=amount_kobo THEN 'waived' ELSE state END WHERE id=$1::uuid — ignoring collected_kobo when checking whether the fee line is settled.
- **Impact**: When a fee line was partially collected (collected_kobo > 0) and the remaining uncollected balance is waived, waived_kobo+$2 is strictly less than amount_kobo, so state remains 'accrued' indefinitely instead of transitioning to a terminal state, distorting operational queries and billing state machines that filter on state='accrued'.
- **Recommendation**: Check waived_kobo+$2+collected_kobo=amount_kobo when transitioning state (for example, setting 'waived' when collected_kobo=0 and 'paid' or a dedicated 'settled' status when collected_kobo>0, aligning with the app.fees state CHECK constraint and downstream reporting).

### 5. [HIGH] suspend_user allows platform_admin to suspend platform_owner accounts or self-suspend

- **File**: `internal/platformops/controls.go` (lines `345-354`)
- **Category**: `security_authz`
- **Evidence**: case "suspend_user" (lines 345-354) requires only PermissionSuspendAccounts (granted to platform_admin as well as platform_owner in internal/access/roles.go:90), then updates app.users SET status='suspended' and revokes all active sessions without checking the target user's roles or rejecting in.TargetID == actorID.
- **Impact**: A platform_admin (who lacks PermissionPlatformOwner) can suspend a co-owner or platform_owner with an expiring/secondary assignment and revoke all their sessions — db/migrations/089_owner_lifecycle_guard.sql only blocks removing the last active non-expiring owner. An operator can also self-suspend accidentally. GrantRole/RevokeRole enforce owner/break-glass/self-action guards that suspend_user bypasses.
- **Recommendation**: Reject in.TargetID == actorID in suspend_user. While holding advisory lock 746219830045 (already acquired by LockPlatformAuthority), check the target's active platform roles: require PermissionPlatformOwner to suspend a platform_owner and PermissionBreakGlass to suspend a platform_admin or access_administrator.

### 6. [HIGH] Notification connector validation allows loopback, private, and metadata URLs and omits secret hardening

- **File**: `internal/platformsettings/registry.go` (lines `169-217`)
- **Category**: `security_authz`
- **Evidence**: validateNotificationConnector (lines 197-217) enforces only https scheme, non-empty hostname, no userinfo/query/fragment, and single-line non-empty token. Unlike config.validateProductionURL, it permits localhost, 127.0.0.1, 169.254.169.254, and RFC1918/link-local addresses. For the generic connector adapter (lines 175-177) there is no minimum token length or placeholder check; for meta/sendly (lines 169-190), WebhookSecret/VerifyToken lack CR/LF checks and meta/mesaj Token lacks length checks. Combined with internal/notifications/webhook.go:36 (default http.Client with no DialContext IP filter), requests reach internal/metadata hosts.
- **Impact**: A compromised or misconfigured admin settings write can configure notification connectors to POST authenticated payloads to loopback, private-network, or cloud-metadata HTTPS endpoints (SSRF/credential leak), or save trivial/CR-LF-bearing secrets.
- **Recommendation**: Reject localhost, loopback, unspecified, link-local, multicast, and private IPs (plus DNS-resolved private IPs via a custom DialContext in the HTTP clients) for notification connector endpoints; enforce CR/LF rejection and minimum length/strength checks on Token, WebhookSecret, VerifyToken, and From across all adapters.

### 7. [MEDIUM] Whitespace-padded JSON null bypasses required-field guards in policy and runtime connection decoders

- **File**: `internal/businesspolicy/policy.go` (lines `186-191`)
- **Category**: `security_authz`
- **Evidence**: internal/businesspolicy/policy.go:188 checks if !ok || string(b) == "null" and internal/platformsettings/runtime_connections.go:120 checks if !ok || string(value) == "null". json.RawMessage preserves surrounding whitespace (e.g., " null" or "null\n"), and json.Unmarshal([]byte(" null"), &target) succeeds as a no-op leaving Go zero values (false, 0, "").
- **Impact**: Whitespace-padded JSON nulls bypass the required-field guard in both business policies and runtime connections, silently disabling switches (collections_enabled, automatic_collection, payment_claims, RealCollections), clearing allowed_industries (removing industry restrictions when deployment allowlist is blank), or zeroing numeric caps (max_suppliers, max_buyers, max_principal_kobo, max_exposure_kobo, PilotMaxPrincipalKobo).
- **Recommendation**: Compare bytes.Equal(bytes.TrimSpace(b), []byte("null")) in both businesspolicy.Values.UnmarshalJSON and platformsettings.DecodeRuntimeConnection, and add unit tests covering whitespace-padded nulls for bool, number, and string fields.

### 8. [MEDIUM] Flutterwave and Monnify config validation omits CR/LF and secret-quality checks

- **File**: `internal/config/config.go` (lines `390-407`)
- **Category**: `security_authz`
- **Evidence**: Paystack (line 383) checks CR/LF and connector adapters (line 642) call validateSecret, but flutterwave (lines 397-400) checks only FLWSECK prefix, TEST substring, and len(CollectionWebhookSecret)>=32 (no CR/LF or placeholder/repetition check), and monnify (lines 401-403) checks only non-empty CollectionProviderToken, CollectionAPIKey, and CollectionContractCode.
- **Impact**: Header-injectable (CR/LF), placeholder, or low-entropy credentials can pass startup/save validation for Flutterwave and Monnify in production.
- **Recommendation**: Reject CR/LF in all native collector credentials in all environments and run validateSecret (or equivalent length/placeholder/repetition checks) on Flutterwave secret/webhook keys and Monnify secret/API key in production.

### 9. [MEDIUM] Production URL and database URL validators leave metadata/private IP and query-override gaps

- **File**: `internal/config/config.go` (lines `726-758`)
- **Category**: `security_authz`
- **Evidence**: validateProductionURL (lines 726-740) rejects only localhost, loopback, and unspecified IPs, allowing RFC1918, link-local (169.254.169.254, fe80::/10), and multicast addresses for external provider endpoints. validateProductionDatabaseURL (lines 742-758) checks only parsed.Query().Get("sslmode") (first parameter only), allows duplicate sslmode parameters and host/hostaddr query overrides (e.g. ?host=localhost), and permits sslmode=require without certificate verification.
- **Impact**: External provider endpoints are not protected against pointing at cloud metadata or private internal services. Database URL validation can disagree with pgx/libpq connection parsing when duplicate sslmode or host/hostaddr query parameters are present, potentially weakening TLS or bypassing the non-local check.
- **Recommendation**: Separate external provider URL validation from internal URL validation and block IsPrivate(), IsLinkLocalUnicast(), IsLinkLocalMulticast(), and IsMulticast() for external connectors. Validate production database URLs via pgconn.ParseConfig (or reject duplicate sslmode and host/hostaddr query parameters) and prefer verify-ca/verify-full.

### 10. [MEDIUM] Prometheus exporter can emit duplicate metric families when dotted and underscored names collide

- **File**: `internal/observability/store.go` (lines `74-142`)
- **Category**: `observability`
- **Evidence**: metricName (lines 74-88) permits both '.' and '_', while Prometheus() (lines 124, 134) maps '.' to '_' via strings.ReplaceAll(key, ".", "_") without merging duplicate keys.
- **Impact**: If both a dotted and underscored metric name (e.g., http.requests and http_requests) are recorded, Prometheus() emits two separate # TYPE blocks for the same metric name, causing Prometheus/OpenMetrics scrapers to reject the entire scrape payload.
- **Recommendation**: Normalize '.' to '_' inside metricName() (or merge colliding counters and duration summaries before rendering in Prometheus()).

### 11. [MEDIUM] ProposeChange locks active obligation before idempotency check and skips microsecond truncation

- **File**: `internal/operations/approvals.go` (lines `173-187`)
- **Category**: `reliability_concurrency`
- **Evidence**: ProposeChange invokes financialSnapshot(ctx, tx, in.ObligationID, true) on line 173 (locking the obligation and schedule rows and rejecting non-ACTIVE obligations) before checking idempotency in app.admin_change_requests on line 178. Line 178 also compares expires_at=$7 against untruncated in.ExpiresAt (unlike businesspolicy/store.go:196, which truncates to time.Microsecond to match PostgreSQL timestamptz precision).
- **Impact**: Exact retries fail with "proposal ID was reused with different details" when in.ExpiresAt contains sub-microsecond nanoseconds, and fail with "only an active obligation can be changed" if the obligation closed/settled after the original proposal succeeded — breaking safe idempotent retry semantics.
- **Recommendation**: Truncate in.ExpiresAt = in.ExpiresAt.Truncate(time.Microsecond) at function entry and perform the idempotency lookup against app.admin_change_requests before calling financialSnapshot(..., true).

### 12. [MEDIUM] operations/postgres.go drops caller context, omits ActionType on replay, and leaves ListForOrganization unbounded

- **File**: `internal/operations/postgres.go` (lines `57-62`)
- **Category**: `reliability_concurrency`
- **Evidence**: adjust (line 57) ignores caller context and creates db.WithTenantContext(context.Background(), actor, org); loadOperationTx replay comparison (line 96) omits existing.ActionType != kind; ListForOrganization (lines 226-247) executes an unbounded SELECT without LIMIT or db.SetTenantContext.
- **Impact**: Cancelled or timed-out adjustments cannot abort DB work and continue holding row locks on app.obligations and app.fees. Organizations with large operational histories trigger unbounded memory usage on ListForOrganization (invoked by feeWaivers in internal/web/runtime.go:692).
- **Recommendation**: Add context-aware WriteOff/WaiveFee methods so HTTP request cancellation propagates cleanly, verify existing.ActionType != kind on replay, and add bounded pagination (plus a dedicated SUM SQL query for feeWaivers instead of loading every row).

### 13. [MEDIUM] Log sanitization misses JSON-quoted secrets, key prefixes, non-error structs, and double-slash/bank-authorization paths

- **File**: `internal/platform/logging/sanitize.go` (lines `9-56`)
- **Category**: `security_privacy`
- **Evidence**: (1) sanitize.go:9 sensitiveValuePattern misses JSON-quoted pairs (e.g. "token": "abc"), spaced "=", contact/auth fields (phone=, email=, cookie:, authorization:, api_key=), and provider key prefixes (sk_live_, sk_test_, live_sk_, test_sk_, FLWSECK). (2) logging.go:78-85 sensitiveMetadataKey omits api_key, apikey, credential, private_key, signature, verif-hash, and mono-sec-key. (3) logging.go:67-76 redacts KindAny only if it implements error, leaving structs/maps/[]byte under neutral keys unredacted. (4) sanitize.go:30-56 SafePath skips redacting tokens after empty segments (/api/v1/receipts//<token>), matches parent segments case-sensitively, and omits bank-authorization (internal/web/server.go:495-496).
- **Impact**: Secrets, opaque bearer links/bank-authorization references, API keys, or customer PII appearing in JSON error strings, structured non-error attrs, or malformed/double-slash URL paths can leak into application logs.
- **Recommendation**: Broaden sensitiveValuePattern to cover JSON-quoted fields, spaced delimiters, contact/auth fields, and provider key prefixes; extend sensitiveMetadataKey with api_key/apikey/credential/private_key/signature/verif-hash; clean/collapse slashes, lowercase segment matching, and add bank-authorization in SafePath; and redact or stringify non-error KindAny values safely.

### 14. [MEDIUM] retry_job and retry_webhook requeue discarded River jobs without raising max_attempts

- **File**: `internal/platformops/controls.go` (lines `326-344`)
- **Category**: `reliability_concurrency`
- **Evidence**: Both case "retry_job" (line 327) and case "retry_webhook" (line 339) execute UPDATE jobs.river_job SET state='available',scheduled_at=now(),finalized_at=NULL WHERE ... AND state IN ('retryable','discarded','cancelled') without updating max_attempts.
- **Impact**: Discarded jobs have typically already reached attempt == max_attempts. Resetting only state='available' without raising max_attempts causes River retry handling to exhaust immediately or fail silently after the command records state='APPLIED', leaving failed webhooks and jobs permanently stuck.
- **Recommendation**: Bump max_attempts (e.g., max_attempts = GREATEST(max_attempts, attempt + 1) up to a bounded cap) when requeuing discarded/cancelled jobs, and include attempt and max_attempts in preview impact and command result metadata.

### 15. [MEDIUM] Resolving one financial review acquires SHARE table locks on 11 core financial tables

- **File**: `internal/platformops/financial_review.go` (lines `111-125`)
- **Category**: `reliability_concurrency`
- **Evidence**: Line 116 invokes app.financial_review_differences(true), which (db/migrations/119_launch_financial_boundaries.sql:81) runs LOCK TABLE app.obligations,app.credit_requests,app.payments,app.collection_attempts,app.settlement_events,app.repayment_schedules,app.schedule_items,app.disputes,ledger.transactions,ledger.postings,ledger.accounts IN SHARE MODE while the transaction already holds advisory locks ('financial-review-refresh' and 746219830045) plus row locks on platform_role_assignments, users, and financial_review_cases.
- **Impact**: Resolving any single financial review case stalls all concurrent tenant writes (payments, collections, activations, disputes, ledger postings) across the entire platform until the full discrepancy view completes, creating severe lock-contention and availability risk as data volume grows.
- **Recommendation**: Verify resolution against targeted per-case queries with row-level FOR SHARE locks scoped to (kind, target_id) rather than platform-wide SHARE table locks on all 11 tables, or run full-portfolio consistency checks asynchronously with a bounded lock_timeout.

### 16. [MEDIUM] RefreshFinancialReviews retains stale owner_id on reopen and queries discrepancies twice

- **File**: `internal/platformops/financial_review.go` (lines `16-57`)
- **Category**: `reliability_concurrency`
- **Evidence**: RefreshFinancialReviews (lines 25-29) runs ON CONFLICT(kind,target_id) DO UPDATE SET expected=EXCLUDED.expected,actual=EXCLUDED.actual,last_seen_at=now(),state='OPEN',resolved_at=NULL — leaving owner_id populated from the prior resolved case and always recording action='DETECTED' (line 48). Line 52 calls app.financial_review_differences(false) a second time in the same Read Committed transaction. Line 16 also omits a nil check on s/s.pool and a context timeout.
- **Impact**: A reappearing financial discrepancy stays locked to the previous (possibly revoked or inactive) reviewer, preventing others from claiming it without platform-owner takeover. Double evaluation of the multi-table discrepancy view doubles DB cost and can observe inconsistent snapshots.
- **Recommendation**: Reset owner_id = NULL (and emit 'REOPENED' when OLD state was 'RESOLVED') on reopen, materialize app.financial_review_differences(false) once into a CTE/slice within the transaction, and add a nil guard plus context.WithTimeout.

### 17. [LOW] WatchConnections shares timeout between config reload and heartbeat and overrides APP_REVISION

- **File**: `internal/config/watch_connections.go` (lines `40-94`)
- **Category**: `reliability_concurrency`
- **Evidence**: Line 70 creates a single 5s checkCtx shared by ApplyStoredConnections (line 71) and the heartbeat UPSERT (line 82). Line 71 passes applied rather than the immutable env-only base config. Lines 42-48 let vcs.revision overwrite an explicit APP_REVISION environment variable.
- **Impact**: A slow settings read/decrypt near 5s starves the instance heartbeat write, causing false stale/offline diagnostics and blocking AdminConfigAutoApply restarts (line 91 requires writeErr == nil). Passing applied leaves deleted settings populated in memory during watch validation (though version diff still catches removal).
- **Recommendation**: Give the heartbeat write its own bounded context (e.g., 2s), pass the immutable env-only base config to ApplyStoredConnections, and only fall back to vcs.revision when APP_REVISION is unset.

### 18. [LOW] In-memory operations store uses timestamp idempotency keys and leaves orphan ledger entries on callback failure

- **File**: `internal/operations/store.go` (lines `88-105`)
- **Category**: `financial_correctness`
- **Evidence**: Lines 91 and 93 generate ledger idempotency keys using fmt.Sprint(s.now().UnixNano()), and lines 98-102 do not compensate/reverse the committed ledger posting if s.applyAdjustment returns an error.
- **Impact**: In-memory/dev/test mode can collide on idempotency keys under rapid or fixed-clock execution, and a failing applyAdjustment callback leaves the in-memory ledger permanently out of sync with the obligation balance.
- **Recommendation**: Use identifier.New() (or caller-supplied key) for the ledger key and validate or run applyAdjustment before committing/with rollback compensation on failure.

### 19. [LOW] SafeError byte-slices at 512 bytes and can split multi-byte UTF-8 characters

- **File**: `internal/platform/logging/logging.go` (lines `119-121`)
- **Category**: `observability`
- **Evidence**: SafeError line 120 truncates using detail[:512] (byte slicing).
- **Impact**: Multi-byte UTF-8 characters (such as the 3-byte Naira sign ₦) straddling byte 512 are split mid-sequence, emitting invalid UTF-8 in structured JSON logs.
- **Recommendation**: Truncate at a valid UTF-8 rune boundary before returning.

### 20. [LOW] ExecuteCommand replay query lacks deterministic id DESC tie-breaker

- **File**: `internal/platformops/controls.go` (lines `285-287`)
- **Category**: `reliability_concurrency`
- **Evidence**: ExecuteCommand line 286 orders LATERAL operations_command_events by ORDER BY occurred_at DESC LIMIT 1 without the , id DESC tie-breaker used in ReplayCommand (line 76) and FinishExternalCommand (internal/platformops/external_commands.go:115).
- **Impact**: If two command events share the same occurred_at timestamp, idempotent replay in ExecuteCommand can nondeterministically return the earlier event state instead of the latest event.
- **Recommendation**: Add , id DESC to the ORDER BY clause in ExecuteCommand's replay query.

### 21. [LOW] Unreachable external-command branches remain in ExecuteCommand

- **File**: `internal/platformops/controls.go` (lines `305-399`)
- **Category**: `maintainability`
- **Evidence**: ExecuteCommand immediately delegates ExternalCommand(in.Type) to FinishExternalCommand at lines 251-253, leaving lines 305-307 (PreflightVersion override) and lines 386-399 (resolve_unknown_submission, retry_collection, cancel_collection switch cases) unreachable.
- **Impact**: Dead code obscures the real execution path for external bank commands and risks future security or audit fixes being applied to the wrong branch.
- **Recommendation**: Remove the unreachable external-command branches and PreflightVersion override from ExecuteCommand.

### 22. [LOW] Swallowed solo-owner query errors and missing expiry/type guard on lift_risk_hold UPDATE

- **File**: `internal/platformops/controls.go` (lines `378-381`)
- **Category**: `reliability_concurrency`
- **Evidence**: internal/businesspolicy/store.go:307 and internal/operations/approvals.go:281 ignore errors returned by the solo_owner mode lookup (_ = tx.QueryRow(...).Scan(&isSoloOwner)). internal/platformops/controls.go:380 updates app.risk_holds without repeating AND target_type=$5 AND expires_at>now() (checked unlocked earlier at line 233).
- **Impact**: Transient DB errors during solo-owner verification fail closed (safe) but surface misleading authorization errors; a hold expiring concurrently between preview and update can still be marked lifted.
- **Recommendation**: Propagate unexpected DB errors from the solo_owner queries in businesspolicy/store.go and operations/approvals.go, and add AND target_type=$5 AND expires_at>now() to lift_risk_hold's UPDATE predicate.

### 23. [LOW] Diagnostics can emit negative webhook age and executes unbounded full-ledger scan

- **File**: `internal/platformops/controls.go` (lines `452-496`)
- **Category**: `reliability_concurrency`
- **Evidence**: Diagnostics line 452 omits GREATEST(0, ...) when calculating oldest_unprocessed_seconds (unlike line 471 for queues), and line 490 scans all rows of ledger.transactions LEFT JOIN ledger.postings without a per-query statement timeout.
- **Impact**: Clock skew can emit negative webhook ages, and full-ledger drift aggregation can degrade database responsiveness during incident diagnostics as ledger volume grows.
- **Recommendation**: Wrap the webhook age calculation in GREATEST(0, ...), apply a bounded context/statement_timeout inside Diagnostics, and consider an incremental/materialized ledger-drift check.

### 24. [LOW] External command queries fail to COALESCE nullable request_hash

- **File**: `internal/platformops/external_commands.go` (lines `50-55`)
- **Category**: `reliability_concurrency`
- **Evidence**: BeginExternalCommand (line 50) and FinishExternalCommand (line 115) scan nullable column request_hash (db/migrations/058_operations_intent_integrity.sql:2) directly into a plain Go string, unlike ReplayCommand (controls.go:76) and ExecuteCommand (controls.go:286) which use COALESCE(c.request_hash,'').
- **Impact**: Any legacy operations_commands row with NULL request_hash causes a pgx NULL scan error instead of cleanly reporting an unverifiable command mismatch.
- **Recommendation**: Use COALESCE(request_hash,'') in both BeginExternalCommand and FinishExternalCommand.

### 25. [LOW] GrantRole overwrites active role provenance and RevokeRole counts inactive admin users

- **File**: `internal/platformops/store.go` (lines `506-560`)
- **Category**: `security_auditability`
- **Evidence**: GrantRole (lines 506-514) uses ON CONFLICT(user_id,role) WHERE revoked_at IS NULL DO UPDATE to overwrite reason, expires_at, granted_by, and granted_at in place. RevokeRole (line 554) counts active platform_admin assignments without joining app.users WHERE status='active'.
- **Impact**: In-place upsert discards prior grant provenance inside app.platform_role_assignments (leaving only the HTTP handler's audit log), and suspended/closed users with unrevoked platform_admin rows can allow the last active platform_admin to self-revoke.
- **Recommendation**: Append a new row (revoking the superseded row) or record an immutable role-change event row inside the transaction, and join app.users u ON u.id=user_id WHERE u.status='active' in RevokeRole's self-revocation check.

### 26. [LOW] Settings crypto retains AAD-less legacy fallback, reuses AES key for HMAC, and reads env implicitly

- **File**: `internal/platformsettings/crypto.go` (lines `38-160`)
- **Category**: `cryptography`
- **Evidence**: Decrypt (lines 127-130) permits unprefixed ciphertexts to decrypt with aad = nil (no setting-key binding). SecretFingerprint (lines 154-160) reuses e.key directly as the HMAC key instead of deriving a dedicated subkey. NewEncryptor (lines 38-41) implicitly reads os.Getenv("SETTINGS_ENCRYPTION_KEY") when key == "".
- **Impact**: Un-migrated legacy ciphertexts without the k1. prefix remain transferable across setting rows without failing GCM authentication, and reusing the AES key directly for HMAC departs from strict subkey separation. Implicit env fallback can surprise callers/tests passing an intentionally empty key.
- **Recommendation**: Re-encrypt any remaining legacy unprefixed rows and remove the aad = nil fallback; derive a dedicated HMAC subkey for SecretFingerprint; and split env loading into NewEncryptorFromEnv().

### 27. [LOW] SetGovernance lacks optimistic concurrency control and in-transaction owner authority lock

- **File**: `internal/platformsettings/store.go` (lines `403-455`)
- **Category**: `security_authz`
- **Evidence**: SetGovernance (lines 403-455) takes no expectedVersion (last-write-win on concurrent toggles) and does not call access.LockPlatformAuthority(ctx, tx, actorID, access.PermissionPlatformOwner) inside the transaction, relying solely on the HTTP handler's pre-check.
- **Impact**: Concurrent governance updates can silently overwrite each other, and a future internal caller or mid-request owner revocation could flip between delegated_team and solo_owner without atomic in-transaction authorization verification.
- **Recommendation**: Require LockPlatformAuthority(..., PermissionPlatformOwner) inside SetGovernance's transaction and add an optimistic concurrency version check on app.platform_governance.

### 28. [LOW] EvaluateWith cannot represent an unreadable saved WhatsApp setting (fails open to env)

- **File**: `internal/readiness/readiness.go` (lines `41-86`)
- **Category**: `reliability_concurrency`
- **Evidence**: EvaluateWith (lines 41-47) treats nil as "no saved override, use env config", giving callers (such as internal/web/runtime.go:496-500) no way to signal that reading/decrypting the saved WhatsApp setting failed. Line 86 preallocates len(checks)+1 instead of len(checks)+7.
- **Impact**: If a saved disabled WhatsApp configuration becomes unreadable or fails decryption, readiness falls back to stale deployment env variables and can falsely report phone_sign_in_channel as passed.
- **Recommendation**: Pass an explicit lookup error/state into EvaluateWith so an unreadable saved WhatsApp connector fails phone_sign_in_channel closed, and preallocate gates with len(checks)+7.

## World-Class Recommendations

- Unify secret, endpoint, and SSRF validation into one shared package reused by config.Validate, retained_providers, platformsettings/registry.go, and outbound HTTP DialContext guards so every external integration (runtime, retained, notification) enforces identical TLS, non-private IP, provider-host pinning, CR/LF, and entropy rules.
- Adopt strict JSON decoding (DisallowUnknownFields, trimmed-null checks, single-value enforcement, duplicate-key rejection) via a shared helper for businesspolicy.Values, platformsettings.DecodeRuntimeConnection, and operations.ChangeProposal — eliminating the whitespace-null bypass class across all admin-edited financial and connector payloads.
- Enforce defense-in-depth authorization inside store transactions (matching LockPlatformAuthority in platformops/controls.go) for SetGovernance, ChangeContext, ProposeChange/DecideChange, and target-role hierarchy checks in suspend_user/restore_user so no future caller or mid-flight revocation can bypass RBAC.
- Replace global SHARE table locks in DecideFinancialReview('resolve') and full-ledger GROUP BY scans in Diagnostics with targeted per-case verification and incremental/indexed reconciliation projections, keeping interactive admin operations O(1) with respect to total ledger size.
- Establish a single immutable canonical lock-ordering doc and test suite covering advisory locks (746219830045, 'financial-review-refresh', 'kredit-runtime-connections', 'external-operation:*', 'operation:*', hashtextextended(obligation, 73421)) and row locks (users -> role assignments -> obligations -> schedule_items -> fees -> admin_change_requests) to prevent regressions into deadlocks.
- Migrate platformsettings encrypted values to a strict envelope format (k1. with dedicated AES-GCM and HMAC subkeys via HKDF) with a one-time backfill verification, then delete the AAD-less legacy decryption path and support dual-key root rotation cleanly.
- Thread context.Context through operations.Service (replacing context.Background() in adjust), add bounded pagination everywhere (ListForOrganization, Diagnostics, financial review cases), and add schedule_id/obligation_id scoping in the schedule_amendment UPDATE statement for defense in depth.
- Add negative/adversarial unit and integration tests for partially collected fee waivers, multi-owner suspend_user attempts, disabled endpoint retargeting with webhook secrets/API keys, whitespace-padded JSON nulls, SSRF/IPv6-mapped/duplicate-sslmode URLs, discarded River job retries, reopened financial reviews, and dotted-vs-underscored Prometheus metric collisions.

## Files Assigned

- `internal/businesspolicy/policy.go`
- `internal/businesspolicy/policy_test.go`
- `internal/businesspolicy/store.go`
- `internal/businesspolicy/store_test.go`
- `internal/config/admin_connections.go`
- `internal/config/admin_connections_test.go`
- `internal/config/bootstrap.go`
- `internal/config/config.go`
- `internal/config/config_test.go`
- `internal/config/mono_production_test.go`
- `internal/config/native_collectors_test.go`
- `internal/config/public_connections.go`
- `internal/config/public_connections_test.go`
- `internal/config/retained_providers.go`
- `internal/config/watch_connections.go`
- `internal/observability/financial.go`
- `internal/observability/phase5_financial_integration_test.go`
- `internal/observability/phase5_financial_test.go`
- `internal/observability/store.go`
- `internal/observability/store_test.go`
- `internal/observability/tracer.go`
- `internal/observability/tracer_test.go`
- `internal/operations/approvals.go`
- `internal/operations/ledger_posting_test.go`
- `internal/operations/postgres.go`
- `internal/operations/postgres_test.go`
- `internal/operations/store.go`
- `internal/operations/store_test.go`
- `internal/platform/httpjson/decode.go`
- `internal/platform/httpjson/decode_test.go`
- `internal/platform/logging/logging.go`
- `internal/platform/logging/sanitize.go`
- `internal/platform/logging/sanitize_test.go`
- `internal/platform/txcleanup/cleanup.go`
- `internal/platformops/controls.go`
- `internal/platformops/controls_test.go`
- `internal/platformops/directory_postgres_test.go`
- `internal/platformops/external_commands.go`
- `internal/platformops/external_commands_test.go`
- `internal/platformops/financial_review.go`
- `internal/platformops/provider_work.go`
- `internal/platformops/request_recovery.go`
- `internal/platformops/store.go`
- `internal/platformsettings/connector_test.go`
- `internal/platformsettings/crypto.go`
- `internal/platformsettings/crypto_root_test.go`
- `internal/platformsettings/guide_catalog.json`
- `internal/platformsettings/owner_lifecycle_integration_test.go`
- `internal/platformsettings/registry.go`
- `internal/platformsettings/runtime_connections.go`
- `internal/platformsettings/store.go`
- `internal/platformsettings/store_test.go`
- `internal/platformsettings/website_content.go`
- `internal/platformsettings/website_guides.go`
- `internal/platformsettings/website_guides_test.go`
- `internal/readiness/readiness.go`
- `internal/readiness/readiness_test.go`
