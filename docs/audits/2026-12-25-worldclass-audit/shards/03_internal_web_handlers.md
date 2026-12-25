# Audit Shard: `03_internal_web_handlers`

- **Wave**: 1
- **Base commit**: `dfc97d6`
- **Files in shard**: 34 (8224 lines)
- **Files inspected**: 34
- **Findings**: 17 (critical: 0, high: 4, medium: 10, low: 3)

## Summary

Exhaustively inspected all 34 files in shard 03_internal_web_handlers (plus cross-checked their called packages in internal/auth, internal/onboarding, internal/orders, internal/paymentclaims, internal/platformops, internal/platformsettings, internal/notifications, internal/providers, internal/settlement, internal/usercontrol, internal/idempotency, internal/reports, internal/mandates, internal/buyers, internal/identity, internal/operations, internal/businesspolicy, internal/corrections, and internal/referrals) against commits 18f799d..dfc97d6 so previously fixed issues are excluded. Overall security hygiene is strong (fail-closed RLS, constant-time HMAC checks, strict redirect allowlist in secure_link_handlers.go, CSV formula neutralization, single-owner RBAC consistency, step-up MFA on platform mutations), with 4 high-severity, 10 medium-severity, and 3 low-severity verifiable findings centered on recovery cooling-off gaps on platform/user routes, missing in-tx LockPlatformAuthority checks, pre-auth idempotency reservations, settlement review vs unregistered-business identity checks, idempotency/CSV replay and missing route coverage, unbounded rate-limit memory, spoofable ops organization_id attribution, Meta webhook poison-pill handling, orphan user creation in recovery OTP verification, and observability/audit consistency.

## Findings

### 1. [HIGH] Account-recovery cooling-off (SensitiveActionsBlocked) is bypassed on platform operations and non-org sensitive mutations

