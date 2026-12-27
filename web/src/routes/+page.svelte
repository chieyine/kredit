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
		<h2 id="network-heading">Built for how Nigerian trade actually moves.</h2>
		<p class="network-lede">
			Factories supply distributors on credit. Distributors supply market shops. Shops sell to regular customers. Kredit
			keeps every link in the chain clean, without letting anyone see another person’s buyers.
		</p>
		<NetworkChain />
	</section>

	<section class="network-section" aria-labelledby="simple-heading">
		<h2 id="simple-heading">What happens on every sale.</h2>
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
		<h2>Your buyer list stays yours.</h2>
		<p>
			Even if a supplier brought you onto Kredit, they can never see who you sell to or what profit you make. Only you
			and the buyer on that sale can open it.
		</p>
		<div class="network-actions">
			<a href="/security">How we keep accounts safe</a><a href="/pricing">See pricing</a>
		</div>
	</section>

	<section class="network-cta">
		<div>
			<h2>Start with just one customer.</h2>
			<p>Set up your business in minutes, or open the link your supplier sent you.</p>
		</div>
		<a class="primary" href="/signin?next=%2Fstart">Get started <span aria-hidden="true">→</span></a>
	</section>
</main>
