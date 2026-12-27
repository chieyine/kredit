# Batch 05 — Frontend SvelteKit, UX, Reactivity & Accessibility

- **Scope**: Svelte 5 reactivity, API client/mutation handling, routing/SSR hooks, UI state bugs, currency formatting, CSP/headers, and accessibility.
- **Total findings**: 57 (`critical`: 0, `high`: 4, `medium`: 29, `low`: 24)

## Findings

### 1. [HIGH] Identity checks and BVN repayment-customer registration bypass persistent MutationIntent idempotency

- [x] **Status**: fixed (`web/src/lib/components/IdentityChecks.svelte` and `RepaymentCustomer.svelte` use saved request keys and offer a retry of the same request)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/IdentityChecks.svelte` (lines `76-96,109-125`)
- **Category**: `Financial & Ledger Correctness / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/IdentityChecks.svelte:82` calls `adminPost(...)` for `phone_start` (Mono NIN OTP), `phone_verify`, `business_lookup` (paid CAC check), `approve`/`reject`/`retry` (authority decisions), and document upload (line 117). `web/src/lib/components/RepaymentCustomer.svelte:18` calls `adminPost(...)` with shareholder BVN to register a Mono repayment customer. `web/src/lib/admin-client.ts:62` generates a fresh `idempotencyKey()` on every `adminPost` call. Both endpoints are listed in `requiresIdempotencyKey` (`internal/web/server.go:371-372`).
- **Impact**: On flaky mobile connections, if a request commits server-side (or dispatches to Mono) and times out before the response reaches the browser, retrying sends a brand-new `Idempotency-Key`. Even though `RepaymentCustomer.svelte:28` warns the setup is unconfirmed, retrying bypasses idempotency deduplication — risking duplicate SMS/OTP sends, duplicate paid Mono lookups, duplicate document uploads, or repeated BVN submissions.
- **Recommendation**: Replace `adminPost` in both `IdentityChecks.svelte` and `RepaymentCustomer.svelte` (and `admin/repayment-customer` flows) with `MutationIntent` scoped by `account.userID`, check ID, and action (and file SHA-256 hash for document uploads, matching `DisputeDetail.svelte:74-77`). Expose an explicit recovery-reference / retry-same-request UI when outcome is `unknown`.

### 2. [HIGH] Custom payment schedules seal the wrong schedule_count into the canonical agreement

- [x] **Status**: fixed (`web/src/lib/sale-options.ts` sets `schedule_count: custom.length` when `scheduleType === 'custom'`)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/sale-options.ts` (lines `43-49`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In scheduleTerms(), line 45 returns `schedule_count: options.scheduleType === 'one_time' ? 1 : options.count`. When `options.scheduleType === 'custom'`, it sends `options.count` (default `2`, or a stale value previously entered under 'equal') instead of `custom.length`. On the backend, internal/credit/store.go line 385 seals `r.ScheduleCount` directly into `agreementCanonical` JSON and its cryptographic hash.
- **Impact**: A custom credit sale with e.g. 4 or 12 instalments is sealed into the immutable agreement record with the wrong `schedule_count` (e.g. `2`), creating an internal contradiction between `schedule_count` and `custom_schedule_items` in the signed agreement artifact.
- **Recommendation**: Set `schedule_count: options.scheduleType === 'one_time' ? 1 : options.scheduleType === 'custom' ? custom.length : options.count` and normalize `schedule_cadence` explicitly for each schedule type. Also validate in Go's `validateScheduleTerms` that `count == len(custom)` when `scheduleType == "custom"` and non-zero.

### 3. [HIGH] Unscoped `<IdentityChecks>` renders across all businesses during loading, empty, or error states

- [x] **Status**: fixed (`web/src/routes/workspace/onboarding/+page.svelte` guards `<IdentityChecks>` behind `orgID && !loading && !loadError`)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/onboarding/+page.svelte` (lines `372`)
- **Category**: `Security / Tenant & Data Boundary`
- **Evidence**: Line 372 renders `<IdentityChecks subjectID={orgID} personalOnly={businessType === 'unregistered_business'} />` outside the `{#if loading} ... {:else if loadError} ... {:else if !orgID} ... {:else}` block. `IdentityChecks.svelte:144` filters with `(!subjectID || item.subject_id === subjectID)`, so an empty `orgID` skips filtering.
- **Impact**: While onboarding is loading, when the account has no organization yet, or after `loadError` (including an invalid/unauthorized `?organization=` query), the page still fetches `/api/v1/identity/checks` with `subjectID=''` and renders identity verification checks from all of the user's businesses.
- **Recommendation**: Move `<IdentityChecks>` inside the `{:else}` branch and guard it with `{#if orgID}`.

### 4. [HIGH] Failed mandate cancellation leaves stale `ACTIVE` status displayed after local pause commits

- [x] **Status**: fixed (`web/src/routes/workspace/purchases/mandates/+page.svelte` accepts `PAUSED`/`CANCELLED` and refreshes via `load()` on failed cancel)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/purchases/mandates/+page.svelte` (lines `69-88`)
- **Category**: `Financial / Reliability`
- **Evidence**: `command()` calls `POST /api/v1/buyer/mandates/{id}/cancel`. On the backend (`internal/mandates/provider.go:387-406`), `CancelMandate` commits `PAUSED` with `cancellation_requested: true` BEFORE calling the remote provider; if the remote call fails, the endpoint returns 409. The catch block (lines 83-85) sets `error` and does NOT call `await load()`.
- **Impact**: When a remote provider cancellation fails after the local pause has already committed, the UI continues showing the mandate as `ACTIVE` with no indication that new debits were already stopped and bank cancellation is awaiting confirmation. Additionally, line 71 rejects any cancel response whose status is not strictly `CANCELLED`.
- **Recommendation**: Call `await load()` (preserving the mutation error message) in the `catch` block after a failed `cancel` so the buyer sees the authoritative `PAUSED` + `cancellation_requested` status. Also add a confirmation dialog for the destructive "Stop bank debit" action.

### 5. [MEDIUM] Retry clearing on nothingChanged/executed:false can report an already-committed first attempt as unchanged

- [x] **Status**: fixed (web/src/lib/api/mutation.ts keeps the saved request when a retry is refused for sign-in, permission, lock or rate limit, and says the first attempt is still unconfirmed)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/api/mutation.ts` (lines `173-205`)
- **Category**: `Financial & Ledger Correctness / Reliability & Concurrency`
- **Evidence**: `web/src/lib/api/mutation.ts:173-205` clears the saved `MutationIntent` when `wasUnresolved` is `true` on `409 purchase_changed`, `409 financial_difference_unresolved`, and on any `error.nothingChanged` (`executed: false`) response except HTTP `423`/`429`. Note that `internal/web/server.go:220-239` returns `403 organization_forbidden` and `423 organization_suspended` before `Idempotency.Reserve`.
- **Impact**: If attempt 1 timed out after actually committing and changing the record state, then on attempt 2 a pre-idempotency refusal carrying `executed: false` only guarantees that *attempt 2* made no write — not attempt 1. Clearing the saved intent and displaying `"This was not accepted, and nothing was changed"` can mislead an operator or customer into re-submitting a financial change that already succeeded.
- **Recommendation**: When `wasUnresolved` is `true`, adjust cleared-intent messaging to warn that the *earlier* attempt may still have succeeded and require refreshing and verifying the record history before starting a new submission; keep the saved intent if any ambiguity exists about whether attempt 1 reached commit.

### 6. [MEDIUM] Clearing claim selector in ConsumerPurchase retains stale claim amount, reference, and timestamp

- [x] **Status**: fixed (web/src/lib/components/ConsumerPurchase.svelte clears the amount, reference and time when the customer report is deselected)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/ConsumerPurchase.svelte` (lines `107-115,348-355`)
- **Category**: `Financial & Ledger Correctness / Frontend UX`
- **Evidence**: In `web/src/lib/components/ConsumerPurchase.svelte:107-115`: `useClaim(id)` sets `related = id`, and only updates `amount`, `reference`, and `occurred` inside `if (e) { ... }`. When the retailer switches the `<select>` back to `""` (`"Record a separate receipt"`, line 351), the previous claim's `amount`, `reference`, and `occurred` remain populated.
- **Impact**: A retailer who previews a pending customer payment claim in the dropdown and then switches back to recording a separate receipt can accidentally submit the unverified claim's exact amount, bank reference, and timestamp as a standalone confirmed payment with `related_id: ""`, leaving the claim unresolved and risking duplicate recording.
- **Recommendation**: In `useClaim(id)`, add an `else` branch that resets `amount = ''`, `reference = ''`, and `occurred = ''` whenever `id` does not match a pending claim. Also validate `kobo(amount) > 0` client-side (matching `internal/consumer/actions.go:46`).

### 7. [MEDIUM] ConsumerPurchase parses payment/claim/refund timestamps in browser local timezone instead of Africa/Lagos

- [x] **Status**: fixed (web/src/lib/components/ConsumerPurchase.svelte reads payment times as Lagos time, whatever the device timezone)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/ConsumerPurchase.svelte` (lines `133-136,369`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: `web/src/lib/components/ConsumerPurchase.svelte:135` computes `body.occurred_at = found?.occurred_at ?? new Date(occurred).toISOString()` from a `<input type="datetime-local">` field (line 369). By contrast, `FeeOperations.svelte:144` uses `actualPaymentTime(date)` / `lagosISO()` (`web/src/lib/business-time.ts:25-30`, fixed UTC+1 `Africa/Lagos`).
- **Impact**: `new Date(occurred)` parses the wall-clock value in the browser's OS timezone rather than `Africa/Lagos`. Users travelling or on UTC-configured devices submit timestamps shifted by their offset into immutable `consumer_events`, causing valid payments to be rejected against `internal/consumer/actions.go:46` (`before accepted_at` or `future`) or persisted with the wrong effective payment/refund date. Empty or malformed input throws raw `RangeError: Invalid time value` instead of user-facing validation copy.
- **Recommendation**: Reuse `actualPaymentTime(occurred)` from `web/src/lib/financial-input.ts` (which enforces `Africa/Lagos` `+01:00`, rejects invalid calendar rollovers, and rejects future timestamps) and label the field `"When money moved (Lagos time)"`.

### 8. [MEDIUM] Missing request cancellation and org-match guards in ConsumerSales allow cross-org admin form overwrites

- [x] **Status**: fixed (web/src/lib/components/ConsumerSales.svelte ignores late replies and will not save settings loaded for another organization)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/ConsumerSales.svelte` (lines `68-81,108-162`)
- **Category**: `Tenant Isolation & RLS / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/ConsumerSales.svelte:150-162` (`loadSettings()`), lines `68-81` (`more()`), and lines `108-148` (`connectBank()`/`saveSettings()`) issue requests without `LatestRequest` / `AbortController` or checking that `org` still matches the requested ID when responses resolve.
- **Impact**: In admin mode, typing Organization A, clicking `"Load restriction"`, and changing the input to Organization B before the request completes lets Organization A's `enabled` flag and `review_evidence` overwrite the form while `org` points to Organization B — allowing an admin to apply A's exception decision to B. Similarly, stale `more()` responses can append results across switched orgs or after a refresh.
- **Recommendation**: Use `LatestRequest` (already in `web/src/lib/api/reliable.ts`) for `load()`, `more()`, and `loadSettings()`, capture `const targetOrg = org` before awaiting, clear `enabled`/`evidence` and tie loaded restriction state to `loadedSettingsOrg === org`, and disable `"Save exception decision"` unless the loaded restriction matches the current `org`.

### 9. [MEDIUM] PlatformGovernance reports committed ownership transfers as failed when post-commit refresh errors

- [x] **Status**: fixed (web/src/lib/components/PlatformGovernance.svelte reports a saved ownership change as saved even when the refresh after it fails)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/PlatformGovernance.svelte` (lines `10,45-54,85-93,110-130`)
- **Category**: `Reliability & Concurrency / Frontend UX`
- **Evidence**: `web/src/lib/components/PlatformGovernance.svelte:51` and `:90` call `await onchanged()` inside the same `try` block as the irreversible `governanceIntent.run(...)` and `transferIntent.run(...)` mutations, with catch blocks unconditionally setting `error = 'That change was not saved.'` / `'Ownership was not handed over.'` (lines 53, 92). Additionally, `error = $bindable('')` (line 10) is shared between the parent page and both modal dialogs and is not cleared when opening a modal (lines 114-129).
- **Impact**: If an irreversible ownership handover or governance mode switch succeeds on the server and the subsequent `onchanged()` refresh fails (common on transient network drops), the UI simultaneously displays a false failure error (`"Ownership was not handed over."`) while `message` claims success — risking panic retries during platform ownership transfer. Unrelated parent errors also bleed into the modals.
- **Recommendation**: Separate the mutation `try/catch` from the post-commit `onchanged()` refresh (if refresh fails after commit, report `"Ownership handed over, but the page could not refresh. Reload to confirm."`). Use modal-local error state cleared on open instead of sharing the parent's `bind:error`. Also check `govReason.trim().length >= 8`, `transferConfirmed`, and non-empty `targetUserId` in the submit handlers before sending.

### 10. [MEDIUM] RetainedAccounts allows unconfirmed removal of live reconciliation accounts and re-parses JSON every keystroke

- [x] **Status**: fixed (web/src/lib/components/RetainedAccounts.svelte asks for confirmation before removing an account and keeps stable rows instead of re-reading JSON on each key press)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/RetainedAccounts.svelte` (lines `19-38,61-119`)
- **Category**: `Financial & Ledger Correctness / Frontend UX`
- **Evidence**: `web/src/lib/components/RetainedAccounts.svelte:19-38` re-parses `JSON.parse(value)` and replaces the entire `accounts` array inside `$effect` on every `changed()` write (triggered on every keystroke via `oninput={changed}`). Line 61 uses `{#each accounts as account, index (index)}` with a `remove(index)` button (line 112) that deletes immediately with no confirmation dialog. Switching `account.adapter` (line 63) never clears obsolete fields (`endpoint`, `api_key`, `contract_code`, `partial`). Line 22 rejects `parsed.length > 8` with the generic unreadable-accounts error.
- **Impact**: One accidental click on `"Remove this saved account"` removes a live retained provider account immediately — halting reconciliation and status checks for unfinished financial collections/payouts as noted in line 117. Index keys cause DOM/focus/validation reuse across shifted entries after removal, and full array replacement on every keystroke risks cursor jumps and IME glitches.
- **Recommendation**: Track the last serialized string emitted by `changed()` so `$effect` skips re-parsing internal updates; key rows by a stable local ID; require explicit confirmation (or `OwnerDialog`) showing pending-work impact before removing a retained account; prune obsolete fields when `adapter` changes; and display a distinct message when the 8-account limit is reached.

### 11. [MEDIUM] SellerSettlements load() lacks stale-response guarding and prop-change reloading

- [x] **Status**: fixed (web/src/lib/components/SellerSettlements.svelte ignores late replies and reloads when the organization changes)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/components/SellerSettlements.svelte` (lines `41-77, 140`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: `load()` (line 41) has no AbortController or LatestRequest guard, and line 140 uses `onMount(load)` with no reactive reload when `organizationID` or `admin` props change.
- **Impact**: Rapid Refresh clicks or slow responses can overwrite newer settlement state with stale responses (showing outdated paid/outstanding totals). If a parent route ever updates `organizationID` without remounting the component, it continues displaying the previous tenant's settlements.
- **Recommendation**: Use `LatestRequest` from `$lib/api/reliable` to cancel/ignore superseded `load()` calls and cancel on destroy, and reload via `$effect` keyed on `organizationID` and `admin`.

### 12. [MEDIUM] Unconfirmed seller settlement intent traps admin in a blank form with Cancel disabled

- [x] **Status**: fixed (web/src/lib/components/SellerSettlements.svelte lets the admin leave an unconfirmed settlement form and return to it)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/components/SellerSettlements.svelte` (lines `78-92, 176-178, 205`)
- **Category**: `Reliability & Concurrency / UX`
- **Evidence**: In SellerSettlements.svelte: `choose(p)` (line 78) sets `selected = p`, creates a fresh `MutationIntent`, sets `unconfirmed = intent.unresolved`, and clears all form inputs (`amount`, `reference`, `at`, `evidence`, `direction`). On line 205, the Cancel button has `disabled={busy || unconfirmed}`, and on line 176 every other payout's action button has `disabled={busy || unconfirmed}`. There is no escape or explicit reconciliation-dismiss control.
- **Impact**: If an admin receives an unconfirmed response, refreshes or navigates away, and later clicks the same settlement row, the form opens blank with Cancel and all other rows permanently disabled. The admin is locked in the form unless they can re-type the exact original payload byte-for-byte or manually clear sessionStorage.
- **Recommendation**: Allow cancelling/leaving the form even when `unconfirmed` is true (keeping the persisted `MutationIntent` intact for that payout so it cannot be silently overwritten), and display a clear warning banner on that row indicating an unresolved submission exists with a link/action to inspect settlement history before clearing.

### 13. [MEDIUM] purchase() decoder skips validation of deposit_kobo and key contractual term fields

- [x] **Status**: fixed (web/src/lib/consumer.ts purchase() now checks the deposit and the main sale terms)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/consumer.ts` (lines `124-163`)
- **Category**: `Financial & Data Integrity`
- **Evidence**: `purchase()` (line 124) validates `terms.total_kobo`, `terms.schedule`, `schedule_progress`, and top-level aggregate kobo fields, but does not validate `terms.deposit_kobo`, `terms.quantity`, `terms.count`, `terms.threshold_percent`, `terms.delivery_days`, `r.agreement_hash`, `r.role`, or `r.buyer_user_id`.
- **Impact**: Malformed or truncated `deposit_kobo` or contractual term fields pass runtime verification silently and flow into consumer UI displays, violating the module's fail-closed contract for verified financial responses.
- **Recommendation**: Validate `validAmount(terms.deposit_kobo)`, positive safe integer checks for `quantity`/`count`/`delivery_days`, `threshold_percent` bounds (0-100), and string checks for `agreement_hash`, `role`, and `buyer_user_id` inside `purchase()`.

### 14. [MEDIUM] Consumer Mutation class tracks pending state only in memory with a single global slot

- [x] **Status**: fixed (web/src/lib/consumer.ts Mutation tracks unconfirmed actions per address and exposes hasUnresolved and recoveryReference, which ConsumerPurchase shows after a reload)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/consumer.ts` (lines `232-259`)
- **Category**: `Reliability & Financial Safety`
- **Evidence**: `Mutation.pending` (line 234) is stored only in memory as a single slot across all URLs, while each `MutationIntent` persists its unresolved idempotency key and payload hash in `sessionStorage`. After a page reload, `pending` is `null` so `retry()` always throws "Re-enter the original details", and calling `send()` with edited inputs on the same URL hits a persisted fingerprint conflict in `MutationIntent`.
- **Impact**: Consumers or sellers handling an unconfirmed consumer-sale mutation across a page reload cannot reliably retry or recover the pending action from the `Mutation` helper alone.
- **Recommendation**: Expose per-URL unresolved state (`hasUnresolved(url)`, `recoveryReference(url)`) from `Mutation` backed by `MutationIntent`, and handle per-URL pending tracking cleanly instead of a single in-memory `pending` slot.

### 15. [MEDIUM] InvoiceUpload collides on renamed identical files and reads invoice bytes twice

- [x] **Status**: fixed (web/src/lib/sale-options.ts reads an invoice once and includes its name and type in the retry identity)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/sale-options.ts` (lines `53-96`)
- **Category**: `Reliability & Error Handling`
- **Evidence**: In `InvoiceUpload.upload()`, line 66 computes `const key = `${user}:${organization}:${hash}`` (content SHA-256 only), and passes `${user}:${organization}:invoice:${hash}` as the `MutationIntent` scope while including `file_name: file.name` in the request body hashed by `MutationIntent`. It also reads the file twice via `file.arrayBuffer()` and `FileReader.readAsDataURL(file)`.
- **Impact**: Re-uploading the exact same invoice bytes with a renamed file in the same session collides on the `MutationIntent` storage key and fails with a payload fingerprint mismatch, blocking the upload until sessionStorage is cleared. Double-reading wastes memory on mobile devices up to 2 MB x 2.
- **Recommendation**: Read `file.arrayBuffer()` once and base64-encode the buffer directly (avoiding `FileReader`), and key the `MutationIntent` consistently with the upload identity (or return the cached confirmed upload result by hash without re-sending).

### 16. [MEDIUM] saleNextStep() lacks several valid sale lifecycle states and uses unguarded object lookup

- [x] **Status**: fixed (web/src/lib/sale-progress.ts covers the missing sale states and looks them up safely)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/sale-progress.ts` (lines `4-91`)
- **Category**: `UX / Workflow Correctness`
- **Evidence**: `saleNextStep()` (lines 4-91) omits active lifecycle states defined in `product-language.ts`, including `RECEIPT_ISSUE_REPORTED`, `BUYER_CONFIRMED`, `ACTIVATED`, `SUSPENDED`, `COMPLETED`, `PAID`, `OVERDUE`, and `EXPIRED`. Also line 84 uses `steps[state]` on a plain object without `Object.hasOwn`.
- **Impact**: Valid workflow states such as `RECEIPT_ISSUE_REPORTED` or `OVERDUE` (when `outstanding_kobo !== '0'`) fall through to the generic fallback ("Support: Check the current sale record"), misleading buyers and sellers about their next action. A prototype key like `constructor` returns `Object` instead of the fallback.
- **Recommendation**: Add explicit guidance entries for `RECEIPT_ISSUE_REPORTED`, `BUYER_CONFIRMED`, `ACTIVATED`, `SUSPENDED`, `COMPLETED`, `PAID`, `OVERDUE`, and `EXPIRED`, and guard lookup with `Object.hasOwn(steps, state)`.

### 17. [MEDIUM] One malformed guide publication drops all published guides back to static defaults

- [x] **Status**: fixed (web/src/lib/server/guides.ts skips only the malformed guide and keeps the other published guides)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/server/guides.ts` (lines `16-55`)
- **Category**: `Reliability & Content Availability`
- **Evidence**: In `loadGuides()`, lines 16-51 map over every article and throw inside `result.map(...)` when any single publication is malformed or missing `guide`/`sections`. Line 53 catches the error and discards the entire `result` array. Line 47 initializes `related` titles to `''` and leaves them empty if a related slug is missing from `published`.
- **Impact**: A single corrupted or partially migrated guide publication silently reverts every published guide on the site back to the hardcoded defaults. Unknown related slugs render links with blank titles.
- **Recommendation**: Validate and override each guide inside its own per-article `try/catch` so one bad publication falls back only that guide, and filter out `related` entries whose slug is not present in `published`.

### 18. [MEDIUM] Default FAQ claims role-based staff access, contradicting Terms of Service solo-owner model

- [x] **Status**: fixed (web/src/lib/website-defaults.json FAQ now says one owner uses the account, as the Terms do)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/website-defaults.json` (lines `29, 69`)
- **Category**: `Compliance / Product Contradiction`
- **Evidence**: web/src/lib/website-defaults.json lines 29 and 69 state: "Only your own staff, and the two businesses on each sale, can see it." and "Your staff see what their role allows, and each customer sees only the sales they are part of." By contrast, web/src/lib/legal-defaults.json line 17 (Terms of service) explicitly states: "One person manages each business account. The owner is responsible for its activity and must keep sign-in details private." and web/src/lib/product-language.ts defines only OWNER and REMOVED roles.
- **Impact**: The live default FAQ misleads business customers into expecting role-based multi-staff accounts when the contractual terms and solo-owner architecture restrict each business account to a single owner, creating a legal/support/account-sharing risk (owners sharing credentials with staff).
- **Recommendation**: Update both FAQ entries in website-defaults.json to accurately reflect the solo-owner model (one owner per business account) and keep the FAQ wording aligned with legal-defaults.json.

### 19. [MEDIUM] Client-side validation errors in admin/billing are masked as unconfirmed mutations by publicError()

- [x] **Status**: no change needed (web/src/lib/financial-input.ts throws UserFacingError, and publicError in web/src/lib/api/reliable.ts already returns that message, so billing validation errors are not masked)
- **Shard**: `18_web_routes_public_auth_admin`
- **File**: `web/src/routes/admin/billing/+page.svelte` (lines `96-139`)
- **Category**: `Frontend / UX / Financial Operations`
- **Evidence**: Inside `save()`, `positiveNaira(paid, receipt.outstanding_kobo)` and `actualPaymentTime(receivedAt)` throw plain `Error` instances on invalid amounts or future timestamps, but the `catch (cause)` block calls `publicError(cause, 'The change is unconfirmed. Refresh before trying again.')`, which ignores non-`UserFacingError` messages and returns the generic fallback string.
- **Impact**: When an admin enters a payment amount exceeding `outstanding_kobo`, a zero/negative amount, or an invalid/future receipt timestamp, the UI displays `"The change is unconfirmed. Refresh before trying again."` instead of the validation reason, misleading the operator into thinking a mutation may have been sent.
- **Recommendation**: Validate `positiveNaira` and `actualPaymentTime` before calling `intent.run(...)` (or use `errorText(cause, ...)` / `UserFacingError` for client-side validation errors) so validation failures are clearly distinguished from unconfirmed network mutations.

### 20. [MEDIUM] Single shared MutationIntent key in admin/controls locks out unrelated targets after an unconfirmed command

- [x] **Status**: fixed (web/src/routes/admin/controls/+page.svelte keeps a retry key per command and target, so one unconfirmed command no longer blocks other targets)
- **Shard**: `18_web_routes_public_auth_admin`
- **File**: `web/src/routes/admin/controls/+page.svelte` (lines `4-92`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: Line 4 creates a single component-level `const intent = new MutationIntent('admin-controls', '/api/v1/ops/commands')`, which persists its `StoredIntent` under the single `sessionStorage` key `kredit.intent.v1:admin-controls:%2Fapi%2Fv1%2Fops%2Fcommands`. In `MutationIntent.run` (`web/src/lib/api/mutation.ts`), an unconfirmed (`unknown`) outcome leaves `this.saved` in `sessionStorage` and rejects any subsequent call whose payload fingerprint differs.
- **Impact**: If any protected control command (e.g., suspending one user or retrying one debit) ends with an unconfirmed network/server error, all other protected commands for different targets or actions on `/admin/controls` are blocked in that browser session for 15 minutes (or until `sessionStorage` is cleared), even when an operator switches to an unrelated target.
- **Recommendation**: Key the `MutationIntent` scope by target identity and command type (e.g., via a `Map<string, MutationIntent>` keyed by `${command_type}:${target_type}:${target_id}`), matching the pattern used in `admin/approvals/+page.svelte` and `admin/reconciliation/+page.svelte`, and surface a clear recovery link when an intent is unresolved.

### 21. [MEDIUM] Strict text(r.trading_name) decoding silently drops existingBusinesses when trading_name is null or omitted

- [x] **Status**: fixed (web/src/routes/buyer-invitations/[token]/+page.svelte accepts a missing trading name and keeps the existing businesses)
- **Shard**: `18_web_routes_public_auth_admin`
- **File**: `web/src/routes/buyer-invitations/[token]/+page.svelte` (lines `26-40`)
- **Category**: `Frontend / UX / Data Integrity`
- **Evidence**: In `onMount`, `/api/v1/organizations` is decoded with `return { id: text(r.id), name: text(r.trading_name) || text(r.legal_name) };` and any error is swallowed by `.catch(() => {})`. In `web/src/lib/api/reliable.ts`, `text()` throws `RequestError` if the value is not a string (e.g., `null` or `undefined`).
- **Impact**: If any organization returned by `/api/v1/organizations` has an omitted or `null` `trading_name`, `text(r.trading_name)` throws and the swallowed error silently clears `existingBusinesses` to `[]`, hiding the existing-business selector and forcing an existing owner to create a duplicate business.
- **Recommendation**: Use `optionalText(r.trading_name) || text(r.legal_name)` (matching `account/suppliers/+page.svelte` and `admin/organizations/+page.svelte`) so organizations without a trading name decode cleanly.

### 22. [MEDIUM] Refreshing customers overwrites edited form fields from URL parameters; invite intent lacks user scope

- [x] **Status**: fixed (web/src/routes/workspace/give/+page.svelte fills from the link once only and scopes the invitation retry key to user and organization)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/give/+page.svelte` (lines `135-148, 154-161`)
- **Category**: `Bug / Data Loss & Idempotency`
- **Evidence**: `load()` unconditionally overwrites `goods`, `amountText`, and `kind` from `location.search` (lines 135-140) every time it runs, including when the user clicks "Refresh customers" (lines 328-331) after inviting a new business customer. Line 154 also creates `new MutationIntent('give-invite', path)` without `account.userID`.
- **Impact**: If the seller arrived via a pre-filled link (e.g., "sell again"), edited goods or amount, and then invited a new customer and clicked "Refresh customers", their edits are wiped back to the URL query parameters.
- **Recommendation**: Hydrate form fields from URL query parameters only once on initial mount (guarded by a flag), and scope the invitation `MutationIntent` by `${account.userID}:${organizationID}`.

### 23. [MEDIUM] Weak origin/protocol validation on returned `invitation_url` before sharing

- [x] **Status**: fixed (web/src/lib/api/reliable.ts customerInvitationURL accepts only secure invitation links on this site; the give and new-customer pages use it)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/give/+page.svelte` (lines `174-177`)
- **Category**: `Security / Validation`
- **Evidence**: `give/+page.svelte:174` only checks `url.pathname.startsWith('/buyer-invitations/')` without validating `url.protocol`, `url.origin`, or userinfo. `partners/customers/new/+page.svelte:74-81` checks `['https:', 'http:'].includes(url.protocol)`, `url.pathname.startsWith('/buyer-invitations/')`, and no userinfo, but does not check `url.origin === location.origin` (or disallow `http:` on an `https:` page).
- **Impact**: A misconfigured `PublicBaseURL`, proxy, or compromised response supplying `https://external.example/buyer-invitations/x` passes validation in both pages and is presented in the copyable input and WhatsApp share button as a trusted Kredit customer invite link (phishing vector).
- **Recommendation**: Validate `invitation_url` against `url.origin === location.origin` (or an explicit allowlisted origin when `PublicBaseURL` differs from the web origin), require `https:` when `location.protocol === 'https:'`, reject userinfo, and extract this into a shared helper used by both `give/+page.svelte` and `partners/customers/new/+page.svelte`.

### 24. [MEDIUM] Missing deposit/depositDate validation and silent disabled submit in consumer credit form

- [x] **Status**: fixed (web/src/routes/workspace/give/+page.svelte checks the deposit and its date and says what is missing beside the disabled button)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/give/+page.svelte` (lines `80-89, 480-492`)
- **Category**: `Bug / Validation & Financial UX`
- **Evidence**: `ready` (lines 80-89) does not validate `personal.depositDate` or `parseNaira(personal.deposit)` when `kind === 'person'`. Line 490 displays `dateLabel(kind === 'person' && parseNaira(personal.deposit) > 0 ? personal.depositDate : dueDate)`. Also `ready` silently disables submit for `amount > 2_500_000_000` (₦25M), short `goods`, or short `personPhone` with no inline guidance.
- **Impact**: A seller entering a deposit without choosing a deposit date sees "starting Date unavailable" in the summary and can submit an invalid request. Sellers hitting other guards (e.g., ₦25M consumer cap, 2-char item description) get a disabled button with no explanation.
- **Recommendation**: Require valid non-empty `personal.depositDate` (and `depositDate <= dueDate` / valid `parseNaira(personal.deposit) >= 0`) in `ready` whenever `personal.deposit` is entered, and render concise inline validation messages explaining why submit is disabled.

### 25. [MEDIUM] Retry button after invalid workspace error falsely shows empty-business state

- [x] **Status**: fixed (web/src/routes/workspace/help/+page.svelte retry repeats the business check instead of showing the empty state)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/help/+page.svelte` (lines `74-75, 172`)
- **Category**: `Bug / UX & Validation`
- **Evidence**: Lines 74-75 assign `organizations = result;` before calling `organizationID = requestedWorkspace(result);`. If `requestedWorkspace` throws (e.g. invalid `?organization=` query), `organizations` is non-empty while `organizationID` is `''`. The retry button on line 172 calls `organizations.length ? loadCases() : initialize()`.
- **Impact**: Clicking "Try again" calls `loadCases()` with an empty `organizationID`, which immediately clears `error` and returns without fetching. The page then falsely tells an existing business owner: "Create a business account to send and track help requests."
- **Recommendation**: Assign `organizations = result` only after `requestedWorkspace(result)` succeeds (or change the retry handler to `organizationID ? loadCases() : initialize()`).

### 26. [MEDIUM] Raw error leakage, hidden "Open sale" link, and broken link role in payment review table

- [x] **Status**: fixed (web/src/routes/workspace/money/received/+page.svelte hides raw errors, always shows the sale link and keeps correct table roles)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/money/received/+page.svelte` (lines `183-186, 293-299, 346-360`)
- **Category**: `Bug / Accessibility & Error Handling`
- **Evidence**: Lines 183-186 assign `reviewError = cause instanceof Error ? cause.message : ...` instead of `errorText`/`publicError`. Lines 293-299 nest the "Open sale" link inside `{#if claim.goods_description}`. Lines 346-360 place `role="cell"` directly on the `<a>` element (`<a role="cell" ...>`), and mobile CSS (`display: none` on `.table-head`) reorders cells without labels.
- **Impact**: Raw browser errors like `"Failed to fetch"` can leak into the confirmation dialog. Pending payment claims with an empty `goods_description` lose their "Open sale" link, forcing sellers to decide without inspecting the sale. Putting `role="cell"` on `<a>` overrides its semantic link role for screen-reader users.
- **Recommendation**: Use `errorText(cause, ...)` in `confirmDecision()`, render the "Open sale" link whenever `claim.credit_request_id` is present (regardless of `goods_description`), and wrap `<a>` inside `<span role="cell">` (or use a real semantic `<table>` with responsive labels).

### 27. [MEDIUM] Onboarding intent blocks contact change, empty versions show Agreed, and dead MFA link

- [x] **Status**: fixed (web/src/routes/workspace/onboarding/+page.svelte lets a person change contact after a timeout, never shows empty versions as agreed, and links to security when a second step is needed)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/onboarding/+page.svelte` (lines `136-139, 280-281, 322, 356`)
- **Category**: `Bug / Idempotency & Accessibility`
- **Evidence**: Line 136 caches `new MutationIntent('onboarding', url)` per URL without user scope; clicking "Use another contact or request a new code" (line 322) leaves an unresolved `contacts/challenges` intent blocking the new contact/channel for 15 minutes. Line 356 checks `profile.terms_version === terms && profile.privacy_version === privacy` without requiring `Boolean(terms && privacy)`. Line 280 renders mutation errors with `role="status"` and `.notice` styling, and line 281 checks `message.includes('MFA')` even though `reliable.ts:104` emits `"Confirm it is you with your authenticator code, then try again."`
- **Impact**: Users who hit a timeout requesting an OTP cannot switch to another email/phone as prompted. Empty server version strings falsely display `"Agreed"` and disable consent acceptance. Errors are announced politely instead of as alerts, and the `"Open security"` MFA shortcut is dead code.
- **Recommendation**: Scope `MutationIntent` by user ID (and per contact/channel for OTP challenges, or allow clearing after user-confirmed retry), require `Boolean(terms && privacy)` before showing `"Agreed"`, split error vs success banners (`role="alert"` vs `role="status"`), and track `step_up_required` via `error.code` instead of substring matching `'MFA'`.

### 28. [MEDIUM] Duplicate key crash and silent record hiding when multiple buyer users share a `buyer_business_id`

- [x] **Status**: fixed (web/src/routes/workspace/partners/customers and today/+page.svelte group by business and buyer, so people sharing a business no longer crash the list or hide records)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/partners/customers/+page.svelte` (lines `43-49`)
- **Category**: `Bug / Financial Correctness`
- **Evidence**: `customers/+page.svelte:43` keys each business customer row as ``b:${firm.buyer_business_id}`` and links to `/workspace/partners/customers/${firm.buyer_business_id}`. The backend (`internal/reports/customers.go:44-49`) groups rows by `(buyer_user_id, buyer_business_id)`. `customers/[id]/+page.svelte:95` uses `customers.find((item) => item.buyer_business_id === customerID)`.
- **Impact**: When two buyer users are connected under the same `buyer_business_id`, the customers list throws a Svelte duplicate `{#each}` key error (`each_key_duplicate`), and the customer detail page silently shows only the first user's history/statement while hiding the second user's sales.
- **Recommendation**: Key business rows by `(buyer_business_id, buyer_user_id)` (e.g., ``b:${firm.buyer_business_id}:${firm.buyer_user_id}``), pass `buyer_user_id` in the detail link query string (matching `give/+page.svelte:141-145`), and disambiguate in `customers/[id]/+page.svelte` (falling back explicitly or showing an ambiguity error if omitted).

### 29. [MEDIUM] Unnormalized phone invitation target and missing org/user scoping on invite page

- [x] **Status**: fixed (web/src/routes/workspace/partners/customers/new/+page.svelte sends phone numbers in +234 form, scopes the retry key to the user and keeps the organization in back links)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/partners/customers/new/+page.svelte` (lines `57-65, 93, 115`)
- **Category**: `Bug / Validation Consistency`
- **Evidence**: `partners/customers/new/+page.svelte:60` sends raw `target` when `targetType === 'phone'`, whereas `give/+page.svelte:164` calls `normalizeNigerianPhone(newPhone)`. The backend `normalizeTarget` (`internal/buyers/store.go:593-602`) only strips whitespace/punctuation and does not convert `0803...` to `+234803...`.
- **Impact**: Invitations sent with local `0803...` format produce non-E.164 targets that differ from `give/+page.svelte` invitations (`+234803...`), risking SMS/WhatsApp delivery failures, duplicate invitation records, or OTP target mismatches. Lines 93 and 115 also drop `?organization=` on back links.
- **Recommendation**: Normalize phone targets with `normalizeNigerianPhone(target)` when `targetType === 'phone'`, scope `MutationIntent` with `account.userID`, and preserve `?organization=${encodeURIComponent(organizationID)}` in both customer back links. Also share the `invitation_url` origin check with `give/+page.svelte`.

### 30. [MEDIUM] Expired/pending requests break buyer total owed; `<IdentityChecks />` is not scoped to selected business

- [x] **Status**: fixed (web/src/routes/workspace/purchases/+page.svelte counts expired and pending requests as owing nothing and limits identity checks to the chosen business, its representative and the signed-in person)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/purchases/+page.svelte` (lines `54-71, 269`)
- **Category**: `Bug / Financial Accuracy`
- **Evidence**: The `outstanding` `$derived` allowlist (lines 59-70) treats sales with `item.obligation == null` as `0` only for `'DRAFT'`, `'SENT'`, `'BUYER_REVIEWING'`, `'BUYER_ACCEPTED'`, `'VERIFICATION_PENDING'`, `'READY_TO_RELEASE'`, `'GOODS_RELEASED'`, `'RECEIPT_CONFIRMATION_PENDING'`, `'CANCELLED'`, and `'DECLINED'`, omitting `'EXPIRED'`, `'PENDING_BUYER_CONFIRMATION'`, and `'RECEIPT_ISSUE_REPORTED'`. Line 269 also renders `<IdentityChecks />` without `subjectID`.
- **Impact**: Any buyer with a single expired or `PENDING_BUYER_CONFIRMATION` request without an obligation sees `"You owe: Not confirmed"` instead of their accurate total. `<IdentityChecks />` displays checks from all businesses rather than the selected purchasing business (and even when `portal` fails to load).
- **Recommendation**: Add `'EXPIRED'`, `'PENDING_BUYER_CONFIRMATION'`, and `'RECEIPT_ISSUE_REPORTED'` to the zero-obligation allowlist (or derive directly from whether an obligation is expected for the state), and guard `<IdentityChecks subjectID={portal.business.id} />` inside `{#if portal}`. Also replace `adminPost` on line 16 with a buyer-named helper / `MutationIntent`.

### 31. [MEDIUM] Payment date amendment consent screen hides supplier/goods and allows acting on expired requests

- [x] **Status**: fixed (web/src/routes/workspace/purchases/amendments/+page.svelte shows supplier and goods before consent, blocks expired requests and scopes the retry key to the user)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/purchases/amendments/+page.svelte` (lines `64, 85, 110-124`)
- **Category**: `UX / Financial Consent & Correctness`
- **Evidence**: Line 112 shows only raw `obligation_id` UUID (`Reference: {c.obligation_id}`) with no supplier name, goods description, or link to the sale/obligation. Line 110 prints `c.state.replaceAll('_', ' ')` instead of `productLabel(c.state)`. Lines 122-124 render active Accept/Reject buttons for `c.state === 'awaiting_buyer'` without checking `Date.parse(c.expires_at) <= Date.now()`. Line 85 omits user ID from `MutationIntent`.
- **Impact**: Buyers are asked to give legally binding consent ("I have read these exact dates and I agree to them") without seeing which supplier or goods the amendment concerns, and can attempt to accept/reject expired proposals.
- **Recommendation**: Include supplier name, goods description, and an obligation link from the API response, check expiry client-side before enabling decision buttons, use `productLabel(c.state)`, clear `message` inside `load()`, and scope `MutationIntent` with `account.userID`.

### 32. [MEDIUM] Post-creation confirmation notice (?created=1) is immediately cleared on mount by $effect

- [x] **Status**: fixed (web/src/routes/workspace/sales/[id]/+page.svelte keeps the sale-saved notice on first load)
- **Shard**: `20_web_routes_workspace_2`
- **File**: `web/src/routes/workspace/sales/[id]/+page.svelte` (lines `148-152, 510-523`)
- **Category**: `Frontend / UX / Svelte 5 Reactivity`
- **Evidence**: Lines 148-152 initialize `notice = $state(page.url.searchParams.get('created') === '1' ? 'Sale saved. Check its status below before sharing the link or releasing goods.' : '')`, but the `$effect` at lines 510-523 runs on mount and unconditionally resets `notice = ''` inside `untrack(...)` before calling `void load(requestID, selectedOrg)`.
- **Impact**: When a seller creates a sale and is redirected with `?created=1`, the confirmation banner is immediately wiped out on mount before the user can see it, leaving no post-creation guidance.
- **Recommendation**: Track the previous `requestID` (or check `page.url.searchParams.get('created') === '1'` on initial mount) so `notice` is only cleared when navigating to a different sale, not on initial mount.

### 33. [MEDIUM] Settings save errors are rendered as status notices (role="status") instead of error alerts (role="alert")

- [x] **Status**: fixed (web/src/routes/workspace/settings billing, credit-policy and settlement pages announce save errors as alerts)
- **Shard**: `20_web_routes_workspace_2`
- **File**: `web/src/routes/workspace/settings/billing/+page.svelte` (lines `48-51, 60`)
- **Category**: `Frontend / Accessibility / UX`
- **Evidence**: In `billing/+page.svelte` (lines 48-51, 60), `credit-policy/+page.svelte` (lines 54-56, 67), and `settlement/+page.svelte` (lines 67-71, 86), `save()` catches errors and assigns them to `message`, which is rendered as `<p class="notice" role="status">{message}</p>`.
- **Impact**: Failed save operations (such as optimistic-lock conflicts or invalid bank/billing inputs) are styled as positive/neutral status notices with `role="status"` instead of assertive `role="alert"` error banners, risking missed screen-reader announcements and user confusion over whether changes were saved.
- **Recommendation**: Separate `saveError` (rendered with `role="alert"` and `.error` styling) from `message` (rendered with `role="status"` and `.notice` styling) across `billing/+page.svelte`, `credit-policy/+page.svelte`, and `settlement/+page.svelte`.

### 34. [LOW] CommandPalette ARIA listbox violations, parent-close gap, and focus-return race on navigation

- [x] **Status**: partially fixed (`web/src/lib/components/CommandPalette.svelte` closes dialog on parent `open=false` and clears `returnFocus` after restore)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/CommandPalette.svelte` (lines `24-31,54-69,106-130`)
- **Category**: `Frontend UX / Accessibility`
- **Evidence**: `web/src/lib/components/CommandPalette.svelte:114-130` places `<button role="option">` inside un-annotated `<li>` children of `<ul role="listbox">`, and the search `<input>` (lines 108-113) lacks `role="combobox"`, `aria-expanded`, `aria-controls`, and `aria-activedescendant`. Lines 60-69 call `close()` (async `tick()` + `returnFocus?.focus()`) and `goto(href)` synchronously without awaiting, risking focus jumping back after navigation starts. Lines 24-30 do not close `<dialog>` or restore focus when the parent sets `open = false`. Line 56 sets `selected = -1` on `ArrowDown` when `results.length === 0`.
- **Impact**: Screen-reader users do not receive listbox/option semantics or active-option announcements while filtering admin routes; closing via parent state leaves the dialog/focus state inconsistent; and `returnFocus` races with `goto()`.
- **Recommendation**: Implement the ARIA combobox pattern (`role="combobox"`, `aria-controls`, `aria-expanded`, `aria-activedescendant`, `role="presentation"` on `<li>` or `div` options with unique IDs); accept a `restoreFocus` flag in `close(restore = true)` so `pick`/`Enter` pass `false` before `goto()`; handle `else if (!open && wasOpen)` inside `$effect` (matching `OwnerDialog.svelte`); and guard `ArrowDown` when `results.length === 0`.

### 35. [LOW] ConnectivityBanner z-index collides with sticky PortalNav; minor PortalNav a11y/CSS issues

- [x] **Status**: partially fixed (`web/src/lib/components/ConnectivityBanner.svelte` raises z-index to 60)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/ConnectivityBanner.svelte` (lines `12-17,41-52`)
- **Category**: `Frontend UX / Accessibility`
- **Evidence**: `web/src/lib/components/ConnectivityBanner.svelte:44` uses `position: sticky; top: 0; z-index: 40;`, colliding with `PortalNav.svelte:338` (`position: sticky; top: 0; z-index: 40;`) and sitting below `.site-header` (`z-index: 50`, `app.css:359`). `update(false)` (line 15) also does not clear `restoreTimer`. Additionally, `PortalNav.svelte:169,179` emit `aria-controls={moreID}` when `#moreID` is unmounted (`moreOpen === false`), `.more-sheet` lacks backdrop click-to-close, `app.css:1563` overrides `.desktop-primary a.give` pill radius (`999px`) with `border-radius: var(--radius) !important`, and `PortalNav.svelte:418,451` duplicate the same `::after` CSS block.
- **Impact**: While scrolled on mobile/desktop, the sticky offline/restored warning is hidden beneath the nav bar, reducing visibility of offline financial-action warnings. `PortalNav` emits dangling `aria-controls` references and misses backdrop dismissal on desktop drawers.
- **Recommendation**: Raise `ConnectivityBanner` above nav bars (e.g. `z-index: 60`) and offset sticky nav or render the banner in a non-overlapping fixed/top-stack slot; clear `restoreTimer` when transitioning offline. In `PortalNav.svelte`, omit `aria-controls` when `!moreOpen`, add backdrop click handling on `.more-sheet`, remove duplicate CSS at line 451, and align `.give` button radius with the square design token or exclude `.give` in `app.css:1563`.

### 36. [LOW] Missing encodeURIComponent in ConsumerSales, ConsumerPurchase, and DSA link builders

- [x] **Status**: partially fixed (`web/src/lib/components/ConsumerSales.svelte` wraps `s.id` and `s.organization_id` with `encodeURIComponent`)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/ConsumerSales.svelte` (lines `38-43`)
- **Category**: `Frontend UX / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/ConsumerPurchase.svelte:171` interpolates `${organization}` without `encodeURIComponent`. `web/src/lib/components/ConsumerSales.svelte:39-42` interpolates `${s.id}` and `${s.organization_id}` without `encodeURIComponent`. `web/src/lib/components/DSA.svelte:368` interpolates `${data.self.code}` into a hardcoded `https://kredit.ng/join?ref=...` URL without `encodeURIComponent`.
- **Impact**: Inconsistent with the rest of the codebase (`ConsumerPayments.svelte:41`, `attention.ts:20`). Non-UUID identifiers or special characters in IDs/codes would produce malformed URLs or query-parameter injection in links; hardcoded `https://kredit.ng` in `DSA.svelte` also breaks staging/local referral links.
- **Recommendation**: Wrap all interpolated IDs, org IDs, and referral codes in `encodeURIComponent(...)`, and build the referral link from `location.origin` (or a configured public site origin) when available.

### 37. [LOW] FeeInvoices lacks request cancellation, fetches empty URL on refresh, and drifts from formatKobo/types

- [x] **Status**: fixed (`web/src/lib/components/FeeInvoices.svelte` aborts superseded/unmounted fetches and disables refresh on empty URL)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/FeeInvoices.svelte` (lines `4-5,46-55,112,128-130`)
- **Category**: `Reliability & Concurrency / Financial & Ledger Correctness`
- **Evidence**: `web/src/lib/components/FeeInvoices.svelte:54` calls `checkedJSON(source, record)` without an `AbortSignal` (same omission in `FeeOperations.svelte:54`, `AdminAttention.svelte:19`, and `IdentityChecks.svelte:34`). Line 112 (`Refresh bills`) calls `load(url)` unconditionally even when `url` is empty (fetching the current HTML page). Line 47 divides integer kobo by `100` in float instead of using `formatKobo`. Line 4 (`Line` type) omits `deducted_kobo` parsed at line 81 (confirmed present in `internal/billing/invoices.go:24`). Line 129 labels every fee type other than `'base_service'` as `'Collection fee'`.
- **Impact**: Unnecessary bandwidth/teardown overhead on org switches, a broken refresh call when no business is selected, minor currency formatter drift away from the BigInt-safe helper, TS type drift, and silent mislabelling of any future fee type.
- **Recommendation**: Use `LatestRequest` + `AbortSignal` across `FeeInvoices.svelte`, `FeeOperations.svelte`, `AdminAttention.svelte`, and `IdentityChecks.svelte`; disable `"Refresh bills"` and guard `if (!source)` when `url` is empty; switch to `formatKobo` from `$lib/money`; add `deducted_kobo: number` to `Line`; and map unknown fee types cleanly with `productLabel(line.type)`.

### 38. [LOW] IdentityChecks phone maxlength truncates formatted Nigerian numbers and skips client file validation

- [x] **Status**: partially fixed (`web/src/lib/components/IdentityChecks.svelte` raises phone `maxlength` from 14 to 20)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/IdentityChecks.svelte` (lines `56-64,91,109-125,224-230`)
- **Category**: `Frontend UX / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/IdentityChecks.svelte:229` sets `maxlength="14"` on the NIN-linked phone input without calling `normalizeNigerianPhone()`. Lines 109-119 (`upload()`) omit `file.size === 0` and MIME allowlist checks (unlike `DisputeDetail.svelte:55-61`) and assume `String(reader.result).split(',')[1]` is non-empty. Lines 57-63 call `record(c.safe_result)` three times per row (which throws for the entire list if `safe_result` is ever null/missing). Lines 192-194 reuse `values[item.id]` across review evidence and input flows, and line 91 displays `"Check saved..."` even after OTP send or rejection.
- **Impact**: Valid formatted Nigerian phone numbers like `+234 803 123 4567` (17 chars) or `234-803-123-4567` (16 chars) are silently truncated by `maxlength="14"`, causing frustrating verification failures. Empty or unsupported file selections hit the backend unnecessarily (and leave no retry path without re-selecting a different file). If `safe_result` is unexpectedly null, the entire checks screen crashes.
- **Recommendation**: Raise `maxlength` to `20` and normalize with `normalizeNigerianPhone()` before posting; validate `file.size > 0`, `file.size <= 2 * 1024 * 1024`, allowed MIME types, and non-empty base64 payload; parse `safe_result` once defensively (defaulting to `{}` when null); disable `phone_start` while an OTP operation is pending if the backend forbids overlapping starts; and tailor completion copy per action.

### 39. [LOW] Money.svelte abbreviated mode truncates BigInt division and drops sign on sub-naira negative values

- [x] **Status**: partially fixed (`web/src/lib/components/Money.svelte` fixes sign placement on abbreviated negative amounts)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/Money.svelte` (lines `8-16`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: `web/src/lib/components/Money.svelte:11` passes `amount / 100n` (BigInt integer division, which truncates toward zero) directly to `Intl.NumberFormat('en-NG', { notation: 'compact', maximumFractionDigits: 1 })`.
- **Impact**: In `abbreviated` mode, sub-naira negative amounts (e.g., `-99n`, `-₦0.99`) truncate to `0n` and render `₦0` (dropping both the minus sign and magnitude), and amounts like `15090n` (`₦150.90`) truncate to `₦150` instead of `₦150.9`.
- **Recommendation**: Convert exact kobo to a signed decimal value preserving fractional kobo (or format with full `formatKobo` whenever `|amount| < 100_000n` so small amounts and signs are never truncated by compact notation).

### 40. [LOW] NotificationHistory omits Africa/Lagos timezone, hides active filter state, and uses index keys

- [x] **Status**: partially fixed (`web/src/lib/components/NotificationHistory.svelte` formats dates in `Africa/Lagos` timezone)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/NotificationHistory.svelte` (lines `91-96,162-164,245-262`)
- **Category**: `Frontend UX / Accessibility / Reliability & Concurrency`
- **Evidence**: `web/src/lib/components/NotificationHistory.svelte:94` calls `toLocaleString('en-NG', { dateStyle: 'medium', timeStyle: 'short' })` without `timeZone: 'Africa/Lagos'`. Lines 246 and 258-262 style `.toolbar` background as `var(--color-primary)` (`#be4227` in light mode) and `button.active` background and border as `var(--color-accent)` (also `#be4227`). Line 163 keys the filtered list by index (`{#each visible as item, i (i)}`) instead of `item.id`.
- **Impact**: Timestamps render in the viewer's device timezone instead of the contractual Lagos clock (`business-time.ts:1`); the active filter button loses its border and has zero contrast distinction against the toolbar background; and index keys reuse DOM nodes across filter switches.
- **Recommendation**: Reuse `readableDateTime()` from `$lib/datetime` (enforces `Africa/Lagos`); style `button.active` with `background: var(--color-on-primary); color: var(--color-primary);` for unmistakable active state contrast; and key the list by `(item.id)`.

### 41. [LOW] Targeted minor defects across PublishedLegalDocument, attention, dialogs, admin-client, and list keys

- [x] **Status**: partially fixed (`web/src/lib/components/PublishedLegalDocument.svelte` strips trailing punctuation from auto-linked URLs)
- **Shard**: `16_web_core_and_lib_1`
- **File**: `web/src/lib/components/PublishedLegalDocument.svelte` (lines `8-16`)
- **Category**: `Frontend UX / Accessibility / Reliability & Concurrency`
- **Evidence**: Multiple concrete minor defects: (1) `web/src/lib/components/PublishedLegalDocument.svelte:10` regex `https?:\/\/[^\s)]+` captures trailing sentence punctuation (`.`, `,`, `;`) into `<a href>`. (2) `web/src/lib/attention.ts:55,63` falls back to `item.id` (an obligation ID) when `credit_request_id` is empty, creating broken `/workspace/sales/{obligation_id}` links. (3) `web/src/lib/admin-client.ts:49` silently coerces missing/non-numeric `current_version` to `0` instead of throwing. (4) `web/src/lib/api/onboarding-settings.ts:39` reads `window.location.search` in a default parameter (unsafe if called during SSR). (5) `web/src/lib/components/OwnerDialog.svelte:36-53` does not close/restore focus on unmount when mounted with `open={true}` (as in `PlatformSettingHistory.svelte:26`); `ProtectedActionDialog.svelte:23-39` and `PaymentReview.svelte:21-24` never restore focus (`PaymentReview` also hardcodes `id="payment-review-title"`). (6) Index-keyed `{#each}` on dynamic/record lists at `ConsumerSales.svelte:263`, `DSA.svelte:439,463`, and `PlatformSettingHistory.svelte:50` (and `NotificationHistory.svelte:163`). (7) `PersonalSaleOptions.svelte:21` checks `options.deposit !== '0'` (shows Deposit date for `'0.00'`); `ConsumerPayments.svelte:23` leaves stale data if `organizationID` becomes `''`; `FeedbackPrompt.svelte:154` sets `cursor: wait` even when `completed === true`.
- **Impact**: Broken autolinked URLs in legal pages, potential broken sale links from attention queue, silently zeroed version numbers on admin command previews, lost keyboard focus after closing dialogs, and minor DOM-reuse/state artifacts across lists and forms.
- **Recommendation**: Trim trailing `[.,;:!?]` from autolinked URLs in `PublishedLegalDocument.svelte`; fallback to `/workspace/money/owed` (or skip sale link) when `credit_request_id` is absent in `attention.ts`; verify `Number.isSafeInteger(version) && version >= 0` in `admin-client.ts:49`; guard `typeof window !== 'undefined'` in `onboarding-settings.ts:39`; add unmount cleanup focus restoration to `OwnerDialog`, `ProtectedActionDialog`, and `PaymentReview` (and use `$props.id()` in `PaymentReview`); key dynamic lists by record ID (`sale.id`, `r.id`, `h.id`, `item.id`); parse deposit with `parseNaira`; clear stale state in `ConsumerPayments`; and restrict `cursor: wait` in `FeedbackPrompt` to `busy`.

### 42. [LOW] Dead/wrong CSS variable fallbacks and minor ARIA issues in SaleCosts, SaleProgress, Skeleton, and StatusPill

- [x] **Status**: partially fixed (`web/src/lib/components/SaleCosts.svelte` removes self-referential and mismatched CSS variable fallbacks)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/components/SaleCosts.svelte` (lines `41, 55`)
- **Category**: `Accessibility / CSS Hygiene`
- **Evidence**: Multiple CSS declarations contain self-referential or wrong fallbacks: `var(--color-border, var(--color-border))` and `var(--color-muted, var(--color-primary))` in SaleCosts.svelte (lines 41, 55) and SaleProgress.svelte (lines 41-45, 72). In Skeleton.svelte (line 5), `role="status" aria-label="Loading"` wraps `<span class="sr-only">Loading…</span>` (double announcement). In StatusPill.svelte (line 8), `aria-label` is placed on a generic `<span>` with no ARIA role.
- **Impact**: Dead CSS fallbacks mask missing design tokens (or fall back to `--color-primary` instead of muted text); screen readers may double-announce loading skeletons or ignore `aria-label` on `StatusPill`.
- **Recommendation**: Remove self-referential CSS fallbacks and fix muted fallback colors in SaleCosts.svelte and SaleProgress.svelte; drop redundant `aria-label` on Skeleton.svelte's `role="status"` wrapper; replace `aria-label` on StatusPill.svelte with an `.sr-only` prefix (`<span class="sr-only">Status: </span>{label}`).

### 43. [LOW] SaleOverview openInvoice resets opening state without checking request.current()

- [x] **Status**: fixed (`web/src/lib/components/SaleOverview.svelte` checks `request.current()` before resetting `opening`)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/components/SaleOverview.svelte` (lines `39-44`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: In `openInvoice()`, line 43 executes `opening = false;` unconditionally inside `finally` without checking `if (request.current())`.
- **Impact**: If a newer invoice download request begins before an earlier one finishes (e.g., component state change/re-invocation), the superseded request resets the `opening` lock prematurely.
- **Recommendation**: Guard with `if (request.current()) opening = false;` inside `finally` to match the `request.current()` checks in `try` and `catch`.

### 44. [LOW] Minor UX and hydration bugs in ShareActions, SiteFooter, and SiteHeader

- [x] **Status**: partially fixed (`web/src/lib/components/ShareActions.svelte` distinguishes `AbortError` from clipboard/permission errors)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/components/ShareActions.svelte` (lines `20`)
- **Category**: `UX / Error Handling`
- **Evidence**: In `ShareActions.svelte` line 20, `catch` reports `"Sharing was cancelled."` for all errors including clipboard permission failures (`NotAllowedError`) in non-HTTPS or restricted contexts. In `SiteFooter.svelte` line 24, `new Date().getFullYear()` runs during SSR and client render. In `SiteHeader.svelte` lines 23-24, `page.url.pathname === href` misses trailing-slash URLs.
- **Impact**: Users whose browser blocks clipboard access are told sharing was cancelled; SiteFooter can trigger a hydration mismatch on Dec 31/Jan 1 UTC boundaries; SiteHeader loses active-page highlighting on trailing-slash paths.
- **Recommendation**: Distinguish `AbortError` ("Sharing was cancelled.") from other errors ("Could not share or copy. Copy the link manually.") in ShareActions.svelte; pass or fix the copyright year consistently in SiteFooter.svelte; normalize trailing slashes when matching active links in SiteHeader.svelte.

### 45. [LOW] VerifyIdentity renders raw String(e) error messages to users

- [x] **Status**: fixed (`web/src/lib/components/VerifyIdentity.svelte` uses `publicError(...)` instead of raw `String(e)`)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/components/VerifyIdentity.svelte` (lines `21-22`)
- **Category**: `Security & Error Handling / UX`
- **Evidence**: In `VerifyIdentity.svelte` line 21, `catch (e) { message = String(e); }` renders the raw error string (e.g., `Error: ...`) directly to the user instead of routing through `errorText` or `publicError`.
- **Impact**: Unexpected runtime, browser, or network errors are displayed verbatim with JS `Error:` prefixes rather than safe, user-friendly guidance.
- **Recommendation**: Import `publicError` from `$lib/api/reliable` and replace `message = String(e)` with `message = publicError(e, 'We could not confirm your identity. Try again.')` (preserving specific `UserFacingError` messages).

### 46. [LOW] validFeeTerms omits policy_revision check and rejects null min_fee_kobo

- [x] **Status**: fixed (`web/src/lib/fee-terms.ts` checks non-negative integer `policy_revision` and allows null `min_fee_kobo`)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/fee-terms.ts` (lines `3-16`)
- **Category**: `Data Validation & Schema Strictness`
- **Evidence**: `validFeeTerms()` (lines 3-16) does not check `policy_revision` (integer >= 0) and rejects `"min_fee_kobo": null` because `exactKobo(null)` returns `null`.
- **Impact**: A malformed `policy_revision` passes validation silently, and any backend/serializer emitting an explicit `null` for optional `min_fee_kobo` would cause `validFeeTerms` to return `false` and block fee disclosure and sale acceptance.
- **Recommendation**: Allow `item.min_fee_kobo === null || item.min_fee_kobo === undefined` (treating `null` as `0n`) and verify `Number.isInteger(item.policy_revision) && item.policy_revision >= 0` when present.

### 47. [LOW] Unguarded lowercase dictionary lookups can return Object.prototype properties

- [x] **Status**: fixed (`web/src/lib/product-language.ts` guards `labels` and `providerNames` lookups with `Object.hasOwn`)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/product-language.ts` (lines `160`)
- **Category**: `Reliability / Prototype Lookup`
- **Evidence**: `providerName()` indexes plain object `providerNames[key]` with a lowercased input string at line 160 without `Object.hasOwn`. Similarly, `consumer.ts` indexes `words[v]`, `actions[v]`, `events[v]` without `Object.hasOwn`.
- **Impact**: Strings matching `Object.prototype` keys (such as `"constructor"` or `"toString"`) return JavaScript functions instead of formatted fallback labels.
- **Recommendation**: Use `Object.hasOwn(map, key)` or `new Map(...)` for dynamic label lookups.

### 48. [LOW] saleView() does not validate integer bounds for grace_hours and schedule_count

- [x] **Status**: partially fixed (`web/src/lib/records.ts` validates integer `grace_hours` within `0..720`)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/records.ts` (lines `123-125`)
- **Category**: `Data Validation & Schema Strictness`
- **Evidence**: `saleView()` silently falls back on invalid types: `grace_hours: typeof row.grace_hours === 'number' ? row.grace_hours : 0` (no `Number.isInteger` or `>= 0` check) and `schedule_count: typeof row.schedule_count === 'number' ? row.schedule_count : 1`.
- **Impact**: NaN, negative, or fractional values for `grace_hours` and `schedule_count` pass through without failing validation.
- **Recommendation**: Validate `Number.isSafeInteger` and bounds (`grace_hours >= 0`, `schedule_count >= 1`) when present.

### 49. [LOW] drawdown() decoder does not validate optional outstanding_kobo

- [x] **Status**: fixed (`web/src/lib/trade-line-records.ts` validates optional `outstanding_kobo` with `kobo(...)`)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/trade-line-records.ts` (lines `64-86`)
- **Category**: `Data Validation & Schema Strictness`
- **Evidence**: `drawdown()` validates `principal_kobo` with `kobo()`, `legal_versions`, `fee_terms`, and `grace_hours`, but does not validate `row.outstanding_kobo` when present.
- **Impact**: A malformed `outstanding_kobo` value (negative number, float, or non-numeric string) passes decoding silently into trade-line statements.
- **Recommendation**: Add `if (row.outstanding_kobo != null) kobo(row.outstanding_kobo);` inside `drawdown()`.

### 50. [LOW] decodeWebsiteCopy preserves unvalidated extra properties via JSON round-trip

- [x] **Status**: fixed (`web/src/lib/website-content.ts` returns an explicit allowlisted `WebsiteCopy` instead of raw JSON round-trip)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/website-content.ts` (lines `134`)
- **Category**: `Security & Data Hygiene`
- **Evidence**: `decodeWebsiteCopy()` validates known fields and returns `JSON.parse(JSON.stringify(v))` at line 134, preserving arbitrary extra properties on the root copy, sections, guide, and contact objects.
- **Impact**: Unvalidated extra keys can survive decoding and persist into drafts/publications or client state.
- **Recommendation**: Return a freshly constructed allowlisted `WebsiteCopy` object containing only validated fields instead of cloning the raw input object.

### 51. [LOW] requestedWorkspace throws plain Error masked by publicError as a connection failure

- [x] **Status**: fixed (`web/src/lib/workspace-context.ts` throws `UserFacingError` so `publicError` preserves the message)
- **Shard**: `17_web_lib_2`
- **File**: `web/src/lib/workspace-context.ts` (lines `10-15`)
- **Category**: `UX / Error Handling`
- **Evidence**: `requestedWorkspace()` line 13 throws a plain `Error('This business is not available in your account.')` rather than `UserFacingError`. In `WorkspacePage.svelte` line 137, `publicError(cause, ...)` ignores plain `Error` instances and returns a generic connection error.
- **Impact**: Visiting a workspace URL with an unauthorized or stale `?organization=` ID displays "We could not check ... Check your connection and try again." instead of telling the user that the business is unavailable in their account.
- **Recommendation**: Throw `UserFacingError` (from `$lib/api/reliable`) in `requestedWorkspace()` so `publicError()` surfaces the exact message to the user.

### 52. [LOW] Uncancelled 15-second background polling in admin/setup

- [x] **Status**: no change needed (`web/src/routes/admin/setup/+page.svelte` already returns `() => clearInterval(timer)` from `onMount`)
- **Shard**: `18_web_routes_public_auth_admin`
- **File**: `web/src/routes/admin/setup/+page.svelte` (lines `134-138`)
- **Category**: `Frontend / Reliability`
- **Evidence**: The `onMount` interval polls `/api/v1/ops/setup` every 15 seconds without an `AbortController` or `LatestRequest` guard, and continues polling even when the document is hidden.
- **Impact**: Navigating away from `/admin/setup` while a poll request is in flight leaves the fetch uncancelled, and background tabs continue issuing authenticated admin API requests every 15 seconds.
- **Recommendation**: Use `LatestRequest` with `reads.cancel()` in the `onMount` cleanup and skip polling when `document.visibilityState === 'hidden'`.

### 53. [LOW] Missing empty-code check and unvalidated String(name) cast in /join referral page

- [x] **Status**: fixed (`web/src/routes/join/+page.svelte` rejects empty referral codes and validates `name` with `text(...)`)
- **Shard**: `18_web_routes_public_auth_admin`
- **File**: `web/src/routes/join/+page.svelte` (lines `8-16`)
- **Category**: `Frontend / UX`
- **Evidence**: `onMount` reads `code = (new URLSearchParams(location.search).get('ref') ?? '').trim()` and unconditionally fetches `/api/v1/dsa/code/` + `encodeURIComponent(code)`, then assigns `name = String(record(v).name)`.
- **Impact**: Visiting `/join` without a `ref` query parameter issues a pointless request to `/api/v1/dsa/code/`, and if the response object omits `name`, `String(record(v).name)` renders `"undefined invited you."` instead of treating the response as incomplete.
- **Recommendation**: Check `if (!code)` before calling `read(...)` to immediately set the unavailable-link error, and decode `name` with `text(record(v).name)` from `$lib/api/reliable` so missing/non-string names fail safely.

### 54. [LOW] Uncancelled organization fallback fetch and no retry button on seller dispute page

- [x] **Status**: fixed (`web/src/routes/workspace/disputes/[id]/+page.svelte` aborts fallback fetch on unmount and adds a Try again button)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/disputes/[id]/+page.svelte` (lines `12-23`)
- **Category**: `Reliability / Concurrency`
- **Evidence**: Lines 13-23 call `checkedJSON('/api/v1/organizations', ...)` inside `$effect` with no `AbortController`, `LatestRequest`, or teardown cleanup. No retry button is rendered on error.
- **Impact**: Fast navigation or `?organization=` changes can cause stale responses to update state after teardown or overwrite a newer state. Multi-business users arriving via a notification link without `?organization=` silently fall back to `items[0]` and get a 404 if the dispute belongs to another business.
- **Recommendation**: Use `LatestRequest` with a cleanup callback returning `() => reads.cancel()`, add a retry button on error, and consider a lightweight org-lookup endpoint or org switcher fallback for multi-business accounts.

### 55. [LOW] Index-keyed loops, inconsistent `MutationIntent` user scoping, dropped `attempt_id`, and hardcoded mandate adapter list

- [x] **Status**: partially fixed (`web/src/routes/workspace/purchases/history/+page.svelte` keys `corrections` and `decisions` loops by `id`)
- **Shard**: `19_web_routes_workspace_1`
- **File**: `web/src/routes/workspace/purchases/history/+page.svelte` (lines `89, 167-170, 196-210`)
- **Category**: `Reliability / Maintainability`
- **Evidence**: `customers/[id]/+page.svelte:130` clears `organizationID = ''` on load start (line 80), dropping `?organization=` from the back link when an error occurs; line 182 keys obligations by index. `purchases/history/+page.svelte:89` omits user ID from `MutationIntent`, lines 167 & 170 key `{#each}` loops by array index, and textareas lack `maxlength`. `purchases/mandates/+page.svelte:129` hardcodes adapter names before falling back to `/restore`, and line 69 omits user ID from `MutationIntent`. `money/collections/+page.svelte:18` uses `workRow`, which drops `attempt_id` from `dashboard_handlers.go:73`.
- **Impact**: Minor state/UX degradation: lost workspace scope on customer error back-navigation, unnecessary DOM re-keying on updates, client-side `MutationIntent` keys inconsistent with `account.userID` scoping used elsewhere, inability to distinguish multiple bank debit attempts on the same sale, and fragile `/restore` fallback for future mandate adapters.
- **Recommendation**: Key `{#each}` loops by stable record IDs (`obligation.credit_request_id`, `item.id`, `decision.id`), preserve `organization` in back links on error, add `maxlength` and explicit `type="button"` on non-submit buttons, include `attempt_id` in `money/collections`, and scope all `MutationIntent` instances with `account.userID`.

### 56. [LOW] Buyer dispute form retains values after submission and draft schedule sum uses number instead of BigInt

- [x] **Status**: partially fixed (`web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte` clears buyer dispute fields after submission)
- **Shard**: `20_web_routes_workspace_2`
- **File**: `web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte` (lines `242-265`)
- **Category**: `Frontend / UX / Financial Correctness`
- **Evidence**: In `purchases/orders/[requestID]/+page.svelte:242-265`, `openDispute` does not clear `disputeAmount`, `disputeReason`, or `disputeExplanation` after a successful submission. In `sales/[id]/+page.svelte:344`, `updateDraft` sums `item.amount_kobo` using JS `number` addition (`items.reduce((sum, item) => sum + item.amount_kobo, 0)`) rather than `BigInt`/`sumKobo`.
- **Impact**: Leaving dispute form fields populated after submission invites accidental duplicate dispute submissions; using `number` addition for kobo totals is inconsistent with exact `BigInt` kobo arithmetic used elsewhere in the workspace.
- **Recommendation**: Reset `disputeAmount`, `disputeReason`, and `disputeExplanation` on successful dispute submission, and use `BigInt` (`exactKobo`/`sumKobo`) when summing custom schedule items in `sales/[id]/+page.svelte`.

### 57. [LOW] Shared claimReviewReason state across all pending payment claims in list

- [x] **Status**: fixed (`web/src/routes/workspace/sales/[id]/+page.svelte` scopes `claimReviewReasons` per `claim.id`)
- **Shard**: `20_web_routes_workspace_2`
- **File**: `web/src/routes/workspace/sales/[id]/+page.svelte` (lines `163, 761-776`)
- **Category**: `Frontend / UX / Financial Operations`
- **Evidence**: Line 163 declares a single `claimReviewReason = $state('')`, and lines 761-776 bind every pending/expired claim's reason `<input>` inside `{#each paymentClaims as claim, i (i)}` to `bind:value={claimReviewReason}`.
- **Impact**: When multiple pending transfer claims exist on a sale, typing a reason for one claim overwrites the input for all claims, increasing the risk of confirming or rejecting a transfer with the wrong explanation.
- **Recommendation**: Store review reasons in a map keyed by `claim.id` (`Record<string, string>`) and bind each input to `claimReviewReasons[claim.id]`.
