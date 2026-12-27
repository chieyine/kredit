<script lang="ts">
	import { page } from '$app/state';
	import { signOut } from '$lib/api/client';
	import AuthGate from '$lib/components/AuthGate.svelte';
	import PortalNav from '$lib/components/PortalNav.svelte';
	import ConnectivityBanner from '$lib/components/ConnectivityBanner.svelte';
	import BankReturnNotice from '$lib/components/BankReturnNotice.svelte';
	import { workspaceLinks, workspacePrimary, workspaceMore, workspaceHref } from '$lib/workspace-navigation';
	let { children } = $props();
	const contentKey = $derived(
		page.url.pathname.startsWith('/workspace/purchases') ? '/workspace/purchases' : page.url.pathname + page.url.search
	);
	const links = $derived(
		workspaceLinks.map(([label, href]) => [label, workspaceHref(href, page.url)] as [string, string])
	);
	const primary = $derived(
		workspacePrimary.map(
			([label, href, icon]) => [label, workspaceHref(href, page.url), icon] as [string, string, string]
		)
	);
	const more = $derived(
		workspaceMore.map(
			([label, href, group]) => [label, workspaceHref(href, page.url), group] as [string, string, string]
		)
	);
</script>

<svelte:head><title>Kredit</title></svelte:head>
<!-- The account check stays in place between pages, so moving around never hides
the workspace behind "Checking your account". Purchases watches its own address. -->
<AuthGate area="business workspace">
	<div class="workspace-shell">
		<ConnectivityBanner />
		{#key page.url.pathname}
			<PortalNav
				label="Your business"
				homeHref={workspaceHref('/workspace/today', page.url)}
				{links}
				mobilePrimary={primary}
				mobileMore={more}
				onsignout={signOut}
			/>
		{/key}
		<div class="portal-content">
			{#key page.url.pathname}<BankReturnNotice />{/key}{#key contentKey}{@render children()}{/key}
		</div>
	</div>
</AuthGate>

<style>
	.workspace-shell {
		min-height: 100svh;
	}
	@media (max-width: 760px) {
		.portal-content {
			padding-bottom: 5.5rem;
		}
	}
</style>
