<script lang="ts">
	import { readableDate } from '$lib/datetime';
	import {
		checkedJSON,
		errorText,
		LatestRequest,
		normalizeNigerianPhone,
		record,
		rows,
		text,
		publicError
	} from '$lib/api/reliable';
	import { MutationIntent } from '$lib/api/mutation';
	import { formatKobo, parseNaira } from '$lib/money';
	let { org, admin = false, onselect }: { org: string; admin?: boolean; onselect?: (id: string) => void } = $props();
	type Authorization = {
		id: string;
		provider: string;
		state: string;
		authorization_url: string;
		ceiling_kobo: number;
		ends_at: string;
		approved: boolean;
		mandate_reference: string;
	};
	let items = $state<Authorization[]>([]),
		error = $state(''),
		message = $state(''),
		busy = $state(false),
		available = $state(false),
		email = $state(''),
		phone = $state(''),
		address = $state(''),
		bvn = $state(''),
		ceiling = $state(''),
		consent = $state(false),
		evidence = $state(''),
		reference = $state(''),
		reviewed = $state(false),
		selected = $state<Authorization | null>(null),
		action = $state('');
	const endpoint = $derived(
		admin
			? `/api/v1/ops/fee-authorizations/${encodeURIComponent(org)}`
			: `/api/v1/organizations/${encodeURIComponent(org)}/fee-authorizations`
	);
	let mutation: MutationIntent | null = null;
	const reads = new LatestRequest();
	let scopeVersion = 0;
	async function load() {
		const request = reads.begin();
		error = '';
		try {
			const data = await checkedJSON(endpoint, record, { signal: request.signal });
			if (!request.current()) return;
			available = data.available === true;
			items = rows('authorizations', (value) => {
				const r = record(value);
				if (!Number.isSafeInteger(r.ceiling_kobo) || Number(r.ceiling_kobo) <= 0) throw new Error('Invalid ceiling');
				return {
					id: text(r.id),
					provider: text(r.provider),
					state: text(r.state),
					authorization_url: typeof r.authorization_url === 'string' ? r.authorization_url : '',
					ceiling_kobo: Number(r.ceiling_kobo),
					ends_at: text(r.ends_at),
					approved: r.approved === true,
					mandate_reference: typeof r.mandate_reference === 'string' ? r.mandate_reference : ''
				};
			})(data);
		} catch (cause) {
			if (request.current()) error = publicError(cause, 'Fee permissions could not be loaded.');
		}
	}
	$effect(() => {
		scopeVersion += 1;
		items = [];
		available = false;
		busy = false;
		error = '';
		message = '';
		email = phone = address = bvn = ceiling = evidence = reference = action = '';
		consent = reviewed = false;
		mutation = null;
		selected = null;
		if (org) {
			void load();
		}
		return () => {
			scopeVersion += 1;
			reads.cancel();
		};
	});
	// A stuck request of one kind must never block another, above all a pause.
	const intentFor = (kind: string, id = '') => new MutationIntent(`fee-authorization:${kind}:${id}`, endpoint);
	function choose(item: Authorization, kind: string) {
		selected = item;
		action = kind;
		reference = '';
		evidence = '';
		reviewed = false;
		mutation = intentFor(kind, item.id);
	}
	async function send(payload: Record<string, unknown>) {
		if (busy) return;
		const version = scopeVersion;
		busy = true;
		error = '';
		try {
			mutation ??= intentFor('start');
			await mutation.run(payload, (value) => {
				if (record(value).saved !== true) throw new Error('Setup not confirmed');
				return true;
			});
			if (version !== scopeVersion) return;
			mutation = null;
			selected = null;
			message = 'Saved. Refresh the page after completing the bank permission.';
			await load();
		} catch (cause) {
			if (version === scopeVersion)
				error = publicError(cause, 'This request is unconfirmed. Refresh and review the saved setup before retrying.');
		} finally {
			if (version === scopeVersion) {
				bvn = '';
				busy = false;
			}
		}
	}
	function start() {
		const amount = parseNaira(ceiling);
		if (amount < 0) {
			error = 'Enter the maximum amount in naira.';
			return;
		}
		try {
			// Checked here only. The bank receives the number as it was typed.
			normalizeNigerianPhone(phone);
		} catch (cause) {
			error = errorText(cause, 'Check the contact phone number.');
			return;
		}
		if (amount < 20000 || amount > 2500000000) {
			error = 'The maximum amount must be between ₦200 and ₦25 million.';
			return;
		}
		void send({
			action: 'start',
			email: email.trim(),
			phone: phone.trim(),
			address,
			bvn,
			ceiling_kobo: amount,
			consent_version: consent ? 'seller-fees-v1' : ''
		});
	}
	function safeURL(value: string) {
		try {
			const u = new URL(value);
			return u.protocol === 'https:' && !u.username && !u.password ? u.href : '';
		} catch {
			return '';
		}
	}
</script>

