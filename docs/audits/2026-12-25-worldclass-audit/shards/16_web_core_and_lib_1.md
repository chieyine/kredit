# Audit Shard: `16_web_core_and_lib_1`

- **Wave**: 4
- **Base commit**: `dfc97d6`
- **Files in shard**: 75 (13470 lines)
- **Files inspected**: 75
- **Findings**: 23 (critical: 0, high: 2, medium: 10, low: 11)

## Summary

Exhaustively inspected all 75 files in shard `16_web_core_and_lib_1` (note: working tree HEAD is `d2c5ab9`, containing audit checkpoint docs added on top of `dfc97d6`; product code matches `dfc97d6`). Avoided reporting fixes already shipped in `18f799d`..`dfc97d6` (`BODY_SIZE_LIMIT` 413 handling, `ADDRESS_HEADER` warning, `DisputeDetail` per-file hash upload intent, `FeeAuthorization` per-action intent, `FeeOperations` `not_received` action, and `payment_claim_*` user-copy codes). Verified clean areas: zero `innerHTML`/`outerHTML`/`document.write`/`eval` sinks; `Deck.svelte` `{@html}` renders only hardcoded titles in `web/src/lib/deck/{investor,manufacturer}.ts`; `AuthGate.svelte` fails closed and clears private browser storage on 401; `business-time.ts` `lagosISO` prevents calendar rollover; `manifest.webmanifest` `/workspace/sales/new` route exists; `FeeInvoices.svelte` `deducted_kobo` matches `internal/billing/invoices.go`; and existing `web/build` emits `connect-src 'self'`. Highest-priority findings (2 High, 10 Medium, 10 Low): shared-endpoint `MutationIntent` deadlocks and missing `userID` scoping across `consumer.ts`, `FeeOperations.svelte`, `FeeAuthorization.svelte`, and `PlatformGovernance.svelte`; missing persistent `MutationIntent` on `IdentityChecks.svelte` and `RepaymentCustomer.svelte` BVN/OTP/CAC calls; `ConsumerPurchase.svelte` browser-timezone timestamp parsing and stale claim-selector state; `DSA.svelte` unconditional submission/auditing of draft reward rules; `ConsumerSales.svelte` missing race guards on admin restriction forms; `FeeAuthorization.svelte` unconditional `authorization_url` link; `mutation.ts` retry-clearing UX ambiguity; `hooks.server.ts` proxy-header/signing-key hardening gaps; `RetainedAccounts.svelte` unconfirmed removal of live reconciliation accounts; `PlatformGovernance.svelte` post-commit refresh masking successful ownership transfer; and `svelte.config.js`/`vercel.json` CSP and static-asset header gaps.

## Findings

### 1. [HIGH] Identity checks and BVN repayment-customer registration bypass persistent MutationIntent idempotency

- **File**: `web/src/lib/components/IdentityChecks.svelte` (lines `76-96,109-125`)
- **Category**: `Financial & Ledger Correctness / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/IdentityChecks.svelte:82` calls `adminPost(...)` for `phone_start` (Mono NIN OTP), `phone_verify`, `business_lookup` (paid CAC check), `approve`/`reject`/`retry` (authority decisions), and document upload (line 117). `web/src/lib/components/RepaymentCustomer.svelte:18` calls `adminPost(...)` with shareholder BVN to register a Mono repayment customer. `web/src/lib/admin-client.ts:62` generates a fresh `idempotencyKey()` on every `adminPost` call. Both endpoints are listed in `requiresIdempotencyKey` (`internal/web/server.go:371-372`).
- **Impact**: On flaky mobile connections, if a request commits server-side (or dispatches to Mono) and times out before the response reaches the browser, retrying sends a brand-new `Idempotency-Key`. Even though `RepaymentCustomer.svelte:28` warns the setup is unconfirmed, retrying bypasses idempotency deduplication — risking duplicate SMS/OTP sends, duplicate paid Mono lookups, duplicate document uploads, or repeated BVN submissions.
- **Recommendation**: Replace `adminPost` in both `IdentityChecks.svelte` and `RepaymentCustomer.svelte` (and `admin/repayment-customer` flows) with `MutationIntent` scoped by `account.userID`, check ID, and action (and file SHA-256 hash for document uploads, matching `DisputeDetail.svelte:74-77`). Expose an explicit recovery-reference / retry-same-request UI when outcome is `unknown`.

### 2. [HIGH] Shared-endpoint MutationIntent deadlocks and missing userID scoping across financial and admin flows

- **File**: `web/src/lib/consumer.ts` (lines `246-252`)
- **Category**: `Reliability & Concurrency / Security & Auth`
- **Evidence**: `web/src/lib/consumer.ts:246` hardcodes `new MutationIntent('consumer', url)` (shared by `ConsumerPurchase.svelte:32`, `ConsumerSales.svelte:26`, and `DSA.svelte:98`). `web/src/lib/components/FeeOperations.svelte:131` uses `new MutationIntent('fee-operation', endpoint)` across all actions (`bank`, `clear_review`, `reconcile`, `not_received`, `reversed`). `web/src/lib/components/FeeAuthorization.svelte:86` (`fee-authorization:${kind}:${id}`) and `web/src/lib/components/PlatformGovernance.svelte:33,71` (`platform-governance`, `platform-transfer`) omit `account.userID` (unlike `DisputeDetail.svelte:13-14,77`).
- **Impact**: Two concrete failures: (1) In `DSA.svelte`, `ConsumerPurchase.svelte`, and `FeeOperations.svelte`, a single timed-out or unconfirmed request deadlocks every other operation on the same endpoint — blocking urgent actions such as suspending an agent, cancelling an unsent payout, reporting a purchase problem, reversing a payment, or clearing a debit review. (2) Omitting `account.userID` from `MutationIntent` scopes lets a second user who signs in via `/signin` in the same browser tab (without calling `signOut()` or hitting an `AuthGate` 401 redirect) inherit the previous user's unresolved `Idempotency-Key` recovery reference and blocked state in `sessionStorage`.
- **Recommendation**: Require `userID` as a mandatory prefix in `MutationIntent` (or scope inside `web/src/lib/api/mutation.ts` from `ACCOUNT_CONTEXT`), and include action + target record ID in every scope (`consumer:${userID}:${action}:${id}`, `dsa:${userID}:${action}:${id}`, `fee-operation:${userID}:${action}:${id}`, `fee-authorization:${userID}:${kind}:${id}`, `platform-governance:${userID}`, `platform-transfer:${userID}`), matching the pattern already used in `FeeAuthorization.svelte:86` and `DisputeDetail.svelte:13-14`.

