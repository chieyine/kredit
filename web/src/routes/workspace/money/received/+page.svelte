<script lang="ts">
	import { chooseWorkspace, requestedWorkspace } from '$lib/workspace-context';
	import { getContext, onMount } from 'svelte';
	import { formatKobo, sumKobo } from '$lib/money';
	import { ACCOUNT_CONTEXT, type AccountContext } from '$lib/account-context';
	import { checkedJSON, errorText, LatestRequest, publicError, record, rows, text } from '$lib/api/reliable';
	import { MutationIntent } from '$lib/api/mutation';
	import { kobo, organization, timeLabel, type Organization } from '$lib/records';
	import type { KoboValue } from '$lib/money';
	import Money from '$lib/components/Money.svelte';
	import Skeleton from '$lib/components/Skeleton.svelte';
	import PaymentReview from '$lib/components/PaymentReview.svelte';
	import ConsumerPayments from '$lib/components/ConsumerPayments.svelte';
	import { isPersonalSalesEnabled } from '$lib/capabilities.svelte';
	type Payment = {
		id: string;
		payment_id: string;
		buyer_legal_name: string;
		description: string;
		reference: string;
		amount_kobo: KoboValue;
		state: string;
		source_type: string;
		paid_at: string;
	};
	type Claim = {
		id: string;
		state: string;
		amount_kobo: KoboValue;
		transfer_reference: string;
		paid_at: string;
		hold_expires_at: string;
		credit_request_id: string;
		buyer_legal_name: string;
		goods_description: string;
	};
	const account = getContext<AccountContext>(ACCOUNT_CONTEXT);
	const optional = (value: unknown) => (typeof value === 'string' ? value : '');
	const payment = (value: unknown): Payment => {
		const row = record(value);
		const paymentID = text(row.payment_id);
		if (!paymentID) throw new Error('Payment identity was incomplete');
		return {
			id: text(row.id),
			payment_id: paymentID,
			buyer_legal_name: text(row.buyer_legal_name),
			description: optional(row.description),
			reference: optional(row.reference),
			amount_kobo: kobo(row.amount_kobo),
			state: text(row.state),
			source_type: text(row.source_type),
			paid_at: text(row.paid_at)
		};
	};
	const claimRow = (value: unknown): Claim => {
		const row = record(value);
		return {
			id: text(row.id),
			state: text(row.state),
			amount_kobo: kobo(row.amount_kobo),
			transfer_reference: text(row.transfer_reference),
			paid_at: text(row.paid_at),
			hold_expires_at: optional(row.hold_expires_at),
			credit_request_id: optional(row.credit_request_id),
			buyer_legal_name: optional(row.buyer_legal_name),
			goods_description: optional(row.goods_description)
		};
	};
	let organizations = $state<Organization[]>([]),
		payments = $state<Payment[]>([]),
		claims = $state<Claim[]>([]),
		done = $state('');
	let organizationID = $state(''),
		error = $state(''),
		busy = $state(''),
		query = $state(''),
		status = $state('all'),
		reviewError = $state('');
	let loading = $state(true),
		review = $state<{ organizationID: string; claim: Claim; decision: 'confirmed' | 'rejected' } | null>(null);
	const reads = new LatestRequest(),
		businesses = new LatestRequest();
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- idempotency keys are never rendered
	const intents = new Map<string, MutationIntent>();
	const pendingClaims = $derived(claims.filter((claim) => claim.state === 'pending'));
	const pendingTotal = $derived(sumKobo(pendingClaims.map((claim) => claim.amount_kobo)));
	const receivedTotal = $derived(
		sumKobo(payments.filter((payment) => payment.state === 'recognized').map((payment) => payment.amount_kobo))
	);
	const visiblePayments = $derived(
		payments.filter(
			(payment) =>
				`${payment.buyer_legal_name} ${payment.description} ${payment.reference}`
					.toLowerCase()
					.includes(query.trim().toLowerCase()) &&
				(status === 'all' || payment.state === status)
		)
	);
	const date = (value: string) => (value ? timeLabel(value) : 'Not available');
	const source = (value: string) =>
		(
			({
				integrated_voluntary: 'Paid online',
				supplier_recorded_transfer: 'Bank transfer',
				buyer_payment_claim: 'Customer reported transfer',
				cash_recorded: 'Cash',
				kredit_collection: 'Collected by Kredit',
				adjustment: 'Account correction'
			}) as Record<string, string>
		)[value] ?? 'Payment';
	const stateLabel = (value: string) =>
		(
			({
				recognized: 'Received',
				reversed: 'Reversed',
				pending: 'Awaiting confirmation',
				confirmed: 'Received',
				rejected: 'Not received',
				expired: 'Expired'
			}) as Record<string, string>
		)[value] ?? 'Status unavailable';
	async function load() {
		const scope = organizationID,
			request = reads.begin();
		loading = true;
		error = '';
		payments = [];
		claims = [];
		if (!scope) {
			loading = false;
			return;
		}
		try {
			const root = `/api/v1/organizations/${encodeURIComponent(scope)}`;
			const [newPayments, newClaims] = await Promise.all([
				checkedJSON(`${root}/payments`, rows('payments', payment), { signal: request.signal }),
				checkedJSON(`${root}/payment-claims`, rows('payment_claims', claimRow), { signal: request.signal })
			]);
			if (!request.current() || organizationID !== scope) return;
			payments = newPayments;
			claims = newClaims;
		} catch (cause) {
			if (request.current() && organizationID === scope) error = publicError(cause, 'your payments');
		} finally {
			if (request.current() && organizationID === scope) loading = false;
		}
	}
	function decide(claim: Claim, decision: 'confirmed' | 'rejected') {
		if (busy || claim.state !== 'pending') return;
		done = '';
		reviewError = '';
		review = { organizationID, claim, decision };
	}
	async function confirmDecision() {
		if (!review || busy || review.organizationID !== organizationID) return;
		const selected = review;
		busy = selected.claim.id;
		reviewError = '';
		const url = `/api/v1/organizations/${encodeURIComponent(selected.organizationID)}/payment-claims/${encodeURIComponent(selected.claim.id)}/decide`;
		try {
			let intent = intents.get(url);
			if (!intent) {
				intent = new MutationIntent(account.userID, url);
				intents.set(url, intent);
			}
			await intent.run(
				{
					decision: selected.decision,
					reason:
						selected.decision === 'confirmed'
							? 'Supplier checked the receiving account and confirmed the transfer.'
							: 'Supplier checked the receiving account and could not locate the transfer.'
				},
				(value) => {
					const updated = claimRow(record(value).payment_claim);
					if (updated.id !== selected.claim.id || updated.state !== selected.decision)
						throw new Error('Payment decision not confirmed');
					return updated;
				}
			);
			review = null;
			done =
				selected.decision === 'confirmed'
					? `${formatKobo(selected.claim.amount_kobo)} recorded as received. The customer's balance has gone down.`
					: 'Marked as not received. The customer is told and their balance stays the same.';
			if (organizationID === selected.organizationID) await load();
		} catch (cause) {
			reviewError = errorText(cause, 'The decision was not confirmed. Check the record before submitting another.');
		} finally {
			busy = '';
		}
	}
	async function start() {
		const request = businesses.begin();
		loading = true;
		error = '';
		try {
			const result = await checkedJSON('/api/v1/organizations', rows('organizations', organization), {
				signal: request.signal
			});
			if (!request.current()) return;
			organizations = result;
			const params = new URLSearchParams(location.search);
			query = params.get('q') ?? '';
			organizationID = requestedWorkspace(result);
			await load();
		} catch (cause) {
			if (request.current()) {
				error = publicError(cause, 'your businesses');
				loading = false;
			}
		}
	}
	onMount(() => {
		void start();
		return () => {
			reads.cancel();
			businesses.cancel();
		};
	});
