# Audit Shard: `18_web_routes_public_auth_admin`

- **Wave**: 4
- **Base commit**: `dfc97d6`
- **Files in shard**: 106 (16907 lines)
- **Files inspected**: 106
- **Findings**: 6 (critical: 0, high: 0, medium: 3, low: 3)

## Summary

Completed an exhaustive file-by-file audit of all 106 files in shard `18_web_routes_public_auth_admin` at commit `dfc97d6`. Overall, the routes demonstrate strong security and financial-safety discipline: `jsonLd()` escapes `<` before `{@html}`, `safeNext()` blocks open redirects, `AuthGate` clears `kredit.*` browser storage on 401/sign-out, money inputs use BigInt/integer kobo helpers (`parseNaira`, `exactKobo`, `nairaInput`), and most admin/account mutations use `MutationIntent` with idempotency keys and explicit version checks. Six concrete issues were identified: one `MutationIntent` storage-key collision in `admin/controls/+page.svelte` that can lock out unrelated admin commands after an unconfirmed request, one silent decoding bug in `buyer-invitations/[token]/+page.svelte` when `trading_name` is null/omitted, misleading error messaging on client-side validation failures in `admin/billing/+page.svelte`, missing empty-code/string validation in `join/+page.svelte`, uncancelled background polling in `admin/setup/+page.svelte`, and full-shell remounting on every navigation in private layouts.

## Findings

### 1. [MEDIUM] Client-side validation errors in admin/billing are masked as unconfirmed mutations by publicError()

- **File**: `web/src/routes/admin/billing/+page.svelte` (lines `96-139`)
- **Category**: `Frontend / UX / Financial Operations`
- **Evidence**: Inside `save()`, `positiveNaira(paid, receipt.outstanding_kobo)` and `actualPaymentTime(receivedAt)` throw plain `Error` instances on invalid amounts or future timestamps, but the `catch (cause)` block calls `publicError(cause, 'The change is unconfirmed. Refresh before trying again.')`, which ignores non-`UserFacingError` messages and returns the generic fallback string.
- **Impact**: When an admin enters a payment amount exceeding `outstanding_kobo`, a zero/negative amount, or an invalid/future receipt timestamp, the UI displays `"The change is unconfirmed. Refresh before trying again."` instead of the validation reason, misleading the operator into thinking a mutation may have been sent.
- **Recommendation**: Validate `positiveNaira` and `actualPaymentTime` before calling `intent.run(...)` (or use `errorText(cause, ...)` / `UserFacingError` for client-side validation errors) so validation failures are clearly distinguished from unconfirmed network mutations.

### 2. [MEDIUM] Single shared MutationIntent key in admin/controls locks out unrelated targets after an unconfirmed command

