<script lang="ts">
	import { getContext, untrack } from 'svelte';
	import { ACCOUNT_CONTEXT, type AccountContext } from '$lib/account-context';
	import { MutationError, MutationIntent } from '$lib/api/mutation';
	import { errorText, record } from '$lib/api/reliable';
	import VerifyIdentity from './VerifyIdentity.svelte';
	let { businessID, businessName }: { businessID: string; businessName: string } = $props();
	let email = $state(''),
		phone = $state(''),
		address = $state(''),
		bvn = $state(''),
		consent = $state(false),
		busy = $state(false),
		message = $state('');
	const account = getContext<AccountContext>(ACCOUNT_CONTEXT);
	const intent = $derived(
		new MutationIntent(
			`${account.userID}:repayment-customer:${businessID}`,
			`/api/v1/buyer/businesses/${encodeURIComponent(businessID)}/repayment-customer`
		)
	);
	let unconfirmed = $state(untrack(() => intent.unresolved)),
		recoveryReference = $state(untrack(() => intent.recoveryReference)),
		open = $state(untrack(() => intent.unresolved));
	async function save() {
		if (busy || !consent) return;
		busy = true;
		message = '';
		try {
			const details = { consent_version: 'business-bank-v1' };
			await intent.run(
				{ ...details, email, phone, address, bvn },
				(value) => {
					if (record(value).registered !== true) throw new Error('Registration needs review.');
				},
				'POST',
				// A BVN or phone number could be guessed from a stored digest. The
				// server keeps one open attempt per business, whatever key it gets.
				{ storedDetails: details, guardedByRecord: true, settledCodes: ['business_name_required'] }
			);
			message = 'Business bank details registered. Open your sale to give bank debit permission.';
		} catch (cause) {
			message =
				cause instanceof MutationError && cause.code === 'business_name_required'
					? 'Confirm the full bank-registered business name in your business profile before continuing.'
					: errorText(cause, 'The bank setup is unconfirmed. Contact support before trying again.');
		} finally {
			unconfirmed = intent.unresolved;
			recoveryReference = intent.recoveryReference;
			// Keep the BVN on the form only while the same request may need a retry.
			if (!unconfirmed) bvn = '';
			busy = false;
		}
	}
</script>

<details bind:open>
	<summary>Set up business bank repayment</summary>
	<p>
		Register {businessName} before giving bank debit permission. Use the business name held by your bank. Mono requires the
		BVN of a company shareholder.
	</p>
	<VerifyIdentity />
	<form
		onsubmit={(e) => {
			e.preventDefault();
			void save();
		}}
	>
		<fieldset disabled={busy}>
			<label>Business email<input type="email" bind:value={email} required autocomplete="email" /></label><label
				>Contact phone<input type="tel" bind:value={phone} required autocomplete="tel" /></label
			><label
				>Business address<input bind:value={address} required maxlength="100" autocomplete="street-address" /></label
			><label
				>Shareholder BVN<input
					type="password"
					inputmode="numeric"
					bind:value={bvn}
					pattern={'[0-9]{11}'}
					minlength="11"
					maxlength="11"
					autocomplete="off"
					required
				/></label
			><label
				><input type="checkbox" bind:checked={consent} required />I have the shareholder’s permission to send these
				details to Mono to verify and register this business for bank repayment. This step does not authorize a debit.</label
			><button disabled={!consent}
				>{busy ? 'Saving…' : unconfirmed ? 'Retry the same request' : 'Register bank details'}</button
			>
		</fieldset>
	</form>
	{#if unconfirmed}<p role="status">
			The bank setup is unconfirmed. Retry it with the same details; changed details are sent as a new request.
			<a href="/contact">Contact support</a> with this reference:
			<code>{recoveryReference || 'Reference unavailable'}</code>.
		</p>{/if}
	{#if message}<p role="status">{message}</p>{/if}
</details>

<style>
	details {
		margin-block: 1rem;
		padding: 1rem;
		border: 1px solid var(--color-border);
		border-radius: 0.8rem;
	}
	fieldset {
		border: 0;
		display: grid;
		gap: 1rem;
	}
	label {
		display: grid;
		gap: 0.4rem;
	}
	code {
		overflow-wrap: anywhere;
	}
	input,
	button {
		padding: 0.7rem;
		font: inherit;
	}
</style>
