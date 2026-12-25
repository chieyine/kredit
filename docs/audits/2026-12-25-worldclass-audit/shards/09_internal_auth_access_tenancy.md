# Audit Shard: `09_internal_auth_access_tenancy`

- **Wave**: 2
- **Base commit**: `dfc97d6`
- **Files in shard**: 44 (6734 lines)
- **Files inspected**: 44
- **Findings**: 21 (critical: 0, high: 5, medium: 12, low: 4)

## Summary

Completed exhaustive file-by-file audit of all 44 files in shard 09_internal_auth_access_tenancy at commit dfc97d6 (cross-checked against callers, SQL migrations, and commit f5c66eb so already-fixed items are excluded). Overall security posture benefits from strong foundations—PostgreSQL RLS, explicit security-definer helpers, constant-time HMAC/TOTP checks, MFA throttling/replay tracking, rejection-sampled OTP generation, strict publictoken encoding, and explicit column allowlists in privacy exports—but 21 concrete issues remain (5 High, 12 Medium, 4 Low). Highest-priority risks are: (1) holding the global exclusive advisory lock and DB transaction across a second DB lookup and external HTTP delivery in ReviewRecovery, (2) a confirmed lock-order deadlock between auth.StepUpSession and usercontrol.CompleteRecovery, (3) ignored crypto/rand.Read errors in usercontrol recovery tokens and backup codes, (4) separation-of-duties collapse across PlatformApprover, PlatformAdministrator, and PlatformComplianceReviewer, and (5) missing self-approval prohibition in NativeLookup.review.

## Findings

### 1. [HIGH] Separation-of-duties collapse in platform RBAC (PlatformApprover, PlatformAdministrator, PlatformComplianceReviewer)

- **File**: `internal/access/roles.go` (lines `76-104`)
- **Category**: `Access Control & Separation of Duties`
- **Evidence**: In internal/access/roles.go: (1) PlatformApprover is granted both PermissionApproveChanges (line 94) and maker/mutator permissions PermissionManagePolicies (line 92) and PermissionAdminFinancial (line 98). (2) PlatformAdministrator is granted every non-owner permission (lines 76-103), including PermissionManagePolicies, PermissionApproveChanges, PermissionAdminFinancial, PermissionManageAccess (including granting/revoking platform_admin and access_administrator via internal/platformops/store.go:500,546), PermissionBreakGlass, PermissionOperateCollections, PermissionSuspendAccounts, PermissionRecoverAccounts, PermissionReviewPrivacy, PermissionReviewCompliance, PermissionReviewDisputes, PermissionManageCases, PermissionOperateJobs, PermissionProviderOperations, and PermissionSupportSearch. (3) PlatformComplianceReviewer is granted PermissionProviderOperations (line 85), even though internal/access/admin_roles_test.go:22-28 asserts compliance cannot execute operational commands; across internal/providers/bankdebit/recovery.go:20,49,81, internal/mandates/recovery.go:25,57, internal/mandates/routing.go:111, internal/buyers/verification_recovery.go:26,58,88, and internal/platformops/financial_review.go:87, PermissionProviderOperations authorizes executing bank-debit, mandate, verification, and financial-review recovery actions.
- **Impact**: Collapses maker-checker and least-privilege boundaries: a single PlatformApprover can modify and approve policies or financial administration changes, any PlatformAdministrator can unilaterally exercise every operational, IAM, compliance, and break-glass privilege, and a compliance reviewer can execute operational provider/bank-debit recovery commands rather than remaining independent read/review only.
- **Recommendation**: Remove PermissionManagePolicies and PermissionAdminFinancial from PlatformApprover so approvers are strictly checkers. Split PlatformAdministrator privileges so break-glass, IAM administration, financial execution, and approval require distinct assignments or time-boxed audited break-glass sessions. Move operational provider/mandate/bank-debit recovery commands off PlatformComplianceReviewer to a dedicated operations role. Expand admin_roles_test.go to assert every maker/checker exclusion and compliance exclusion including PermissionProviderOperations.

### 2. [HIGH] Lock-order inversion deadlock between StepUpSession and CompleteRecovery on app.mfa_methods and app.sessions

- **File**: `internal/auth/postgres.go` (lines `572-621`)
- **Category**: `Concurrency & Deadlock`
- **Evidence**: auth.PostgresStore.StepUpSession locks app.users FOR SHARE (line 572), then app.sessions FOR UPDATE (line 577), then app.mfa_methods FOR UPDATE (line 585), then updates app.mfa_methods (line 616) and app.sessions (line 619). Conversely, usercontrol.Store.CompleteRecovery updates app.account_recovery_requests (line 436), then updates app.mfa_methods (line 444), and then updates app.sessions (line 447), without locking app.users first.
- **Impact**: Concurrent TOTP step-up and account-recovery completion for the same user acquire row locks on app.mfa_methods and app.sessions in opposite orders, causing PostgreSQL deadlock (40P01) aborts on security-critical authentication and recovery transactions.
- **Recommendation**: Standardize a single canonical lock acquisition order across auth and usercontrol (e.g., app.users FOR SHARE -> app.mfa_methods FOR UPDATE -> app.sessions FOR UPDATE -> app.account_recovery_codes), locking rows explicitly in that order in both StepUpSession and CompleteRecovery (also add a concurrent integration test covering both racing paths).

