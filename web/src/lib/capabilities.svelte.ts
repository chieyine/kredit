let personalSales = $state(false);
let loaded = false;

export function loadPlatformCapabilities(): void {
	if (loaded || typeof window === 'undefined') return;
	loaded = true;
	void fetch('/api/v1/platform/capabilities', { credentials: 'same-origin' })
		.then((res) => (res.ok ? res.json() : null))
		.then((data: { features?: { personal_sales?: boolean } } | null) => {
			if (data?.features && typeof data.features.personal_sales === 'boolean') {
				personalSales = data.features.personal_sales;
			}
		})
		.catch(() => {});
}

export function isPersonalSalesEnabled(): boolean {
	loadPlatformCapabilities();
	return personalSales;
}
