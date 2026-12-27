<script lang="ts">
	import { isPersonalSalesEnabled } from '$lib/capabilities.svelte';
</script>

<footer class="site-footer">
	<div class="shell footer-grid">
		<div>
			<a class="wordmark" href="/"><span>K</span><b>Kredit</b></a>
			<p>Records for goods sold on credit in Nigeria, from the factory to the shop counter.</p>
		</div>
		<div>
			<strong>Who it is for</strong><a href="/manufacturers">Manufacturers</a><a href="/distributors">Distributors</a><a
				href="/retailers">Retailers</a
			>{#if isPersonalSalesEnabled()}<a href="/consumers">Consumers</a>{/if}
		</div>
		<div>
			<strong>Kredit</strong><a href="/how-it-works">How it works</a><a href="/demo">Try the demo</a><a href="/pricing"
				>Pricing</a
			><a href="/faq">Common questions</a><a href="/blog">Guides</a><a href="/glossary">Glossary</a>
		</div>
		<div>
			<strong>Help</strong><a href="/start">Sign in</a><a href="/contact">Contact and support</a><a href="/security"
				>Account safety</a
			><a href="/legal/privacy">Privacy</a><a href="/legal/terms">Terms</a><a href="/legal/complaints">Complaints</a>
		</div>
	</div>
	<div class="shell footer-bottom">
		<span>© {new Date().getFullYear()} Kredit</span><span
			>Kredit does not lend money. Sellers give the credit; Kredit keeps the record.</span
		>
	</div>
</footer>
