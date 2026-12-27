<script lang="ts">
	import { onMount } from 'svelte';
	import { checkedJSON, optionalText, record, rows, text, publicError } from '$lib/api/reliable';
	import { MutationIntent } from '$lib/api/mutation';
	import { localTime } from '$lib/admin-client';
	type Registration = { id: string; business_id: string; created_at: string; reference: string };
	let items = $state<Registration[]>([]);
	let next = $state('');
	let loading = $state(true);
	let busy = $state(false);
	let error = $state('');
	let message = $state('');
	let selected = $state<Registration | null>(null);
	let action = $state('link');
	let reference = $state('');
	let reason = $state('');
	let intent: MutationIntent | null = null;
	const registrations = rows('registrations', (value) => {
		const row = record(value);
		return {
			id: text(row.id),
			business_id: text(row.business_id),
			created_at: text(row.created_at),
			reference: text(row.reference)
		};
	});
	async function load(after = '') {
		loading = true;
		error = '';
		try {
			const page = await checkedJSON(
				'/api/v1/ops/mandate-authorizations' + (after ? `?after=${encodeURIComponent(after)}` : ''),
				(body) => ({ items: registrations(body), next: optionalText(record(body).next) })
			);
			items = after ? [...items, ...page.items] : page.items;
			next = page.next;
		} catch (cause) {
			error = publicError(cause, 'Registrations could not be loaded.');
		} finally {
			loading = false;
		}
	}
	function choose(item: Registration) {
		selected = item;
		reference = '';
		reason = '';
		action = 'link';
		message = '';
		intent = new MutationIntent(
			'customer-authorization',
			`/api/v1/ops/mandate-authorizations/${encodeURIComponent(item.id)}`
		);
	}
	async function resolve() {
		if (!selected || !intent || busy) return;
		busy = true;
		error = '';
		try {
			await intent.run({ action, provider_reference: reference.trim(), reason: reason.trim() }, (body) => {
				if (record(body).resolved !== true) throw new Error('Resolution was not confirmed');
				return true;
			});
			selected = null;
			message = 'Resolution saved.';
			await load();
		} catch (cause) {
			error = publicError(cause, 'Resolution is unconfirmed. Check the current record before retrying.');
		} finally {
			busy = false;
		}
	}
	onMount(() => void load());
</script>

<svelte:head><title>Mandate authorization recovery — Kredit</title></svelte:head>
<main class="shell workspace">
	<p class="eyebrow">Bank connection / Recovery</p>
	<h1>Resolve an interrupted authorization</h1>
	<p>
		A saved attempt prevents duplicate provider authorizations. Find the saved reference in the provider dashboard. For
		a pending mandate, recover its original authorization link there and let the customer complete it. Never create a
		replacement until the provider confirms that none exists. Fresh identity confirmation is required.
	</p>
	<a href="/admin/setup">Back to provider setup</a>
	{#if message}<p role="status">{message}</p>{/if}{#if error}<p role="alert">{error}</p>
		<button disabled={busy} onclick={() => load()}>Check current records</button>{/if}
	{#if loading}<p role="status">Loading authorizations…</p>{:else if !items.length && !error}<p>
			No authorizations need recovery.
		</p>{:else}<ul>
			{#each items as item (item.id)}<li>
					<p>Business reference: {item.business_id}</p>
					<p>Original provider reference: {item.reference}</p>
					<p>Started {localTime(item.created_at)}</p>
					<button disabled={busy} onclick={() => choose(item)}>Review attempt</button>
				</li>{/each}
		</ul>
		{#if next}<button disabled={busy} onclick={() => load(next)}>Show more attempts</button>{/if}{/if}
	{#if selected}<form
			onsubmit={(event) => {
				event.preventDefault();
				void resolve();
			}}
		>
			<fieldset disabled={busy}>
				<legend>Resolve selected attempt</legend><label
					>Provider result<select bind:value={action}
						><option value="link">Provider has the mandate: verify and attach its reference</option><option
							value="not_created">Provider confirms no mandate was created: allow a new attempt</option
						></select
					></label
				>
				{#if action === 'link'}<label
						>Provider mandate ID<input bind:value={reference} required maxlength="128" /></label
					>
					<p>
						Kredit checks the provider record against the saved request. For Paystack, confirm the original
						authorization in its dashboard: its API verifies the buyer but does not echo Kredit’s request reference or
						spending limit. The saved Kredit limit still applies.
					</p>{:else}<p>
						Only choose this after checking that the provider did not create a mandate. It allows the customer to submit
						a new authorization.
					</p>{/if}
				<label
					>Evidence checked and reason<textarea bind:value={reason} required minlength="20" maxlength="2000"
					></textarea></label
				>
				<p>Do not enter identity numbers, passwords or API keys in this note.</p>
				<button type="submit">{busy ? 'Saving…' : 'Save resolution'}</button><button
					type="button"
					onclick={() => (selected = null)}>Cancel</button
				>
			</fieldset>
		</form>{/if}
</main>

<style>
	main {
		max-width: 850px;
		padding-block: 2rem;
	}
	ul {
		list-style: none;
		padding: 0;
	}
	li,
	form {
		padding: 1.25rem;
		border: 1px solid var(--border, var(--color-border));
		border-radius: 1rem;
		margin-top: 1rem;
	}
	fieldset {
		border: 0;
		padding: 0;
		display: grid;
		gap: 1rem;
		min-width: 0;
	}
	label {
		display: grid;
		gap: 0.5rem;
	}
	input,
	select,
	textarea {
		width: 100%;
		box-sizing: border-box;
		padding: 0.75rem;
		font: inherit;
	}
	li p {
		overflow-wrap: anywhere;
	}
	button {
		padding: 0.75rem 1rem;
		cursor: pointer;
	}
	textarea {
		min-height: 7rem;
	}
</style>
