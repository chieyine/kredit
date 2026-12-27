<script lang="ts">
	import NetworkChain from '$lib/components/NetworkChain.svelte';
	import { tradeSteps } from '$lib/network-content';
</script>

<main class="network-page shell">
	<header class="network-hero">
		<h1><span class="line">From factory gate</span> <span class="line">to neighbourhood shop.</span></h1>
		<p class="network-lede">
			Test it with one customer you already trust. Agree on the price and due dates, attach the waybill when goods move,
			and follow every naira until the balance clears.
		</p>
		<div class="network-actions">
			<a class="primary" href="/demo">Try the demo <span aria-hidden="true">→</span></a><a href="/signin?next=%2Fstart"
				>Get started</a
			>
		</div>
	</header>
	<NetworkChain />
	<section class="network-section">
		<h2>The same four steps for every sale.</h2>
		<ol class="steps">
			{#each tradeSteps as [title, body], index (index)}
				<li>
					<div>
						<h3>{title}</h3>
						<span>{body}</span>
					</div>
				</li>
			{/each}
		</ol>
	</section>
	<section class="network-section">
		<h2>One account whether you buy or sell.</h2>
		<div class="network-cards">
			<article>
				<h3>Manufacturers</h3>
				<p>Give each distributor a clear credit limit and lock in their bank mandate before loading the truck.</p>
			</article>
			<article>
				<h3>Distributors</h3>
				<p>Keep factory invoices and market shop balances in separate books inside one account.</p>
			</article>
			<article>
				<h3>Retailers</h3>
				<p>Track stock taken on credit and send regular customers a WhatsApp link when they pay in parts.</p>
			</article>
		</div>
	</section>
	<section class="network-note">
		<h2>Every sale has its own balance.</h2>
		<p>
			What your customers owe you and what you owe your suppliers are kept in separate books. Nothing is netted off
			between them, no limit is shared, and repayment is never guaranteed. Kredit can only request a payment from a
			customer’s bank with that customer’s permission, and only after the payment checks pass.
		</p>
	</section>
	<section class="network-section">
		<h2>When something goes wrong.</h2>
		<div class="network-cards">
			<article>
				<h3>Some goods were missing</h3>
				<p>
					Report the shortage on that sale and attach any proof you have. While it is being reviewed, you can see the
					amount in question and whether collection has been paused.
				</p>
			</article>
			<article>
				<h3>The customer paid you directly</h3>
				<p>
					Your customer records the transfer. You check that the money has actually arrived, then confirm it. Only then
					does the balance go down.
				</p>
			</article>
			<article>
				<h3>A payment is late</h3>
				<p>
					Reminders go out first, then the grace days you agreed run out. If there is a valid bank permission, Kredit
					can request the payment from your customer’s bank. That request can still fail.
				</p>
			</article>
		</div>
	</section>
	<section class="network-cta">
		<div>
			<h2>Start with one customer.</h2>
			<p>Get one account working well before you bring the rest on.</p>
		</div>
		<a class="primary" href="/signin?next=%2Fstart">Open Kredit <span aria-hidden="true">→</span></a>
	</section>
</main>
