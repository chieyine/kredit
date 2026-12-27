import { expect, test, type Page, type Route } from '@playwright/test';

type Sent = { key: string; body: Record<string, unknown> };
const check = (values: Record<string, unknown> = {}) => ({
	subject_id: 'buyer',
	id: 'check-1',
	provider: 'mono',
	kind: 'person',
	state: 'pending',
	name: 'Amina Bello',
	operation: '',
	version: 3,
	document_id: '',
	safe_result: {},
	...values
});
const read = (route: Route): Sent => ({
	key: route.request().headers()['idempotency-key'],
	body: route.request().postDataJSON()
});
const storage = (page: Page) =>
	page.evaluate(() => JSON.stringify([Object.entries(sessionStorage), Object.entries(localStorage)]));
/** Every digest saved for a request, to compare with digests of guessable values. */
const savedFingerprints = (page: Page) =>
	page.evaluate(() =>
		Object.entries(sessionStorage)
			.filter(([key]) => key.startsWith('kredit.intent.v1:'))
			.map(([, value]) => JSON.parse(value).fingerprint as string)
	);

let current = check();
test.beforeEach(async ({ page, context, baseURL }) => {
	current = check();
	await context.addCookies([{ name: 'kredit_session', value: 'identity-retry-fixture', url: baseURL! }]);
	await page.route('**/api/v1/**', (route) => route.fulfill({ json: {} }));
	await page.route('**/api/v1/me', (route) =>
		route.fulfill({ json: { user: { id: 'buyer' }, organizations: [], mfa_enrolled: true } })
	);
	await page.route('**/api/v1/buyer/me**', (route) =>
		route.fulfill({
			json: {
				portal: {
					person: { id: 'buyer', full_name: 'Amina Bello' },
					business: { id: 'business-1', legal_name: 'Amina Stores' }
				},
				verification_current: true
			}
		})
	);
	await page.route('**/api/v1/buyer/businesses', (route) =>
		route.fulfill({ json: { businesses: [{ id: 'business-1', legal_name: 'Amina Stores' }] } })
	);
	await page.route('**/api/v1/buyer/credit-requests**', (route) => route.fulfill({ json: { requests: [] } }));
	await page.route('**/api/v1/buyer/history**', (route) => route.fulfill({ json: { obligations: [] } }));
	await page.route('**/api/v1/identity/checks', (route) =>
		route.fulfill({ json: { cases: [current], consent_version: 'consent-v1' } })
	);
});

test('a code request with no response is retried under the same key, even after a reload', async ({ page }) => {
	const sent: Sent[] = [];
	await page.route('**/api/v1/identity/checks/mono/check-1', (route) => {
		sent.push(read(route));
		return sent.length < 3 ? route.abort('failed') : route.fulfill({ json: { saved: true } });
	});
	const fill = async (phone: string) => {
		await page.getByLabel('NIN-linked phone', { exact: true }).fill(phone);
		await page.getByLabel(/I authorise Mono/).check();
	};
	await page.goto('/workspace/purchases');
	await fill('08031234567');
	await page.getByRole('button', { name: 'Send verification code' }).click();
	await expect(page.getByText(/The last request is unconfirmed/)).toContainText(/kredit-[0-9a-f]{32}/);
	await page.getByRole('button', { name: 'Retry the same request' }).click();
	await expect.poll(() => sent.length).toBe(2);
	expect(sent[1]).toEqual(sent[0]);
	expect(await storage(page)).not.toContain('8031234567');

	await page.reload();
	await expect(page.getByText(/The last request is unconfirmed/)).toBeVisible();
	await fill('08031234567');
	await page.getByRole('button', { name: 'Retry the same request' }).click();
	await expect(page.getByText(/Check saved/)).toBeVisible();
	expect(sent[2]).toEqual(sent[0]);
	await expect(page.getByText(/The last request is unconfirmed/)).toHaveCount(0);
	expect(await savedFingerprints(page)).toEqual([]);
});

test('a changed phone number is a new request, and storage does not depend on the number', async ({ page }) => {
	const sent: Sent[] = [];
	await page.route('**/api/v1/identity/checks/mono/check-1', (route) => {
		sent.push(read(route));
		return route.abort('failed');
	});
	await page.goto('/workspace/purchases');
	await page.getByLabel('NIN-linked phone', { exact: true }).fill('08031234567');
	await page.getByLabel(/I authorise Mono/).check();
	await page.getByRole('button', { name: 'Send verification code' }).click();
	const retry = page.getByRole('button', { name: 'Retry the same request' });
	await expect(retry).toBeEnabled();
	const before = await savedFingerprints(page);
	await page.getByLabel('NIN-linked phone', { exact: true }).fill('08037654321');
	await retry.click();
	await expect.poll(() => sent.length).toBe(2);
	await expect(retry).toBeEnabled();
	expect(sent[1].key).not.toBe(sent[0].key);
	expect(sent[1].body.value).toBe('08037654321');
	expect(await savedFingerprints(page)).toEqual(before);
});

