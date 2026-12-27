<script lang="ts">
	import { buyerEndpoint } from '$lib/buyer-navigation';
	import VerifyIdentity from '$lib/components/VerifyIdentity.svelte';
	import { getContext, onMount } from 'svelte';
	import { page } from '$app/state';
	import { ACCOUNT_CONTEXT, type AccountContext } from '$lib/account-context';
	import { productLabel } from '$lib/product-language';
	import { workspaceHref } from '$lib/workspace-navigation';
	import { checkedJSON, LatestRequest, publicError, record, rows, text, errorText } from '$lib/api/reliable';
	import { MutationIntent } from '$lib/api/mutation';
	import { kobo, saleView } from '$lib/records';
	import { localTime } from '$lib/admin-client';
	import { exactKobo, formatKobo } from '$lib/money';
	type ProposedDay = { item_id: string; due_at: string; old_due_at: string; unpaid_kobo: bigint };
	type DateChange = {
		id: string;
		obligation_id: string;
		state: string;
		reason: string;
		expires_at: string;
		dates: ProposedDay[];
	};
	type Sale = { supplier: string; goods: string };
	const account = getContext<AccountContext>(ACCOUNT_CONTEXT);
	/** Each sale by its obligation, or null when it could not be read. */
	let sales: Record<string, Sale | null> = $state({});
	const expired = (change: DateChange) => Date.parse(change.expires_at) <= Date.now();
	let changes: DateChange[] = $state([]),
		busy = $state(false),
		loading = $state(true),
		error = $state(''),
		message = $state(''),
		consents: Record<string, boolean> = $state({}),
		offset = $state(0),
		more = $state(false);
	const reads = new LatestRequest(),
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- idempotency keys are never rendered
		intents = new Map<string, MutationIntent>();
	function changeRecord(value: unknown): DateChange {
		const change = record(value);
		for (const key of ['id', 'obligation_id', 'state', 'reason', 'expires_at'])
			if (!text(change[key])) throw new Error('Incomplete date change');
		if (
			!Number.isFinite(Date.parse(String(change.expires_at))) ||
			!Array.isArray(change.items) ||
			!Array.isArray(change.dates)
		)
			throw new Error('Incomplete date evidence');
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local to this function, never rendered
		const items = new Map<string, Record<string, unknown>>();
		for (const value of change.items) {
			const item = record(value),
				id = text(item.id);
			if (!id || items.has(id) || !Number.isFinite(Date.parse(text(item.due_at))))
				throw new Error('Invalid original payment day');
			kobo(item.principal_due_kobo);
			kobo(item.allocated_kobo);
			items.set(id, item);
		}
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local to this function, never rendered
		const seen = new Set<string>();
		const dates = change.dates.map((value): ProposedDay => {
			const date = record(value),
				id = text(date.item_id),
				item = items.get(id);
			if (!item || seen.has(id) || !Number.isFinite(Date.parse(text(date.due_at))))
				throw new Error('Invalid proposed payment day');
			seen.add(id);
			const unpaid = exactKobo(kobo(item.principal_due_kobo))! - exactKobo(kobo(item.allocated_kobo))!;
			if (unpaid < 0n) throw new Error('Invalid unpaid balance');
			return { item_id: id, due_at: text(date.due_at), old_due_at: text(item.due_at), unpaid_kobo: unpaid };
		});
		if (!dates.length) throw new Error('Missing proposed dates');
		return {
			id: text(change.id),
			obligation_id: text(change.obligation_id),
			state: text(change.state),
			reason: text(change.reason),
			expires_at: text(change.expires_at),
			dates
		};
	}
	async function load() {
		const read = reads.begin();
		loading = true;
		error = '';
		message = '';
		changes = [];
		consents = {};
		try {
			const result = await checkedJSON(
				buyerEndpoint(`/api/v1/buyer/amendments?offset=${offset}`),
				rows('changes', changeRecord),
				{ signal: read.signal }
			);
			if (read.current()) {
				changes = result.slice(0, 100);
				more = result.length > 100;
				void loadSales(read.signal, changes);
			}
		} catch (cause) {
			if (read.current()) error = publicError(cause, 'your proposed payment dates');
		} finally {
			if (read.current()) loading = false;
		}
	}
	// Nobody should agree to new dates without seeing whose sale and which goods
	// they are for. The list carries only the obligation, so read each sale.
	async function loadSales(signal: AbortSignal, list: DateChange[]) {
		sales = {};
		const waiting = [...new Set(list.filter((c) => c.state === 'awaiting_buyer').map((c) => c.obligation_id))];
		for (let at = 0; at < waiting.length && !signal.aborted; at += 5)
			await Promise.all(
				waiting.slice(at, at + 5).map(async (id) => {
					let sale: Sale | null = null;
					try {
						const { request } = await checkedJSON(
							`/api/v1/buyer/obligations/${encodeURIComponent(id)}`,
							(value) => saleView(record(value).view),
							{ signal }
						);
						const supplier = request.supplier_trading_name || request.supplier_legal_name;
						if (supplier && request.goods_description) sale = { supplier, goods: request.goods_description };
					} catch {
						/* Shown as unavailable; accepting stays off until it can be read. */
					}
					if (!signal.aborted) sales[id] = sale;
				})
			);
	}
	async function decide(change: DateChange, action: 'accept' | 'reject') {
		if (busy || loading || change.state !== 'awaiting_buyer') return;
		if (action === 'accept' && (!consents[change.id] || !sales[change.obligation_id])) return;
		if (expired(change)) {
			error = 'This request has expired. Your old payment days still stand.';
			return;
		}
		busy = true;
		error = '';
		message = '';
		const path = `/api/v1/buyer/amendments/${encodeURIComponent(change.id)}/decision`;
		try {
			if (!intents.has(path))
				intents.set(path, new MutationIntent(`buyer-payment-date-decision:${account.userID}`, path));
			await intents.get(path)!.run(
				{
					action,
					reason:
						action === 'accept' ? 'I accept the exact dates shown on this page.' : 'I do not accept the new dates.'
				},
				(value) => {
					if (record(value).recorded !== true) throw new Error('Decision not confirmed');
					return true;
				}
			);
			await load();
			message =
				action === 'accept'
					? 'Your acceptance was confirmed. The new payment days now apply.'
					: 'Your rejection was confirmed. The old payment days still stand.';
		} catch (cause) {
			error = errorText(cause, 'We could not confirm your decision.');
		} finally {
			busy = false;
		}
	}
	onMount(() => {
		void load();
		return () => reads.cancel();
	});
