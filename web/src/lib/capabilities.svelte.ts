let personalSales = $state(false);
let pending: Promise<boolean> | null = null;

export function awaitPersonalSalesEnabled(): Promise<boolean> {
	if (typeof window === 'undefined') return Promise.resolve(false);
	if (!pending) {
		pending = fetch('/api/v1/platform/capabilities', { credentials: 'same-origin' })
			.then((res) => (res.ok ? res.json() : null))
			.then((data: { features?: { personal_sales?: boolean } } | null) => {
				if (data?.features && typeof data.features.personal_sales === 'boolean') {
					personalSales = data.features.personal_sales;
				}
				return personalSales;
			})
			.catch(() => personalSales);
	}
	return pending;
}

export function isPersonalSalesEnabled(): boolean {
	void awaitPersonalSalesEnabled();
	return personalSales;
}