test('a refused code settles the request and the next code gets its own key', async ({ page }) => {
	const sent: Sent[] = [];
	await page.route('**/api/v1/identity/checks/mono/check-1', (route) => {
		sent.push(read(route));
		if (sent.length > 1) return route.fulfill({ json: { saved: true } });
		current = check({ version: 5 });
		return route.fulfill({ status: 409, json: { title: 'verification_incomplete', detail: 'internal wording' } });
	});
	await page.goto('/workspace/purchases');
	await page.getByLabel('Code received').fill('123456');
	await page.getByRole('button', { name: 'Verify code' }).click();
	await expect(page.getByText(/This was not completed/)).toBeVisible();
	await expect(page.getByText(/internal wording/)).toHaveCount(0);
	await expect(page.getByLabel('Code received')).toHaveValue('');
	expect(await savedFingerprints(page)).toEqual([]);
	await page.getByLabel('Code received').fill('654321');
	await page.getByRole('button', { name: 'Verify code' }).click();
	await expect(page.getByText(/Check saved/)).toBeVisible();
	expect(sent[1].key).not.toBe(sent[0].key);
	expect(sent[1].body.expected_version).toBe(5);
});

test('an unconfirmed upload retries the same file under the same key', async ({ page }) => {
	const sent: Sent[] = [];
	await page.route('**/api/v1/identity/checks/mono/check-1/document', (route) => {
		sent.push(read(route));
		return sent.length === 1
			? route.abort('failed')
			: route.fulfill({ status: 202, json: { document: { id: 'document-1', scan_state: 'PENDING' } } });
	});
	await page.goto('/workspace/purchases');
	const input = page.getByLabel(/Supporting authority or identity document/);
	await input.setInputFiles({ name: 'id.pdf', mimeType: 'application/pdf', buffer: Buffer.from('%PDF-first') });
	await expect(page.getByText(/The upload of id\.pdf is unconfirmed/)).toBeVisible();
	await page.getByRole('button', { name: 'Retry the same upload' }).click();
	await expect(page.getByText(/Document saved/)).toBeVisible();
	expect(sent[1]).toEqual(sent[0]);
	await input.setInputFiles({ name: 'other.pdf', mimeType: 'application/pdf', buffer: Buffer.from('%PDF-second') });
	await expect.poll(() => sent.length).toBe(3);
	expect(sent[2].key).not.toBe(sent[0].key);
});

test('an unconfirmed bank registration retries the same BVN without storing it', async ({ page }) => {
	const sent: Sent[] = [];
	await page.route('**/api/v1/buyer/businesses/business-1/repayment-customer', (route) => {
		sent.push(read(route));
		return sent.length === 1
			? route.fulfill({ status: 503, json: { title: 'registration_unconfirmed' } })
			: route.fulfill({ status: 201, json: { registered: true } });
	});
	await page.goto('/workspace/purchases');
	await page.getByText('Set up business bank repayment').click();
	await page.getByLabel('Business email').fill('accounts@example.test');
	await page.getByLabel('Contact phone').fill('08031234567');
	await page.getByLabel('Business address').fill('1 Example Road');
	await page.getByLabel('Shareholder BVN').fill('12345678901');
	await page.getByLabel(/I have the shareholder/).check();
	await page.getByRole('button', { name: 'Register bank details' }).click();
	await expect(page.getByText(/The bank setup is unconfirmed/)).toContainText(/kredit-[0-9a-f]{32}/);
	const stored = await storage(page);
	for (const secret of ['12345678901', '8031234567', 'accounts@example.test', '1 Example Road'])
		expect(stored).not.toContain(secret);
	// Only the consent version is digested, never anything the person typed.
	const publicDigest = await page.evaluate(async () => {
		const words =
			'POST\n/api/v1/buyer/businesses/business-1/repayment-customer\n{"consent_version":"business-bank-v1"}';
		const bytes = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(words));
		return Array.from(new Uint8Array(bytes), (b) => b.toString(16).padStart(2, '0')).join('');
	});
	expect(await savedFingerprints(page)).toEqual([publicDigest]);
	await page.getByRole('button', { name: 'Retry the same request' }).click();
	await expect(page.getByText(/Business bank details registered/)).toBeVisible();
	expect(sent[1]).toEqual(sent[0]);
	await expect(page.getByLabel('Shareholder BVN')).toHaveValue('');
	expect(await savedFingerprints(page)).toEqual([]);
});