### 3. [HIGH] No self-approval prohibition in NativeLookup.review for KYC/KYB/authority decisions

- **File**: `internal/identity/native_actions.go` (lines `232-313`)
- **Category**: `Authorization & Fraud Controls`
- **Evidence**: In NativeLookup.review (lines 232-313), the function acquires PermissionReviewCompliance (line 242) and loads owner (user_id) at line 249, but never enforces owner != actor for approve, reject, or retry. By contrast, usercontrol.Store.ReviewRecovery (store.go:356) and DecidePrivacy (store.go:691) explicitly reject self-review. Additionally, for person and business approvals (lines 270-276), review checks only safe["nin_status"] == "verified" or safe["cac_status"] == "verified", allowing approval even when full_name does not match verified_name with only a 20-character free-text evidence string. internal/identity/native_test.go:167-177 exercises a user rejecting and retrying their own business verification.
- **Impact**: A compliance reviewer or platform administrator (including a compromised admin account) can self-approve their own KYC/KYB or representative-authority verification—even when the returned provider name mismatches—defeating independent compliance verification for onboarding and credit eligibility.
- **Recommendation**: Reject owner == actor in NativeLookup.review (allowing self-action only if explicitly governed by solo_owner mode with platform_owner role, distinct audit event, and recorded override rationale). For person/business approvals where verified_name does not match full_name, require a structured mismatch-override reason and dual review under delegated governance.

### 4. [HIGH] ReviewRecovery holds global exclusive advisory lock and DB transaction across second DB query and external HTTP notification delivery

- **File**: `internal/usercontrol/store.go` (lines `351-383`)
- **Category**: `Concurrency & Reliability`
- **Evidence**: In internal/usercontrol/store.go:351, ReviewRecovery calls access.LockPlatformAuthority(ctx, tx, reviewerID, access.PermissionRecoverAccounts), which executes SELECT pg_advisory_xact_lock(746219830045::bigint) (internal/access/authority.go:16). While still holding that global exclusive advisory lock and the FOR UPDATE row lock on app.account_recovery_requests (line 356), line 370 calls s.SendRecoveryInstructions(ctx, r, token). In internal/web/runtime.go:1007-1021, that callback calls authStore.UserByID (acquiring a second pool connection/transaction) and then notificationStore.SendRecoveryInstructions, which performs an external HTTP provider.Send call (internal/notifications/store.go:132). The UPDATE and tx.Commit occur only after external delivery returns (lines 374-383).
- **Impact**: A slow or hung email/WhatsApp provider stalls every platform-admin operation, role grant/revocation, account suspension, and solo-owner governance check across the entire platform. Concurrent reviews can also deadlock on pgxpool exhaustion (holding one connection inside tx while waiting on a second connection for UserByID). If tx.Commit fails after SendRecoveryInstructions succeeds, the user receives a live completion token for a recovery request that was rolled back.
- **Recommendation**: Never perform external I/O or acquire a second DB connection while holding LockPlatformAuthority or an open DB transaction. Persist the approved state (or a durable outbox row carrying an encrypted/ephemeral delivery reference or a separate send-pending substate) inside the short DB transaction, release the global advisory lock and commit, and dispatch recovery instructions asynchronously via the durable outbox worker with idempotent retry and delivery-status tracking.

### 5. [HIGH] Ignored crypto/rand.Read errors yield predictable all-zero recovery tokens and backup codes

- **File**: `internal/usercontrol/store.go` (lines `904-911`)
- **Category**: `Cryptography & Randomness`
- **Evidence**: Lines 904-911 ignore the error return from crypto/rand.Read in all three helpers: randomID() does _, _ = rand.Read(b) and returns hex of 16 bytes; randomToken() does _, _ = rand.Read(b) and returns hex of 32 bytes; randomReadableCode() does _, _ = rand.Read(b) and formats 12 hex characters. randomToken generates the bearer completion token in ReviewRecovery (lines 369, 405), and randomReadableCode generates backup recovery codes in GenerateRecoveryCodes (line 125).
- **Impact**: If OS entropy read fails, randomToken silently returns 64 zero characters as an account-recovery completion token, and randomReadableCode silently emits ten identical "0000-0000-0000" recovery codes, completely undermining cryptographic unpredictability (and failing unique constraints or producing a predictable credential).
- **Recommendation**: Change randomID, randomToken, and randomReadableCode to return (string, error), propagate rand.Read failures, and fail closed rather than ever returning zeroed buffers. Also consider increasing recovery-code entropy from 48 bits (12 hex chars) to at least 80-96 bits (e.g., base32 Crockford groups).

### 6. [MEDIUM] Global exclusive advisory lock serializes read-only platform operations

