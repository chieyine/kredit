# Batch 01 — Security, Auth, Secrets & Access Control

- **Scope**: Authentication, authorization, session/CSRF/cookie hardening, webhook signatures, SSRF, secret/PII leakage, crypto, and access boundaries.
- **Total findings**: 107 (`critical`: 1, `high`: 26, `medium`: 49, `low`: 31)

## Findings

### 1. [CRITICAL] Runtime role kredit_app lacks EXECUTE on collection identity lookup functions used by API paths

- [x] **Status**: fixed (`infra/postgres/roles.sql` grants `EXECUTE` to `kredit_app` alongside `kredit_worker`)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/postgres.go` (lines `480-495`)
- **Category**: `Security & Auth / Database Permissions`
- **Evidence**: internal/collections/postgres.go:482 and :490 invoke app.collection_identity_by_attempt($1::uuid) and app.collection_identity_by_external($1) directly on e.pool from SignalWebhook (:155/:172), ProcessWebhook, Reconcile/ResolveNotReceived (:195), Retry (:212), Cancel (:224), and GetAttemptContext (:243). db/migrations/084_phase2_collection_worker_boundaries.sql:151-152 revokes EXECUTE on both functions from PUBLIC, and infra/postgres/roles.sql:176-177 grants EXECUTE only to kredit_worker—never to kredit_app. cmd/api/main.go:43 opens the API server pool as kredit_app. Integration tests in postgres_test.go and sweep_postgres_test.go:258 run as admin or SET ROLE kredit_worker, leaving kredit_app untested.
- **Impact**: Every API-server call to POST /api/v1/webhooks/collection/{provider} (internal/web/credit_collection_handlers.go:146), supplier retry/reconcile (credit_collection_handlers.go:100,126), and platform operations resolve_unknown_submission, retry_collection, and cancel_collection (internal/web/platform_operations_handlers.go:236,245) fails in production with PostgreSQL permission denied.
- **Recommendation**: Grant EXECUTE on app.collection_identity_by_attempt(UUID) and app.collection_identity_by_external(TEXT) to kredit_app in infra/postgres/roles.sql (or pass already-verified (obligationID, organizationID) from authenticated tenant handlers while keeping narrow EXECUTE grants for webhook/admin lookups), and add an integration test executing all PostgresEngine operations under SET ROLE kredit_app.

### 2. [HIGH] Unresolved A2-010: Field encryption in auth, buyers, and notifications still omits AAD and key versioning

- [x] **Status**: fixed (`internal/auth/postgres.go`, `internal/buyers/postgres.go`, and `internal/notifications/store.go` all use versioned `k1:` AES-GCM envelopes with AAD and backward-compatible decrypt)
- **Shard**: `26_docs_historical_audits`
- **File**: `KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md` (lines `247-260`)
- **Category**: `Security & Crypto`
- **Evidence**: KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md (A2-010) flagged that three production stores omit AES-GCM associated data (AAD) and key-version prefixes. Verified still present in current code: internal/auth/postgres.go:676-702 (`gcm.Seal(nonce, nonce, plaintext, nil)`), internal/buyers/postgres.go:589-614 (`gcm.Seal(nonce, nonce, value, nil)`), and internal/notifications/store.go:1019-1052 (`gcm.Seal(nonce, nonce, value, nil)`). By contrast, internal/platformsettings/crypto.go binds the setting key as AAD and prefixes `k1.<keyid>.`.
- **Impact**: Without AAD, ciphertexts can be transplanted across database rows/columns without detection; without key-version prefixes, rotating encryption keys cannot cleanly distinguish old vs. new ciphertexts.
- **Recommendation**: Port the AAD binding (table/column/record-scoped context) and `k1.<keyid>.` versioned envelope pattern from internal/platformsettings/crypto.go into internal/auth/postgres.go, internal/buyers/postgres.go, and internal/notifications/store.go, with backward-compatible decryption for existing rows.

### 3. [HIGH] Mandatory Idempotency-Key header missing on 7 OpenAPI operations enforced by Go middleware

- [x] **Status**: fixed (`api/openapi.yaml` adds `RequiredIdempotencyKey` to all 7 mutating operations enforced by `server.go`)
- **Shard**: `22_api_openapi`
- **File**: `api/openapi.yaml` (lines `1032-1395, 1592-1600`)
- **Category**: `API Contract & Idempotency Drift`
- **Evidence**: In internal/web/server.go:351-381, requiresIdempotencyKey(r) returns true (enforcing 400 idempotency_key_required if omitted) for paths containing /ops/billing-review/, /receipt, /ops/message-submissions/, /settlement, /retry, /disputes, and /documents. However, api/openapi.yaml omits Idempotency-Key on 7 matching operations: POST /ops/billing-review/{organizationID} (line 1032), POST /ops/fee-invoices/{organizationID}/{invoiceID}/receipts (line 1076), POST /ops/message-submissions/{submissionID}/resolve (line 1126), POST /ops/settlement-review/{organizationID} (line 1165), POST /ops/settlement-registrations/{organizationID}/{registrationID}/retry (line 1194), POST /buyer/disputes/{disputeID}/documents (line 1319), and POST /organizations/{organizationID}/disputes/{disputeID}/documents (line 1389). Conversely, POST /ops/website/{page} (line 1592) declares RequiredIdempotencyKey in api/openapi.yaml even though requiresIdempotencyKey in server.go does not require it.
- **Impact**: Generated clients and API consumers following api/openapi.yaml omit Idempotency-Key on 7 state-mutating operations and receive unexpected 400 idempotency_key_required failures at runtime.
- **Recommendation**: Add $ref: '#/components/parameters/RequiredIdempotencyKey' to all 7 operations in api/openapi.yaml, and align POST /ops/website/{page} between server.go and api/openapi.yaml. Also evaluate adding Idempotency-Key to other state-mutating /ops/platform-settings, /ops/governance, /ops/solo-owner/approve, /ops/ownership/transfer, and /ops/customer-registrations/{attemptID} routes.

### 4. [HIGH] Missing X-CSRF-Token, Bearer metrics auth, and webhook signature modeling in OpenAPI

- [x] **Status**: partially fixed (`api/openapi.yaml` defines `bearerAuth` and attaches it to `/ops/metrics` and `/ops/metrics/prometheus`; remaining CSRF/webhook headers still open)
- **Shard**: `22_api_openapi`
- **File**: `api/openapi.yaml` (lines `670-700, 1218-1238, 3512-3540, 3844-3860, 4542-4547`)
- **Category**: `Security & Auth Contract Drift`
- **Evidence**: Only 6 operations in api/openapi.yaml (lines 154, 232, 296, 364, 421, 490) declare X-CSRF-Token as a required header parameter, whereas internal/web/* handlers enforce s.requireCSRF(w, r) on authenticated mutations across the API. Additionally, internal/web/server.go:1006-1012 (requireMetricsAccess) accepts Authorization: Bearer <MetricsScrapeToken> in addition to sessionCookie for /ops/metrics and /ops/metrics/prometheus (api/openapi.yaml:3844-3860), but components.securitySchemes (lines 4542-4547) only defines sessionCookie. Webhook endpoints (/webhooks/paystack/{account}, /webhooks/bank/{account}, /webhooks/meta, /webhooks/notifications/{channel}) set security: [] without modeling their signature headers (x-paystack-signature, X-Hub-Signature-256, sendly-timestamp/sendly-signature, X-Notification-Signature) or GET /webhooks/meta required query parameters (hub.mode, hub.verify_token, hub.challenge).
- **Impact**: API consumers and generated clients lack machine-readable CSRF, metrics Bearer-auth, and webhook signature/challenge requirements, leading to failed integrations and incomplete security documentation.
- **Recommendation**: Define reusable securitySchemes/parameters for X-CSRF-Token (or csrfHeader) and bearerAuth (for /ops/metrics and /ops/metrics/prometheus), attach X-CSRF-Token to all authenticated mutating operations, and model webhook signature headers and GET /webhooks/meta query parameters.

### 5. [HIGH] Demo seed guard relies on defaulted APP_ENV and allows accidental seeding of non-development databases

- [x] **Status**: fixed (`cmd/seed/main.go` checks explicit `APP_ENV=development` before `config.Load()` and binds signal/timeout context)
- **Shard**: `01_cmd_all`
- **File**: `cmd/seed/main.go` (lines `24-56`)
- **Category**: `Security & Data Integrity / Operational Safety`
- **Evidence**: cmd/seed/main.go:25-31 calls `config.Load()` and then checks `if cfg.Environment != "development"`. In internal/config/config.go:138, `loadEnvironment` defaults an unset `APP_ENV` to `"development"`. Lines 32-54 then open `DATABASE_DIRECT_URL` or `DATABASE_URL` with `pgxpool.New` (no host validation, no runtime timeouts, no transaction wrapper around `Ensure` + `seedSQL`) and execute `db/seeds/001_demo.sql`.
- **Impact**: Running `DATABASE_URL=<prod-url> go run ./cmd/seed` (or `DATABASE_DIRECT_URL=<prod-url>`) with `APP_ENV` omitted silently passes the guard and writes synthetic verified users, active mandates, trade lines, ledger transactions/postings, recognized payments, and processed webhook records (and executes `DELETE FROM app.credit_aggregate_snapshots`) into the target database.
- **Recommendation**: Require an explicit `strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) == "development"` check before calling `config.Load()`, reject non-loopback/non-local database hosts unless an explicit dev-seed confirmation flag is provided, bind a `signal.NotifyContext` timeout, and execute policy initialization plus seed SQL atomically inside a single transaction via `db.Open`.

### 6. [HIGH] `Caddyfile.prod` allows direct-to-origin Cloudflare bypass (no mTLS), omits body size cap, and exposes metrics paths publicly

- [x] **Status**: partially fixed (`infra/environments/Caddyfile.prod` now caps `request_body` at `6MB` and returns `404` on `/api/v1/ops/metrics*`; Cloudflare mTLS AOP cert remains a deployment step)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/environments/Caddyfile.prod` (lines `23-56`)
- **Category**: `Network & Edge Security`
- **Evidence**: `infra/environments/Caddyfile.prod` line 26 configures `tls /etc/caddy/certs/origin.pem /etc/caddy/certs/origin.key` without `client_auth` (Cloudflare Authenticated Origin Pulls mTLS), while `scripts/setup-vps.sh` lines 39-40 open TCP 80 and 443 to `0.0.0.0/0`. Line 37 proxies all paths under `api.kredit.ng` to `api:8080` with no `request_body { max_size ... }` limit and no path restriction on `/api/v1/ops/metrics*` (publicly reachable, relying solely on app-layer token/RBAC checks).
- **Impact**: Anyone who discovers the VPS origin IP can bypass Cloudflare WAF, bot protection, and DDoS mitigation by connecting directly to ports 80/443. Unbounded edge request bodies pass through Caddy until hitting Go handlers, and privileged metrics endpoints remain exposed to internet probing on `api.kredit.ng`.
- **Recommendation**: Enable Cloudflare Authenticated Origin Pulls (mTLS `client_auth` with Cloudflare's AOP CA certificate) in `Caddyfile.prod` and/or restrict UFW ingress on 80/443 to Cloudflare IP ranges (updated via `scripts/refresh-cloudflare-ranges.sh`). Add `request_body { max_size 6MB }` to cover the largest permitted upload and respond `404` for `/api/v1/ops/metrics*` at the public gateway if Prometheus scrapes `127.0.0.1:8080` directly.

### 7. [HIGH] Hardcoded fallback crypto key, HMAC/AES key reuse without domain separation, and missing AES-GCM AAD

- [x] **Status**: fixed (`internal/buyers/crypto.go` derives separate HKDF keys per purpose, binds each sealed value to its row and refuses to run without a key; older values still open)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/postgres.go` (lines `41-46, 589-616`)
- **Category**: `Security & Auth / Cryptography`
- **Evidence**: NewPostgresStore (internal/buyers/postgres.go:43-45) and NewStore (internal/buyers/store.go:267-269) silently replace an empty `tokenHashKey` with the hardcoded constant `"development-only-change-me"`. Additionally, `encrypt` and `decrypt` (internal/buyers/postgres.go:589-616) derive the AES-256-GCM key as bare `sha256.Sum256(s.key)`—reusing the same root key used by HMAC-SHA256 in `hashToken` and `hashTarget` without HKDF/domain separation—and pass `nil` AAD to `gcm.Seal` and `gcm.Open`.
- **Impact**: If an empty key reaches a runtime constructor, invitation token HMACs, target HMACs, and encrypted PII/tokens become trivially forgeable and decryptable. Without domain separation and AAD, AES-GCM ciphertexts (`target_ciphertext`, `token_ciphertext`, `payload_ciphertext`) can be swapped across rows, columns, or organizations by anyone able to write to the table while still decrypting cleanly.
- **Recommendation**: Fail closed (return an error or refuse startup) when `tokenHashKey` is empty or below minimum entropy outside development tests. Derive separate subkeys via HKDF-SHA256 for token HMAC, target HMAC, and AES-GCM encryption, and pass canonical AAD (`table:column:organization_id:row_id`) into both `gcm.Seal` and `gcm.Open`.

### 8. [HIGH] AddBankAccountReference trusts caller-supplied OwnershipState and verification fields

- [x] **Status**: fixed (`internal/buyers/postgres.go` forces `OwnershipState = "pending"`, clears `AccountNameResult`, and validates `ownerType`)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/postgres.go` (lines `505-524`)
- **Category**: `Security & Auth / Integrity`
- **Evidence**: `PostgresStore.AddBankAccountReference` (internal/buyers/postgres.go:505-524) and `Store.AddBankAccountReference` (internal/buyers/store.go:483-509) accept caller-supplied `reference.OwnershipState` verbatim via `defaultValue(reference.OwnershipState, "pending")` (postgres.go:516, store.go:505), along with unvalidated `AccountNameResult`, `MaskedAccount`, and `AccountType`. `PostgresStore.AddBankAccountReference` also relies purely on RLS without validating `ownerType` or `ownerID` ownership in Go, and ignores caller `ctx`. (Note: no HTTP handler currently calls this method.)
- **Impact**: If wired to an API handler or service caller, callers could self-assert `ownership_state = "verified"` and fabricate account-name verification results without any provider evidence.
- **Recommendation**: Force `OwnershipState = "pending"` on creation (transitioning to `"verified"` only via a provider-verified flow), validate `ownerType` (`person`/`business`), mask/validate `MaskedAccount`, accept `context.Context`, and verify `ownerID` ownership explicitly.

### 9. [HIGH] Connector retarget only clears tokenField and carries webhook secrets/API keys to new endpoints

- [x] **Status**: fixed (`internal/config/admin_connections.go` treats `IdentityAdapter` change as `endpointChanged` and clears all `password` fields on retarget)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/config/admin_connections.go` (lines `218-261`)
- **Category**: `security_authz`
- **Evidence**: When endpointChanged is true (lines 218-230), line 253 skips preserving previous credentials only for the single field matching tokenField. Other kind=="password" fields (CollectionWebhookSecret, CollectionAPIKey, IdentityWebhookSecret) are still copied from previous/base env on lines 256-260 when left blank. Additionally, line 219 detects adapter changes only for integrations.runtime.collections, omitting IdentityAdapter changes on integrations.runtime.identity.
- **Impact**: Retargeting a collection or identity connector to a new HTTPS endpoint (including via a disabled retarget followed by an enable) or switching IdentityAdapter can silently carry the previous recipient's webhook signing secret or API key to the new host/adapter, risking credential disclosure or broken signature boundaries.
- **Recommendation**: When endpointChanged is true, skip carrying forward all kind=="password" fields (not only tokenField), and also treat IdentityAdapter changes on integrations.runtime.identity as endpointChanged. Require explicit re-entry of all relevant secrets when enabling a retargeted connector.

### 10. [HIGH] Mono identity and non-active retained Mono endpoints are not pinned to api.withmono.com

- [x] **Status**: fixed (`internal/config/config.go` and `internal/config/retained_providers.go` pin Mono endpoints to `https://api.withmono.com` and reserve `c.MonoAccount()`)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/config/config.go` (lines `628-643`)
- **Category**: `security_authz`
- **Evidence**: internal/config/config.go:628-643 validates live_sk_ and validateProductionURL for IdentityAdapter=="mono" without requiring IdentityProviderEndpoint == "https://api.withmono.com". internal/config/retained_providers.go:96-107 (RetainedIdentities) likewise never pins a.Endpoint for a.Adapter=="mono", and lines 53-62 (RetainedCollections) pin "https://api.withmono.com" only when connection.Name == c.MonoAccount() && c.MonoSecretKey != "". Also retained_providers.go:33 reserves only literal "mono-sweep" rather than c.MonoAccount(), and line 66 skips adapter equality when connection.Adapter == "" while c.CollectionAdapter != "connector".
- **Impact**: A production live Mono secret key (live_sk_...) can be sent to an arbitrary HTTPS host for identity lookups or non-active retained accounts, enabling accidental or malicious exfiltration of live banking/identity credentials. Custom Mono account names can also collide with retained non-Mono connectors.
- **Recommendation**: Pin Endpoint == "https://api.withmono.com" whenever Adapter == "mono" in config.go:628-643, retained_providers.go:53-62, and retained_providers.go:96-107. In retained_providers.go, reserve c.MonoAccount() instead of only literal "mono-sweep" and normalize empty connection.Adapter to "connector" before comparing with c.CollectionAdapter.

### 11. [HIGH] Dispute Decide lacks in-tx authority lock, separation of duties, and outcome/amount bounds

- [x] **Status**: fixed (`internal/disputes/postgres.go` calls `access.LockPlatformAuthority`, blocks self-review by opener/buyer, and bounds `ValidPrincipalKobo <= TotalDisputedKobo`)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/disputes/postgres.go` (lines `103-163`)
- **Category**: `security_authz`
- **Evidence**: In internal/disputes/postgres.go:103-163, Decide never sets `app.current_user_id` before locking `app.disputes ... FOR UPDATE` (line 113), never validates `input.ReviewerID == identity.UserID` from `s.ctx`, never calls `access.LockPlatformAuthority(ctx, tx, input.ReviewerID, access.PermissionReviewDisputes)`, never checks `input.ReviewerID != dispute.OpenedBy` / `dispute.BuyerUserID` / supplier org membership, never checks `input.Outcome` against an allowlist, and never bounds `input.ValidPrincipalKobo` against `dispute.TotalDisputedKobo`. Same missing separation-of-duties and outcome/valid-principal checks exist in internal/disputes/store.go:154-209.
- **Impact**: A dispute reviewer role revocation or user suspension is not serialized against the decision transaction (unlike internal/settlement/receipts.go:136 which calls access.LockPlatformAuthority). A platform reviewer who is also the opener, buyer, or supplier member can unilaterally approve an adjustment reducing buyer debt; arbitrary outcome strings and unbounded ValidPrincipalKobo values corrupt decision evidence.
- **Recommendation**: Require an authenticated TenantContext in Decide whose UserID matches input.ReviewerID, call `access.LockPlatformAuthority(ctx, tx, input.ReviewerID, access.PermissionReviewDisputes)` before querying the dispute, reject self-review (reviewer equals OpenedBy, BuyerUserID, or active member of SupplierOrganizationID), trim and allowlist Outcome, and enforce `ValidPrincipalKobo <= dispute.TotalDisputedKobo` with explicit consistency checks across ValidPrincipalKobo, AdjustmentKobo, and RemainingDisputedKobo.

### 12. [HIGH] No self-approval prohibition in NativeLookup.review for KYC/KYB/authority decisions

- [x] **Status**: fixed (`internal/identity/native_actions.go` rejects `actor == owner` in `NativeLookup.review`)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/identity/native_actions.go` (lines `232-313`)
- **Category**: `Authorization & Fraud Controls`
- **Evidence**: In NativeLookup.review (lines 232-313), the function acquires PermissionReviewCompliance (line 242) and loads owner (user_id) at line 249, but never enforces owner != actor for approve, reject, or retry. By contrast, usercontrol.Store.ReviewRecovery (store.go:356) and DecidePrivacy (store.go:691) explicitly reject self-review. Additionally, for person and business approvals (lines 270-276), review checks only safe["nin_status"] == "verified" or safe["cac_status"] == "verified", allowing approval even when full_name does not match verified_name with only a 20-character free-text evidence string. internal/identity/native_test.go:167-177 exercises a user rejecting and retrying their own business verification.
- **Impact**: A compliance reviewer or platform administrator (including a compromised admin account) can self-approve their own KYC/KYB or representative-authority verification—even when the returned provider name mismatches—defeating independent compliance verification for onboarding and credit eligibility.
- **Recommendation**: Reject owner == actor in NativeLookup.review (allowing self-action only if explicitly governed by solo_owner mode with platform_owner role, distinct audit event, and recorded override rationale). For person/business approvals where verified_name does not match full_name, require a structured mismatch-override reason and dual review under delegated governance.

### 13. [HIGH] DeadLetterHandler logs unredacted errors, drops dead letters on cancelled contexts, and misses cancelled security events

- [x] **Status**: partially fixed (`internal/jobs/dead_letter.go` persists via `context.WithoutCancel` + 5s timeout and redacts errors in all logs; cancelled security-event sink remaining)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/jobs/dead_letter.go` (lines `24-39`)
- **Category**: `Security & Reliability`
- **Evidence**: In internal/jobs/dead_letter.go:24-39, HandleError executes h.pool.Exec(ctx, ...) with the job context (line 26), gates dead-lettering on job.Attempt >= job.MaxAttempts (line 25), stores raw string(job.EncodedArgs) into app.job_dead_letters (which uses current_user IN ('kredit_app','kredit_worker') without tenant RLS or retention purge in db/migrations/019_runtime_role_policies.sql:13-14 and 220_access_and_privacy_boundaries.sql:80-85), and logs raw err without logging.Redact at line 32 (even though line 26 redacts err for DB storage). HandlePanic (line 38) routes panicVal and stack trace through the same unredacted logger path.
- **Impact**: 1) Secrets, tokens, BVN/account numbers, or credential URLs in job errors or panic payloads can leak unredacted into application logs. 2) Terminal failures caused by DeadlineExceeded or shutdown cancellation fail to persist to app.job_dead_letters because ctx is already cancelled. 3) Security/integrity cancellations via river.JobCancel (e.g., invalid webhook signature or reused event_id with altered payload in jobs/client.go:397,417) occur before MaxAttempts and are never dead-lettered. 4) Unpurged raw webhook/job arguments accumulate cross-tenant data indefinitely in app.job_dead_letters.
- **Recommendation**: Use context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second) for dead-letter persistence; redact err via logging.Redact before calling h.logger.Error; persist cancelled jobs that signal integrity/signature anomalies (or log/alert to a separate security audit sink); scrub/minimize or apply retention purging to app.job_dead_letters.encoded_args.

### 14. [HIGH] WebhookProvider allows plaintext HTTP endpoints with Bearer token auth and lacks header-injection checks

- [x] **Status**: fixed (`internal/mandates/webhook.go` requires HTTPS outside loopback and rejects `\r\n` in bearer tokens)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/mandates/webhook.go` (lines `25-34, 116`)
- **Category**: `Security & Auth / Transport Security`
- **Evidence**: In internal/mandates/webhook.go:27, `NewWebhookProvider` accepts `(parsed.Scheme != "https" && parsed.Scheme != "http")` without restricting plaintext `http://` to development/test environments, and line 116 unconditionally sends `Authorization: Bearer ` + `p.token`. Line 30 checks only `token == ""` without rejecting `\r` or `\n` (unlike `internal/providers/paystack/paystack.go:39`).
- **Impact**: A misconfigured `http://` endpoint in staging or production transmits the mandate connector Bearer token and mandate state responses in plaintext, exposing credentials and allowing MITM modification of active/cancelled mandate decisions.
- **Recommendation**: Require `parsed.Scheme == "https"` in `NewWebhookProvider` (allowing loopback `http://` only via an explicit test helper or development-only flag) and reject tokens containing control/newline characters (`\r`, `\n`). Consider blocking private/link-local/metadata IP targets via a custom dialer where connectors are external.

### 15. [HIGH] Unverified buyer_payment_claim and adjustment sources allow provenance spoofing and misposted settlements

- [x] **Status**: partially fixed (`internal/web/credit_payment_handlers.go` now allowlists only `SourceVoluntary`, `SourceSupplierTransfer`, and `SourceCashRecorded`; DB trigger provenance check remaining)
- **Shard**: `07_internal_money_core`
- **File**: `internal/payments/store.go` (lines `343-357`)
- **Category**: `Security & Financial Provenance`
- **Evidence**: In `internal/payments/store.go:343-357`, `reservedKey` blocks `"payment-claim:"` only when `input.SourceType != SourceBuyerClaim`, and `validSource` accepts both `SourceBuyerClaim` and `SourceAdjustment`. In `internal/payments/postgres.go:82-90`, `RecordTx` enforces provenance checks only for `SourceCollected` — it does not verify that a `SourceBuyerClaim` payment references an actual pending `app.payment_claims` row, nor does it block `SourceAdjustment` (which posts to `ledger.AccountVoluntarySettlement` at lines 212-218 instead of `RETURNS_ADJUSTMENT_CONTROL` or `WRITE_OFF_CONTROL`). Meanwhile `internal/web/credit_payment_handlers.go:38` blocks only `SourceCollected`.
- **Impact**: A supplier calling the manual payment endpoint can pass `source_type: "buyer_payment_claim"` with `idempotency_key: "payment-claim:<claim_id>"` to spoof buyer-claim provenance or squat on a claim key before `paymentclaims.Confirm` runs, or pass `source_type: "adjustment"` to record a non-cash adjustment as a voluntary cash settlement in `VOLUNTARY_SETTLEMENT_CONTROL` (corrupting settlement reconciliation).
- **Recommendation**: Reject `SourceBuyerClaim` and `SourceAdjustment` on manual payment recording (and in `internal/web/credit_payment_handlers.go`, allowlist only `integrated_voluntary`, `supplier_recorded_transfer`, and `cash_recorded`). In `RecordTx` and a DB trigger mirroring `guard_collected_payment_provenance`, require `SourceBuyerClaim` payments to match an existing `app.payment_claims` row for the same obligation, amount, currency, and `payment-claim:<claim.id>` key, and restrict `SourceAdjustment` away from settlement cash accounts.

### 16. [HIGH] suspend_user allows platform_admin to suspend platform_owner accounts or self-suspend

- [x] **Status**: fixed (`internal/platformops/controls.go` rejects self-suspend and requires owner/break-glass authority for owner/admin targets)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformops/controls.go` (lines `345-354`)
- **Category**: `security_authz`
- **Evidence**: case "suspend_user" (lines 345-354) requires only PermissionSuspendAccounts (granted to platform_admin as well as platform_owner in internal/access/roles.go:90), then updates app.users SET status='suspended' and revokes all active sessions without checking the target user's roles or rejecting in.TargetID == actorID.
- **Impact**: A platform_admin (who lacks PermissionPlatformOwner) can suspend a co-owner or platform_owner with an expiring/secondary assignment and revoke all their sessions — db/migrations/089_owner_lifecycle_guard.sql only blocks removing the last active non-expiring owner. An operator can also self-suspend accidentally. GrantRole/RevokeRole enforce owner/break-glass/self-action guards that suspend_user bypasses.
- **Recommendation**: Reject in.TargetID == actorID in suspend_user. While holding advisory lock 746219830045 (already acquired by LockPlatformAuthority), check the target's active platform roles: require PermissionPlatformOwner to suspend a platform_owner and PermissionBreakGlass to suspend a platform_admin or access_administrator.

### 17. [HIGH] Unbounded big.Rat.SetString in bankdebit.Kobo allows OOM/CPU DoS via JSON scientific notation and accepts fractions

- [x] **Status**: fixed (`internal/providers/bankdebit/money.go` parses strict decimal grammar into `int64` with overflow checks and adversarial tests)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/bankdebit/money.go` (lines `12-22`)
- **Category**: `Reliability & Security (DoS / Input Validation)`
- **Evidence**: Kobo parses value via new(big.Rat).SetString(string(value)) with no format or exponent bound before calling n.Mul(n, big.NewRat(100, 1)) and n.Num().IsInt64(). Scientific-notation JSON numbers such as "1e999999999" (11 bytes, well within the 1 MiB httpjson.Decode cap) are valid JSON and force math/big to materialize huge integers. SetString also accepts non-JSON rationals like "1/2" (returning 50 kobo) and leading "+" signs.
- **Impact**: A single malformed, buggy, or compromised provider response containing a large exponent in an amount field can exhaust memory or stall CPU (OOM crash DoS) for the entire API/worker process; direct callers can also silently convert fractions like "1/2" into kobo amounts.
- **Recommendation**: Parse strictly with a tight decimal grammar (e.g., ^[0-9]+(\.[0-9]{1,2})?$ after checking no leading sign/exponent/slash), convert integer and fractional digits directly into int64 with overflow checks instead of big.Rat, and add adversarial tests for "1e99999999", "1/2", and "+1.00" in money_test.go.

### 18. [HIGH] Ignored crypto/rand.Read errors yield predictable all-zero recovery tokens and backup codes

- [x] **Status**: fixed (`internal/usercontrol/store.go` propagates `crypto/rand.Read` errors from all three random helpers)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/usercontrol/store.go` (lines `904-911`)
- **Category**: `Cryptography & Randomness`
- **Evidence**: Lines 904-911 ignore the error return from crypto/rand.Read in all three helpers: randomID() does _, _ = rand.Read(b) and returns hex of 16 bytes; randomToken() does _, _ = rand.Read(b) and returns hex of 32 bytes; randomReadableCode() does _, _ = rand.Read(b) and formats 12 hex characters. randomToken generates the bearer completion token in ReviewRecovery (lines 369, 405), and randomReadableCode generates backup recovery codes in GenerateRecoveryCodes (line 125).
- **Impact**: If OS entropy read fails, randomToken silently returns 64 zero characters as an account-recovery completion token, and randomReadableCode silently emits ten identical "0000-0000-0000" recovery codes, completely undermining cryptographic unpredictability (and failing unique constraints or producing a predictable credential).
- **Recommendation**: Change randomID, randomToken, and randomReadableCode to return (string, error), propagate rand.Read failures, and fail closed rather than ever returning zeroed buffers. Also consider increasing recovery-code entropy from 48 bits (12 hex chars) to at least 80-96 bits (e.g., base32 Crockford groups).

### 19. [HIGH] verifyTOTP revokes all recovery codes if error-swallowing IsMFAEnrolled transiently fails

- [x] **Status**: fixed (`internal/auth/postgres.go` + `internal/web/auth_handlers.go` fail closed on `IsMFAEnrolledErr` before rotating/regenerating recovery codes)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/auth_handlers.go` (lines `165-193`)
- **Category**: `Security & Auth / Reliability`
- **Evidence**: In internal/web/auth_handlers.go:165-193, verifyTOTP calls wasEnrolled := s.runtime.Auth.IsMFAEnrolled(user.ID) outside the StepUpSession transaction. internal/auth/postgres.go:631-648 swallows all DB/transaction errors and returns false. When !wasEnrolled, verifyTOTP calls GenerateRecoveryCodes (internal/usercontrol/store.go:137), which executes UPDATE app.account_recovery_codes SET state='REVOKED' WHERE user_id=$1::uuid AND state='ACTIVE' before inserting replacement codes.
- **Impact**: Any transient database error during IsMFAEnrolled on a routine AAL2 step-up causes verifyTOTP to treat an already-enrolled user as newly enrolling and silently revoke all of their existing backup recovery codes. On a normal step-up screen that does not render recovery_codes, the user permanently loses their backup codes.
- **Recommendation**: Determine whether MFA is being verified for the first time atomically inside StepUpSession (checking verified_at IS NULL under the FOR UPDATE lock on app.mfa_methods) and return a firstEnrollment bool alongside the rotated session; only call GenerateRecoveryCodes when firstEnrollment is true.

### 20. [HIGH] consumerSales bypasses requireOrganizationAccess, skipping suspension, risk holds, and cooling-off

- [x] **Status**: fixed (`internal/web/consumer_handlers.go` routes supplier requests through `requireOrganizationAccess` with action-specific permissions)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/consumer_handlers.go` (lines `13-149`)
- **Category**: `Security & Auth`
- **Evidence**: In internal/web/consumer_handlers.go:13-149, supplier-scoped routes (org != "" && !admin) — including POST /consumer-bank, POST /consumer-sales, and POST /consumer-sales/{saleID} — call only requireAuth, requireCSRF, and requireFreshMFA, never requireOrganizationAccess. Neither internal/consumer/store.go nor app.consumer_retailer_ready (db/migrations/152_consumer_automatic_activation.sql) checks app.organizations.status='suspended', app.risk_holds, or UserControl.SensitiveActionsBlocked (account-recovery cooling-off).
- **Impact**: A suspended supplier organization, a supplier under an active platform risk hold, or a recovering/compromised owner within the account-recovery cooling-off period can still attach consumer receiving bank metadata, create new consumer credit sales, release goods, confirm or reverse payments, reduce prices, and record refunds.
- **Recommendation**: Route supplier requests (org != "" && !admin) through requireOrganizationAccess using the action-specific permission (PermissionReadConsumerSales for GET, PermissionManageFinancial for /consumer-bank and payment/refund/reversal/price-reduction actions, PermissionCreateCredit for sale creation, PermissionReleaseGoods for release), so suspension, risk holds, and account-recovery cooling-off are enforced uniformly.

### 21. [HIGH] HTTP GET reconcilePayments mutates authoritative balances without CSRF, step-up, or write permission

- [x] **Status**: fixed (`internal/web/credit_payment_handlers.go` GET only compares balances; the rebuild is a separate POST with finance permission, CSRF, step-up, idempotency key and audit event)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/credit_payment_handlers.go` (lines `91-135`)
- **Category**: `Security & Auth / Financial Correctness`
- **Evidence**: internal/web/credit_payment_handlers.go:91-135 is registered as GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}/reconciliation (internal/web/server.go:536). It checks only PermissionReadFinancial (no RequiresStepUp, no fresh MFA, no suspension/risk-hold/cooling-off gate, no CSRF, no Idempotency-Key), yet calls rebuilder.RebuildContext(r.Context(), v.Obligation.ID), which updates app.obligations, app.credit_requests, and inserts obligation.balance_rebuilt into app.outbox_events whenever expected != current (internal/payments/postgres.go:467-516).
- **Impact**: A safe HTTP GET endpoint mutates authoritative obligation balances and emits outbox events without write authorization, CSRF protection, step-up MFA, idempotency, or an audit record. It can be triggered inadvertently by read-only monitors, prefetches, or cross-site top-level GET navigations (SameSite=Lax).
- **Recommendation**: Make GET .../reconciliation strictly read-only (compute cached vs expected balance without writing). Move balance rebuild to a dedicated POST .../reconciliation/rebuild route protected by PermissionManageFinancial, requireCSRF, fresh MFA, Idempotency-Key, and an explicit audit event.

