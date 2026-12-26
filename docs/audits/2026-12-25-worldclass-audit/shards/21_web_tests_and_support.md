# Audit Shard: `21_web_tests_and_support`

- **Wave**: 5
- **Base commit**: `dfc97d6`
- **Files in shard**: 44 (6559 lines)
- **Files inspected**: 44
- **Findings**: 6 (critical: 0, high: 0, medium: 3, low: 3)

## Summary

Audited all 44 files in `21_web_tests_and_support` at commit `dfc97d6`. Overall, the test suite has strong coverage of financial invariants (idempotency-key reuse on unknown outcomes, kobo precision, stale-data/outage fail-closed UI, CSRF/open-redirect/URL-allowlist checks, cache-control headers, and WCAG accessibility). Found 3 medium issues (`.account-gate` skipped on seller routes in `audit-product-journeys.spec.ts`, unauthenticated `page.goto` redirect masking private-page `noindex`/`no-store` checks in `health.spec.ts` and `product-quality.spec.ts`, and hardcoded `../.tmp/redesign-flow/` screenshot writes in `unified-network.spec.ts`) and 3 low issues (uncaught URL parse crash in `public-api.mjs`, hardcoded past dates in `product-flows.spec.ts`, and unvalidated port parsing in `publication-rendering.spec.ts`).

## Findings

### 1. [MEDIUM] Visual and accessibility audit loop skips `.account-gate` check on seller workspace routes

- **File**: `web/tests/audit-product-journeys.spec.ts` (lines `317-320`)
- **Category**: `Test Correctness & Accessibility Auditing`
- **Evidence**: Lines 317-320 check `if (path.startsWith('/signin/') || path.startsWith('/workspace/purchases/')) await expect(page.locator('.account-gate')).toHaveCount(0);` after `await expect(page.locator('h1')).toBeVisible();`. For `supplier` (`/workspace/today`) and `give-credit` (`/workspace/give?organization=org-a`), `.account-gate` is not waited out, and `.account-gate` itself renders an `<h1>` ("Checking your account…").
- **Impact**: `AxeBuilder` accessibility scans and full-page screenshots for `/workspace/today` and `/workspace/give` can run against the loading `.account-gate` instead of the rendered workspace pages, silently masking real WCAG or layout regressions.
- **Recommendation**: Wait for `.account-gate` to be absent for all `/workspace/` and `/admin` routes (e.g., `if (path.startsWith('/workspace/') || path.startsWith('/admin')) await expect(page.locator('.account-gate')).toHaveCount(0);`) and assert the page-specific heading before running `AxeBuilder` and `page.screenshot`.

### 2. [MEDIUM] Unauthenticated `page.goto` tests for private-page `noindex` and `no-store` only test `/signin` after redirect

- **File**: `web/tests/health.spec.ts` (lines `47-50`)
- **Category**: `Test Correctness & Security Headers`
- **Evidence**: `health.spec.ts` (lines 47-50) calls `await page.goto('/workspace/today')` without a session cookie, and `product-quality.spec.ts` (lines 103-107) loops over `['/workspace/today', '/workspace/purchases', '/admin', '/recover']` without a session cookie. Per `access-control.spec.ts` (lines 15-19), `/workspace/*` and `/admin` return HTTP 303 redirecting to `/signin?next=...`.
- **Impact**: The assertions for `meta[name="robots"]` (`noindex,nofollow`) and `cache-control: no-store` on `/workspace/today`, `/workspace/purchases`, and `/admin` only verify the `/signin` redirect target rather than the authenticated rendered pages.
- **Recommendation**: Assert the 303 redirect's `cache-control` header directly via `request.get(path, { maxRedirects: 0 })` for unauthenticated requests, and add an authenticated check (with a session cookie and mocked `/api/v1/me`) to verify `meta[name="robots"]` and `cache-control` on rendered `/workspace/*` and `/admin` pages.

### 3. [MEDIUM] Hardcoded screenshot paths write artifacts into `../.tmp/redesign-flow/` outside Playwright output directory

- **File**: `web/tests/unified-network.spec.ts` (lines `53-89`)
- **Category**: `CI & Test Hygiene`
- **Evidence**: Lines 53, 55, 68, 86, and 89 call `page.screenshot({ path: '../.tmp/redesign-flow/...', fullPage: true })` using hardcoded relative paths outside Playwright's managed output directory.
- **Impact**: Running the test suite writes untracked PNG files into `../.tmp/redesign-flow/` inside the repository tree, which can fail in read-only CI containers or collide across repeated/parallel runs.
- **Recommendation**: Use `testInfo.outputPath(...)` (matching `web/tests/audit-product-journeys.spec.ts:329`) or remove unconditional screenshot writes unless explicitly requested via an environment flag.

### 4. [LOW] Uncaught `new URL()` exception on malformed `req.url` can crash the public-API test fixture server

- **File**: `web/test-support/public-api.mjs` (lines `8-37`)
- **Category**: `Test Support Reliability`
- **Evidence**: Line 9 calls `const url = new URL(path, 'http://127.0.0.1:5174');` inside `publicReply`, and line 34 invokes `publicReply(req.method, req.url, req.headers)` inside `createServer` without catching URL parsing errors.
- **Impact**: Any malformed request target sent to the loopback test fixture server throws an uncaught `TypeError` and crashes the shared `webServer` process for the remaining Playwright suite.
- **Recommendation**: Wrap `new URL(path, 'http://127.0.0.1:5174')` in a `try/catch` (returning `[400, { error: 'Invalid request URL.' }]`) and attach an `error` handler to `server`.

