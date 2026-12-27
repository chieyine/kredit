<script lang="ts">
	import NetworkChain from '$lib/components/NetworkChain.svelte';
	import TradeRecord from '$lib/components/TradeRecord.svelte';
	import { tradeSteps } from '$lib/network-content';
	let { data } = $props();
</script>

<main class="network-page shell">
	<section class="network-hero home-hero" aria-labelledby="home-title">
		<div class="hero-copy">
			<h1 id="home-title">
				<span class="line">{data.copy.title}</span>
				<em class="line">{data.copy.accent}</em>
			</h1>
			<p class="network-lede">{data.copy.introduction}</p>
			<div class="network-actions">
				<a class="primary" href="/signin?next=%2Fstart">Get started <span aria-hidden="true">→</span></a>
				<a href="/demo">Try the demo</a>
			</div>
			<p class="network-caption">Works in any phone browser. No app to install.</p>
		</div>
		<TradeRecord />
	</section>

	<section class="network-section" aria-labelledby="network-heading">
		<h2 id="network-heading">Made for how we buy and sell in Nigeria.</h2>
		<p class="network-lede">
			Factories give stock to distributors on credit. Distributors supply shops in the market. Shops sell to their
			regular customers. Kredit keeps every step clear, and nobody can see your own buyers.
		</p>
		<NetworkChain />
	</section>

	<section class="network-section" aria-labelledby="simple-heading">
		<h2 id="simple-heading">How one sale works.</h2>
		<ol class="steps">
			{#each tradeSteps as [title, body], i (i)}
				<li>
					<div>
						<h3>{title}</h3>
						<span>{body}</span>
					</div>
				</li>
			{/each}
		</ol>
		<a class="network-text-link" href="/how-it-works">See the whole process <span aria-hidden="true">→</span></a>
	</section>

	<section class="network-note">
		<h2>Nobody sees your customers.</h2>
		<p>
			Even if your supplier invited you, they can never see who you sell to or how much profit you put on top. Only you
			and your buyer can see that sale.
		</p>
		<div class="network-actions">
			<a href="/security">How we keep accounts safe</a><a href="/pricing">See pricing</a>
		</div>
	</section>

	<section class="network-cta">
		<div>
			<h2>Try it with one customer first.</h2>
			<p>Open your account in a few minutes, or just tap the link your supplier sent you.</p>
		</div>
		<a class="primary" href="/signin?next=%2Fstart">Get started <span aria-hidden="true">→</span></a>
	</section>
</main>