### 22. [HIGH] Account-recovery cooling-off (SensitiveActionsBlocked) is bypassed on platform operations and non-org sensitive mutations

- [x] **Status**: partially fixed (`internal/web/platform_operations_handlers.go` enforces `SensitiveActionsBlocked` on all mutating platform ops; user-scoped routes remaining)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/platform_operations_handlers.go` (lines `29-78`)
- **Category**: `Security & Auth`
- **Evidence**: A repository-wide search across internal/web/ finds s.runtime.UserControl.SensitiveActionsBlocked(r.Context(), user.ID) called only in requireOrganizationAccess (internal/web/organization_handlers.go:156). It is never checked in requirePlatformAccess (internal/web/platform_operations_handlers.go:29-78), createRepaymentCustomer (internal/web/mono_handlers.go:182), dsa on POST (internal/web/referral_handlers.go:70), or regenerateRecoveryCodes (internal/web/user_control_handlers.go:72).
- **Impact**: During an active account-recovery COOLING_OFF window (indicating suspected compromise), organization-level mutations are blocked, yet a compromised session with fresh MFA can still execute privileged platform operations (transferring platform ownership, changing governance mode to solo_owner, approving financial changes, granting/revoking admin roles, rotating provider credentials), regenerate recovery codes (revoking the legitimate user's codes), change DSA payout bank details, or register a repayment customer.
- **Recommendation**: Enforce s.runtime.UserControl.SensitiveActionsBlocked(r.Context(), user.ID) (returning 423 recovery_cooling_off) for mutating requests in requirePlatformAccess, and in user-scoped high-sensitivity routes including regenerateRecoveryCodes, createRepaymentCustomer, and mutating dsa actions (bank changes, agent enrolment, referrals). Also check related files internal/web/mono_handlers.go:182-290, internal/web/referral_handlers.go:70-112, and internal/web/user_control_handlers.go:72-83.

### 23. [HIGH] withIdempotency reads request bodies and creates durable idempotency records before auth and CSRF checks

- [x] **Status**: partially fixed (`internal/web/server.go` now validates `organizations/{id}` with `uuid.Parse` before `readMembership`; full pre-auth ordering remaining)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/server.go` (lines `172-295`)
- **Category**: `Security & Financial Integrity`
- **Evidence**: withIdempotency wraps s.mux and executes before requireAuth and requireCSRF. At lines 192-253 it reads up to 3 MiB of request body, builds scope (omitting user: when SessionFromToken fails or no cookie is present), and unconditionally calls s.runtime.Idempotency.Reserve(...). CSRF validation only runs on the replay branch (if existing, line 266). At line 233, parts[i+1] from /api/v1/organizations/{segment}/... is also passed to readMembership without validating UUID format.
- **Impact**: Unauthenticated callers or cross-site requests sending arbitrary Idempotency-Key values on mutating endpoints (including invalid/unmatched routes) can read/hash up to 3 MiB per request and insert durable rows into app.idempotency_records (database bloat / DoS). Requests with a forged or stale cookie or missing CSRF still consume reservations and record 401/403 outcomes. Non-UUID organization path segments trigger unnecessary DB lookups returning 503/403.
- **Recommendation**: Authenticate session tokens and enforce CSRF before reading the body or calling Idempotency.Reserve on non-public routes (fail fast with 401/403 without touching app.idempotency_records). Validate Idempotency-Key length/character set and validate parts[i+1] with uuid.Parse before membership lookup.

### 24. [HIGH] Missing in-transaction access.LockPlatformAuthority checks create authorization TOCTOU windows

- [x] **Status**: partially fixed (`internal/web/settlement_review_handlers.go` now locks `PermissionPlatformSettings` inside `permitSettlementRegistrationRetry`; other listed paths remaining)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/settlement_review_handlers.go` (lines `103, 128-158`)
- **Category**: `Security & Auth`
- **Evidence**: Unlike resolveMessageSubmission (internal/web/message_recovery_handlers.go:96) and transferOwnershipTx (internal/web/ownership_transfer.go:21-29), these mutation paths do not call access.LockPlatformAuthority(ctx, tx, actorID, permission) inside the write transaction: permitSettlementRegistrationRetry executes UPDATE app.settlement_registrations SET state='READY' directly (internal/web/settlement_review_handlers.go:144); reviewSettlementDestination calls onboarding.PostgresStore.RecordSettlementDecisionForReference (settlement_review_handlers.go:103 -> internal/onboarding/postgres.go:300-303), which supplies no authority check callback unlike ApproveInvoiceBilling right below it; and updatePlatformSetting / setPlatformGovernance / changeWebsiteContent call platformsettings.PostgresStore.update and SetGovernance (internal/platformsettings/store.go:230-377, 403-457), neither of which locks or re-checks platform role authority.
- **Impact**: If an operator's platform_owner or platform_settings role is revoked or expires between the handler's initial requirePlatformAccess check and the write transaction commit, the transaction can still commit high-impact changes (switching governance mode, modifying encrypted runtime provider credentials, publishing legal terms, approving seller settlement accounts, or reopening a STARTED bank registration for retry).
- **Recommendation**: Call access.LockPlatformAuthority(ctx, tx, actorID, requiredPermission) inside the write transaction for permitSettlementRegistrationRetry, RecordSettlementDecisionForReference, platformsettings.PostgresStore.update, SetGovernance, and changeWebsiteContent. Related files: internal/web/platform_settings_handlers.go:150-225, 281-315 and internal/web/website_content_handlers.go:103-196.

### 25. [HIGH] RLS policy-shape check misses `USING (true)`, `WITH CHECK`, `kredit_worker`, single-policy ORs, `INSERT`/`UPDATE` policies, and key tenant columns

- [x] **Status**: partially fixed (`scripts/rls-policy-shape-check.sh` Gate 1 now flags `kredit_worker` blanket policies and `USING (true)`)
- **Shard**: `24_scripts_all`
- **File**: `scripts/rls-policy-shape-check.sh` (lines `55-115`)
- **Category**: `Tenant Isolation & RLS / Security Verification`
- **Evidence**: Gate 1 (`scripts/rls-policy-shape-check.sh:55-67`, specifically line 64) checks only `b.qual ILIKE '%current_user%kredit_app%' AND b.qual NOT ILIKE '%current_organization_id%' AND b.qual NOT ILIKE '%current_user_id%'`. It completely misses: (1) permissive `USING (true)` policies, (2) `current_user = 'kredit_worker'`, `session_user`, `current_role`, `current_setting('role', true)`, and `pg_has_role` policies (e.g., migrations `019`, `052`, `076`, `138`, `140`, `153`, `170`, `182`, `184`), (3) single policies that internally OR a tenant predicate with a blanket role bypass (e.g., `USING (supplier_organization_id = app.current_organization_id() OR current_user = 'kredit_worker')` in `db/migrations/140_split_fee_allocation.sql:11` and `138_collection_settlement_routes.sql:11,27`), and (4) `WITH CHECK` expressions for `INSERT`/`UPDATE`. Gate 2 (`lines 76-97`, line 80) inspects only `c.relkind = 'r'` (skipping partitioned tables `'p'`), only `p.polcmd IN ('r','*')` (ignoring `INSERT`/`UPDATE`/`DELETE`), only 6 column names (missing `owner_user_id`, `business_id`, `buyer_subject_id`, `subject_id`, `owner_id`, `seller_organization_id`, `distributor_organization_id`), and uses substring `ILIKE` matching. Gate 3 (`lines 103-110`) omits `jobs` and `public`.
- **Impact**: Cross-tenant RLS bypasses via `USING (true)`, `WITH CHECK (true)`, `kredit_worker` policies, single-policy ORs, `INSERT`/`UPDATE` policies, or tenant columns such as `business_id`/`owner_user_id` pass CI with false assurance.
- **Recommendation**: Audit both `qual` and `with_check` across all commands (`SELECT`, `INSERT`, `UPDATE`, `DELETE`, `ALL`); detect `true`, `current_user`, `session_user`, `current_role`, `pg_has_role`, and `current_setting('role', true)` even inside single OR'd policies; include `relkind IN ('r','p')`, schemas `jobs` and `public`, and expanded tenant-column name patterns; backstop catalog checks with automated cross-tenant negative SQL tests.

### 26. [HIGH] Shared-endpoint MutationIntent deadlocks and missing userID scoping across financial and admin flows

- [x] **Status**: partially fixed (`web/src/lib/consumer.ts` accepts caller `scope` and keys its intent map by `${scope}:${url}`; call-site `userID` wiring remains)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/consumer.ts` (lines `246-252`)
- **Category**: `Reliability & Concurrency / Security & Auth`
- **Evidence**: `web/src/lib/consumer.ts:246` hardcodes `new MutationIntent('consumer', url)` (shared by `ConsumerPurchase.svelte:32`, `ConsumerSales.svelte:26`, and `DSA.svelte:98`). `web/src/lib/components/FeeOperations.svelte:131` uses `new MutationIntent('fee-operation', endpoint)` across all actions (`bank`, `clear_review`, `reconcile`, `not_received`, `reversed`). `web/src/lib/components/FeeAuthorization.svelte:86` (`fee-authorization:${kind}:${id}`) and `web/src/lib/components/PlatformGovernance.svelte:33,71` (`platform-governance`, `platform-transfer`) omit `account.userID` (unlike `DisputeDetail.svelte:13-14,77`).
- **Impact**: Two concrete failures: (1) In `DSA.svelte`, `ConsumerPurchase.svelte`, and `FeeOperations.svelte`, a single timed-out or unconfirmed request deadlocks every other operation on the same endpoint — blocking urgent actions such as suspending an agent, cancelling an unsent payout, reporting a purchase problem, reversing a payment, or clearing a debit review. (2) Omitting `account.userID` from `MutationIntent` scopes lets a second user who signs in via `/signin` in the same browser tab (without calling `signOut()` or hitting an `AuthGate` 401 redirect) inherit the previous user's unresolved `Idempotency-Key` recovery reference and blocked state in `sessionStorage`.
- **Recommendation**: Require `userID` as a mandatory prefix in `MutationIntent` (or scope inside `web/src/lib/api/mutation.ts` from `ACCOUNT_CONTEXT`), and include action + target record ID in every scope (`consumer:${userID}:${action}:${id}`, `dsa:${userID}:${action}:${id}`, `fee-operation:${userID}:${action}:${id}`, `fee-authorization:${userID}:${kind}:${id}`, `platform-governance:${userID}`, `platform-transfer:${userID}`), matching the pattern already used in `FeeAuthorization.svelte:86` and `DisputeDetail.svelte:13-14`.

