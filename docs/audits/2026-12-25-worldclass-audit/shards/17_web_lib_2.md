# Audit Shard: `17_web_lib_2`

- **Wave**: 4
- **Base commit**: `dfc97d6`
- **Files in shard**: 50 (4727 lines)
- **Files inspected**: 50
- **Findings**: 21 (critical: 0, high: 1, medium: 10, low: 10)

## Summary

Completed an exhaustive, file-by-file audit of all 50 files in shard `17_web_lib_2` at commit `dfc97d6` (verifying cross-file contracts against `internal/credit/store.go`, `internal/ledger/fee_terms.go`, `internal/web/document_handlers.go`, `internal/web/seller_settlement_handlers.go`, `web/src/hooks.server.ts`, `web/src/routes/workspace/+layout.svelte`, `web/src/lib/api/mutation.ts`, `web/src/lib/api/reliable.ts`, and `web/src/app.css`). Strong security hygiene was observed overall—notably in `proxy-body.ts`, `money.ts` (exact BigInt kobo arithmetic), `financial-copy.ts` (strict hosted URL allowlist), `legal-content.ts`, `seo.ts`, and `workspace-context.ts` fail-closed scoping. The most important verified findings are: (1) `sale-options.ts` sealing a stale/default `schedule_count` into the canonical agreement for custom instalment schedules (High), (2) a direct contradiction between the default FAQ in `website-defaults.json` ("staff" role-based access) and the Terms of Service solo-owner model in `legal-defaults.json` (Medium), (3) `SellerSettlements.svelte` trapping admins in a blank un-cancellable form after an unconfirmed submission and lacking stale-response guarding (Medium), (4) `legal-config.ts` loopback bypass via `[::1]`/`127.0.0.2`/`0.0.0.0`/`localhost.` (Medium), (5) `page-cache.ts` caching dynamic 3xx redirects publicly (Medium), and (6) several decoder/recovery/content-resilience gaps in `consumer.ts`, `sale-options.ts`, `server/guides.ts`, and `sale-progress.ts`.

## Findings

### 1. [HIGH] Custom payment schedules seal the wrong schedule_count into the canonical agreement

