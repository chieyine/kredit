# Audit Shard: `19_web_routes_workspace_1`

- **Wave**: 4
- **Base commit**: `dfc97d6`
- **Files in shard**: 18 (4818 lines)
- **Files inspected**: 18
- **Findings**: 18 (critical: 0, high: 3, medium: 13, low: 2)

## Summary

Audited all 18 files in shard `19_web_routes_workspace_1` against their imported helpers and corresponding Go backend handlers at commit `dfc97d6`. Found 3 high-severity issues (double URL-encoding in `purchases/+layout.svelte`, unscoped `<IdentityChecks>` leaking checks across businesses on `onboarding/+page.svelte`, and stale `ACTIVE` mandate status after failed cancellation in `purchases/mandates/+page.svelte`), 13 medium-severity issues (weak `invitation_url` origin checks, narrow Monnify hostname allowlist, `buyer_business_id` duplicate key collision, help retry bug, missing depositDate validation, `give` customer-refresh overwriting form edits, unnormalized phone invites, raw error leakage and `<a role="cell">` a11y issue on `money/received`, onboarding intent/empty-version/dead-MFA bugs, expired requests breaking buyer totals, amendment consent missing supplier/goods/expiry checks, and layout remounting causing stale/duplicate loads), and 2 low-severity reliability/maintainability findings. No issues already fixed in `18f799d`..`dfc97d6` are re-reported.

## Findings

### 1. [HIGH] Unscoped `<IdentityChecks>` renders across all businesses during loading, empty, or error states

- **File**: `web/src/routes/workspace/onboarding/+page.svelte` (lines `372`)
- **Category**: `Security / Tenant & Data Boundary`
- **Evidence**: Line 372 renders `<IdentityChecks subjectID={orgID} personalOnly={businessType === 'unregistered_business'} />` outside the `{#if loading} ... {:else if loadError} ... {:else if !orgID} ... {:else}` block. `IdentityChecks.svelte:144` filters with `(!subjectID || item.subject_id === subjectID)`, so an empty `orgID` skips filtering.
- **Impact**: While onboarding is loading, when the account has no organization yet, or after `loadError` (including an invalid/unauthorized `?organization=` query), the page still fetches `/api/v1/identity/checks` with `subjectID=''` and renders identity verification checks from all of the user's businesses.
- **Recommendation**: Move `<IdentityChecks>` inside the `{:else}` branch and guard it with `{#if orgID}`.

### 2. [HIGH] Double `encodeURIComponent` on bank-authorization and dispute IDs in purchasing layout

- **File**: `web/src/routes/workspace/purchases/+layout.svelte` (lines `42-55`)
- **Category**: `Bug / Reliability`
- **Evidence**: Line 42 runs `const id = encodeURIComponent(decodeURIComponent(detail[2]));`, then line 46 builds ``/api/v1/buyer/bank-authorization/${encodeURIComponent(id)}`` and line 54 builds ``/api/v1/buyer/disputes/${encodeURIComponent(id)}``. Line 50 uses `id` once (`credit-requests/${id}` / `obligations/${id}`).
- **Impact**: Any bank-authorization reference or dispute ID containing URL-reserved or percent-encoded characters is double-encoded (`%20` -> `%2520`, `+` -> `%252B`), causing 404 lookup failures when entering directly via notification links. Malformed `%` sequences also throw an unhandled `URIError` caught only as a generic error.
- **Recommendation**: Decode `detail[2]` safely (catching `URIError`) into a raw value once and apply `encodeURIComponent` exactly once at each URL interpolation site.

### 3. [HIGH] Failed mandate cancellation leaves stale `ACTIVE` status displayed after local pause commits

- **File**: `web/src/routes/workspace/purchases/mandates/+page.svelte` (lines `69-88`)
- **Category**: `Financial / Reliability`
- **Evidence**: `command()` calls `POST /api/v1/buyer/mandates/{id}/cancel`. On the backend (`internal/mandates/provider.go:387-406`), `CancelMandate` commits `PAUSED` with `cancellation_requested: true` BEFORE calling the remote provider; if the remote call fails, the endpoint returns 409. The catch block (lines 83-85) sets `error` and does NOT call `await load()`.
- **Impact**: When a remote provider cancellation fails after the local pause has already committed, the UI continues showing the mandate as `ACTIVE` with no indication that new debits were already stopped and bank cancellation is awaiting confirmation. Additionally, line 71 rejects any cancel response whose status is not strictly `CANCELLED`.
- **Recommendation**: Call `await load()` (preserving the mutation error message) in the `catch` block after a failed `cancel` so the buyer sees the authoritative `PAUSED` + `cancellation_requested` status. Also add a confirmation dialog for the destructive "Stop bank debit" action.