### 27. [HIGH] Double `encodeURIComponent` on bank-authorization and dispute IDs in purchasing layout

- [x] **Status**: fixed (`web/src/routes/workspace/purchases/+layout.svelte` removes duplicate `encodeURIComponent` calls)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/purchases/+layout.svelte` (lines `42-55`)
- **Category**: `Bug / Reliability`
- **Evidence**: Line 42 runs `const id = encodeURIComponent(decodeURIComponent(detail[2]));`, then line 46 builds ``/api/v1/buyer/bank-authorization/${encodeURIComponent(id)}`` and line 54 builds ``/api/v1/buyer/disputes/${encodeURIComponent(id)}``. Line 50 uses `id` once (`credit-requests/${id}` / `obligations/${id}`).
- **Impact**: Any bank-authorization reference or dispute ID containing URL-reserved or percent-encoded characters is double-encoded (`%20` -> `%2520`, `+` -> `%252B`), causing 404 lookup failures when entering directly via notification links. Malformed `%` sequences also throw an unhandled `URIError` caught only as a generic error.
- **Recommendation**: Decode `detail[2]` safely (catching `URIError`) into a raw value once and apply `encodeURIComponent` exactly once at each URL interpolation site.

### 28. [MEDIUM] backup-r2 uses single-shot PutObject (5 GiB limit) and fixed 5-minute upload timeout

- [x] **Status**: fixed (cmd/backup-r2/upload.go uploads large archives in parts, sizes its time limit to the archive and checks the stored size before the backup is recorded)
- **Shard**: `01_cmd_all`
- **File**: `cmd/backup-r2/main.go` (lines `90, 103-116`)
- **Category**: `Reliability / Scalability`
- **Evidence**: cmd/backup-r2/main.go:90 applies a fixed `5 * time.Minute` `uploadCtx` regardless of archive size, and lines 106-111 use single-shot `store.PutObject` instead of multipart upload. When upload fails, `pruneBackups` is skipped (lines 110, 127). Also `PutObject` stores `sha256` only in custom `Metadata` rather than passing `ChecksumSHA256` for server-side transit verification.
- **Impact**: Once the encrypted compressed dump exceeds Cloudflare R2's 5 GiB single-`PutObject` limit or takes longer than 5 minutes to upload, every 6-hour backup fails permanently, `KreditBackupOverdue` fires, and unpruned local archives accumulate every 6 hours until disk exhaustion.
- **Recommendation**: Use AWS SDK v2 S3 multipart upload (`feature/s3/manager.Uploader`) with bounded part size/concurrency, derive or configure the upload timeout proportionally to archive size, and pass `ChecksumSHA256` (base64 digest) or verify the uploaded object checksum/size before recording `app.backup_runs`.

### 29. [MEDIUM] OTel Collector receiver lacks TLS/auth and privacy processor misses sensitive headers and token-bearing URLs

- [x] **Status**: fixed (`infra/monitoring/otel-collector.yaml` requires TLS and a token, removes sensitive headers and link tokens, and queues exports; not run against a real collector)
- **Shard**: `23_infra_ci_root_config`
- **File**: `infra/monitoring/otel-collector.yaml` (lines `1-21`)
- **Category**: `Observability Security & Privacy`
- **Evidence**: `infra/monitoring/otel-collector.yaml` line 4 binds the OTLP HTTP receiver to `0.0.0.0:4318` without TLS or an authentication extension. Lines 8-12 (`attributes/privacy`) delete only `http.request.header.authorization`, `http.request.header.cookie`, and `db.statement`. It does not strip `http.response.header.set-cookie`, `http.request.header.x-kredit-client-signature`, `x-csrf-token`, `x-api-key`, webhook signature headers, or URL fields (`url.full`, `url.query`, `http.target`). Line 6 omits `spike_limit_mib`, lines 14-16 omit `sending_queue`/`retry_on_failure` and TLS verification constraints on `OBSERVABILITY_OTLP_ENDPOINT`, and no `health_check` extension is enabled.
- **Impact**: Any peer on the private network can inject forged telemetry or flood the collector (DoS). Sensitive cookies, CSRF/webhook secrets, or bearer-style URL tokens (such as `/pay/{token}`, `/receipt/{public_token}`, `/buyer-invitations/{token}`, `/c/{token}`) could be exported to the third-party OTLP backend if emitted by instrumented clients or middleware, creating a PII/credential leakage risk.
- **Recommendation**: Bind OTLP to a loopback/private interface with TLS and `bearertokenauth` (or mTLS), expand `attributes/privacy` to delete `set-cookie`, proxy/CSRF/webhook signature headers, and `url.query`/redact token path segments, configure `spike_limit_mib` (e.g., `64`) and bounded `sending_queue`/`retry_on_failure`, add a `health_check` extension, and ensure `OBSERVABILITY_OTLP_ENDPOINT` uses `https://` with TLS 1.2+.

### 30. [MEDIUM] Hardcoded fallback keys, unbound OTP HMACs, and missing AES-GCM AAD in auth.PostgresStore

- [x] **Status**: fixed (Empty keys now stop startup, and code hashes and encrypted contact/authenticator values are bound to their own row while old ones stay readable; internal/auth/postgres.go)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/auth/postgres.go` (lines `148-164,225,659-698`)
- **Category**: `Cryptography & Key Management`
- **Evidence**: In internal/auth/postgres.go: (1) NewPostgresStoreWithKeys (lines 152-163) silently defaults any empty tokenHashKey, otpHMACKey, or fieldEncryptionKey to the hardcoded literal "development-only-change-me"; NewPostgresStore (lines 148-149) reuses a single key for all three purposes with no domain separation. (Config validates non-empty production keys, so this is a library fail-open and key-reuse flaw.) (2) hashCodeBytes (lines 225, 659) computes HMAC-SHA256(otpKey, code) with no binding to challengeID, targetHash, or purpose. (3) encrypt/decrypt (lines 676-698) calls gcm.Seal/gcm.Open with nil AAD, so ciphertexts for app.otp_challenges.target_ciphertext and app.mfa_methods.secret_ciphertext are not bound to their row, table, or user.
- **Impact**: Any misconfigured caller outside config validation silently falls back to a public hardcoded secret. Unbound 6-digit OTP HMACs produce identical digests across challenges sharing a code, enabling correlation and simplified offline checking upon DB disclosure. Nil-AAD AES-GCM ciphertexts can be transplanted across rows/users if DB write access is compromised.
- **Recommendation**: Fail closed (return an error) in NewPostgresStoreWithKeys when any key is empty or too short (keeping a separate dev-only helper for tests). Derive domain-separated subkeys via HKDF with distinct info strings. Bind OTP HMACs to challengeID, targetHash, and purpose, and pass (table, column, row/user ID) as AES-GCM AAD.

### 31. [MEDIUM] OTP unused-code target cap enables 1-hour unauthenticated lockout DoS and is missing from in-memory Store

- [x] **Status**: fixed (Code limits are counted per caller first so one stranger cannot lock out an owner, in both stores, with migration 240; internal/auth/postgres.go)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/auth/postgres.go` (lines `209-219`)
- **Category**: `Availability & Abuse Resistance`
- **Evidence**: In internal/auth/postgres.go:209-219, RequestOTP counts all unconsumed challenges for target_hash in the last hour (consumed_at IS NULL AND last_sent_at > $2) and rejects requests with ErrOTPTargetLimited when sent >= maxUnusedCodes (10) or wrong >= maxWrongCodes (20). Note that commit f5c66eb added this check in postgres.go and the constants in store.go, but: (1) any unauthenticated caller sending 10 OTP requests spaced 30 seconds apart (5 minutes total, or across multiple IPs) locks the victim out of login and contact verification for a full hour while triggering 10 outbound SMS/WhatsApp/email sends; (2) internal/auth/store.go:141-175 never enforces those constants in the in-memory RequestOTP, causing dev/test drift; (3) neither postgres.go nor store.go validates purpose against an allowlist in RequestOTP.
- **Impact**: Enables trivial unauthenticated 1-hour account lockout DoS and notification bombing/SMS pumping against any known phone number or email address, and causes development/in-memory tests to diverge from PostgreSQL rate-limiting behavior.
- **Recommendation**: Decouple unauthenticated send caps from victim lockout (e.g., throttle per-(IP, target) and per-IP aggressively with exponential resend backoff/bot checks while tracking wrong-guess budgets per challenge/IP/device separately from innocent sends, or invalidate only the oldest unused challenge instead of blocking a legitimate fresh login). Enforce the same policy in internal/auth/store.go and validate purpose against an explicit allowlist inside RequestOTP.

### 32. [MEDIUM] Whitespace-padded JSON null bypasses required-field guards in policy and runtime connection decoders

- [x] **Status**: no change needed (Go 1.27 json.Unmarshal strips the whitespace around a RawMessage map value, so padded null already equals "null" and is refused; checked with a standalone program)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/businesspolicy/policy.go` (lines `186-191`)
- **Category**: `security_authz`
- **Evidence**: internal/businesspolicy/policy.go:188 checks if !ok || string(b) == "null" and internal/platformsettings/runtime_connections.go:120 checks if !ok || string(value) == "null". json.RawMessage preserves surrounding whitespace (e.g., " null" or "null\n"), and json.Unmarshal([]byte(" null"), &target) succeeds as a no-op leaving Go zero values (false, 0, "").
- **Impact**: Whitespace-padded JSON nulls bypass the required-field guard in both business policies and runtime connections, silently disabling switches (collections_enabled, automatic_collection, payment_claims, RealCollections), clearing allowed_industries (removing industry restrictions when deployment allowlist is blank), or zeroing numeric caps (max_suppliers, max_buyers, max_principal_kobo, max_exposure_kobo, PilotMaxPrincipalKobo).
- **Recommendation**: Compare bytes.Equal(bytes.TrimSpace(b), []byte("null")) in both businesspolicy.Values.UnmarshalJSON and platformsettings.DecodeRuntimeConnection, and add unit tests covering whitespace-padded nulls for bool, number, and string fields.

### 33. [MEDIUM] Accept workspace join does not lock user or organization rows against concurrent suspension

- [x] **Status**: fixed (internal/buyers/postgres.go now locks the accepting user, their membership and the business, and requires each to be active, before joining the workspace)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/postgres.go` (lines `264-273`)
- **Category**: `Concurrency / Auth`
- **Evidence**: In `PostgresStore.Accept` (internal/buyers/postgres.go:269), the workspace-join query runs `SELECT ... FROM app.organizations o JOIN app.memberships m ON m.organization_id=o.id ... WHERE ... AND o.status NOT IN ('suspended','closed') FOR UPDATE OF m`. It locks only `m`, not `o` or `app.users`, unlike `lockImportAuthority` (internal/buyers/import_batches.go:108) which locks `FOR SHARE OF m,u,o`.
- **Impact**: A concurrent organization suspension/closure or user account suspension is not serialized against `Accept`, allowing a buyer invitation to attach to a workspace or user being suspended in parallel.
- **Recommendation**: Join `app.users u ON u.id=m.user_id`, require `u.status='active'`, and lock `FOR SHARE OF m,u,o` (or `FOR UPDATE OF m FOR SHARE OF u,o`).

### 34. [MEDIUM] RefreshBusinessVerification risks wedging intents on cancel, ignores RowsAffected, and allows non-expiring verifications

- [x] **Status**: fixed (internal/buyers/verification.go finishes a started provider check even if the caller leaves, checks that its row was updated and requires a future expiry; the suggested failed-to-rejected mapping was not made because it would block a later re-verification)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/verification.go` (lines `67-146`)
- **Category**: `Reliability / Concurrency / Auth`
- **Evidence**: In `PostgresStore.RefreshBusinessVerification` (internal/buyers/verification.go:67-146): (1) it commits `state='STARTED'` without first checking `ctx.Err()`; (2) after the remote provider call returns, it opens the write-back transaction using the caller's potentially cancelled `ctx` (lines 106-146), which can fail to persist a live provider reference and wedge the intent in `STARTED`; (3) the `UPDATE app.buyer_verification_intents ... WHERE id=$1::uuid AND (provider_reference IS NULL OR provider_reference=$2)` (line 120) ignores `RowsAffected()`; (4) line 124 treats `session.ExpiresAt.IsZero()` as never expiring (unlike `supplierIdentityDecision` in internal/web/onboarding_handlers.go:457, which requires a non-zero future expiry); and (5) lines 140-142 downgrade `failed`/`expired` authority cases to `'pending'` instead of `'rejected'`/`'expired'`.
- **Impact**: Client disconnects during a provider request can leave verification intents stuck in `STARTED` requiring manual ops recovery. A provider omitting `ExpiresAt` grants perpetual buyer verification. Ignored `RowsAffected()` can mark a subject verified even if `provider_reference` unexpectedly conflicted.
- **Recommendation**: Check `ctx.Err()` before committing `STARTED`. Use `context.WithoutCancel(ctx)` with a bounded timeout for the post-provider persistence transaction, assert `RowsAffected() == 1` on the intent update, require non-zero future `ExpiresAt` (or an explicit bounded policy TTL) for `verified` status, and map `failed`/`expired` authority outcomes to `'rejected'`/`'expired'`.

### 35. [MEDIUM] ApprovedAdapter.gate checks only CapabilityOneTime on Submit and omits Health forwarding

- [x] **Status**: fixed (internal/collections/adapter.go now checks the mandate-specific approved capabilities before each debit and forwards Health; no approval expiry exists to enforce)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/adapter.go` (lines `23-39, 85-90, 117-137`)
- **Category**: `Security & Auth / Approval Gate`
- **Evidence**: ApprovedAdapter.gate (adapter.go:130) checks only a.approval.Allows(CapabilityOneTime) for every Submit call, ignoring CapabilityRecurring and CapabilityVariable even though mandate-based recurring/variable debits flow through Submit (and runtime.go:854 only lists CapabilityOneTime, CapabilitySettlement, CapabilityReversal). ApprovedAdapter also does not implement Health() HealthStatus when wrapping a HealthProvider. ApprovalRecord.Valid (:23-39) does not verify AllowedCapabilities entries are known constants or support approval expiry.
- **Impact**: An approval limited to CapabilityOneTime (excluding CapabilityRecurring/CapabilityVariable) still authorizes recurring variable-amount mandate debits, while an approval scoped strictly to CapabilityRecurring is blocked. Stacking ApprovedAdapter outside a HealthProvider hides open circuit state from routing and eligibility.
- **Recommendation**: Check required capabilities based on the request (e.g., CapabilityRecurring/CapabilityVariable when MandateReference is set), align AllowedCapabilities in runtime.go:854, forward Health() when a.inner implements HealthProvider, and validate AllowedCapabilities entries against known constants (plus optional approval expiry).

### 36. [MEDIUM] Engine.eligibilityForSnapshot duplicates routing policy and omits requireApproval and currency checks

- [x] **Status**: fixed (internal/collections/engine.go eligibility now uses the same candidate evaluation as routing, including approval, currency and policy)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/engine.go` (lines `245-278`)
- **Category**: `Security & Policy Enforcement / Architecture Drift`
- **Evidence**: routing.go:126-128 claims evaluateCandidate is the single place routing policy lives for both Registry and Engine so eligibility cannot diverge. However, Engine.eligibilityForSnapshot (engine.go:254-277) never calls evaluateCandidate; it only checks approvalOf(entry.provider) (ignoring e.requireApproval when a provider carries no approval record), Health().State==CircuitOpen, and ValidatePolicy—silently omitting capabilities.SupportsCurrency(snapshot.Currency) and required debit capability checks.
- **Impact**: With SetRequireApproval(true), an unwrapped provider without an ApprovalRecord is refused by SelectProvider/ResolveMandateProvider yet passes Eligibility and Start. An obligation whose currency is unsupported by its mandate's provider also passes Eligibility and Start until rejected externally.
- **Recommendation**: Delegate provider evaluation in eligibilityForSnapshot to evaluateCandidate (passing e.requireApproval and Currency: snapshot.Currency, leaving amount bounds/capping handled explicitly afterward) so Registry and Engine enforce identical policy.

### 37. [MEDIUM] Flutterwave and Monnify config validation omits CR/LF and secret-quality checks

- [x] **Status**: fixed (Flutterwave and Monnify credentials are refused when they contain line breaks or are weak; internal/config/config.go)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/config/config.go` (lines `390-407`)
- **Category**: `security_authz`
- **Evidence**: Paystack (line 383) checks CR/LF and connector adapters (line 642) call validateSecret, but flutterwave (lines 397-400) checks only FLWSECK prefix, TEST substring, and len(CollectionWebhookSecret)>=32 (no CR/LF or placeholder/repetition check), and monnify (lines 401-403) checks only non-empty CollectionProviderToken, CollectionAPIKey, and CollectionContractCode.
- **Impact**: Header-injectable (CR/LF), placeholder, or low-entropy credentials can pass startup/save validation for Flutterwave and Monnify in production.
- **Recommendation**: Reject CR/LF in all native collector credentials in all environments and run validateSecret (or equivalent length/placeholder/repetition checks) on Flutterwave secret/webhook keys and Monnify secret/API key in production.

### 38. [MEDIUM] Production URL and database URL validators leave metadata/private IP and query-override gaps

