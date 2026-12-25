<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import VerifyIdentity from '$lib/components/VerifyIdentity.svelte';
	import { checkedJSON, errorText, publicError, record, rows, text } from '$lib/api/reliable';
	import { MutationIntent } from '$lib/api/mutation';
	import { organization, type Organization } from '$lib/records';
	import { requestedWorkspace } from '$lib/workspace-context';
	import { workspaceHref } from '$lib/workspace-navigation';

	let organizations = $state<Organization[]>([]),
		organizationID = $state(''),
		code = $state(''),
		agent = $state(''),
		consent = $state(false),
		loading = $state(true),
		busy = $state(false),
		saved = $state(false),
		error = $state('');
	async function load() {
		loading = true;
		error = '';
		try {
			code = (page.url.searchParams.get('code') ?? '').trim().toUpperCase();
			organizations = await checkedJSON('/api/v1/organizations', rows('organizations', organization));
			organizationID = requestedWorkspace(organizations);
			if (code)
				agent = await checkedJSON(`/api/v1/dsa/code/${encodeURIComponent(code)}`, (value) => text(record(value).name));
		} catch (cause) {
			error = publicError(cause, 'this referral');
		} finally {
			loading = false;
		}
	}
	async function confirm(event: SubmitEvent) {
		event.preventDefault();
		if (busy || !consent) return;
		busy = true;
		error = '';
		try {
			await new MutationIntent(
				`referral:${code}`,
				`/api/v1/organizations/${encodeURIComponent(organizationID)}/dsa`
			).run({ code, consent }, (value) => {
				if (record(value).saved !== true) throw new Error('Referral not confirmed');
				return true;
			});
			saved = true;
		} catch (cause) {
			error = errorText(cause, 'We could not confirm this referral.');
		} finally {
			busy = false;
		}
	}
	onMount(() => void load());
</script>

<svelte:head><title>Who introduced you — Kredit</title></svelte:head>
<main class="shell workspace">
	<p class="eyebrow">Referral</p>
	<h1>Confirm who introduced you</h1>
	{#if error}<p class="error" role="alert">{error}</p>{/if}
	{#if loading}<p role="status">Checking the referral…</p>
	{:else if saved}<p class="notice" role="status">Saved. {agent} is recorded as the person who introduced you.</p>
		<a href={workspaceHref('/workspace/onboarding', page.url)}>Continue your setup →</a>
	{:else if !code}<p>Open the link the agent sent you, or ask them for it again.</p>
	{:else if !agent}<button onclick={load}>Try again</button>
	{:else if !organizations.length}
		<p>{agent} invited you. Add your business first, then open the agent’s link again to confirm.</p>
		<a href="/workspace/today">Add your business →</a>
	{:else}
		<p>
			{agent} may earn a reward when your business starts using Kredit. This costs you nothing, and it can only be recorded
			once, within 30 days of adding your business and before your first accepted sale.
		</p>
		<VerifyIdentity />
		<form class="card action" onsubmit={confirm}>
			{#if organizations.length > 1}<label
					>Business<select disabled={busy} bind:value={organizationID}
						>{#each organizations as item (item.id)}<option value={item.id}
								>{item.trading_name || item.legal_name}</option
							>{/each}</select
					></label
				>{/if}
			<label class="check"
				><input type="checkbox" disabled={busy} bind:checked={consent} /> Yes, {agent} introduced my business to Kredit</label
			>
			<button class="primary" disabled={busy || !consent}>Confirm</button>
		</form>
	{/if}
</main>