### 4. [MEDIUM] `{#key page.url.pathname}` remounts `<AuthGate>` on every navigation and causes stale/duplicate purchase loads

- **File**: `web/src/routes/workspace/+layout.svelte` (lines `25-39`)
- **Category**: `Performance / State Management`
- **Evidence**: `workspace/+layout.svelte:25` wraps `<AuthGate>` in `{#key page.url.pathname}`, tearing down and remounting `AuthGate` (and `PortalNav`) on every route transition. Meanwhile, line 37 keys `{@render children()}` by `page.url.pathname + page.url.search`. In `purchases/+layout.svelte`, `load()` runs only in `onMount` (lines 111-114), and line 99 calls `goto(..., { replaceState: true })` after canonicalizing `business_id`/`organization`.
- **Impact**: Every navigation inside `/workspace` flashes `"Checking your account…"` and re-fetches `/api/v1/me`. Navigating between `/workspace/purchases?business_id=A` and `?business_id=B` without changing pathname leaves `purchases/+layout.svelte`'s `selected` state stale. Direct purchase links also trigger a child remount and duplicate API fetches (up to 4 sequential round trips for dispute links).
- **Recommendation**: Remove `{#key page.url.pathname}` from around `<AuthGate>` so session verification persists across workspace navigation, make `purchases/+layout.svelte` react to URL search param changes instead of running `load()` only in `onMount`, and preserve the current subpage path in `purchases/+layout.svelte`'s `change()` handler.

### 5. [MEDIUM] Refreshing customers overwrites edited form fields from URL parameters; invite intent lacks user scope

- **File**: `web/src/routes/workspace/give/+page.svelte` (lines `135-148, 154-161`)
- **Category**: `Bug / Data Loss & Idempotency`
- **Evidence**: `load()` unconditionally overwrites `goods`, `amountText`, and `kind` from `location.search` (lines 135-140) every time it runs, including when the user clicks "Refresh customers" (lines 328-331) after inviting a new business customer. Line 154 also creates `new MutationIntent('give-invite', path)` without `account.userID`.
- **Impact**: If the seller arrived via a pre-filled link (e.g., "sell again"), edited goods or amount, and then invited a new customer and clicked "Refresh customers", their edits are wiped back to the URL query parameters.
- **Recommendation**: Hydrate form fields from URL query parameters only once on initial mount (guarded by a flag), and scope the invitation `MutationIntent` by `${account.userID}:${organizationID}`.

### 6. [MEDIUM] Weak origin/protocol validation on returned `invitation_url` before sharing

- **File**: `web/src/routes/workspace/give/+page.svelte` (lines `174-177`)
- **Category**: `Security / Validation`
- **Evidence**: `give/+page.svelte:174` only checks `url.pathname.startsWith('/buyer-invitations/')` without validating `url.protocol`, `url.origin`, or userinfo. `partners/customers/new/+page.svelte:74-81` checks `['https:', 'http:'].includes(url.protocol)`, `url.pathname.startsWith('/buyer-invitations/')`, and no userinfo, but does not check `url.origin === location.origin` (or disallow `http:` on an `https:` page).
- **Impact**: A misconfigured `PublicBaseURL`, proxy, or compromised response supplying `https://external.example/buyer-invitations/x` passes validation in both pages and is presented in the copyable input and WhatsApp share button as a trusted Kredit customer invite link (phishing vector).
- **Recommendation**: Validate `invitation_url` against `url.origin === location.origin` (or an explicit allowlisted origin when `PublicBaseURL` differs from the web origin), require `https:` when `location.protocol === 'https:'`, reject userinfo, and extract this into a shared helper used by both `give/+page.svelte` and `partners/customers/new/+page.svelte`.

### 7. [MEDIUM] Missing deposit/depositDate validation and silent disabled submit in consumer credit form

