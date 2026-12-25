# Audit Shard: `10_internal_buyers_mandates_onboarding`

- **Wave**: 2
- **Base commit**: `dfc97d6`
- **Files in shard**: 41 (7120 lines)
- **Files inspected**: 41
- **Findings**: 37 (critical: 0, high: 12, medium: 16, low: 9)

## Summary

Exhaustively audited all 41 files in `internal/buyers` (15), `internal/consumer` (8), `internal/mandates` (13), and `internal/onboarding` (5) at commit `dfc97d6`, cross-checking directly against PostgreSQL migrations (`003`, `022`, `023`, `026`, `047`, `052`, `125`, `126`, `135`, `149`, `150`, `152`, `165`, `166`, `167`, `168`, `170`, `171`, `182`, `184`, `195`, `213`, `219`, `220`), `infra/postgres/roles.sql`, `internal/access`, `internal/identity`, `internal/ledger/consumer.go`, and `internal/web` callers. Found 0 critical, 12 high, 16 medium, and 9 low verified issues (37 total). Most urgent risks: (1) `buyers.Accept` bypasses suspended/revoked business workspaces due to restrictive RLS hiding the existing business row; (2) hardcoded fallback key, HMAC/AES key reuse without domain separation, and missing AES-GCM AAD in `buyers/postgres.go`; (3) dead `lookup_attempts` rate limit on PostgreSQL invitations; (4) consumer sales bypassing organization suspension, closure, and risk holds; (5) `mandates.BlockMandate` replay re-pausing reactivated mandates and `RestoreAuthorization` lacking an intent fence and ceiling cap; (6) cleartext `http://` allowed in `mandates.NewWebhookProvider`; (7) missing in-transaction membership/org-status locking in `buyers.CreateInvitation` and `onboarding.PostgresStore.apply`; and (8) consumer `claim`/`payment` capped against unreduced `Total - Paid` instead of `Outstanding`. Note that the `mandates/provider.go` capacity-reuse improvement landed in `18f799d..dfc97d6` (`app.mandate_unused_capacity`) was verified and excluded from findings.

## Findings

### 1. [HIGH] Buyer invitation lookup_attempts cap is dead code in PostgreSQL (never incremented)

- **File**: `internal/buyers/postgres.go` (lines `166-192, 545-552`)
- **Category**: `Security & Auth / Rate Limiting`
- **Evidence**: `PostgresStore.Preview` (line 172) and `InvitationTarget` (line 183) check `if row.LookupAttempts >= 10`, matching the in-memory `Store.Preview` which increments `record.lookupAttempts++` (internal/buyers/store.go:345). However, `PostgresStore.lookup` (line 545) calls `app.buyer_invitation_by_token_hash($1)`, defined in db/migrations/023_buyer_persistence_primitives.sql:10-42 as a pure SQL `SELECT`. No SQL function or Go code anywhere in the repository ever increments `lookup_attempts`.
- **Impact**: The per-invitation lookup attempt limit is completely non-functional against PostgreSQL. Repeated probing of invitation preview and target/OTP endpoints is never throttled by `lookup_attempts`.
- **Recommendation**: Update `app.buyer_invitation_by_token_hash` (or add a dedicated `app.record_invitation_lookup` SECURITY DEFINER function) to atomically increment `lookup_attempts` inside an `UPDATE ... WHERE lookup_attempts < 10 RETURNING ...` (distinguishing read-only internal checks in `Accept` from public `Preview`/`InvitationTarget` calls), and apply IP/token rate limiting at the HTTP edge.

### 2. [HIGH] Accept silently bypasses suspended or revoked business workspaces by minting a new organization

- **File**: `internal/buyers/postgres.go` (lines `284-345`)
- **Category**: `Security & Auth / Tenant Isolation`
- **Evidence**: In internal/buyers/postgres.go:284, when input.WorkspaceID == "", Accept looks up an existing business via `SELECT id::text FROM app.businesses WHERE owner_user_id=$1::uuid AND (($5<>'' AND organization_id=NULLIF($5,'')::uuid) OR ($5='' AND lower(legal_name)=lower($2) AND business_address=$3 AND business_type=$4))`. However, db/migrations/170_current_purchasing_authority.sql:44 attaches restrictive policy `current_business_owner` using `app.purchasing_authority_current(id)`, which (db/migrations/213_single_owner_business.sql:26-34,173-180) evaluates `false` when the linked organization is `suspended`/`closed` or the owner's membership is `suspended`/`removed`. The SELECT returns pgx.ErrNoRows, so Accept inserts a brand-new `app.businesses` row and invokes `app.ensure_business_workspace(...)` (line 340), minting a fresh `onboarding` organization and active `owner` membership.
- **Impact**: A suspended business owner or a user whose ownership of a business workspace was revoked can accept a new supplier invitation with the same legal name, address, and business type and receive a brand-new active organization workspace, bypassing the suspension or revocation.
- **Recommendation**: Check for existing businesses (including suspended, closed, or revoked workspaces) through a narrowly scoped SECURITY DEFINER lookup or explicit status check inside Accept, and fail closed when a matching business is suspended, closed, or has revoked ownership rather than creating a replacement workspace.

### 3. [HIGH] Hardcoded fallback crypto key, HMAC/AES key reuse without domain separation, and missing AES-GCM AAD

- **File**: `internal/buyers/postgres.go` (lines `41-46, 589-616`)
- **Category**: `Security & Auth / Cryptography`
- **Evidence**: NewPostgresStore (internal/buyers/postgres.go:43-45) and NewStore (internal/buyers/store.go:267-269) silently replace an empty `tokenHashKey` with the hardcoded constant `"development-only-change-me"`. Additionally, `encrypt` and `decrypt` (internal/buyers/postgres.go:589-616) derive the AES-256-GCM key as bare `sha256.Sum256(s.key)`—reusing the same root key used by HMAC-SHA256 in `hashToken` and `hashTarget` without HKDF/domain separation—and pass `nil` AAD to `gcm.Seal` and `gcm.Open`.
- **Impact**: If an empty key reaches a runtime constructor, invitation token HMACs, target HMACs, and encrypted PII/tokens become trivially forgeable and decryptable. Without domain separation and AAD, AES-GCM ciphertexts (`target_ciphertext`, `token_ciphertext`, `payload_ciphertext`) can be swapped across rows, columns, or organizations by anyone able to write to the table while still decrypting cleanly.
- **Recommendation**: Fail closed (return an error or refuse startup) when `tokenHashKey` is empty or below minimum entropy outside development tests. Derive separate subkeys via HKDF-SHA256 for token HMAC, target HMAC, and AES-GCM encryption, and pass canonical AAD (`table:column:organization_id:row_id`) into both `gcm.Seal` and `gcm.Open`.

### 4. [HIGH] AddBankAccountReference trusts caller-supplied OwnershipState and verification fields