<section>
	<h2>Separate bank permission for Kredit fees</h2>
	<p>
		This permission pays the seller’s platform fees. You choose the most we can take during the one-year permission.
		Bills are issued before collection and are due seven days later.
	</p>
	{#if error}<p role="alert">{error}</p>{/if}{#if message}<p role="status">{message}</p>{/if}<button
		disabled={busy}
		onclick={load}>Refresh permissions</button
	>
	{#each items as item (item.id)}<article>
			<strong>{item.state.replaceAll('_', ' ')}</strong>
			<p>
				{formatKobo(item.ceiling_kobo)} maximum in total · ends {readableDate(item.ends_at)}
			</p>
			{#if admin}<p>Setup reference: {item.id}</p>{/if}{#if admin}<button
					disabled={busy || !['customer_pending', 'mandate_pending', 'ready'].includes(item.state)}
					onclick={() => choose(item, item.state === 'customer_pending' ? 'customer' : 'approve')}
					>Review saved setup</button
				>{#if ['customer_pending', 'customer_ready', 'mandate_pending'].includes(item.state)}<button
						disabled={busy}
						onclick={() => choose(item, 'cancel')}>Cancel unfinished setup</button
					>{/if}{:else}{#if item.state === 'customer_ready'}<button
						disabled={busy}
						onclick={() => {
							mutation = intentFor('authorize', item.id);
							void send({ action: 'authorize', id: item.id });
						}}>Open bank permission setup</button
					>{/if}{#if item.state === 'mandate_pending' && safeURL(item.authorization_url)}<a
						href={safeURL(item.authorization_url)}
						target="_blank"
						rel="noopener noreferrer">Give permission with the bank</a
					>{/if}{#if ['mandate_pending', 'ready'].includes(item.state) && onselect}<button
						disabled={busy}
						onclick={() => onselect?.(item.id)}>Use this permission for billing</button
					>{/if}{#if item.state === 'paused' && item.mandate_reference}<button
						disabled={busy}
						onclick={() => choose(item, 'resume')}>Request resumption</button
					>{/if}{#if ['ready', 'customer_ready'].includes(item.state)}<button
						disabled={busy}
						onclick={() => choose(item, 'pause')}>Pause future fee debits</button
					>{/if}{/if}
		</article>{/each}
	{#if !admin && available && !items.some((i) => !['paused', 'cancelled'].includes(i.state))}<form
			onsubmit={(e) => {
				e.preventDefault();
				start();
			}}
		>
			<fieldset disabled={busy}>
				<legend>Create a fee bank permission</legend><label
					>Business email<input type="email" bind:value={email} required maxlength="254" /></label
				><label>Contact phone<input type="tel" bind:value={phone} required maxlength="20" /></label><label
					>Business address<input bind:value={address} required maxlength="100" /></label
				><label
					>Shareholder BVN<input
						type="password"
						inputmode="numeric"
						bind:value={bvn}
						pattern={'[0-9]{11}'}
						required
						autocomplete="off"
					/></label
				><label
					>Maximum total fee payments for one year (₦)<input bind:value={ceiling} inputmode="decimal" required /></label
				><label
					><input type="checkbox" bind:checked={consent} required />I have the shareholder’s consent for identity
					verification. I authorize collection of my business’s billed Kredit fees after their due dates, up to the
					total limit I entered. I will confirm the separate permission with my bank.</label
				><button disabled={!consent}>Start fee bank setup</button>
			</fieldset>
		</form>{/if}
	{#if selected}<form
			onsubmit={(e) => {
				e.preventDefault();
				void send({ action, id: selected?.id, reference, evidence });
			}}
		>
			<fieldset disabled={busy}>
				<legend>Review before saving</legend>{#if admin}<p>
						{action === 'cancel'
							? 'Close this unfinished setup so the business can start again. If the provider shows a mandate for it, enter its reference: an active mandate must be approved or cancelled with the bank instead.'
							: action === 'customer'
								? 'Link the provider customer that matches the saved shareholder identity.'
								: 'Confirm the separate bank fee mandate. The server checks its customer, reference, ceiling, dates and readiness.'}
					</p>
					<label
						>Provider customer or mandate reference<input
							bind:value={reference}
							oninput={() => (reviewed = false)}
						/></label
					><label
						>Evidence and verified receiving-bank instructions<textarea
							bind:value={evidence}
							oninput={() => (reviewed = false)}
							minlength="20"
							maxlength="2000"
							required
						></textarea></label
					>{:else}<p>
						{#if action === 'resume'}Request renewed fee debit approval using the original bank permission. Select it
							for billing and wait for super-admin review.{:else}Pause future fee debits. A request already sent will
							still be reconciled. Existing fees remain payable; this does not cancel the permission held by your bank.{/if}
					</p>{/if}<label><input type="checkbox" bind:checked={reviewed} required />I reviewed this change.</label
				><button disabled={!reviewed}>Save</button><button type="button" onclick={() => (selected = null)}
					>Cancel</button
				>
			</fieldset>
		</form>{/if}
</section>

<style>
	section,
	article {
		border: 1px solid var(--color-border);
		padding: 1rem;
		border-radius: 0.8rem;
		margin-block: 1rem;
	}
	fieldset {
		display: grid;
		gap: 0.8rem;
		border: 0;
	}
	label {
		display: grid;
		gap: 0.4rem;
	}
	input,
	button,
	textarea {
		padding: 0.7rem;
		font: inherit;
	}
	a,
	button {
		margin: 0.4rem;
	}
</style>