</script>

<svelte:head><title>Money in — Kredit</title></svelte:head>
<main class="shell workspace payments-page">
	<header class="page-heading">
		<div>
			<h1>Money in</h1>
			<p class="lede">
				What your customers have paid, and transfers they say they sent. Check your bank before you confirm a transfer.
			</p>
			<p class="money-links">
				<a href={`/workspace/settings/settlement?organization=${encodeURIComponent(organizationID)}`}
					>Where your money goes</a
				>
				<a href={`/workspace/settings/billing?organization=${encodeURIComponent(organizationID)}`}>Kredit fees</a>
			</p>
		</div>
		{#if organizations.length > 1}<label
				>Business<select
					bind:value={organizationID}
					disabled={!!busy || !!review}
					onchange={() => chooseWorkspace(organizationID)}
					>{#each organizations as organization (organization.id)}<option value={organization.id}
							>{organization.trading_name || organization.legal_name}</option
						>{/each}</select
				></label
			>{/if}
	</header>
	{#if error}<div class="error-box" role="alert">
			<div>
				<strong>We could not open your payments.</strong>
				<p>{error}</p>
			</div>
			<button type="button" onclick={() => (organizationID ? load() : start())}>Try again</button>
		</div>{/if}
	{#if loading}<div class="loading" role="status">
			<span class="sr-only">Opening your payments</span><Skeleton rows={5} tall />
		</div>{:else if !error && !organizationID}<section class="empty-state">
			<h2>Add your business first</h2>
			<a href="/workspace/today">Add business details</a>
		</section>{:else if !error}
		{#if done}<p class="notice" role="status">{done}</p>{/if}
		<section class="money-summary" aria-label="Payment summary">
			<article class="total">
				<span>Business sale payments</span><strong><Money amountKobo={receivedTotal} /></strong><small
					>Confirmed payments from business customers</small
				>
			</article>
			<article class:needs-action={pendingClaims.length > 0}>
				<span>Waiting for your answer</span><strong><Money amountKobo={pendingTotal} /></strong><small
					>{pendingClaims.length} {pendingClaims.length === 1 ? 'payment' : 'payments'} to check</small
				>
			</article>
			<article>
				<span>Payments saved</span><strong>{payments.length}</strong><small>Payments in this checked record</small>
			</article>
		</section>
		<section class="review-section" aria-labelledby="review-title">
			<header>
				<div>
					<p class="eyebrow">Needs your answer</p>
					<h2 id="review-title">Check your bank for these</h2>
				</div>
				<span>{pendingClaims.length}</span>
			</header>
			{#if pendingClaims.length}<div class="claim-list">
					{#each pendingClaims as claim (claim.id)}<article>
							<div class="claim-amount">
								<span>{claim.buyer_legal_name || 'A customer'} says they sent</span><strong
									><Money amountKobo={claim.amount_kobo} /></strong
								>
							</div>
							{#if claim.goods_description || claim.credit_request_id}<p class="claim-sale">
									{#if claim.goods_description}For {claim.goods_description}{/if}{#if claim.credit_request_id}{#if claim.goods_description}<span
												class="sep"
												aria-hidden="true">·</span
											>{/if}<a
											href={`/workspace/sales/${encodeURIComponent(claim.credit_request_id)}?organization=${encodeURIComponent(organizationID)}`}
											>Open sale</a
										>{/if}
								</p>{/if}
							<dl>
								<div>
									<dt>Transfer number</dt>
									<dd>{claim.transfer_reference}</dd>
								</div>
								<div>
									<dt>Payment day</dt>
									<dd>{date(claim.paid_at)}</dd>
								</div>
								<div>
									<dt>Check before</dt>
									<dd>{date(claim.hold_expires_at)}</dd>
								</div>
							</dl>
							<p>Open your bank app and look for the money before you answer.</p>
							<div class="claim-actions">
								<button disabled={!!busy} onclick={() => decide(claim, 'confirmed')}
									>{busy === claim.id ? 'Saving…' : 'Yes, I got the money'}</button
								><button class="secondary" disabled={!!busy} onclick={() => decide(claim, 'rejected')}
									>I cannot find this money</button
								>
							</div>
						</article>{/each}
				</div>{:else}<div class="all-clear">
					<span aria-hidden="true">✓</span>
					<div>
						<h3>Nothing to check right now.</h3>
						<p>No business sale payments are waiting for confirmation.</p>
					</div>
				</div>{/if}
		</section>
		<section class="history" aria-labelledby="history-title">
			<header>
				<div>
					<p class="eyebrow">Your records</p>
					<h2 id="history-title">Money received</h2>
				</div>
				<div class="filters">
					<label
						><span>Find a payment</span><input
							type="search"
							bind:value={query}
							placeholder="Customer or transfer number"
						/></label
					><label
						><span>Show</span><select bind:value={status}
							><option value="all">All payments</option><option value="recognized">Received</option><option
								value="reversed">Reversed</option
							></select
						></label
					>
				</div>
			</header>
			{#if visiblePayments.length}<div class="payment-table" role="table" aria-label="Payments received">
					<div class="table-head" role="row">
						<span role="columnheader">Customer</span><span role="columnheader">Amount</span><span role="columnheader"
							>How</span
						><span role="columnheader">Date</span><span role="columnheader">Status</span><span role="columnheader"
							><span class="sr-only">Sale</span></span
						>
					</div>
					{#each visiblePayments as payment (payment.payment_id)}<div class="payment-row" role="row">
							<div role="cell">
								<strong>{payment.buyer_legal_name || 'Customer'}</strong><small
									>{payment.description || payment.reference || 'Sale payment'}</small
								>
							</div>
							<div role="cell"><strong><Money amountKobo={payment.amount_kobo} /></strong></div>
							<span role="cell">{source(payment.source_type)}</span><span role="cell">{date(payment.paid_at)}</span
							><span role="cell" class:reversed={payment.state === 'reversed'} class="payment-state"
								>{stateLabel(payment.state)}</span
							><span role="cell" class="payment-link"
								><a
									href={`/workspace/sales/${encodeURIComponent(payment.id)}?organization=${encodeURIComponent(organizationID)}`}
									>Open sale →</a
								></span
							>
						</div>{/each}
				</div>
			{:else if payments.length}<div class="empty-history">
					<h3>No payment matches that.</h3>
					<p>Try a different customer name, transfer number or status.</p>
				</div>{:else}<div class="empty-history">
					<span aria-hidden="true">₦</span>
					<h3>No confirmed payments yet.</h3>
					<p>Verified payments appear here. A reported transfer stays separate until it is confirmed.</p>
					<a class="primary" href={`/workspace/give?organization=${encodeURIComponent(organizationID)}`}
						>Give goods on credit</a
					>
				</div>{/if}
		</section>
	{/if}
	{#if organizationID && isPersonalSalesEnabled()}<ConsumerPayments {organizationID} />{/if}
</main>
{#if review}<PaymentReview
		amount={review.claim.amount_kobo}
		reference={review.claim.transfer_reference}
		decision={review.decision}
		busy={!!busy}
		error={reviewError}
		onconfirm={confirmDecision}
		oncancel={() => {
			review = null;
			reviewError = '';
		}}
	/>{/if}

<style>
	.claim-sale .sep {
		margin-inline: 0.35rem;
	}
	.claim-sale {
		margin: 0.4rem 0 0;
		color: var(--color-muted);
		font-size: 0.9rem;
	}
	.payments-page {
		max-width: 76rem;
		padding-bottom: 5rem;
	}
	.page-heading {
		display: flex;
		justify-content: space-between;
		align-items: end;
		gap: 2rem;
		padding-bottom: 2.2rem;
		border-bottom: 3px solid var(--color-primary);
	}
	.page-heading > div {
		max-width: 48rem;
	}
	.page-heading h1 {
		max-width: 11ch;
		margin: 0.45rem 0;
		font-family: var(--font-serif);
		font-size: clamp(1.9rem, 3.4vw, 2.6rem);
		line-height: 1.1;
		letter-spacing: -0.03em;
	}
	.page-heading label,
	.filters label {
		display: grid;
		gap: 0.35rem;
		font-size: 0.82rem;
		font-weight: 750;
	}
	.page-heading select,
	.filters input,
	.filters select {
		box-sizing: border-box;
		min-height: 3rem;
		padding: 0.65rem 0.75rem;
		border: 1px solid var(--color-border);
		border-radius: 0;
		background: var(--color-surface);
		color: var(--color-primary);
		font: inherit;
	}
	.error-box {
		display: flex;
		justify-content: space-between;
		gap: 1rem;
		align-items: center;
		margin: 1.5rem 0;
		padding: 1rem;
		color: var(--color-overdue);
		background: var(--color-surface-muted);
		border-left: 2px solid var(--color-overdue);
	}
	.error-box p {
		margin: 0.25rem 0;
	}
	.error-box button {
		padding: 0.65rem 1rem;
		border: 1px solid var(--color-overdue);
		border-radius: 0;
		background: transparent;
		color: var(--color-overdue);
		font-weight: 700;
	}
	.loading {
		padding: 2rem 0;
	}
	.money-summary {
		display: grid;
		grid-template-columns: 1.4fr 1fr 1fr;
		margin: 2rem 0 4rem;
		border-top: 1px solid var(--color-border);
		border-left: 1px solid var(--color-border);
	}
	.money-summary article {
		display: grid;
		align-content: start;
		min-height: 9rem;
		padding: 1.35rem;
		border-right: 1px solid var(--color-border);
		border-bottom: 1px solid var(--color-border);
		background: var(--color-surface);
	}
	.money-summary article.total {
		color: var(--color-on-primary);
		background: var(--color-primary);
		--color-muted: var(--color-on-primary-muted);
	}
	.money-summary article.needs-action {
		box-shadow: inset 0 0.35rem var(--color-accent);
	}
	.money-summary span,
	.money-summary small {
		font-size: 0.82rem;
	}
	.money-summary strong {
		margin: 0.6rem 0;
		font-family: var(--font-serif);
		font-size: clamp(2rem, 4vw, 3.3rem);
		font-weight: 500;
		letter-spacing: -0.04em;
	}
	.money-summary .total > span,
	.money-summary .total strong,
	.money-summary .total strong :global(span) {
		color: var(--color-on-primary);
	}
	.money-summary .total small {
		color: var(--color-on-primary-muted);
	}
	.review-section {
		margin-bottom: 5rem;
	}
	.review-section > header,
	.history > header {
		display: flex;
		justify-content: space-between;
		align-items: end;
		gap: 2rem;
		padding-bottom: 1rem;
		border-bottom: 1px solid var(--color-border);
	}
	.review-section h2,
	.history h2 {
		margin: 0.2rem 0;
		font-family: var(--font-serif);
		font-size: clamp(2rem, 4vw, 3.4rem);
		font-weight: 500;
		letter-spacing: -0.04em;
	}
	.review-section > header > span {
		display: grid;
		place-items: center;
		width: 2.6rem;
		height: 2.6rem;
		background: var(--color-accent);
		color: var(--color-on-primary);
		font-weight: 850;
	}
	.claim-list {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 1rem;
		margin-top: 1rem;
	}
	.claim-list article {
		padding: 1.4rem;
		border: 1px solid var(--color-border);
		background: var(--color-surface);
		box-shadow: 6px 6px 0 var(--color-border);
	}
	.claim-amount {
		display: grid;
		gap: 0.3rem;
		padding-bottom: 1rem;
		border-bottom: 2px solid var(--color-primary);
	}
	.claim-amount span {
		color: var(--color-muted);
	}
	.claim-amount strong {
		font-family: var(--font-serif);
		font-size: 1.7rem;
		font-weight: 500;
	}
	.claim-list dl {
		display: grid;
		gap: 0.6rem;
	}
	.claim-list dl div {
		display: flex;
		justify-content: space-between;
		gap: 1rem;
	}
	.claim-list dt {
		color: var(--color-muted);
	}
	.claim-list dd {
		margin: 0;
		text-align: right;
		font-weight: 700;
	}
	.claim-list > article > p {
		padding: 0.7rem;
		background: var(--color-background);
	}
	.claim-actions {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 0.6rem;
	}
	.claim-actions button {
		min-height: 3rem;
		padding: 0.65rem;
		border: 1px solid var(--color-primary);
		border-radius: 0;
		background: var(--color-primary);
		color: var(--color-on-primary);
		font: inherit;
		font-weight: 750;
		--color-muted: var(--color-on-primary-muted);
	}
	.claim-actions .secondary {
		border-color: var(--color-primary);
		background: var(--color-surface);
		color: var(--color-primary);
	}
	.all-clear {
		display: flex;
		gap: 1rem;
		align-items: center;
		padding: 2rem 0;
	}
	.all-clear > span {
		display: grid;
		place-items: center;
		width: 3.2rem;
		height: 3.2rem;
		background: var(--color-background);
		color: var(--color-positive);
		font-size: 1.4rem;
		font-weight: 900;
	}
	.all-clear h3,
	.all-clear p {
		margin: 0.2rem 0;
	}
	.filters {
		display: flex;
		gap: 0.7rem;
	}
	.filters label:first-child {
		min-width: min(19rem, 50vw);
	}
	.payment-table {
		margin-top: 1rem;
		border-top: 1px solid var(--color-border);
	}
	.table-head,
	.payment-row {
		display: grid;
		grid-template-columns:
			minmax(11rem, 1.5fr) minmax(8rem, 0.8fr) minmax(9rem, 1fr) minmax(7rem, 0.8fr) minmax(6rem, 0.7fr)
			auto;
		gap: 1rem;
		align-items: center;
		padding: 0.85rem;
		border-right: 1px solid var(--color-border);
		border-bottom: 1px solid var(--color-border);
		border-left: 1px solid var(--color-border);
	}
	.table-head {
		background: var(--color-primary);
		color: var(--color-on-primary);
		font-size: 0.75rem;
		font-weight: 750;
		text-transform: uppercase;
		letter-spacing: 0.06em;
		--color-muted: var(--color-on-primary-muted);
	}
	.payment-row {
		background: var(--color-surface);
	}
	.payment-row > div {
		display: grid;
		gap: 0.2rem;
	}
	.payment-row small {
		color: var(--color-muted);
	}
	.payment-row a {
		color: var(--color-primary);
		font-weight: 750;
		text-decoration: none;
		white-space: nowrap;
	}
	.payment-state {
		width: max-content;
		padding: 0.3rem 0.5rem;
		background: var(--color-background);
		color: var(--color-positive);
		font-size: 0.78rem;
		font-weight: 800;
	}
	.payment-state.reversed {
		background: var(--color-background);
		color: var(--color-overdue);
	}
	.empty-history {
		margin-top: 1rem;
		padding: clamp(2rem, 6vw, 4rem);
		border: 1px solid var(--color-border);
		background: var(--color-background);
	}
	.empty-history > span {
		font-family: var(--font-serif);
		font-size: 3rem;
		color: var(--color-primary);
	}
	.empty-history h3 {
		margin: 0.5rem 0;
		font-family: var(--font-serif);
		font-size: 2rem;
		font-weight: 500;
	}
	.empty-history p {
		max-width: 34rem;
		color: var(--color-muted);
	}
	@media (max-width: 800px) {
		.page-heading,
		.review-section > header,
		.history > header {
			display: block;
		}
		.page-heading > label {
			margin-top: 1rem;
		}
		.money-summary {
			grid-template-columns: 1fr;
		}
		.claim-list {
			grid-template-columns: 1fr;
		}
		.filters {
			display: grid;
			margin-top: 1rem;
		}
		.filters label:first-child {
			min-width: 0;
		}
		.payment-table {
			border: 0;
		}
		/* Hidden from view only: screen readers still need the column names. */
		.table-head {
			position: absolute;
			width: 1px;
			height: 1px;
			padding: 0;
			border: 0;
			overflow: hidden;
			clip-path: inset(50%);
			white-space: nowrap;
		}
		.payment-row {
			grid-template-columns: 1fr auto;
			gap: 0.65rem;
		}
		.payment-row > [role='cell'] {
			grid-column: 1;
		}
		.payment-row > [role='cell']:nth-child(2) {
			grid-column: 2;
			grid-row: 1;
		}
		.payment-row > [role='cell']:nth-child(3),
		.payment-row > [role='cell']:nth-child(4) {
			display: inline;
		}
		.payment-row > [role='cell']:nth-child(5) {
			grid-column: 1;
		}
		.payment-row > .payment-link {
			grid-column: 2;
			grid-row: 3;
		}
		.claim-actions {
			grid-template-columns: 1fr;
		}
		.error-box {
			align-items: stretch;
			flex-direction: column;
		}
		.error-box button {
			width: 100%;
		}
	}
	/* The most important number uses the strongest contrast in the product. */
	.money-summary article.total {
		color: var(--color-on-primary);
		background: var(--color-primary);
		box-shadow: inset 0 0.4rem var(--color-accent);
		--color-muted: var(--color-on-primary-muted);
	}
	.money-summary .total > span,
	.money-summary .total strong,
	.money-summary .total strong :global(span) {
		color: var(--color-on-primary) !important;
	}
	.money-summary .total small {
		color: var(--color-muted);
	}
	.money-links {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem 1.5rem;
	}
	.money-links a {
		display: inline-flex;
		align-items: center;
		min-height: 2.75rem;
		color: var(--color-primary);
		font-weight: 600;
	}
</style>