- **File**: `internal/web/platform_operations_handlers.go` (lines `29-78`)
- **Category**: `Security & Auth`
- **Evidence**: A repository-wide search across internal/web/ finds s.runtime.UserControl.SensitiveActionsBlocked(r.Context(), user.ID) called only in requireOrganizationAccess (internal/web/organization_handlers.go:156). It is never checked in requirePlatformAccess (internal/web/platform_operations_handlers.go:29-78), createRepaymentCustomer (internal/web/mono_handlers.go:182), dsa on POST (internal/web/referral_handlers.go:70), or regenerateRecoveryCodes (internal/web/user_control_handlers.go:72).
- **Impact**: During an active account-recovery COOLING_OFF window (indicating suspected compromise), organization-level mutations are blocked, yet a compromised session with fresh MFA can still execute privileged platform operations (transferring platform ownership, changing governance mode to solo_owner, approving financial changes, granting/revoking admin roles, rotating provider credentials), regenerate recovery codes (revoking the legitimate user's codes), change DSA payout bank details, or register a repayment customer.
- **Recommendation**: Enforce s.runtime.UserControl.SensitiveActionsBlocked(r.Context(), user.ID) (returning 423 recovery_cooling_off) for mutating requests in requirePlatformAccess, and in user-scoped high-sensitivity routes including regenerateRecoveryCodes, createRepaymentCustomer, and mutating dsa actions (bank changes, agent enrolment, referrals). Also check related files internal/web/mono_handlers.go:182-290, internal/web/referral_handlers.go:70-112, and internal/web/user_control_handlers.go:72-83.

### 2. [HIGH] withIdempotency reads request bodies and creates durable idempotency records before auth and CSRF checks

- **File**: `internal/web/server.go` (lines `172-295`)
- **Category**: `Security & Financial Integrity`
- **Evidence**: withIdempotency wraps s.mux and executes before requireAuth and requireCSRF. At lines 192-253 it reads up to 3 MiB of request body, builds scope (omitting user: when SessionFromToken fails or no cookie is present), and unconditionally calls s.runtime.Idempotency.Reserve(...). CSRF validation only runs on the replay branch (if existing, line 266). At line 233, parts[i+1] from /api/v1/organizations/{segment}/... is also passed to readMembership without validating UUID format.
- **Impact**: Unauthenticated callers or cross-site requests sending arbitrary Idempotency-Key values on mutating endpoints (including invalid/unmatched routes) can read/hash up to 3 MiB per request and insert durable rows into app.idempotency_records (database bloat / DoS). Requests with a forged or stale cookie or missing CSRF still consume reservations and record 401/403 outcomes. Non-UUID organization path segments trigger unnecessary DB lookups returning 503/403.
- **Recommendation**: Authenticate session tokens and enforce CSRF before reading the body or calling Idempotency.Reserve on non-public routes (fail fast with 401/403 without touching app.idempotency_records). Validate Idempotency-Key length/character set and validate parts[i+1] with uuid.Parse before membership lookup.

### 3. [HIGH] Missing in-transaction access.LockPlatformAuthority checks create authorization TOCTOU windows

- **File**: `internal/web/settlement_review_handlers.go` (lines `103, 128-158`)
- **Category**: `Security & Auth`
- **Evidence**: Unlike resolveMessageSubmission (internal/web/message_recovery_handlers.go:96) and transferOwnershipTx (internal/web/ownership_transfer.go:21-29), these mutation paths do not call access.LockPlatformAuthority(ctx, tx, actorID, permission) inside the write transaction: permitSettlementRegistrationRetry executes UPDATE app.settlement_registrations SET state='READY' directly (internal/web/settlement_review_handlers.go:144); reviewSettlementDestination calls onboarding.PostgresStore.RecordSettlementDecisionForReference (settlement_review_handlers.go:103 -> internal/onboarding/postgres.go:300-303), which supplies no authority check callback unlike ApproveInvoiceBilling right below it; and updatePlatformSetting / setPlatformGovernance / changeWebsiteContent call platformsettings.PostgresStore.update and SetGovernance (internal/platformsettings/store.go:230-377, 403-457), neither of which locks or re-checks platform role authority.
- **Impact**: If an operator's platform_owner or platform_settings role is revoked or expires between the handler's initial requirePlatformAccess check and the write transaction commit, the transaction can still commit high-impact changes (switching governance mode, modifying encrypted runtime provider credentials, publishing legal terms, approving seller settlement accounts, or reopening a STARTED bank registration for retry).
- **Recommendation**: Call access.LockPlatformAuthority(ctx, tx, actorID, requiredPermission) inside the write transaction for permitSettlementRegistrationRetry, RecordSettlementDecisionForReference, platformsettings.PostgresStore.update, SetGovernance, and changeWebsiteContent. Related files: internal/web/platform_settings_handlers.go:150-225, 281-315 and internal/web/website_content_handlers.go:103-196.

### 4. [HIGH] Settlement approval skips unregistered-business identity checks and registration calls provider before verifying account name

- **File**: `internal/web/settlement_review_handlers.go` (lines `66-103`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In internal/web/onboarding_handlers.go:269-274, updateSupplierSettlement checks KYBState=='approved', KYBReasonCode=='owner_identity_approved', !KYBExpiresAt.IsZero(), and KYBExpiresAt.After(now) for unregistered_business, yet calls settlement.Register(...) at line 310 (creating a live provider destination and marking app.settlement_registrations state='REGISTERED') before checking identity.NamesMatch(profile.AuthorizedRepresentativeName, result.AccountName) at line 317. In internal/web/settlement_review_handlers.go:77, reviewSettlementDestination checks only p.KYBState!='approved' || (!p.KYBExpiresAt.IsZero() && !time.Now().Before(p.KYBExpiresAt)), omitting the unregistered_business owner_identity_approved, non-zero KYBExpiresAt, and NamesMatch checks; it also reads onboarding state outside the transaction that checks app.settlement_registrations and commits before calling RecordSettlementDecisionForReference.
- **Impact**: Unregistered businesses can create orphaned REGISTERED bank destinations at the payment provider for mismatched third-party accounts before the name check rejects onboarding persistence. During manual admin review, a destination for an unregistered trader with a zero KYB expiry, non-owner_identity_approved reason, or mismatched account name can be marked verified, routing sales payouts to the wrong account.
- **Recommendation**: In updateSupplierSettlement (internal/web/onboarding_handlers.go:269-319), resolve/verify the bank account name against AuthorizedRepresentativeName before calling provider destination creation (or ensure mismatched registrations cannot enter review/be reused). In reviewSettlementDestination, load the organization, enforce the exact same unregistered_business checks (owner_identity_approved, non-zero future KYBExpiresAt, NamesMatch), and run the registration evidence lookup, KYB check, and onboarding decision in one transaction with LockPlatformAuthority.

### 5. [MEDIUM] Missing audit logs for mandate/verification recovery mutations, correction review start, and privileged read queues

- **File**: `internal/web/mandate_recovery_handlers.go` (lines `18-42, 75-84`)
- **Category**: `Auditability & Compliance`
- **Evidence**: resolveMandateAuthorization appends an audit event for the native: path (line 71) but none for the non-native ResolveAuthorizationAttempt path (line 80). resolveVerificationRequest (internal/web/verification_recovery_handlers.go:50) appends no audit event. Verified via grep that neither internal/mandates/recovery.go nor internal/buyers/verification_recovery.go inserts into app.audit_events. decideCorrection (internal/web/reports_handlers.go:320) audits Decide (line 337) but omits auditing StartReview. Privileged read handlers listMandateAuthorizations (mandate_recovery_handlers.go:18), listVerificationRequests (verification_recovery_handlers.go:15), getPlatformGovernance (platform_settings_handlers.go:257), listRecoveryReviews (user_control_handlers.go:200), and listPrivacyReviews (user_control_handlers.go:327) omit s.auditPlatformRead.
- **Impact**: High-privilege operator decisions linking or discarding bank-mandate authorization attempts and buyer identity verification intents leave no entry in app.audit_events, and several privileged queue reads go unlogged, creating gaps for incident response and regulatory audits.
- **Recommendation**: Insert app.audit_events records transactionally inside ResolveAuthorizationAttempt, ResolveVerificationAttempt, and corrections.StartReview. Call s.auditPlatformRead in listMandateAuthorizations, listVerificationRequests, getPlatformGovernance, listRecoveryReviews, and listPrivacyReviews. Related files: internal/web/verification_recovery_handlers.go:15-55, internal/web/reports_handlers.go:319-329, internal/web/platform_settings_handlers.go:257, internal/web/user_control_handlers.go:200, 327.

### 6. [MEDIUM] metaWebhook returns retryable 503 on permanent ErrInvalidDeliveryReceipt and defers cancel() inside nested loop

- **File**: `internal/web/meta_handlers.go` (lines `100-137`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: Lines 117-120 return HTTP 503 delivery_unconfirmed for every RecordMetaStatus error other than ErrDeliveryReceiptPending, including notifications.ErrInvalidDeliveryReceipt (returned by internal/notifications/meta_receipts.go:26-34 for invalid status values or invalid/future timestamps). Lines 135-136 call work, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 90*time.Second) followed by defer cancel() inside the nested entry/change loop, retaining timer contexts until metaWebhook returns. Voice-note download and AI transcription execute synchronously inside the webhook HTTP request.
- **Impact**: A single malformed or clock-skewed status callback in a Meta webhook batch triggers perpetual 503 retry storms and blocks processing of subsequent valid statuses/messages in that batch. Nested defer cancel() leaks timers for the request lifetime; synchronous voice-note processing can saturate API worker goroutines during bursts.
- **Recommendation**: Map notifications.ErrInvalidDeliveryReceipt to a non-retryable 400 (or log and continue after signature verification so one bad status cannot poison valid messages in the batch). Move change processing into a helper function (or call cancel() explicitly per iteration). Dispatch voice-note download/transcription and replies asynchronously via the durable job queue.

### 7. [MEDIUM] submitSupplierKYB calls external identity provider without a pre-committed send fence

- **File**: `internal/web/onboarding_handlers.go` (lines `189-216`)
- **Category**: `Reliability & External Consistency`
- **Evidence**: submitSupplierKYB verifies profile.Version != in.ExpectedVersion outside any lock, invokes CreatePersonVerification / CreateBusinessVerification against the external identity provider (lines 204, 206), and only afterwards calls s.runtime.Onboarding.SubmitKYB (line 212) to persist the provider reference. Contrast with createRepaymentCustomer (mono_handlers.go) and settlement.Register, which persist a PENDING/STARTED send fence before calling the provider.
- **Impact**: If profile.Version advances while the external identity call is in flight (or SubmitKYB fails transiently after the provider responds), the created external verification session is orphaned with no local reference, allowing duplicate billable provider checks or manual reconciliation gaps.
- **Recommendation**: Persist an idempotent KYB submission attempt fence (PENDING/STARTED) with expected_version before calling the external identity provider, and attach the returned provider reference on completion with an admin recovery path for unconfirmed attempts.

### 8. [MEDIUM] Post-commit EmitNotification errors are silently swallowed across onboarding, payment-claim, correction, and user-control handlers

- **File**: `internal/web/onboarding_handlers.go` (lines `406-413`)
- **Category**: `Reliability & Financial UX`
- **Evidence**: Post-commit EmitNotification errors are discarded with _, _ = across finishOnboardingChange (internal/web/onboarding_handlers.go:406, 409, 412), createBuyerPaymentClaim and decidePaymentClaim (internal/web/payment_claim_handlers.go:89, 210), decideCorrection (internal/web/reports_handlers.go:346), and updateNotificationPreferences / createPrivacyRequest / notifyUser (internal/web/user_control_handlers.go:68, 287, 399), without logging or transactional outbox persistence.
- **Impact**: If the notification store or DB briefly fails right after a committed state transition, critical security and financial notices (verification outcomes, payment claims/decisions, privacy requests, preference changes, recovery alerts) are silently dropped with no retry or operator visibility.
- **Recommendation**: Enqueue critical notifications into app.outbox_events inside the same transaction as the state mutation (matching settlement receipts and ledger events), or at minimum log EmitNotification failures with structured request_id, event_type, and resource ID and expose failure metrics. Related files: internal/web/payment_claim_handlers.go:89, 210; internal/web/reports_handlers.go:346; internal/web/user_control_handlers.go:68, 287, 399.

### 9. [MEDIUM] Stuck PREVIEWED external commands permanently block retries; critical ownership/settings audits are non-transactional

- **File**: `internal/web/platform_operations_handlers.go` (lines `226-279`)
- **Category**: `Financial & Operations Reliability`
- **Evidence**: BeginExternalCommand commits a PREVIEWED row before calling Collections.Retry/Cancel (internal/web/platform_operations_handlers.go:226-248). Verified in internal/platformops/external_commands.go:59-64 that any unfinished PREVIEWED row for retry_collection or cancel_collection blocks future commands of that type for that target_id indefinitely (only resolve_unknown_submission expires after 5 minutes), with no recovery handler to resolve stuck rows. Separately, transferOwnership (internal/web/platform_settings_handlers.go:468), setPlatformGovernance (line 302), updatePlatformSetting (line 215), and soloOwnerApprove (line 390) call s.runtime.Audit.Append after tx.Commit and ignore failures.
- **Impact**: A pre-submission failure or network error during retry_collection or cancel_collection leaves the command permanently stuck in PREVIEWED and locks operators out of retrying/cancelling that collection. A crash or DB error between Commit and Audit.Append loses the audit record for critical ownership transfers, governance switches, settings changes, and solo-owner self-approvals.
- **Recommendation**: Insert immutable app.audit_events rows inside the same DB transaction for transferOwnership, setPlatformGovernance, updatePlatformSetting, and soloOwnerApprove (matching message_recovery_handlers.go:130 and internal/settlement/receipts.go:196). Add an audited reconciliation flow for stuck PREVIEWED external commands (or clear them automatically only on typed pre-submission refusals proving no provider call occurred). Related file: internal/web/platform_settings_handlers.go:215, 302, 390, 468.

### 10. [MEDIUM] executeOperationsCommand trusts caller-supplied organization_id for audit logs, command records, and notifications

- **File**: `internal/web/platform_operations_handlers.go` (lines `226-280, 330-338`)
- **Category**: `Security & Audit`
- **Evidence**: executeOperationsCommand forwards caller-supplied in.OrganizationID directly to BeginExternalCommand (line 226), ExecuteCommand (line 263), Audit.Append (lines 248, 279), and notifyOperationsTarget (line 335). Verified in internal/platformops/controls.go:313 and internal/platformops/external_commands.go:76 that in.OrganizationID is inserted into app.operations_commands without checking that it matches the target record's organization.
- **Impact**: An operator acting on a resource in organization A can supply organization B's UUID (or leave it blank) in organization_id, misattributing immutable operations_commands history, audit_events records, and OperationsControlApplied notifications to the wrong tenant and obscuring org A's trail.
- **Recommendation**: Resolve the authoritative organization_id from the locked target row inside BeginExternalCommand/ExecuteCommand (rejecting requests where a non-empty caller-supplied organization_id disagrees), and emit Audit.Append and notifications using that server-verified organization_id.

### 11. [MEDIUM] NewRuntimeWithDB silently swallows DocumentScanner and notification fallback adapter init failures

- **File**: `internal/web/runtime.go` (lines `239, 274, 309, 402, 790-793, 818, 942`)
- **Category**: `Reliability & Readiness`
- **Evidence**: At lines 790-792, documents.NewWebhookScanner errors are silently dropped, leaving documentScanner == nil without appending to providerFailures (unlike objectStore at lines 777-783). At line 818, fallback, _ = notifications.NewAdapter(...) discards construction errors without appending to providerFailures. cfg.RetainedCollections() is also called repeatedly (lines 239, 274, 309, 402, 942), silently skipping errors at lines 274 and 309 while recording duplicates at lines 239, 402, and 942.
- **Impact**: Misconfigured document scanner or fallback notification adapters do not fail /readyz (len(s.runtime.ProviderFailures) > 0), allowing production/staging replicas to accept traffic with broken scanning or fallback messaging.
- **Recommendation**: Record safe initialization failure entries in providerFailures whenever a configured DocumentScanner or fallback notification adapter fails to construct. Parse cfg.RetainedCollections() once into a local variable and append its error once.

### 12. [MEDIUM] Idempotency middleware omits critical authority routes, corrupts CSV export replays, and makes 413 check unreachable

- **File**: `internal/web/server.go` (lines `192-199, 281-295, 351-380, 778-783`)
- **Category**: `Financial & Reliability`
- **Evidence**: requiresIdempotencyKey (lines 351-379) omits POST /api/v1/ops/platform-settings, POST /api/v1/ops/governance, POST /api/v1/ops/solo-owner/approve, POST /api/v1/ops/ownership/transfer, POST /api/v1/ops/website/{page}, POST /api/v1/buyer/relationships/consents, POST /api/v1/organizations/{organizationID}/distributor-imports (and subroutes), and POST /api/v1/buyer/me/verification/refresh. On replay (line 292), withIdempotency hardcodes Content-Type: application/json and drops Content-Disposition; meanwhile POST /api/v1/organizations/{organizationID}/reports/exports matches "/exports" and returns text/csv (internal/web/reports_handlers.go:134-136), which internal/idempotency/store.go:187-189 wraps into {"body": "...csv..."}. Also withBodyLimit (line 780) wraps withIdempotency with MaxBytesReader(3<<20), so oversized bodies hit io.ReadAll error (400 invalid_request, line 192) and never reach the 413 request_too_large check at line 197.
- **Impact**: Retried CSV export requests return JSON-wrapped CSV text with Content-Type: application/json and no attachment header, breaking downloads. Missing Idempotency-Key enforcement on critical authority and config routes prevents safe timeout replay after commit. Oversized uploads return HTTP 400 instead of 413.
- **Recommendation**: Add the missing mutating routes (especially /ops/platform-settings, /ops/governance, /ops/solo-owner/approve, /ops/ownership/transfer, /ops/website/, distributor-imports, and relationships/consents) to requiresIdempotencyKey. Exclude file/CSV export responses from JSON idempotency replay (or persist and restore response Content-Type and Content-Disposition with raw bytes). Check errors.As(err, &maxBytesErr) at line 193 to return 413 request_too_large.

### 13. [MEDIUM] Unbounded in-memory rate-limit map enables memory exhaustion; /webhooks/mono misses webhook rate limit

- **File**: `internal/web/server.go` (lines `567, 778-784, 799-825, 873-880`)
- **Category**: `Reliability & Security`
- **Evidence**: withRateLimit inserts s.rate[key] = window (internal/web/server.go:819) per unique IP with no maximum map capacity; pruneRateWindows (line 874) runs at most once per minute and keeps entries for rateWindowTTL (5 minutes). At line 806, webhookRateLimitPerMinute (3000/min) applies only to strings.HasPrefix(r.URL.Path, "/api/v1/webhooks/"), omitting the registered route POST /webhooks/mono (line 567). withBodyLimit (line 780) similarly checks only /api/ (though monoWebhook independently limits reads to 1 MiB+1).
- **Impact**: A distributed request flood or IPv6 source rotation can grow Server.rate without bound for 5 minutes, risking OOM per API replica. Legitimate Mono webhook bursts hitting /webhooks/mono are throttled at 120 req/min instead of 3000 req/min, delaying payment and mandate reconciliation.
- **Recommendation**: Cap s.rate with a bounded sharded map/LRU (or evict expired/oldest entries when exceeding a hard limit) and reuse isWebhookPath(r.URL.Path) at line 806 (and apply MaxBytesReader uniformly in withBodyLimit). Also use exact path equality rather than HasPrefix for /healthz exemptions.

### 14. [MEDIUM] addAccountRecoveryEvidence mints orphan user rows and transient sessions via VerifyOTPForTarget

- **File**: `internal/web/user_control_handlers.go` (lines `136-156`)
- **Category**: `Security & Account Hygiene`
- **Evidence**: When factor is verified_email or verified_phone, addAccountRecoveryEvidence calls s.runtime.Auth.VerifyOTPForTarget(in.ChallengeID, in.Code, "recovery", in.Channel, in.Identifier, auth.PurposeRecovery) at line 145. Verified in internal/auth/postgres.go:295-315 and internal/auth/store.go:265-277 that verifyOTP unconditionally calls findOrCreateUserTx (inserting a new active app.users row if the identifier does not exist) and creates an AAL1 session before returning. Only afterwards does the handler revoke the session and discover req.TargetUserID != user.ID.
- **Impact**: Submitting recovery-purpose OTP verification for an unregistered email/phone silently creates orphan app.users rows and transient app.sessions rows before rejecting the evidence. Submitting a valid code for a different existing account likewise mints an unnecessary session row only to immediately revoke it.
- **Recommendation**: Add a dedicated auth.Service method (e.g., VerifyOTPChallengeOnly) that verifies and consumes the OTP challenge and resolves only an existing user without creating users or sessions, and use it in addAccountRecoveryEvidence.

### 15. [LOW] Orphaned identity uploads on attach failure, restore copy validation bug, unbounded rollback context, and misaligned receipt endpoint

- **File**: `internal/web/native_identity_documents.go` (lines `49-58`)
- **Category**: `Reliability & API Correctness`
- **Evidence**: Four localized defects: (1) internal/web/native_identity_documents.go:49-57 writes uploaded identity evidence to object storage and app.documents before calling native.AttachEvidence(ctx, id, doc.ID), leaving orphaned files if attachment fails; (2) internal/web/website_content_handlers.go:133 runs ValidateWebsitePageCopy(page, in.Copy) unconditionally even when in.Action=='restore' (line 156), where in.Copy is ignored; (3) internal/web/mono_handlers.go:276 defers completionTx.Rollback(context.Background()) without a timeout; (4) internal/web/notification_receipt_handlers.go:104-119 performs no timestamp/replay check on generic X-Notification-Signature callbacks (which are no-ops) and would validate Meta WhatsApp callbacks against config.Token instead of WebhookSecret if posted to /webhooks/notifications/whatsapp.
- **Impact**: Failed identity evidence attachments orphan PII files in object storage; valid website restore requests can be rejected because of an unused copy payload; stalled DB rollbacks could linger without a deadline; and the generic notification receipt endpoint can mislead operators into treating a no-op/misaligned route as active confirmation.
- **Recommendation**: Validate attachability/state under lock before uploading in nativeIdentityDocument (or mark unattached uploads for cleanup); skip ValidateWebsitePageCopy when in.Action=='restore' in website_content_handlers.go:133; bound completionTx.Rollback with a short timeout context in mono_handlers.go:276; and reject Meta WhatsApp posts on /webhooks/notifications/whatsapp with 400 pointing to /webhooks/meta while adding timestamp validation or disabling no-op connector callbacks in notification_receipt_handlers.go.

### 16. [LOW] Missing UUID/hex validation, revoked-role oracle in revokeOperationsRole, and raw err.Error() arguments in settings handlers

- **File**: `internal/web/platform_operations_handlers.go` (lines `579-592, 601-650`)
- **Category**: `Security & Input Validation`
- **Evidence**: operationsCase (line 616), operationsDispute (line 642), and operationsAudit (line 601) do not validate UUID format on caseID, disputeID, or organization_id before querying PostgreSQL (unlike transitionOperationsCase, decideOperationsDispute, and operationsAnalyticsScorecard). permitSettlementRegistrationRetry (internal/web/settlement_review_handlers.go:126) checks len(id) != 64 without checking hex encoding. revokeOperationsRole (line 579) queries SELECT role FROM app.platform_role_assignments WHERE id=$1::uuid without AND revoked_at IS NULL. platform_settings_handlers.go lines 59, 246, 269, 449, and 464 pass raw err.Error() to writeProblem on 5xx responses (currently redacted by safeProblemDetail for status >= 500, though still fragile).
- **Impact**: Invalid UUIDs trigger 403/503/404 instead of 400 and waste DB round trips. revokeOperationsRole lets a PermissionManageAccess caller without BreakGlass/PlatformOwner distinguish historical privileged assignment UUIDs (403) from missing/non-privileged UUIDs (404/409). Raw err.Error() arguments risk leaking DB details if status handling ever changes.
- **Recommendation**: Validate UUIDs with uuid.Parse in operationsCase, operationsDispute, and operationsAudit; validate hex.DecodeString(id) in permitSettlementRegistrationRetry; add AND revoked_at IS NULL to revokeOperationsRole:579; and pass static safe messages to writeProblem in platform_settings_handlers.go:59, 246, 269, 449, 464 while logging underlying errors with request_id (matching order_errors.go:34-36).

### 17. [LOW] providerWork ignores Paystack, Flutterwave, Monnify, and multi-account Mono connections

- **File**: `internal/web/provider_work.go` (lines `46-55`)
- **Category**: `Operations & Observability`
- **Evidence**: providerWork checks only if s.runtime.Mono != nil (line 49) and emits a single "Mono" status entry, ignoring s.runtime.MonoAccounts, s.runtime.PaystackAccounts, and s.runtime.NativeBankAccounts (Flutterwave/Monnify).
- **Impact**: Deployments using Paystack, Flutterwave, Monnify, or retained Mono accounts see only "Mono: not_configured", obscuring active and reconciliation-only bank collection rails in the admin console.
- **Recommendation**: Iterate over s.runtime.monoAccountClients(), s.runtime.PaystackAccounts, and s.runtime.NativeBankAccounts to report every configured provider account and its operational mode.

## World-Class Recommendations

- Centralize privileged guard rails into a single declarative route policy table: declare auth level (public/user/org/platform), CSRF, fresh MFA, cooling-off enforcement, idempotency requirement, response cacheability (JSON vs binary/CSV), rate-limit tier, and required audit action per route at registration time so new handlers cannot silently omit cooling-off, idempotency, or audit checks.
- Unify authority verification and immutable audit emission inside DB transactions: enforce access.LockPlatformAuthority(ctx, tx, ...) plus INSERT INTO app.audit_events and app.outbox_events inside a single transaction helper across all platform settings, governance, settlement review, recovery, and operations handlers, eliminating post-commit lost audits/notifications and role-revocation TOCTOU windows.
- Move synchronous third-party webhook work (Meta voice-note download, AI transcription, reply submission) onto the durable background job queue so webhook handlers strictly verify signatures, deduplicate/persist the event, enqueue work, and acknowledge promptly with precise 4xx vs 5xx status semantics.
- Adopt a strict external-provider send-fence state machine for KYB submission and ops external commands (matching settlement.Register and createRepaymentCustomer): persist intent before calling any external API, record typed pre-submission vs post-submission outcomes, and provide a standard operator reconciliation endpoint for every stuck PENDING/STARTED/PREVIEWED state.
- Replace the unbounded per-replica rate-limit map with a bounded sharded TTL/LRU structure (and optionally share webhook/API flood protection at the edge/Redis), while exposing Prometheus counters for rate-limit map occupancy, dropped post-commit notifications, stuck external commands, and swallowed provider init failures.

## Files Assigned

- `internal/web/mandate_recovery_handlers.go`
- `internal/web/message_recovery_handlers.go`
- `internal/web/meta_handlers.go`
- `internal/web/mono_handlers.go`
- `internal/web/native_identity_documents.go`
- `internal/web/native_identity_handlers.go`
- `internal/web/notification_receipt_handlers.go`
- `internal/web/notification_recipients.go`
- `internal/web/onboarding_handlers.go`
- `internal/web/order_errors.go`
- `internal/web/order_handlers.go`
- `internal/web/organization_handlers.go`
- `internal/web/outbox_notifications.go`
- `internal/web/ownership_transfer.go`
- `internal/web/payment_claim_handlers.go`
- `internal/web/paystack_provider.go`
- `internal/web/platform_operations_handlers.go`
- `internal/web/platform_settings_handlers.go`
- `internal/web/provider_work.go`
- `internal/web/referral_handlers.go`
- `internal/web/relationship_handlers.go`
- `internal/web/reports_handlers.go`
- `internal/web/runtime.go`
- `internal/web/secure_link_handlers.go`
- `internal/web/seller_settlement_handlers.go`
- `internal/web/server.go`
- `internal/web/settlement_handlers.go`
- `internal/web/settlement_review_handlers.go`
- `internal/web/setup_handlers.go`
- `internal/web/support_handlers.go`
- `internal/web/user_control_handlers.go`
- `internal/web/verification_recovery_handlers.go`
- `internal/web/website_content_handlers.go`
- `internal/web/workspace_summary_handlers.go`