- **File**: `internal/access/authority.go` (lines `12-21`)
- **Category**: `Concurrency & Scalability`
- **Evidence**: internal/access/authority.go:16 unconditionally acquires an exclusive transaction-scoped advisory lock: SELECT pg_advisory_xact_lock(746219830045::bigint). Read-only endpoints and queries—such as NativeLookup.List (internal/identity/native.go:182), bankdebit.Store.Pending (internal/providers/bankdebit/recovery.go:20), and platformops.requestRecovery (internal/platformops/request_recovery.go:29)—all invoke LockPlatformAuthority, holding that global exclusive lock for the entire transaction.
- **Impact**: Every platform operator read across the entire application serializes behind one global exclusive lock and blocks (and is blocked by) all role revocations, suspensions, and platform mutations—even when concurrent readers could safely run in parallel. Combined with unbounded list queries (e.g., NativeLookup.List), large queues amplify lock-hold latency platform-wide.
- **Recommendation**: Split LockPlatformAuthority into exclusive (writes/revocations/suspensions) and shared read (pg_advisory_xact_lock_shared(746219830045::bigint)) variants so concurrent operator reads do not block each other while still serializing cleanly against exclusive lifecycle changes. Add strict statement timeouts and pagination to all locked reads.

### 7. [MEDIUM] Exported ListForOrganization and ListForUser methods panic on database errors

- **File**: `internal/audit/store.go` (lines `181-189`)
- **Category**: `Reliability & Error Handling`
- **Evidence**: internal/audit/store.go:181-189 (PostgresStore.ListForOrganization) calls panic(fmt.Errorf("audit: failed to read audit events for organization %s: %w", org, err)) on any DB error, and internal/organizations/postgres.go:154-160 (PostgresStore.ListForUser) calls panic(fmt.Errorf("organizations: failed to read organizations for user %s: %w", userID, err)). Both methods remain part of the exported audit.Service and organizations.Service interfaces. (Current HTTP handlers call ReadForOrganization/ReadForUser.)
- **Impact**: Any future caller or job invoking the panicking Service interface methods will crash the goroutine or process on transient database errors and expose raw error/UUID context in stack traces.
- **Recommendation**: Remove ListForOrganization and ListForUser from the Service interfaces (migrating audit/audit_postgres_test.go and any remaining callers to ReadForOrganization/ReadForUser), or change their signatures to return ([]T, error) so infrastructure failures never panic.

### 8. [MEDIUM] Silent audit event loss in Append, mid-rune UTF-8 truncation, and incomplete sensitive-metadata blocklist

- **File**: `internal/audit/store.go` (lines `88-114,131-139,190-209`)
- **Category**: `Audit Integrity & Data Protection`
- **Evidence**: In internal/audit/store.go: (1) PostgresStore.Append (lines 131-139) logs Record failures with slog.Error and silently returns the unpersisted Event (ID == ""); HTTP handlers across internal/web/auth_handlers.go, user_control_handlers.go, and native_identity_documents.go call Append instead of Record. (2) cloneMetadata (lines 98-100) truncates value[:512] by raw bytes, which can split multi-byte UTF-8 characters (e.g., Naira sign U+20A6, 3 bytes) mid-rune, producing invalid UTF-8 that json.Marshal silently replaces with U+FFFD. (3) sensitiveMetadataKey (lines 106-114) misses fragments such as api_key, apikey, private_key, credential, session, jwt, bearer, signature, recovery, passphrase, card, pan, cvv, iban, and ssn. (4) ReadForOrganization (lines 203-206) passes an empty string for app.current_user_id if db.TenantFromContext(ctx) is absent instead of failing closed.
- **Impact**: Security-critical audit events (logins, MFA changes, recovery actions, document/export downloads) can be silently dropped on DB errors; Nigerian currency/text metadata gets corrupted on truncation; unlisted secret/payment keys could leak into audit JSONB; missing reader context in ReadForOrganization fails silently instead of surfacing a misconfiguration.
- **Recommendation**: Use Record(ctx, event) (or atomic domain-transaction triggers / durable outbox) for mandatory security and financial audit events. Truncate metadata on valid UTF-8 rune boundaries (preserving <= 512 bytes or runes without splitting). Expand sensitiveMetadataKey and transition toward explicit per-action metadata allowlists. Require non-empty identity.UserID in ReadForOrganization.

### 9. [MEDIUM] Hardcoded fallback keys, unbound OTP HMACs, and missing AES-GCM AAD in auth.PostgresStore

- **File**: `internal/auth/postgres.go` (lines `148-164,225,659-698`)
- **Category**: `Cryptography & Key Management`
- **Evidence**: In internal/auth/postgres.go: (1) NewPostgresStoreWithKeys (lines 152-163) silently defaults any empty tokenHashKey, otpHMACKey, or fieldEncryptionKey to the hardcoded literal "development-only-change-me"; NewPostgresStore (lines 148-149) reuses a single key for all three purposes with no domain separation. (Config validates non-empty production keys, so this is a library fail-open and key-reuse flaw.) (2) hashCodeBytes (lines 225, 659) computes HMAC-SHA256(otpKey, code) with no binding to challengeID, targetHash, or purpose. (3) encrypt/decrypt (lines 676-698) calls gcm.Seal/gcm.Open with nil AAD, so ciphertexts for app.otp_challenges.target_ciphertext and app.mfa_methods.secret_ciphertext are not bound to their row, table, or user.
- **Impact**: Any misconfigured caller outside config validation silently falls back to a public hardcoded secret. Unbound 6-digit OTP HMACs produce identical digests across challenges sharing a code, enabling correlation and simplified offline checking upon DB disclosure. Nil-AAD AES-GCM ciphertexts can be transplanted across rows/users if DB write access is compromised.
- **Recommendation**: Fail closed (return an error) in NewPostgresStoreWithKeys when any key is empty or too short (keeping a separate dev-only helper for tests). Derive domain-separated subkeys via HKDF with distinct info strings. Bind OTP HMACs to challengeID, targetHash, and purpose, and pass (table, column, row/user ID) as AES-GCM AAD.