- **File**: `web/src/lib/sale-options.ts` (lines `43-49`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In scheduleTerms(), line 45 returns `schedule_count: options.scheduleType === 'one_time' ? 1 : options.count`. When `options.scheduleType === 'custom'`, it sends `options.count` (default `2`, or a stale value previously entered under 'equal') instead of `custom.length`. On the backend, internal/credit/store.go line 385 seals `r.ScheduleCount` directly into `agreementCanonical` JSON and its cryptographic hash.
- **Impact**: A custom credit sale with e.g. 4 or 12 instalments is sealed into the immutable agreement record with the wrong `schedule_count` (e.g. `2`), creating an internal contradiction between `schedule_count` and `custom_schedule_items` in the signed agreement artifact.
- **Recommendation**: Set `schedule_count: options.scheduleType === 'one_time' ? 1 : options.scheduleType === 'custom' ? custom.length : options.count` and normalize `schedule_cadence` explicitly for each schedule type. Also validate in Go's `validateScheduleTerms` that `count == len(custom)` when `scheduleType == "custom"` and non-zero.

### 2. [MEDIUM] SellerSettlements load() lacks stale-response guarding and prop-change reloading

- **File**: `web/src/lib/components/SellerSettlements.svelte` (lines `41-77, 140`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: `load()` (line 41) has no AbortController or LatestRequest guard, and line 140 uses `onMount(load)` with no reactive reload when `organizationID` or `admin` props change.
- **Impact**: Rapid Refresh clicks or slow responses can overwrite newer settlement state with stale responses (showing outdated paid/outstanding totals). If a parent route ever updates `organizationID` without remounting the component, it continues displaying the previous tenant's settlements.
- **Recommendation**: Use `LatestRequest` from `$lib/api/reliable` to cancel/ignore superseded `load()` calls and cancel on destroy, and reload via `$effect` keyed on `organizationID` and `admin`.

### 3. [MEDIUM] Unconfirmed seller settlement intent traps admin in a blank form with Cancel disabled

- **File**: `web/src/lib/components/SellerSettlements.svelte` (lines `78-92, 176-178, 205`)
- **Category**: `Reliability & Concurrency / UX`
- **Evidence**: In SellerSettlements.svelte: `choose(p)` (line 78) sets `selected = p`, creates a fresh `MutationIntent`, sets `unconfirmed = intent.unresolved`, and clears all form inputs (`amount`, `reference`, `at`, `evidence`, `direction`). On line 205, the Cancel button has `disabled={busy || unconfirmed}`, and on line 176 every other payout's action button has `disabled={busy || unconfirmed}`. There is no escape or explicit reconciliation-dismiss control.
- **Impact**: If an admin receives an unconfirmed response, refreshes or navigates away, and later clicks the same settlement row, the form opens blank with Cancel and all other rows permanently disabled. The admin is locked in the form unless they can re-type the exact original payload byte-for-byte or manually clear sessionStorage.
- **Recommendation**: Allow cancelling/leaving the form even when `unconfirmed` is true (keeping the persisted `MutationIntent` intact for that payout so it cannot be silently overwritten), and display a clear warning banner on that row indicating an unresolved submission exists with a link/action to inspect settlement history before clearing.

### 4. [MEDIUM] purchase() decoder skips validation of deposit_kobo and key contractual term fields

- **File**: `web/src/lib/consumer.ts` (lines `124-163`)
- **Category**: `Financial & Data Integrity`
- **Evidence**: `purchase()` (line 124) validates `terms.total_kobo`, `terms.schedule`, `schedule_progress`, and top-level aggregate kobo fields, but does not validate `terms.deposit_kobo`, `terms.quantity`, `terms.count`, `terms.threshold_percent`, `terms.delivery_days`, `r.agreement_hash`, `r.role`, or `r.buyer_user_id`.
- **Impact**: Malformed or truncated `deposit_kobo` or contractual term fields pass runtime verification silently and flow into consumer UI displays, violating the module's fail-closed contract for verified financial responses.
- **Recommendation**: Validate `validAmount(terms.deposit_kobo)`, positive safe integer checks for `quantity`/`count`/`delivery_days`, `threshold_percent` bounds (0-100), and string checks for `agreement_hash`, `role`, and `buyer_user_id` inside `purchase()`.

### 5. [MEDIUM] Consumer Mutation class tracks pending state only in memory with a single global slot

- **File**: `web/src/lib/consumer.ts` (lines `232-259`)
- **Category**: `Reliability & Financial Safety`
- **Evidence**: `Mutation.pending` (line 234) is stored only in memory as a single slot across all URLs, while each `MutationIntent` persists its unresolved idempotency key and payload hash in `sessionStorage`. After a page reload, `pending` is `null` so `retry()` always throws "Re-enter the original details", and calling `send()` with edited inputs on the same URL hits a persisted fingerprint conflict in `MutationIntent`.
- **Impact**: Consumers or sellers handling an unconfirmed consumer-sale mutation across a page reload cannot reliably retry or recover the pending action from the `Mutation` helper alone.
- **Recommendation**: Expose per-URL unresolved state (`hasUnresolved(url)`, `recoveryReference(url)`) from `Mutation` backed by `MutationIntent`, and handle per-URL pending tracking cleanly instead of a single in-memory `pending` slot.

### 6. [MEDIUM] InvoiceUpload collides on renamed identical files and reads invoice bytes twice

- **File**: `web/src/lib/sale-options.ts` (lines `53-96`)
- **Category**: `Reliability & Error Handling`
- **Evidence**: In `InvoiceUpload.upload()`, line 66 computes `const key = `${user}:${organization}:${hash}`` (content SHA-256 only), and passes `${user}:${organization}:invoice:${hash}` as the `MutationIntent` scope while including `file_name: file.name` in the request body hashed by `MutationIntent`. It also reads the file twice via `file.arrayBuffer()` and `FileReader.readAsDataURL(file)`.
- **Impact**: Re-uploading the exact same invoice bytes with a renamed file in the same session collides on the `MutationIntent` storage key and fails with a payload fingerprint mismatch, blocking the upload until sessionStorage is cleared. Double-reading wastes memory on mobile devices up to 2 MB x 2.
- **Recommendation**: Read `file.arrayBuffer()` once and base64-encode the buffer directly (avoiding `FileReader`), and key the `MutationIntent` consistently with the upload identity (or return the cached confirmed upload result by hash without re-sending).

### 7. [MEDIUM] saleNextStep() lacks several valid sale lifecycle states and uses unguarded object lookup

- **File**: `web/src/lib/sale-progress.ts` (lines `4-91`)
- **Category**: `UX / Workflow Correctness`
- **Evidence**: `saleNextStep()` (lines 4-91) omits active lifecycle states defined in `product-language.ts`, including `RECEIPT_ISSUE_REPORTED`, `BUYER_CONFIRMED`, `ACTIVATED`, `SUSPENDED`, `COMPLETED`, `PAID`, `OVERDUE`, and `EXPIRED`. Also line 84 uses `steps[state]` on a plain object without `Object.hasOwn`.
- **Impact**: Valid workflow states such as `RECEIPT_ISSUE_REPORTED` or `OVERDUE` (when `outstanding_kobo !== '0'`) fall through to the generic fallback ("Support: Check the current sale record"), misleading buyers and sellers about their next action. A prototype key like `constructor` returns `Object` instead of the fallback.
- **Recommendation**: Add explicit guidance entries for `RECEIPT_ISSUE_REPORTED`, `BUYER_CONFIRMED`, `ACTIVATED`, `SUSPENDED`, `COMPLETED`, `PAID`, `OVERDUE`, and `EXPIRED`, and guard lookup with `Object.hasOwn(steps, state)`.

### 8. [MEDIUM] One malformed guide publication drops all published guides back to static defaults

- **File**: `web/src/lib/server/guides.ts` (lines `16-55`)
- **Category**: `Reliability & Content Availability`
- **Evidence**: In `loadGuides()`, lines 16-51 map over every article and throw inside `result.map(...)` when any single publication is malformed or missing `guide`/`sections`. Line 53 catches the error and discards the entire `result` array. Line 47 initializes `related` titles to `''` and leaves them empty if a related slug is missing from `published`.
- **Impact**: A single corrupted or partially migrated guide publication silently reverts every published guide on the site back to the hardcoded defaults. Unknown related slugs render links with blank titles.
- **Recommendation**: Validate and override each guide inside its own per-article `try/catch` so one bad publication falls back only that guide, and filter out `related` entries whose slug is not present in `published`.

### 9. [MEDIUM] Production API_INTERNAL_URL loopback check is bypassed by IPv6 brackets, 127.0.0.2, 0.0.0.0, and localhost.

- **File**: `web/src/lib/server/legal-config.ts` (lines `13-15, 27-29`)
- **Category**: `Security & Auth / Config Hardening`
- **Evidence**: Line 27 checks `['localhost', '127.0.0.1', '::1'].includes(apiURL.hostname)`. Verified with Node's `URL`: `new URL('http://[::1]:8080').hostname` returns `'[::1]'` (with brackets), `127.0.0.2` returns `'127.0.0.2'`, `0.0.0.0` returns `'0.0.0.0'`, and `'localhost.'` returns `'localhost.'`. Line 13 checks `env.FRONTEND_PROXY_SIGNING_KEY.length < 32` without `.trim()`.
- **Impact**: Loopback IPv6 (`[::1]`), `127.x.x.x`, `0.0.0.0`, and trailing-dot `localhost.` bypass the production `API_INTERNAL_URL` guard, and a whitespace-only signing key of 32+ spaces passes the production `FRONTEND_PROXY_SIGNING_KEY` check.
- **Recommendation**: Trim `FRONTEND_PROXY_SIGNING_KEY` before checking length (and check trimmed value non-empty), strip IPv6 brackets and trailing dots from `apiURL.hostname`, and reject `localhost`, `::1`, `::`, `0.0.0.0`, and the entire `127.0.0.0/8` range.

### 10. [MEDIUM] applyPageCachePolicy caches dynamic 3xx redirects with public s-maxage/SWR headers

- **File**: `web/src/lib/server/page-cache.ts` (lines `39-52`)
- **Category**: `Security & Auth / Caching`
- **Evidence**: Line 39-44 marks a response private only when `path === null || PRIVATE_PAGE.test(path) || hasSessionCookie || response.status >= 400 || (method !== 'GET' && method !== 'HEAD') || response.headers.has('set-cookie')`. Status codes `300..399` are not treated as private.
- **Impact**: A dynamic 3xx redirect (e.g., 302/303/307) returned on a public path without `Set-Cookie` or an explicit `Cache-Control` header receives `public, max-age=0, s-maxage=300, stale-while-revalidate=86400`, allowing CDNs to cache temporary or conditional redirects for up to 24 hours stale.
- **Recommendation**: Change `response.status >= 400` to `response.status >= 300` (or explicitly exclude only 301/308 if intended to be cacheable), so dynamic 302/303/307 redirects are never cached publicly by default.

### 11. [MEDIUM] Default FAQ claims role-based staff access, contradicting Terms of Service solo-owner model

- **File**: `web/src/lib/website-defaults.json` (lines `29, 69`)
- **Category**: `Compliance / Product Contradiction`
- **Evidence**: web/src/lib/website-defaults.json lines 29 and 69 state: "Only your own staff, and the two businesses on each sale, can see it." and "Your staff see what their role allows, and each customer sees only the sales they are part of." By contrast, web/src/lib/legal-defaults.json line 17 (Terms of service) explicitly states: "One person manages each business account. The owner is responsible for its activity and must keep sign-in details private." and web/src/lib/product-language.ts defines only OWNER and REMOVED roles.
- **Impact**: The live default FAQ misleads business customers into expecting role-based multi-staff accounts when the contractual terms and solo-owner architecture restrict each business account to a single owner, creating a legal/support/account-sharing risk (owners sharing credentials with staff).
- **Recommendation**: Update both FAQ entries in website-defaults.json to accurately reflect the solo-owner model (one owner per business account) and keep the FAQ wording aligned with legal-defaults.json.

### 12. [LOW] Dead/wrong CSS variable fallbacks and minor ARIA issues in SaleCosts, SaleProgress, Skeleton, and StatusPill

- **File**: `web/src/lib/components/SaleCosts.svelte` (lines `41, 55`)
- **Category**: `Accessibility / CSS Hygiene`
- **Evidence**: Multiple CSS declarations contain self-referential or wrong fallbacks: `var(--color-border, var(--color-border))` and `var(--color-muted, var(--color-primary))` in SaleCosts.svelte (lines 41, 55) and SaleProgress.svelte (lines 41-45, 72). In Skeleton.svelte (line 5), `role="status" aria-label="Loading"` wraps `<span class="sr-only">Loading…</span>` (double announcement). In StatusPill.svelte (line 8), `aria-label` is placed on a generic `<span>` with no ARIA role.
- **Impact**: Dead CSS fallbacks mask missing design tokens (or fall back to `--color-primary` instead of muted text); screen readers may double-announce loading skeletons or ignore `aria-label` on `StatusPill`.
- **Recommendation**: Remove self-referential CSS fallbacks and fix muted fallback colors in SaleCosts.svelte and SaleProgress.svelte; drop redundant `aria-label` on Skeleton.svelte's `role="status"` wrapper; replace `aria-label` on StatusPill.svelte with an `.sr-only` prefix (`<span class="sr-only">Status: </span>{label}`).

### 13. [LOW] SaleOverview openInvoice resets opening state without checking request.current()

- **File**: `web/src/lib/components/SaleOverview.svelte` (lines `39-44`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: In `openInvoice()`, line 43 executes `opening = false;` unconditionally inside `finally` without checking `if (request.current())`.
- **Impact**: If a newer invoice download request begins before an earlier one finishes (e.g., component state change/re-invocation), the superseded request resets the `opening` lock prematurely.
- **Recommendation**: Guard with `if (request.current()) opening = false;` inside `finally` to match the `request.current()` checks in `try` and `catch`.

### 14. [LOW] Minor UX and hydration bugs in ShareActions, SiteFooter, and SiteHeader

- **File**: `web/src/lib/components/ShareActions.svelte` (lines `20`)
- **Category**: `UX / Error Handling`
- **Evidence**: In `ShareActions.svelte` line 20, `catch` reports `"Sharing was cancelled."` for all errors including clipboard permission failures (`NotAllowedError`) in non-HTTPS or restricted contexts. In `SiteFooter.svelte` line 24, `new Date().getFullYear()` runs during SSR and client render. In `SiteHeader.svelte` lines 23-24, `page.url.pathname === href` misses trailing-slash URLs.
- **Impact**: Users whose browser blocks clipboard access are told sharing was cancelled; SiteFooter can trigger a hydration mismatch on Dec 31/Jan 1 UTC boundaries; SiteHeader loses active-page highlighting on trailing-slash paths.
- **Recommendation**: Distinguish `AbortError` ("Sharing was cancelled.") from other errors ("Could not share or copy. Copy the link manually.") in ShareActions.svelte; pass or fix the copyright year consistently in SiteFooter.svelte; normalize trailing slashes when matching active links in SiteHeader.svelte.

### 15. [LOW] VerifyIdentity renders raw String(e) error messages to users

- **File**: `web/src/lib/components/VerifyIdentity.svelte` (lines `21-22`)
- **Category**: `Security & Error Handling / UX`
- **Evidence**: In `VerifyIdentity.svelte` line 21, `catch (e) { message = String(e); }` renders the raw error string (e.g., `Error: ...`) directly to the user instead of routing through `errorText` or `publicError`.
- **Impact**: Unexpected runtime, browser, or network errors are displayed verbatim with JS `Error:` prefixes rather than safe, user-friendly guidance.
- **Recommendation**: Import `publicError` from `$lib/api/reliable` and replace `message = String(e)` with `message = publicError(e, 'We could not confirm your identity. Try again.')` (preserving specific `UserFacingError` messages).

### 16. [LOW] validFeeTerms omits policy_revision check and rejects null min_fee_kobo

- **File**: `web/src/lib/fee-terms.ts` (lines `3-16`)
- **Category**: `Data Validation & Schema Strictness`
- **Evidence**: `validFeeTerms()` (lines 3-16) does not check `policy_revision` (integer >= 0) and rejects `"min_fee_kobo": null` because `exactKobo(null)` returns `null`.
- **Impact**: A malformed `policy_revision` passes validation silently, and any backend/serializer emitting an explicit `null` for optional `min_fee_kobo` would cause `validFeeTerms` to return `false` and block fee disclosure and sale acceptance.
- **Recommendation**: Allow `item.min_fee_kobo === null || item.min_fee_kobo === undefined` (treating `null` as `0n`) and verify `Number.isInteger(item.policy_revision) && item.policy_revision >= 0` when present.

### 17. [LOW] Unguarded lowercase dictionary lookups can return Object.prototype properties

- **File**: `web/src/lib/product-language.ts` (lines `160`)
- **Category**: `Reliability / Prototype Lookup`
- **Evidence**: `providerName()` indexes plain object `providerNames[key]` with a lowercased input string at line 160 without `Object.hasOwn`. Similarly, `consumer.ts` indexes `words[v]`, `actions[v]`, `events[v]` without `Object.hasOwn`.
- **Impact**: Strings matching `Object.prototype` keys (such as `"constructor"` or `"toString"`) return JavaScript functions instead of formatted fallback labels.
- **Recommendation**: Use `Object.hasOwn(map, key)` or `new Map(...)` for dynamic label lookups.

### 18. [LOW] saleView() does not validate integer bounds for grace_hours and schedule_count

- **File**: `web/src/lib/records.ts` (lines `123-125`)
- **Category**: `Data Validation & Schema Strictness`
- **Evidence**: `saleView()` silently falls back on invalid types: `grace_hours: typeof row.grace_hours === 'number' ? row.grace_hours : 0` (no `Number.isInteger` or `>= 0` check) and `schedule_count: typeof row.schedule_count === 'number' ? row.schedule_count : 1`.
- **Impact**: NaN, negative, or fractional values for `grace_hours` and `schedule_count` pass through without failing validation.
- **Recommendation**: Validate `Number.isSafeInteger` and bounds (`grace_hours >= 0`, `schedule_count >= 1`) when present.

### 19. [LOW] drawdown() decoder does not validate optional outstanding_kobo

- **File**: `web/src/lib/trade-line-records.ts` (lines `64-86`)
- **Category**: `Data Validation & Schema Strictness`
- **Evidence**: `drawdown()` validates `principal_kobo` with `kobo()`, `legal_versions`, `fee_terms`, and `grace_hours`, but does not validate `row.outstanding_kobo` when present.
- **Impact**: A malformed `outstanding_kobo` value (negative number, float, or non-numeric string) passes decoding silently into trade-line statements.
- **Recommendation**: Add `if (row.outstanding_kobo != null) kobo(row.outstanding_kobo);` inside `drawdown()`.

### 20. [LOW] decodeWebsiteCopy preserves unvalidated extra properties via JSON round-trip

- **File**: `web/src/lib/website-content.ts` (lines `134`)
- **Category**: `Security & Data Hygiene`
- **Evidence**: `decodeWebsiteCopy()` validates known fields and returns `JSON.parse(JSON.stringify(v))` at line 134, preserving arbitrary extra properties on the root copy, sections, guide, and contact objects.
- **Impact**: Unvalidated extra keys can survive decoding and persist into drafts/publications or client state.
- **Recommendation**: Return a freshly constructed allowlisted `WebsiteCopy` object containing only validated fields instead of cloning the raw input object.

### 21. [LOW] requestedWorkspace throws plain Error masked by publicError as a connection failure

- **File**: `web/src/lib/workspace-context.ts` (lines `10-15`)
- **Category**: `UX / Error Handling`
- **Evidence**: `requestedWorkspace()` line 13 throws a plain `Error('This business is not available in your account.')` rather than `UserFacingError`. In `WorkspacePage.svelte` line 137, `publicError(cause, ...)` ignores plain `Error` instances and returns a generic connection error.
- **Impact**: Visiting a workspace URL with an unauthorized or stale `?organization=` ID displays "We could not check ... Check your connection and try again." instead of telling the user that the business is unavailable in their account.
- **Recommendation**: Throw `UserFacingError` (from `$lib/api/reliable`) in `requestedWorkspace()` so `publicError()` surfaces the exact message to the user.

## World-Class Recommendations

- Share generated schema/contract decoders (e.g., via OpenAPI/JSON Schema codegen or Zod/Valibot) between Go API structs and SvelteKit decoders (`consumer.ts`, `records.ts`, `trade-line-records.ts`, `fee-terms.ts`, `purchase-summary.ts`) so field drift, omitted `min_fee_kobo`/`null` mismatches, and partial validation cannot happen.
- Enforce a single source of truth for lifecycle state machines (`product-language.ts`, `sale-progress.ts`, and Go `internal/credit`) with an exhaustive TypeScript `Record<SaleState, NextStep>` check so adding a backend state fails CI until UI labels and next-step guidance are defined.
- Add unit tests in `web/` covering `sale-options.ts` (`custom` schedule `schedule_count`, renamed-file `InvoiceUpload`), `legal-config.ts` (IPv6 bracketed loopback, `127.0.0.2`, `0.0.0.0`, whitespace signing key), `page-cache.ts` (302/303/307 redirects), `server/guides.ts` (single malformed guide isolation), and `SellerSettlements.svelte` (reload with unresolved `MutationIntent`).
- Adopt an explicit `escape/reconcile` UX pattern across all `MutationIntent`-backed forms (starting with `SellerSettlements.svelte` and `consumer.ts`) so unresolved states persist per entity, display clearly in list rows with the recovery reference, never lock the user out of unrelated records, and allow safe dismissal only after explicit confirmation that history was checked.
- Add a CI consistency check that asserts public copy defaults (`website-defaults.json`, `network-content.ts`, decks) do not contradict legal defaults (`legal-defaults.json`) on core invariants such as solo-owner vs multi-staff access and fee ownership.
- Tighten `hostedAuthorizationURL()` in `financial-copy.ts` to match the URL host allowlist to the specific `provider` argument (Mono vs Paystack) for defense-in-depth, and allowlist `decodeWebsiteCopy()` output properties explicitly rather than round-tripping unknown keys.

## Files Assigned

- `web/src/lib/components/SaleCosts.svelte`
- `web/src/lib/components/SaleOptions.svelte`
- `web/src/lib/components/SaleOverview.svelte`
- `web/src/lib/components/SaleProgress.svelte`
- `web/src/lib/components/SellerSettlements.svelte`
- `web/src/lib/components/ShareActions.svelte`
- `web/src/lib/components/SiteFooter.svelte`
- `web/src/lib/components/SiteHeader.svelte`
- `web/src/lib/components/Skeleton.svelte`
- `web/src/lib/components/StatusPill.svelte`
- `web/src/lib/components/SystemBanner.svelte`
- `web/src/lib/components/TradeRecord.svelte`
- `web/src/lib/components/VerifyIdentity.svelte`
- `web/src/lib/components/WorkspaceHub.svelte`
- `web/src/lib/components/WorkspacePage.svelte`
- `web/src/lib/consumer.ts`
- `web/src/lib/datetime.ts`
- `web/src/lib/deck/investor.ts`
- `web/src/lib/deck/manufacturer.ts`
- `web/src/lib/deck/types.ts`
- `web/src/lib/demo-sale.ts`
- `web/src/lib/disputes.ts`
- `web/src/lib/fee-terms.ts`
- `web/src/lib/financial-copy.ts`
- `web/src/lib/financial-input.ts`
- `web/src/lib/legal-defaults.json`
- `web/src/lib/money.ts`
- `web/src/lib/network-content.ts`
- `web/src/lib/personal-sale-options.ts`
- `web/src/lib/product-language.ts`
- `web/src/lib/product-tools.ts`
- `web/src/lib/purchase-summary.ts`
- `web/src/lib/records.ts`
- `web/src/lib/sale-defaults.ts`
- `web/src/lib/sale-options.ts`
- `web/src/lib/sale-progress.ts`
- `web/src/lib/seo.ts`
- `web/src/lib/server/guides.ts`
- `web/src/lib/server/legal-config.ts`
- `web/src/lib/server/legal-content.ts`
- `web/src/lib/server/legal-publication.ts`
- `web/src/lib/server/page-cache.ts`
- `web/src/lib/server/proxy-body.ts`
- `web/src/lib/server/website-content.ts`
- `web/src/lib/trade-line-records.ts`
- `web/src/lib/website-content.ts`
- `web/src/lib/website-defaults.json`
- `web/src/lib/website-editor-content.ts`
- `web/src/lib/workspace-context.ts`
- `web/src/lib/workspace-navigation.ts`