### 3. [MEDIUM] Proxy hook omits x-forwarded-host/proto stripping, untrimmed signing key, and env-check alignment

- **File**: `web/src/hooks.server.ts` (lines `13-16,61-106,119-123`)
- **Category**: `Security & Auth / Infra & Config`
- **Evidence**: `web/src/hooks.server.ts:69-81` strips `x-forwarded-for`, `x-real-ip`, `cf-connecting-ip`, `true-client-ip`, `forwarded`, and `x-kredit-client-*`, but does not strip `x-forwarded-host` or `x-forwarded-proto`. Line 104 passes `env.FRONTEND_PROXY_SIGNING_KEY` untrimmed to `createHmac`, while `internal/web/server.go:903` calls `strings.TrimSpace(s.config.FrontendProxySigningKey)`. Line 61 (`new URL(event.url.pathname + event.url.search, upstream)`) drops any path prefix on `API_INTERNAL_URL`. Line 13 gates its `ADDRESS_HEADER` warning on `env.NODE_ENV === 'production'`, while `web/src/lib/server/legal-config.ts:12` checks `env.APP_ENV`. Also, commit `57b1778` already added the `ADDRESS_HEADER` warning, so this finding notes that warning-only still signs the proxy's own IP if `ADDRESS_HEADER` is unset behind a reverse proxy.
- **Impact**: A trailing newline/space in `FRONTEND_PROXY_SIGNING_KEY` causes silent HMAC mismatch between SvelteKit and Go, collapsing client IP rate-limiting to the ingress peer. Unstripped `x-forwarded-host`/`x-forwarded-proto` trust browser-supplied values if any upstream handler or middleware reads them. Without `ADDRESS_HEADER` in a proxied Node deployment, signing `event.getClientAddress()` still puts all visitors in a single rate-limit bucket (self-DoS).
- **Recommendation**: Trim `env.FRONTEND_PROXY_SIGNING_KEY` consistently before signing; add `x-forwarded-host` and `x-forwarded-proto` to the stripped header list (and optionally set `x-forwarded-proto` from `event.url.protocol`); re-apply `SECURITY_HEADERS` on `/api/` responses as defense-in-depth if upstream omits any header; align production env checks (`NODE_ENV` vs `APP_ENV`); and consider omitting the `x-kredit-client-*` signature (or failing startup) when `APP_ENV === 'production' && !env.VERCEL && !env.ADDRESS_HEADER`.

### 4. [MEDIUM] Retry clearing on nothingChanged/executed:false can report an already-committed first attempt as unchanged

- **File**: `web/src/lib/api/mutation.ts` (lines `173-205`)
- **Category**: `Financial & Ledger Correctness / Reliability & Concurrency`
- **Evidence**: `web/src/lib/api/mutation.ts:173-205` clears the saved `MutationIntent` when `wasUnresolved` is `true` on `409 purchase_changed`, `409 financial_difference_unresolved`, and on any `error.nothingChanged` (`executed: false`) response except HTTP `423`/`429`. Note that `internal/web/server.go:220-239` returns `403 organization_forbidden` and `423 organization_suspended` before `Idempotency.Reserve`.
- **Impact**: If attempt 1 timed out after actually committing and changing the record state, then on attempt 2 a pre-idempotency refusal carrying `executed: false` only guarantees that *attempt 2* made no write — not attempt 1. Clearing the saved intent and displaying `"This was not accepted, and nothing was changed"` can mislead an operator or customer into re-submitting a financial change that already succeeded.
- **Recommendation**: When `wasUnresolved` is `true`, adjust cleared-intent messaging to warn that the *earlier* attempt may still have succeeded and require refreshing and verifying the record history before starting a new submission; keep the saved intent if any ambiguity exists about whether attempt 1 reached commit.

### 5. [MEDIUM] Clearing claim selector in ConsumerPurchase retains stale claim amount, reference, and timestamp

- **File**: `web/src/lib/components/ConsumerPurchase.svelte` (lines `107-115,348-355`)
- **Category**: `Financial & Ledger Correctness / Frontend UX`
- **Evidence**: In `web/src/lib/components/ConsumerPurchase.svelte:107-115`: `useClaim(id)` sets `related = id`, and only updates `amount`, `reference`, and `occurred` inside `if (e) { ... }`. When the retailer switches the `<select>` back to `""` (`"Record a separate receipt"`, line 351), the previous claim's `amount`, `reference`, and `occurred` remain populated.
- **Impact**: A retailer who previews a pending customer payment claim in the dropdown and then switches back to recording a separate receipt can accidentally submit the unverified claim's exact amount, bank reference, and timestamp as a standalone confirmed payment with `related_id: ""`, leaving the claim unresolved and risking duplicate recording.
- **Recommendation**: In `useClaim(id)`, add an `else` branch that resets `amount = ''`, `reference = ''`, and `occurred = ''` whenever `id` does not match a pending claim. Also validate `kobo(amount) > 0` client-side (matching `internal/consumer/actions.go:46`).

