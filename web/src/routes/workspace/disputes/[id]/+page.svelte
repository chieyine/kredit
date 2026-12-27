<script lang="ts">
	import { page } from '$app/state';
	import DisputeDetail from '$lib/components/DisputeDetail.svelte';
	import { checkedJSON, publicError, rows } from '$lib/api/reliable';
	import { organization } from '$lib/records';
	// A link from a notice or a bookmark may not name the business. Fall back to
	// the account's first business, as the sale page does, rather than refusing.
	const requested = $derived(page.url.searchParams.get('organization') ?? '');
	let fallback = $state(''),
		error = $state(''),
		loading = $state(false),
		attempt = $state(0);
	const organizationID = $derived(requested || fallback);
	function retry() {
		error = '';
		attempt += 1;
	}
	$effect(() => {
		void attempt;
		if (requested || fallback) return;
		const controller = new AbortController();
		loading = true;
		checkedJSON('/api/v1/organizations', rows('organizations', organization), { signal: controller.signal })
			.then((items) => {
				if (controller.signal.aborted) return;
				fallback = items[0]?.id ?? '';
				if (!fallback) error = 'Add your business first, then open this problem.';
			})
			.catch((cause) => {
				if (!controller.signal.aborted) error = publicError(cause, 'your business');
			})
			.finally(() => {
				if (!controller.signal.aborted) loading = false;
			});
		return () => controller.abort();
	});
</script>

<svelte:head><title>Problem details — Kredit</title></svelte:head>
<main class="shell workspace">
	<p class="eyebrow">Reported problem</p>
	<h1>A problem your customer reported</h1>
	<p class="lede">
		Add your side and any proof below. If the customer is right, reduce what they owe with a credit note from the sale’s
		“Deliveries and credit notes” page. Kredit support reviews the problem and records the decision.
	</p>
	{#if organizationID}<DisputeDetail
			endpoint={`/api/v1/organizations/${encodeURIComponent(organizationID)}/disputes/${encodeURIComponent(page.params.id ?? '')}`}
			backHref={`/workspace/today?organization=${encodeURIComponent(organizationID)}`}
		/>{:else if loading}<p role="status">Opening this problem…</p>{:else if error}<p class="error" role="alert">
			{error} <button type="button" onclick={retry}>Try again</button>
		</p>{/if}
</main>
