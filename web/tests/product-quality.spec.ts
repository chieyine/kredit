import { expect, test } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';

const publicRoutes = [
	'/',
	'/demo',
	'/how-it-works',
	'/manufacturers',
	'/distributors',
	'/pricing',
	'/security',
	'/faq',
	'/glossary',
	'/blog',
	'/legal/complaints'
];

test('public navigation is clear, complete and closes after a mobile choice', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto('/');
	const menu = page.locator('.site-menu-disclosure');
	await menu.locator('summary').click();
	await expect(menu).toHaveAttribute('open', '');
	await menu.getByRole('link', { name: 'Selling to individuals' }).click();
	await expect(page).toHaveURL(/\/consumers$/);
	await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
	await expect(page.locator('.site-menu-disclosure')).not.toHaveAttribute('open', '');
	const footer = page.locator('footer.site-footer');
	await expect(footer.getByRole('link', { name: 'Consumers' })).toBeVisible();
	await expect(footer.getByRole('link', { name: 'Account safety' })).toBeVisible();
});

test('homepage shows a whole sale on credit and the full business-to-consumer network', async ({ page }) => {
	await page.goto('/');
	const record = page.getByRole('figure', { name: 'An example sale record' });
	await expect(record).toContainText('Example sale');
	await expect(record).toContainText('Terms accepted by both sides');
	await expect(record).toContainText('Settled');
	await expect(page.getByLabel('From manufacturer to consumer')).toContainText('Manufacturers');
	await expect(page.getByLabel('From manufacturer to consumer')).toContainText('Consumers');
	await expect(page.getByRole('heading', { name: 'Your customers stay yours.' })).toBeVisible();
});

test('the sale form preserves authentication and the intended destination', async ({ request }) => {
	for (const path of ['/workspace/give?customer=u1&goods=Rice&amount=100000', '/workspace/give?kind=person']) {
		const response = await request.get(path, { maxRedirects: 0 });
		expect(response.status()).toBe(303);
		const location = new URL(response.headers().location, 'http://127.0.0.1:5173');
		expect(location.pathname).toBe('/signin');
		expect(location.searchParams.get('next')).toBe(path);
		expect(response.headers()['cache-control']).toContain('no-store');
	}
});

test('every indexable page has complete, unique search and social metadata', async ({ page }) => {
	test.setTimeout(180_000);
	const titles = new Set<string>();
	const descriptions = new Set<string>();
	for (const path of publicRoutes) {
		const response = await page.goto(path);
		expect(response?.status(), path).toBe(200);
		await expect(page.locator('h1'), `${path} h1`).toHaveCount(1);
		const title = await page.title();
		const description = await page.locator('meta[name="description"]').getAttribute('content');
		expect(title.length, `${path} title length`).toBeGreaterThan(20);
		expect(description?.length ?? 0, `${path} description length`).toBeGreaterThan(70);
		expect(titles.has(title), `${path} unique title`).toBe(false);
		expect(descriptions.has(description ?? ''), `${path} unique description`).toBe(false);
		titles.add(title);
		descriptions.add(description ?? '');
		await expect(page.locator('meta[name="description"]')).toHaveCount(1);
		await expect(page.locator('link[rel="canonical"]')).toHaveAttribute('href', `https://kredit.ng${path}`);
		await expect(page.locator('meta[name="robots"]')).toHaveAttribute('content', /index,follow/);
		await expect(page.locator('meta[property="og:title"]')).toHaveAttribute('content', title);
		await expect(page.locator('meta[property="og:description"]')).toHaveAttribute('content', description ?? '');
		await expect(page.locator('meta[property="og:image"]')).toHaveAttribute('content', 'https://kredit.ng/og.png');
		await expect(page.locator('meta[name="twitter:title"]')).toHaveAttribute('content', title);
		const schemas = await page.locator('script[type="application/ld+json"]').allTextContents();
		expect(schemas.length, `${path} structured data`).toBeGreaterThanOrEqual(3);
		for (const schema of schemas) expect(() => JSON.parse(schema), `${path} valid structured data`).not.toThrow();
	}
});

