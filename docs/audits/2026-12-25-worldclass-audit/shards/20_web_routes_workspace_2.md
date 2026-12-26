# Audit Shard: `20_web_routes_workspace_2`

- **Wave**: 4
- **Base commit**: `dfc97d6`
- **Files in shard**: 19 (5536 lines)
- **Files inspected**: 19
- **Findings**: 5 (critical: 0, high: 0, medium: 2, low: 3)

## Summary

Completed an exhaustive file-by-file audit of all 19 files in shard `20_web_routes_workspace_2` (`web/src/routes/workspace/purchases/*`, `referral`, `sales/*`, `settings/*`, and `today/*`). Overall, the shard demonstrates strong financial-systems discipline: kobo amounts are parsed and compared using `BigInt` (`exactKobo`, `parseNaira`, `formatKobo`), mutations generally use `MutationIntent` with SHA-256 payload fingerprinting and `Idempotency-Key` headers, stale reads are guarded via `LatestRequest`, and `today/+page.server.ts` cleanly handles SSR prefetching with fallback. No critical or high-severity vulnerabilities were found. Five genuine medium/low issues were identified: an `$effect` in `sales/[id]/+page.svelte` that wipes out the `?created=1` confirmation banner on mount, error messages rendered with `role="status"` instead of `role="alert"` in three settings pages, a shared `claimReviewReason` binding across multiple payment claims, static `MutationIntent` scopes instead of `account.userID` in four pages, and minor form-reset / `BigInt` consistency gaps.

## Findings

### 1. [MEDIUM] Post-creation confirmation notice (?created=1) is immediately cleared on mount by $effect

- **File**: `web/src/routes/workspace/sales/[id]/+page.svelte` (lines `148-152, 510-523`)
- **Category**: `Frontend / UX / Svelte 5 Reactivity`
- **Evidence**: Lines 148-152 initialize `notice = $state(page.url.searchParams.get('created') === '1' ? 'Sale saved. Check its status below before sharing the link or releasing goods.' : '')`, but the `$effect` at lines 510-523 runs on mount and unconditionally resets `notice = ''` inside `untrack(...)` before calling `void load(requestID, selectedOrg)`.
- **Impact**: When a seller creates a sale and is redirected with `?created=1`, the confirmation banner is immediately wiped out on mount before the user can see it, leaving no post-creation guidance.
- **Recommendation**: Track the previous `requestID` (or check `page.url.searchParams.get('created') === '1'` on initial mount) so `notice` is only cleared when navigating to a different sale, not on initial mount.

### 2. [MEDIUM] Settings save errors are rendered as status notices (role="status") instead of error alerts (role="alert")

- **File**: `web/src/routes/workspace/settings/billing/+page.svelte` (lines `48-51, 60`)
- **Category**: `Frontend / Accessibility / UX`
- **Evidence**: In `billing/+page.svelte` (lines 48-51, 60), `credit-policy/+page.svelte` (lines 54-56, 67), and `settlement/+page.svelte` (lines 67-71, 86), `save()` catches errors and assigns them to `message`, which is rendered as `<p class="notice" role="status">{message}</p>`.
- **Impact**: Failed save operations (such as optimistic-lock conflicts or invalid bank/billing inputs) are styled as positive/neutral status notices with `role="status"` instead of assertive `role="alert"` error banners, risking missed screen-reader announcements and user confusion over whether changes were saved.
- **Recommendation**: Separate `saveError` (rendered with `role="alert"` and `.error` styling) from `message` (rendered with `role="status"` and `.notice` styling) across `billing/+page.svelte`, `credit-policy/+page.svelte`, and `settlement/+page.svelte`.

### 3. [LOW] Buyer dispute form retains values after submission and draft schedule sum uses number instead of BigInt

- **File**: `web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte` (lines `242-265`)
- **Category**: `Frontend / UX / Financial Correctness`
- **Evidence**: In `purchases/orders/[requestID]/+page.svelte:242-265`, `openDispute` does not clear `disputeAmount`, `disputeReason`, or `disputeExplanation` after a successful submission. In `sales/[id]/+page.svelte:344`, `updateDraft` sums `item.amount_kobo` using JS `number` addition (`items.reduce((sum, item) => sum + item.amount_kobo, 0)`) rather than `BigInt`/`sumKobo`.
- **Impact**: Leaving dispute form fields populated after submission invites accidental duplicate dispute submissions; using `number` addition for kobo totals is inconsistent with exact `BigInt` kobo arithmetic used elsewhere in the workspace.
- **Recommendation**: Reset `disputeAmount`, `disputeReason`, and `disputeExplanation` on successful dispute submission, and use `BigInt` (`exactKobo`/`sumKobo`) when summing custom schedule items in `sales/[id]/+page.svelte`.

