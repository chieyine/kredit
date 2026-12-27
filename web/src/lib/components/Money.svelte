<script lang="ts">
	import { exactKobo, formatKobo, type KoboValue } from '$lib/money';
	let {
		amountKobo = null,
		currency = 'NGN',
		abbreviated = false
	} = $props<{ amountKobo?: KoboValue; currency?: string; abbreviated?: boolean }>();
	const full = $derived(formatKobo(amountKobo, currency));
	const amount = $derived(exactKobo(amountKobo));
	const sign = $derived(amount !== null && amount < 0n ? '-' : '');
	const absAmount = $derived(amount !== null && amount < 0n ? -amount : amount);
	const compact = $derived(
		absAmount === null
			? full
			: new Intl.NumberFormat('en-NG', { notation: 'compact', maximumFractionDigits: 1 }).format(absAmount / 100n)
	);
</script>

<span title={full}
	>{abbreviated && amount !== null ? `${sign}${currency === 'NGN' ? '₦' : currency + ' '}${compact}` : full}</span
>