- [x] **Status**: fixed (Link-local, multicast, private provider addresses and database address overrides are refused; internal/config/config.go)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/config/config.go` (lines `726-758`)
- **Category**: `security_authz`
- **Evidence**: validateProductionURL (lines 726-740) rejects only localhost, loopback, and unspecified IPs, allowing RFC1918, link-local (169.254.169.254, fe80::/10), and multicast addresses for external provider endpoints. validateProductionDatabaseURL (lines 742-758) checks only parsed.Query().Get("sslmode") (first parameter only), allows duplicate sslmode parameters and host/hostaddr query overrides (e.g. ?host=localhost), and permits sslmode=require without certificate verification.
- **Impact**: External provider endpoints are not protected against pointing at cloud metadata or private internal services. Database URL validation can disagree with pgx/libpq connection parsing when duplicate sslmode or host/hostaddr query parameters are present, potentially weakening TLS or bypassing the non-local check.
- **Recommendation**: Separate external provider URL validation from internal URL validation and block IsPrivate(), IsLinkLocalUnicast(), IsLinkLocalMulticast(), and IsMulticast() for external connectors. Validate production database URLs via pgconn.ParseConfig (or reject duplicate sslmode and host/hostaddr query parameters) and prefer verify-ca/verify-full.

### 39. [MEDIUM] Consumer sale Create permits owner self-dealing and emits no audit or customer-offer event

- [ ] **Status**: open (internal/consumer/store.go now refuses a sale to the business's own owner (offer and acceptance) and audits each offer; still open: telling the customer about a new offer needs an approved message template and a decision on messaging people who have no account)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/consumer/store.go` (lines `142-196`)
- **Category**: `Financial & Ledger Correctness / Security`
- **Evidence**: `Store.Create` (internal/consumer/store.go:142-196) never checks that the invited `target` email/phone does not belong to the creating actor or organization owner, writes no `app.audit_events` record, and emits no customer notification/outbox event. Meanwhile, db/migrations/153_dsa_referrals.sql:103 counts accepted `app.consumer_sales` toward DSA referral qualification.
- **Impact**: A retailer owner can create and accept a consumer sale addressed to their own email or phone to trigger referral qualification without an arm's-length customer, and sale creation lacks an audit trail and durable invitation notice.
- **Recommendation**: Reject offers whose normalized target matches the creating user's/owner's verified email or phone (mirroring the B2B self-trade guard in `buyers/postgres.go:265`), emit an `app.audit_events` record on `Create`, and enqueue an outbox notification for the invited customer.

### 40. [MEDIUM] Idempotency HashRequest permits empty HMAC key and Complete mutates empty bodies into JSON objects

- [x] **Status**: fixed (A request hash needs a server key and empty or non-JSON answers are no longer rewritten; internal/idempotency/store.go)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/idempotency/store.go` (lines `45-51, 194-196`)
- **Category**: `Security & Correctness`
- **Evidence**: In internal/idempotency/store.go:45-51, HashRequest(method, path, body, key) does not reject an empty HMAC key. In PostgresStore.Complete (lines 194-196), when body is empty (e.g., HTTP 204 No Content), json.Valid(body) is false, so Complete silently rewrites the stored body to {"body":""} and discards the json.Marshal error.
- **Impact**: If a caller misconfigures an empty key, HashRequest degenerates to an unkeyed HMAC, exposing low-entropy private request fields (such as 10-digit account numbers) to offline dictionary guessing against app.idempotency_records.request_hash. Rewriting empty responses to {"body":""} corrupts 204/empty response replays.
- **Recommendation**: Fail closed when key == "" (or return an error / require startup validation) in HashRequest, and length-prefix method/path/body fields. In PostgresStore.Complete, store an explicit JSON null or handle len(body)==0 distinctly from invalid JSON, and check the error returned by json.Marshal.

### 41. [MEDIUM] Uncapped Mono OTP initiation in NativeLookup.Act("phone_start") enables SMS pumping and API cost exhaustion

- [x] **Status**: fixed (Paid lookup codes are limited per person and per phone number before the provider is called; internal/identity/native_actions.go)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/identity/native_actions.go` (lines `66-75,213-223`)
- **Category**: `Abuse Resistance & Cost Control`
- **Evidence**: In internal/identity/native_actions.go:66-75, phone_start blocks resends only while phone_expires_at is in the future (5 minutes). Once expired—or immediately if Mono returns HTTP 400/404/422, because release (lines 213-223) sets phone_expires_at=NULL—there is no hourly/daily cap or per-phone-hash budget across sessions or users. Each call triggers a paid Mono /v3/lookup/phone/initiate SMS request. Additionally, lines 70, 77, 81, and 127 compile regular expressions with regexp.MustCompile on every Act invocation.
- **Impact**: An authenticated abuser can repeatedly send verification OTP SMS messages to arbitrary Nigerian phone numbers, causing SMS bombing and uncapped Mono API billing (SMS pumping). Per-call regex compilation also wastes CPU on hot paths.
- **Recommendation**: Enforce durable rolling-window budgets per user and per HMAC'd phone number (e.g., max 3 sends/hour and 10/day) before calling Mono, retaining a short cooldown even on 4xx provider refusals. Hoist all regexp.MustCompile patterns to package-level variables.

### 42. [MEDIUM] Identity webhook lacks replay protection and state allowlist; WebhookProvider permits http:// and wraps raw transport errors

- [x] **Status**: fixed (Identity events must be recent and in a known state, connectors must use https, and transport errors are cleaned; internal/identity/webhook.go)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/identity/webhook.go` (lines `31-40,79-96,115-127`)
- **Category**: `Webhook Security & Transport Security`
- **Evidence**: In internal/identity/webhook.go: (1) NewWebhookProvider (line 33) allows plaintext http:// (parsed.Scheme != "https" && parsed.Scheme != "http"), unlike NewNativeLookup (internal/identity/native.go:38) which requires https; internal/config/config.go:635 checks production URLs, so this is a library-level gap affecting non-production or direct callers. (2) VerifyWebhook (lines 79-96) validates X-Kredit-Signature as hex(HMAC-SHA256(secret, body)) with no timestamp header, no freshness window, no replay nonce/event-ID check, and no validation of event.OccurredAt. (3) Line 91 checks only event.State == "" rather than validating against an allowlist of known verification states. (4) Line 117 returns fmt.Errorf("identity connector request failed: %w", err), wrapping raw *url.Error transport details, unlike NativeLookup.request (native.go:133) which returns a sanitized error.
- **Impact**: Captured signed identity webhooks can be replayed indefinitely (potentially reverting verification states if callers lack monotonic guards), unrecognized state strings enter downstream workflows, direct/non-production HTTP endpoints expose Bearer tokens and PII (full name, phone, email) in plaintext, and raw transport errors risk leaking internal endpoint details.
- **Recommendation**: Require https in NewWebhookProvider (offering a separate explicit test constructor or client option for httptest). Require a signed timestamp header (e.g., X-Kredit-Timestamp) checked within a bounded skew window (e.g., +/-5 minutes) plus event-ID deduplication, validate event.State against an explicit enum, and sanitize transport errors before returning. Consider adding private/link-local IP rejection on the dialer as SSRF defense-in-depth.

### 43. [MEDIUM] WebhookProvider does not validate mandate ceiling, reference, or restored ID uniqueness

- [x] **Status**: fixed (internal/mandates/webhook.go rejects a missing or excessive limit, another request's reference, and a restored permission that reuses the old id)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/mandates/webhook.go` (lines `36-46, 78-88`)
- **Category**: `Financial & Ledger Correctness / Security`
- **Evidence**: `WebhookProvider.CreateAuthorizationSession` (internal/mandates/webhook.go:36-46) and `RestoreAuthorization` (lines 78-88) validate only `ProviderID` and `Status` via `validateConnectorMandate`. They do not verify `result.AmountCeiling > 0`, `result.AmountCeiling <= input.AmountCeiling`, or `result.Reference == input.Reference` (nor that `RestoreAuthorization` returned a new `ProviderID != id`).
- **Impact**: Direct callers of `WebhookProvider` (and `RestoreAuthorization` callers) can accept mandates with zero/negative/excessive ceilings, mismatched references, or a reused old `ProviderID`.
- **Recommendation**: Validate `result.AmountCeiling > 0 && result.AmountCeiling <= input.AmountCeiling` and `result.Reference == input.Reference` (when supplied) in `CreateAuthorizationSession`, and reject `result.ProviderID == id` or `result.AmountCeiling <= 0` in `RestoreAuthorization`.

### 44. [MEDIUM] PaymentClaims Decide/Confirm lack in-tx organization authority locks and role checks