### 5. [LOW] Hardcoded past dates in `product-flows.spec.ts` risk future-date validation failures

- **File**: `web/tests/product-flows.spec.ts` (lines `156, 741-742`)
- **Category**: `Test Maintainability & Time-Bomb Data`
- **Evidence**: Line 156 fills `Expires` with `'2026-08-30T12:00'`, and lines 741-742 fill `Pay before` with `'2026-10-30'` and `If unpaid, Kredit may debit their bank after` with `'2026-10-31T09:00'`, whereas lines 45-49 define `futureDue()` specifically to compute relative future dates.
- **Impact**: Hardcoded 2026 dates are already in the past as of 2026-12-26 and will fail if client-side or schema validation enforces future dates on risk-hold expiration or drawdown due dates.
- **Recommendation**: Use `futureDue()` (and a relative future helper for `Expires`) instead of hardcoded calendar dates in `product-flows.spec.ts`.

### 6. [LOW] Unvalidated `EDITORIAL_FIXTURE_PORT` can silently bind ephemeral port `0`

- **File**: `web/tests/publication-rendering.spec.ts` (lines `17-37`)
- **Category**: `Test Harness Robustness`
- **Evidence**: Line 35 calls `api.listen(Number(process.env.EDITORIAL_FIXTURE_PORT), '127.0.0.1', resolve)` without validating that `EDITORIAL_FIXTURE_PORT` parses to a valid TCP port (1-65535).
- **Impact**: If `EDITORIAL_FIXTURE_PORT` is set to a non-numeric value, `Number(...)` evaluates to `NaN` and Node silently binds an ephemeral port (`0`), causing mismatch with the preview server's configured API URL.
- **Recommendation**: Validate `const port = Number(process.env.EDITORIAL_FIXTURE_PORT); if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error(...)` before calling `api.listen`.

## World-Class Recommendations

- Add real-stack mutation coverage to `web/tests/real-stack-financial.spec.ts` (creating a credit request, buyer acceptance, recording a payment with `Idempotency-Key` replay) so end-to-end financial state transitions are verified against the real Go API + PostgreSQL stack, not only `page.route` mocks.
- Split pure unit tests (`audit-reliability-unit.spec.ts`, `money.spec.ts`, `proxy-input-boundaries.spec.ts`, `audit-page-cache.spec.ts`, `network-navigation.spec.ts`) into a fast `node --test` or non-browser Playwright project so they run in milliseconds without launching Chromium or Vite dev servers.
- Replace hardcoded guide/link counts (e.g., `12` in `audit-completion.spec.ts` and `content-seo.spec.ts`, `13` in `admin-section.spec.ts`) with imports from the source registries or structural assertions so editorial/navigation additions do not cause spurious test failures.

## Files Assigned

- `web/test-support/public-api.mjs`
- `web/test-support/public-api.test.mjs`
- `web/tests/access-control.spec.ts`
- `web/tests/accessibility.spec.ts`
- `web/tests/account-safety-outage.spec.ts`
- `web/tests/admin-controls-retry.spec.ts`
- `web/tests/admin-outage.spec.ts`
- `web/tests/admin-section.spec.ts`
- `web/tests/admin-workflows.spec.ts`
- `web/tests/article-drafts.spec.ts`
- `web/tests/audit-completion.spec.ts`
- `web/tests/audit-fixes.spec.ts`
- `web/tests/audit-page-cache.spec.ts`
- `web/tests/audit-product-journeys.spec.ts`
- `web/tests/audit-public-integrity.spec.ts`
- `web/tests/audit-reliability-unit.spec.ts`
- `web/tests/audit-route-discovery.spec.ts`
- `web/tests/business-settings.spec.ts`
- `web/tests/completion-history.spec.ts`
- `web/tests/content-seo.spec.ts`
- `web/tests/customer-limit-recovery.spec.ts`
- `web/tests/demo-readiness.spec.ts`
- `web/tests/dispute-detail-outage.spec.ts`
- `web/tests/fee-operations-recovery.spec.ts`
- `web/tests/financial-completion.spec.ts`
- `web/tests/health.spec.ts`
- `web/tests/healthz.spec.ts`
- `web/tests/money.spec.ts`
- `web/tests/network-navigation.spec.ts`
- `web/tests/notification-history-outage.spec.ts`
- `web/tests/privacy-partial-approval.spec.ts`
- `web/tests/product-flows.spec.ts`
- `web/tests/product-quality.spec.ts`
- `web/tests/proxy-input-boundaries.spec.ts`
- `web/tests/public-money-links.spec.ts`
- `web/tests/public-security-content.spec.ts`
- `web/tests/publication-rendering.spec.ts`
- `web/tests/real-stack-financial.spec.ts`
- `web/tests/registration-recovery.spec.ts`
- `web/tests/sign-in.spec.ts`
- `web/tests/unified-network.spec.ts`
- `web/tests/website-editor.spec.ts`
- `web/tests/workspace-audit.spec.ts`
- `web/tests/workspace-network.spec.ts`
