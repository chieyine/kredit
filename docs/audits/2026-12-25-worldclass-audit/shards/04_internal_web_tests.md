# Audit Shard: `04_internal_web_tests`

- **Wave**: 5
- **Base commit**: `dfc97d6`
- **Files in shard**: 38 (3587 lines)
- **Files inspected**: 38
- **Findings**: 5 (critical: 0, high: 0, medium: 3, low: 2)

## Summary

Audited all 38 test files in internal/web at commit dfc97d6. Overall, the test suite has strong security and financial-invariant coverage (including meta webhook signature/replay/outage fencing, buyer/supplier workspace isolation, refusal `executed:false` semantics, atomic PostgreSQL trade-line activation rollback, and fuzzing of problem-detail redaction). Five concrete gaps were identified: (1) several mutating /api/v1/ops/ and /api/v1/buyer/ routes—including /api/v1/ops/solo-owner/approve and /api/v1/ops/ownership/transfer—are missing from both requiresIdempotencyKey and idempotency_middleware_test.go; (2) multiple integration tests leak database rows (including published website content) and silently ignore FK errors during cleanup; (3) client_ip_test.go omits tests for the HMAC-signed proxy header path; (4) secure_link_handlers_test.go under-tests redirect bypass and expiry/signature cases; and (5) minor cleanup/assertion improvements in milestone1_test.go and audit_financial_regression_test.go.

## Findings

### 1. [MEDIUM] client_ip_test.go does not test the primary HMAC-signed proxy header path

- **File**: `internal/web/client_ip_test.go` (lines `1-79`)
- **Category**: `Security & Auth / Rate-Limit Key Integrity`
- **Evidence**: internal/web/client_ip_test.go:1-79 tests only the unsigned X-Real-IP fallback behavior and never exercises the primary HMAC-signed header path (X-Kredit-Client-IP, X-Kredit-Client-Timestamp, X-Kredit-Client-Signature) implemented in internal/web/server.go:897-912.
- **Impact**: Regressions in HMAC signature verification, timestamp clock-skew bounds (-30s to +60s), or method/URI binding for the primary clientIP path (used to key auth and account-recovery rate limits) would not be caught by the test suite.
- **Recommendation**: Add table-driven unit tests in internal/web/client_ip_test.go covering valid signed headers, expired/future timestamps, tampered HTTP method/URI/IP, malformed hex signatures, and IPv6 RemoteAddr parsing.

### 2. [MEDIUM] Financial and admin-authority mutations omitted from idempotency route matrix and middleware enforcement

- **File**: `internal/web/idempotency_middleware_test.go` (lines `58-77`)
- **Category**: `Financial & Ledger Correctness / Idempotency Coverage`
- **Evidence**: internal/web/idempotency_middleware_test.go:58-77 only checks 9 routes in TestFinancialMutationRouteMatrixRequiresIdempotencyKey. Meanwhile, requiresIdempotencyKey in internal/web/server.go:351-376 returns false for POST /api/v1/ops/solo-owner/approve, POST /api/v1/ops/ownership/transfer, POST /api/v1/ops/platform-settings, POST /api/v1/ops/governance, POST /api/v1/buyer/history/corrections, and POST /api/v1/ops/customer-registrations/{attemptID}. Both internal/web/solo_owner_financial_postgres_test.go:96-107 and internal/web/platform_settings_handlers_test.go:278-292 invoke /api/v1/ops/solo-owner/approve without an Idempotency-Key header.
- **Impact**: Financial and authority-critical mutations (such as solo-owner approval of write-offs/fee waivers and platform ownership transfers) lack idempotency-key enforcement on client retries, and the route-matrix test gives false confidence that all financial/authority mutations are covered.
- **Recommendation**: Add the missing mutating /api/v1/ops/ and /api/v1/buyer/ routes to requiresIdempotencyKey in internal/web/server.go, and expand TestFinancialMutationRouteMatrixRequiresIdempotencyKey to verify every mutating route registered on server.mux.

### 3. [MEDIUM] Integration tests leak persistent database records and silently swallow FK cleanup failures

- **File**: `internal/web/platform_settings_handlers_test.go` (lines `69-76, 173-174, 265-296`)
- **Category**: `Reliability & Test Isolation`
- **Evidence**: In internal/web/platform_settings_handlers_test.go:173-174, verifyWebsitePublication (internal/web/website_content_handlers_test.go) overwrites and publishes website.guide-how-to-sell-goods-on-credit-in-nigeria, website.contact, website.home, and website.complaints without restoring them; lines 69-76 also ignore errors (`_, _ = ...`) when deleting app.users, which fails on FK references from app.platform_settings_history and app.business_policy_changes. Similarly, internal/web/platform_operations_handlers_test.go:107-112 inserts app.businesses and app.customer_registration_attempts without deleting them, causing the deferred DELETE FROM app.users (line 48) to fail silently. internal/web/solo_owner_financial_postgres_test.go:60-115 only defers DELETE FROM app.platform_role_assignments while leaving 12+ inserted financial/tenant rows in the database.
- **Impact**: Integration runs leave synthetic published website copy ("Synthetic owner draft", "Reviewed editorial fixture") and orphaned users, businesses, obligations, and financial change records in the database, causing state pollution across test runs.
- **Recommendation**: Wrap Postgres integration tests in rollback-only transactions where feasible (as done in ownership_transfer_postgres_test.go), or use ordered t.Cleanup deletes that assert no error (`if err != nil { t.Error(err) }`) and snapshot/restore modified website.* settings.