- [x] **Status**: fixed (internal/paymentclaims/postgres.go locks the reviewer's current authority and the debt first, and db/migrations/236_buyer_onboarding_and_claim_authority.sql enforces the same rule in the database)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/paymentclaims/postgres.go` (lines `174-205, 235-287`)
- **Category**: `security_authz`
- **Evidence**: In internal/paymentclaims/postgres.go:174-205 (Decide) and 235-287 (Confirm), neither method calls `access.LockOrganizationAuthority` inside the transaction. `payment_claims_supplier_access` (db/migrations/044_payment_sources_and_claims.sql:47-51) only checks `status = 'active'` with no role check, `payment_claims_runtime_tenant` (db/migrations/081_phase2_tenant_isolation.sql:120-132) checks only `supplier_organization_id = app.current_organization_id()`, and `internal/payments/postgres.go:72-119` RecordTx does not lock supplier membership/role either. Additionally, Decide does not lock `app.obligations` before updating `app.payment_claims` (unlike Confirm).
- **Impact**: Concurrent membership removal, role downgrade, or organization suspension can race past the HTTP pre-check and allow a revoked actor to confirm a buyer payment claim (recording a real payment and reducing debt) or reject a valid claim. At the repository/DB boundary, any active non-financial org member can decide claims.
- **Recommendation**: Call `access.LockOrganizationAuthority(ctx, tx, actor, orgID, access.PermissionManageFinancial)` at the start of both Decide and Confirm (before obligation/claim row locks), lock the obligation row before updating the claim in Decide to match the common lock order, and restrict write RLS/triggers on `app.payment_claims` decisions to authorized financial roles matching `app.current_user_id()`.

### 45. [MEDIUM] Supplier payment writes skip LockOrganizationAuthority inside DB transactions; ReadForSupplier allows empty tenant context

- [x] **Status**: fixed (Recording and reversing a payment now lock the person's current role in the business inside the transaction, and supplier credit reads refuse an empty or different business; internal/payments/postgres.go, internal/credit/reads.go)
- **Shard**: `07_internal_money_core`
- **File**: `internal/payments/postgres.go` (lines `109, 341`)
- **Category**: `Security & Tenant Defense-in-Depth`
- **Evidence**: Unlike `credit.PostgresStore` (which calls `access.LockOrganizationAuthority` inside `persistViewAs`), `payments.PostgresStore.RecordTx` (`internal/payments/postgres.go:109`) and `ReverseContext` (`internal/payments/postgres.go:341`) do not hold `FOR SHARE` on the supplier's `app.memberships`/`app.users`/`app.organizations` rows. `db/migrations/171_lock_purchasing_authority.sql:9` only locks buyer purchasing authority when `actor == buyer.owner_user_id`. Similarly, `credit.PostgresStore.ReadForSupplier` (`internal/credit/reads.go:32-44`) only checks `identity.OrganizationID != id` when `identity.OrganizationID != ""`, and `GetForSupplier` (`internal/credit/postgres.go:568-574`) passes empty `userID = ""`, relying strictly on HTTP middleware for user-level org authorization.
- **Impact**: A concurrent supplier owner suspension or organization suspension occurring between HTTP auth middleware and the payment/reversal transaction commit will not block the financial write. `ReadForSupplier` with a blank tenant context also bypasses Go-layer org matching.
- **Recommendation**: For human-originated supplier payment recording and reversal, lock the actor's organization authority inside the transaction with `access.LockOrganizationAuthority` (skipping only for verified `CollectionRecorder` worker calls). In `credit.PostgresStore.ReadForSupplier` and `GetForSupplierContext`, require non-empty tenant identity when called from user-facing paths.

### 46. [MEDIUM] Log sanitization misses JSON-quoted secrets, key prefixes, non-error structs, and double-slash/bank-authorization paths

- [x] **Status**: fixed (JSON, header, provider-key, structured-value and double-slash secrets are removed from logs; internal/platform/logging/sanitize.go)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platform/logging/sanitize.go` (lines `9-56`)
- **Category**: `security_privacy`
- **Evidence**: (1) sanitize.go:9 sensitiveValuePattern misses JSON-quoted pairs (e.g. "token": "abc"), spaced "=", contact/auth fields (phone=, email=, cookie:, authorization:, api_key=), and provider key prefixes (sk_live_, sk_test_, live_sk_, test_sk_, FLWSECK). (2) logging.go:78-85 sensitiveMetadataKey omits api_key, apikey, credential, private_key, signature, verif-hash, and mono-sec-key. (3) logging.go:67-76 redacts KindAny only if it implements error, leaving structs/maps/[]byte under neutral keys unredacted. (4) sanitize.go:30-56 SafePath skips redacting tokens after empty segments (/api/v1/receipts//<token>), matches parent segments case-sensitively, and omits bank-authorization (internal/web/server.go:495-496).
- **Impact**: Secrets, opaque bearer links/bank-authorization references, API keys, or customer PII appearing in JSON error strings, structured non-error attrs, or malformed/double-slash URL paths can leak into application logs.
- **Recommendation**: Broaden sensitiveValuePattern to cover JSON-quoted fields, spaced delimiters, contact/auth fields, and provider key prefixes; extend sensitiveMetadataKey with api_key/apikey/credential/private_key/signature/verif-hash; clean/collapse slashes, lowercase segment matching, and add bank-authorization in SafePath; and redact or stringify non-error KindAny values safely.

### 47. [MEDIUM] bankdebit Store.Review leaks raw database errors instead of using classifyEnrollmentLookupError

- [x] **Status**: fixed (internal/providers/bankdebit/recovery.go Review classifies lookup errors; the HTTP layer already replaced database text via safeProblemDetail in internal/web/http_helpers.go)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/bankdebit/recovery.go` (lines `54-56`)
- **Category**: `Security & Privacy (Information Disclosure)`
- **Evidence**: Review returns the raw pgx error from SELECT buyer_user_id FROM app.payment_mandate_by_provider($1,$2) instead of classifyEnrollmentLookupError(e) (used in enrollment.go:129). The HTTP handler internal/web/mandate_recovery_handlers.go:67 writes err.Error() directly in its 409 response body.
- **Impact**: Internal database diagnostics, connection errors, or SQL error messages from enrollment lookup can leak directly to HTTP API callers via the recovery endpoint.
- **Recommendation**: Wrap the lookup error with classifyEnrollmentLookupError(e) (and map not-found vs unavailable cleanly), and have mandate_recovery_handlers.go return sanitized user-facing messages rather than raw err.Error().

### 48. [MEDIUM] Missing dot-segment path-traversal validation before url.PathEscape in Flutterwave, Monnify, and Paystack URL builders

- [x] **Status**: fixed (internal/providers/bankdebit/path.go adds a shared path-segment check used by Flutterwave, Monnify and Paystack before building URLs)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `154, 206`)
- **Category**: `Security & Input Validation`
- **Evidence**: flutterwave.go interpolates v.Result.Reference into "/accounts/token/" + url.PathEscape(v.Result.Reference) without checking for "." or ".."; url.PathEscape("..") returns "..". The same pattern appears in monnify.go:272 ("/api/v1/direct-debit/mandate/cancel-mandate/" + url.PathEscape(m.Code)) and paystack.go:135,211 ("/customer/authorization/verify/" + url.PathEscape(id), "/transaction/verify/" + url.PathEscape(in.ExternalReference)). Compare mono.validReference in mono/mono.go:323-325.
- **Impact**: A malformed or manipulated reference value equal to "." or ".." traverses the outbound provider API URL path (resolving to a parent endpoint) when escaped only with url.PathEscape.
- **Recommendation**: Extract a shared safe path-segment validator (modeled on mono.validReference: non-empty, <=256 bytes, trimmed, not "." or "..", no "/\\?#\x00\r\n") and enforce it in Flutterwave readToken/CancelMandate/CompleteEnrollment, Monnify CancelMandate, and Paystack authorization/GetByReference before building URLs.

### 49. [MEDIUM] Flutterwave account.tokenize uses TrimPrefix instead of CutPrefix, creating poison-pill webhook jobs for non-Kredit narrations

- [x] **Status**: fixed (internal/providers/flutterwave/flutterwave.go ignores account.tokenize events whose narration is not Kredit's)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `337-341`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: For event "account.tokenize", ParseNotice runs n.MandateReference = strings.TrimPrefix(data.Data.Narration, "Kredit bank permission ") and only errors when the result is "". Unlike the default branch (which skips non-kredit- tx_ref events), it does not require the prefix to be present.
- **Impact**: Any unrelated account.tokenize webhook on a shared Flutterwave account (whose narration does not start with "Kredit bank permission ") passes ParseNotice, gets enqueued into River, and fails client.LocalReference's 32-hex regex forever, creating poison-pill job retries and queue noise.
- **Recommendation**: Use ref, ok := strings.CutPrefix(data.Data.Narration, "Kredit bank permission "); if !ok { return bankdebit.Notice{}, nil }, mirroring the prefix filtering already used for non-charge events in the default branch.

### 50. [MEDIUM] Monnify New lacks hostname/environment checks and CompleteEnrollment omits pre-fence bank-code validation

- [x] **Status**: fixed (internal/providers/monnify/monnify.go requires a hostname, refuses keys marked for the other environment, and checks the bank before the saved request starts; the bank list is not cached, so an outage refuses before anything is saved)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/monnify/monnify.go` (lines `36-46, 124-142`)
- **Category**: `Security & Configuration Safety`
- **Evidence**: New accepts any non-empty key/secret regardless of live vs sandbox (unlike paystack.New and flutterwave.New) and checks u.Host == "" instead of u.Hostname() == "" (allowing "https://:443/"). CompleteEnrollment (line 124) also omits validating d.BankCode against c.Banks(ctx) before calling c.store.Begin (unlike flutterwave.CompleteEnrollment:89-99).
- **Impact**: Mismatched sandbox/live credentials can be paired with the wrong endpoint at construction time, and an unsupported bank code commits a STARTED enrollment fence before Monnify rejects it, forcing manual operator recovery.
- **Recommendation**: Validate u.Hostname() != "" (and reject fragment/empty path surprises), enforce Monnify key-prefix alignment with live if using standard Monnify key prefixes, and validate d.BankCode against c.Banks(ctx) before calling c.store.Begin in CompleteEnrollment (with caching so bank-list outages fail safely before fencing).

### 51. [MEDIUM] Monnify accessToken holds mutex across 20s login I/O and never refreshes early on HTTP 401

- [x] **Status**: fixed (internal/providers/monnify/monnify.go shares one sign-in without holding the lock, honours caller deadlines, and after a 401 retries reads once but never a debit)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/monnify/monnify.go` (lines `88-115`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: accessToken holds c.mu.Lock() across the entire POST /api/v1/auth/login HTTP call (20s client timeout), so waiting goroutines ignore their own context cancellation while stalled behind the mutex. In addition, call (lines 109-115) never invalidates or refreshes a cached token on HTTP 401.
- **Impact**: Slow or hung Monnify login requests stall all concurrent Monnify operations regardless of caller deadlines; if Monnify revokes or expires an access token early, every API call fails until c.expires elapses (up to ~59 minutes).
- **Recommendation**: Use singleflight (or a context-aware wait channel) with a bounded login timeout instead of holding c.mu across network I/O, and add a single token-invalidation + retry path in call for idempotent requests (or refresh proactively on 401 before retrying safe GETs / marking mutations carefully).

### 52. [MEDIUM] mono.New and NewLive do not enforce key-prefix environment alignment, CRLF rejection, webhook secret length, or non-empty hostname

- [x] **Status**: fixed (internal/providers/mono/mono.go constructors enforce the key prefix, no line breaks, a hostname and a 32-character live webhook secret)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/mono.go` (lines `44-74`)
- **Category**: `Security & Configuration Safety`
- **Evidence**: Unlike paystack.New and flutterwave.New, mono.New and mono.NewLive accept any non-empty secret and webhookSecret without verifying test_sk_/live_sk_ prefix alignment with c.live, rejecting CR/LF in secret, enforcing a minimum webhookSecret length (e.g., >=32 bytes), or validating redirect.Hostname() != "" (redirect.Host accepts "https://:443/").
- **Impact**: While internal/config checks key prefixes on startup, direct constructor callers or future wiring can instantiate a live client with a sandbox key (or vice versa), undermining the live/sandbox boundary enforced by ParseWebhook and debitResponse. Weak webhook secrets also weaken static-header webhook authentication.
- **Recommendation**: Validate secret prefix against live (test_sk_ vs live_sk_), reject "\r\n" in secret and webhookSecret, enforce a minimum webhookSecret length in NewLive, and check u.Hostname() != "" and redirect.Hostname() != "". (Update unit tests that use placeholder secrets accordingly.)

### 53. [MEDIUM] Mono ParseWebhook allows missing live_mode even on the live adapter

- [ ] **Status**: open (internal/providers/mono/webhook.go unchanged: Mono must confirm that every production webhook carries live_mode before events without it are refused, or real events would be lost)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/webhook.go` (lines `54-59`)
- **Category**: `Security & Environment Isolation`
- **Evidence**: ParseWebhook checks if event.Data.LiveMode != nil && *event.Data.LiveMode != c.live. When live_mode is omitted from the JSON payload (LiveMode == nil), the check passes even on the live adapter (c.live == true), unlike debitResponse in mono/mono.go:278 which fails closed when live_mode is missing in live mode.
- **Impact**: A live deployment accepts and enqueues webhooks lacking live_mode instead of failing closed; although server-to-server reconciliation protects ledger postings, unverified-mode traffic can trigger unnecessary reconciliation calls and inbox churn.
- **Recommendation**: Confirm whether Mono always populates live_mode on production webhooks; if so, require event.Data.LiveMode != nil && *event.Data.LiveMode == c.live when c.live is true (and log/count missing live_mode events).

### 54. [MEDIUM] Settlement ReceiptStore.List lacks in-tx org authority check and performs unbounded N+1 transactions

- [ ] **Status**: open (internal/settlement/receipts.go List now checks membership, pages by 200 and reads in one transaction; the RLS policies from migration 138 still check only the organization, as elsewhere in the repo, and need a separate policy decision)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/settlement/receipts.go` (lines `42-92`)
- **Category**: `security_authz`
- **Evidence**: In internal/settlement/receipts.go:52-58, `List(ctx, actor, org)` calls `access.LockPlatformAuthority` only when `org == ""`. When `org != ""`, it sets `app.current_user_id` and `app.current_organization_id` without calling `access.LockOrganizationAuthority`. Migration 138 (`db/migrations/138_collection_settlement_routes.sql:10,27`) RLS policies `collection_route_access` and `seller_receipt_read` allow reads whenever `supplier_organization_id = app.current_organization_id()` with no membership check. List also commits the first query (line 75) and then opens a separate transaction per row (lines 79-89) with no LIMIT.
- **Impact**: At the store/DB layer, any caller providing an `org` ID can read that supplier's payout routes and settlement receipts without active membership verification (HTTP currently checks `requireOrganizationAccess`). Under load, List causes an N+1 transaction storm (1+N transactions per page load) with unbounded rows and non-atomic snapshots across payouts.
- **Recommendation**: Call `access.LockOrganizationAuthority(ctx, tx, actor, org, access.PermissionReadFinancial)` when `org != ""` (and tighten RLS policies on `collection_settlement_routes` and `seller_settlement_receipts` to check active membership), add pagination (`LIMIT`), and read payouts + receipts + split allocations in a single `REPEATABLE READ` transaction using batched SQL (`ANY($1::uuid[])`).

### 55. [MEDIUM] Synchronous DB audit writes on every unauthenticated/CSRF rejection enable audit-table flooding

- [x] **Status**: fixed (Unauthenticated refusals save at most 30 audit rows a minute per kind and count the rest; internal/web/auth_handlers.go)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/auth_handlers.go` (lines `202-255,288-293`)
- **Category**: `Security & Auth / Reliability`
- **Evidence**: requireAuth (lines 202, 210), requireCSRF (line 238), and requireSameOrigin (line 248) in internal/web/auth_handlers.go call recordSecurityEvent (lines 288-293), which invokes audit.PostgresStore.Append. In internal/audit/store.go:131-170, Append opens a synchronous PostgreSQL transaction (with a 10s timeout) and inserts into app.audit_events for every rejected request.
- **Impact**: Unauthenticated or CSRF-failing floods (up to 120 req/min per IP, higher across distributed callers) generate one synchronous database write transaction per rejected request, bloating the append-only audit table and competing for DB connections with legitimate financial traffic.
- **Recommendation**: Record unauthenticated/CSRF failures via counters and rate-limited structured logs (or an asynchronous bounded buffer) rather than synchronous per-request PostgreSQL transactions, reserving synchronous audit_events writes for authenticated denials, lockouts, and state mutations.

### 56. [MEDIUM] acceptBuyerInvitation omits requireSameOrigin check and UserControl.BindUser

- [x] **Status**: fixed (internal/web/buyer_handlers.go checks the origin and binds user controls when an invitation is accepted, and internal/web/server.go rate limits the route)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/buyer_handlers.go` (lines `122-160`)
- **Category**: `Security & Auth`
- **Evidence**: internal/web/buyer_handlers.go:122-160 does not call s.requireSameOrigin(w, r) before verifying the OTP and setting session cookies via setSessionCookies (compare verifyOTP at internal/web/auth_handlers.go:82, which explicitly enforces requireSameOrigin because establishing a session grants browser authority). It also omits s.runtime.UserControl.BindUser(user.ID, user.Email, user.Phone) (present in verifyOTP at line 96).
- **Impact**: Weakens the cross-origin / login-CSRF boundary on invitation acceptance relative to normal login. In in-memory mode, skipping BindUser leaves newly invited buyers unbound in UserControl. (Also note /api/v1/buyer-invitations/*/accept is absent from sensitiveRateLimitRoute in internal/web/server.go:57-70, relying only on per-challenge attempt lockout.)
- **Recommendation**: Add if !s.requireSameOrigin(w, r) { return } at the start of acceptBuyerInvitation, call s.runtime.UserControl.BindUser(user.ID, user.Email, user.Phone) after OTP verification, and include invitation acceptance in sensitiveRateLimitRoute.

### 57. [MEDIUM] Live bearer invitation tokens returned unconditionally even when notification delivery succeeded

- [x] **Status**: no change needed (The seller is meant to see and share the link (web/src/routes/workspace/give/+page.svelte:194); only the inviter receives it, uncached, and accepting still needs a code sent to the invited contact)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/buyer_handlers.go` (lines `66-73`)
- **Category**: `Security & Auth`
- **Evidence**: createBuyerInvitation (internal/web/buyer_handlers.go:66-73) and distributorImports (internal/web/distributor_import_handlers.go:103-117) always return invitation_url containing the raw live bearer token result.RawToken in the JSON response, even when notification delivery succeeded (deliveryState == "sent") and on replays.
- **Impact**: Increases exposure of live onboarding bearer tokens across browser history, client logs, telemetry, and repeated API responses even when out-of-band delivery already succeeded.
- **Recommendation**: Only include invitation_url in the response when deliveryState == "manual_handoff_required" (or via an explicit, audited manual-handoff endpoint/action) rather than echoing live raw tokens on routine sent responses.

### 58. [MEDIUM] validateCreditInvoice allows PENDING unscanned invoices into sent and accepted credit obligations

- [x] **Status**: fixed (An invoice may still be waiting for its scan on a draft, but sending and accepting a sale now need a clean scan of the same file; internal/web/credit_handlers.go)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/credit_handlers.go` (lines `614-626`)
- **Category**: `Security & Auth / Financial Correctness`
- **Evidence**: validateCreditInvoice (internal/web/credit_handlers.go:614-626) rejects only documents.ScanRejected and documents.ScanQuarantine, allowing documents.ScanPending invoices to be attached on create/update (lines 163, 234). Neither sendCreditRequest (lines 251-280) nor acceptCreditRequest (lines 479-520) re-checks document scan state. By contrast, dispute_document_handlers.go:148 strictly requires documents.ScanClean.
- **Impact**: An unscanned (potentially malicious or corrupt) invoice can be sent to a buyer and locked into an accepted credit agreement and active obligation; if the scanner later rejects or quarantines the file, the active sale references an unavailable invoice.
- **Recommendation**: Allow ScanPending only on drafts if needed for upload UX, and enforce doc.ScanState == documents.ScanClean in sendCreditRequest and acceptCreditRequest (or require ScanClean directly in validateCreditInvoice).

### 59. [MEDIUM] Generic document uploads lack purpose/retention allowlists and magic-byte verification

- [x] **Status**: fixed (General upload routes accept only sale invoices and every upload must really be a PDF, PNG or JPEG; internal/web/document_handlers.go and internal/documents/store.go)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/document_handlers.go` (lines `24-60`)
- **Category**: `Security & Auth`
- **Evidence**: uploadDocument (internal/web/document_handlers.go:24-60) and createDocumentUploadSlot (internal/web/document_upload_slot_handlers.go:59-80) forward caller-supplied input.Purpose and input.RetentionClass directly to Documents.Add/CreateUpload. internal/documents/store.go:606-625 validates only slug syntax and length, with no purpose or retention_class allowlist. Neither Add (store.go:118-175) nor completeUpload (store.go:314-354) sniffs content magic bytes; completeUpload compares HeadObject Content-Type against the client-declared Content-Type sent in the presigned PUT.
- **Impact**: Callers with PermissionCreateCredit can upload directly into reserved purpose namespaces (such as dispute_<id>, kyb, identity, or director_*), bypassing disputeDocumentAccess closed-dispute/permission gates during upload, assign arbitrary retention classes, or persist disguised/polyglot payloads labeled as PDF/PNG/JPEG.
- **Recommendation**: Enforce strict server-side allowlists for purpose (rejecting dispute_* and identity_* prefixes on generic org upload routes in both document_handlers.go and document_upload_slot_handlers.go) and retention_class. Sniff actual file magic bytes (%PDF-, PNG, JPEG signatures) in Add and completeUpload before marking uploads complete.

### 60. [MEDIUM] Over-broad 409 mapping in policyFailure, keyword-based redaction, and fail-open rolledBack() default

- [ ] **Status**: open (Policy errors, JSON decode messages and rolledBack are fixed in internal/web/http_helpers.go; replacing the keyword filter with public error types across all handlers remains)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/http_helpers.go` (lines `85-137`)
- **Category**: `Reliability & Security`
- **Evidence**: policyFailure (internal/web/business_policy_handlers.go:15-22) maps every error — including pgconn.PgError, DB outages, LockPlatformAuthority denials, and validation errors — to HTTP 409 policy_conflict. safeProblemDetail (internal/web/http_helpers.go:117-137) uses a 14-word blocklist that lets Go JSON struct/field names (e.g. from decodeJSONRequest) and non-keyword internal strings pass through on 4xx while censoring valid user messages containing words like "provider" or "token". rolledBack (http_helpers.go:85-100) defaults to true ("executed": false) for any unrecognized error type or string.
- **Impact**: Clients cannot distinguish outages (503), permission denials (403), validation errors (400/422), and conflicts (409); legitimate messages can be replaced with generic text while Go field names leak; and unrecognized wrapped network/commit errors passed to writeRefusal can falsely signal executed: false, encouraging unsafe retry after clearing idempotency keys.
- **Recommendation**: Classify errors properly in policyFailure using typed errors. Replace the keyword blocklist in safeProblemDetail with explicit public error types/messages (allowlist). Make rolledBack fail closed (return false) unless the error is explicitly recognized as a pre-commit rollback/validation error.

### 61. [MEDIUM] restoreBuyerMandate lacks fresh MFA and mandate sync fan-out is non-atomic after provider mutation

- [x] **Status**: fixed (Restoring needs a fresh second factor, and a half-saved change is recorded, finished by the worker and cannot debit meanwhile; migration 238, `internal/web/mandate_handlers.go`)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/mandate_handlers.go` (lines `18-142`)
- **Category**: `Security & Auth / Reliability`
- **Evidence**: restoreBuyerMandate (internal/web/mandate_handlers.go:56-86) re-enables direct-debit permission on a buyer bank account with only requireAuth and requireCSRF (no requireFreshMFA). Both cancelBuyerMandate (lines 18-54) and restoreBuyerMandate mutate the external provider first and then fan out sequentially over credit requests and trade lines inside applyMandateToBuyerResources (lines 124-142) using r.Context(). Also, findBuyerMandate (line 98) collects matching credit views by ID/ProviderID without verifying view.Mandate.Provider == current.Provider.
- **Impact**: A hijacked AAL1 session (with CSRF token) can restore cancelled bank debit authority without step-up MFA. If the client disconnects or a DB write fails midway through applyMandateToBuyerResources, the provider mandate state diverges from Kredit's local credit requests and trade lines. ProviderID collisions across providers would match unrelated views in findBuyerMandate.
- **Recommendation**: Require fresh MFA (s.requireFreshMFA) in restoreBuyerMandate. Record an outbox/reconciliation task when provider mutation succeeds so partial DB fan-out failures self-heal rather than leaving stale local mandate state, and check view.Mandate.Provider == current.Provider in findBuyerMandate.

### 62. [MEDIUM] Unbounded in-memory rate-limit map enables memory exhaustion; /webhooks/mono misses webhook rate limit

- [x] **Status**: fixed (Rate-limit memory is capped and both Mono webhook paths use the webhook limit; internal/web/server.go)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/server.go` (lines `567, 778-784, 799-825, 873-880`)
- **Category**: `Reliability & Security`
- **Evidence**: withRateLimit inserts s.rate[key] = window (internal/web/server.go:819) per unique IP with no maximum map capacity; pruneRateWindows (line 874) runs at most once per minute and keeps entries for rateWindowTTL (5 minutes). At line 806, webhookRateLimitPerMinute (3000/min) applies only to strings.HasPrefix(r.URL.Path, "/api/v1/webhooks/"), omitting the registered route POST /webhooks/mono (line 567). withBodyLimit (line 780) similarly checks only /api/ (though monoWebhook independently limits reads to 1 MiB+1).
- **Impact**: A distributed request flood or IPv6 source rotation can grow Server.rate without bound for 5 minutes, risking OOM per API replica. Legitimate Mono webhook bursts hitting /webhooks/mono are throttled at 120 req/min instead of 3000 req/min, delaying payment and mandate reconciliation.
- **Recommendation**: Cap s.rate with a bounded sharded map/LRU (or evict expired/oldest entries when exceeding a hard limit) and reuse isWebhookPath(r.URL.Path) at line 806 (and apply MaxBytesReader uniformly in withBodyLimit). Also use exact path equality rather than HasPrefix for /healthz exemptions.

### 63. [MEDIUM] addAccountRecoveryEvidence mints orphan user rows and transient sessions via VerifyOTPForTarget

- [x] **Status**: fixed (Recovery evidence confirms a code without creating a user or session; internal/web/user_control_handlers.go)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/user_control_handlers.go` (lines `136-156`)
- **Category**: `Security & Account Hygiene`
- **Evidence**: When factor is verified_email or verified_phone, addAccountRecoveryEvidence calls s.runtime.Auth.VerifyOTPForTarget(in.ChallengeID, in.Code, "recovery", in.Channel, in.Identifier, auth.PurposeRecovery) at line 145. Verified in internal/auth/postgres.go:295-315 and internal/auth/store.go:265-277 that verifyOTP unconditionally calls findOrCreateUserTx (inserting a new active app.users row if the identifier does not exist) and creates an AAL1 session before returning. Only afterwards does the handler revoke the session and discover req.TargetUserID != user.ID.
- **Impact**: Submitting recovery-purpose OTP verification for an unregistered email/phone silently creates orphan app.users rows and transient app.sessions rows before rejecting the evidence. Submitting a valid code for a different existing account likewise mints an unnecessary session row only to immediately revoke it.
- **Recommendation**: Add a dedicated auth.Service method (e.g., VerifyOTPChallengeOnly) that verifies and consumes the OTP challenge and resolves only an existing user without creating users or sessions, and use it in addAccountRecoveryEvidence.

### 64. [MEDIUM] Recovery fingerprint allows TLS downgrade default, splits snapshot across sessions, omits `SET LOCAL row_security=off` on ledger check, and skips triggers/sequences/non-PUBLIC ACLs

- [x] **Status**: fixed (`scripts/recovery_fingerprint.py` takes one snapshot, requires a verified connection for remote servers, and covers triggers, sequences, functions and access lists)
- **Shard**: `24_scripts_all`
- **File**: `scripts/recovery_fingerprint.py` (lines `25-45, 70-118, 143`)
- **Category**: `Financial & Ledger Correctness / Recovery Verification`
- **Evidence**: `scripts/recovery_fingerprint.py:28-36` strips all `PG*` env vars and sets no default `PGSSLMODE` when `?sslmode=` is absent from the URI (libpq defaults to `prefer`, allowing plaintext fallback on remote hosts); `parsed.path[1:]` is not checked for extra slashes. Line 70 (catalog), lines 74-86 (row digests), and line 117 (unbalanced ledger query) execute in three separate `psql` sessions instead of one `REPEATABLE READ READ ONLY` snapshot. Line 117 also omits `SET LOCAL row_security=off` (so `FORCE ROW LEVEL SECURITY` on a ledger table would silently undercount) and uses `sum(p.debit_kobo)<>sum(p.credit_kobo)` without `COALESCE` or non-negativity checks. Lines 74-86 omit triggers (`pg_trigger`), constraints, indexes, views, sequence `last_value`s, function bodies/`proconfig` (`search_path`), non-PUBLIC ACLs, default privileges, and `public` schema functions. Line 143 calls `json.loads` without duplicate-key rejection.
- **Impact**: Remote fingerprint connections can downgrade to unencrypted TLS; schema/trigger/function/ACL/sequence drift can escape restore verification; ledger balance checks can return false positives if `FORCE RLS` or `NULL` postings occur, or read inconsistent snapshots.
- **Recommendation**: Default `PGSSLMODE=verify-full` (allowing `disable` only on loopback), execute catalog + row digests + ledger invariants inside one `REPEATABLE READ READ ONLY` session with `SET LOCAL row_security=off`, assert `COALESCE(sum(debit_kobo),0)=COALESCE(sum(credit_kobo),0)` and non-negative amounts, include triggers/constraints/indexes/sequences/`prosrc`/`proconfig`/full ACLs/`public` schema, and parse JSON with `object_pairs_hook` rejecting duplicates.

### 65. [MEDIUM] Cloudflare proxy-range updater accepts private/broad CIDRs, uses stale-prone `mkdir` lock, omits `curl` size/TLS flags, and truncates `Caddyfile.prod` in place

- [x] **Status**: fixed (`scripts/refresh-cloudflare-ranges.sh` uses flock, refuses private or broad ranges, limits the download, and replaces the file atomically; checked for syntax only)
- **Shard**: `24_scripts_all`
- **File**: `scripts/refresh-cloudflare-ranges.sh` (lines `24-45, 67-72`)
- **Category**: `Security / Availability / Proxy Configuration`
- **Evidence**: `scripts/refresh-cloudflare-ranges.sh:24` creates a directory lock (`mkdir "$lock_dir"`) with no staleness recovery — `SIGKILL` or reboot deadlocks future runs indefinitely. Lines 28-29 call `curl` without `--proto '=https' --tlsv1.2 --max-filesize`. Line 43 checks only `network.version != family or network.prefixlen == 0`, allowing RFC1918/loopback/link-local/reserved or overly broad prefixes (e.g., `10.0.0.0/8`, `1.0.0.0/1`, `fc00::/7`). Line 69 truncates `Caddyfile.prod` in place (`cat "$tmp_dir/candidate" > "$caddyfile"`), leaving an empty file if killed mid-write or out of disk. Line 67 creates `$caddyfile.backup.<timestamp>` files with no retention pruning.
- **Impact**: A poisoned upstream response could mark private/broad CIDRs as `trusted_proxies`, enabling spoofed `CF-Connecting-IP`/`X-Forwarded-For` headers and bypassing auth/OTP IP rate limits. A stale lock prevents future range refreshes, collapsing all users behind new Cloudflare ranges onto one rate-limit key. Mid-write failure leaves `Caddyfile.prod` truncated.
- **Recommendation**: Replace `mkdir` locking with `flock` on a lockfile FD; add `--proto '=https' --tlsv1.2 --max-filesize 65536` to `curl`; require `network.is_global` and sensible minimum prefix lengths (e.g., IPv4 `>=12`, IPv6 `>=28`); mount the Caddy config directory so updates can use atomic `mv -f` instead of in-place truncation; prune old backups.

### 66. [MEDIUM] Secret-scan fallback silently ignores `rg`/`grep` exit code 2, misses PKCS#8/EC/PGP keys, drifts on `.pem`/`.key`, leaks temp files, and depends on CWD

- [x] **Status**: fixed (`scripts/security.sh` stops when its search tool fails, covers every private-key format, and runs from any folder)
- **Shard**: `24_scripts_all`
- **File**: `scripts/security.sh; scripts/trivy-source-scan.sh` (lines `security.sh:26, 50-88; trivy-source-scan.sh:8-16`)
- **Category**: `Security Scanning / Fail-Closed Reliability`
- **Evidence**: `scripts/security.sh:76` and `85` run `if rg ...; then ... exit 1; fi` and `if grep ...; then ... exit 1; fi`, treating exit code `2` (unreadable file, invalid regex, I/O error) as "no secrets found" and silently passing. Both regexes check only `BEGIN (RSA|OPENSSH) PRIVATE KEY|AKIA[0-9A-Z]{16}|password\s*=\s*"[^"$]+"`, missing PKCS#8 `BEGIN PRIVATE KEY`, `BEGIN EC PRIVATE KEY`, `BEGIN PGP PRIVATE KEY BLOCK`, single-quoted passwords, YAML `password:`, `sk_live_`, `ghp_`, and excluding `README.md`/`IMPLEMENTATION_PLAN.md`. The `grep` branch unconditionally excludes `*.pem`/`*.key` (so tracked keys pass without `rg`). Line 26 creates `output_file="$(mktemp)"` without a cleanup trap. Lines 50-87 run in `$PWD` instead of `cd "$root_dir"`. `scripts/trivy-source-scan.sh:16` omits explicit `--secret-config "$root_dir/trivy-secret.yaml"` (unlike `scripts/trivy-fixture-test.sh:19`).
- **Impact**: Scanner I/O/regex errors silently pass the secret check; running `security.sh` from a subdirectory scans only that subtree; fallback scanning misses PKCS#8/EC/PGP private keys and tracked `.pem`/`.key` files when `rg` is absent.
- **Recommendation**: `cd "$root_dir"` in `security.sh`, trap-clean `$output_file`, explicitly fail on `rg`/`grep` exit codes `> 1`, remove unconditional `*.pem`/`*.key` exclusions in `grep`, expand secret regexes (PKCS#8, EC, DSA, PGP, provider tokens), and pass `--secret-config "$root_dir/trivy-secret.yaml"` explicitly in `trivy-source-scan.sh`.

### 67. [MEDIUM] Release and provider evidence verifiers allow duplicate JSON keys, unbounded pre-read / TOCTOU, non-string/whitespace reviewers, 0-byte evidence files, and stale provider evidence

- [x] **Status**: fixed (`scripts/evidence_files.py` gives both evidence checkers strict, size-limited reading, named reviewers, non-empty files and a 90-day limit for provider evidence)
- **Shard**: `24_scripts_all`
- **File**: `scripts/verify_release_evidence.py; scripts/verify_provider_evidence.py` (lines `verify_release_evidence.py:71-97, 109, 139-142; verify_provider_evidence.py:30-35, 53-76, 90-100`)
- **Category**: `Security / Compliance Evidence Integrity`
- **Evidence**: `scripts/verify_release_evidence.py:142` and `scripts/verify_provider_evidence.py:92` call `json.loads` without duplicate-key rejection (unlike `scripts/data-inventory.py:87`, which uses `object_pairs_hook=unique_json`). `verify_release_evidence.py:139` calls `args.manifest.read_bytes()` before checking the 1 MiB limit, and neither script checks `stat.S_ISREG` before reading. `verify_release_evidence.py:71-78` allows open `medium` findings and `accepted_risk` without approver/expiry, and lines 93-97 check only `reviewer != preparer` (not distinct reviewers across independent gates). `verify_provider_evidence.py:30` checks truthiness (`not pack.get("reviewer")`) instead of non-empty stripped strings (same for `expected`/`actual`); line 33 enforces no max-age freshness bound on `completed_at`; lines 72-74 omit `st_size > 0` and have a `stat()`-to-`read_bytes()` TOCTOU; lines 93-100 print `BLOCKED:` messages to stdout instead of stderr.
- **Impact**: Duplicate JSON keys (e.g., duplicate `findings` overwriting an unresolved critical finding), whitespace/non-string reviewer entries, 0-byte evidence files, or multi-year-old provider sandbox packs can pass release/provider evidence gates; unbounded manifest reads or non-regular files can hang/OOM verifiers.
- **Recommendation**: Share `unique_json` (`object_pairs_hook`), verify `stat.S_ISREG` and bounded size before reading, stream SHA-256 with a running byte cap, require `st_size > 0` and non-empty stripped strings, enforce max-age freshness on `provider_evidence.completed_at`, print errors to stderr, and require approver/expiry on `accepted_risk`.

### 68. [MEDIUM] Proxy hook omits x-forwarded-host/proto stripping, untrimmed signing key, and env-check alignment

- [x] **Status**: fixed (`web/src/hooks.server.ts` trims the signing key, strips forwarded host headers and adds missing security headers; the Kubernetes setup now names the visitor address header, and other servers get a startup warning)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/hooks.server.ts` (lines `13-16,61-106,119-123`)
- **Category**: `Security & Auth / Infra & Config`
- **Evidence**: `web/src/hooks.server.ts:69-81` strips `x-forwarded-for`, `x-real-ip`, `cf-connecting-ip`, `true-client-ip`, `forwarded`, and `x-kredit-client-*`, but does not strip `x-forwarded-host` or `x-forwarded-proto`. Line 104 passes `env.FRONTEND_PROXY_SIGNING_KEY` untrimmed to `createHmac`, while `internal/web/server.go:903` calls `strings.TrimSpace(s.config.FrontendProxySigningKey)`. Line 61 (`new URL(event.url.pathname + event.url.search, upstream)`) drops any path prefix on `API_INTERNAL_URL`. Line 13 gates its `ADDRESS_HEADER` warning on `env.NODE_ENV === 'production'`, while `web/src/lib/server/legal-config.ts:12` checks `env.APP_ENV`. Also, commit `57b1778` already added the `ADDRESS_HEADER` warning, so this finding notes that warning-only still signs the proxy's own IP if `ADDRESS_HEADER` is unset behind a reverse proxy.
- **Impact**: A trailing newline/space in `FRONTEND_PROXY_SIGNING_KEY` causes silent HMAC mismatch between SvelteKit and Go, collapsing client IP rate-limiting to the ingress peer. Unstripped `x-forwarded-host`/`x-forwarded-proto` trust browser-supplied values if any upstream handler or middleware reads them. Without `ADDRESS_HEADER` in a proxied Node deployment, signing `event.getClientAddress()` still puts all visitors in a single rate-limit bucket (self-DoS).
- **Recommendation**: Trim `env.FRONTEND_PROXY_SIGNING_KEY` consistently before signing; add `x-forwarded-host` and `x-forwarded-proto` to the stripped header list (and optionally set `x-forwarded-proto` from `event.url.protocol`); re-apply `SECURITY_HEADERS` on `/api/` responses as defense-in-depth if upstream omits any header; align production env checks (`NODE_ENV` vs `APP_ENV`); and consider omitting the `x-kredit-client-*` signature (or failing startup) when `APP_ENV === 'production' && !env.VERCEL && !env.ADDRESS_HEADER`.

### 69. [MEDIUM] DSA admin confirm() always submits and audits draft reward rules on unrelated payout and agent actions

- [x] **Status**: fixed (web/src/lib/components/DSA.svelte sends only the fields each action uses, sends reward rules only for the rules action, and checks the share is 0 to 50)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/DSA.svelte` (lines `227-252,419-434`)
- **Category**: `Financial & Ledger Correctness / Security & Auth`
- **Evidence**: `web/src/lib/components/DSA.svelte:227-248` (`confirm()`) unconditionally builds and sends `rules: { version, enabled, onboarding_kobo: kobo(onboarding), activation_kobo: kobo(activation), threshold_kobo: kobo(threshold), share_bps: Math.round(share * 100), share_months: months, initial_limit: initial }` for every admin action (`agent`, `referral`, `prepare`, `paid`, `cancel`, `rules`). On the server, `internal/referrals/store.go:193` writes `"rules": in.Rules` into `app.audit_events` for all those actions.
- **Impact**: Accidental or draft edits inside the `"Change future referral rewards"` `<details>` panel get permanently recorded in the immutable audit event of unrelated payout/agent/referral decisions, polluting audit evidence. Worse, a temporarily invalid or blank draft amount causes `kobo(...)` to throw and blocks urgent admin actions (e.g., suspending an agent or cancelling a payout), and clearing `share` sends `NaN` serialized as `null`.
- **Recommendation**: Include `rules` in the payload only when `action === 'rules'`, and validate `Number.isFinite(share) && share >= 0 && share <= 50` before computing `Math.round(share * 100)`. Likewise omit unrelated fields (`bank_reference`, `status`, `onboarding_limit`, `blocked`) for actions that do not use them.

### 70. [MEDIUM] FeeAuthorization displays external bank-permission link regardless of authorization state

- [x] **Status**: fixed (`web/src/lib/components/FeeAuthorization.svelte` shows the bank link only while permission is pending, and `internal/billing/authorized.go` no longer returns it otherwise)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/FeeAuthorization.svelte` (lines `180-184`)
- **Category**: `Security & Auth / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/FeeAuthorization.svelte:180-183` renders `<a href={safeURL(item.authorization_url)} target="_blank" rel="noopener noreferrer">Give permission with the bank</a>` whenever `authorization_url` is populated, with no `item.state` guard. `internal/billing/authorized.go:40` selects `authorization_url` unconditionally without clearing it for terminal or paused states.
- **Impact**: If a fee authorization is `cancelled`, `paused`, or already `ready`, users can still be shown an external bank-permission link pointing to an obsolete/cancelled setup URL, inviting unnecessary or conflicting bank authorizations.
- **Recommendation**: Restrict the bank-permission link to states that actually require customer authorization (e.g., `item.state === 'mandate_pending'`), and clear or suppress `authorization_url` server-side when transitioning to `cancelled`, `paused`, or `ready`. Also parse `ceiling` with `parseNaira` from `$lib/money` (lines 122-128) for consistency with comma-formatted amounts and add `maxlength` / `normalizeNigerianPhone` on `email`/`phone` (lines 203-204).

### 71. [MEDIUM] Production API_INTERNAL_URL loopback check is bypassed by IPv6 brackets, 127.0.0.2, 0.0.0.0, and localhost.

- [x] **Status**: fixed (web/src/lib/server/legal-config.ts trims the key and rejects every loopback or unspecified address through the new local-host.ts)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/server/legal-config.ts` (lines `13-15, 27-29`)
- **Category**: `Security & Auth / Config Hardening`
- **Evidence**: Line 27 checks `['localhost', '127.0.0.1', '::1'].includes(apiURL.hostname)`. Verified with Node's `URL`: `new URL('http://[::1]:8080').hostname` returns `'[::1]'` (with brackets), `127.0.0.2` returns `'127.0.0.2'`, `0.0.0.0` returns `'0.0.0.0'`, and `'localhost.'` returns `'localhost.'`. Line 13 checks `env.FRONTEND_PROXY_SIGNING_KEY.length < 32` without `.trim()`.
- **Impact**: Loopback IPv6 (`[::1]`), `127.x.x.x`, `0.0.0.0`, and trailing-dot `localhost.` bypass the production `API_INTERNAL_URL` guard, and a whitespace-only signing key of 32+ spaces passes the production `FRONTEND_PROXY_SIGNING_KEY` check.
- **Recommendation**: Trim `FRONTEND_PROXY_SIGNING_KEY` before checking length (and check trimmed value non-empty), strip IPv6 brackets and trailing dots from `apiURL.hostname`, and reject `localhost`, `::1`, `::`, `0.0.0.0`, and the entire `127.0.0.0/8` range.

### 72. [MEDIUM] applyPageCachePolicy caches dynamic 3xx redirects with public s-maxage/SWR headers

- [x] **Status**: fixed (web/src/lib/server/page-cache.ts makes 302, 303 and 307 redirects private and uncached; permanent redirects stay cacheable)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/server/page-cache.ts` (lines `39-52`)
- **Category**: `Security & Auth / Caching`
- **Evidence**: Line 39-44 marks a response private only when `path === null || PRIVATE_PAGE.test(path) || hasSessionCookie || response.status >= 400 || (method !== 'GET' && method !== 'HEAD') || response.headers.has('set-cookie')`. Status codes `300..399` are not treated as private.
- **Impact**: A dynamic 3xx redirect (e.g., 302/303/307) returned on a public path without `Set-Cookie` or an explicit `Cache-Control` header receives `public, max-age=0, s-maxage=300, stale-while-revalidate=86400`, allowing CDNs to cache temporary or conditional redirects for up to 24 hours stale.
- **Recommendation**: Change `response.status >= 400` to `response.status >= 300` (or explicitly exclude only 301/308 if intended to be cacheable), so dynamic 302/303/307 redirects are never cached publicly by default.

### 73. [MEDIUM] `{#key page.url.pathname}` remounts `<AuthGate>` on every navigation and causes stale/duplicate purchase loads

- [x] **Status**: fixed (web/src/routes/workspace/+layout.svelte no longer remounts AuthGate on each page, which now rechecks the session in the background, and purchases/+layout.svelte loads once per business or record)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/+layout.svelte` (lines `25-39`)
- **Category**: `Performance / State Management`
- **Evidence**: `workspace/+layout.svelte:25` wraps `<AuthGate>` in `{#key page.url.pathname}`, tearing down and remounting `AuthGate` (and `PortalNav`) on every route transition. Meanwhile, line 37 keys `{@render children()}` by `page.url.pathname + page.url.search`. In `purchases/+layout.svelte`, `load()` runs only in `onMount` (lines 111-114), and line 99 calls `goto(..., { replaceState: true })` after canonicalizing `business_id`/`organization`.
- **Impact**: Every navigation inside `/workspace` flashes `"Checking your account…"` and re-fetches `/api/v1/me`. Navigating between `/workspace/purchases?business_id=A` and `?business_id=B` without changing pathname leaves `purchases/+layout.svelte`'s `selected` state stale. Direct purchase links also trigger a child remount and duplicate API fetches (up to 4 sequential round trips for dispute links).
- **Recommendation**: Remove `{#key page.url.pathname}` from around `<AuthGate>` so session verification persists across workspace navigation, make `purchases/+layout.svelte` react to URL search param changes instead of running `load()` only in `onMount`, and preserve the current subpage path in `purchases/+layout.svelte`'s `change()` handler.

### 74. [MEDIUM] Monnify authorization URL allowlist is narrower than backend `safeURL`

- [x] **Status**: fixed (web/src/routes/workspace/purchases/bank-authorization/[reference]/+page.svelte accepts the same Monnify addresses as the Go safeURL check)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/purchases/bank-authorization/[reference]/+page.svelte` (lines `118-129`)
- **Category**: `Bug / Reliability`
- **Evidence**: `bankURL()` restricts `u.hostname` strictly to `'paylink.monnify.com'` or `'sandbox.monnify.com'`. The backend (`internal/providers/monnify/monnify.go:177`) allows `monnify.com` and any `*.monnify.com` subdomain.
- **Impact**: Any valid Monnify authorization link on another `*.monnify.com` host (or apex `monnify.com`) is silently discarded by the UI, stranding the customer on the fallback message telling them to check their email.
- **Recommendation**: Align the client-side hostname allowlist with the backend (`u.hostname === 'monnify.com' || u.hostname.endsWith('.monnify.com')`) while retaining the `https:`, no-userinfo, and no-custom-port checks.

### 75. [MEDIUM] Version-keyed `MutationIntent`, stale error overwrite, and uncancelled `load()` in bank authorization

- [x] **Status**: fixed (The bank-authorization page keeps one retry key across versions, cancels old reads, and does not show a lost reply as a failure once the bank has the request)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/purchases/bank-authorization/[reference]/+page.svelte` (lines `80-115`)
- **Category**: `Bug / Concurrency & Idempotency`
- **Evidence**: In `submit()`, `new MutationIntent('bank-authorization-' + (enrollment?.version ?? 0), path)` is not scoped by user ID and varies its storage key by `enrollment.version`. On error (lines 109-114), `await load()` refreshes `enrollment` and `mandate`, and then `error = message` unconditionally overwrites the UI banner even if `load()` returned `STARTED` or `CONFIRMED`. `load()` also has no `LatestRequest` / `AbortController` cancellation on unmount.
- **Impact**: If `load()` reveals `DRAFT` with a new `version`, a retry generates a new idempotency storage key instead of reusing the unresolved intent. If `load()` shows the bank response actually succeeded (`STARTED`/`CONFIRMED`), the buyer still sees the stale failure alert. Unmount during `load()` can trigger state updates on a torn-down component.
- **Recommendation**: Scope `MutationIntent` by `${account.userID}` and reference path (not `enrollment.version`), avoid displaying the stale failure alert when `load()` confirms transition to `STARTED`/`CONFIRMED`/`ACTIVE`, and wrap `load()` in `LatestRequest` with unmount cleanup.

### 76. [MEDIUM] CSP missing explicit object-src/frame-src/worker-src and vercel.json omits static-asset security headers

- [x] **Status**: fixed (web/svelte.config.js sets object-src, frame-src and worker-src and allows websockets only in development; web/vercel.json adds security headers to static files (COOP and CORP left out so share images can still be embedded))
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/svelte.config.js` (lines `14-26`)
- **Category**: `Infra & Config / Security & Auth`
- **Evidence**: `web/svelte.config.js:14-26` omits explicit `'object-src': ['none']`, `'frame-src': ['none']`, and `'worker-src': ['self']` directives, and evaluates `process.env.NODE_ENV === 'production'` at config-load time (evaluating `svelte.config.js` directly when `NODE_ENV` is unset yields `connect-src: ['self', 'ws:', 'wss:']`; current `web/build` verified as `['self']`). `web/vercel.json:1-6` configures no `headers` block for static assets served directly outside `hooks.server.ts`.
- **Impact**: Static assets served directly on Vercel/CDN (including HTML files in `web/static/`, SVGs, fonts, and manifest) bypass `hooks.server.ts` security headers (`X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy`, `HSTS`). Omitting explicit `object-src 'none'` / `frame-src 'none'` weakens CSP defense-in-depth, and relying on ambient `NODE_ENV` at config-load time makes `connect-src` fragile outside `vite build`.
- **Recommendation**: Add `'object-src': ['none']`, `'frame-src': ['none']`, and `'worker-src': ['self']` explicitly to `kit.csp.directives`. Gate `ws:`/`wss:` on an explicit dev-server check (`process.env.NODE_ENV === 'development'` or Vite dev detection rather than `!== 'production'`). Add security headers to `web/vercel.json` covering static responses (matching `SECURITY_HEADERS` in `hooks.server.ts`).

### 77. [LOW] provider-simulator lacks production refusal, context-aware timeout sleep, and strict scenario/ID hygiene

- [x] **Status**: fixed (`cmd/provider-simulator/main.go` refuses APP_ENV=production or staging)
- **Shard**: `01_cmd_all`
- **File**: `cmd/provider-simulator/main.go` (lines `35-39, 83-84, 120, 183, 200, 361, 395-398`)
- **Category**: `Security & Reliability / Dev Tooling`
- **Evidence**: cmd/provider-simulator/main.go:35-39 has no `APP_ENV=production` refusal guard and no graceful shutdown. `scenario()` (line 361) calls `time.Sleep(1500 * time.Millisecond)` ignoring `r.Context().Done()`. `createVerification` (line 83) hashes `fmt.Sprint(input)` instead of canonical JSON; lines 84 and 120 accept arbitrary unvalidated scenario strings as `state`; `restoreMandate` (line 183) derives IDs from `RFC3339Nano` without idempotency keys; `createCollection`/`createMandate` check `== ""` without trimming whitespace; `runSelfHealthcheck` (lines 395-398, same in cmd/worker/main.go:286-289) rewrites only leading `:` addresses.
- **Impact**: If accidentally launched with `APP_ENV=production`, the simulator binds all interfaces (`:8090`) and serves mock responses; cancelled timeout requests keep goroutines blocked for 1.5s; and subtle ID/scenario edge cases weaken contract-test fidelity.
- **Recommendation**: Refuse startup when `APP_ENV=production`, add `signal.NotifyContext` shutdown, replace `time.Sleep` with a context-aware timer, serialize verification inputs via `json.Marshal` for `stableID`, allowlist verification/mandate scenarios, trim IDs/references, and use `net.SplitHostPort` in self-healthcheck helpers.

### 78. [LOW] Literal development database passwords in historical audit markdown

- [x] **Status**: fixed (replaced literal development passwords in `docs/audits/kredit-platform-audit-2026-09-15.md` with `<PASSWORD>`/`<APP_PASSWORD>`/`<WORKER_PASSWORD>`/`<BACKUP_PASSWORD>` placeholders)
- **Shard**: `26_docs_historical_audits`
- **File**: `docs/audits/kredit-platform-audit-2026-09-15.md` (lines `267-270`)
- **Category**: `Docs & Credential Hygiene`
- **Evidence**: docs/audits/kredit-platform-audit-2026-09-15.md:267-270 contains literal local PostgreSQL DSNs with passwords (`postgres://kredit:kredit@127.0.0.1:5432/kredit?sslmode=disable`, `kredit-app-development-only`, `kredit-worker-development-only`). While development-only, static credential strings in markdown trigger secret scanners and encourage copy-paste into real environments.
- **Impact**: Creates false-positive/noise in secret scanning and normalizes literal passwords in documentation.
- **Recommendation**: Replace literal development passwords in historical runbooks/audits with `<PASSWORD>` placeholders where feasible, or keep them explicitly allowlisted only if historical immutability is required.

### 79. [LOW] Context propagation, SessionFromToken TOCTOU, overwritten verified_at, and Nigerian phone normalization edge cases

- [x] **Status**: partially fixed (`internal/auth/store.go` `NormalizePhone` now canonicalizes `00234...` and `+2340...` Nigerian formats to `+234...`; context threading through `auth.Service` deferred)
- **Shard**: `09_internal_auth_access_tenancy`
- **File**: `internal/auth/postgres.go` (lines `26-41,317,363-412,518,546,585,616`)
- **Category**: `Correctness, Context Propagation & Phone Normalization`
- **Evidence**: (1) auth.Service (internal/auth/postgres.go:26-41) and organizations.Service (internal/organizations/store.go:65-75) omit context.Context on most methods; auth.PostgresStore allocates context.WithTimeout(context.Background(), 15*time.Second), ignoring caller cancellation and trace propagation. (2) SessionFromToken (postgres.go:363-412) runs app.session_by_token_hash outside a transaction and then opens a second transaction to read mfa_verified_at/call touch_session without re-checking revoked_at, expires_at, or user status (brief TOCTOU + extra round-trip per request). (3) VerifyTOTP and StepUpSession (postgres.go:546, 616; store.go:404-435) overwrite mfa_methods.verified_at on every use instead of preserving original enrollment time. (4) app.mfa_methods queries use ORDER BY created_at DESC LIMIT 1 (postgres.go:518, 585) without an id DESC tie-breaker. (5) verifyOTP hardcodes 30*24*time.Hour (postgres.go:317) instead of sessionAbsoluteLifetime. (6) NormalizePhone (internal/auth/store.go:505-521) leaves Nigerian IDD format "002348012345678" and trunk-zero format "+23408012345678" unnormalized (distinct from "+2348012345678"). (7) auth/store.go:565-571 (newID) falls back to time.Now().String() on rand.Read error.
- **Impact**: Disconnected HTTP clients continue holding DB connections; concurrent revocation has a narrow TOCTOU window and every authenticated request pays an extra SQL round-trip; original MFA enrollment timestamp is lost; Nigerian users dialing 00234... or +2340... can split trade history across duplicate accounts; wall-clock ID fallback degrades entropy on failure.
- **Recommendation**: Thread context.Context through auth.Service and organizations.Service; extend app.session_by_token_hash to return mfa_verified_at and re-verify session status inside the refresh transaction; use COALESCE(verified_at, $2); add , id DESC ordering; reuse sessionAbsoluteLifetime; handle 00234 and +2340 prefixes in NormalizePhone and add fuzz seeds; fail closed on rand.Read errors.

### 80. [LOW] In-memory buyers Store uses weak randomID fallback and diverges from PostgresStore semantics

- [x] **Status**: fixed (`internal/buyers/store.go` panics on crypto/rand failure in `randomID()` instead of timestamp fallback)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/store.go` (lines `225-242, 353-364, 507, 576-577, 625-631`)
- **Category**: `Security & Auth / Test Fidelity`
- **Evidence**: In internal/buyers/store.go: `randomID()` (lines 625-631) falls back to `hex.EncodeToString([]byte(time.Now().String()))[:32]` if `crypto/rand` fails; `ListCustomers` (lines 225-242) matches `business.OwnerUserID == invitation.AcceptedByUserID` in random map order instead of recording the accepted business ID; `bankAccounts` (lines 507, 576-577) is keyed by `userID` rather than owner business/person; `InvitationTarget` (lines 353-364) omits the `lookupAttempts` check enforced in `Preview`; and `Accept` sets `person.Status = "invited"` (instead of `"pending_verification"` in postgres.go).
- **Impact**: Weak timestamp fallback on CSPRNG error is unsafe practice; development/test behavior diverges from PostgreSQL on multi-business accounts, customer lists, bank-account scoping, and lookup throttling.
- **Recommendation**: Panic or return an error if `crypto/rand.Read` fails, record `acceptedBusinessID` on `invitationRecord`, filter `bankAccounts` by `person.ID`/`business.ID`, enforce `lookupAttempts` in `InvitationTarget`, and align initial `person.Status` to `"pending_verification"`.

### 81. [LOW] NUL-delimited byKey map key can collide in-memory and its test passes for the wrong reason

- [x] **Status**: partially fixed (`internal/collections/engine.go` uses length-prefixed collision-free `byKey` format instead of NUL delimiter)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/engine.go` (lines `357-362`)
- **Category**: `Security / Idempotency & Test Correctness`
- **Evidence**: e.byKey keys entries by obligationID + '\x00' + idempotencyKey (engine.go:357, postgres.go:288,295) without rejecting '\x00' in obligationID or idempotencyKey (mitigated in PostgresEngine by UUID obligation IDs and per-obligation snapshots, but reachable in the in-memory Engine). Moreover, TestCollectionRejectsKeyReuseForAnotherObligation (engine_test.go:60-68) passes only because testEngine's snapshot closure ignores the obligation ID and returns obl-1 with OutstandingKobo==0 (triggering no_outstanding_balance), never exercising the out.ObligationID != obligationID guard at engine.go:360.
- **Impact**: In-memory Engine allows delimiter collision when keys contain NUL bytes, and the regression test provides false confidence for cross-obligation idempotency isolation.
- **Recommendation**: Replace the string concatenation key with a typed struct map key (struct{ obligationID, key string }), reject control characters including '\x00' in idempotencyKey, and fix TestCollectionRejectsKeyReuseForAnotherObligation to use a per-obligation snapshot map.

### 82. [LOW] MockProvider.VerifyWebhook fails open on empty secret and uses collision-prone UnixNano IDs

- [x] **Status**: fixed (`internal/collections/provider.go` fails closed in `MockProvider.VerifyWebhook` on empty secret or signature)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/provider.go` (lines `189-192, 223-229`)
- **Category**: `Security / Fail-Open Default`
- **Evidence**: MockProvider.VerifyWebhook (provider.go:223-229) returns event.Signature=='' when len(p.secret)==0. MockProvider.Submit (:189,192) builds IDs with fmt.Sprint(p.now().UnixNano()), which can collide under coarse or fixed clocks.
- **Impact**: If a dev/staging caller accidentally passes an empty secret to NewMockProvider, unsigned webhooks pass verification (fail-open). Fast or fixed clocks in tests/dev produce duplicate ProviderCollectionIDs across distinct attempts.
- **Recommendation**: Return false in MockProvider.VerifyWebhook when len(p.secret)==0 and append a mutex-guarded monotonic counter to generated mock collection IDs.

### 83. [LOW] NewWebhookProvider permits plaintext HTTP endpoints and VerifyWebhook lacks empty-secret guard

- [x] **Status**: partially fixed (`internal/collections/webhook_provider.go` rejects plaintext HTTP endpoints outside loopback)
- **Shard**: `05_internal_collections`
- **File**: `internal/collections/webhook_provider.go` (lines `29-37, 108-110`)
- **Category**: `Security & Transport Hardening`
- **Evidence**: NewWebhookProvider (webhook_provider.go:31) accepts both https and plaintext http connector URLs, even though request (:122) sends Authorization: Bearer <token>, buyer IDs, mandate references, and debit instructions (only production config.validateProductionURL enforces https). VerifyWebhook (:108-110) checks event.Signature!='' without verifying p.secret!=''.
- **Impact**: Non-production or direct callers can transmit bearer credentials and financial instructions over plaintext HTTP; a struct-literal WebhookProvider with an empty secret verifies HMACs keyed with ''.
- **Recommendation**: Require https in NewWebhookProvider (providing an explicit test-only option/constructor for httptest servers), consider private/link-local/metadata IP blocking via DialContext if URLs can ever be admin-configured, and add p.secret!='' to VerifyWebhook.

### 84. [LOW] documents.Store uses a local timestamp-fallback ID generator and lacks a timeout in CreateUpload

- [x] **Status**: fixed (`internal/documents/store.go` now uses `identifier.New()` and bounds `CreateUpload` with a 30s `context.WithTimeout` matching `Add`)
- **Shard**: `13_internal_comms_docs_misc`
- **File**: `internal/documents/store.go` (lines `170-223,454-464`)
- **Category**: `Crypto & Reliability`
- **Evidence**: newID() (lines 454-464) falls back to fmt.Sprintf("00000000-0000-4000-8000-%012d", time.Now().UnixNano()%1_000_000_000_000) if rand.Read returns an error, whereas internal/identifier/id.go panics instead of issuing predictable IDs. CreateUpload (lines 170-223) also omits context.WithTimeout around DB quota insertion and URL signing, unlike Add and completeUpload.
- **Impact**: Maintaining a separate ID generator with a timestamp fallback risks predictable document/object keys if entropy fails and diverges from the platform's UUIDv7 standard; CreateUpload can also hang indefinitely if the caller passes an unbounded context during DB/S3 stalls.
- **Recommendation**: Replace documents.newID() with identifier.New(), and bound CreateUpload with a context.WithTimeout matching Add and completeUpload.

### 85. [LOW] Orders beginTx trusts explicit actor/org inputs when TenantContext is missing

- [x] **Status**: fixed (`internal/orders/orders.go` `beginTx` and `MemoryStore.ApproveCreditNote` now fail closed returning `ErrAuthority` when `db.TenantFromContext(ctx)` is missing or mismatched; updated `internal/orders/orders_test.go`)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/orders/orders.go` (lines `280-283, 326-341`)
- **Category**: `security_authz`
- **Evidence**: In internal/orders/orders.go:326-341, `beginTx` fills `identity.UserID` / `identity.OrganizationID` from caller-supplied `explicitUser` / `explicitOrg` whenever `db.TenantFromContext(ctx)` is empty. In `MemoryStore.ApproveCreditNote` (line 280), tenant/reviewer matching is skipped whenever `db.TenantFromContext(ctx)` returns `!ok`.
- **Impact**: Direct/internal callers that pass an unscoped context bypass the tenant-context invariant and can execute order writes under arbitrary actor/org IDs (mitigated on HTTP endpoints by middleware, though inconsistent with the repository's fail-closed contract).
- **Recommendation**: Require `db.TenantFromContext(ctx)` to be present in `beginTx` (returning `ErrAuthority` when missing) and assert equality against any explicit input actor/org IDs; fail closed similarly in `MemoryStore.ApproveCreditNote` when tenant context is required.

### 86. [LOW] GrantRole overwrites active role provenance and RevokeRole counts inactive admin users

- [x] **Status**: partially fixed (`internal/platformops/store.go` filters expired assignments in `RevokeRole`)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformops/store.go` (lines `506-560`)
- **Category**: `security_auditability`
- **Evidence**: GrantRole (lines 506-514) uses ON CONFLICT(user_id,role) WHERE revoked_at IS NULL DO UPDATE to overwrite reason, expires_at, granted_by, and granted_at in place. RevokeRole (line 554) counts active platform_admin assignments without joining app.users WHERE status='active'.
- **Impact**: In-place upsert discards prior grant provenance inside app.platform_role_assignments (leaving only the HTTP handler's audit log), and suspended/closed users with unrevoked platform_admin rows can allow the last active platform_admin to self-revoke.
- **Recommendation**: Append a new row (revoking the superseded row) or record an immutable role-change event row inside the transaction, and join app.users u ON u.id=user_id WHERE u.status='active' in RevokeRole's self-revocation check.

### 87. [LOW] SetGovernance lacks optimistic concurrency control and in-transaction owner authority lock

- [x] **Status**: partially fixed (`internal/platformsettings/store.go` calls `access.LockPlatformAuthority(ctx, tx, actorID, access.PermissionPlatformOwner)` inside `SetGovernance`)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformsettings/store.go` (lines `403-455`)
- **Category**: `security_authz`
- **Evidence**: SetGovernance (lines 403-455) takes no expectedVersion (last-write-win on concurrent toggles) and does not call access.LockPlatformAuthority(ctx, tx, actorID, access.PermissionPlatformOwner) inside the transaction, relying solely on the HTTP handler's pre-check.
- **Impact**: Concurrent governance updates can silently overwrite each other, and a future internal caller or mid-request owner revocation could flip between delegated_team and solo_owner without atomic in-transaction authorization verification.
- **Recommendation**: Require LockPlatformAuthority(..., PermissionPlatformOwner) inside SetGovernance's transaction and add an optimistic concurrency version check on app.platform_governance.

### 88. [LOW] bankdebit enrollment validation, ignored json.Marshal errors, AAD delimiter, and error-path return hygiene

- [x] **Status**: partially fixed (`internal/providers/bankdebit/enrollment.go` trims Name/Address/Email and propagates `json.Marshal` errors in `Create`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/bankdebit/enrollment.go` (lines `55-61, 114, 122, 162, 191, 196, 219`)
- **Category**: `Security & Data Hygiene`
- **Evidence**: (1) Details.Validate (line 57) checks UTF-8 byte lengths without trimming whitespace ("  " passes Name, "     " passes Address), lacks an email max length, and recompiles 3 regexes per call. (2) Create (line 114), Begin (line 196), and Confirm (line 219) ignore json.Marshal errors; if time.Time is out of RFC3339 year range, Begin encrypts "" and platformsettings.Encryptor.Encrypt returns "", nil. (3) Create (line 122) concatenates in.Reference into AuthorizationURL without validating path/query chars. (4) read (line 162) uses unescaped ":" in AAD "bank-debit:"+provider+":"+ref and silently leaves Details empty when cipher == "". (5) Begin (line 191) returns populated v on ownership/state error.
- **Impact**: Minor defense-in-depth, validation, and data-integrity weaknesses around encrypted bank-detail enrollment state.
- **Recommendation**: Trim and validate rune counts + package-level regexes + email bounds in Details.Validate; propagate json.Marshal errors; validate in.Reference before building AuthorizationURL; length-prefix or disallow ":" in AAD components; require non-empty cipher for STARTED/CONFIRMED states; and return Enrollment{} on Begin authorization errors.

### 89. [LOW] bankdebit recovery clock-skew cooldown check, PII retention on not_created reset, and non-transactional audit

- [x] **Status**: partially fixed (`internal/providers/bankdebit/recovery.go` now checks the 2-minute cooldown in SQL, uses rune counts for `reason`, and returns `json.Marshal` errors; clearing `details_ciphertext` and adding transactional `audit_events` still pending schema review)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/bankdebit/recovery.go` (lines `23, 67, 73, 95-102`)
- **Category**: `Reliability & Auditability`
- **Evidence**: Review (line 67) compares Go wall clock time.Since(started) against PostgreSQL updated_at instead of evaluating updated_at <= now() - interval '2 minutes' in SQL. Resolve (line 73) checks byte length of reason instead of rune count, leaves details_ciphertext populated after resetting state to DRAFT on action=="not_created" (lines 95-102), ignores json.Marshal error (line 101), and overwrites reviewed_by/review_note in place (while mandate_recovery_handlers.go:70 writes the audit log outside the transaction). Pending (line 23) also calls set_config redundantly.
- **Impact**: App/DB clock skew can shorten or lengthen the 2-minute cooldown; abandoned DRAFT rows retain encrypted bank details unnecessarily; and operator recovery decisions lack transactional immutable audit history.
- **Recommendation**: Check updated_at <= now() - interval '2 minutes' in SQL, use rune counts for reason, clear details_ciphertext on not_created resets, handle json.Marshal errors, and write an immutable audit_events row inside the Resolve transaction.

### 90. [LOW] Flutterwave consent-transfer validation, hardcoded expiry, empty-secret guard, and regex recompile

- [x] **Status**: partially fixed (`internal/providers/flutterwave/flutterwave.go` rejects empty secret/verif-hash in `VerifyWebhook` and `ParseNotice`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/flutterwave/flutterwave.go` (lines `125-128, 307-315, 332-336`)
- **Category**: `Security & Input Validation`
- **Evidence**: (1) CompleteEnrollment (line 125) validates len(data.Consent.AccountNumber) != 10 without checking all ASCII digits and allows empty data.Consent.AccountName; line 128 hardcodes ExpiresAt to time.Now().Add(10*time.Minute) rather than provider metadata. (2) ParseNotice (line 315) relies on New enforcing len(webhook)>=32 and lacks an explicit c.webhookSecret != "" guard (unlike mono.VerifySecret), and charge.completed (lines 332-336) does not filter for kredit- prefix on shared accounts. (3) LocalReference (line 307) recompiles regexp.MustCompile per call.
- **Impact**: Incomplete consent-transfer display validation, hardcoded expiry display, webhook misconfiguration fragility for zero-value clients, and potential queue noise on shared accounts.
- **Recommendation**: Validate 10 ASCII digits and non-empty AccountName for ConsentTransfer, populate ExpiresAt from provider data if returned, guard c.webhookSecret != "" in ParseNotice, hoist the hex32 regex to a package var, and confirm whether charge.completed should filter for kredit- references on shared accounts.

### 91. [LOW] Monnify safeURL port/host strictness, HMAC-before-size check, regex recompile, and unconditional retries on FAILED

- [x] **Status**: partially fixed (`internal/providers/monnify/monnify.go` checks payload size and empty secret before HMAC in `ParseNotice` and `VerifyWebhook`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/monnify/monnify.go` (lines `175-180, 352-358, 372-384`)
- **Category**: `Security & Reliability`
- **Evidence**: (1) safeURL (lines 175-180) does not lowercase u.Hostname(), does not restrict port (allows non-443 ports like :8443), and allows bare monnify.com or any *.monnify.com subdomain. (2) ParseNotice (lines 378-383) computes HMAC-SHA512 over raw before checking len(raw) > 1<<20 or hex-decode errors. (3) LocalReference (line 373) recompiles regexp.MustCompile per call. (4) GetByReference (lines 352-358) marks every FAILED debit Retryable: true (documented trade-off because Monnify omits decline reasons, though closed/frozen accounts can incur repeated decline fees). (5) GetMandate/Submit/GetByReference status checks are case-sensitive.
- **Impact**: Broader-than-needed hosted redirect host/port policy, wasted HMAC work on oversized direct inputs, unnecessary regex compilation, and potential retry/fee waste on permanent Monnify failures.
- **Recommendation**: Tighten safeURL to lowercase exact hosted checkout host(s) with port empty or "443"; check len(raw) <= 1<<20 and hex signature decoding before hashing in ParseNotice; hoist the hex32 regex to a package var; normalize status casing; and consider surfacing Monnify failure reasons or tighter retry caps when available.

### 92. [LOW] Missing log/format redaction on sensitive CustomerInput (BVN) and masked-BVN fallback gap

- [x] **Status**: partially fixed (`internal/providers/mono/customer.go` adds `String()`/`GoString()` redaction on `CustomerInput`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/customer.go` (lines `15-23, 77-80`)
- **Category**: `Security & Privacy`
- **Evidence**: CustomerInput holds raw BVN with json:"bvn" and no String()/GoString()/LogValue() redaction (unlike Enrollment.Details which is json:"-" yet also lacks String/LogValue redaction). CustomerIdentity (lines 77-80) also skips falling back to IdentificationNo if out.Data.BVN is non-empty and masked.
- **Impact**: Any accidental fmt %+v or slog logging of CustomerInput can expose raw BVNs in logs/traces; masked BVN fields block recovery even when IdentificationNo holds the unmasked value.
- **Recommendation**: Implement String(), GoString(), and slog.LogValuer redactors on mono.CustomerInput and bankdebit.Details to mask BVN, account numbers, email, phone, and address, and consider checking bvnPattern.MatchString(out.Data.BVN) before falling back to IdentificationNo.

### 93. [LOW] Mono ParseWebhook skips validReference check on event_id and drops outer event_id when unwrapping root.Data

- [x] **Status**: partially fixed (`internal/providers/mono/webhook.go` validates explicit `event_id` with `validReference`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/mono/webhook.go` (lines `46-48, 62-67`)
- **Category**: `Security & Input Validation`
- **Evidence**: ParseWebhook checks only len(event.ID) > 256 (line 65) without validating event.ID with validReference (whitespace-only or control-char IDs pass). When root.Event == "" (lines 46-48), replacing normalized with root.Data drops any outer event_id, falling back to sha256(raw).
- **Impact**: Malformed event_id values containing whitespace/control characters enter the webhook inbox, and whitespace variations in payloads without event_id produce distinct fallback EventIDs.
- **Recommendation**: Validate supplied event.ID with validReference (trimming or rejecting whitespace/control chars), preserve outer event_id when unwrapping root.Data, and consider canonicalizing JSON when hashing fallback EventIDs.

### 94. [LOW] Paystack CancelMandate metadata, webhook pre-check/refund filtering, and URL validation hardening

- [x] **Status**: partially fixed (`internal/providers/paystack/paystack.go` rejects empty `c.secret` in `VerifyWebhook`)
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/paystack/paystack.go` (lines `39, 113-119, 152-160, 232, 262-265, 287`)
- **Category**: `Security & Reliability`
- **Evidence**: (1) CancelMandate (line 152-160) omits ProviderAdapter: "paystack" on the returned Mandate and does not re-verify deactivation via GetMandate (unlike Flutterwave and Monnify). (2) ParseWebhook (lines 262-265) computes HMAC-SHA512 before checking len(raw) > 1<<20 or hex-decode errors, and strings.HasPrefix(event.Event, "refund.") (line 287) matches refund.failed/refund.pending (triggering dispute review flags on failed refunds). (3) New (line 39) checks u.Host == "" instead of u.Hostname() == "" and omits u.Fragment == "". (4) hostedAuthorizationURL (lines 113-119) permits bare paystack.com and arbitrary *.paystack.com subdomains rather than exact documented checkout/link hosts. (5) GetByReference (line 232) treats "abandoned" as final ProviderFailed without checking if direct-debit charges ever transition out of "abandoned".
- **Impact**: Minor inconsistencies in return metadata, webhook pre-check ordering, noisy dispute flags on failed refunds, overly broad redirect host/callback checks, and potential premature finality on "abandoned".
- **Recommendation**: Set ProviderAdapter: "paystack" and verify deactivation in CancelMandate; check len(raw) and hex signature before computing HMAC and narrow refund. event matching to processed/created states (or verify via API without flagging failures); validate u.Hostname() != "" and u.Fragment == ""; restrict hostedAuthorizationURL to explicit hosts (link.paystack.co, checkout.paystack.com, link.paystack.com); and confirm Paystack's "abandoned" semantics for direct debit.

### 95. [LOW] ConnectionIdentity depends on mutable API secret keys across all four providers

- [ ] **Status**: pending fix
- **Shard**: `06_internal_providers`
- **File**: `internal/providers/paystack/settlement.go` (lines `20-24`)
- **Category**: `Reliability & Operations`
- **Evidence**: ConnectionIdentity computes HMAC(c.secret, "kredit-settlement-account:"+c.endpoint) (and monnify includes c.key+c.contract; mono uses c.baseURL). Rotating a provider API secret key changes ConnectionIdentity even though the underlying merchant account is unchanged.
- **Impact**: Routine API key rotation invalidates frozen SettlementRoute.Connection comparisons on Mono (mono/mono.go:244) and breaks settlement registration continuity across all four providers (flutterwave/settlement.go:12, monnify/settlement.go:12, mono/settlement.go:34, paystack/settlement.go:20).
- **Recommendation**: Derive ConnectionIdentity from a stable merchant/account identifier (or store an explicit account identity key / support a previous-key grace list during rotation) instead of tying identity solely to mutable API credentials.

### 96. [LOW] nativeBankWebhook does not return 413 on oversize body; buyerBankEnrollment checks CSRF only for POST

- [x] **Status**: fixed (`internal/web/bank_authorization_handlers.go` returns 413 on oversize >1 MiB webhook body)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/bank_authorization_handlers.go` (lines `23,93-102`)
- **Category**: `Security & Auth`
- **Evidence**: nativeBankWebhook (internal/web/bank_authorization_handlers.go:93-102) reads (1<<20)+1 bytes to detect oversize bodies but never checks len(raw) > 1<<20 before calling client.ParseNotice (which returns 401 invalid_event instead of 413). buyerBankEnrollment (line 23) enforces requireCSRF only when r.Method == "POST" rather than for all non-safe methods.
- **Impact**: Oversize webhook bodies return 401 instead of 413 (potentially triggering unnecessary provider retries/alerts on auth failure), and future non-GET/HEAD methods added to buyerBankEnrollment would skip CSRF protection.
- **Recommendation**: Reject len(raw) > 1<<20 with HTTP 413 before calling ParseNotice, and check r.Method != http.MethodGet && r.Method != http.MethodHead for CSRF.

### 97. [LOW] collectionWebhook leaks full Attempt object and retryCollection omits requireSupplierReady

- [x] **Status**: partially fixed (`internal/web/credit_collection_handlers.go` returns only `attempt_id`, `state`, `reconciliation_required` from `collectionWebhook`)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/credit_collection_handlers.go` (lines `90-152`)
- **Category**: `Security & Auth / Reliability`
- **Evidence**: In internal/web/credit_collection_handlers.go:140-152, collectionWebhook returns the full internal collections.Attempt struct in the 202 JSON response to the external webhook caller. At lines 90-114, retryCollection does not call s.requireSupplierReady (unlike startCollection at line 42; note runtime.go:899 still disables CollectionEnabled when readiness lapses, mitigating actual debit execution).
- **Impact**: Echoes internal attempt metadata (obligation ID, internal state, amounts, failure details) back to external webhook senders unnecessarily, and produces inconsistent readiness errors/UX between startCollection and retryCollection.
- **Recommendation**: Return only {"received": true, "reconciliation_required": true} from collectionWebhook, and call s.requireSupplierReady in retryCollection for parity with startCollection.

### 98. [LOW] Ignored/rejected API input fields, chunked empty-body handling, unthrottled verification refresh, and 365-day receipt links

- [x] **Status**: partially fixed (`internal/web/credit_handlers.go` `authorizeCreditMandate` now accepts `io.EOF` for empty chunked request bodies; unused input fields & receipt TTL follow-up tracked)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/credit_dispute_handlers.go` (lines `36,66,200-236`)
- **Category**: `API Contract & Security Hygiene`
- **Evidence**: openDispute/openBuyerDispute (internal/web/credit_dispute_handlers.go:36,66) accept in.CollectionEffect even though disputes.PostgresStore.Open (internal/disputes/postgres.go:68) hardcodes EffectContestedOnly. writeOffObligation (credit_dispute_handlers.go:200-236) accepts in.ApprovedBy even though operations.PostgresStore.adjust (internal/operations/postgres.go:54) always rejects non-empty approvedBy (and adjust uses context.Background()). authorizeCreditMandate (credit_handlers.go:451-470) checks r.ContentLength != 0, rejecting empty chunked bodies (ContentLength == -1). recordPayment (credit_payment_handlers.go:66) issues a 365-day unauthenticated public receipt link with no revocation mechanism. refreshBuyerVerification (buyer_handlers.go:180) has no per-business cooldown for external KYB/identity provider calls. Buyer-side credit handlers (credit_handlers.go:518,539,565) log empty orgID in auditCredit, dropping supplier-side audit correlation.
- **Impact**: Misleading API contracts cause valid-looking client requests (with CollectionEffect or ApprovedBy) to be silently ignored or rejected. Empty chunked requests fail unnecessarily. Long-lived unrevocable receipt URLs increase accidental disclosure exposure, and unthrottled verification refreshes can burn paid provider quota.
- **Recommendation**: Remove or explicitly reject unused CollectionEffect and ApprovedBy request fields, pass request context into operations.adjust, accept io.EOF for empty bodies in authorizeCreditMandate, add a per-business cooldown on refreshBuyerVerification, shorten or make revocable public receipt tokens, and clarify/fix supplier audit orgID linkage on buyer actions.

### 99. [LOW] Missing platform audit events, missing UUID validation, and silent CSV truncation

- [x] **Status**: partially fixed (`internal/web/customer_registration_recovery.go` now validates `attemptID` as a UUID returning `400`; `internal/web/admin_workflow_handlers.go` sets `X-Truncated: true` when CSV exceeds 100 rows and neutralizes leading `|` and `%`)
- **Shard**: `02_internal_web_core`
- **File**: `internal/web/customer_registration_recovery.go` (lines `23-67,106-182`)
- **Category**: `Security & Auth / Auditability`
- **Evidence**: listCustomerRegistrations (internal/web/customer_registration_recovery.go:23-67), adminChanges (internal/web/admin_workflow_handlers.go:265-284), and financialReviews (internal/web/financial_review_handlers.go:10-25) omit s.auditPlatformRead. resolveCustomerRegistration (customer_registration_recovery.go:68-182) updates app.customer_registration_attempts without inserting an immutable app.audit_events record, switches app.current_user_id to the buyer mid-transaction (lines 151-168), and ignores pathID error/UUID parsing (line 110, producing 503 instead of 400). adminHistory CSV export (admin_workflow_handlers.go:337-350) silently drops row 101 from LIMIT 101 without a truncation header and omits '|' from CSV formula neutralization.
- **Impact**: Gaps in read/write audit coverage for sensitive platform operations, misleading 503 on malformed UUID path params, buyer-attributed GUC context during operator transactions, silent CSV truncation at 100 rows, and incomplete CSV formula-injection neutralization.
- **Recommendation**: Add auditPlatformRead calls to platform read handlers and an append-only app.audit_events entry in resolveCustomerRegistration. Validate UUID format in a pathUUID helper returning 400. Add an X-Truncated header on capped CSV exports and also neutralize leading '|' and '%' characters.

### 100. [LOW] Orphaned identity uploads on attach failure, restore copy validation bug, unbounded rollback context, and misaligned receipt endpoint

- [x] **Status**: partially fixed (`internal/web/website_content_handlers.go` skips `ValidateWebsitePageCopy` on `restore`; `internal/web/mono_handlers.go` bounds `completionTx.Rollback` with a 5s timeout)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/native_identity_documents.go` (lines `49-58`)
- **Category**: `Reliability & API Correctness`
- **Evidence**: Four localized defects: (1) internal/web/native_identity_documents.go:49-57 writes uploaded identity evidence to object storage and app.documents before calling native.AttachEvidence(ctx, id, doc.ID), leaving orphaned files if attachment fails; (2) internal/web/website_content_handlers.go:133 runs ValidateWebsitePageCopy(page, in.Copy) unconditionally even when in.Action=='restore' (line 156), where in.Copy is ignored; (3) internal/web/mono_handlers.go:276 defers completionTx.Rollback(context.Background()) without a timeout; (4) internal/web/notification_receipt_handlers.go:104-119 performs no timestamp/replay check on generic X-Notification-Signature callbacks (which are no-ops) and would validate Meta WhatsApp callbacks against config.Token instead of WebhookSecret if posted to /webhooks/notifications/whatsapp.
- **Impact**: Failed identity evidence attachments orphan PII files in object storage; valid website restore requests can be rejected because of an unused copy payload; stalled DB rollbacks could linger without a deadline; and the generic notification receipt endpoint can mislead operators into treating a no-op/misaligned route as active confirmation.
- **Recommendation**: Validate attachability/state under lock before uploading in nativeIdentityDocument (or mark unattached uploads for cleanup); skip ValidateWebsitePageCopy when in.Action=='restore' in website_content_handlers.go:133; bound completionTx.Rollback with a short timeout context in mono_handlers.go:276; and reject Meta WhatsApp posts on /webhooks/notifications/whatsapp with 400 pointing to /webhooks/meta while adding timestamp validation or disabling no-op connector callbacks in notification_receipt_handlers.go.

### 101. [LOW] Missing UUID/hex validation, revoked-role oracle in revokeOperationsRole, and raw err.Error() arguments in settings handlers

- [x] **Status**: partially fixed (`internal/web/platform_operations_handlers.go` returns static safe error messages on role grant/revoke failures)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/platform_operations_handlers.go` (lines `579-592, 601-650`)
- **Category**: `Security & Input Validation`
- **Evidence**: operationsCase (line 616), operationsDispute (line 642), and operationsAudit (line 601) do not validate UUID format on caseID, disputeID, or organization_id before querying PostgreSQL (unlike transitionOperationsCase, decideOperationsDispute, and operationsAnalyticsScorecard). permitSettlementRegistrationRetry (internal/web/settlement_review_handlers.go:126) checks len(id) != 64 without checking hex encoding. revokeOperationsRole (line 579) queries SELECT role FROM app.platform_role_assignments WHERE id=$1::uuid without AND revoked_at IS NULL. platform_settings_handlers.go lines 59, 246, 269, 449, and 464 pass raw err.Error() to writeProblem on 5xx responses (currently redacted by safeProblemDetail for status >= 500, though still fragile).
- **Impact**: Invalid UUIDs trigger 403/503/404 instead of 400 and waste DB round trips. revokeOperationsRole lets a PermissionManageAccess caller without BreakGlass/PlatformOwner distinguish historical privileged assignment UUIDs (403) from missing/non-privileged UUIDs (404/409). Raw err.Error() arguments risk leaking DB details if status handling ever changes.
- **Recommendation**: Validate UUIDs with uuid.Parse in operationsCase, operationsDispute, and operationsAudit; validate hex.DecodeString(id) in permitSettlementRegistrationRetry; add AND revoked_at IS NULL to revokeOperationsRole:579; and pass static safe messages to writeProblem in platform_settings_handlers.go:59, 246, 269, 449, 464 while logging underlying errors with request_id (matching order_errors.go:34-36).

### 102. [LOW] Assorted script hygiene gaps: silent missing `go`/`SSH_KEY`, CWD sensitivity, `0600` generated TSV, missing tool checks, and root/hardcoded-IP defaults

- [x] **Status**: partially fixed (`scripts/generate.sh` fails loudly if `go` is missing; `scripts/lint.sh`, `scripts/test-e2e.sh`, and `scripts/web-test.sh` `cd "$root_dir"` and verify Playwright; `scripts/data-inventory-generate.sh` sets mode `0644` before `mv`)
- **Shard**: `24_scripts_all`
- **File**: `scripts/generate.sh; scripts/check-tools.sh; scripts/lint.sh; scripts/test-e2e.sh; scripts/web-test.sh; scripts/data-inventory-generate.sh; scripts/deploy-production.sh` (lines `generate.sh:15; check-tools.sh:5-18; lint.sh:7; test-e2e.sh:4; web-test.sh:4; data-inventory-generate.sh:11,48; deploy-production.sh:14-15,57`)
- **Category**: `Script Hygiene, Portability & Least Privilege`
- **Evidence**: `scripts/generate.sh:15` exits 0 silently if `go` is missing. `scripts/check-tools.sh:5` omits `python3`, `rg`, `age`, `curl`, `jq` and checks no minimum tool versions. `scripts/lint.sh:7`, `scripts/test-e2e.sh:4`, and `scripts/web-test.sh:4` operate relative to CWD instead of `cd "$root_dir"` (`web-test.sh` also omits the `playwright --version` check). `scripts/data-inventory-generate.sh:11,48` writes `docs/compliance/data-inventory.proposed.tsv` via `mktemp` (`0600`) and `mv`, leaving it mode `0600` instead of `0644`. `scripts/deploy-production.sh:14-15,57` hardcodes VPS IP `117.55.235.58`, defaults `VPS_USER` to `root`, and silently drops `-i "$SSH_KEY"` if a caller-supplied key path does not exist.
- **Impact**: Environment-dependent failures, silent SSH key fallback, root-by-default SSH operations, inconsistent file modes, and silently skipped code generation.
- **Recommendation**: Fail loudly when `go` or an explicitly specified `SSH_KEY` is missing; `cd "$root_dir"` in `lint.sh`/`test-e2e.sh`/`web-test.sh`; `chmod 644` before `mv` in `data-inventory-generate.sh`; verify minimum versions and add `python3`/`age` in `check-tools.sh`; move VPS host out of source defaults and use a non-root deploy user with scoped sudoers.

### 103. [LOW] Brittle CSRF cookie split and incomplete /signin redirect exclusion in reliable.ts

- [x] **Status**: fixed (`web/src/lib/api/reliable.ts` slices CSRF cookie value after `kredit_csrf=` and excludes `/signin/` prefixes in `safeNext`)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/api/reliable.ts` (lines `216-255`)
- **Category**: `Security & Auth / Reliability & Concurrency`
- **Evidence**: `web/src/lib/api/reliable.ts:217-220` extracts `kredit_csrf` via `.split('=')[1]` instead of `.slice('kredit_csrf='.length)` (safe today only because `internal/web/auth_handlers.go:337` generates hex tokens). Lines `245-255` (`safeNext`) check `parsed.pathname !== '/signin'`, which does not block `/signin/` or percent-encoded `/%73ignin`. Lines `234-237` comment mentions `"two device preferences"` though only `kredit:low-data` is skipped.
- **Impact**: Brittle cookie parsing if token encoding ever changes to base64, and a minor redirect-loop edge case on `/signin/` or `/%73ignin`.
- **Recommendation**: Parse `kredit_csrf` using `cookie.trim().startsWith('kredit_csrf=')` and `.slice('kredit_csrf='.length)`. In `safeNext`, normalize with `decodeURIComponent` and block `/^\/signin(?:\/|$)/`. Update the comment on line 234 to match the single preserved key.

### 104. [LOW] Weak prefix check in AdminAttention and fragment-unsafe query append in BusinessNextSteps

- [x] **Status**: partially fixed (`web/src/lib/components/AdminAttention.svelte` checks `/admin`, `/admin/`, or `/admin?` instead of bare prefix)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/AdminAttention.svelte` (lines `8-15`)
- **Category**: `Security & Auth / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/AdminAttention.svelte:11` checks `if (!href.startsWith('/admin') || href.startsWith('//'))` without rejecting `/admin-other`, backslashes, or control characters (`\x00-\x1f`). `web/src/lib/components/BusinessNextSteps.svelte:62` appends `?organization=...` / `&organization=...` using `href.includes('?')` without accounting for URL `#fragment` segments.
- **Impact**: Weaker path validation than `BusinessNextSteps.svelte:22` and `safeNext()` in `reliable.ts:247`; in `BusinessNextSteps.svelte`, a `manage_path` containing `#section` yields a malformed URL (`/workspace/settings#section?organization=...`) where the query param is dropped into the fragment.
- **Recommendation**: In `AdminAttention.svelte`, validate with `/^\/admin(?:\/|$|\?)/.test(href) && !/[\\\x00-\x1f]/.test(href)`. In `BusinessNextSteps.svelte`, construct links via `const u = new URL(href, location.origin); u.searchParams.set('organization', organizationID);` and return `u.pathname + u.search + u.hash`.

### 105. [LOW] Full-shell AuthGate and PortalNav remount on every route change in private layouts

- [x] **Status**: partially fixed (`web/src/routes/admin/+layout.svelte` now keys only the inner `admin-content` slot on `page.url.pathname` so `AuthGate`, `PortalNav`, and `CommandPalette` stay mounted across route transitions)
- **Shard**: `18_web_routes_public_auth_admin`
- **File**: `web/src/routes/admin/+layout.svelte` (lines `76-90`)
- **Category**: `Frontend / UX / Perf`
- **Evidence**: `{#key page.url.pathname}<AuthGate ...>` wraps the entire `PortalNav`, `CommandPalette`, and page content in all three private layouts.
- **Impact**: Every intra-portal route change unmounts and remounts `PortalNav`, `CommandPalette`, and `AuthGate`, triggering a fresh `GET /api/v1/me` loading screen on every navigation and discarding transient shell state (e.g., command palette state).
- **Recommendation**: Keep `AuthGate` and `PortalNav` mounted at the layout level across sub-route transitions (or re-validate `/api/v1/me` in the background on navigation without tearing down the shell), while applying `{#key page.url.pathname}` only to `{@render children()}` if per-page reset is desired. (Same pattern exists in `web/src/routes/account/+layout.svelte` line 13 and `web/src/routes/personal/+layout.svelte` line 14.)

### 106. [LOW] MutationIntent initialized with static scope strings instead of account.userID

- [x] **Status**: mitigated / no change needed (`web/src/lib/api/reliable.ts:237-258` `clearPrivateBrowserData()` deletes all `kredit.*` keys from `sessionStorage` and `localStorage` on sign-out, including `kredit.intent.v1:*`, preventing cross-user leakage on shared tabs)
- **Shard**: `20_web_routes_workspace_2`
- **File**: `web/src/routes/workspace/sales/[id]/deliveries/+page.svelte` (lines `147, 178, 202`)
- **Category**: `Security & Auth / Reliability`
- **Evidence**: Static scope strings are passed to `MutationIntent` in `purchases/trade-lines/+page.svelte:72` (`'buyer-limit-action'`), `sales/[id]/deliveries/+page.svelte:147,178,202` (`'shipment:...'`, `'credit-note:...'`, `'credit-note-approve:...'`), `sales/limits/[id]/+page.svelte:103` (`'customer-limit-command'`), and `settings/settlement/+page.svelte:28` (`'settlement-account'`), rather than `account.userID`.
- **Impact**: If a user signs out and another user signs in on the same browser tab while an unresolved `kredit.intent.v1` entry remains in `sessionStorage`, the second user's mutation on the same URL will be blocked or surface the prior user's recovery reference.
- **Recommendation**: Scope all `MutationIntent` instances with `account.userID` from `ACCOUNT_CONTEXT` (and/or clear `kredit.intent.v1:` keys from `sessionStorage` on logout).

### 107. [LOW] Static asset provenance metadata, shipped og-source.html, service-worker drift, and dark-theme color-scheme

- [x] **Status**: partially fixed (stripped embedded C2PA provenance `<metadata>` from `web/static/favicon.svg`, `web/static/icon.svg`, and `web/static/icon-maskable.svg`; PNG/JPG metadata and `og-source.html` cleanup remain low priority)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/static/favicon.svg` (lines `1-4`)
- **Category**: `Infra & Config / Security & Auth / Perf`
- **Evidence**: `web/static/favicon.svg`, `web/static/icon.svg`, and `web/static/icon-maskable.svg` embed `<metadata><c2pa:manifest>...</c2pa:manifest></metadata>` blobs claiming `"Claude provided this file at the request of a user..."`, inflating ~250-byte SVGs to ~5 KB each. `web/static/og-source.html` is a screenshot-generation source HTML file shipped publicly at `/og-source.html`, and `web/static/og.jpg` (50 KB) is unreferenced (`web/src/routes/+layout.svelte:75,120,132` uses `/og.png`, 341 KB). `web/src/service-worker.ts:32-46` omits `/agents` from `privatePrefixes`, calls `self.clients.claim()` outside `event.waitUntil(...)` (line 22), and matches against all caches rather than `shellCache` (line 54). `web/src/app.html:6` and `web/src/app.css:101` lock `color-scheme: only light` even on dark `.public-route` pages, and `app.css:236` hardcodes light-theme terracotta focus shadow `rgb(190 66 39 / 0.16)`.
- **Impact**: Publicly exposes AI authoring provenance metadata and wastes bandwidth on every favicon/icon fetch; serves an unnecessary internal HTML file without security headers at `/og-source.html`; creates minor service-worker lifecycle/prefix drift versus `page-cache.ts`; and yields light native scrollbars/controls on the dark marketing theme.
- **Recommendation**: Strip `<metadata>` C2PA manifests from `favicon.svg`, `icon.svg`, and `icon-maskable.svg`; move `og-source.html` out of `web/static/` (e.g., to a design/tooling folder) and remove unused `og.jpg` (or switch OG meta tags to the smaller `og.jpg` if quality is acceptable); add `/agents` and normalized prefix checks to `service-worker.ts`, wrap `self.clients.claim()` inside `event.waitUntil(...)`, and scope `caches.match` to `shellCache`; override `color-scheme: dark` on `.public-route` and derive input focus ring shadow from `var(--color-accent)` via `color-mix`.
