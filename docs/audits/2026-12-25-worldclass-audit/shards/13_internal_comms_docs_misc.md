# Audit Shard: `13_internal_comms_docs_misc`

- **Wave**: 5
- **Base commit**: `dfc97d6`
- **Files in shard**: 74 (9455 lines)
- **Files inspected**: 74
- **Findings**: 4 (critical: 0, high: 0, medium: 2, low: 2)

## Summary

Audited all 74 files in shard 13_internal_comms_docs_misc at commit dfc97d6. Overall engineering quality is high: document uploads bind Content-Length/SSE/If-None-Match and verify SHA-256 on completion, Meta media downloads pin origins/MIME/SHA-256 and disable redirects, WhatsApp parsing uses exact big.Int kobo arithmetic with bounded AI rate limits and HMAC verification, and financial reports use RepeatableRead snapshots with overflow-checked arithmetic. Identified 2 medium and 2 low issues around error-swallowing in notification listing, missing tenant/RLS scoping in support.Store, local ID generation/timeout consistency in documents.Store, and negative-amount formatting in agreementdocs.

## Findings

### 1. [MEDIUM] ListDeliveries swallows database errors and masks outages as an empty inbox

- **File**: `internal/notifications/store.go` (lines `548-575`)
- **Category**: `Reliability & Error Handling`
- **Evidence**: ListDeliveries(recipient string) []Delivery (lines 548-575) executes s.pool.Query(db.WithTenantContext(context.Background(), recipient, ""), ...) and returns []Delivery{} when err != nil, scanErr != nil, or rows.Err() != nil. In internal/web/credit_notice_handlers.go:61, myNotifications writes HTTP 200 {"notifications": s.runtime.Notifications.ListDeliveries(user.ID)}.
- **Impact**: A database outage, connection error, or scan failure is silently swallowed and returned to the user as HTTP 200 with an empty notification list, hiding critical payment/collection/dispute notices without any error signal.
- **Recommendation**: Replace or supplement ListDeliveries with ListDeliveriesContext(ctx context.Context, recipient string) ([]Delivery, error) that propagates the request context and returns query/scan/rows errors, and update myNotifications to return 503 Service Unavailable on failure.

### 2. [MEDIUM] support.Store omits tenant/RLS context and organization scoping on case mutations and reads

- **File**: `internal/support/store.go` (lines `76-283`)
- **Category**: `Tenant Isolation & Reliability`
- **Evidence**: OpenWithNoteEvents (lines 76-117), TransitionContext (lines 136-176), Timeline (lines 195-217), Get (lines 219-231), Read (lines 234-250), and ReadForOrganization (lines 261-283) execute queries against app.support_cases and app.support_case_events without setting app.current_user_id or app.current_organization_id, and TransitionContext/Read/Get/Timeline take only caseID without an organizationID or db.TenantFromContext check. Timeline also returns nil on DB error and Get returns (Case, bool) conflating DB errors with missing cases.
- **Impact**: Because app.support_cases currently uses a permissive runtime RLS policy (current_user IN ('kredit_app','kredit_worker')), tenant isolation depends entirely on caller-side checks before calling support.Store; any caller omitting an explicit organizationID check can read or transition another tenant's case. Also, callers of Get/Timeline cannot distinguish DB outages from missing records.
- **Recommendation**: Require tenant context (set_config for app.current_user_id and app.current_organization_id) and explicit organizationID scoping in TransitionContext and Read alongside migrating app.support_cases to tenant-scoped RLS, and return explicit errors from Timeline and Get (or remove them in favor of Read).

### 3. [LOW] agreementdocs money template helper does not handle negative kobo values

- **File**: `internal/agreementdocs/document.go` (lines `102-113`)
- **Category**: `Financial Formatting`
- **Evidence**: The money template helper (lines 102-113) formats kobo with fmt.Sprintf("NGN %d.%02d", kobo/100, kobo%100) without handling negative values (in Go, -105 % 100 evaluates to -5, producing "NGN -1.-5").
- **Impact**: While RenderHTML validates PrincipalKobo > 0, any negative value passed to the template helper (e.g., an anomalous ceiling or schedule item) would render malformed currency text.
- **Recommendation**: Handle negative kobo values explicitly in the template money helper (matching notifications.formatAmount) by formatting the sign separately from absolute whole and fractional parts.

### 4. [LOW] documents.Store uses a local timestamp-fallback ID generator and lacks a timeout in CreateUpload

