# Audit Shard: `22_api_openapi`

- **Wave**: 4
- **Base commit**: `dfc97d6`
- **Files in shard**: 4 (11760 lines)
- **Files inspected**: 4
- **Findings**: 7 (critical: 0, high: 2, medium: 4, low: 1)

## Summary

Audited all 4 files in shard 22_api_openapi (api/openapi.yaml, docs/api/README.md, docs/api/openapi.yaml symlink, and redocly.yaml) against internal/web/server.go and Redocly lint rules at commit dfc97d6. While product-contract-sync passes for route-method existence (286 OpenAPI operations), there is significant contract drift in mandatory Idempotency-Key headers (7 missing in OpenAPI, 1 extra), CSRF/Bearer/webhook security modeling, money/kobo precision bounds, untyped 2xx/4xx responses (228/297 2xx responses lack schemas), and 409 Redocly lint warnings including an ambiguous /ops/team path and unused components.

## Findings

### 1. [HIGH] Mandatory Idempotency-Key header missing on 7 OpenAPI operations enforced by Go middleware

- **File**: `api/openapi.yaml` (lines `1032-1395, 1592-1600`)
- **Category**: `API Contract & Idempotency Drift`
- **Evidence**: In internal/web/server.go:351-381, requiresIdempotencyKey(r) returns true (enforcing 400 idempotency_key_required if omitted) for paths containing /ops/billing-review/, /receipt, /ops/message-submissions/, /settlement, /retry, /disputes, and /documents. However, api/openapi.yaml omits Idempotency-Key on 7 matching operations: POST /ops/billing-review/{organizationID} (line 1032), POST /ops/fee-invoices/{organizationID}/{invoiceID}/receipts (line 1076), POST /ops/message-submissions/{submissionID}/resolve (line 1126), POST /ops/settlement-review/{organizationID} (line 1165), POST /ops/settlement-registrations/{organizationID}/{registrationID}/retry (line 1194), POST /buyer/disputes/{disputeID}/documents (line 1319), and POST /organizations/{organizationID}/disputes/{disputeID}/documents (line 1389). Conversely, POST /ops/website/{page} (line 1592) declares RequiredIdempotencyKey in api/openapi.yaml even though requiresIdempotencyKey in server.go does not require it.
- **Impact**: Generated clients and API consumers following api/openapi.yaml omit Idempotency-Key on 7 state-mutating operations and receive unexpected 400 idempotency_key_required failures at runtime.
- **Recommendation**: Add $ref: '#/components/parameters/RequiredIdempotencyKey' to all 7 operations in api/openapi.yaml, and align POST /ops/website/{page} between server.go and api/openapi.yaml. Also evaluate adding Idempotency-Key to other state-mutating /ops/platform-settings, /ops/governance, /ops/solo-owner/approve, /ops/ownership/transfer, and /ops/customer-registrations/{attemptID} routes.

### 2. [HIGH] Missing X-CSRF-Token, Bearer metrics auth, and webhook signature modeling in OpenAPI

