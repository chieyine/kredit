<script lang="ts">
	import AuthGate from '$lib/components/AuthGate.svelte';
	import PortalNav from '$lib/components/PortalNav.svelte';
	import { signOut } from '$lib/api/client';
	import { isPersonalSalesEnabled } from '$lib/capabilities.svelte';
	import { workspacePrimary, workspaceMore } from '$lib/workspace-navigation';
	let { children } = $props();
	const links = $derived([
		['Account settings', '/account'],
		['Business workspace', '/workspace/today'],
		...(isPersonalSalesEnabled() ? [['Personal purchases', '/personal/purchases']] : [])
	] as [string, string][]);
</script>

<AuthGate area="account settings">
	<PortalNav
		label="Your account"
		homeHref="/workspace/today"
		{links}
		mobilePrimary={workspacePrimary}
		mobileMore={workspaceMore}
		onsignout={signOut}
	/>
	{@render children()}
</AuthGate>