- **File**: `web/src/routes/workspace/give/+page.svelte` (lines `80-89, 480-492`)
- **Category**: `Bug / Validation & Financial UX`
- **Evidence**: `ready` (lines 80-89) does not validate `personal.depositDate` or `parseNaira(personal.deposit)` when `kind === 'person'`. Line 490 displays `dateLabel(kind === 'person' && parseNaira(personal.deposit) > 0 ? personal.depositDate : dueDate)`. Also `ready` silently disables submit for `amount > 2_500_000_000` (₦25M), short `goods`, or short `personPhone` with no inline guidance.
- **Impact**: A seller entering a deposit without choosing a deposit date sees "starting Date unavailable" in the summary and can submit an invalid request. Sellers hitting other guards (e.g., ₦25M consumer cap, 2-char item description) get a disabled button with no explanation.
- **Recommendation**: Require valid non-empty `personal.depositDate` (and `depositDate <= dueDate` / valid `parseNaira(personal.deposit) >= 0`) in `ready` whenever `personal.deposit` is entered, and render concise inline validation messages explaining why submit is disabled.

### 8. [MEDIUM] Retry button after invalid workspace error falsely shows empty-business state

- **File**: `web/src/routes/workspace/help/+page.svelte` (lines `74-75, 172`)
- **Category**: `Bug / UX & Validation`
- **Evidence**: Lines 74-75 assign `organizations = result;` before calling `organizationID = requestedWorkspace(result);`. If `requestedWorkspace` throws (e.g. invalid `?organization=` query), `organizations` is non-empty while `organizationID` is `''`. The retry button on line 172 calls `organizations.length ? loadCases() : initialize()`.
- **Impact**: Clicking "Try again" calls `loadCases()` with an empty `organizationID`, which immediately clears `error` and returns without fetching. The page then falsely tells an existing business owner: "Create a business account to send and track help requests."
- **Recommendation**: Assign `organizations = result` only after `requestedWorkspace(result)` succeeds (or change the retry handler to `organizationID ? loadCases() : initialize()`).

### 9. [MEDIUM] Raw error leakage, hidden "Open sale" link, and broken link role in payment review table

- **File**: `web/src/routes/workspace/money/received/+page.svelte` (lines `183-186, 293-299, 346-360`)
- **Category**: `Bug / Accessibility & Error Handling`
- **Evidence**: Lines 183-186 assign `reviewError = cause instanceof Error ? cause.message : ...` instead of `errorText`/`publicError`. Lines 293-299 nest the "Open sale" link inside `{#if claim.goods_description}`. Lines 346-360 place `role="cell"` directly on the `<a>` element (`<a role="cell" ...>`), and mobile CSS (`display: none` on `.table-head`) reorders cells without labels.
- **Impact**: Raw browser errors like `"Failed to fetch"` can leak into the confirmation dialog. Pending payment claims with an empty `goods_description` lose their "Open sale" link, forcing sellers to decide without inspecting the sale. Putting `role="cell"` on `<a>` overrides its semantic link role for screen-reader users.
- **Recommendation**: Use `errorText(cause, ...)` in `confirmDecision()`, render the "Open sale" link whenever `claim.credit_request_id` is present (regardless of `goods_description`), and wrap `<a>` inside `<span role="cell">` (or use a real semantic `<table>` with responsive labels).

### 10. [MEDIUM] Onboarding intent blocks contact change, empty versions show Agreed, and dead MFA link

- **File**: `web/src/routes/workspace/onboarding/+page.svelte` (lines `136-139, 280-281, 322, 356`)
- **Category**: `Bug / Idempotency & Accessibility`
- **Evidence**: Line 136 caches `new MutationIntent('onboarding', url)` per URL without user scope; clicking "Use another contact or request a new code" (line 322) leaves an unresolved `contacts/challenges` intent blocking the new contact/channel for 15 minutes. Line 356 checks `profile.terms_version === terms && profile.privacy_version === privacy` without requiring `Boolean(terms && privacy)`. Line 280 renders mutation errors with `role="status"` and `.notice` styling, and line 281 checks `message.includes('MFA')` even though `reliable.ts:104` emits `"Confirm it is you with your authenticator code, then try again."`
- **Impact**: Users who hit a timeout requesting an OTP cannot switch to another email/phone as prompted. Empty server version strings falsely display `"Agreed"` and disable consent acceptance. Errors are announced politely instead of as alerts, and the `"Open security"` MFA shortcut is dead code.
- **Recommendation**: Scope `MutationIntent` by user ID (and per contact/channel for OTP challenges, or allow clearing after user-confirmed retry), require `Boolean(terms && privacy)` before showing `"Agreed"`, split error vs success banners (`role="alert"` vs `role="status"`), and track `step_up_required` via `error.code` instead of substring matching `'MFA'`.