- **File**: `internal/documents/store.go` (lines `170-223,454-464`)
- **Category**: `Crypto & Reliability`
- **Evidence**: newID() (lines 454-464) falls back to fmt.Sprintf("00000000-0000-4000-8000-%012d", time.Now().UnixNano()%1_000_000_000_000) if rand.Read returns an error, whereas internal/identifier/id.go panics instead of issuing predictable IDs. CreateUpload (lines 170-223) also omits context.WithTimeout around DB quota insertion and URL signing, unlike Add and completeUpload.
- **Impact**: Maintaining a separate ID generator with a timestamp fallback risks predictable document/object keys if entropy fails and diverges from the platform's UUIDv7 standard; CreateUpload can also hang indefinitely if the caller passes an unbounded context during DB/S3 stalls.
- **Recommendation**: Replace documents.newID() with identifier.New(), and bound CreateUpload with a context.WithTimeout matching Add and completeUpload.

## World-Class Recommendations

- Complete the RLS migration for app.support_cases (removing it from docs/compliance/rls-missing-tenant-policy-baseline.txt) and enforce db.SetTenantContext inside internal/support/store.go so tenant isolation is guaranteed at both the store and database layers.
- Standardize all PostgreSQL store read methods (including notifications.Store.ListDeliveries and support.Store.Get/Timeline) to accept context.Context and return explicit errors so database outages never silently render as empty user inboxes or missing records.
- Consolidate document ID generation on internal/identifier.New() across internal/documents/store.go and internal/reports/store.go (in-memory mode) for consistent UUIDv7 ordering and fail-loud entropy guarantees.

## Files Assigned

- `internal/agreementdocs/document.go`
- `internal/agreementdocs/document_test.go`
- `internal/documents/audit_response_boundary_test.go`
- `internal/documents/cleanup.go`
- `internal/documents/cleanup_postgres_test.go`
- `internal/documents/identity_cleanup_postgres_test.go`
- `internal/documents/postgres_test.go`
- `internal/documents/s3.go`
- `internal/documents/s3_test.go`
- `internal/documents/scanner.go`
- `internal/documents/scanner_test.go`
- `internal/documents/storage_contracts.go`
- `internal/documents/store.go`
- `internal/documents/store_test.go`
- `internal/feedback/postgres_test.go`
- `internal/feedback/store.go`
- `internal/feedback/store_test.go`
- `internal/identifier/id.go`
- `internal/identifier/id_test.go`
- `internal/legalpublication/current.go`
- `internal/legalpublication/current_test.go`
- `internal/legalpublication/versions.go`
- `internal/notifications/adapters.go`
- `internal/notifications/audit_meta_media_test.go`
- `internal/notifications/audit_response_boundary_test.go`
- `internal/notifications/configured.go`
- `internal/notifications/configured_test.go`
- `internal/notifications/mesaj.go`
- `internal/notifications/meta.go`
- `internal/notifications/meta_media.go`
- `internal/notifications/meta_receipts.go`
- `internal/notifications/otp_routing_test.go`
- `internal/notifications/postgres_test.go`
- `internal/notifications/receipts.go`
- `internal/notifications/routes.go`
- `internal/notifications/sendly.go`
- `internal/notifications/store.go`
- `internal/notifications/store_test.go`
- `internal/notifications/submission.go`
- `internal/notifications/webhook.go`
- `internal/notifications/webhook_test.go`
- `internal/reports/analytics.go`
- `internal/reports/customers.go`
- `internal/reports/payment_metrics.go`
- `internal/reports/payment_metrics_postgres_test.go`
- `internal/reports/postgres_test.go`
- `internal/reports/snapshot.go`
- `internal/reports/snapshot_postgres_test.go`
- `internal/reports/store.go`
- `internal/reports/store_test.go`
- `internal/support/postgres_test.go`
- `internal/support/store.go`
- `internal/support/store_test.go`
- `internal/whatsapp/ai.go`
- `internal/whatsapp/ai_test.go`
- `internal/whatsapp/audit_redirect_test.go`
- `internal/whatsapp/audit_response_boundary_test.go`
- `internal/whatsapp/event_errors_test.go`
- `internal/whatsapp/fuzz_test.go`
- `internal/whatsapp/handler.go`
- `internal/whatsapp/handler_test.go`
- `internal/whatsapp/postgres_test.go`
- `internal/whatsapp/unicode_command_test.go`
- `tests/contract/.gitkeep`
- `tests/contract/provider_contract_test.go`
- `tests/e2e/.gitkeep`
- `tests/e2e/README.md`
- `tests/integration/persistence_test.go`
- `tests/integration/tenant_isolation_test.go`
- `tests/load/smoke.js`
- `tests/performance/.gitkeep`
- `tests/performance/acceptance.js`
- `tests/performance/portfolio_queries.sql`
- `tests/provider-simulators/README.md`