### 4. [LOW] Unclosed response body in milestone1_test.go and unspecific error assertion in audit_financial_regression_test.go

- **File**: `internal/web/milestone1_test.go` (lines `31-35`)
- **Category**: `Reliability & Test Quality`
- **Evidence**: internal/web/milestone1_test.go:31 calls `verifyResponse := doJSON(...)` without closing `verifyResponse.Body`. In internal/web/audit_financial_regression_test.go:59-61, `ReserveDrawdown` is called without `DueDate` or `CollectionAt` and only asserts `err == nil` without checking that the error is specifically due to exceeding the available limit.
- **Impact**: Minor response body leak in test helper usage and a brittle error assertion that would still pass if ReserveDrawdown failed for an unrelated validation reason.
- **Recommendation**: Close `verifyResponse.Body` in milestone1_test.go and assert `strings.Contains(err.Error(), "available limit")` in audit_financial_regression_test.go:59-61.

### 5. [LOW] secure_link_handlers_test.go under-tests redirect bypass and signature/expiry edge cases

- **File**: `internal/web/secure_link_handlers_test.go` (lines `34-46`)
- **Category**: `Security & Auth / Open Redirect Testing`
- **Evidence**: internal/web/secure_link_handlers_test.go:34-46 only tests `//attacker.example` in TestResolveSecureLinkRejectsExternalRedirect and does not test absolute URLs (`https://attacker.example`), backslash variants (`/\attacker.example`), path traversal (`/workspace/../ops/team`), expired `exp`, invalid hex `path`, or tampered `sig`.
- **Impact**: Narrow test coverage on the signed-redirect boundary leaves edge cases in URL/path sanitization and signature/expiry validation unverified by automated tests.
- **Recommendation**: Convert TestResolveSecureLinkRejectsExternalRedirect into a table-driven test covering absolute URLs, backslash prefixes, dot-segment traversal, control characters, expired timestamps, invalid hex, and tampered HMAC signatures.

## World-Class Recommendations

- Add a mux-reflection test in internal/web/idempotency_middleware_test.go that iterates over all registered POST/PUT/PATCH/DELETE routes on Server.mux and asserts every non-exempt route is covered by requiresIdempotencyKey, preventing new financial or admin endpoints from silently bypassing idempotency protection.
- Standardize PostgreSQL integration tests in internal/web/*_test.go on rollback-only transactions (like ownership_transfer_postgres_test.go) or strict ordered t.Cleanup helpers that fail the test on cleanup errors, and isolate/restore global app.platform_settings rows modified during website publication tests.
- Expand client_ip_test.go and secure_link_handlers_test.go with adversarial table-driven cases for HMAC header signing, clock-skew bounds, and URL/path-traversal variants.

## Files Assigned

- `internal/web/admin_surfaces_test.go`
- `internal/web/audit_financial_regression_test.go`
- `internal/web/auth_contract_test.go`
- `internal/web/business_policy_handlers_test.go`
- `internal/web/buyer_workspace_scope_test.go`
- `internal/web/client_ip_test.go`
- `internal/web/collection_next_test.go`
- `internal/web/completion_handlers_test.go`
- `internal/web/fuzz_test.go`
- `internal/web/idempotency_middleware_test.go`
- `internal/web/login_origin_test.go`
- `internal/web/meta_assistant_test.go`
- `internal/web/meta_message_integrity_test.go`
- `internal/web/meta_verification_test.go`
- `internal/web/milestone1_test.go`
- `internal/web/mono_runtime_test.go`
- `internal/web/native_collector_test.go`
- `internal/web/optional_activity_test.go`
- `internal/web/order_integrity_test.go`
- `internal/web/outbox_notifications_test.go`
- `internal/web/ownership_transfer_postgres_test.go`
- `internal/web/platform_operations_handlers_test.go`
- `internal/web/platform_settings_handlers_test.go`
- `internal/web/provider_readiness_test.go`
- `internal/web/referral_lookup_errors_test.go`
- `internal/web/refusal_test.go`
- `internal/web/retained_settings_integrity_test.go`
- `internal/web/risk_hold_scope_test.go`
- `internal/web/runtime_schedule_test.go`
- `internal/web/runtime_tradeline_postgres_test.go`
- `internal/web/secure_link_handlers_test.go`
- `internal/web/server_test.go`
- `internal/web/solo_owner_financial_postgres_test.go`
- `internal/web/supplier_onboarding_test.go`
- `internal/web/trader_onboarding_test.go`
- `internal/web/user_control_handlers_test.go`
- `internal/web/website_content_handlers_test.go`
- `internal/web/whatsapp_webhook_test.go`
