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
			<p class="network-caption">Opens in your phone browser. Nothing to download.</p>
		</div>
		<TradeRecord />
	</section>

	<section class="network-section" aria-labelledby="network-heading">
		<h2 id="network-heading">From the factory to the shop.</h2>
		<p class="network-lede">
			A factory invites its distributors. A distributor invites its shops. Everyone keeps their own credit book clean,
			and nobody sees another person’s customers.
		</p>
		<NetworkChain />
	</section>

	<section class="network-section" aria-labelledby="simple-heading">
		<h2 id="simple-heading">How it works.</h2>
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
		<h2>Your customers stay private.</h2>
		<p>Your supplier never sees who you sell to or how much you make. Only you and your buyer can open your sale.</p>
		<div class="network-actions">
			<a href="/security">Account safety</a><a href="/pricing">Pricing</a>
		</div>
	</section>

	<section class="network-cta">
		<div>
			<h2>Start with one customer.</h2>
			<p>Open your business account in minutes, or accept a supplier link.</p>
		</div>
		<a class="primary" href="/signin?next=%2Fstart">Get started <span aria-hidden="true">→</span></a>
	</section>
</main>
