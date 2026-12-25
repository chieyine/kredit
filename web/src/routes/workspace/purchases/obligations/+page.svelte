<script lang="ts">
	import { saleView } from '$lib/records';
	import { exactKobo, type KoboValue } from '$lib/money';
	import { buyerEndpoint } from '$lib/buyer-navigation';
	import WorkspacePage from '$lib/components/WorkspacePage.svelte';

	// Every row opens the credit's own page: accept it, set up payment, pay, or report a transfer there.
	type PurchaseView = {
		request?: {
			id?: string;
			state?: string;
			supplier_legal_name?: string;
			supplier_trading_name?: string;
			goods_description?: string;
			due_date?: string;
			principal_kobo?: KoboValue;
		};
		obligation?: { id?: string; payment_status?: string; outstanding_kobo?: KoboValue } | null;
	};
	const offers = ['SENT', 'BUYER_REVIEWING'];
	const ended = ['CANCELLED', 'DECLINED', 'EXPIRED', 'DRAFT'];
	// A sale's request stays ACTIVE after full payment; only the obligation says
	// what is left. An amount we cannot read stays listed rather than vanishing.
	const owed = (view: PurchaseView) =>
		view.obligation ? exactKobo(view.obligation.outstanding_kobo) !== 0n : !ended.includes(view.request?.state ?? '');
	const waiting = (view: PurchaseView) => offers.includes(view.request?.state ?? '');
	const creditHref = (view: PurchaseView) =>
		view.request?.id ? `/workspace/purchases/orders/${encodeURIComponent(view.request.id)}` : '';
</script>

<WorkspacePage
	decodeRow={saleView}
	eyebrow=""
	title="What I owe"
	description="Each supplier, what you took, how much is left and when to pay."
	endpoint={buyerEndpoint('/api/v1/buyer/credit-requests')}
	collectionKey="requests"
	emptyTitle="You owe nothing right now"
	emptyCopy="When a supplier gives you goods on credit, it shows here for you to accept."
	searchPlaceholder="Supplier or goods"
	keep={owed}
	rowTitle={(view) => view.request?.supplier_trading_name || view.request?.supplier_legal_name || 'Supplier'}
	rowDetail={(view) =>
		[
			view.request?.goods_description,
			waiting(view)
				? 'Offer, not owed yet. Waiting for you to accept'
				: view.obligation
					? ''
					: 'Not owed yet. It starts when you confirm the goods arrived'
		]
			.filter(Boolean)
			.join(' · ')}
	rowStatus={(view) => view.obligation?.payment_status ?? view.request?.state ?? ''}
	rowAmount={(view) => view.obligation?.outstanding_kobo ?? view.request?.principal_kobo ?? null}
	rowAmountLabel={(view: PurchaseView) => (view.obligation ? 'Left to pay' : 'Amount offered')}
	rowHref={creditHref}
/>