### 10. [MEDIUM] OTP unused-code target cap enables 1-hour unauthenticated lockout DoS and is missing from in-memory Store

- **File**: `internal/auth/postgres.go` (lines `209-219`)
- **Category**: `Availability & Abuse Resistance`
- **Evidence**: In internal/auth/postgres.go:209-219, RequestOTP counts all unconsumed challenges for target_hash in the last hour (consumed_at IS NULL AND last_sent_at > $2) and rejects requests with ErrOTPTargetLimited when sent >= maxUnusedCodes (10) or wrong >= maxWrongCodes (20). Note that commit f5c66eb added this check in postgres.go and the constants in store.go, but: (1) any unauthenticated caller sending 10 OTP requests spaced 30 seconds apart (5 minutes total, or across multiple IPs) locks the victim out of login and contact verification for a full hour while triggering 10 outbound SMS/WhatsApp/email sends; (2) internal/auth/store.go:141-175 never enforces those constants in the in-memory RequestOTP, causing dev/test drift; (3) neither postgres.go nor store.go validates purpose against an allowlist in RequestOTP.
- **Impact**: Enables trivial unauthenticated 1-hour account lockout DoS and notification bombing/SMS pumping against any known phone number or email address, and causes development/in-memory tests to diverge from PostgreSQL rate-limiting behavior.
- **Recommendation**: Decouple unauthenticated send caps from victim lockout (e.g., throttle per-(IP, target) and per-IP aggressively with exponential resend backoff/bot checks while tracking wrong-guess budgets per challenge/IP/device separately from innocent sends, or invalidate only the oldest unused challenge instead of blocking a legitimate fresh login). Enforce the same policy in internal/auth/store.go and validate purpose against an explicit allowlist inside RequestOTP.

### 11. [MEDIUM] Missing active-user checks, swallowed wrong-attempt commit error, and RLS-blind uniqueness check in VerifyAndAttachIdentifier and organization Create

