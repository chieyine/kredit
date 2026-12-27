<script lang="ts">
	import { actualPaymentTime } from '$lib/financial-input';
	import SaleProgress from '$lib/components/SaleProgress.svelte';
	import SaleCosts from '$lib/components/SaleCosts.svelte';
	import { getContext, tick, untrack } from 'svelte';
	import { page } from '$app/state';
	import { ACCOUNT_CONTEXT, type AccountContext } from '$lib/account-context';
	import {
		checkedJSON,
		publicError,
		LatestRequest,
		readResource,
		record,
		rows,
		text,
		type Decoder,
		type Resource,
		errorText
	} from '$lib/api/reliable';
	import { MutationError, MutationIntent } from '$lib/api/mutation';
	import { saleView, paymentRow, kobo, dateLabel, timeLabel, type PaymentRow, type SaleView } from '$lib/records';
	import { validFeeTerms } from '$lib/fee-terms';
	import {
		acceptanceMessage,
		collectionBoundary,
		disputeEffectCopy,
		hostedAuthorizationURL
	} from '$lib/financial-copy';
	import { exactKobo, parseNaira } from '$lib/money';
	import { productLabel } from '$lib/product-language';
	import Money from '$lib/components/Money.svelte';
	import ResourceNotice from '$lib/components/ResourceNotice.svelte';
	const account = getContext<AccountContext>(ACCOUNT_CONTEXT);
	const requestID = $derived(page.params.requestID ?? '');
	const root = $derived(`/api/v1/buyer/credit-requests/${encodeURIComponent(requestID)}`);
	let resource = $state<Resource<SaleView>>({ state: 'loading', scope: '' });
	let paymentResource = $state<Resource<PaymentRow[]>>({ state: 'loading', scope: '' });
	// Accepting is a binding agreement and declining ends the offer, so each
	// asks once more, with the terms in view, before it is sent.
	let confirming = $state<'' | 'accept' | 'decline'>(''),
		understood = $state(false);
	let busy = $state(''),
		message = $state(''),
		actionError = $state(''),
		uncertain = $state('');
	let receiptIssue = $state(''),
		claimAmount = $state(''),
		claimReference = $state(''),
		claimPaidAt = $state(''),
		payAmount = $state(''),
		paymentURL = $state('');
	let disputeAmount = $state(''),
		disputeReason = $state(''),
		disputeExplanation = $state(''),
		disputeEffect = $state('CONTESTED_ONLY');
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- idempotency keys are never rendered
	const intents = new Map<string, MutationIntent>();
	const reads = new LatestRequest();
	const view = $derived(resource.state === 'ready' ? resource.data : null);
	const bankURL = $derived(
		view?.mandate ? hostedAuthorizationURL(view.mandate.authorization_url, view.mandate.provider) : null
	);
	const accepted = $derived(
		view &&
			['BUYER_ACCEPTED', 'READY_TO_RELEASE', 'RECEIPT_CONFIRMATION_PENDING', 'ACTIVE', 'COMPLETED', 'PAID'].includes(
				view.request.state
			)
	);
	const allowed = (action: string) =>
		view?.purchasing_actions
			? view.purchasing_actions.includes(action)
			: Boolean(view?.request.buyer_user_id && view.request.buyer_user_id === account.userID);
	const mayAccept = $derived(
		allowed('accept') &&
			!!view &&
			['SENT', 'BUYER_REVIEWING'].includes(view.request.state) &&
			view.agreement?.id &&
			/^[0-9a-f]{64}$/i.test(view.agreement.document_hash) &&
			validFeeTerms(view.request.fee_terms) &&
			!!view.request.supplier_legal_name.trim() &&
			!!view.request.buyer_legal_name.trim() &&
			!!view.request.goods_description.trim() &&
			dateLabel(view.request.due_date) !== 'Date unavailable' &&
			timeLabel(view.request.collection_at) !== 'Time unavailable'
	);
	const mayPay = $derived(view?.obligation && (exactKobo(view.obligation.outstanding_kobo) ?? 0n) > 0n);
	function intent(action: string) {
		const key = `${requestID}:${action}`;
		let result = intents.get(key);
		if (!result) {
			result = new MutationIntent(account.userID, `${root}/${action}`);
			intents.set(key, result);
		}
		return result;
	}
	const blocked = (action: string) =>
		Boolean(
			busy ||
			(uncertain && uncertain !== action) ||
			!allowed(
				(
					{
						accept: 'accept',
						decline: 'review',
						receipt: 'receive',
						mandate: 'bank',
						'payment-claims': 'payments',
						'payment-link': 'payments',
						pay: 'payments',
						disputes: 'disputes'
					} as Record<string, string>
				)[action] ?? 'read'
			)
		);
	async function openInvoice() {
		try {
			const url = await checkedJSON(`${root}/invoice`, (value) => {
				const url = new URL(text(record(value).url), location.origin);
				if (
					!['https:', 'http:'].includes(url.protocol) ||
					url.username ||
					url.password ||
					(location.protocol === 'https:' && url.protocol !== 'https:')
				)
					throw new Error('Invalid invoice link');
				return url.href;
			});
			location.assign(url);
		} catch (cause) {
			actionError = publicError(cause, 'the invoice');
		}
	}
	async function load(id = requestID) {
		const request = reads.begin();
		resource = { state: 'loading', scope: id };
		paymentResource = { state: 'loading', scope: id };
		const [sale, payments] = await Promise.all([
			readResource(
				id,
				`/api/v1/buyer/credit-requests/${encodeURIComponent(id)}`,
				saleView,
				request.signal,
				'this sale'
			),
			readResource(
				id,
				`/api/v1/buyer/credit-requests/${encodeURIComponent(id)}/payments`,
				rows('payments', paymentRow),
				request.signal,
				'payments on this sale'
			)
		]);
		if (!request.current() || requestID !== id) return;
		resource = sale;
		paymentResource = payments;
		if (sale.state === 'ready') {
			const state = sale.data.request.state;
			if (
				(uncertain === 'accept' &&
					['BUYER_ACCEPTED', 'READY_TO_RELEASE', 'ACTIVE', 'RECEIPT_CONFIRMATION_PENDING'].includes(state)) ||
				(uncertain === 'decline' && state === 'DECLINED') ||
				(uncertain === 'mandate' && sale.data.mandate)
			) {
				uncertain = '';
				actionError = '';
			}
			if (sale.data.obligation && !payAmount) {
				const kobo = exactKobo(sale.data.obligation.outstanding_kobo);
				if (kobo && kobo > 0n) payAmount = (Number(kobo) / 100).toString();
			}
			if (sale.data.mandate?.status === 'ACTIVE') {
				try {
					sessionStorage.removeItem(`kredit.bank-return.${account.userID}`);
				} catch {
					/* No stored return context is required for readiness. */
				}
			}
		}
	}
	async function perform<T>(action: string, payload: unknown, decode: Decoder<T>, success: (result: T) => void) {
		if (blocked(action)) return;
		const scope = requestID;
		busy = action;
		actionError = '';
		message = '';
		try {
			const result = await intent(action).run(payload, decode);
			if (requestID !== scope) return;
			uncertain = '';
			success(result);
			await load();
		} catch (cause) {
			if (requestID !== scope) return;
			actionError = errorText(cause, 'We could not confirm this request.');
			if (cause instanceof MutationError && cause.outcome === 'unknown') uncertain = action;
		} finally {
			busy = '';
		}
	}
	async function openConfirm(kind: 'accept' | 'decline') {
		confirming = kind;
		understood = false;
		await tick();
		document.getElementById(`confirm-${kind}`)?.focus();
	}
	async function acceptSale() {
		if (!view || !mayAccept || !understood) return;
		let nextMandate = false;
		await perform(
			'accept',
			{
				agreement_version_id: view.agreement!.id,
				agreement_hash: view.agreement!.document_hash,
				mandate_provider_id: view.mandate?.provider_id ?? ''
			},
			saleView,
			(result) => {
				message = acceptanceMessage(result.request.state);
				confirming = '';
				nextMandate = result.request.state === 'BUYER_ACCEPTED' && result.mandate?.status !== 'ACTIVE';
			}
		);
		if (nextMandate && !actionError) {
			await perform('mandate', undefined, saleView, (result) => {
				message =
					result.request.state === 'READY_TO_RELEASE' && result.mandate?.status === 'ACTIVE'
						? 'Sale accepted and bank permission is ready. The seller can arrange the goods.'
						: 'Sale accepted. Complete your bank link below so the seller can release the goods.';
			});
		}
	}
	async function authorizeBank() {
		if (!accepted) return;
		await perform('mandate', undefined, saleView, (result) => {
			message =
				result.request.state === 'READY_TO_RELEASE' && result.mandate?.status === 'ACTIVE'
					? 'Your bank permission is ready. The seller can arrange the goods.'
					: 'Bank permission is not ready yet. Complete the secure provider step below, then check the status.';
		});
	}
	function rememberReturn() {
		try {
			sessionStorage.setItem(
				`kredit.bank-return.${account.userID}`,
				JSON.stringify({ requestID, expiresAt: Date.now() + 3600000 })
			);
		} catch {
			/* The sale is still accessible from the buyer account. */
		}
	}
	async function recordReceipt(state: 'confirmed' | 'issue_raised') {
		if (state === 'issue_raised' && !receiptIssue.trim()) {
			actionError = 'Describe the delivery problem first.';
			return;
		}
		await perform(
			'receipt',
			{ state, ...(state === 'issue_raised' ? { issue_reason: receiptIssue.trim() } : {}) },
			(value) => saleView(record(value).view),
			() => {
				message =
					state === 'confirmed'
						? 'Receipt of the goods is recorded.'
						: 'Your delivery problem is recorded. The seller can review it.';
			}
		);
	}
	async function claimPayment() {
		const amount = parseNaira(claimAmount);
		if (amount <= 0 || !claimReference.trim()) {
			actionError = 'Enter the amount and transfer reference. Contact support if you cannot find the reference.';
			return;
		}
		let paidAt: string;
		try {
			paidAt = actualPaymentTime(claimPaidAt);
		} catch {
			actionError = 'Enter the actual transfer date and time in Nigerian time, not a future date.';
			return;
		}
		await perform(
			'payment-claims',
			{ amount_kobo: amount, paid_at: paidAt, transfer_reference: claimReference.trim() },
			(value) => {
				const claim = record(record(value).payment_claim);
				if (!text(claim.id)) throw new Error('Missing transfer reference');
				kobo(claim.amount_kobo);
				text(claim.state);
				return claim;
			},
			() => {
				message = 'Transfer reported. The seller must confirm receipt before your balance changes.';
				claimAmount = '';
				claimReference = '';
				claimPaidAt = '';
			}
		);
	}
	async function payNow() {
		if (!view?.obligation || !mayPay) return;
		const amount = parseNaira(payAmount);
		if (amount <= 0) {
			actionError = 'Enter a valid amount to pay.';
			return;
		}
		await perform(
			'pay',
			{ amount_kobo: amount },
			(value) => {
				const attempt = record(record(value).attempt);
				if (!text(attempt.id)) throw new Error('Missing payment reference');
				return attempt;
			},
			() => {
				message = 'Your bank payment request was sent. Check your balance below.';
				payAmount = '';
			}
		);
	}
	async function createPaymentLink() {
		await perform(
			'payment-link',
			undefined,
			(value) => {
				const result = record(value),
					raw = text(result.payment_url),
					url = new URL(raw, location.origin);
				if (
					url.username ||
					url.password ||
					!url.pathname.startsWith('/pay/') ||
					(url.origin !== location.origin && url.origin !== 'https://kredit.ng')
				)
					throw new Error('The payment link could not be verified.');
				return url.href;
			},
			(url) => {
				paymentURL = url;
				message = 'Balance link ready. This link shows the sale and remaining amount.';
			}
		);
	}
	async function openDispute(event: SubmitEvent) {
		event.preventDefault();
		const amount = parseNaira(disputeAmount);
		if (amount <= 0 || !disputeReason.trim()) {
			actionError = 'Enter the amount in question and the reason for your report.';
			return;
		}
		await perform(
			'disputes',
			{
				disputed_amount_kobo: amount,
				reason: disputeReason.trim(),
				explanation: disputeExplanation.trim(),
				collection_effect: 'CONTESTED_ONLY'
			},
			(value) => {
				const result = record(value);
				const dispute = record(result.dispute);
				if (!text(dispute.id)) throw new Error('Missing problem reference');
				text(dispute.state);
				return result;
			},
			() => {
				message = `Problem reported. ${disputeEffectCopy(disputeEffect, amount, true)}`;
				disputeAmount = '';
				disputeReason = '';
				disputeExplanation = '';
			}
		);
	}
	$effect(() => {
		const scope = requestID;
		untrack(() => {
			message = '';
			actionError = '';
			uncertain = '';
			paymentURL = '';
			receiptIssue = '';
			claimAmount = '';
			claimReference = '';
			claimPaidAt = '';
			disputeAmount = '';
			disputeReason = '';
			disputeExplanation = '';
			void load(scope);
		});
		return () => reads.cancel();
	});
