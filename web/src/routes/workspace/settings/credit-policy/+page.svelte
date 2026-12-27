<script lang="ts">
	import { errorText } from '$lib/api/reliable';
	import { onMount } from 'svelte';
	import { adminPost } from '$lib/admin-client';
	import { loadOnboardingSettings, settingsProfile } from '$lib/api/onboarding-settings';
	import { formatKobo, parseNaira, nairaInput } from '$lib/money';
	import { kobo } from '$lib/records';
	let organizationName = '',
		orgID = '',
		profile: Record<string, unknown> = {},
		permissions: Record<string, unknown> = {},
		message = '',
		saveError = '',
		loadError = '',
		busy = false,
		loading = true;
	let limitNaira = '',
		days = 30,
		grace = 48;
	async function load() {
		loading = true;
		loadError = '';
		try {
			const result = await loadOnboardingSettings(orgID || new URLSearchParams(location.search).get('organization'));
			orgID = result.orgID;
			organizationName = result.organizationName;
			profile = result.profile;
			permissions = result.permissions;
			limitNaira = nairaInput(kobo(profile.default_credit_limit_kobo));
			if (!Number.isSafeInteger(profile.default_payment_days) || !Number.isSafeInteger(profile.default_grace_hours))
				throw new Error('The saved credit terms could not be verified. Refresh before changing them.');
			days = Number(profile.default_payment_days);
			grace = Number(profile.default_grace_hours);
		} catch (cause) {
			loadError = errorText(cause, 'We could not load these settings.');
		} finally {
			loading = false;
		}
	}
	async function save() {
		if (busy || loading || loadError || !orgID) return;
		busy = true;
		message = '';
		saveError = '';
		try {
			const result = await adminPost(
				`/api/v1/organizations/${encodeURIComponent(orgID)}/onboarding/credit-policy`,
				{
					expected_version: profile.version,
					credit_limit_kobo: parseNaira(limitNaira),
					payment_days: Number(days),
					grace_hours: Number(grace)
				},
				'PUT'
			);
			profile = settingsProfile(result.profile);
			message = 'Saved. We will use these on your next sale.';
		} catch (cause) {
			saveError = errorText(cause, 'We could not confirm this change.');
		} finally {
			busy = false;
		}
	}
	onMount(load);
</script>

<svelte:head><title>Normal sale settings — Kredit</title></svelte:head>
<main class="shell workspace form-page">
	<p class="eyebrow">Settings / Normal sales</p>
	<h1>Default credit terms</h1>
	<p class="lede">
		We put these in automatically each time you add a sale, so you type less. You can still change them for any
		customer.
	</p>
	{#if saveError}<p class="error" role="alert">{saveError}</p>{/if}
	{#if message}<p class="notice" role="status">{message}</p>{/if}{#if loading}<p role="status">
			Loading your settings…
		</p>{:else if loadError}<p class="error" role="alert">{loadError}</p>
		<button onclick={load}>Try again</button>{:else}<p class="business-name">Business: {organizationName}</p>
		<section class="card">
			{#if permissions.credit_policy}<label
					>Most one customer should owe you at once (₦)<input
						disabled={busy}
						inputmode="decimal"
						bind:value={limitNaira}
					/></label
				><label
					>How many days you normally give<input
						disabled={busy}
						type="number"
						min="1"
						max="365"
						bind:value={days}
					/></label
				><label
					>Extra hours you normally give after that<input
						disabled={busy}
						type="number"
						min="0"
						max="720"
						bind:value={grace}
					/></label
				><button disabled={busy || parseNaira(limitNaira) <= 0} onclick={save}
					>{busy ? 'Saving…' : 'Save these choices'}</button
				>{:else}<dl class="terms">
					<div>
						<dt>Most one customer should owe you at once</dt>
						<dd>{formatKobo(parseNaira(limitNaira))}</dd>
					</div>
					<div>
						<dt>Days a customer has to pay</dt>
						<dd>{days} {days === 1 ? 'day' : 'days'}</dd>
					</div>
					<div>
						<dt>Extra hours you normally give after that</dt>
						<dd>{grace} {grace === 1 ? 'hour' : 'hours'}</dd>
					</div>
				</dl>
				<p>Only the owner, or someone the owner allows, can change these.</p>{/if}
		</section>{/if}<a href="/workspace/onboarding">← Back to account setup</a>
</main>

<style>
	.terms {
		display: grid;
		gap: 0.9rem;
		margin: 0 0 1.25rem;
	}
	.terms dt {
		color: var(--color-muted);
		font-size: 0.9rem;
	}
	.terms dd {
		margin: 0.15rem 0 0;
		font-size: 1.1rem;
		font-weight: 650;
	}
	.form-page {
		max-width: 52rem;
	}
	.form-page h1 {
		font-size: clamp(1.9rem, 3.4vw, 2.6rem);
		line-height: 1.1;
	}
	.card {
		display: grid;
		gap: 0.8rem;
		padding: 1.4rem;
		border: 1px solid var(--color-border);
		border-radius: 1rem;
		background: var(--color-surface);
	}
	.card label {
		display: grid;
		gap: 0.3rem;
		font-weight: 700;
	}
	.card input,
	.card button {
		padding: 0.75rem;
		border: 1px solid var(--color-border);
		border-radius: 0.65rem;
		font: inherit;
	}
	.card button {
		background: var(--color-primary);
		color: var(--color-on-primary);
		font-weight: 800;
	}
	.notice {
		padding: 1rem;
		background: var(--color-background);
		border-radius: 0.7rem;
	}
</style>
