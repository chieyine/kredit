<script lang="ts">
	import { workspaceHref } from '$lib/workspace-navigation';
	import { getContext, onMount } from 'svelte';
	import { ACCOUNT_CONTEXT, type AccountContext } from '$lib/account-context';
	import { page } from '$app/state';
	import {
		checkedJSON,
		LatestRequest,
		optionalNumber,
		optionalText,
		record,
		text,
		publicError
	} from '$lib/api/reliable';
	import { kobo } from '$lib/records';
	import type { KoboValue } from '$lib/money';
	import { MutationIntent } from '$lib/api/mutation';
	import Money from '$lib/components/Money.svelte';
	type Transfer = {
		amount_kobo: KoboValue;
		bank_name: string;
		account_name: string;
		account_number: string;
		expires_at: string;
	};
	type Enrollment = {
		state: 'DRAFT' | 'STARTED' | 'CONFIRMED' | 'CANCELLED';
		version: number;
		result: { transfer: Transfer | null; authorization_url: string };
	};
	type Mandate = { id: string; status: string; amount_ceiling_kobo: KoboValue };
	const account = getContext<AccountContext>(ACCOUNT_CONTEXT);
	const reads = new LatestRequest();
	const enrollmentStates = ['DRAFT', 'STARTED', 'CONFIRMED', 'CANCELLED'] as const;
	let enrollment: Enrollment | null = $state(null),
		mandate: Mandate | null = $state(null),
		busy = $state(false),
		error = $state('');
	let banks: { code: string; name: string }[] = $state([]);
	let name = $state(''),
		email = $state(''),
		phone = $state(''),
		address = $state(''),
		bankCode = $state(''),
		accountNumber = $state(''),
		consent = $state(false);
	const path = $derived(`/api/v1/buyer/bank-authorization/${encodeURIComponent(page.params.reference ?? '')}`);
	function transfer(value: unknown): Transfer | null {
		if (value == null) return null;
		// These are the bank details a customer sends money to, so every field
		// must be present exactly; a partial instruction is never shown.
		const t = record(value);
		const expires = text(t.expires_at);
		if (!Number.isFinite(Date.parse(expires))) throw new Error('Incomplete transfer instructions');
		return {
			amount_kobo: kobo(t.amount_kobo),
			bank_name: text(t.bank_name),
			account_name: text(t.account_name),
			account_number: text(t.account_number),
			expires_at: expires
		};
	}
	function decode(value: unknown) {
		const data = record(value),
			e = record(data.enrollment),
			m = record(data.mandate);
		const state = enrollmentStates.find((candidate) => candidate === text(e.state));
		if (!state || !text(m.id)) throw new Error('Incomplete bank permission');
		const result = e.result && typeof e.result === 'object' ? record(e.result) : {};
		const verified: { enrollment: Enrollment; mandate: Mandate } = {
			enrollment: {
				state,
				version: optionalNumber(e.version),
				result: { transfer: transfer(result.transfer), authorization_url: optionalText(result.authorization_url) }
			},
			mandate: {
				id: text(m.id),
				status: optionalText(m.status),
				amount_ceiling_kobo: m.amount_ceiling_kobo == null ? null : kobo(m.amount_ceiling_kobo)
			}
		};
		return {
			...verified,
			banks: Array.isArray(data.banks)
				? data.banks.map((value) => {
						const b = record(value);
						return { code: text(b.code), name: text(b.name) };
					})
				: []
		};
	}
	/** True when the saved record was read. */
	async function load(): Promise<boolean> {
		const request = reads.begin();
		busy = true;
		error = '';
		try {
			const data = await checkedJSON(path, decode, { signal: request.signal });
			if (!request.current()) return false;
			enrollment = data.enrollment;
			mandate = data.mandate;
			banks = data.banks;
			return true;
		} catch (cause) {
			if (request.current()) error = publicError(cause, 'your bank permission');
			return false;
		} finally {
			if (request.current()) busy = false;
		}
	}
	async function submit(event: SubmitEvent) {
		event.preventDefault();
		if (busy) return;
		busy = true;
		error = '';
		try {
			// The server starts a bank permission once only, whatever the request key,
			// so corrected details may go out after a failed attempt. The bank details
			// are never kept in the browser, not even as a digest.
			const data = await new MutationIntent(`bank-authorization:${account.userID}`, path).run(
				{ name, email, phone, address, bank_code: bankCode, account_number: accountNumber, consent },
				decode,
				'POST',
				{ guardedByRecord: true, storedDetails: { version: enrollment?.version ?? 0 } }
			);
			enrollment = data.enrollment;
			mandate = data.mandate;
			banks = data.banks;
			accountNumber = '';
		} catch (cause) {
			// Reload first: load() clears the message, which would hide why this failed.
			const message = publicError(cause, 'your bank permission');
			const read = await load();
			// The request did reach the bank: the saved record says so, not this error.
			const started =
				read && (mandate?.status === 'ACTIVE' || ['STARTED', 'CONFIRMED'].includes(enrollment?.state ?? ''));
			if (!started) error = message;
		} finally {
			busy = false;
		}
	}
	function bankURL(value: unknown) {
		try {
			const u = new URL(String(value));
			return u.protocol === 'https:' &&
				!u.username &&
				!u.password &&
				!u.port &&
				(u.hostname === 'monnify.com' || u.hostname.endsWith('.monnify.com'))
				? u.href
				: null;
		} catch {
			return null;
		}
	}
	onMount(() => {
		void load();
		return () => reads.cancel();
	});