</script>

<svelte:head><title>Review your sale — Kredit</title></svelte:head>
<main class="shell buyer-sale">
	<header class="task-heading">
		<div>
			<p class="eyebrow">Your credit sale</p>
			<h1>{accepted ? 'Your sale record' : 'Review this sale'}</h1>
			<p>
				{accepted
					? 'What you agreed to, what has arrived and what is left to pay.'
					: 'Check the goods, amount and payment date before agreeing.'}
			</p>
		</div>
		<a href="/legal/complaints">Get help</a>
	</header>
	<ResourceNotice {resource} label="Sale" retry={() => load()} />
	{#if actionError}<div class="action-error" role="alert">
			<p>{actionError}</p>
			<button type="button" onclick={() => load()} disabled={!!busy}>Check current record</button><a
				href="/legal/complaints">Contact support</a
			>
		</div>{/if}
	{#if message}<p class="inline-notice" role="status">{message}</p>{/if}
	{#if view}
		<SaleProgress {view} audience="buyer" />
		{#if view.request.system_acceptance_id}<p class="inline-notice" role="status">
				The waiting period after your delivery notice ended without a response. Kredit activated this sale under its
				agreed terms using a system record. This is not recorded as your receipt confirmation. You can still report a
				problem below.
			</p>{/if}
		<p class="state-label">{productLabel(view.request.state)}</p>
		<section class="terms" aria-labelledby="terms-heading">
			<h2 id="terms-heading">{accepted ? 'Agreed sale details' : 'What you are agreeing to'}</h2>
			<dl class="sale-summary">
				<div>
					<dt>Seller</dt>
					<dd>{view.request.supplier_legal_name || 'Seller name unavailable'}</dd>
				</div>
				<div>
					<dt>Customer</dt>
					<dd>{view.request.buyer_legal_name}</dd>
				</div>
				<div>
					<dt>Goods</dt>
					<dd>{view.request.goods_description}</dd>
				</div>
				<div>
					<dt>Sale amount</dt>
					<dd class="amount"><Money amountKobo={view.request.principal_kobo} /></dd>
				</div>
				<div>
					<dt>First payment date</dt>
					<dd>{dateLabel(view.request.due_date)}</dd>
				</div>
				<div>
					<dt>Bank debit may be considered from</dt>
					<dd>{timeLabel(view.request.collection_at)}</dd>
				</div>
				<div>
					<dt>Extra time</dt>
					<dd>{view.request.grace_hours} hours</dd>
				</div>
				<div>
					<dt>Payment arrangement</dt>
					<dd>
						{view.request.schedule_type === 'equal'
							? `${view.request.schedule_count} ${view.request.schedule_cadence} payments`
							: view.request.schedule_type === 'custom'
								? 'Amounts and dates below'
								: 'One payment'}
					</dd>
				</div>
			</dl>
			{#if view.request.custom_schedule_items.length}<h3>Payment schedule</h3>
				<ol>
					{#each view.request.custom_schedule_items as item, i (i)}<li>
							<Money amountKobo={item.amount_kobo} /> by {dateLabel(item.due_date)}
						</li>{/each}
				</ol>{/if}
			{#if view.request.invoice_document_id}<button type="button" onclick={openInvoice}>Open invoice</button>{/if}
			<p class="field-help">{collectionBoundary}</p>
			{#if view.agreement?.terms_version && view.agreement?.privacy_version}<p>
					Documents for this sale: <a href={`/legal/terms?version=${encodeURIComponent(view.agreement.terms_version)}`}
						>Terms</a
					>
					· <a href={`/legal/privacy?version=${encodeURIComponent(view.agreement.privacy_version)}`}>Privacy notice</a>
				</p>{/if}
			{#if view.agreement?.document_hash}<details>
					<summary>Sale reference and record details</summary>
					<p>Sale: <code>{view.request.id}</code></p>
					<p>Agreement fingerprint:</p>
					<code class="fingerprint">{view.agreement.document_hash}</code>
					<p>This identifies the recorded version of the agreement.</p>
				</details>{/if}
		</section>
		{#if ['SENT', 'BUYER_REVIEWING'].includes(view.request.state)}
			<SaleCosts {view} />
			<section class="consent-panel">
				<h2>Your decision</h2>
				<p>
					<a href={`/workspace/purchases?business_id=${encodeURIComponent(view.request.buyer_business_id)}`}
						>Review identity and business checks</a
					>
				</p>
				<p>
					If anything here is wrong, do not accept. Tell the seller to correct it first. After you accept, you set up
					how you will pay.
				</p>
				{#if !mayAccept}<p role="alert">
						The complete agreement or fees could not be verified. Refresh before accepting.
					</p>{/if}
				{#if confirming === 'accept'}<div class="confirm" role="group" aria-labelledby="confirm-accept">
						<h3 id="confirm-accept" tabindex="-1">Check before you accept</h3>
						<dl>
							<div>
								<dt>Seller</dt>
								<dd>{view.request.supplier_legal_name || 'Seller name unavailable'}</dd>
							</div>
							<div>
								<dt>Goods</dt>
								<dd>{view.request.goods_description}</dd>
							</div>
							<div>
								<dt>You agree to pay</dt>
								<dd class="amount"><Money amountKobo={view.request.principal_kobo} /></dd>
							</div>
							<div>
								<dt>First payment date</dt>
								<dd>{dateLabel(view.request.due_date)}</dd>
							</div>
							<div>
								<dt>Bank debit may be considered from</dt>
								<dd>{timeLabel(view.request.collection_at)}</dd>
							</div>
						</dl>
						<label class="agree"
							><input type="checkbox" bind:checked={understood} disabled={busy === 'accept'} />I have read the agreement
							and accept it for {view.request.buyer_legal_name}. I understand this commits the business to pay on these
							dates.</label
						>
						<div class="actions">
							<button class="primary" disabled={!understood || !mayAccept || blocked('accept')} onclick={acceptSale}
								>{busy === 'accept' ? 'Recording your decision…' : 'Yes, accept this sale'}</button
							><button
								class="secondary"
								disabled={busy === 'accept'}
								onclick={() => {
									confirming = '';
									understood = false;
								}}>Go back</button
							>
						</div>
					</div>{:else if confirming === 'decline'}<div class="confirm" role="group" aria-labelledby="confirm-decline">
						<h3 id="confirm-decline" tabindex="-1">Decline this sale?</h3>
						<p>The seller is told you declined. To trade on different terms, they will need to send a new offer.</p>
						<div class="actions">
							<button
								class="danger"
								disabled={blocked('decline')}
								onclick={() =>
									perform('decline', undefined, saleView, () => {
										message = 'You declined this sale.';
										confirming = '';
									})}>{busy === 'decline' ? 'Recording your decision…' : 'Yes, decline it'}</button
							><button class="secondary" disabled={busy === 'decline'} onclick={() => (confirming = '')}>Go back</button
							>
						</div>
					</div>{:else}<div class="actions">
						<button class="primary" disabled={!mayAccept || blocked('accept')} onclick={() => openConfirm('accept')}
							>Accept sale for <Money amountKobo={view.request.principal_kobo} /></button
						><button class="secondary" disabled={blocked('decline')} onclick={() => openConfirm('decline')}
							>Decline</button
						>
					</div>{/if}
			</section>
		{/if}
		{#if accepted && !['PAID', 'COMPLETED'].includes(view.request.state)}
			<section class="bank-panel" aria-labelledby="bank-heading">
				<h2 id="bank-heading">How you will pay</h2>
				{#if view.mandate?.status === 'ACTIVE'}<p class="permission-state">Permission active</p>
					<p>
						<a href={`/workspace/purchases/mandates?business_id=${encodeURIComponent(view.request.buyer_business_id)}`}
							>Stop or check this bank debit →</a
						>
					</p>
					{#if view.request.state === 'READY_TO_RELEASE'}<p>The seller can now arrange the goods.</p>{:else}<p>
							Permission is active. Any debit still depends on the agreed date, amount and payment checks.
						</p>{/if}
				{:else}<p>
						Link your bank so Kredit can collect the money on the due date. You can still pay earlier yourself, by card
						or transfer, from this page.
					</p>
					<p>
						{view.mandate
							? `Permission status: ${productLabel(view.mandate.status)}`
							: 'No bank permission is attached yet.'}
					</p>
					{#if bankURL}<p>Review your bank account, permission limit and duration before completing authorization.</p>
						<a class="primary" href={bankURL} rel="noreferrer noopener" onclick={rememberReturn}
							>Continue to bank authorization <span aria-hidden="true">↗</span></a
						>
						<p class="field-help">
							Returning from the provider is not confirmation. Use “Check permission status” after completing that step.
						</p>
					{:else if !view.mandate || ['CANCELLED', 'EXPIRED', 'FAILED'].includes(view.mandate.status)}<button
							class="primary"
							disabled={blocked('mandate')}
							onclick={authorizeBank}
							>{busy === 'mandate' ? 'Preparing secure permission…' : 'Set up bank permission'}</button
						>
					{:else}<p>
							The provider link is not available. Check the status or contact support; do not create another permission
							request blindly.
						</p>{/if}
					<button class="secondary" type="button" disabled={!!busy} onclick={() => load()}
						>Check permission status</button
					>
				{/if}
				<p class="field-help">
					Do not share your PIN, bank password or sign-in code with the seller or Kredit support.
				</p>
			</section>
		{/if}
		{#if view.request.state === 'RECEIPT_CONFIRMATION_PENDING'}<section class="delivery-panel">
				<h2>Did you receive all the goods?</h2>
				<p>Check the quantity and condition against this sale.</p>
				<button class="primary" disabled={blocked('receipt')} onclick={() => recordReceipt('confirmed')}
					>Yes, I received all the goods</button
				><label
					>Report a delivery problem<textarea
						bind:value={receiptIssue}
						rows="3"
						maxlength="2000"
						placeholder="For example: 5 cartons were missing"
						disabled={!!busy}
					></textarea></label
				><button
					class="secondary"
					disabled={blocked('receipt') || !receiptIssue.trim()}
					onclick={() => recordReceipt('issue_raised')}>Report delivery problem</button
				>
			</section>{/if}
		{#if view.obligation}
			<section class="payments-panel">
				<div class="section-heading">
					<h2>Payments on this sale</h2>
					<a href={`/workspace/purchases/obligations/${encodeURIComponent(view.obligation.id)}`}>View schedule</a>
				</div>
				<p class="balance-label">Left to pay</p>
				<p class="outstanding"><Money amountKobo={view.obligation.outstanding_kobo} /></p>
				<ResourceNotice resource={paymentResource} label="Payments" retry={() => load()} />
				{#if paymentResource.state === 'ready'}{#if !paymentResource.data.length}<p>
							No confirmed payments are recorded on this sale.
						</p>{:else}<ul class="payment-list">
							{#each paymentResource.data as payment (payment.id)}<li>
									<strong><Money amountKobo={payment.amount_kobo} /></strong><span
										>{productLabel(payment.state)} · {productLabel(payment.source_type)}</span
									>
								</li>{/each}
						</ul>{/if}{/if}
				<a
					href={`/api/v1/buyer/credit-requests/${encodeURIComponent(requestID)}/agreement-document`}
					target="_blank"
					rel="noreferrer">Print or save the agreement</a
				>
			</section>
			{#if mayPay}<section class="payment-options">
					<h2>Your balance and payments</h2>
					{#if view.mandate?.status === 'ACTIVE'}
						<p>
							Pay early or on time straight from your linked bank account (full or part payment). No 1% overdue fee when
							you pay before the due date.
						</p>
						<label>Amount to pay (₦)<input bind:value={payAmount} inputmode="decimal" disabled={!!busy} /></label>
						<p class="field-help">Minimum part payment is ₦5,000 unless clearing a smaller final balance.</p>
						<button class="primary" disabled={blocked('pay')} onclick={payNow}
							>{busy === 'pay' ? 'Processing bank payment…' : 'Pay now from linked bank'}</button
						>
					{:else}
						<p>View the remaining balance, or report a transfer you have already made.</p>
					{/if}
					<button class="secondary" disabled={blocked('payment-link')} onclick={createPaymentLink}
						>Get balance link</button
					>{#if paymentURL}<a href={paymentURL}>Open balance link</a>{/if}
					<details>
						<summary>Already paid by bank transfer?</summary>
						<p>
							A transfer report is not a payment confirmation. Your balance changes only after the money is verified.
						</p>
						<label>Amount transferred (₦)<input bind:value={claimAmount} inputmode="decimal" disabled={!!busy} /></label
						><label
							>When did you transfer it? (Nigerian time)<input
								type="datetime-local"
								bind:value={claimPaidAt}
								disabled={!!busy}
								required
							/></label
						><label>Transfer reference<input bind:value={claimReference} maxlength="256" disabled={!!busy} /></label>
						<p class="field-help">
							Find this on your bank receipt. Contact support if the reference is unavailable, or a different person
							sent the payment and you need help matching it.
						</p>
						<button class="secondary" disabled={blocked('payment-claims')} onclick={claimPayment}
							>Report my transfer</button
						>
					</details>
				</section>{/if}
			<details class="dispute-panel">
				<summary>Report a problem with this sale</summary>
				<p>Your report and its outcome stay with the sale.</p>
				<form onsubmit={openDispute}>
					<label
						>Amount in question (₦)<input
							bind:value={disputeAmount}
							inputmode="decimal"
							required
							disabled={!!busy}
						/></label
					><label
						>What went wrong?<input
							bind:value={disputeReason}
							maxlength="200"
							placeholder="For example: 5 cartons were missing"
							required
							disabled={!!busy}
						/></label
					><label
						>Details<textarea bind:value={disputeExplanation} maxlength="5000" rows="4" disabled={!!busy}
						></textarea></label
					><label
						>What should happen to new bank debits?<select bind:value={disputeEffect} disabled={!!busy}
							><option value="CONTESTED_ONLY">Hold the amount in question</option></select
						></label
					>
					<p class="inline-notice">
						{disputeEffectCopy(disputeEffect, parseNaira(disputeAmount) > 0 ? parseNaira(disputeAmount) : undefined)}
					</p>
					<button class="primary" disabled={blocked('disputes')}>Report problem</button>
				</form>
			</details>
		{/if}
	{/if}
</main>

<style>
	.confirm {
		display: grid;
		gap: 1rem;
		padding: 1.1rem 1.2rem;
		border: 1px solid var(--color-primary);
		background: var(--color-background);
	}
	.confirm h3 {
		margin: 0;
		font-size: 1.1rem;
	}
	.confirm p {
		margin: 0;
	}
	.confirm dl {
		display: grid;
		gap: 0.6rem;
		margin: 0;
	}
	.confirm dl div {
		display: flex;
		justify-content: space-between;
		gap: 1rem;
	}
	.confirm dt {
		color: var(--color-muted);
	}
	.confirm dd {
		margin: 0;
		font-weight: 650;
		text-align: right;
	}
	.confirm .danger {
		border: 1px solid var(--color-overdue);
		background: transparent;
		color: var(--color-overdue);
		font-weight: 650;
	}
	.agree {
		font-weight: 400;
		display: grid;
		grid-template-columns: auto 1fr;
		gap: 0.7rem;
		align-items: start;
		line-height: 1.5;
	}
	.agree input {
		width: 1.25rem;
		height: 1.25rem;
		min-height: 0;
		margin-top: 0.15rem;
	}
	.buyer-sale {
		max-width: 48rem;
		padding-bottom: 3rem;
	}
	.task-heading,
	.section-heading {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 1rem;
		margin: 1rem 0 1.5rem;
	}
	.task-heading h1 {
		font-size: 2rem;
		line-height: 1.2;
		margin: 0.35rem 0;
	}
	.task-heading p {
		color: var(--color-muted);
		line-height: 1.6;
	}
	.task-heading > a {
		white-space: nowrap;
	}
	.buyer-sale a {
		color: var(--color-primary);
	}
	.buyer-sale a.primary {
		color: var(--color-on-primary);
	}
	.buyer-sale h2 {
		font-size: 1.25rem;
		margin: 0 0 1rem;
		line-height: 1.3;
	}
	.buyer-sale h3 {
		font-size: 1.05rem;
	}
	.buyer-sale p,
	.buyer-sale li {
		line-height: 1.6;
	}
	.terms,
	.consent-panel,
	.bank-panel,
	.delivery-panel,
	.payments-panel,
	.payment-options,
	.dispute-panel {
		border: 1px solid var(--color-border);
		background: var(--color-surface);
		border-radius: 0.6rem;
		padding: clamp(1rem, 4vw, 1.5rem);
		margin: 1.25rem 0;
	}
	.consent-panel,
	.bank-panel {
		border-top: 3px solid var(--color-primary);
	}
	.state-label {
		display: inline-block;
		background: var(--color-background);
		color: var(--color-primary);
		padding: 0.35rem 0.75rem;
		border-radius: 0.3rem;
		font-size: 0.9rem;
		font-weight: 650;
		margin: 0;
	}
	.sale-summary {
		display: grid;
		gap: 0.8rem;
		margin: 0;
	}
	.sale-summary > div {
		display: grid;
		grid-template-columns: 1fr 1.4fr;
		gap: 1rem;
		padding-bottom: 0.8rem;
		border-bottom: 1px solid var(--color-border);
	}
	.sale-summary dt {
		color: var(--color-muted);
		line-height: 1.5;
	}
	.sale-summary dd {
		margin: 0;
		overflow-wrap: anywhere;
		line-height: 1.5;
		font-weight: 600;
	}
	.sale-summary .amount {
		font-size: 1.7rem;
		font-variant-numeric: tabular-nums;
	}
	.field-help {
		font-size: 0.9rem;
		color: var(--color-muted);
		line-height: 1.6;
	}
	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
	}
	.primary,
	.secondary {
		min-height: 3rem;
		padding: 0.75rem 1rem;
		border-radius: 0.35rem;
		font: inherit;
		line-height: 1.5;
		cursor: pointer;
	}
	.secondary {
		border: 1px solid var(--color-border);
		background: transparent;
		color: var(--color-foreground);
	}
	.bank-panel > .secondary {
		display: block;
		margin-top: 1rem;
	}
	.permission-state {
		color: var(--color-positive);
		font-weight: 750;
	}
	.buyer-sale label {
		display: grid;
		gap: 0.5rem;
		margin: 1rem 0;
		font-weight: 650;
	}
	.buyer-sale input,
	.buyer-sale textarea,
	.buyer-sale select {
		box-sizing: border-box;
		width: 100%;
		padding: 0.75rem;
		border: 1px solid var(--color-border);
		border-radius: 0.35rem;
		background: var(--color-surface);
		font: inherit;
	}
	.buyer-sale summary {
		display: flex;
		align-items: center;
		min-height: 2.75rem;
		cursor: pointer;
		font-weight: 700;
		line-height: 1.5;
	}
	.buyer-sale summary::after {
		content: '+';
		margin-left: auto;
		padding-left: 1rem;
	}
	.buyer-sale details[open] > summary::after {
		content: '−';
	}
	.fingerprint {
		display: block;
		overflow-wrap: anywhere;
		white-space: normal;
	}
	.inline-notice {
		background: var(--color-background);
		border-left: 3px solid var(--color-primary);
		padding: 1rem;
		line-height: 1.6;
	}
	.action-error {
		padding: 1rem;
		border: 1px solid var(--color-warning);
		border-radius: 0.4rem;
		background: var(--color-background);
		color: var(--color-warning);
	}
	.action-error button {
		border: 1px solid currentColor;
		background: transparent;
		padding: 0.6rem 0.8rem;
		color: inherit;
	}
	.action-error a {
		display: inline-block;
		margin: 0.5rem;
	}
	.balance-label {
		color: var(--color-muted);
		margin-bottom: 0.25rem;
	}
	.outstanding {
		font-size: 2rem;
		font-weight: 750;
		margin: 0.25rem 0 1rem;
		font-variant-numeric: tabular-nums;
	}
	.payment-list {
		list-style: none;
		padding: 0;
	}
	.payment-list li {
		display: flex;
		justify-content: space-between;
		flex-wrap: wrap;
		gap: 0.5rem;
		border-bottom: 1px solid var(--color-border);
		padding: 0.8rem 0;
	}
	.payment-list span {
		font-size: 0.9rem;
		color: var(--color-muted);
	}
	@media (max-width: 560px) {
		.sale-summary > div {
			grid-template-columns: 1fr;
			gap: 0.3rem;
		}
		.task-heading {
			flex-wrap: wrap;
		}
		.actions > * {
			width: 100%;
		}
		.section-heading {
			flex-wrap: wrap;
		}
	}
</style>
