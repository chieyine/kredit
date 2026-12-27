<script lang="ts">
	import NetworkChain from '$lib/components/NetworkChain.svelte';
	import { tradeSteps } from '$lib/network-content';
</script>

<main class="network-page shell">
	<header class="network-hero">
		<h1><span class="line">From factory warehouse</span> <span class="line">to market shop.</span></h1>
		<p class="network-lede">
			Start with one customer you already know. Put the price and payment dates down, upload the waybill when the goods
			move, and track every naira until the balance finishes.
		</p>
		<div class="network-actions">
			<a class="primary" href="/demo">Try the demo <span aria-hidden="true">→</span></a><a href="/signin?next=%2Fstart"
				>Get started</a
			>
		</div>
	</header>
	<NetworkChain />
	<section class="network-section">
		<h2>Four steps for every sale.</h2>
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
		<h2>One account for buying and selling.</h2>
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
		<h2>Every sale stands on its own.</h2>
		<p>
			What your customers owe you and what you owe your suppliers stay in separate books. We do not use one to pay the
			other, and we cannot guarantee that a buyer will have money in their account. Kredit only asks a customer’s bank
			for payment if that customer already approved it.
		</p>
	</section>
	<section class="network-section">
		<h2>When a problem comes up.</h2>
		<div class="network-cards">
			<article>
				<h3>Goods arrived short or damaged</h3>
				<p>
					Mark the missing or spoilt cartons on that sale and add a photo or note. While you and the seller sort it out,
					only that disputed amount is paused.
				</p>
			</article>
			<article>
				<h3>The customer paid you directly</h3>
				<p>
					Your customer marks that they have transferred. You check your bank alert to be sure the money entered, then
					confirm it. Once you confirm, the balance drops.
				</p>
			</article>
			<article>
				<h3>A payment is late</h3>
				<p>
					We send reminders first. Once the extra days you agreed pass, Kredit can debit the customer’s bank if they
					already set up a mandate. If there is no money in the account, the debit will still fail.
				</p>
			</article>
		</div>
	</section>
	<section class="network-cta">
		<div>
			<h2>Start with one customer.</h2>
			<p>Test it with one person first before bringing the rest of your buyers.</p>
		</div>
		<a class="primary" href="/signin?next=%2Fstart">Open Kredit <span aria-hidden="true">→</span></a>
	</section>
</main>