- **File**: `internal/auth/postgres.go` (lines `43-98`)
- **Category**: `Access Control & Error Handling`
- **Evidence**: (1) internal/organizations/postgres.go:111-114 queries app.users for normalized_email/normalized_phone during Create without checking status='active' or taking FOR SHARE to serialize against suspension (contrast LockOrganizationAuthority at internal/access/authority.go:48 and auth.BeginTOTPEnrollment at internal/auth/postgres.go:478). (2) internal/auth/postgres.go:43-98 (VerifyAndAttachIdentifier) likewise omits an active-user check, swallows the commit error on wrong OTP (_ = tx.Commit(ctx) at line 79, risking lost attempt_count increments), and executes SELECT EXISTS(SELECT 1 FROM app.users WHERE column=$1 AND id<>$2) at line 87 under app.current_user_id RLS (users_context_isolation in db/migrations/002_milestone1_auth_org.sql:163 hides other users' rows, so conflict returns false and the UPDATE at line 93 returns a raw unique-constraint error wrapped via fmt.Errorf("attach verified contact: %w", err)). It also does not revoke existing sessions or notify the replaced contact. (3) In-memory internal/auth/store.go:377-403 (BeginTOTPEnrollment, VerifyTOTP) also omits checking user.Status == "active".
- **Impact**: Suspended or closed users can attach/change login contacts or create active onboarding organizations if invoked concurrently with suspension or via store methods; wrong-OTP attempt counts can be lost silently on commit failure; RLS causes duplicate-contact checks to fall through to raw PostgreSQL unique-constraint errors instead of a clean conflict response.
- **Recommendation**: Lock app.users WHERE id=$1::uuid AND status='active' FOR SHARE in VerifyAndAttachIdentifier and organizations.PostgresStore.Create (and check user.Status == "active" in auth.Store). Check and handle the tx.Commit error on wrong OTP attempts. Map PostgreSQL SQLSTATE 23505 (or use a narrow SECURITY DEFINER existence check) to a clean domain conflict error, and notify the old contact / consider rotating sessions when a primary login identifier changes.

### 12. [MEDIUM] Empty-name auto-verification bypass and inconsistent name matching in NativeLookup.Act

- **File**: `internal/identity/native_actions.go` (lines `130-137,155-162,224`)
- **Category**: `Identity Verification Logic`
- **Evidence**: In phone_verify (lines 131-136) and business_lookup (lines 156-162), auto-verification compares normalName(name) == normalName(verifiedName) (or b.Name) without checking that either normalized name is non-empty. db/migrations/137_native_identity.sql:8 defines full_name text NOT NULL DEFAULT ''. Meanwhile, internal/identity/names.go:10-18 already defines NamesMatch, which guards a != "" && a == b and normalizes token order, yet native_actions.go defines its own order-sensitive normalName (line 224) instead.
- **Impact**: If a session has an empty full_name and the provider returns empty name fields alongside a valid NIN or active RC record, "" == "" evaluates true and auto-verifies the entity without confirming any name. Using order-sensitive normalName also sends valid reordered Nigerian names (e.g., surname-first vs given-name-first) to unnecessary manual review.
- **Recommendation**: Replace normalName equality checks with NamesMatch(name, verifiedName) (or explicitly require non-empty normalized names on both sides) so empty names never auto-verify and name-order variations behave consistently across the identity package.

### 13. [MEDIUM] CAC prefix stripping collides across separate Nigerian legal entity registries (RC, BN, IT)

- **File**: `internal/identity/native_actions.go` (lines `150-168,225-231`)
- **Category**: `Identity Verification Logic`
- **Evidence**: normalRegistration (lines 225-231) uppercases and strips spaces/hyphens, then runs: for _, prefix := range []string{"RC", "BN", "IT"} { s = strings.TrimPrefix(s, prefix) }. business_lookup (line 156) compares normalRegistration(b.RC) == normalRegistration(value) && b.Active && b.Approved and auto-verifies when !requiresReview and names match (lines 159-161).
- **Impact**: Nigeria's Corporate Affairs Commission uses distinct registries for Limited Companies (RC), Business Names (BN), and Incorporated Trustees (IT). Stripping prefixes discards the entity-type namespace, so RC 12345, BN 12345, and IT 12345 all collapse to "12345". Sequential trimming also strips stacked prefixes like "RCBNIT12345". A lookup for one entity type can match and auto-verify a different entity type.
- **Recommendation**: Parse registration numbers into a typed (prefix, digits) value, stripping at most one recognized prefix. Require matching prefixes when both query and provider response include one, and route prefix-absent ambiguous responses to manual compliance review instead of auto-verifying.

### 14. [MEDIUM] Uncapped Mono OTP initiation in NativeLookup.Act("phone_start") enables SMS pumping and API cost exhaustion

- **File**: `internal/identity/native_actions.go` (lines `66-75,213-223`)
- **Category**: `Abuse Resistance & Cost Control`
- **Evidence**: In internal/identity/native_actions.go:66-75, phone_start blocks resends only while phone_expires_at is in the future (5 minutes). Once expired—or immediately if Mono returns HTTP 400/404/422, because release (lines 213-223) sets phone_expires_at=NULL—there is no hourly/daily cap or per-phone-hash budget across sessions or users. Each call triggers a paid Mono /v3/lookup/phone/initiate SMS request. Additionally, lines 70, 77, 81, and 127 compile regular expressions with regexp.MustCompile on every Act invocation.
- **Impact**: An authenticated abuser can repeatedly send verification OTP SMS messages to arbitrary Nigerian phone numbers, causing SMS bombing and uncapped Mono API billing (SMS pumping). Per-call regex compilation also wastes CPU on hot paths.
- **Recommendation**: Enforce durable rolling-window budgets per user and per HMAC'd phone number (e.g., max 3 sends/hour and 10/day) before calling Mono, retaining a short cooldown even on 4xx provider refusals. Hoist all regexp.MustCompile patterns to package-level variables.

### 15. [MEDIUM] Identity webhook lacks replay protection and state allowlist; WebhookProvider permits http:// and wraps raw transport errors

- **File**: `internal/identity/webhook.go` (lines `31-40,79-96,115-127`)
- **Category**: `Webhook Security & Transport Security`
- **Evidence**: In internal/identity/webhook.go: (1) NewWebhookProvider (line 33) allows plaintext http:// (parsed.Scheme != "https" && parsed.Scheme != "http"), unlike NewNativeLookup (internal/identity/native.go:38) which requires https; internal/config/config.go:635 checks production URLs, so this is a library-level gap affecting non-production or direct callers. (2) VerifyWebhook (lines 79-96) validates X-Kredit-Signature as hex(HMAC-SHA256(secret, body)) with no timestamp header, no freshness window, no replay nonce/event-ID check, and no validation of event.OccurredAt. (3) Line 91 checks only event.State == "" rather than validating against an allowlist of known verification states. (4) Line 117 returns fmt.Errorf("identity connector request failed: %w", err), wrapping raw *url.Error transport details, unlike NativeLookup.request (native.go:133) which returns a sanitized error.
- **Impact**: Captured signed identity webhooks can be replayed indefinitely (potentially reverting verification states if callers lack monotonic guards), unrecognized state strings enter downstream workflows, direct/non-production HTTP endpoints expose Bearer tokens and PII (full name, phone, email) in plaintext, and raw transport errors risk leaking internal endpoint details.
- **Recommendation**: Require https in NewWebhookProvider (offering a separate explicit test constructor or client option for httptest). Require a signed timestamp header (e.g., X-Kredit-Timestamp) checked within a bounded skew window (e.g., +/-5 minutes) plus event-ID deduplication, validate event.State against an explicit enum, and sanitize transport errors before returning. Consider adding private/link-local IP rejection on the dialer as SSRF defense-in-depth.

### 16. [MEDIUM] Privacy export leaks unfiltered support_case_events.note and leaves app.current_user_id set to the requester

- **File**: `internal/usercontrol/export.go` (lines `55`)
- **Category**: `Privacy & Tenant Context Hygiene`
- **Evidence**: (1) internal/usercontrol/export.go:55 exports support_history with SELECT e.id,e.case_id,e.action,e.note,e.created_at FROM app.support_case_events e JOIN app.support_cases c ON c.id=e.case_id WHERE c.opened_by=$1::uuid. In internal/support/store.go:106,168, app.support_case_events has no visibility column and stores free-text operator notes from state transitions directly in note. (2) In internal/usercontrol/store.go:838-860, CompletePrivacyWithReason switches app.current_user_id to r.RequesterUserID to build the export (line 840) and then inserts into app.privacy_exports (line 851) and app.privacy_request_events (line 856) without resetting app.current_user_id back to secondApprover (contrast internal/identity/native_actions.go:293 which explicitly resets app.current_user_id back to actor).
- **Impact**: Any internal operator triage remarks, risk/fraud notes, or third-party references written into support_case_events.note are disclosed directly to the requester inside their downloadable privacy export. Leaving app.current_user_id set to the data subject after building the export creates a latent misattribution/RLS hazard for any future trigger or policy inserted after export generation.
- **Recommendation**: Add an explicit visibility column ('customer' vs 'internal') to app.support_case_events and filter support_history to visibility='customer' in privacyExportPayload (with a migration defaulting historical ambiguous notes to internal review). Wrap the subject scope switch in CompletePrivacyWithReason so app.current_user_id is immediately restored to secondApprover via defer before writing privacy_exports and privacy_request_events.

### 17. [MEDIUM] Unbounded SQL list queries, pre-cap full-table jsonb_agg in privacy export, and unbounded in-memory maps/slices

- **File**: `internal/usercontrol/export.go` (lines `59-70`)
- **Category**: `Reliability & Resource Exhaustion`
- **Evidence**: Multiple store list queries omit LIMIT/pagination completely: internal/audit/store.go:207 (ReadForOrganization), internal/identity/native.go:186 (NativeLookup.List), internal/relationships/store.go:147-152 (PostgresStore.List), internal/usercontrol/store.go:511 (ListRecoveries), and internal/usercontrol/store.go:639 (listPrivacy for both ListPrivacyForUser and ListPrivacyReview). Additionally, internal/usercontrol/export.go:60-68 aggregates entire tables via jsonb_agg into Go memory before checking if total > 10*1024*1024. In-memory stores also grow without bounds: internal/audit/store.go:65 appends to Store.events indefinitely, and internal/usercontrol/store.go:218-228 never evicts expired fingerprint keys from Store.rate.
- **Impact**: Active suppliers, long-lived accounts, or large export subjects can cause query timeouts, excessive PostgreSQL memory usage, or Go API OOMs. The privacy export 10 MB guard runs too late to prevent allocating oversized JSONB payloads in Postgres and Go. Unbounded Store.rate leaks memory per unique fingerprint in memory-store mode.
- **Recommendation**: Add keyset pagination with bounded page sizes (e.g., default 50, max 200) to all list endpoints and store methods. In privacyExportPayload, enforce a row cap or SQL-side cumulative byte check before aggregating large sections into Go memory. Periodically prune expired keys in Store.rate and bound Store.events with a ring buffer or max capacity.

### 18. [LOW] app.audit_events RLS policy permits reading organization_id IS NULL rows under any tenant context

- **File**: `internal/audit/store.go` (lines `159-165,207`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: internal/audit/store.go:164 inserts global security events with NULLIF($2,'')::uuid (organization_id IS NULL). In db/migrations/002_milestone1_auth_org.sql:159-161, the audit_tenant_isolation policy uses USING (organization_id IS NULL OR organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID). Current ReadForOrganization (store.go:207) explicitly filters WHERE organization_id=$1::uuid so it does not leak NULL-org rows today, but the underlying RLS policy does not restrict NULL-org rows to platform roles (and migration 213 dropped branch_boundary).
- **Impact**: Any future query against app.audit_events running under a tenant context that omits an explicit organization_id = $1 predicate would read global platform/authentication audit events (organization_id IS NULL).
- **Recommendation**: Tighten audit_tenant_isolation in a forward migration so SELECT on organization_id IS NULL rows requires an active authorized platform role (keeping INSERT allowed only via narrowly scoped policies), providing defense-in-depth independent of Go WHERE clauses.

### 19. [LOW] Context propagation, SessionFromToken TOCTOU, overwritten verified_at, and Nigerian phone normalization edge cases

- **File**: `internal/auth/postgres.go` (lines `26-41,317,363-412,518,546,585,616`)
- **Category**: `Correctness, Context Propagation & Phone Normalization`
- **Evidence**: (1) auth.Service (internal/auth/postgres.go:26-41) and organizations.Service (internal/organizations/store.go:65-75) omit context.Context on most methods; auth.PostgresStore allocates context.WithTimeout(context.Background(), 15*time.Second), ignoring caller cancellation and trace propagation. (2) SessionFromToken (postgres.go:363-412) runs app.session_by_token_hash outside a transaction and then opens a second transaction to read mfa_verified_at/call touch_session without re-checking revoked_at, expires_at, or user status (brief TOCTOU + extra round-trip per request). (3) VerifyTOTP and StepUpSession (postgres.go:546, 616; store.go:404-435) overwrite mfa_methods.verified_at on every use instead of preserving original enrollment time. (4) app.mfa_methods queries use ORDER BY created_at DESC LIMIT 1 (postgres.go:518, 585) without an id DESC tie-breaker. (5) verifyOTP hardcodes 30*24*time.Hour (postgres.go:317) instead of sessionAbsoluteLifetime. (6) NormalizePhone (internal/auth/store.go:505-521) leaves Nigerian IDD format "002348012345678" and trunk-zero format "+23408012345678" unnormalized (distinct from "+2348012345678"). (7) auth/store.go:565-571 (newID) falls back to time.Now().String() on rand.Read error.
- **Impact**: Disconnected HTTP clients continue holding DB connections; concurrent revocation has a narrow TOCTOU window and every authenticated request pays an extra SQL round-trip; original MFA enrollment timestamp is lost; Nigerian users dialing 00234... or +2340... can split trade history across duplicate accounts; wall-clock ID fallback degrades entropy on failure.
- **Recommendation**: Thread context.Context through auth.Service and organizations.Service; extend app.session_by_token_hash to return mfa_verified_at and re-verify session status inside the refresh transaction; use COALESCE(verified_at, $2); add , id DESC ordering; reuse sessionAbsoluteLifetime; handle 00234 and +2340 prefixes in NormalizePhone and add fuzz seeds; fail closed on rand.Read errors.

### 20. [LOW] Rejected native identity checks receive 1-year expires_at, GetVerification masks non-verified states as expired, and minor cleanup gaps

- **File**: `internal/identity/native_actions.go` (lines `304-312`)
- **Category**: `State Machine & HTTP Client Hygiene`
- **Evidence**: In internal/identity/native_actions.go:304-308, NativeLookup.review sets expires_at=now()+interval '1 year' even when decision == "failed" (reject). In internal/identity/native.go:101-106, GetVerification sets v.State = "expired" whenever expiry != nil && time.Now().After(*expiry), regardless of current state (whereas List at native.go:186 checks state='verified' AND expires_at<=now()). In internal/identity/native_actions.go:190-196, phone_reference is not cleared after phone_verify completes. In internal/identity/native.go:136-138, non-2xx error bodies are not drained (contrast webhook.go:121 draining up to 4096 bytes).
- **Impact**: Rejected identity verifications unexpectedly turn into "expired" in GetVerification after one year, losing failure history on point lookups; stale Mono OTP references remain stored unnecessarily after verification; undrained error response bodies prevent HTTP keep-alive connection reuse.
- **Recommendation**: Set expires_at = CASE WHEN $2='verified' THEN now()+interval '1 year' ELSE NULL END in NativeLookup.review, guard GetVerification expiry transition with v.State == "verified", clear phone_reference once phone_verify completes, and drain up to 4096 bytes of non-2xx response bodies in NativeLookup.request.

### 21. [LOW] Miscellaneous correctness, resilience, key-rotation, and RBAC-helper hygiene gaps across shard packages

- **File**: `internal/organizations/postgres.go` (lines `46-52,79,134,173,226,252,262-274`)
- **Category**: `Hygiene, Resilience & Minor Logic Bugs`
- **Evidence**: Verified concrete low issues: (1) internal/relationships/store.go:49-50 increments s.counter++ without including it in Consent.ID, allowing nanosecond timestamp ID collisions; PostgresStore.List (lines 135-169) and AllowsReminders (lines 182-200) open transactions without calling tx.Commit(ctx); suppliers.go:50 duplicates defer rows.Close(). (2) internal/organizations/postgres.go:46-52 (Count) swallows DB errors and returns 0; lines 79,134,173,226,252,274 call tx.Rollback(context.Background()) with no timeout; newUUID (line 262) silently falls back to UUIDv4; organizations/store.go:212-220 (validateCreateInput) lacks max-length, business_type enum, and IANA timezone validation, and newIdentifier (line 229-235) falls back to timestamp on rand.Read error. (3) internal/identity/safe_result.go:18-41 resets hasLongDigitRun on non-digits (so "123 4567 8901" passes), checks byte len<=200 rather than runes, and allows control characters. (4) internal/publictoken/token.go:24-76 lacks key-ID (kid) versioning for zero-downtime key rotation. (5) internal/access/roles.go:76-78 grants PermissionSupportSearch to PlatformAccessAdministrator instead of PlatformSupportAgent, and RequiresStepUp (lines 130-141) omits PermissionProviderOperations, PermissionOperateJobs, and PermissionReviewDisputes despite its doc comment. (6) internal/usercontrol/store.go:714-725 has a dead duplicate if err != nil check and returns DecidePrivacy struct with empty OrganizationID/Details/IdentityVerified; lines 819-826 validate CORRECTION/DELETION reason length after executing the UPDATE (byte len vs runes). (7) Missing //go:build integration tags in internal/audit/domain_activity_postgres_test.go:1, internal/identity/native_test.go:1, internal/organizations/limit_postgres_test.go:1, and internal/relationships/suppliers_test.go:1.
- **Impact**: Silent Count()==0 obscures DB outages; unbounded Rollback(context.Background()) can leak goroutines on stalled DB links; duplicate in-memory consent IDs break test determinism; formatted digit runs bypass safe_result filtering; rotating publictoken signing keys immediately invalidates all outstanding receipt/payment links; RequiresStepUp drift could omit step-up MFA if future callers consult it directly.
- **Recommendation**: Return (int, error) from Count; use bounded rollback contexts (e.g., 5s timeout or txcleanup.Finish); include s.counter in in-memory Consent.ID and commit read-only txs in relationships; tighten validateCreateInput length/enum/timezone checks; count digits ignoring separators and strip control chars in SafeVerificationResult; add kid/key-ring support to publictoken; align PermissionSupportSearch and RequiresStepUp with policy; clean dead code and add //go:build integration tags consistently.

## World-Class Recommendations

- Replace global exclusive advisory locking (746219830045) with scoped/shared locking plus an outbox-driven recovery-delivery pipeline so external HTTP calls and read-only operator queries never stall platform-wide lifecycle operations or exhaust pgxpool.
- Adopt a single canonical lock hierarchy documented as code/helpers across auth and usercontrol (users -> mfa_methods -> sessions -> account_recovery_codes) and add race-condition integration tests exercising concurrent StepUpSession, CompleteRecovery, RevokeAllSessions, and suspension.
- Introduce strict maker-checker RBAC with policy tests covering every role-permission pair: ensure Approver cannot mutate, Compliance cannot execute operational recovery, and PlatformAdministrator privileges are split or gated behind time-boxed break-glass sessions with immutable dual-custody audit logs.
- Enforce key hygiene across all cryptographic primitives: fail-closed constructors with HKDF domain separation, row/purpose-bound OTP HMACs, AAD-bound AES-GCM ciphertexts, kid-versioned key rings for publictoken rotation, and zero ignored crypto/rand.Read errors anywhere in the repo.
- Standardize context.Context propagation, keyset pagination (default 50, max 200), SQL-side export size caps, bounded rollback timeouts, and non-panicking error returns across all Service interfaces so no package can stall, OOM, or crash on transient failures.
- Add a visibility classification (customer vs internal) on support_case_events and move mandatory security/financial audit writes into atomic domain transactions or a durable outbox so neither internal notes leak nor security audit trails drop under load or failure.
- Harden Nigerian identity and phone-normalization correctness with a typed CAC registration parser (preserving RC/BN/IT namespaces), NamesMatch reuse rejecting empty names, 00234/+2340 phone normalization fuzz seeds, signed timestamp + replay-protected identity webhooks, and durable SMS-pumping rate limits on Mono phone_start.

## Files Assigned

- `internal/access/admin_roles_test.go`
- `internal/access/authority.go`
- `internal/access/roles.go`
- `internal/access/roles_test.go`
- `internal/audit/audit_postgres_test.go`
- `internal/audit/domain_activity_postgres_test.go`
- `internal/audit/store.go`
- `internal/audit/store_test.go`
- `internal/auth/audit_postgres_test.go`
- `internal/auth/fuzz_test.go`
- `internal/auth/postgres.go`
- `internal/auth/postgres_test.go`
- `internal/auth/store.go`
- `internal/auth/store_test.go`
- `internal/auth/target_test.go`
- `internal/identity/audit_complete_json_test.go`
- `internal/identity/names.go`
- `internal/identity/native.go`
- `internal/identity/native_actions.go`
- `internal/identity/native_test.go`
- `internal/identity/provider.go`
- `internal/identity/provider_test.go`
- `internal/identity/routing.go`
- `internal/identity/safe_result.go`
- `internal/identity/safe_result_test.go`
- `internal/identity/webhook.go`
- `internal/organizations/limit_postgres_test.go`
- `internal/organizations/postgres.go`
- `internal/organizations/postgres_test.go`
- `internal/organizations/store.go`
- `internal/organizations/store_test.go`
- `internal/publictoken/audit_token_boundaries_test.go`
- `internal/publictoken/fuzz_test.go`
- `internal/publictoken/token.go`
- `internal/publictoken/token_test.go`
- `internal/relationships/postgres_test.go`
- `internal/relationships/store.go`
- `internal/relationships/suppliers.go`
- `internal/relationships/suppliers_test.go`
- `internal/usercontrol/export.go`
- `internal/usercontrol/isolation_postgres_test.go`
- `internal/usercontrol/postgres_test.go`
- `internal/usercontrol/store.go`
- `internal/usercontrol/store_test.go`