### 11. [MEDIUM] Duplicate key crash and silent record hiding when multiple buyer users share a `buyer_business_id`

- **File**: `web/src/routes/workspace/partners/customers/+page.svelte` (lines `43-49`)
- **Category**: `Bug / Financial Correctness`
- **Evidence**: `customers/+page.svelte:43` keys each business customer row as ``b:${firm.buyer_business_id}`` and links to `/workspace/partners/customers/${firm.buyer_business_id}`. The backend (`internal/reports/customers.go:44-49`) groups rows by `(buyer_user_id, buyer_business_id)`. `customers/[id]/+page.svelte:95` uses `customers.find((item) => item.buyer_business_id === customerID)`.
- **Impact**: When two buyer users are connected under the same `buyer_business_id`, the customers list throws a Svelte duplicate `{#each}` key error (`each_key_duplicate`), and the customer detail page silently shows only the first user's history/statement while hiding the second user's sales.
- **Recommendation**: Key business rows by `(buyer_business_id, buyer_user_id)` (e.g., ``b:${firm.buyer_business_id}:${firm.buyer_user_id}``), pass `buyer_user_id` in the detail link query string (matching `give/+page.svelte:141-145`), and disambiguate in `customers/[id]/+page.svelte` (falling back explicitly or showing an ambiguity error if omitted).

### 12. [MEDIUM] Unnormalized phone invitation target and missing org/user scoping on invite page

- **File**: `web/src/routes/workspace/partners/customers/new/+page.svelte` (lines `57-65, 93, 115`)
- **Category**: `Bug / Validation Consistency`
- **Evidence**: `partners/customers/new/+page.svelte:60` sends raw `target` when `targetType === 'phone'`, whereas `give/+page.svelte:164` calls `normalizeNigerianPhone(newPhone)`. The backend `normalizeTarget` (`internal/buyers/store.go:593-602`) only strips whitespace/punctuation and does not convert `0803...` to `+234803...`.
- **Impact**: Invitations sent with local `0803...` format produce non-E.164 targets that differ from `give/+page.svelte` invitations (`+234803...`), risking SMS/WhatsApp delivery failures, duplicate invitation records, or OTP target mismatches. Lines 93 and 115 also drop `?organization=` on back links.
- **Recommendation**: Normalize phone targets with `normalizeNigerianPhone(target)` when `targetType === 'phone'`, scope `MutationIntent` with `account.userID`, and preserve `?organization=${encodeURIComponent(organizationID)}` in both customer back links. Also share the `invitation_url` origin check with `give/+page.svelte`.

### 13. [MEDIUM] Expired/pending requests break buyer total owed; `<IdentityChecks />` is not scoped to selected business

- **File**: `web/src/routes/workspace/purchases/+page.svelte` (lines `54-71, 269`)
- **Category**: `Bug / Financial Accuracy`
- **Evidence**: The `outstanding` `$derived` allowlist (lines 59-70) treats sales with `item.obligation == null` as `0` only for `'DRAFT'`, `'SENT'`, `'BUYER_REVIEWING'`, `'BUYER_ACCEPTED'`, `'VERIFICATION_PENDING'`, `'READY_TO_RELEASE'`, `'GOODS_RELEASED'`, `'RECEIPT_CONFIRMATION_PENDING'`, `'CANCELLED'`, and `'DECLINED'`, omitting `'EXPIRED'`, `'PENDING_BUYER_CONFIRMATION'`, and `'RECEIPT_ISSUE_REPORTED'`. Line 269 also renders `<IdentityChecks />` without `subjectID`.
- **Impact**: Any buyer with a single expired or `PENDING_BUYER_CONFIRMATION` request without an obligation sees `"You owe: Not confirmed"` instead of their accurate total. `<IdentityChecks />` displays checks from all businesses rather than the selected purchasing business (and even when `portal` fails to load).
- **Recommendation**: Add `'EXPIRED'`, `'PENDING_BUYER_CONFIRMATION'`, and `'RECEIPT_ISSUE_REPORTED'` to the zero-obligation allowlist (or derive directly from whether an obligation is expected for the state), and guard `<IdentityChecks subjectID={portal.business.id} />` inside `{#if portal}`. Also replace `adminPost` on line 16 with a buyer-named helper / `MutationIntent`.

### 14. [MEDIUM] Payment date amendment consent screen hides supplier/goods and allows acting on expired requests