- **File**: `internal/buyers/postgres.go` (lines `505-524`)
- **Category**: `Security & Auth / Integrity`
- **Evidence**: `PostgresStore.AddBankAccountReference` (internal/buyers/postgres.go:505-524) and `Store.AddBankAccountReference` (internal/buyers/store.go:483-509) accept caller-supplied `reference.OwnershipState` verbatim via `defaultValue(reference.OwnershipState, "pending")` (postgres.go:516, store.go:505), along with unvalidated `AccountNameResult`, `MaskedAccount`, and `AccountType`. `PostgresStore.AddBankAccountReference` also relies purely on RLS without validating `ownerType` or `ownerID` ownership in Go, and ignores caller `ctx`. (Note: no HTTP handler currently calls this method.)
- **Impact**: If wired to an API handler or service caller, callers could self-assert `ownership_state = "verified"` and fabricate account-name verification results without any provider evidence.
- **Recommendation**: Force `OwnershipState = "pending"` on creation (transitioning to `"verified"` only via a provider-verified flow), validate `ownerType` (`person`/`business`), mask/validate `MaskedAccount`, accept `context.Context`, and verify `ownerID` ownership explicitly.

### 5. [HIGH] CreateInvitation lacks in-transaction membership/org-status locking and strict input validation

- **File**: `internal/buyers/postgres.go` (lines `78-165`)
- **Category**: `Security & Auth / Tenant Isolation`
- **Evidence**: `PostgresStore.CreateInvitation` (internal/buyers/postgres.go:78-165) sets `app.current_user_id` and `app.current_organization_id` and inserts into `app.buyer_invitations` without checking or locking `app.memberships`, `app.users.status`, or `app.organizations.status` (unlike `lockImportAuthority` in internal/buyers/import_batches.go:103-116). The RLS policy `buyer_invitation_tenant_isolation` (db/migrations/003_milestone2_buyers_identity.sql:158-160) verifies only `organization_id = current_setting('app.current_organization_id', true)::UUID`. In addition, `validateInvitationInput` (internal/buyers/store.go:583-591) checks only non-empty strings, omitting email/phone format, `BusinessType` enum, and 500-byte length checks enforced by `validateImport`.
- **Impact**: Any direct caller or revoked/suspended member passing an organization ID between middleware check and commit can create invitations in DB for that organization, and single-invitation creation accepts malformed emails/phones, arbitrary business types, and oversized text fields.
- **Recommendation**: Call `lockImportAuthority` (locking active membership, user, and non-suspended/non-closed organization `FOR SHARE`) inside `createInvitationTx`, accept `context.Context`, and share the stricter format/enum/length validation rules from `import_batches.go` inside `validateInvitationInput`.

### 6. [HIGH] Consumer claim and payment validate against unreduced Total-Paid instead of Outstanding