- **File**: `api/openapi.yaml` (lines `670-700, 1218-1238, 3512-3540, 3844-3860, 4542-4547`)
- **Category**: `Security & Auth Contract Drift`
- **Evidence**: Only 6 operations in api/openapi.yaml (lines 154, 232, 296, 364, 421, 490) declare X-CSRF-Token as a required header parameter, whereas internal/web/* handlers enforce s.requireCSRF(w, r) on authenticated mutations across the API. Additionally, internal/web/server.go:1006-1012 (requireMetricsAccess) accepts Authorization: Bearer <MetricsScrapeToken> in addition to sessionCookie for /ops/metrics and /ops/metrics/prometheus (api/openapi.yaml:3844-3860), but components.securitySchemes (lines 4542-4547) only defines sessionCookie. Webhook endpoints (/webhooks/paystack/{account}, /webhooks/bank/{account}, /webhooks/meta, /webhooks/notifications/{channel}) set security: [] without modeling their signature headers (x-paystack-signature, X-Hub-Signature-256, sendly-timestamp/sendly-signature, X-Notification-Signature) or GET /webhooks/meta required query parameters (hub.mode, hub.verify_token, hub.challenge).
- **Impact**: API consumers and generated clients lack machine-readable CSRF, metrics Bearer-auth, and webhook signature/challenge requirements, leading to failed integrations and incomplete security documentation.
- **Recommendation**: Define reusable securitySchemes/parameters for X-CSRF-Token (or csrfHeader) and bearerAuth (for /ops/metrics and /ops/metrics/prometheus), attach X-CSRF-Token to all authenticated mutating operations, and model webhook signature headers and GET /webhooks/meta query parameters.

### 3. [MEDIUM] Inconsistent and unbounded kobo money schemas risk JS precision loss and type drift

- **File**: `api/openapi.yaml` (lines `1009-1015, 3594-3602, 4640-4970, 5230-5480`)
- **Category**: `Financial & Money Schema Precision`
- **Evidence**: Only createOrderLineItems, createOrderCreditNote, and BusinessPolicyValues bound integer kobo fields to JS safe integers (maximum: 9007199254740991 or 9000000000000000). Most other *_kobo fields (e.g., CreditRequestInput.principal_kobo, PaymentInput.amount_kobo, TradeLineInput.approved_limit_kobo, ConsumerPurchase.*_kobo, DSAOverview.wallet.*_kobo, AdminChangeProposal.values.amount_kobo, FeeBankCommand.amount_kobo, SellerBankReceipt.amount_kobo) are unconstrained integer/int64 (or plain integer without format: int64). Meanwhile, CustomerBalance.outstanding_kobo and overdue_kobo (lines 4910-4920) use oneOf [string, int64], and listSupplierFeeInvoices (line 1009) and financialReviews (line 3594) describe monetary values in prose without any response schema.
- **Impact**: TypeScript clients generated via openapi-typescript map int64 to IEEE-754 number, risking silent precision loss above 2^53-1 (~90 trillion kobo) or type mismatches where the backend emits decimal kobo strings.
- **Recommendation**: Standardize money representation across api/openapi.yaml using a shared KoboAmount component schema (either integer int64 with maximum: 9007199254740991 where JS numbers are expected, or decimal kobo string ^[0-9]+$ for arbitrary-precision aggregates) and add explicit response schemas to listSupplierFeeInvoices and financialReviews.

### 4. [MEDIUM] 228 of 297 2xx responses lack schemas and 127 operations omit 4xx Problem responses

- **File**: `api/openapi.yaml` (lines `24-48, 200-210, 462-470, 1730-1920`)
- **Category**: `Untyped Responses & Missing Error Contracts`
- **Evidence**: Across 297 2xx responses (excluding 204) in api/openapi.yaml, 228 omit content/schema entirely, and several others use untyped type: object / additionalProperties: true (e.g., getOrderDeliveries, dispatchOrderShipment, reconcileERPRecords, adminCapabilities, getPlatformSettings, listAdminChanges). Additionally, 127 operations lack 4xx responses, and components.schemas.Problem (application/problem+json) is only referenced on 5 operations despite writeProblem being the universal Go error format.
- **Impact**: Generated TypeScript types (web/src/lib/api/generated/schema.ts) collapse to unknown/never for ~77% of endpoints, undermining contract-first type safety and requiring manual response shape validation in SvelteKit.
- **Recommendation**: Define typed component schemas for all 2xx responses and a reusable ProblemResponse (application/problem+json) for 4xx/5xx responses across operations.

### 5. [MEDIUM] Undocumented /api/v1/health and root /webhooks/mono routes, plus untyped UUID path parameters

- **File**: `api/openapi.yaml` (lines `6-7, 2505-2520, 3262-3276, 4580-4628`)
- **Category**: `Route & Path Parameter Drift`
- **Evidence**: internal/web/server.go:420 registers GET /api/v1/health (s.mux.HandleFunc(prefix+"/health", s.health)), which is absent from api/openapi.yaml (masked because scripts/api-operation-inventory.mjs:70 only hardcodes /healthz, /readyz, /meta). Also server.go:567 registers POST /webhooks/mono at root outside /api/v1, while api/openapi.yaml:6-7 only declares servers: [{url: /api/v1}]. Reusable path parameters in components.parameters (OrganizationID, UserID, RequestID, PaymentID, LineID, DrawdownID, AttemptID, DisputeID at lines 4580-4628) omit format: uuid even though inline path parameters (lines 12-23, 61-72) specify format: uuid.
- **Impact**: Undocumented /api/v1/health and root /webhooks/mono endpoints create contract drift, and loose string path parameters weaken client/linter validation.
- **Recommendation**: Document GET /health (or deprecate/remove it in server.go if /healthz is canonical), document the root /webhooks/mono server override or path, and add format: uuid to UUID parameters in components.parameters.

### 6. [MEDIUM] Redocly reports 409 warnings including ambiguous /ops/team path and unused components

- **File**: `redocly.yaml` (lines `1-12`)
- **Category**: `Redocly Lint Hygiene (409 Warnings)`
- **Evidence**: Running redocly lint api/openapi.yaml --max-problems 1000 produces 409 warnings: operation-description (224), operation-4xx-response (127), operation-summary (52), no-unused-components (3: UserID, ProviderStatus, Membership), info-license (1), no-ambiguous-paths (1: /ops/team/{userID}/roles vs /ops/team/roles/{assignmentID}), and operation-2xx-response (1: deprecated POST /organizations/{organizationID}/credit-requests/{requestID}/schedule only has 409). redocly.yaml only sets operation-summary: warn and operation-description: warn while inheriting recommended defaults.
- **Impact**: High warning volume obscures genuine structural issues (such as the ambiguous /ops/team/ path and unused schemas) and prevents enforcing a clean lint gate in scripts/api-lint.sh.
- **Recommendation**: To reach 0 warnings: (1) add info.license to api/openapi.yaml; (2) remove or reference unused components UserID, ProviderStatus, Membership; (3) disambiguate /ops/team/{userID}/roles vs /ops/team/roles/{assignmentID} (e.g. /ops/team/users/{userID}/roles); (4) remove the deprecated 409-only schedule POST route or handle it via rule override; (5) add summaries, descriptions, and shared 4xx Problem responses to all operations; (6) tighten redocly.yaml rules to error once cleaned up.

### 7. [LOW] docs/api/README.md describes docs/api/openapi.yaml as an index pointer rather than a symlink

- **File**: `docs/api/README.md` (lines `1-6`)
- **Category**: `Documentation Accuracy`
- **Evidence**: docs/api/README.md:4 states "The adjacent openapi.yaml file is an index pointer only", whereas docs/api/openapi.yaml is a relative symlink (docs/api/openapi.yaml -> ../../api/openapi.yaml) rather than an index pointer document.
- **Impact**: Minor documentation mismatch; build/packaging environments that do not preserve symlinks (e.g., certain archives or Windows checkouts) may see a broken or plain-text pointer instead of the full spec.
- **Recommendation**: Clarify in docs/api/README.md that docs/api/openapi.yaml is a relative symlink to ../../api/openapi.yaml and that tooling/containers must preserve symlinks (or copy api/openapi.yaml).

## World-Class Recommendations

- Eliminate all 409 Redocly warnings and gate CI on redocly lint --max-problems 0 in scripts/api-lint.sh after adding info.license, removing unused components (UserID, ProviderStatus, Membership), disambiguating /ops/team/{userID}/roles vs /ops/team/roles/{assignmentID}, and populating summaries, descriptions, and shared 4xx Problem responses.
- Add a CI contract-parity test that verifies Idempotency-Key, X-CSRF-Token, and security schemes in api/openapi.yaml match internal/web/server.go middleware (requiresIdempotencyKey, requireCSRF, requireMetricsAccess) so header/auth drift cannot recur.
- Standardize all monetary fields on reusable KoboAmount / KoboString schemas with explicit safe-integer bounds (maximum: 9007199254740991) or decimal string patterns, and replace untyped 2xx/object responses so openapi-typescript provides end-to-end compile-time safety for the SvelteKit frontend.

## Files Assigned

- `api/openapi.yaml`
- `docs/api/README.md`
- `docs/api/openapi.yaml`
- `redocly.yaml`