### 4. [LOW] Shared claimReviewReason state across all pending payment claims in list

- **File**: `web/src/routes/workspace/sales/[id]/+page.svelte` (lines `163, 761-776`)
- **Category**: `Frontend / UX / Financial Operations`
- **Evidence**: Line 163 declares a single `claimReviewReason = $state('')`, and lines 761-776 bind every pending/expired claim's reason `<input>` inside `{#each paymentClaims as claim, i (i)}` to `bind:value={claimReviewReason}`.
- **Impact**: When multiple pending transfer claims exist on a sale, typing a reason for one claim overwrites the input for all claims, increasing the risk of confirming or rejecting a transfer with the wrong explanation.
- **Recommendation**: Store review reasons in a map keyed by `claim.id` (`Record<string, string>`) and bind each input to `claimReviewReasons[claim.id]`.

### 5. [LOW] MutationIntent initialized with static scope strings instead of account.userID

- **File**: `web/src/routes/workspace/sales/[id]/deliveries/+page.svelte` (lines `147, 178, 202`)
- **Category**: `Security & Auth / Reliability`
- **Evidence**: Static scope strings are passed to `MutationIntent` in `purchases/trade-lines/+page.svelte:72` (`'buyer-limit-action'`), `sales/[id]/deliveries/+page.svelte:147,178,202` (`'shipment:...'`, `'credit-note:...'`, `'credit-note-approve:...'`), `sales/limits/[id]/+page.svelte:103` (`'customer-limit-command'`), and `settings/settlement/+page.svelte:28` (`'settlement-account'`), rather than `account.userID`.
- **Impact**: If a user signs out and another user signs in on the same browser tab while an unresolved `kredit.intent.v1` entry remains in `sessionStorage`, the second user's mutation on the same URL will be blocked or surface the prior user's recovery reference.
- **Recommendation**: Scope all `MutationIntent` instances with `account.userID` from `ACCOUNT_CONTEXT` (and/or clear `kredit.intent.v1:` keys from `sessionStorage` on logout).

## World-Class Recommendations

- Standardize a shared `useMutationForm` / `NoticeBanner` pattern across all workspace routes so `MutationIntent` is always scoped by `account.userID` and errors are strictly separated from `role="status"` success notices into `role="alert"` banners.
- Clear all `kredit.intent.v1:*` keys from `sessionStorage` on sign-out/session change in the auth layer so multi-user shared browsers never collide on unresolved mutation intents.
- Add automated Svelte component/Playwright tests for `?created=1` banner visibility on `sales/[id]`, multi-claim review inputs, and settings error alert accessibility (`role="alert"`).

## Files Assigned

- `web/src/routes/workspace/purchases/obligations/+page.svelte`
- `web/src/routes/workspace/purchases/obligations/[id]/+page.svelte`
- `web/src/routes/workspace/purchases/orders/+page.svelte`
- `web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte`
- `web/src/routes/workspace/purchases/payments/+page.svelte`
- `web/src/routes/workspace/purchases/trade-lines/+page.svelte`
- `web/src/routes/workspace/referral/+page.svelte`
- `web/src/routes/workspace/sales/[id]/+page.svelte`
- `web/src/routes/workspace/sales/[id]/deliveries/+page.svelte`
- `web/src/routes/workspace/sales/consumers/+page.svelte`
- `web/src/routes/workspace/sales/consumers/[saleID]/+page.svelte`
- `web/src/routes/workspace/sales/limits/+page.svelte`
- `web/src/routes/workspace/sales/limits/[id]/+page.svelte`
- `web/src/routes/workspace/settings/+page.svelte`
- `web/src/routes/workspace/settings/billing/+page.svelte`
- `web/src/routes/workspace/settings/credit-policy/+page.svelte`
- `web/src/routes/workspace/settings/settlement/+page.svelte`
- `web/src/routes/workspace/today/+page.server.ts`
- `web/src/routes/workspace/today/+page.svelte`