test('responsive public pages avoid horizontal overflow and serious accessibility defects', async ({ page }) => {
	test.setTimeout(300_000);
	await page.setViewportSize({ width: 390, height: 844 });
	for (const path of publicRoutes) {
		await page.goto(path);
		const overflow = await page.evaluate(
			() => document.documentElement.scrollWidth - document.documentElement.clientWidth
		);
		expect(overflow, `${path} horizontal overflow`).toBeLessThanOrEqual(1);
		const results = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze();
		const blocking = results.violations.filter(
			(violation) => violation.impact === 'serious' || violation.impact === 'critical'
		);
		expect(blocking, `${path}: ${blocking.map((item) => item.id).join(', ')}`).toEqual([]);
	}
});

test('index boundaries, error recovery, sitemap and install assets are safe and complete', async ({
	page,
	context,
	request,
	baseURL
}) => {
	// Account areas are never indexable, whatever else is true: neither the
	// redirect a signed-out visitor gets nor the page itself.
	const accountPages = ['/workspace/today', '/workspace/purchases', '/admin'];
	for (const path of accountPages) {
		const signedOut = await request.get(path, { maxRedirects: 0 });
		expect(signedOut.status(), path).toBe(303);
		expect(signedOut.headers()['cache-control'], path).toContain('no-store');
	}
	await context.addCookies([{ name: 'kredit_session', value: 'synthetic-index-session', url: baseURL! }]);
	await page.route('**/api/v1/**', (route) =>
		route.request().url().endsWith('/api/v1/me')
			? route.fulfill({ json: { user: { id: 'index-user' } } })
			: route.fulfill({ status: 503, json: {} })
	);
	for (const path of [...accountPages, '/recover']) {
		const response = await page.goto(path);
		expect(new URL(page.url()).pathname, path).toBe(path);
		await expect(page.locator('meta[name="robots"]'), path).toHaveAttribute('content', 'noindex,nofollow');
		expect(response?.headers()['cache-control'], path).toContain('no-store');
	}
	await context.clearCookies();
	await page.unrouteAll();

	// The legal documents are different: they become public once the published
	// versions are approved and in effect, because people and regulators have to
	// be able to find them. What must never happen is the two halves disagreeing
	// — a page inviting crawlers that robots.txt shuts out, or the reverse. So
	// this asserts they agree, in whichever state the deployment is in.
	const robotsBody = await (await request.get('/robots.txt')).text();
	for (const path of ['/legal/privacy', '/legal/terms']) {
		await page.goto(path);
		const blockedByRobots = robotsBody.includes(`Disallow: ${path}`);
		await expect(page.locator('meta[name="robots"]'), path).toHaveAttribute(
			'content',
			blockedByRobots ? 'noindex,nofollow' : /^index,follow/
		);
	}
	await page.goto('/this-page-does-not-exist');
	await expect(page.getByRole('heading', { name: 'This page is not here' })).toBeVisible();
	await expect(page.locator('meta[name="robots"]')).toHaveAttribute('content', 'noindex,nofollow');

	const sitemap = await (await request.get('/sitemap.xml')).text();
	for (const path of publicRoutes) expect(sitemap, `sitemap ${path}`).toContain(`<loc>https://kredit.ng${path}</loc>`);
	for (const path of ['/signin/', '/workspace/purchases/', '/admin/', '/recover'])
		expect(sitemap).not.toContain(`<loc>https://kredit.ng${path}`);
	const robots = await (await request.get('/robots.txt')).text();
	for (const path of ['/signin', '/workspace', '/admin', '/recover']) {
		expect(robots).toContain(`Disallow: ${path}$`);
		expect(robots).toContain(`Disallow: ${path}/`);
	}
	// The third place publication state shows up. A legal document that robots.txt
	// shuts out must not be advertised in the sitemap, and one that is published
	// must be — the meta tag, robots.txt and the sitemap are one decision, and a
	// deployment where they disagree is the failure worth catching.
	for (const path of ['/legal/privacy', '/legal/terms']) {
		const blockedByRobots = robots.includes(`Disallow: ${path}`);
		const listed = sitemap.includes(`<loc>https://kredit.ng${path}</loc>`);
		expect(listed, `${path} sitemap listing must match robots.txt`).toBe(!blockedByRobots);
	}

	const manifestResponse = await request.get('/manifest.webmanifest');
	expect(manifestResponse.ok()).toBe(true);
	const manifest = await manifestResponse.json();
	expect(manifest).toMatchObject({ id: '/', display: 'standalone', lang: 'en-NG' });
	for (const icon of ['/icon-192.png', '/icon-512.png', '/apple-touch-icon.png'])
		expect((await request.get(icon)).ok(), icon).toBe(true);
});