- **File**: `web/src/routes/workspace/purchases/amendments/+page.svelte` (lines `64, 85, 110-124`)
- **Category**: `UX / Financial Consent & Correctness`
- **Evidence**: Line 112 shows only raw `obligation_id` UUID (`Reference: {c.obligation_id}`) with no supplier name, goods description, or link to the sale/obligation. Line 110 prints `c.state.replaceAll('_', ' ')` instead of `productLabel(c.state)`. Lines 122-124 render active Accept/Reject buttons for `c.state === 'awaiting_buyer'` without checking `Date.parse(c.expires_at) <= Date.now()`. Line 85 omits user ID from `MutationIntent`.
- **Impact**: Buyers are asked to give legally binding consent ("I have read these exact dates and I agree to them") without seeing which supplier or goods the amendment concerns, and can attempt to accept/reject expired proposals.
- **Recommendation**: Include supplier name, goods description, and an obligation link from the API response, check expiry client-side before enabling decision buttons, use `productLabel(c.state)`, clear `message` inside `load()`, and scope `MutationIntent` with `account.userID`.

### 15. [MEDIUM] Monnify authorization URL allowlist is narrower than backend `safeURL`

- **File**: `web/src/routes/workspace/purchases/bank-authorization/[reference]/+page.svelte` (lines `118-129`)
- **Category**: `Bug / Reliability`
- **Evidence**: `bankURL()` restricts `u.hostname` strictly to `'paylink.monnify.com'` or `'sandbox.monnify.com'`. The backend (`internal/providers/monnify/monnify.go:177`) allows `monnify.com` and any `*.monnify.com` subdomain.
- **Impact**: Any valid Monnify authorization link on another `*.monnify.com` host (or apex `monnify.com`) is silently discarded by the UI, stranding the customer on the fallback message telling them to check their email.
- **Recommendation**: Align the client-side hostname allowlist with the backend (`u.hostname === 'monnify.com' || u.hostname.endsWith('.monnify.com')`) while retaining the `https:`, no-userinfo, and no-custom-port checks.

### 16. [MEDIUM] Version-keyed `MutationIntent`, stale error overwrite, and uncancelled `load()` in bank authorization

- **File**: `web/src/routes/workspace/purchases/bank-authorization/[reference]/+page.svelte` (lines `80-115`)
- **Category**: `Bug / Concurrency & Idempotency`
- **Evidence**: In `submit()`, `new MutationIntent('bank-authorization-' + (enrollment?.version ?? 0), path)` is not scoped by user ID and varies its storage key by `enrollment.version`. On error (lines 109-114), `await load()` refreshes `enrollment` and `mandate`, and then `error = message` unconditionally overwrites the UI banner even if `load()` returned `STARTED` or `CONFIRMED`. `load()` also has no `LatestRequest` / `AbortController` cancellation on unmount.
- **Impact**: If `load()` reveals `DRAFT` with a new `version`, a retry generates a new idempotency storage key instead of reusing the unresolved intent. If `load()` shows the bank response actually succeeded (`STARTED`/`CONFIRMED`), the buyer still sees the stale failure alert. Unmount during `load()` can trigger state updates on a torn-down component.
- **Recommendation**: Scope `MutationIntent` by `${account.userID}` and reference path (not `enrollment.version`), avoid displaying the stale failure alert when `load()` confirms transition to `STARTED`/`CONFIRMED`/`ACTIVE`, and wrap `load()` in `LatestRequest` with unmount cleanup.

### 17. [LOW] Uncancelled organization fallback fetch and no retry button on seller dispute page

- **File**: `web/src/routes/workspace/disputes/[id]/+page.svelte` (lines `12-23`)
- **Category**: `Reliability / Concurrency`
- **Evidence**: Lines 13-23 call `checkedJSON('/api/v1/organizations', ...)` inside `$effect` with no `AbortController`, `LatestRequest`, or teardown cleanup. No retry button is rendered on error.
- **Impact**: Fast navigation or `?organization=` changes can cause stale responses to update state after teardown or overwrite a newer state. Multi-business users arriving via a notification link without `?organization=` silently fall back to `items[0]` and get a 404 if the dispute belongs to another business.
- **Recommendation**: Use `LatestRequest` with a cleanup callback returning `() => reads.cancel()`, add a retry button on error, and consider a lightweight org-lookup endpoint or org switcher fallback for multi-business accounts.