- **File**: `internal/consumer/actions.go` (lines `78-102`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In internal/consumer/actions.go, `case "claim"` (lines 78-89) does not reject `s.State == "cancelled"` or `s.State == "completed"` and validates `ev.Amount > s.Terms.Total - s.Paid` (line 82). `case "payment"` (lines 90-93) likewise checks `ev.Amount > s.Terms.Total - s.Paid` (line 91) instead of `s.Outstanding`. Both ignore `s.Reduction` (which reduces the effective sale price in `calculateBalances` at internal/consumer/model.go:200).
- **Impact**: Buyers can submit payment claims on cancelled or completed sales, and after a price reduction (e.g., Total=100k, Paid=50k, Reduction=60k -> Outstanding=0, RefundDue=10k), a retailer can still record an additional 50k payment, inflating `RefundDue` to 60k rather than capping receipts against the remaining price owed.
- **Recommendation**: Reject `claim` unless `s.State == "active"`, and cap both `claim` and active-sale `payment` amounts at `s.Outstanding` (preserving an explicit late-transfer path only if intentionally desired on cancelled sales with dedicated labeling).

### 7. [HIGH] Consumer sales bypass organization suspension, closure, and risk-hold enforcement

- **File**: `internal/consumer/store.go` (lines `134-141, 142-196, 301-389`)
- **Category**: `Security & Auth / Tenant Isolation`
- **Evidence**: `sellerPermission` (internal/consumer/store.go:134-141) queries `app.memberships m JOIN app.users u ON u.id=m.user_id` with `FOR SHARE OF m,u`, omitting `app.organizations o` and `o.status NOT IN ('suspended','closed')` (unlike `lockImportAuthority` in internal/buyers/import_batches.go:108, `consumer.Summaries` in internal/consumer/summary.go:46, and `access.LockOrganizationAuthority`). `app.consumer_retailer_ready` (db/migrations/152_consumer_automatic_activation.sql:13-26) also omits checking `o.status`. Crucially, the HTTP handler `consumerSales` (internal/web/consumer_handlers.go:13-149) does not call `requireOrganizationAccess`, so it bypasses both the `organization_suspended` check and active risk-hold checks.
- **Impact**: Owners of suspended or closed organizations—and organizations under active risk holds—can still connect a receiving bank account, create consumer installment sales, record payments, release goods, issue price reductions, and record refunds.
- **Recommendation**: Join `app.organizations o` in `sellerPermission`, require `o.status NOT IN ('suspended','closed')`, and lock `FOR SHARE OF m,u,o`. Also check `o.status NOT IN ('suspended','closed')` inside `app.consumer_retailer_ready`, and route org-scoped `consumerSales` operations through `requireOrganizationAccess` (or enforce risk-hold checks inside `consumer.Store`).

### 8. [HIGH] Mandate reuse misses ends_at > now() and GetMandate can reactivate locally Paused mandates

- **File**: `internal/mandates/provider.go` (lines `147, 272-315`)
- **Category**: `Financial & Ledger Correctness / Reliability`
- **Evidence**: (1) In `PostgresProvider.CreateAuthorizationSession` (internal/mandates/provider.go:147), reuse queries `state IN ('active','pending') ... AND (ends_at IS NULL OR ends_at >= $5)` without checking `ends_at > now()` (so if `input.RequiredUntil` is zero or in the past, an already-expired mandate not yet transitioned by background sweep is reused) and omits `buyer_subject_type='business'`. (2) In `GetMandate` (lines 296-315), only local `Cancelled`/`Expired` are protected from remote overwrite; a locally `Paused` mandate without `CancellationRequested` (e.g., paused by webhook) is reactivated if a stale `Active` remote lookup completes. (3) `GetMandate` does not verify `remoteMandate.ProviderID == providerID`, swallows `json.Unmarshal` error on `metadata` (line 293), and skips `ends_at` expiry check when `p.remote == nil` (lines 272-277).
- **Impact**: New credit obligations can be bound to an already-expired mandate if `RequiredUntil` is unset, and an in-flight stale `GetMandate` lookup can overwrite a `Paused` block back to `Active` and permit unwanted debits. A misbehaving remote adapter returning a different `ProviderID` can also mutate the wrong local mandate row.
- **Recommendation**: Add `AND buyer_subject_type='business' AND (ends_at IS NULL OR ends_at > now())` to mandate reuse and validate live columns instead of returning raw `metadata` JSON. In `GetMandate`, enforce `remoteMandate.ProviderID == providerID`, validate `remoteMandate.Status` against known enum values, prevent stale lookups from clearing a local `Paused` state without explicit unpause verification, return JSON unmarshal errors, and enforce `ends_at <= now()` expiry even when `p.remote == nil`.

### 9. [HIGH] RestoreAuthorization lacks a durable intent fence and allows silent mandate ceiling increases

- **File**: `internal/mandates/provider.go` (lines `408-451`)
- **Category**: `Financial & Ledger Correctness / Reliability`
- **Evidence**: `PostgresProvider.RestoreAuthorization` (internal/mandates/provider.go:408-451) calls `p.remote.RestoreAuthorization(ctx, providerID)` directly (line 417) without first recording a durable `app.mandate_authorization_intents` row (unlike `CreateAuthorizationSession` at lines 158-174). When the remote returns a mandate, line 424 sets `restored.AmountCeiling = previous.AmountCeiling` only if `<= 0` and does NOT reject `restored.AmountCeiling > previous.AmountCeiling` (unlike `saveAuthorization` at line 189). The subsequent `INSERT` uses caller `ctx` (not `context.WithoutCancel`), and the non-remote fallback (line 450) calls `CreateAuthorizationSession` without `RequiredUntil`.
- **Impact**: A crash, cancellation, or DB error after the provider creates a restored mandate leaves a live bank debit authorization with no local record and no reconciliation intent. A provider returning a larger ceiling silently raises the buyer's authorized debit limit.
- **Recommendation**: Record a `STARTED` `app.mandate_authorization_intents` fence before invoking `p.remote.RestoreAuthorization`, reject `restored.AmountCeiling > previous.AmountCeiling` and `restored.ProviderID == previous.ProviderID`, persist the confirmed mandate using a bounded `context.WithoutCancel(ctx)`, and propagate `RequiredUntil` on the fallback path.

### 10. [HIGH] BlockMandate replay can re-pause reactivated mandates, lacks nil guard, and emits duplicate revocation events

- **File**: `internal/mandates/provider.go` (lines `533-575`)
- **Category**: `Financial & Ledger Correctness / Reliability`
- **Evidence**: In `PostgresProvider.BlockMandate` (internal/mandates/provider.go:533-575): (1) line 538 dereferences `p.pool` without a nil guard; (2) line 555 silently ignores `json.Unmarshal` errors on `metadata`; (3) lines 550-560 unconditionally overwrite `app.payment_mandates.state` with `status` (except when `old` is `cancelled`/`expired`) before checking `ON CONFLICT(mandate_id,provider_event_id) DO NOTHING` on `app.mandate_events` at line 562; (4) `outbox_events` inserts `'MANDATE_REVOKED'` at line 572 even when the event is a duplicate or `old == new`; and (5) out-of-order `Paused` and `Failed` signals overwrite one another without precedence.
- **Impact**: Replaying an old authenticated `Paused` webhook after a mandate has been legitimately reactivated silently re-pauses the mandate and blocks valid collections. Duplicate deliveries emit redundant `MANDATE_REVOKED` notifications, and calling `BlockMandate` on a nil-pool provider panics.
- **Recommendation**: Guard `p == nil || p.pool == nil`, return JSON unmarshal errors, insert into `app.mandate_events ... ON CONFLICT DO NOTHING RETURNING id` FIRST and return early (without updating `payment_mandates` or emitting an outbox event) when the event was already processed. Preserve terminal precedence (`cancelled`/`expired` > `failed` > `paused`) and emit `MANDATE_REVOKED` only when the state actually transitions.

### 11. [HIGH] WebhookProvider allows plaintext HTTP endpoints with Bearer token auth and lacks header-injection checks

- **File**: `internal/mandates/webhook.go` (lines `25-34, 116`)
- **Category**: `Security & Auth / Transport Security`
- **Evidence**: In internal/mandates/webhook.go:27, `NewWebhookProvider` accepts `(parsed.Scheme != "https" && parsed.Scheme != "http")` without restricting plaintext `http://` to development/test environments, and line 116 unconditionally sends `Authorization: Bearer ` + `p.token`. Line 30 checks only `token == ""` without rejecting `\r` or `\n` (unlike `internal/providers/paystack/paystack.go:39`).
- **Impact**: A misconfigured `http://` endpoint in staging or production transmits the mandate connector Bearer token and mandate state responses in plaintext, exposing credentials and allowing MITM modification of active/cancelled mandate decisions.
- **Recommendation**: Require `parsed.Scheme == "https"` in `NewWebhookProvider` (allowing loopback `http://` only via an explicit test helper or development-only flag) and reject tokens containing control/newline characters (`\r`, `\n`). Consider blocking private/link-local/metadata IP targets via a custom dialer where connectors are external.

### 12. [HIGH] Onboarding PostgresStore.apply skips in-transaction authority and suspension locks on sensitive updates

- **File**: `internal/onboarding/postgres.go` (lines `144-211`)
- **Category**: `Security & Auth / Tenant Isolation / Concurrency`
- **Evidence**: `PostgresStore.apply` (internal/onboarding/postgres.go:144-211) calls `s.begin(org)`, which sets only `app.current_organization_id` and never sets `app.current_user_id`. Only `change == "billing.approved"` calls `access.LockPlatformAuthority`; all supplier mutations (`settlement.updated`, `billing.updated`, `credit_policy.updated`, `consents.accepted`, `representative.updated`, `kyb.submitted`) rely purely on the HTTP handler's prior check without locking `app.memberships`, `app.users`, or `app.organizations`. Also no store method accepts `context.Context`.
- **Impact**: A concurrent owner revocation, user suspension, or organization suspension occurring between middleware authorization and transaction commit will not prevent sensitive onboarding updates (settlement destination changes, billing changes, consent acceptance, or credit policy changes) from committing.
- **Recommendation**: Require `actor` authorization inside `apply` via `access.LockOrganizationAuthority` (locking `memberships`, `users`, and `organizations` `FOR SHARE`) for all supplier-initiated changes, set `app.current_user_id` in the transaction, and thread `context.Context` through all `Service` and `PostgresStore` methods.

### 13. [MEDIUM] InvitationPipeline lacks in-transaction membership verification and in-memory parity

- **File**: `internal/buyers/invitation_pipeline.go` (lines `22-79`)
- **Category**: `Tenant Isolation / Reliability`
- **Evidence**: `PostgresStore.InvitationPipeline` (internal/buyers/invitation_pipeline.go:22-55) executes `s.beginTxContext(ctx, userID, organizationID)` and reads `app.buyer_invitations` without verifying active membership, role, or org status (`buyer_invitation_tenant_isolation` checks only `app.current_organization_id()`). Meanwhile, in-memory `Store.InvitationPipeline` (lines 57-79) leaves `SourceReference`, `BusinessID`, `Trades`, and `ZeroBalanceObligations` always empty/zero.
- **Impact**: Any direct caller or mis-scoped handler passing a foreign `organizationID` can read up to 500 invitations (proposed legal names, source references, states, timestamps, accepted business IDs) without being an active member. Development tests against the in-memory store also miss pipeline fields.
- **Recommendation**: Verify active membership and `access.PermissionReadOrganization` inside the `InvitationPipeline` transaction (and tighten RLS on `app.buyer_invitations` to require active membership), and populate parity fields in the in-memory store.

### 14. [MEDIUM] Accept workspace join does not lock user or organization rows against concurrent suspension

- **File**: `internal/buyers/postgres.go` (lines `264-273`)
- **Category**: `Concurrency / Auth`
- **Evidence**: In `PostgresStore.Accept` (internal/buyers/postgres.go:269), the workspace-join query runs `SELECT ... FROM app.organizations o JOIN app.memberships m ON m.organization_id=o.id ... WHERE ... AND o.status NOT IN ('suspended','closed') FOR UPDATE OF m`. It locks only `m`, not `o` or `app.users`, unlike `lockImportAuthority` (internal/buyers/import_batches.go:108) which locks `FOR SHARE OF m,u,o`.
- **Impact**: A concurrent organization suspension/closure or user account suspension is not serialized against `Accept`, allowing a buyer invitation to attach to a workspace or user being suspended in parallel.
- **Recommendation**: Join `app.users u ON u.id=m.user_id`, require `u.status='active'`, and lock `FOR SHARE OF m,u,o` (or `FOR UPDATE OF m FOR SHARE OF u,o`).

### 15. [MEDIUM] ListCustomers swallows DB errors and customer directory queries omit actor membership checks

- **File**: `internal/buyers/postgres.go` (lines `360-385, 645-672`)
- **Category**: `Reliability / Tenant Isolation`
- **Evidence**: `PostgresStore.ListCustomers` (internal/buyers/postgres.go:360-385) swallows every DB/scan/row error and returns `[]Customer{}`. Both `ListCustomers` and `ReadCustomers` (lines 645-672) call `s.beginTx("", organizationID)` with an empty `userID`, and `app.supplier_customers` (db/migrations/213_single_owner_business.sql:111-130) is `SECURITY DEFINER` checking only `app.current_organization_id()`. Both also ignore caller `ctx`.
- **Impact**: Database failures silently render as "no customers" to callers of `ListCustomers`. Any internal caller passing an `organizationID` without prior membership checks can read that supplier's customer list because neither Go nor SQL validates `app.current_user_id()`.
- **Recommendation**: Deprecate `ListCustomers` in favor of a context-aware `ReadCustomers(ctx, actorUserID, organizationID)` that sets `app.current_user_id` and checks active membership (`FOR SHARE`) inside the transaction (and inside `app.supplier_customers`), propagating all errors explicitly.

### 16. [MEDIUM] RefreshBusinessVerification risks wedging intents on cancel, ignores RowsAffected, and allows non-expiring verifications

- **File**: `internal/buyers/verification.go` (lines `67-146`)
- **Category**: `Reliability / Concurrency / Auth`
- **Evidence**: In `PostgresStore.RefreshBusinessVerification` (internal/buyers/verification.go:67-146): (1) it commits `state='STARTED'` without first checking `ctx.Err()`; (2) after the remote provider call returns, it opens the write-back transaction using the caller's potentially cancelled `ctx` (lines 106-146), which can fail to persist a live provider reference and wedge the intent in `STARTED`; (3) the `UPDATE app.buyer_verification_intents ... WHERE id=$1::uuid AND (provider_reference IS NULL OR provider_reference=$2)` (line 120) ignores `RowsAffected()`; (4) line 124 treats `session.ExpiresAt.IsZero()` as never expiring (unlike `supplierIdentityDecision` in internal/web/onboarding_handlers.go:457, which requires a non-zero future expiry); and (5) lines 140-142 downgrade `failed`/`expired` authority cases to `'pending'` instead of `'rejected'`/`'expired'`.
- **Impact**: Client disconnects during a provider request can leave verification intents stuck in `STARTED` requiring manual ops recovery. A provider omitting `ExpiresAt` grants perpetual buyer verification. Ignored `RowsAffected()` can mark a subject verified even if `provider_reference` unexpectedly conflicted.
- **Recommendation**: Check `ctx.Err()` before committing `STARTED`. Use `context.WithoutCancel(ctx)` with a bounded timeout for the post-provider persistence transaction, assert `RowsAffected() == 1` on the intent update, require non-zero future `ExpiresAt` (or an explicit bounded policy TTL) for `verified` status, and map `failed`/`expired` authority outcomes to `'rejected'`/`'expired'`.

### 17. [MEDIUM] ResolveVerificationAttempt scans nullable started_at as non-pointer and omits audit_events logging

- **File**: `internal/buyers/verification_recovery.go` (lines `19-120`)
- **Category**: `Reliability / Auditability`
- **Evidence**: In `PostgresStore.ResolveVerificationAttempt` (internal/buyers/verification_recovery.go:63-119): (1) line 63 scans nullable column `started_at` (db/migrations/125_buyer_verification_intents.sql:7) into non-pointer `time.Time`, which fails on NULL; (2) lines 80-118 persist the post-remote recovery result using caller `ctx` instead of `context.WithoutCancel(ctx)`; (3) line 115 does not check `RowsAffected()` and neither the store nor `resolveVerificationRequest` (internal/web/verification_recovery_handlers.go:32-55) writes an `app.audit_events` row; and (4) `reason` is stored untrimmed. `ListVerificationAttempts` also lacks a nil-pool guard and pagination beyond 100 rows.
- **Impact**: Manual provider-recovery decisions lack structured immutable entries in `app.audit_events`, and a NULL `started_at` blocks recovery permanently with a scan error. A disconnect after remote confirmation can abort persistence.
- **Recommendation**: Scan `started_at` into `*time.Time` (failing cleanly if nil), use `context.WithoutCancel(ctx)` with timeout for the final transaction, verify `RowsAffected() == 1`, trim `reason`, insert an explicit `app.audit_events` record in the same transaction, add nil-pool guards, and add cursor pagination to `ListVerificationAttempts`.

### 18. [MEDIUM] Consumer sale transitions to completed even when RefundDue > 0

- **File**: `internal/consumer/actions.go` (lines `156-175`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In internal/consumer/actions.go:156-159, `reduce_price` does not reject `s.State == "completed"` and never reopens a completed sale when `s.RefundDue > 0`. Further, line 172-174 transitions `s.State` from `"active"` to `"completed"` solely on `s.ReceivedAt != nil && s.Outstanding == 0 && s.CaseState != "requested" && s.CaseState != "escalated"`, ignoring `s.RefundDue > 0`.
- **Impact**: A sale where the retailer owes the customer a refund after a price reduction is marked `completed`, obscuring open refund liabilities in operational dashboards and customer views.
- **Recommendation**: Add `&& s.RefundDue == 0` to the completion condition at line 172, and transition `completed` back to `active` if `reduce_price` creates a positive `s.RefundDue`.

### 19. [MEDIUM] Unlinked payment matching an open claim reference silences consumer due reminders forever

- **File**: `internal/consumer/actions.go` (lines `90-100`)
- **Category**: `Financial & Ledger Correctness / Reliability`
- **Evidence**: In `Sale.Apply` (internal/consumer/actions.go:94-100), matching a `payment` to a `claim` is enforced only when `in.RelatedID != ""`. A retailer can confirm a payment with the exact same `Reference` and amount as an open `claim` without passing `RelatedID`. `DueAmount` (internal/consumer/notices.go:142-155) and `Summaries` (internal/consumer/summary.go:55) check only `d.RelatedID == ev.ID && d.Action IN ('payment','reject_claim')`.
- **Impact**: If the retailer records the transfer directly without linking `RelatedID`, the customer's claim remains stuck as unresolved forever—permanently silencing all future payment due reminders (`DueAmount` returns 0) and leaving `pending_claim_count` inflated.
- **Recommendation**: In `case "payment"`, reject when an unresolved `claim` exists with the same `Reference` and `in.RelatedID == ""`, prompting the retailer to resolve that claim (or auto-link it when amount, reference, and timestamp match exactly).

### 20. [MEDIUM] EnqueueReminders performs an unbounded scan and halts on the first failing sale

- **File**: `internal/consumer/notices.go` (lines `80-106`)
- **Category**: `Reliability / Concurrency`
- **Evidence**: `Store.EnqueueReminders` (internal/consumer/notices.go:80-106) executes `SELECT ... FROM app.consumer_reminder_work()`, which returns every active consumer sale in the database with no `LIMIT` or cursor (db/migrations/149_consumer_sales.sql:84-86). It then calls `s.enqueueDue` sequentially and aborts immediately on the first returned error (line 102).
- **Impact**: As active consumer sales grow, the scan consumes unbounded memory and holds a long DB loop. One corrupt row (e.g., malformed `terms` JSON) or transient error acts as a poison pill, stopping reminders for every subsequent sale in the queue.
- **Recommendation**: Paginate `consumer_reminder_work` with a cursor and batch limit (e.g., 100-500 rows), continue past per-sale errors while accumulating them via `errors.Join`, and log/alert on poison-pill sale IDs.

### 21. [MEDIUM] Consumer sale Create permits owner self-dealing and emits no audit or customer-offer event

- **File**: `internal/consumer/store.go` (lines `142-196`)
- **Category**: `Financial & Ledger Correctness / Security`
- **Evidence**: `Store.Create` (internal/consumer/store.go:142-196) never checks that the invited `target` email/phone does not belong to the creating actor or organization owner, writes no `app.audit_events` record, and emits no customer notification/outbox event. Meanwhile, db/migrations/153_dsa_referrals.sql:103 counts accepted `app.consumer_sales` toward DSA referral qualification.
- **Impact**: A retailer owner can create and accept a consumer sale addressed to their own email or phone to trigger referral qualification without an arm's-length customer, and sale creation lacks an audit trail and durable invitation notice.
- **Recommendation**: Reject offers whose normalized target matches the creating user's/owner's verified email or phone (mirroring the B2B self-trade guard in `buyers/postgres.go:265`), emit an `app.audit_events` record on `Create`, and enqueue an outbox notification for the invited customer.

### 22. [MEDIUM] Consumer List omits Role, Act locks platform authority twice, and consumer_events errors are masked

- **File**: `internal/consumer/store.go` (lines `257-296, 308-322, 363-366`)
- **Category**: `Reliability / Code Correctness`
- **Evidence**: In internal/consumer/store.go: `List` (lines 257-296) calls `histories(ctx, tx, items)` and never sets `items[i].Role` (unlike `Get`, `Create`, and `Act`). `Act` calls `access.LockPlatformAuthority` twice when `admin == true` (lines 308 and 318). Line 363-366 replaces every Postgres error on `INSERT INTO app.consumer_events` (including RLS/trigger errors) with a generic duplicate-reference message.
- **Impact**: UI clients consuming `List` receive empty `role` fields, making role-based rendering inconsistent with `Get`. Duplicate `LockPlatformAuthority` adds unnecessary lock/query overhead, and swallowed DB errors hinder incident diagnosis when permission/trigger failures occur.
- **Recommendation**: Set `items[i].Role` to `"admin"`, `"seller"`, or `"buyer"` in `List`, remove the duplicate `LockPlatformAuthority` call at line 318, and map only SQLSTATE `23505` (`pgconn.PgError`) to the duplicate-reference message while returning/logging unexpected errors cleanly.

### 23. [MEDIUM] Consumer Summaries is unbounded, all-or-nothing on row errors, and exposes raw customer Target

- **File**: `internal/consumer/summary.go` (lines `12-18, 46-86`)
- **Category**: `Performance / Privacy / Reliability`
- **Evidence**: `Store.Summaries` (internal/consumer/summary.go:37-87) runs an unbounded aggregation over all consumer sales in an organization (no `LIMIT`/cursor), fails the entire response if any single row fails JSON unmarshal or balance sanity checks (lines 74-78), hardcodes `m.role='owner'` (line 46) instead of `access.Can(role, access.PermissionReadConsumerSales)`, and includes raw customer `Target` (email/WhatsApp number) at line 17 despite the doc comment (lines 12-13) describing a minimized balance summary.
- **Impact**: Large retailers can trigger slow/oversized responses and a single corrupt sale takes down the whole workspace summary. Raw customer contact PII is unnecessarily broadcast on a summary endpoint.
- **Recommendation**: Add keyset pagination (`before` cursor + `LIMIT`), evaluate authorization via `access.Can(role, access.PermissionReadConsumerSales)`, mask or omit `Target` unless required by the UI, and isolate/flag malformed rows rather than failing all healthy sales.

### 24. [MEDIUM] saveAuthorization uses cancellable ctx after remote call and leaves buyer as current_user_id during ops resolution

- **File**: `internal/mandates/provider.go` (lines `179-252`)
- **Category**: `Reliability / Auditability`
- **Evidence**: In `PostgresProvider.saveAuthorization` (internal/mandates/provider.go:188-252): (1) after `p.remote.CreateAuthorizationSession` (line 179) returns a live mandate, `saveAuthorization` runs with caller `ctx` instead of `context.WithoutCancel(ctx)` with a bounded timeout; (2) line 238 discards `json.Marshal(mandate)` error; and (3) during operator recovery (`len(review) == 2`), line 197 runs `access.LockPlatformAuthority` (setting `app.current_user_id = review[0]`), but line 201 immediately overwrites `app.current_user_id` to `input.UserID` (the buyer) and never restores `review[0]` before updating `resolved_by` on `app.mandate_authorization_intents` (line 242).
- **Impact**: If the client disconnects right after the provider creates a mandate, persistence fails and strands the intent in `STARTED`. During operator recovery, any trigger/audit inspecting `app.current_user_id()` sees the buyer rather than the resolving operator.
- **Recommendation**: Use `context.WithoutCancel(ctx)` with a bounded timeout when calling `saveAuthorization` after remote creation, check the `json.Marshal` error, and restore `app.current_user_id` to `review[0]` before updating `app.mandate_authorization_intents` (mirroring internal/buyers/verification_recovery.go:112).

### 25. [MEDIUM] Mandate recovery omits nil-pool guards, audit_events logging, and non-cancellable commit context

- **File**: `internal/mandates/recovery.go` (lines `19-110`)
- **Category**: `Reliability / Auditability`
- **Evidence**: `ListAuthorizationAttempts` (internal/mandates/recovery.go:19) and `ResolveAuthorizationAttempt` (line 44) dereference `p.pool` without nil guards. On `not_created` (lines 72-78) and `link` (line 109), neither `recovery.go` nor `internal/web/mandate_recovery_handlers.go:80-85` writes an `app.audit_events` record (unlike the native bank path at line 71 of `mandate_recovery_handlers.go`). `ResolveAuthorizationAttempt` also stores `reason` untrimmed and runs the post-remote `saveAuthorization` under caller `ctx`.
- **Impact**: Manual authorization recovery actions lack immutable entries in `app.audit_events`, inconsistent with native bank recovery. Nil-pool calls panic, and client disconnects right after remote lookup drop the recovery write.
- **Recommendation**: Add `p == nil || p.pool == nil` checks, trim `reason`, use a bounded `context.WithoutCancel(ctx)` for `saveAuthorization`, and record an `app.audit_events` entry in the same DB transaction for both `not_created` and `link` resolutions.

### 26. [MEDIUM] WebhookProvider does not validate mandate ceiling, reference, or restored ID uniqueness

- **File**: `internal/mandates/webhook.go` (lines `36-46, 78-88`)
- **Category**: `Financial & Ledger Correctness / Security`
- **Evidence**: `WebhookProvider.CreateAuthorizationSession` (internal/mandates/webhook.go:36-46) and `RestoreAuthorization` (lines 78-88) validate only `ProviderID` and `Status` via `validateConnectorMandate`. They do not verify `result.AmountCeiling > 0`, `result.AmountCeiling <= input.AmountCeiling`, or `result.Reference == input.Reference` (nor that `RestoreAuthorization` returned a new `ProviderID != id`).
- **Impact**: Direct callers of `WebhookProvider` (and `RestoreAuthorization` callers) can accept mandates with zero/negative/excessive ceilings, mismatched references, or a reused old `ProviderID`.
- **Recommendation**: Validate `result.AmountCeiling > 0 && result.AmountCeiling <= input.AmountCeiling` and `result.Reference == input.Reference` (when supplied) in `CreateAuthorizationSession`, and reject `result.ProviderID == id` or `result.AmountCeiling <= 0` in `RestoreAuthorization`.

### 27. [MEDIUM] Onboarding Reconcile swallows all errors and DB reconciliation overwrites rejected state with expired

- **File**: `internal/onboarding/postgres.go` (lines `265-295`)
- **Category**: `Reliability / State Machine`
- **Evidence**: `PostgresStore.Reconcile` (internal/onboarding/postgres.go:265-295) returns `nil` on every error (`s.pool.Query`, `rows.Scan`, `rows.Err`, and `s.Get`), making failures indistinguishable from zero expired profiles. In addition, `app.reconcile_supplier_onboarding` (db/migrations/047_supplier_onboarding_readiness.sql:84-94) unconditionally sets `readiness_state = 'expired'`, even when `kyb_state` is `'rejected'`, contradicting `summarize` (internal/onboarding/store.go:431), which prioritizes `'rejected'` over `'expired'`.
- **Impact**: Transient database failures silently suppress onboarding reconciliation reporting and callers cannot alert or retry. Businesses rejected during KYB can have their displayed readiness downgraded from `rejected` to `expired` after 72 hours of pending settlement verification.
- **Recommendation**: Return `([]Profile, error)` (or log/metric errors explicitly) from `Reconcile` so worker/caller monitoring catches failures, and update `app.reconcile_supplier_onboarding` to preserve `readiness_state = 'rejected'` when `kyb_state = 'rejected' OR settlement_state = 'rejected'`.

### 28. [MEDIUM] Onboarding decision helpers allow unversioned/non-expiring approvals and omit billing rejection state

- **File**: `internal/onboarding/store.go` (lines `252-304, 379-396, 418-436`)
- **Category**: `Reliability / State Machine`
- **Evidence**: In internal/onboarding/store.go: `RecordKYBDecision` (line 252) and `RecordSettlementDecision` (line 289) delegate with `providerReference=""` and `expectedVersion=0`, bypassing both optimistic locking and provider-reference binding. `RecordKYBDecisionForReference` (lines 256-270) accepts `state == "approved"` with a zero or past `expires` timestamp; `summarize` (line 418) and `app.consumer_retailer_ready` treat `NULL`/zero `kyb_expires_at` as never expiring. `Store.Reconcile` (lines 379-396) does not expire pending settlement verifications after 72 hours (diverging from PostgreSQL). `summarize` (line 431) omits `p.BillingState == "rejected"` from the `"rejected"` state check (while line 433 checks `p.BillingState == "expired"`).
- **Impact**: Stale/unversioned decision calls can overwrite newer verification submissions; missing `expiresAt` grants indefinite KYB approval; a rejected billing setup displays as `incomplete`/`provider_review` instead of `rejected`; and in-memory tests miss 72-hour settlement expiry behavior.
- **Recommendation**: Require `providerReference != ""` and `expectedVersion > 0` for decision updates, require a future non-zero `expiresAt` when approving KYB, expire stale pending settlement checks after 72 hours in `Store.Reconcile`, and include `p.BillingState == "rejected"` in `summarize`.

### 29. [LOW] Batch import skips inviteGuard at save time and regex-checks untrimmed targets

- **File**: `internal/buyers/import_batches.go` (lines `79, 128-167, 288`)
- **Category**: `Reliability / Validation`
- **Evidence**: In internal/buyers/import_batches.go:79, `validateImport` matches `importEmail`/`importPhone` against raw `c.Target` before trimming whitespace. `SaveImport` (lines 128-167) does not invoke `s.inviteGuard` (only `CreateImportInvitation` at line 288 does).
- **Impact**: Contacts with leading/trailing spaces fail validation unexpectedly, and import batches containing disallowed pilot industries can be saved and approved before failing one row at a time during issuance.
- **Recommendation**: Trim `c.Target` before regex validation (preserving normalized comparisons) and evaluate `s.inviteGuard` during `SaveImport` (while retaining it in `CreateImportInvitation` in case policy tightens later).

### 30. [LOW] Import invitation fingerprint hashes raw untrimmed/case-sensitive input

- **File**: `internal/buyers/import_replay.go` (lines `14-41`)
- **Category**: `Reliability / Idempotency`
- **Evidence**: `invitationFingerprint` (internal/buyers/import_replay.go:14-18) marshals raw untrimmed, un-normalized `CreateInvitationInput` and ignores the `json.Marshal` error. `replayImport` (line 40) checks `i.ExpiresAt.After(time.Now())` rather than UTC/injectable clock. In-memory `Store.CreateInvitation` (internal/buyers/store.go:315) compares raw `prior.input != input`.
- **Impact**: Retrying the same imported roster row with benign whitespace or email-casing differences fails as a conflicting payload instead of replaying cleanly.
- **Recommendation**: Normalize `SourceReference`, `TargetType`, `normalizeTarget(Target)`, and trim all text fields before computing `invitationFingerprint` (and return any marshal error), using an explicit UTC/injectable clock.

### 31. [LOW] Buyers PostgresStore lacks context propagation, pairs subject_id without subject_type, and swallows CountBusinesses errors

- **File**: `internal/buyers/postgres.go` (lines `67-76, 336, 421, 545`)
- **Category**: `Reliability / Query Precision`
- **Evidence**: `ReadBusinessPortal` (internal/buyers/postgres.go:421) queries `app.verification_cases WHERE subject_id IN ($1::uuid, $2::uuid, $3::uuid)` without pairing each `subject_id` with its `subject_type`. `CountBusinesses` (lines 67-76) swallows DB errors returning `0`. `CountBusinesses`, `CreateInvitation`, `Preview`, `InvitationTarget`, `AddBankAccountReference`, `lookup`, `ListCustomers`, and `ReadCustomers` hardcode `context.Background()` instead of accepting caller `ctx`. Same-user concurrent `Accept` calls hit `RowsAffected() != 1` (line 336) and return `"invitation was accepted by another session"`.
- **Impact**: Hardcoded background contexts prevent cancellation/deadline propagation; swallowed `CountBusinesses` errors mask DB failures as zero businesses; concurrent same-user double-clicks report a misleading conflict error; and unpaired `subject_id` matching relies entirely on UUID uniqueness and RLS.
- **Recommendation**: Pair `(subject_type, subject_id)` in `ReadBusinessPortal`, expose context-accepting variants on `buyers.Service`, return errors from `CountBusinesses`, and re-read the accepted portal when `UPDATE` affects 0 rows for the same `userID`.

### 32. [LOW] In-memory buyers Store uses weak randomID fallback and diverges from PostgresStore semantics

- **File**: `internal/buyers/store.go` (lines `225-242, 353-364, 507, 576-577, 625-631`)
- **Category**: `Security & Auth / Test Fidelity`
- **Evidence**: In internal/buyers/store.go: `randomID()` (lines 625-631) falls back to `hex.EncodeToString([]byte(time.Now().String()))[:32]` if `crypto/rand` fails; `ListCustomers` (lines 225-242) matches `business.OwnerUserID == invitation.AcceptedByUserID` in random map order instead of recording the accepted business ID; `bankAccounts` (lines 507, 576-577) is keyed by `userID` rather than owner business/person; `InvitationTarget` (lines 353-364) omits the `lookupAttempts` check enforced in `Preview`; and `Accept` sets `person.Status = "invited"` (instead of `"pending_verification"` in postgres.go).
- **Impact**: Weak timestamp fallback on CSPRNG error is unsafe practice; development/test behavior diverges from PostgreSQL on multi-business accounts, customer lists, bank-account scoping, and lookup throttling.
- **Recommendation**: Panic or return an error if `crypto/rand.Read` fails, record `acceptedBusinessID` on `invitationRecord`, filter `bankAccounts` by `person.ID`/`business.ID`, enforce `lookupAttempts` in `InvitationTarget`, and align initial `person.Status` to `"pending_verification"`.

### 33. [LOW] VerificationCurrent lacks deterministic tie-breaking and in-memory refresh omits provider check

- **File**: `internal/buyers/verification.go` (lines `199, 237-254`)
- **Category**: `Reliability / Test Fidelity`
- **Evidence**: `VerificationCurrent` (internal/buyers/verification.go:237-254) selects the latest case using only `item.StartedAt.After(latest.StartedAt)` without an `ID` tie-breaker. In-memory `Store.RefreshBusinessVerification` (line 199) calls `s.identity.GetVerification(ctx, state)` without checking that `s.identity.Name()` matches the provider that issued `state`.
- **Impact**: When two verification cases share the same `StartedAt` timestamp (especially over Go map iteration in the in-memory store), `VerificationCurrent` is non-deterministic. Swapping providers in tests can look up a reference against the wrong provider.
- **Recommendation**: Break `StartedAt` ties with `item.ID > latest.ID` (or `CompletedAt` then `ID`), and track `(provider, reference)` in the in-memory store's `verificationIntents`.

### 34. [LOW] Consumer model retains DeliveryDue on cancelled sales and unadjusted Schedule progress after reductions

- **File**: `internal/consumer/model.go` (lines `150-212`)
- **Category**: `Financial & Ledger Correctness / UX`
- **Evidence**: `Prepare` (internal/consumer/model.go:150) ignores the `json.Marshal(t)` error. `Calculate` (lines 154-195) does not clear `s.DeliveryDue` when `s.State == "cancelled"`. `calculateBalances` (lines 198-212) copies `s.Terms.Schedule` and allocates `net` across unreduced scheduled amounts even after `reduce_price` or `cancel`.
- **Impact**: Cancelled sales continue displaying a `delivery_due_at` deadline, and installment progress bars can show remaining unpaid schedule items exceeding `outstanding_kobo` after price reductions or cancellations.
- **Recommendation**: Return the `json.Marshal` error in `Prepare`, keep `s.DeliveryDue = nil` when `s.State == "cancelled"`, and reflect cancelled/reduced states clearly in schedule progress (e.g., capping/clearing unpaid installments or exposing an adjusted schedule view).

### 35. [LOW] Mandate read helpers drop validity/reference fields and MockProvider IDs can collide

- **File**: `internal/mandates/provider.go` (lines `372-385, 459-469`)
- **Category**: `Reliability / Data Completeness`
- **Evidence**: `PostgresProvider.ResolveTradeLineMandate` (internal/mandates/provider.go:372-385) does not load `StartsAt`, `EndsAt`, `Variable`, `ActivatedAt`, or `CancellationRequested`. `PostgresProvider.ReadForBuyer` (internal/mandates/reads.go:44-47) omits copying `stored.Reference`. `MockProvider.CreateAuthorizationSession` (internal/mandates/provider.go:459-469) builds IDs with `now.UnixNano()`, colliding under concurrent calls or fixed test clocks.
- **Impact**: Callers of `ResolveTradeLineMandate` receive zeroed validity dates and `Variable=false`, requiring separate queries to enforce expiry or cancellation-pending flags; `ReadForBuyer` hides client references; concurrent tests using `MockProvider` can silently overwrite each other's mandates.
- **Recommendation**: Return validity window and `metadata` flags from `app.trade_line_mandate` / `ResolveTradeLineMandate`, copy `m.Reference = stored.Reference` in `ReadForBuyer` (internal/mandates/reads.go:45), and use an atomic counter or `uuid.NewString()` in `MockProvider.CreateAuthorizationSession`.

### 36. [LOW] Mandate Router performs N sequential lookups and PausedProvider skips ID/active checks on recovery

- **File**: `internal/mandates/routing.go` (lines `45-67, 105-126`)
- **Category**: `Reliability / Performance`
- **Evidence**: `Router.selectAccount` (internal/mandates/routing.go:45-67) loops over `r.accounts` in random map order issuing one `app.payment_mandate_by_provider` query per account. `Router.ResolveAuthorizationAttempt` (lines 105-126) omits nil-pool and UUID checks. `PausedProvider.RecoverAuthorization` (internal/mandates/paused.go:22-35) does not check `m.ProviderID != id` or `m.Status == Active`.
- **Impact**: Lookup latency scales linearly with the number of retained mandate accounts; malformed UUIDs hit PostgreSQL directly; and `PausedProvider.RecoverAuthorization` relies wholly on its caller to reject mismatched IDs or non-active mandates.
- **Recommendation**: Resolve mandate ownership in a single SQL query across configured provider names (or require `WithProvider` for hot paths), validate `r != nil && r.pool != nil` and `uuid.Parse(id)` in `ResolveAuthorizationAttempt`, and verify `m.ProviderID == id && m.Status == Active` inside `PausedProvider.RecoverAuthorization`.

### 37. [LOW] Onboarding inputs lack maximum string length and credit-limit upper bounds

- **File**: `internal/onboarding/store.go` (lines `209-342`)
- **Category**: `Validation / Abuse Prevention`
- **Evidence**: In internal/onboarding/store.go: `UpdateRepresentative` (lines 209-221) imposes no max length on `Name` or `Title`; `UpdateSettlement` (lines 272-287) imposes no max length on `Provider`, `ProviderReference`, `BankName`, or `AccountName`; `UpdateBilling` (lines 307-328) imposes no max length on `authorized_debit` `ProviderReference`; and `UpdateCreditPolicy` (lines 331-342) has no upper bound on `CreditLimitKobo`.
- **Impact**: Arbitrarily large strings can bloat `supplier_onboarding_profiles` and every subsequent immutable JSONB snapshot in `supplier_onboarding_revisions`, and extreme `CreditLimitKobo` values (e.g., `math.MaxInt64`) risk downstream arithmetic surprises.
- **Recommendation**: Enforce bounded lengths (e.g., 200 chars for names/titles/references, matching `import_batches.go` and `consumer/model.go`) and enforce a sensible positive upper bound on `CreditLimitKobo` (aligned with configured pilot/platform ceilings).

## World-Class Recommendations

- Introduce a single shared DB-transaction authority helper (`access.LockOrganizationAuthority` / `access.LockPlatformAuthority`) and require every mutating store method in `buyers`, `consumer`, `mandates`, and `onboarding` to accept `context.Context` and lock `(memberships, users, organizations)` inside the same transaction—eliminating middleware-to-commit TOCTOU gaps and closing RLS gaps where policies check only `current_organization_id()`.
- Strengthen `buyers` cryptography with fail-closed key validation, HKDF-SHA256 domain-separated subkeys (token HMAC, target HMAC, AES-GCM encryption), key-version prefixes for zero-downtime key rotation, and mandatory AAD binding every ciphertext to `(table, column, organization_id, row_id)`.
- Implement a reusable two-phase remote-effect helper (`beginIntent -> remoteCall -> finishIntentWithWithoutCancel`) shared by `buyers/verification.go`, `mandates/provider.go` (`CreateAuthorizationSession` and `RestoreAuthorization`), and recovery endpoints—always committing post-remote outcomes under a bounded `context.WithoutCancel(ctx)`, checking `RowsAffected() == 1`, and emitting transactional `app.audit_events` rows inside the resolution transaction.
- Harden mandate state transitions via an explicit, monotonic PostgreSQL transition function (guarding terminal precedence `cancelled`/`expired` > `failed` > `paused`, deduplicating `provider_event_id` BEFORE mutating `payment_mandates` or inserting outbox events, and enforcing `ends_at > now()` and ceiling monotonicity in one place).
- Move `consumer` sales balance invariants and state transitions into a single checked transition contract (`Outstanding` caps, explicit `refund_pending` state or blocking `completed` while `RefundDue > 0`, auto-linking/enforcing open claims on matching references, blocking self-dealing, and paginating both `Summaries` and `EnqueueReminders` with per-row error isolation).
- Tighten PostgreSQL RLS policies on `app.buyer_invitations`, `app.supplier_customers`, and `app.payment_mandates` (and atomically increment `lookup_attempts` inside `app.buyer_invitation_by_token_hash`) so database-layer enforcement stands independently of Go callers, and replace `infra/postgres/roles.sql` blanket `kredit_worker` grants with least-privilege table grants aligned to worker operations.
- Enforce HTTPS-only external connector URLs (with explicit test-only loopback opt-in), CRLF header rejection, and dialer-level SSRF denial (blocking RFC1918/link-local/metadata ranges) in a shared `internal/platform/httpclient` constructor used by `mandates/webhook.go` and sibling connectors.
- Replace `Store`/`PostgresStore` drift with shared contract test suites run against both implementations (covering `InvitationPipeline`, `ListCustomers`, `bankAccounts` scoping, `lookup_attempts`, `settlement` 72-hour expiry, and `VerificationCurrent` tie-breaking) so unit tests reliably predict production PostgreSQL behavior.

## Files Assigned

- `internal/buyers/audit_postgres_test.go`
- `internal/buyers/canonical_identity_test.go`
- `internal/buyers/import_batches.go`
- `internal/buyers/import_batches_test.go`
- `internal/buyers/import_replay.go`
- `internal/buyers/import_replay_test.go`
- `internal/buyers/invitation_pipeline.go`
- `internal/buyers/postgres.go`
- `internal/buyers/postgres_test.go`
- `internal/buyers/safe_result_test.go`
- `internal/buyers/store.go`
- `internal/buyers/store_test.go`
- `internal/buyers/verification.go`
- `internal/buyers/verification_recovery.go`
- `internal/buyers/workspaces.go`
- `internal/consumer/actions.go`
- `internal/consumer/model.go`
- `internal/consumer/model_test.go`
- `internal/consumer/notice_actions_test.go`
- `internal/consumer/notices.go`
- `internal/consumer/postgres_test.go`
- `internal/consumer/store.go`
- `internal/consumer/summary.go`
- `internal/mandates/audit_complete_json_test.go`
- `internal/mandates/connector_contract_test.go`
- `internal/mandates/paused.go`
- `internal/mandates/paused_test.go`
- `internal/mandates/provider.go`
- `internal/mandates/provider_test.go`
- `internal/mandates/reads.go`
- `internal/mandates/recovery.go`
- `internal/mandates/routing.go`
- `internal/mandates/routing_test.go`
- `internal/mandates/sweep_postgres_test.go`
- `internal/mandates/unavailable.go`
- `internal/mandates/webhook.go`
- `internal/onboarding/postgres.go`
- `internal/onboarding/postgres_test.go`
- `internal/onboarding/store.go`
- `internal/onboarding/store_test.go`
- `internal/onboarding/trader_test.go`