</script>

<svelte:head><title>Set up bank permission — Kredit</title></svelte:head>
<main class="shell workspace">
	<a class="back" href={workspaceHref('/workspace/purchases/mandates', page.url)}>← Linked bank accounts</a>
	<p class="eyebrow">Bank link</p>
	<h1>Set up bank debit</h1>
	<p class="lede">
		Approve automatic debit for this sale. You can stop future debits anytime from your linked bank accounts page.
	</p>
	{#if error}<p class="error" role="alert">{error}</p>{/if}
	{#if mandate}<section class="summary">
			<span>Debit limit</span><strong><Money amountKobo={mandate.amount_ceiling_kobo} /></strong>
			<p>This does not increase what you owe. Kredit checks what is left on your balance before any debit.</p>
		</section>{/if}
	{#if !enrollment}<p role="status">
			{busy ? 'Opening your bank setup…' : 'We could not load your bank setup.'}
		</p>
		<button disabled={busy} onclick={load}>Try again</button>
	{:else if mandate?.status === 'ACTIVE'}<section class="panel">
			<h2>Your bank account is linked</h2>
			<p>You can go back to your sale now. Payments will follow the dates you agreed.</p>
			<a href={workspaceHref('/workspace/purchases/orders', page.url)}>Your sales →</a>
		</section>
	{:else if enrollment.state === 'DRAFT'}
		<form onsubmit={submit}>
			<h2>Your account details</h2>
			<p>Use an account in your own name. Your bank details are encrypted and sent to the selected payment provider.</p>
			<div class="fields">
				<label>Full name<input bind:value={name} required minlength="2" maxlength="100" autocomplete="name" /></label
				><label>Email<input type="email" bind:value={email} required autocomplete="email" /></label><label
					>Phone number<input
						type="tel"
						bind:value={phone}
						required
						pattern={String.raw`\+?[0-9]{10,15}`}
						autocomplete="tel"
					/></label
				><label
					>Home address<input
						bind:value={address}
						required
						minlength="5"
						maxlength="100"
						autocomplete="street-address"
					/></label
				><label
					>Bank<select bind:value={bankCode} required
						><option value="" disabled>Choose your bank</option>{#each banks as bank (bank.code)}<option
								value={bank.code}>{bank.name}</option
							>{/each}</select
					></label
				><label
					>Account number<input
						bind:value={accountNumber}
						required
						pattern={String.raw`[0-9]{10}`}
						maxlength="10"
						inputmode="numeric"
						autocomplete="off"
					/></label
				>
			</div>
			<label class="consent"
				><input type="checkbox" bind:checked={consent} required /><span
					>I agree to link this bank account for automatic payments on this sale, up to the limit shown above. My bank
					will ask me to approve it.</span
				></label
			>
			<button disabled={busy}>{busy ? 'Setting up your bank link…' : 'Continue to bank authorization'}</button>
		</form>
	{:else if enrollment.state === 'STARTED'}<section class="panel">
			<h2>Checking with your bank</h2>
			<p>
				Your request may have reached the bank. Do not send another one. Support can check this reference if
				confirmation takes time.
			</p>
			<button disabled={busy} onclick={load}>Check again</button><a href="/contact">Contact support</a>
		</section>
	{:else if enrollment.state === 'CANCELLED'}<section class="panel">
			<h2>This bank link is closed</h2>
			<p>Open your sale to link a bank account again.</p>
			<a href={workspaceHref('/workspace/purchases/orders', page.url)}>Your sales →</a>
		</section>
	{:else}<section class="panel">
			<h2>Finish linking your bank</h2>
			{#if enrollment.result?.transfer}{@const transfer = enrollment.result.transfer}
				<p>
					Transfer <strong><Money amountKobo={transfer.amount_kobo} /></strong> from the account you just entered. This is
					the bank’s activation fee, not a repayment for your sale.
				</p>
				<dl>
					<dt>Bank</dt>
					<dd>{transfer.bank_name}</dd>
					<dt>Account name</dt>
					<dd>{transfer.account_name}</dd>
					<dt>Account number</dt>
					<dd>{transfer.account_number}</dd>
					<dt>Complete before</dt>
					<dd>{new Date(transfer.expires_at).toLocaleString('en-NG', { timeZone: 'Africa/Lagos' })} (Lagos time)</dd>
				</dl>
				<p>Do not transfer after this time. Contact support if the activation window has expired.</p>
			{:else if bankURL(enrollment.result?.authorization_url)}<a
					class="primary"
					href={bankURL(enrollment.result.authorization_url)}>Continue securely with your bank →</a
				>
			{:else}<p>
					Your bank’s authorization link may take a moment to arrive. Check your email and refresh these instructions.
				</p>
				<button disabled={busy} onclick={load}>Refresh instructions</button>{/if}
			<p>
				After authorizing, open your bank permissions and select “Check bank confirmation”. Bank activation may take
				some time.
			</p>
			<a href={workspaceHref('/workspace/purchases/mandates', page.url)}>Check bank permission →</a>
		</section>{/if}
</main>

<style>
	main {
		max-width: 58rem;
	}
	.back {
		display: inline-block;
		margin-bottom: 1.5rem;
	}
	.summary,
	.panel,
	form {
		background: var(--color-surface);
		border: 1px solid var(--color-border);
		border-radius: 1rem;
		padding: 1.5rem;
		margin-top: 1.5rem;
	}
	.summary > span {
		display: block;
		color: var(--color-muted);
		font-size: 0.875rem;
	}
	.summary > strong {
		display: block;
		font-size: 1.8rem;
		margin-top: 0.4rem;
	}
	.summary p,
	.panel p,
	form > p {
		color: var(--color-muted);
		line-height: 1.6;
	}
	.fields {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 1rem;
		margin: 1.5rem 0;
	}
	label {
		display: grid;
		gap: 0.4rem;
	}
	select,
	input:not([type='checkbox']) {
		width: 100%;
		padding: 0.8rem;
		border: 1px solid var(--color-border);
		border-radius: 0.5rem;
		background: var(--color-surface);
		color: inherit;
		font: inherit;
	}
	.consent {
		display: flex;
		align-items: flex-start;
		gap: 0.7rem;
		margin: 1.5rem 0;
		line-height: 1.5;
	}
	.consent input {
		margin-top: 0.3rem;
	}
	dl {
		display: grid;
		grid-template-columns: 9rem 1fr;
		gap: 0.8rem;
		padding: 1rem;
		background: var(--color-background);
		border-radius: 0.6rem;
	}
	dd {
		margin: 0;
		overflow-wrap: anywhere;
	}
	dt {
		color: var(--color-muted);
	}
	.error {
		color: var(--color-destructive);
	}
	.panel > a {
		display: inline-block;
		margin: 1rem 1rem 0 0;
	}
	@media (max-width: 600px) {
		.fields {
			grid-template-columns: 1fr;
		}
		form,
		.panel,
		.summary {
			padding: 1.1rem;
		}
		dl {
			grid-template-columns: 1fr;
			gap: 0.35rem;
		}
		dd {
			margin-bottom: 0.7rem;
		}
	}
</style>