### 6. [MEDIUM] ConsumerPurchase parses payment/claim/refund timestamps in browser local timezone instead of Africa/Lagos

- **File**: `web/src/lib/components/ConsumerPurchase.svelte` (lines `133-136,369`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: `web/src/lib/components/ConsumerPurchase.svelte:135` computes `body.occurred_at = found?.occurred_at ?? new Date(occurred).toISOString()` from a `<input type="datetime-local">` field (line 369). By contrast, `FeeOperations.svelte:144` uses `actualPaymentTime(date)` / `lagosISO()` (`web/src/lib/business-time.ts:25-30`, fixed UTC+1 `Africa/Lagos`).
- **Impact**: `new Date(occurred)` parses the wall-clock value in the browser's OS timezone rather than `Africa/Lagos`. Users travelling or on UTC-configured devices submit timestamps shifted by their offset into immutable `consumer_events`, causing valid payments to be rejected against `internal/consumer/actions.go:46` (`before accepted_at` or `future`) or persisted with the wrong effective payment/refund date. Empty or malformed input throws raw `RangeError: Invalid time value` instead of user-facing validation copy.
- **Recommendation**: Reuse `actualPaymentTime(occurred)` from `web/src/lib/financial-input.ts` (which enforces `Africa/Lagos` `+01:00`, rejects invalid calendar rollovers, and rejects future timestamps) and label the field `"When money moved (Lagos time)"`.

### 7. [MEDIUM] Missing request cancellation and org-match guards in ConsumerSales allow cross-org admin form overwrites

- **File**: `web/src/lib/components/ConsumerSales.svelte` (lines `68-81,108-162`)
- **Category**: `Tenant Isolation & RLS / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/ConsumerSales.svelte:150-162` (`loadSettings()`), lines `68-81` (`more()`), and lines `108-148` (`connectBank()`/`saveSettings()`) issue requests without `LatestRequest` / `AbortController` or checking that `org` still matches the requested ID when responses resolve.
- **Impact**: In admin mode, typing Organization A, clicking `"Load restriction"`, and changing the input to Organization B before the request completes lets Organization A's `enabled` flag and `review_evidence` overwrite the form while `org` points to Organization B — allowing an admin to apply A's exception decision to B. Similarly, stale `more()` responses can append results across switched orgs or after a refresh.
- **Recommendation**: Use `LatestRequest` (already in `web/src/lib/api/reliable.ts`) for `load()`, `more()`, and `loadSettings()`, capture `const targetOrg = org` before awaiting, clear `enabled`/`evidence` and tie loaded restriction state to `loadedSettingsOrg === org`, and disable `"Save exception decision"` unless the loaded restriction matches the current `org`.

### 8. [MEDIUM] DSA admin confirm() always submits and audits draft reward rules on unrelated payout and agent actions

- **File**: `web/src/lib/components/DSA.svelte` (lines `227-252,419-434`)
- **Category**: `Financial & Ledger Correctness / Security & Auth`
- **Evidence**: `web/src/lib/components/DSA.svelte:227-248` (`confirm()`) unconditionally builds and sends `rules: { version, enabled, onboarding_kobo: kobo(onboarding), activation_kobo: kobo(activation), threshold_kobo: kobo(threshold), share_bps: Math.round(share * 100), share_months: months, initial_limit: initial }` for every admin action (`agent`, `referral`, `prepare`, `paid`, `cancel`, `rules`). On the server, `internal/referrals/store.go:193` writes `"rules": in.Rules` into `app.audit_events` for all those actions.
- **Impact**: Accidental or draft edits inside the `"Change future referral rewards"` `<details>` panel get permanently recorded in the immutable audit event of unrelated payout/agent/referral decisions, polluting audit evidence. Worse, a temporarily invalid or blank draft amount causes `kobo(...)` to throw and blocks urgent admin actions (e.g., suspending an agent or cancelling a payout), and clearing `share` sends `NaN` serialized as `null`.
- **Recommendation**: Include `rules` in the payload only when `action === 'rules'`, and validate `Number.isFinite(share) && share >= 0 && share <= 50` before computing `Math.round(share * 100)`. Likewise omit unrelated fields (`bank_reference`, `status`, `onboarding_limit`, `blocked`) for actions that do not use them.

### 9. [MEDIUM] FeeAuthorization displays external bank-permission link regardless of authorization state

- **File**: `web/src/lib/components/FeeAuthorization.svelte` (lines `180-184`)
- **Category**: `Security & Auth / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/FeeAuthorization.svelte:180-183` renders `<a href={safeURL(item.authorization_url)} target="_blank" rel="noopener noreferrer">Give permission with the bank</a>` whenever `authorization_url` is populated, with no `item.state` guard. `internal/billing/authorized.go:40` selects `authorization_url` unconditionally without clearing it for terminal or paused states.
- **Impact**: If a fee authorization is `cancelled`, `paused`, or already `ready`, users can still be shown an external bank-permission link pointing to an obsolete/cancelled setup URL, inviting unnecessary or conflicting bank authorizations.
- **Recommendation**: Restrict the bank-permission link to states that actually require customer authorization (e.g., `item.state === 'mandate_pending'`), and clear or suppress `authorization_url` server-side when transitioning to `cancelled`, `paused`, or `ready`. Also parse `ceiling` with `parseNaira` from `$lib/money` (lines 122-128) for consistency with comma-formatted amounts and add `maxlength` / `normalizeNigerianPhone` on `email`/`phone` (lines 203-204).

### 10. [MEDIUM] PlatformGovernance reports committed ownership transfers as failed when post-commit refresh errors

- **File**: `web/src/lib/components/PlatformGovernance.svelte` (lines `10,45-54,85-93,110-130`)
- **Category**: `Reliability & Concurrency / Frontend UX`
- **Evidence**: `web/src/lib/components/PlatformGovernance.svelte:51` and `:90` call `await onchanged()` inside the same `try` block as the irreversible `governanceIntent.run(...)` and `transferIntent.run(...)` mutations, with catch blocks unconditionally setting `error = 'That change was not saved.'` / `'Ownership was not handed over.'` (lines 53, 92). Additionally, `error = $bindable('')` (line 10) is shared between the parent page and both modal dialogs and is not cleared when opening a modal (lines 114-129).
- **Impact**: If an irreversible ownership handover or governance mode switch succeeds on the server and the subsequent `onchanged()` refresh fails (common on transient network drops), the UI simultaneously displays a false failure error (`"Ownership was not handed over."`) while `message` claims success — risking panic retries during platform ownership transfer. Unrelated parent errors also bleed into the modals.
- **Recommendation**: Separate the mutation `try/catch` from the post-commit `onchanged()` refresh (if refresh fails after commit, report `"Ownership handed over, but the page could not refresh. Reload to confirm."`). Use modal-local error state cleared on open instead of sharing the parent's `bind:error`. Also check `govReason.trim().length >= 8`, `transferConfirmed`, and non-empty `targetUserId` in the submit handlers before sending.

### 11. [MEDIUM] RetainedAccounts allows unconfirmed removal of live reconciliation accounts and re-parses JSON every keystroke

- **File**: `web/src/lib/components/RetainedAccounts.svelte` (lines `19-38,61-119`)
- **Category**: `Financial & Ledger Correctness / Frontend UX`
- **Evidence**: `web/src/lib/components/RetainedAccounts.svelte:19-38` re-parses `JSON.parse(value)` and replaces the entire `accounts` array inside `$effect` on every `changed()` write (triggered on every keystroke via `oninput={changed}`). Line 61 uses `{#each accounts as account, index (index)}` with a `remove(index)` button (line 112) that deletes immediately with no confirmation dialog. Switching `account.adapter` (line 63) never clears obsolete fields (`endpoint`, `api_key`, `contract_code`, `partial`). Line 22 rejects `parsed.length > 8` with the generic unreadable-accounts error.
- **Impact**: One accidental click on `"Remove this saved account"` removes a live retained provider account immediately — halting reconciliation and status checks for unfinished financial collections/payouts as noted in line 117. Index keys cause DOM/focus/validation reuse across shifted entries after removal, and full array replacement on every keystroke risks cursor jumps and IME glitches.
- **Recommendation**: Track the last serialized string emitted by `changed()` so `$effect` skips re-parsing internal updates; key rows by a stable local ID; require explicit confirmation (or `OwnerDialog`) showing pending-work impact before removing a retained account; prune obsolete fields when `adapter` changes; and display a distinct message when the 8-account limit is reached.

### 12. [MEDIUM] CSP missing explicit object-src/frame-src/worker-src and vercel.json omits static-asset security headers

- **File**: `web/svelte.config.js` (lines `14-26`)
- **Category**: `Infra & Config / Security & Auth`
- **Evidence**: `web/svelte.config.js:14-26` omits explicit `'object-src': ['none']`, `'frame-src': ['none']`, and `'worker-src': ['self']` directives, and evaluates `process.env.NODE_ENV === 'production'` at config-load time (evaluating `svelte.config.js` directly when `NODE_ENV` is unset yields `connect-src: ['self', 'ws:', 'wss:']`; current `web/build` verified as `['self']`). `web/vercel.json:1-6` configures no `headers` block for static assets served directly outside `hooks.server.ts`.
- **Impact**: Static assets served directly on Vercel/CDN (including HTML files in `web/static/`, SVGs, fonts, and manifest) bypass `hooks.server.ts` security headers (`X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy`, `HSTS`). Omitting explicit `object-src 'none'` / `frame-src 'none'` weakens CSP defense-in-depth, and relying on ambient `NODE_ENV` at config-load time makes `connect-src` fragile outside `vite build`.
- **Recommendation**: Add `'object-src': ['none']`, `'frame-src': ['none']`, and `'worker-src': ['self']` explicitly to `kit.csp.directives`. Gate `ws:`/`wss:` on an explicit dev-server check (`process.env.NODE_ENV === 'development'` or Vite dev detection rather than `!== 'production'`). Add security headers to `web/vercel.json` covering static responses (matching `SECURITY_HEADERS` in `hooks.server.ts`).

### 13. [LOW] Brittle CSRF cookie split and incomplete /signin redirect exclusion in reliable.ts

- **File**: `web/src/lib/api/reliable.ts` (lines `216-255`)
- **Category**: `Security & Auth / Reliability & Concurrency`
- **Evidence**: `web/src/lib/api/reliable.ts:217-220` extracts `kredit_csrf` via `.split('=')[1]` instead of `.slice('kredit_csrf='.length)` (safe today only because `internal/web/auth_handlers.go:337` generates hex tokens). Lines `245-255` (`safeNext`) check `parsed.pathname !== '/signin'`, which does not block `/signin/` or percent-encoded `/%73ignin`. Lines `234-237` comment mentions `"two device preferences"` though only `kredit:low-data` is skipped.
- **Impact**: Brittle cookie parsing if token encoding ever changes to base64, and a minor redirect-loop edge case on `/signin/` or `/%73ignin`.
- **Recommendation**: Parse `kredit_csrf` using `cookie.trim().startsWith('kredit_csrf=')` and `.slice('kredit_csrf='.length)`. In `safeNext`, normalize with `decodeURIComponent` and block `/^\/signin(?:\/|$)/`. Update the comment on line 234 to match the single preserved key.

### 14. [LOW] Weak prefix check in AdminAttention and fragment-unsafe query append in BusinessNextSteps

- **File**: `web/src/lib/components/AdminAttention.svelte` (lines `8-15`)
- **Category**: `Security & Auth / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/AdminAttention.svelte:11` checks `if (!href.startsWith('/admin') || href.startsWith('//'))` without rejecting `/admin-other`, backslashes, or control characters (`\x00-\x1f`). `web/src/lib/components/BusinessNextSteps.svelte:62` appends `?organization=...` / `&organization=...` using `href.includes('?')` without accounting for URL `#fragment` segments.
- **Impact**: Weaker path validation than `BusinessNextSteps.svelte:22` and `safeNext()` in `reliable.ts:247`; in `BusinessNextSteps.svelte`, a `manage_path` containing `#section` yields a malformed URL (`/workspace/settings#section?organization=...`) where the query param is dropped into the fragment.
- **Recommendation**: In `AdminAttention.svelte`, validate with `/^\/admin(?:\/|$|\?)/.test(href) && !/[\\\x00-\x1f]/.test(href)`. In `BusinessNextSteps.svelte`, construct links via `const u = new URL(href, location.origin); u.searchParams.set('organization', organizationID);` and return `u.pathname + u.search + u.hash`.

### 15. [LOW] CommandPalette ARIA listbox violations, parent-close gap, and focus-return race on navigation

- **File**: `web/src/lib/components/CommandPalette.svelte` (lines `24-31,54-69,106-130`)
- **Category**: `Frontend UX / Accessibility`
- **Evidence**: `web/src/lib/components/CommandPalette.svelte:114-130` places `<button role="option">` inside un-annotated `<li>` children of `<ul role="listbox">`, and the search `<input>` (lines 108-113) lacks `role="combobox"`, `aria-expanded`, `aria-controls`, and `aria-activedescendant`. Lines 60-69 call `close()` (async `tick()` + `returnFocus?.focus()`) and `goto(href)` synchronously without awaiting, risking focus jumping back after navigation starts. Lines 24-30 do not close `<dialog>` or restore focus when the parent sets `open = false`. Line 56 sets `selected = -1` on `ArrowDown` when `results.length === 0`.
- **Impact**: Screen-reader users do not receive listbox/option semantics or active-option announcements while filtering admin routes; closing via parent state leaves the dialog/focus state inconsistent; and `returnFocus` races with `goto()`.
- **Recommendation**: Implement the ARIA combobox pattern (`role="combobox"`, `aria-controls`, `aria-expanded`, `aria-activedescendant`, `role="presentation"` on `<li>` or `div` options with unique IDs); accept a `restoreFocus` flag in `close(restore = true)` so `pick`/`Enter` pass `false` before `goto()`; handle `else if (!open && wasOpen)` inside `$effect` (matching `OwnerDialog.svelte`); and guard `ArrowDown` when `results.length === 0`.

### 16. [LOW] ConnectivityBanner z-index collides with sticky PortalNav; minor PortalNav a11y/CSS issues

- **File**: `web/src/lib/components/ConnectivityBanner.svelte` (lines `12-17,41-52`)
- **Category**: `Frontend UX / Accessibility`
- **Evidence**: `web/src/lib/components/ConnectivityBanner.svelte:44` uses `position: sticky; top: 0; z-index: 40;`, colliding with `PortalNav.svelte:338` (`position: sticky; top: 0; z-index: 40;`) and sitting below `.site-header` (`z-index: 50`, `app.css:359`). `update(false)` (line 15) also does not clear `restoreTimer`. Additionally, `PortalNav.svelte:169,179` emit `aria-controls={moreID}` when `#moreID` is unmounted (`moreOpen === false`), `.more-sheet` lacks backdrop click-to-close, `app.css:1563` overrides `.desktop-primary a.give` pill radius (`999px`) with `border-radius: var(--radius) !important`, and `PortalNav.svelte:418,451` duplicate the same `::after` CSS block.
- **Impact**: While scrolled on mobile/desktop, the sticky offline/restored warning is hidden beneath the nav bar, reducing visibility of offline financial-action warnings. `PortalNav` emits dangling `aria-controls` references and misses backdrop dismissal on desktop drawers.
- **Recommendation**: Raise `ConnectivityBanner` above nav bars (e.g. `z-index: 60`) and offset sticky nav or render the banner in a non-overlapping fixed/top-stack slot; clear `restoreTimer` when transitioning offline. In `PortalNav.svelte`, omit `aria-controls` when `!moreOpen`, add backdrop click handling on `.more-sheet`, remove duplicate CSS at line 451, and align `.give` button radius with the square design token or exclude `.give` in `app.css:1563`.

### 17. [LOW] Missing encodeURIComponent in ConsumerSales, ConsumerPurchase, and DSA link builders

- **File**: `web/src/lib/components/ConsumerSales.svelte` (lines `38-43`)
- **Category**: `Frontend UX / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/ConsumerPurchase.svelte:171` interpolates `${organization}` without `encodeURIComponent`. `web/src/lib/components/ConsumerSales.svelte:39-42` interpolates `${s.id}` and `${s.organization_id}` without `encodeURIComponent`. `web/src/lib/components/DSA.svelte:368` interpolates `${data.self.code}` into a hardcoded `https://kredit.ng/join?ref=...` URL without `encodeURIComponent`.
- **Impact**: Inconsistent with the rest of the codebase (`ConsumerPayments.svelte:41`, `attention.ts:20`). Non-UUID identifiers or special characters in IDs/codes would produce malformed URLs or query-parameter injection in links; hardcoded `https://kredit.ng` in `DSA.svelte` also breaks staging/local referral links.
- **Recommendation**: Wrap all interpolated IDs, org IDs, and referral codes in `encodeURIComponent(...)`, and build the referral link from `location.origin` (or a configured public site origin) when available.

### 18. [LOW] FeeInvoices lacks request cancellation, fetches empty URL on refresh, and drifts from formatKobo/types

- **File**: `web/src/lib/components/FeeInvoices.svelte` (lines `4-5,46-55,112,128-130`)
- **Category**: `Reliability & Concurrency / Financial & Ledger Correctness`
- **Evidence**: `web/src/lib/components/FeeInvoices.svelte:54` calls `checkedJSON(source, record)` without an `AbortSignal` (same omission in `FeeOperations.svelte:54`, `AdminAttention.svelte:19`, and `IdentityChecks.svelte:34`). Line 112 (`Refresh bills`) calls `load(url)` unconditionally even when `url` is empty (fetching the current HTML page). Line 47 divides integer kobo by `100` in float instead of using `formatKobo`. Line 4 (`Line` type) omits `deducted_kobo` parsed at line 81 (confirmed present in `internal/billing/invoices.go:24`). Line 129 labels every fee type other than `'base_service'` as `'Collection fee'`.
- **Impact**: Unnecessary bandwidth/teardown overhead on org switches, a broken refresh call when no business is selected, minor currency formatter drift away from the BigInt-safe helper, TS type drift, and silent mislabelling of any future fee type.
- **Recommendation**: Use `LatestRequest` + `AbortSignal` across `FeeInvoices.svelte`, `FeeOperations.svelte`, `AdminAttention.svelte`, and `IdentityChecks.svelte`; disable `"Refresh bills"` and guard `if (!source)` when `url` is empty; switch to `formatKobo` from `$lib/money`; add `deducted_kobo: number` to `Line`; and map unknown fee types cleanly with `productLabel(line.type)`.

### 19. [LOW] IdentityChecks phone maxlength truncates formatted Nigerian numbers and skips client file validation

- **File**: `web/src/lib/components/IdentityChecks.svelte` (lines `56-64,91,109-125,224-230`)
- **Category**: `Frontend UX / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/IdentityChecks.svelte:229` sets `maxlength="14"` on the NIN-linked phone input without calling `normalizeNigerianPhone()`. Lines 109-119 (`upload()`) omit `file.size === 0` and MIME allowlist checks (unlike `DisputeDetail.svelte:55-61`) and assume `String(reader.result).split(',')[1]` is non-empty. Lines 57-63 call `record(c.safe_result)` three times per row (which throws for the entire list if `safe_result` is ever null/missing). Lines 192-194 reuse `values[item.id]` across review evidence and input flows, and line 91 displays `"Check saved..."` even after OTP send or rejection.
- **Impact**: Valid formatted Nigerian phone numbers like `+234 803 123 4567` (17 chars) or `234-803-123-4567` (16 chars) are silently truncated by `maxlength="14"`, causing frustrating verification failures. Empty or unsupported file selections hit the backend unnecessarily (and leave no retry path without re-selecting a different file). If `safe_result` is unexpectedly null, the entire checks screen crashes.
- **Recommendation**: Raise `maxlength` to `20` and normalize with `normalizeNigerianPhone()` before posting; validate `file.size > 0`, `file.size <= 2 * 1024 * 1024`, allowed MIME types, and non-empty base64 payload; parse `safe_result` once defensively (defaulting to `{}` when null); disable `phone_start` while an OTP operation is pending if the backend forbids overlapping starts; and tailor completion copy per action.

### 20. [LOW] Money.svelte abbreviated mode truncates BigInt division and drops sign on sub-naira negative values

- **File**: `web/src/lib/components/Money.svelte` (lines `8-16`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: `web/src/lib/components/Money.svelte:11` passes `amount / 100n` (BigInt integer division, which truncates toward zero) directly to `Intl.NumberFormat('en-NG', { notation: 'compact', maximumFractionDigits: 1 })`.
- **Impact**: In `abbreviated` mode, sub-naira negative amounts (e.g., `-99n`, `-₦0.99`) truncate to `0n` and render `₦0` (dropping both the minus sign and magnitude), and amounts like `15090n` (`₦150.90`) truncate to `₦150` instead of `₦150.9`.
- **Recommendation**: Convert exact kobo to a signed decimal value preserving fractional kobo (or format with full `formatKobo` whenever `|amount| < 100_000n` so small amounts and signs are never truncated by compact notation).

### 21. [LOW] NotificationHistory omits Africa/Lagos timezone, hides active filter state, and uses index keys

- **File**: `web/src/lib/components/NotificationHistory.svelte` (lines `91-96,162-164,245-262`)
- **Category**: `Frontend UX / Accessibility / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/NotificationHistory.svelte:94` calls `toLocaleString('en-NG', { dateStyle: 'medium', timeStyle: 'short' })` without `timeZone: 'Africa/Lagos'`. Lines 246 and 258-262 style `.toolbar` background as `var(--color-primary)` (`#be4227` in light mode) and `button.active` background and border as `var(--color-accent)` (also `#be4227`). Line 163 keys the filtered list by index (`{#each visible as item, i (i)}`) instead of `item.id`.
- **Impact**: Timestamps render in the viewer's device timezone instead of the contractual Lagos clock (`business-time.ts:1`); the active filter button loses its border and has zero contrast distinction against the toolbar background; and index keys reuse DOM nodes across filter switches.
- **Recommendation**: Reuse `readableDateTime()` from `$lib/datetime` (enforces `Africa/Lagos`); style `button.active` with `background: var(--color-on-primary); color: var(--color-primary);` for unmistakable active state contrast; and key the list by `(item.id)`.

### 22. [LOW] Targeted minor defects across PublishedLegalDocument, attention, dialogs, admin-client, and list keys

- **File**: `web/src/lib/components/PublishedLegalDocument.svelte` (lines `8-16`)
- **Category**: `Frontend UX / Accessibility / Reliability & Concurrency`
- **Evidence**: Multiple concrete minor defects: (1) `web/src/lib/components/PublishedLegalDocument.svelte:10` regex `https?:\/\/[^\s)]+` captures trailing sentence punctuation (`.`, `,`, `;`) into `<a href>`. (2) `web/src/lib/attention.ts:55,63` falls back to `item.id` (an obligation ID) when `credit_request_id` is empty, creating broken `/workspace/sales/{obligation_id}` links. (3) `web/src/lib/admin-client.ts:49` silently coerces missing/non-numeric `current_version` to `0` instead of throwing. (4) `web/src/lib/api/onboarding-settings.ts:39` reads `window.location.search` in a default parameter (unsafe if called during SSR). (5) `web/src/lib/components/OwnerDialog.svelte:36-53` does not close/restore focus on unmount when mounted with `open={true}` (as in `PlatformSettingHistory.svelte:26`); `ProtectedActionDialog.svelte:23-39` and `PaymentReview.svelte:21-24` never restore focus (`PaymentReview` also hardcodes `id="payment-review-title"`). (6) Index-keyed `{#each}` on dynamic/record lists at `ConsumerSales.svelte:263`, `DSA.svelte:439,463`, and `PlatformSettingHistory.svelte:50` (and `NotificationHistory.svelte:163`). (7) `PersonalSaleOptions.svelte:21` checks `options.deposit !== '0'` (shows Deposit date for `'0.00'`); `ConsumerPayments.svelte:23` leaves stale data if `organizationID` becomes `''`; `FeedbackPrompt.svelte:154` sets `cursor: wait` even when `completed === true`.
- **Impact**: Broken autolinked URLs in legal pages, potential broken sale links from attention queue, silently zeroed version numbers on admin command previews, lost keyboard focus after closing dialogs, and minor DOM-reuse/state artifacts across lists and forms.
- **Recommendation**: Trim trailing `[.,;:!?]` from autolinked URLs in `PublishedLegalDocument.svelte`; fallback to `/workspace/money/owed` (or skip sale link) when `credit_request_id` is absent in `attention.ts`; verify `Number.isSafeInteger(version) && version >= 0` in `admin-client.ts:49`; guard `typeof window !== 'undefined'` in `onboarding-settings.ts:39`; add unmount cleanup focus restoration to `OwnerDialog`, `ProtectedActionDialog`, and `PaymentReview` (and use `$props.id()` in `PaymentReview`); key dynamic lists by record ID (`sale.id`, `r.id`, `h.id`, `item.id`); parse deposit with `parseNaira`; clear stale state in `ConsumerPayments`; and restrict `cursor: wait` in `FeedbackPrompt` to `busy`.

### 23. [LOW] Static asset provenance metadata, shipped og-source.html, service-worker drift, and dark-theme color-scheme

- **File**: `web/static/favicon.svg` (lines `1-4`)
- **Category**: `Infra & Config / Security & Auth / Perf`
- **Evidence**: `web/static/favicon.svg`, `web/static/icon.svg`, and `web/static/icon-maskable.svg` embed `<metadata><c2pa:manifest>...</c2pa:manifest></metadata>` blobs claiming `"Claude provided this file at the request of a user..."`, inflating ~250-byte SVGs to ~5 KB each. `web/static/og-source.html` is a screenshot-generation source HTML file shipped publicly at `/og-source.html`, and `web/static/og.jpg` (50 KB) is unreferenced (`web/src/routes/+layout.svelte:75,120,132` uses `/og.png`, 341 KB). `web/src/service-worker.ts:32-46` omits `/agents` from `privatePrefixes`, calls `self.clients.claim()` outside `event.waitUntil(...)` (line 22), and matches against all caches rather than `shellCache` (line 54). `web/src/app.html:6` and `web/src/app.css:101` lock `color-scheme: only light` even on dark `.public-route` pages, and `app.css:236` hardcodes light-theme terracotta focus shadow `rgb(190 66 39 / 0.16)`.
- **Impact**: Publicly exposes AI authoring provenance metadata and wastes bandwidth on every favicon/icon fetch; serves an unnecessary internal HTML file without security headers at `/og-source.html`; creates minor service-worker lifecycle/prefix drift versus `page-cache.ts`; and yields light native scrollbars/controls on the dark marketing theme.
- **Recommendation**: Strip `<metadata>` C2PA manifests from `favicon.svg`, `icon.svg`, and `icon-maskable.svg`; move `og-source.html` out of `web/static/` (e.g., to a design/tooling folder) and remove unused `og.jpg` (or switch OG meta tags to the smaller `og.jpg` if quality is acceptable); add `/agents` and normalized prefix checks to `service-worker.ts`, wrap `self.clients.claim()` inside `event.waitUntil(...)`, and scope `caches.match` to `shellCache`; override `color-scheme: dark` on `.public-route` and derive input focus ring shadow from `var(--color-accent)` via `color-mix`.

## World-Class Recommendations

- Enforce `userID` + `action` + `resourceID` scoping directly in the `MutationIntent` constructor type/API (and add an ESLint rule banning raw `adminPost` or `new MutationIntent` without `account.userID`) so cross-action deadlocks and shared-device intent bleed cannot re-occur.
- Eliminate the final two `{@html}` usages in `Deck.svelte` by modelling slide titles as structured `{ text, emphasis?, break? }[]` segments and deleting the ESLint disable comment, achieving zero `{@html}` in UI components.
- Move security headers into a single shared definition consumed by both `hooks.server.ts` (including `/api/` fallbacks) and `vercel.json` (plus Caddy/Nginx config in `infra/`), and add a Playwright/CI smoke test verifying CSP (`object-src 'none'`, `frame-src 'none'`, `connect-src 'self'`), HSTS, `X-Frame-Options`, and `X-Content-Type-Options` on both dynamic SSR pages and static assets.
- Standardize all date/time input parsing and display across `ConsumerPurchase.svelte`, `NotificationHistory.svelte`, and `DSA.svelte` through `business-time.ts` / `datetime.ts` / `financial-input.ts`, and all currency parsing/formatting through `$lib/money` (BigInt kobo helpers) with an ESLint check flagging `new Date(input)` / `toLocaleString` without `timeZone: 'Africa/Lagos'` and raw `value / 100` money math.
- Promote `web/src/lib/components/` shared primitives into an accessible modal/list contract: unify `OwnerDialog`, `ProtectedActionDialog`, `PaymentReview`, and `CommandPalette` on one tested `<dialog>` wrapper with guaranteed unmount focus restoration and unique `$props.id()` labels, and add axe-core assertions for `CommandPalette`, `NotificationHistory`, and `PortalNav` active-state contrast in `web/tests/accessibility.spec.ts`.
- Add unit tests (Vitest or Node test runner) for pure core modules (`mutation.ts`, `reliable.ts`, `consumer.ts`, `money.ts`, `business-time.ts`, `attention.ts`, `PublishedLegalDocument.svelte` URL tokenizer) covering retry/timeout/account-switch matrices, timezone-shifted browsers (`TZ=UTC`, `TZ=America/New_York`), sub-naira negative `Money` formatting, and malformed `href` rejection.
- Replace `web/package.json` caret ranges with exact pins (or enforce Dependabot/Renovate + `pnpm audit --prod` / lockfile integrity checks in CI) and strip non-runtime design artifacts (`og-source.html`, unused `og.jpg`, C2PA metadata in SVGs) via an automated build/lint check on `web/static/`.
- Refactor large Svelte components (`ConsumerPurchase.svelte`, `DSA.svelte`, `FeeOperations.svelte`, `FeeAuthorization.svelte`, `IdentityChecks.svelte`) to extract shared typed API schemas and eliminate silent defaults — optionally generating TypeScript response decoders from `api/openapi.yaml` so drift like `FeeInvoices.Line.deducted_kobo` fails `svelte-check` immediately.

## Files Assigned

- `web/.prettierignore`
- `web/.prettierrc`
- `web/eslint.config.js`
- `web/package.json`
- `web/playwright.config.ts`
- `web/src/app.css`
- `web/src/app.d.ts`
- `web/src/app.html`
- `web/src/hooks.server.ts`
- `web/src/lib/account-context.ts`
- `web/src/lib/activity-language.ts`
- `web/src/lib/admin-client.ts`
- `web/src/lib/admin/platform-settings.ts`
- `web/src/lib/api/client.ts`
- `web/src/lib/api/mutation.ts`
- `web/src/lib/api/onboarding-settings.ts`
- `web/src/lib/api/reliable.ts`
- `web/src/lib/attention.ts`
- `web/src/lib/blog/articles.ts`
- `web/src/lib/blog/first-wave-drafts.js`
- `web/src/lib/blog/guides.js`
- `web/src/lib/business-time.ts`
- `web/src/lib/buyer-navigation.ts`
- `web/src/lib/components/AdminAttention.svelte`
- `web/src/lib/components/AuthGate.svelte`
- `web/src/lib/components/BankReturnNotice.svelte`
- `web/src/lib/components/BusinessNextSteps.svelte`
- `web/src/lib/components/CommandPalette.svelte`
- `web/src/lib/components/ConnectivityBanner.svelte`
- `web/src/lib/components/ConsumerPayments.svelte`
- `web/src/lib/components/ConsumerPurchase.svelte`
- `web/src/lib/components/ConsumerSales.svelte`
- `web/src/lib/components/DSA.svelte`
- `web/src/lib/components/Deck.svelte`
- `web/src/lib/components/DisputeDetail.svelte`
- `web/src/lib/components/DocumentLayout.svelte`
- `web/src/lib/components/DocumentUploader.svelte`
- `web/src/lib/components/FeeAuthorization.svelte`
- `web/src/lib/components/FeeInvoices.svelte`
- `web/src/lib/components/FeeOperations.svelte`
- `web/src/lib/components/FeedbackPrompt.svelte`
- `web/src/lib/components/IdentityChecks.svelte`
- `web/src/lib/components/Money.svelte`
- `web/src/lib/components/MotionObserver.svelte`
- `web/src/lib/components/NetworkChain.svelte`
- `web/src/lib/components/NetworkRolePage.svelte`
- `web/src/lib/components/NotificationHistory.svelte`
- `web/src/lib/components/OwnerDialog.svelte`
- `web/src/lib/components/PaymentReview.svelte`
- `web/src/lib/components/PersonalSaleOptions.svelte`
- `web/src/lib/components/PlatformGovernance.svelte`
- `web/src/lib/components/PlatformSettingHistory.svelte`
- `web/src/lib/components/PortalNav.svelte`
- `web/src/lib/components/ProtectedActionDialog.svelte`
- `web/src/lib/components/PublishedLegalDocument.svelte`
- `web/src/lib/components/RepaymentCustomer.svelte`
- `web/src/lib/components/ResourceNotice.svelte`
- `web/src/lib/components/RetainedAccounts.svelte`
- `web/src/service-worker.ts`
- `web/static/apple-touch-icon.png`
- `web/static/favicon.svg`
- `web/static/fonts/fraunces-opsz.woff2`
- `web/static/fonts/inter.woff2`
- `web/static/icon-192.png`
- `web/static/icon-512.png`
- `web/static/icon-maskable.svg`
- `web/static/icon.svg`
- `web/static/manifest.webmanifest`
- `web/static/og-source.html`
- `web/static/og.jpg`
- `web/static/og.png`
- `web/svelte.config.js`
- `web/tsconfig.json`
- `web/vercel.json`
- `web/vite.config.ts`