- **File**: `web/src/routes/admin/controls/+page.svelte` (lines `4-92`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: Line 4 creates a single component-level `const intent = new MutationIntent('admin-controls', '/api/v1/ops/commands')`, which persists its `StoredIntent` under the single `sessionStorage` key `kredit.intent.v1:admin-controls:%2Fapi%2Fv1%2Fops%2Fcommands`. In `MutationIntent.run` (`web/src/lib/api/mutation.ts`), an unconfirmed (`unknown`) outcome leaves `this.saved` in `sessionStorage` and rejects any subsequent call whose payload fingerprint differs.
- **Impact**: If any protected control command (e.g., suspending one user or retrying one debit) ends with an unconfirmed network/server error, all other protected commands for different targets or actions on `/admin/controls` are blocked in that browser session for 15 minutes (or until `sessionStorage` is cleared), even when an operator switches to an unrelated target.
- **Recommendation**: Key the `MutationIntent` scope by target identity and command type (e.g., via a `Map<string, MutationIntent>` keyed by `${command_type}:${target_type}:${target_id}`), matching the pattern used in `admin/approvals/+page.svelte` and `admin/reconciliation/+page.svelte`, and surface a clear recovery link when an intent is unresolved.

### 3. [MEDIUM] Strict text(r.trading_name) decoding silently drops existingBusinesses when trading_name is null or omitted

- **File**: `web/src/routes/buyer-invitations/[token]/+page.svelte` (lines `26-40`)
- **Category**: `Frontend / UX / Data Integrity`
- **Evidence**: In `onMount`, `/api/v1/organizations` is decoded with `return { id: text(r.id), name: text(r.trading_name) || text(r.legal_name) };` and any error is swallowed by `.catch(() => {})`. In `web/src/lib/api/reliable.ts`, `text()` throws `RequestError` if the value is not a string (e.g., `null` or `undefined`).
- **Impact**: If any organization returned by `/api/v1/organizations` has an omitted or `null` `trading_name`, `text(r.trading_name)` throws and the swallowed error silently clears `existingBusinesses` to `[]`, hiding the existing-business selector and forcing an existing owner to create a duplicate business.
- **Recommendation**: Use `optionalText(r.trading_name) || text(r.legal_name)` (matching `account/suppliers/+page.svelte` and `admin/organizations/+page.svelte`) so organizations without a trading name decode cleanly.

### 4. [LOW] Full-shell AuthGate and PortalNav remount on every route change in private layouts

- **File**: `web/src/routes/admin/+layout.svelte` (lines `76-90`)
- **Category**: `Frontend / UX / Perf`
- **Evidence**: `{#key page.url.pathname}<AuthGate ...>` wraps the entire `PortalNav`, `CommandPalette`, and page content in all three private layouts.
- **Impact**: Every intra-portal route change unmounts and remounts `PortalNav`, `CommandPalette`, and `AuthGate`, triggering a fresh `GET /api/v1/me` loading screen on every navigation and discarding transient shell state (e.g., command palette state).
- **Recommendation**: Keep `AuthGate` and `PortalNav` mounted at the layout level across sub-route transitions (or re-validate `/api/v1/me` in the background on navigation without tearing down the shell), while applying `{#key page.url.pathname}` only to `{@render children()}` if per-page reset is desired. (Same pattern exists in `web/src/routes/account/+layout.svelte` line 13 and `web/src/routes/personal/+layout.svelte` line 14.)

### 5. [LOW] Uncancelled 15-second background polling in admin/setup

- **File**: `web/src/routes/admin/setup/+page.svelte` (lines `134-138`)
- **Category**: `Frontend / Reliability`
- **Evidence**: The `onMount` interval polls `/api/v1/ops/setup` every 15 seconds without an `AbortController` or `LatestRequest` guard, and continues polling even when the document is hidden.
- **Impact**: Navigating away from `/admin/setup` while a poll request is in flight leaves the fetch uncancelled, and background tabs continue issuing authenticated admin API requests every 15 seconds.
- **Recommendation**: Use `LatestRequest` with `reads.cancel()` in the `onMount` cleanup and skip polling when `document.visibilityState === 'hidden'`.

### 6. [LOW] Missing empty-code check and unvalidated String(name) cast in /join referral page

- **File**: `web/src/routes/join/+page.svelte` (lines `8-16`)
- **Category**: `Frontend / UX`
- **Evidence**: `onMount` reads `code = (new URLSearchParams(location.search).get('ref') ?? '').trim()` and unconditionally fetches `/api/v1/dsa/code/` + `encodeURIComponent(code)`, then assigns `name = String(record(v).name)`.
- **Impact**: Visiting `/join` without a `ref` query parameter issues a pointless request to `/api/v1/dsa/code/`, and if the response object omits `name`, `String(record(v).name)` renders `"undefined invited you."` instead of treating the response as incomplete.
- **Recommendation**: Check `if (!code)` before calling `read(...)` to immediately set the unavailable-link error, and decode `name` with `text(record(v).name)` from `$lib/api/reliable` so missing/non-string names fail safely.

## World-Class Recommendations

- Standardize all remaining non-`MutationIntent` admin mutations (`admin/jobs/+page.svelte`, `admin/provider-events/+page.svelte`, `admin/recovery/+page.svelte`, `admin/inbox/+page.svelte`, `admin/website/+page.svelte`, `account/notifications/+page.svelte`) onto `MutationIntent` keyed by resource/target ID so browser reloads or multi-tab retries never lose in-flight idempotency keys.
- Add an explicit client-side validation helper in `admin/billing/+page.svelte` and `admin/approvals/+page.svelte` (matching `admin/disputes/[id]/+page.svelte`) so invalid Naira inputs (`parseNaira(...) < 0` or `positiveNaira(...)` throws) are caught before `MutationIntent.run` and reported as field validation errors rather than unconfirmed-mutation alerts.
- Refactor `admin/+layout.svelte`, `account/+layout.svelte`, and `personal/+layout.svelte` so `AuthGate` and `PortalNav` persist across sub-route navigations without full-shell unmount/remount flashes, using background session checks or SvelteKit `beforeNavigate` hooks.
- Add end-to-end Playwright/Vitest tests covering `buyer-invitations/[token]` with `trading_name: null` organizations, `admin/controls` multi-target recovery after a simulated network timeout, and `admin/billing` validation error paths.

## Files Assigned

- `web/src/routes/+error.svelte`
- `web/src/routes/+layout.svelte`
- `web/src/routes/+page.server.ts`
- `web/src/routes/+page.svelte`
- `web/src/routes/account/+layout.svelte`
- `web/src/routes/account/+page.svelte`
- `web/src/routes/account/display/+page.svelte`
- `web/src/routes/account/messages/+page.svelte`
- `web/src/routes/account/notifications/+page.svelte`
- `web/src/routes/account/privacy/+page.svelte`
- `web/src/routes/account/security/+page.svelte`
- `web/src/routes/account/suppliers/+page.svelte`
- `web/src/routes/admin/+layout.svelte`
- `web/src/routes/admin/+page.svelte`
- `web/src/routes/admin/agents/+page.svelte`
- `web/src/routes/admin/analytics/+page.svelte`
- `web/src/routes/admin/approvals/+page.svelte`
- `web/src/routes/admin/attention/+page.svelte`
- `web/src/routes/admin/audit/+page.svelte`
- `web/src/routes/admin/billing/+page.svelte`
- `web/src/routes/admin/cases/+page.svelte`
- `web/src/routes/admin/cases/[id]/+page.svelte`
- `web/src/routes/admin/consumer-sales/+page.svelte`
- `web/src/routes/admin/consumer-sales/[saleID]/+page.svelte`
- `web/src/routes/admin/controls/+page.svelte`
- `web/src/routes/admin/customer-registrations/+page.svelte`
- `web/src/routes/admin/diagnostics/+page.svelte`
- `web/src/routes/admin/disputes/+page.svelte`
- `web/src/routes/admin/disputes/[id]/+page.svelte`
- `web/src/routes/admin/history/+page.svelte`
- `web/src/routes/admin/inbox/+page.svelte`
- `web/src/routes/admin/jobs/+page.svelte`
- `web/src/routes/admin/mandate-authorizations/+page.svelte`
- `web/src/routes/admin/message-submissions/+page.svelte`
- `web/src/routes/admin/money/+page.svelte`
- `web/src/routes/admin/mono/+page.svelte`
- `web/src/routes/admin/organizations/+page.svelte`
- `web/src/routes/admin/platform-settings/+page.svelte`
- `web/src/routes/admin/privacy/+page.svelte`
- `web/src/routes/admin/provider-events/+page.svelte`
- `web/src/routes/admin/provider-work/+page.svelte`
- `web/src/routes/admin/reconciliation/+page.svelte`
- `web/src/routes/admin/recovery/+page.svelte`
- `web/src/routes/admin/search/+page.svelte`
- `web/src/routes/admin/seller-settlements/+page.svelte`
- `web/src/routes/admin/settings/+page.svelte`
- `web/src/routes/admin/settlement-review/+page.svelte`
- `web/src/routes/admin/setup/+page.svelte`
- `web/src/routes/admin/team/+page.svelte`
- `web/src/routes/admin/tools/+page.svelte`
- `web/src/routes/admin/users/+page.svelte`
- `web/src/routes/admin/verification-requests/+page.svelte`
- `web/src/routes/admin/website/+page.svelte`
- `web/src/routes/blog/+layout.svelte`
- `web/src/routes/blog/+page.server.ts`
- `web/src/routes/blog/+page.svelte`
- `web/src/routes/blog/[slug]/+page.server.ts`
- `web/src/routes/blog/[slug]/+page.svelte`
- `web/src/routes/blog/rss.xml/+server.ts`
- `web/src/routes/blog/topic/[topic]/+page.server.ts`
- `web/src/routes/blog/topic/[topic]/+page.svelte`
- `web/src/routes/buyer-invitations/+layout.svelte`
- `web/src/routes/buyer-invitations/[token]/+page.svelte`
- `web/src/routes/c/+layout.svelte`
- `web/src/routes/c/[token]/+page.svelte`
- `web/src/routes/c/[token]/+page.ts`
- `web/src/routes/consumers/+page.svelte`
- `web/src/routes/contact/+page.server.ts`
- `web/src/routes/contact/+page.svelte`
- `web/src/routes/deck/+page.svelte`
- `web/src/routes/deck/investor/+page.svelte`
- `web/src/routes/demo/+page.svelte`
- `web/src/routes/demo/consumer/+page.svelte`
- `web/src/routes/distributors/+page.svelte`
- `web/src/routes/faq/+page.server.ts`
- `web/src/routes/faq/+page.svelte`
- `web/src/routes/glossary/+page.svelte`
- `web/src/routes/healthz/+server.ts`
- `web/src/routes/how-it-works/+page.svelte`
- `web/src/routes/join/+page.svelte`
- `web/src/routes/legal/complaints/+page.server.ts`
- `web/src/routes/legal/complaints/+page.svelte`
- `web/src/routes/legal/privacy/+page.server.ts`
- `web/src/routes/legal/privacy/+page.svelte`
- `web/src/routes/legal/terms/+page.server.ts`
- `web/src/routes/legal/terms/+page.svelte`
- `web/src/routes/manufacturers/+page.svelte`
- `web/src/routes/pay/+layout.svelte`
- `web/src/routes/pay/[token]/+page.svelte`
- `web/src/routes/personal/+layout.svelte`
- `web/src/routes/personal/+page.server.ts`
- `web/src/routes/personal/purchases/+page.svelte`
- `web/src/routes/personal/purchases/[saleID]/+page.svelte`
- `web/src/routes/pricing/+page.server.ts`
- `web/src/routes/pricing/+page.svelte`
- `web/src/routes/receipt/+layout.svelte`
- `web/src/routes/receipt/[public_token]/+page.svelte`
- `web/src/routes/recover/+page.svelte`
- `web/src/routes/retailers/+page.svelte`
- `web/src/routes/robots.txt/+server.ts`
- `web/src/routes/secure/+page.svelte`
- `web/src/routes/security/+page.svelte`
- `web/src/routes/signin/+page.server.ts`
- `web/src/routes/signin/+page.svelte`
- `web/src/routes/sitemap.xml/+server.ts`
- `web/src/routes/start/+page.svelte`