</script>

<svelte:head><title>Payment date changes — Kredit</title></svelte:head>
<main class="shell workspace">
	<h1>Payment date changes</h1>
	<VerifyIdentity />
	<p>
		Read every new date before you decide. Until you accept, your old payment days still stand. The money you owe and
		the agreed fee do not change.
	</p>
	{#if error}<p role="alert">{error}</p>{/if}{#if message}<p role="status">
			{message}
		</p>{/if}{#each changes as c (c.id)}<article>
			<h2>
				{c.state === 'awaiting_buyer' ? (expired(c) ? 'Expired' : 'Waiting for your answer') : productLabel(c.state)}
			</h2>
			{#if c.state === 'awaiting_buyer'}<p>
					{#if sales[c.obligation_id]}{@const sale = sales[c.obligation_id]}<strong>{sale?.supplier}</strong> · {sale?.goods}{:else if sales[c.obligation_id] === null}We
						could not show which sale this is for, so you cannot accept yet. Reload the page or open the sale.{:else}Opening
						the sale…{/if}
				</p>{/if}
			<p>
				<a href={workspaceHref(`/workspace/purchases/obligations/${encodeURIComponent(c.obligation_id)}`, page.url)}
					>Open this sale</a
				>
			</p>
			<p>{c.reason}</p>
			<p>Reference: {c.obligation_id} · Expires {localTime(c.expires_at)}</p>
			<table>
				<thead><tr><th>Money still unpaid</th><th>Old date</th><th>New date being asked for</th></tr></thead><tbody
					>{#each c.dates as d (d.item_id)}<tr
							><td>{formatKobo(d.unpaid_kobo)}</td><td>{localTime(d.old_due_at)}</td><td>{localTime(d.due_at)}</td></tr
						>{/each}</tbody
				>
			</table>
			{#if c.state === 'awaiting_buyer' && expired(c)}<p>
					This request has expired. Your old payment days still stand.
				</p>
			{:else if c.state === 'awaiting_buyer'}<label
					><input type="checkbox" bind:checked={consents[c.id]} disabled={busy || loading || !sales[c.obligation_id]} /> I
					have read these exact dates and I agree to them.</label
				><button
					disabled={busy || loading || !consents[c.id] || !sales[c.obligation_id]}
					onclick={() => decide(c, 'accept')}>Yes, I accept these dates</button
				><button disabled={busy || loading} onclick={() => decide(c, 'reject')}>No, keep my old dates</button>{/if}
		</article>{:else}<p>
			{loading
				? 'Loading date changes…'
				: error
					? 'Date changes could not be loaded.'
					: 'No repayment date changes to review.'}
		</p>{/each}{#if offset || more}<button
			disabled={busy || loading || !offset}
			onclick={() => {
				offset = Math.max(0, offset - 100);
				load();
			}}>Previous</button
		><button
			disabled={busy || loading || !more}
			onclick={() => {
				offset += 100;
				load();
			}}>Next</button
		>{/if}{#if error}<button disabled={busy || loading} onclick={load}>Reload date changes</button>{/if}
</main>

<style>
	article {
		padding: 1.2rem;
		border: 1px solid var(--color-border);
		margin: 1rem 0;
		overflow: auto;
	}
	td,
	th {
		padding: 0.6rem;
		text-align: left;
		border-bottom: 1px solid var(--color-border);
	}
	label {
		display: block;
		padding: 1rem 0;
	}
	button {
		padding: 0.7rem;
		margin: 0.5rem 0.5rem 0.5rem 0;
	}
	p {
		overflow-wrap: anywhere;
	}
</style>