### 18. [LOW] Index-keyed loops, inconsistent `MutationIntent` user scoping, dropped `attempt_id`, and hardcoded mandate adapter list

- **File**: `web/src/routes/workspace/purchases/history/+page.svelte` (lines `89, 167-170, 196-210`)
- **Category**: `Reliability / Maintainability`
- **Evidence**: `customers/[id]/+page.svelte:130` clears `organizationID = ''` on load start (line 80), dropping `?organization=` from the back link when an error occurs; line 182 keys obligations by index. `purchases/history/+page.svelte:89` omits user ID from `MutationIntent`, lines 167 & 170 key `{#each}` loops by array index, and textareas lack `maxlength`. `purchases/mandates/+page.svelte:129` hardcodes adapter names before falling back to `/restore`, and line 69 omits user ID from `MutationIntent`. `money/collections/+page.svelte:18` uses `workRow`, which drops `attempt_id` from `dashboard_handlers.go:73`.
- **Impact**: Minor state/UX degradation: lost workspace scope on customer error back-navigation, unnecessary DOM re-keying on updates, client-side `MutationIntent` keys inconsistent with `account.userID` scoping used elsewhere, inability to distinguish multiple bank debit attempts on the same sale, and fragile `/restore` fallback for future mandate adapters.
- **Recommendation**: Key `{#each}` loops by stable record IDs (`obligation.credit_request_id`, `item.id`, `decision.id`), preserve `organization` in back links on error, add `maxlength` and explicit `type="button"` on non-submit buttons, include `attempt_id` in `money/collections`, and scope all `MutationIntent` instances with `account.userID`.

## World-Class Recommendations

- Standardize a single `useWorkspaceIntent(action, url)` helper that automatically namespaces every `MutationIntent` by `${account.userID}:${organizationID ?? businessID}` so cross-user/cross-business storage key collisions become impossible by construction across all routes.
- Eliminate `{#key page.url.pathname}` around `<AuthGate>` in `web/src/routes/workspace/+layout.svelte`; keep session state reactive via context and handle business/query transitions cleanly inside layouts and `LatestRequest`-backed `$effect` hooks so navigation is instant and free of auth flashes and double loads.
- Replace ad-hoc per-page `invitation_url` and `bankURL` checks with a shared URL-validation module whose origin/subdomain rules are verified by contract tests against the Go backend (`PublicBaseURL` and provider `safeURL`).
- Add a server-side `workspace/resolve` or enrich notification deep links so `disputes/[id]`, `purchases/+layout.svelte`, and `purchases/amendments` receive authoritative context (business/organization ID, supplier name, goods description, and attempt reference) in a single round trip without multi-business guesswork or UUID-only consent screens.
- Migrate `web/src/routes/workspace/onboarding/+page.svelte` to Svelte 5 runes to match the rest of the workspace, split status vs alert announcements, and surface structured inline field validation alongside disabled submit buttons across `give`, `onboarding`, and `partners/customers/new`.
- Replace `role="table"` div grids (`money/received`) with semantic HTML `<table>` elements (or properly wrapped cells) and add automated Playwright + axe checks on mobile viewports to catch overridden link roles and missing responsive labels.

## Files Assigned

- `web/src/routes/workspace/+layout.svelte`
- `web/src/routes/workspace/+page.server.ts`
- `web/src/routes/workspace/disputes/[id]/+page.svelte`
- `web/src/routes/workspace/give/+page.svelte`
- `web/src/routes/workspace/help/+page.svelte`
- `web/src/routes/workspace/money/collections/+page.svelte`
- `web/src/routes/workspace/money/received/+page.svelte`
- `web/src/routes/workspace/onboarding/+page.svelte`
- `web/src/routes/workspace/partners/customers/+page.svelte`
- `web/src/routes/workspace/partners/customers/[id]/+page.svelte`
- `web/src/routes/workspace/partners/customers/new/+page.svelte`
- `web/src/routes/workspace/purchases/+layout.svelte`
- `web/src/routes/workspace/purchases/+page.svelte`
- `web/src/routes/workspace/purchases/amendments/+page.svelte`
- `web/src/routes/workspace/purchases/bank-authorization/[reference]/+page.svelte`
- `web/src/routes/workspace/purchases/disputes/[id]/+page.svelte`
- `web/src/routes/workspace/purchases/history/+page.svelte`
- `web/src/routes/workspace/purchases/mandates/+page.svelte`
