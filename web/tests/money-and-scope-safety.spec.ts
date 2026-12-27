import { expect, test, type Page, type Route } from '@playwright/test';

// Synthetic records only. Each test covers a way a person could record the wrong
// money, repeat a request, or act for the wrong business.
const day = (days: number) => new Date(Date.now() + days * 86_400_000).toISOString().slice(0, 10);
const orgs = [
	{ id: 'org-a', legal_name: 'Kano Traders' },
	{ id: 'org-b', legal_name: 'Borno Supplies' }
];
const send = (route: Route, body: unknown, status = 200) => route.fulfill({ status, json: body });
async function api(page: Page, answers: Record<string, unknown>) {
	await page.route('**/api/v1/**', (route) => {
		const path = new URL(route.request().url()).pathname;
		if (path in answers) return send(route, answers[path]);
		if (path === '/api/v1/me') return send(route, { user: { id: 'user-1' }, session: { id: 's' }, mfa_enrolled: true });
		if (path === '/api/v1/organizations') return send(route, { organizations: orgs });
		return send(route, { code: 'not_found' }, 404);
	});
}
test.beforeEach(async ({ context, baseURL }) => {
	await context.addCookies([{ name: 'kredit_session', value: 'synthetic', url: baseURL! }]);
});

const consumerSale = {
	id: 'sale',
	organization_id: 'org-a',
	buyer_user_id: 'buyer',
	target: '+2348030000000',
	target_type: 'phone',
	state: 'active',
	customer_name: 'Ada Obi',
	delivery_address: '1 Market Road, Kano',
	case_state: '',
	role: 'seller',
	agreement_hash: 'hash',
	release_eligible: false,
	version: 3,
	accepted_at: '2026-09-01T08:00:00Z',
	released_at: null,
	received_at: null,
	delivery_due_at: null,
	paid_kobo: 0,
	refunded_kobo: 0,
	reduction_kobo: 0,
	outstanding_kobo: 500000,
	refund_due_kobo: 0,
	schedule_progress: [],
	events: [
		{
			id: 'claim-1',
			action: 'claim',
			amount_kobo: 200000,
			reference: 'CLAIMED-REF',
			related_id: '',
			note: 'Sent from my bank app this morning',
			occurred_at: '2026-09-02T08:00:00Z'
		}
	],
	terms: {
		item: 'Freezer',
		quantity: 1,
		total_kobo: 500000,
		deposit_kobo: 0,
		count: 1,
		delivery_days: 1,
		threshold_percent: 0,
		fulfillment: 'immediate',
		seller_name: 'Kano Traders',
		seller_address: 'Kano',
		returns_policy: 'Full refund before release.',
		schedule: []
	}
};

test.describe('a device set to another time zone', () => {
	test.use({ timezoneId: 'America/Los_Angeles' });
	test('a separate receipt never carries a customer claim, and its time is Lagos time', async ({ page }) => {
		const url = '/api/v1/organizations/org-a/consumer-sales/sale';
		await api(page, { [url]: consumerSale });
		const bodies: Record<string, unknown>[] = [];
		await page.route(`**${url}`, (route) => {
			if (route.request().method() === 'GET') return send(route, consumerSale);
			bodies.push(route.request().postDataJSON());
			return send(route, consumerSale);
		});
		await page.goto('/workspace/sales/consumers/sale?organization=org-a');
		await page.getByRole('button', { name: 'Confirm money received' }).click();
		const claim = page.getByLabel('Customer payment report');
		const amount = page.getByLabel('Amount (₦)');
		const reference = page.getByLabel('Bank transfer or signed cash receipt reference');
		await claim.selectOption('claim-1');
		await expect(amount).toHaveValue('2000.00');
		await claim.selectOption('');
		await expect(amount).toHaveValue('');
		await expect(reference).toHaveValue('');
		await amount.fill('0');
		await reference.fill('OWN-RECEIPT');
		await page.getByLabel('When money moved (Lagos time)').fill('2026-09-03T10:30');
		await page.getByLabel('Reason and evidence').fill('Checked against the bank statement line today');
		await page.getByRole('button', { name: 'Confirm', exact: true }).click();
		await expect(page.getByRole('alert')).toContainText('Enter a positive naira amount');
		expect(bodies).toHaveLength(0);
		await amount.fill('1,500.50');
		await page.getByRole('button', { name: 'Confirm', exact: true }).click();
		await expect.poll(() => bodies.length).toBe(1);
		expect(bodies[0]).toMatchObject({
			amount_kobo: 150050,
			reference: 'OWN-RECEIPT',
			related_id: '',
			occurred_at: '2026-09-03T09:30:00.000Z'
		});
	});
});

test('one business’s restriction can never be saved onto another', async ({ page }) => {
	await api(page, {
		'/api/v1/ops/consumer-sales': { items: [], next_cursor: '' },
		'/api/v1/ops/organizations/org-a/consumer-settings': {
			enabled: false,
			review_evidence: 'Fraud review of business A'
		}
	});
	await page.goto('/admin/consumer-sales');
	await page.getByText('Restrict or restore a retailer when needed').click();
	const save = page.getByRole('button', { name: 'Save exception decision' });
	await page.getByLabel('Retailer business ID').fill('org-a');
	await expect(save).toBeDisabled();
	await page.getByRole('button', { name: 'Load restriction' }).click();
	await expect(page.getByLabel('Reason')).toHaveValue('Fraud review of business A');
	await expect(save).toBeEnabled();
	await page.getByLabel('Retailer business ID').fill('org-b');
	await expect(save).toBeDisabled();
	await expect(page.getByLabel('Reason')).toHaveValue('');
});

test('an agent decision does not send unsaved reward rules', async ({ page }) => {
	const dashboard = {
		rules: {
			version: 4,
			enabled: true,
			onboarding_kobo: 100000,
			activation_kobo: 200000,
			threshold_kobo: 500000,
			share_bps: 1000,
			share_months: 6,
			initial_limit: 20
		},
		wallet: { earned_kobo: 0, matured_kobo: 0, paid_kobo: 0, reserved_kobo: 0, next_available_at: null },
		self: null,
		agents: [
			{
				id: 'agent-1',
				name: 'Musa',
				phone: '+2348030000000',
				code: 'DSA-1',
				status: 'active',
				version: 2,
				onboarding_limit: 20,
				referrals: 0,
				activated: 0
			}
		],
		referrals: [],
		earnings: [],
		payouts: []
	};
	await api(page, {});
	const bodies: Record<string, unknown>[] = [];
	await page.route('**/api/v1/ops/dsa', (route) => {
		if (route.request().method() === 'GET') return send(route, dashboard);
		bodies.push(route.request().postDataJSON());
		return send(route, { saved: true });
	});
	await page.goto('/admin/agents');
	await page.getByText('Change future referral rewards').click();
	await page.getByLabel('Onboarding reward (₦)').fill('not a number');
	await page.getByRole('button', { name: 'Status and limit' }).click();
	const review = page.locator('#dsa-review');
	await review.getByLabel('Status').selectOption('suspended');
	await review.getByLabel('Reason or completed bank evidence').fill('Suspended after a complaint was confirmed');
	await review.getByRole('button', { name: 'Confirm' }).click();
	await expect.poll(() => bodies.length).toBe(1);
	expect(Object.keys(bodies[0]).sort()).toEqual(['action', 'id', 'onboarding_limit', 'reason', 'status', 'version']);
});

test('an unconfirmed settlement can be left and is still marked when reopened', async ({ page }) => {
	const settlement = (id: string, account: string) => ({
		attempt_id: id,
		organization_id: 'org-a',
		payment_id: `payment-${id}`,
		payment_state: 'recognized',
		collected_kobo: 100000,
		paid_kobo: 0,
		returned_kobo: 0,
		outstanding_kobo: 100000,
		route: { bank_name: 'Test Bank', account_name: account, account_last4: '1234', method: 'transfer' }
	});
	await api(page, {
		'/api/v1/ops/seller-settlements': {
			settlements: [settlement('one', 'First Shop'), settlement('two', 'Second Shop')]
		}
	});
	const keys: string[] = [];
	await page.route('**/api/v1/ops/seller-settlements/org-a/one', (route) => {
		keys.push(route.request().headers()['idempotency-key']);
		return route.abort('failed');
	});
	await page.goto('/admin/seller-settlements');
	const record = async (index: number) =>
		page.getByRole('button', { name: 'Record completed bank transfer' }).nth(index).click();
	const fill = async () => {
		await page.getByLabel('Amount in naira').fill('1,000');
		await page.getByLabel('Unique bank transfer reference').fill('BANK-1');
		await page.getByLabel('Transfer time (Lagos)').fill('2026-09-03T10:30');
		await page.getByLabel('Bank evidence and destination checked').fill('Matched to the bank statement today');
	};
	await record(0);
	await fill();
	await page.getByRole('button', { name: 'Record verified bank evidence' }).click();
	await expect(page.getByText('The result is unconfirmed.')).toBeVisible();
	await page.getByRole('button', { name: 'Leave this for now' }).click();
	await expect(page.getByText('Bank evidence sent for this payout was not confirmed.')).toHaveCount(1);
	await record(1);
	await expect(page.getByText('Record evidence for Second Shop')).toBeVisible();
	await expect(page.getByRole('button', { name: 'Record verified bank evidence' })).toBeVisible();
	await page.reload();
	await expect(page.getByText('Bank evidence sent for this payout was not confirmed.')).toHaveCount(1);
	await record(0);
	await fill();
	await page.getByRole('button', { name: 'Retry the same bank evidence' }).click();
	await expect.poll(() => keys.length).toBe(2);
	expect(keys[1]).toBe(keys[0]);
});

test('a deposit needs its own earlier date, and refreshing customers keeps what was typed', async ({ page }) => {
	await api(page, {
		'/api/v1/organizations/org-a/onboarding': {
			profile: { version: 1, default_payment_days: 30, default_grace_hours: 24, default_credit_limit_kobo: 0 }
		},
		'/api/v1/organizations/org-a/customers': {
			customers: [
				{
					buyer_user_id: 'b1',
					buyer_business_id: 'f1',
					legal_name: 'Amina Stores',
					trading_name: null,
					overdue_kobo: 0
				}
			]
		},
		'/api/v1/organizations/org-a/buyer-invitations': { invitation_url: 'https://external.example/buyer-invitations/x' }
	});
	const bodies: { terms: Record<string, unknown> }[] = [];
	await page.route('**/api/v1/organizations/org-a/consumer-sales', (route) => {
		bodies.push(route.request().postDataJSON());
		return send(route, consumerSale);
	});
	await page.goto('/workspace/give?organization=org-a&goods=Five%20bags%20of%20rice&amount=1000&kind=person');
	const create = page.getByRole('button', { name: 'Create purchase link' });
	await expect(create).toBeDisabled();
	await expect(page.getByText('Enter the customer’s phone number.')).toBeVisible();
	await page.getByLabel('Customer’s WhatsApp number').fill('0803 000 0000');
	await page.getByLabel('Pay by').fill(day(30));
	await page.getByRole('checkbox', { name: /I have reserved these goods/ }).check();
	await expect(create).toBeEnabled();
	await page.getByText('Payment and delivery options').click();
	await page.getByLabel('Deposit (₦, optional)').fill('250.50');
	await expect(page.getByText('Choose a deposit date from today onwards.')).toBeVisible();
	await expect(create).toBeDisabled();
	await page.getByLabel('Deposit date').fill(day(30));
	await expect(page.getByText('The deposit date must be before the first payment date.')).toBeVisible();
	await page.getByLabel('Deposit date').fill(day(3));
	await expect(create).toBeEnabled();

	// A business customer: refresh the list after editing the goods.
	await page.getByLabel('What goods?').fill('Seven bags of rice');
	await page.getByText('A business', { exact: true }).click();
	await page.getByRole('button', { name: 'Add a new customer' }).click();
	await page.getByLabel('Business name', { exact: true }).fill('New Shop');
	await page.getByLabel('WhatsApp number').fill('0803 000 0001');
	await page.getByLabel('Shop address').fill('Shop 4, Main Market');
	await page.getByLabel('What do they sell?').fill('Provisions');
	await page.getByRole('button', { name: 'Create customer link' }).click();
	await expect(page.getByRole('alert')).toBeVisible();
	await expect(page.getByText('external.example')).toHaveCount(0);
	await expect(page.getByLabel('Customer link')).toHaveCount(0);
	const origin = new URL(page.url()).origin;
	await page.route('**/api/v1/organizations/org-a/buyer-invitations', (route) =>
		send(route, { invitation_url: `${origin}/buyer-invitations/token` })
	);
	await page.getByRole('button', { name: 'Create customer link' }).click();
	await expect(page.getByLabel('Customer link')).toHaveValue(`${origin}/buyer-invitations/token`);
	await page.getByRole('button', { name: 'Refresh customers' }).click();
	await page.getByText('A person', { exact: true }).click();
	await expect(page.getByLabel('What goods?')).toHaveValue('Seven bags of rice');
	await create.click();
	await expect.poll(() => bodies.length).toBe(1);
	expect(bodies[0].terms).toMatchObject({
		total_kobo: 100000,
		deposit_kobo: 25050,
		deposit_date: day(3),
		first_date: day(30)
	});
});

const buyerBusinesses = {
	businesses: [
		{ id: 'business-1', workspace_id: 'org-a', legal_name: 'Kano Traders' },
		{ id: 'business-2', workspace_id: 'org-b', legal_name: 'Borno Supplies' }
	]
};
function permission(state: string, version: number, url = '') {
	return {
		enrollment: { state, version, result: { authorization_url: url } },
		mandate: { id: 'mandate', status: 'PENDING', amount_ceiling_kobo: 100000, business_id: 'business-1' },
		banks: [{ code: '001', name: 'Test Bank' }]
	};
}
test('bank permission: a lost reply is not shown as a failure once the bank has it', async ({ page }) => {
	await api(page, { '/api/v1/buyer/businesses': buyerBusinesses });
	let saved = permission('DRAFT', 1);
	const sent: { key: string; account: string }[] = [];
	await page.route('**/api/v1/buyer/bank-authorization/ref', (route) => {
		if (route.request().method() === 'GET') return send(route, saved);
		sent.push({
			key: route.request().headers()['idempotency-key'],
			account: route.request().postDataJSON().account_number
		});
		if (sent.length === 2) saved = permission('CONFIRMED', 2, 'https://pay.monnify.com/authorize');
		return route.abort('failed');
	});
	await page.goto('/workspace/purchases/bank-authorization/ref');
	await expect(page.getByText('₦1,000.00')).toBeVisible();
	await page.getByLabel('Full name').fill('Ada Obi');
	await page.getByLabel('Email').fill('ada@example.com');
	await page.getByLabel('Phone number').fill('08030000000');
	await page.getByLabel('Home address').fill('1 Market Road');
	await page.getByRole('combobox', { name: /^Bank/ }).selectOption('001');
	await page.getByLabel('Account number').fill('0123456789');
	await page.getByRole('checkbox').check();
	const go = page.getByRole('button', { name: 'Continue to bank authorization' });
	await go.click();
	await expect(page.getByRole('alert')).toContainText('We have not confirmed the result');
	const stored = await page.evaluate(() => JSON.stringify({ ...sessionStorage }));
	expect(stored).not.toContain('0123456789');
	await go.click();
	await expect(page.getByRole('link', { name: 'Continue securely with your bank →' })).toHaveAttribute(
		'href',
		'https://pay.monnify.com/authorize'
	);
	await expect(page.getByRole('alert')).toHaveCount(0);
	expect(sent).toHaveLength(2);
	expect(sent[1].key).toBe(sent[0].key);
});

test('purchases follow the business in the address and load once', async ({ page }) => {
	const portal = (id: string, name: string) => ({
		portal: { person: { id: 'p', full_name: 'Ada Obi' }, business: { id, legal_name: name } },
		verification_current: true
	});
	await api(page, { '/api/v1/buyer/businesses': buyerBusinesses });
	const calls: string[] = [];
	page.on('request', (request) => {
		const url = new URL(request.url());
		if (url.pathname.startsWith('/api/v1/')) calls.push(url.pathname);
	});
	await page.route('**/api/v1/buyer/me?*', (route) =>
		route.request().url().includes('business-2')
			? send(route, portal('business-2', 'Borno Supplies'))
			: send(route, portal('business-1', 'Kano Traders'))
	);
	await page.route('**/api/v1/buyer/credit-requests?*', (route) =>
		send(route, {
			requests: [
				{
					request: {
						id: 'expired-sale',
						state: 'EXPIRED',
						buyer_legal_name: 'Kano Traders',
						buyer_business_id: 'business-1',
						principal_kobo: 5000,
						due_date: '2026-09-01'
					}
				}
			]
		})
	);
	await page.route('**/api/v1/buyer/history?*', (route) => send(route, { obligations: [] }));
	await page.goto('/workspace/purchases');
	await expect(page.getByLabel('What you owe')).toContainText('₦0.00');
	expect(calls.filter((path) => path === '/api/v1/buyer/businesses')).toHaveLength(1);
	expect(calls.filter((path) => path === '/api/v1/buyer/me')).toHaveLength(1);

	// Moving inside the workspace never hides it behind the account check.
	await page.evaluate(() => {
		const seen = (window as unknown as { gate: number }) && ((window as unknown as { gate: number }).gate = 0);
		void seen;
		new MutationObserver(() => {
			if (document.querySelector('.account-gate')) (window as unknown as { gate: number }).gate += 1;
		}).observe(document.body, { childList: true, subtree: true });
	});
	await page.getByLabel('Purchasing business').selectOption('business-2');
	await expect(page.getByText('for Borno Supplies.')).toBeVisible();
	await expect(page).toHaveURL(/business_id=business-2&organization=org-b/);
	await page.goBack();
	await expect(page.getByText('for Kano Traders.')).toBeVisible();
	await expect(page.getByLabel('Purchasing business')).toHaveValue('business-1');
	await page.getByRole('link', { name: 'Customers', exact: true }).first().click();
	await expect(page.getByRole('heading', { name: 'Customers', exact: true })).toBeVisible();
	expect(await page.evaluate(() => (window as unknown as { gate: number }).gate)).toBe(0);
});

test('moving to another page after signing out elsewhere leaves the workspace', async ({ page }) => {
	await api(page, { '/api/v1/organizations/org-a/customers': { customers: [] } });
	await page.goto('/workspace/partners/customers?organization=org-a');
	await expect(page.getByRole('heading', { name: 'Customers', exact: true })).toBeVisible();
	await page.route('**/api/v1/me', (route) => send(route, { code: 'authentication_required' }, 401));
	await page.getByRole('link', { name: 'Money in', exact: true }).first().click();
	await expect(page).toHaveURL(/\/signin\?next=/);
});

test('two people buying for one business keep separate balances', async ({ page }) => {
	const buyer = (id: string, name: string, owed: string) => ({
		buyer_user_id: id,
		buyer_business_id: 'firm',
		legal_name: name,
		trading_name: '',
		industry: '',
		state: 'ACTIVE',
		request_count: 1,
		outstanding_kobo: owed,
		overdue_kobo: '0'
	});
	await api(page, {
		'/api/v1/organizations/org-a/customers': {
			customers: [buyer('ada', 'Shared Shop', '100000'), buyer('musa', 'Shared Shop', '250000')]
		},
		'/api/v1/organizations/org-a/consumer-sales/summary': { items: [] }
	});
	const reads: string[] = [];
	await page.route('**/customers/*/history?*', (route) => {
		reads.push(new URL(route.request().url()).pathname);
		return send(route, {
			current_active_principal_kobo: 250000,
			active_obligations: 1,
			completed_obligations: 0,
			on_time_percentage: 0
		});
	});
	await page.route('**/customers/*/statement?*', (route) => send(route, { buyer_id: 'musa', obligations: [] }));
	await page.goto('/workspace/partners/customers?organization=org-a');
	await expect(page.getByRole('link', { name: /Shared Shop/ })).toHaveCount(2);
	await page.getByRole('link', { name: /₦2,500\.00/ }).click();
	await expect(page.getByRole('heading', { name: 'Shared Shop' })).toBeVisible();
	expect(reads).toEqual(['/api/v1/organizations/org-a/customers/musa/history']);
	await page.goto('/workspace/partners/customers/firm?organization=org-a');
	await expect(page.getByRole('alert')).toContainText('More than one person buys for this business');
});

test('new payment dates need the seller and goods on screen, and an expired request cannot be accepted', async ({
	page
}) => {
	const change = (id: string, obligation: string, expires: string) => ({
		id,
		obligation_id: obligation,
		state: 'awaiting_buyer',
		reason: 'More time requested',
		expires_at: expires,
		items: [{ id: 'item', principal_due_kobo: 1000, allocated_kobo: 0, due_at: '2026-10-01T10:00:00Z' }],
		dates: [{ item_id: 'item', due_at: '2026-11-01T10:00:00Z' }]
	});
	await api(page, {
		'/api/v1/buyer/businesses': buyerBusinesses,
		'/api/v1/buyer/amendments': {
			changes: [
				change('open', 'known', new Date(Date.now() + 86_400_000).toISOString()),
				change('hidden', 'unreadable', new Date(Date.now() + 86_400_000).toISOString()),
				change('late', 'known', '2026-01-01T10:00:00Z')
			]
		},
		'/api/v1/buyer/obligations/known': {
			view: {
				request: {
					id: 'sale',
					state: 'ACTIVE',
					buyer_legal_name: 'Kano Traders',
					supplier_legal_name: 'Factory Limited',
					goods_description: '20 cartons of noodles',
					principal_kobo: 1000,
					due_date: '2026-10-01'
				}
			}
		}
	});
	await page.goto('/workspace/purchases/amendments');
	const card = page.locator('main article');
	await expect(card.nth(0)).toContainText('Factory Limited · 20 cartons of noodles');
	await card.nth(0).getByRole('checkbox').check();
	await expect(card.nth(0).getByRole('button', { name: 'Yes, I accept these dates' })).toBeEnabled();
	await expect(card.nth(1)).toContainText('you cannot accept yet');
	await expect(card.nth(1).getByRole('checkbox')).toBeDisabled();
	await expect(card.nth(1).getByRole('button', { name: 'No, keep my old dates' })).toBeEnabled();
	await expect(card.nth(2)).toContainText('This request has expired');
	await expect(card.nth(2).getByRole('button')).toHaveCount(0);
});

test('removing a saved provider account needs a second step', async ({ page }) => {
	const accounts = ['first', 'second'].map((name) => ({
		name,
		adapter: 'monnify',
		endpoint: '',
		token: '',
		webhook_secret: '',
		contract_code: '99'
	}));
	await api(page, {
		'/api/v1/ops/capabilities': { roles: ['platform_owner'] },
		'/api/v1/ops/platform-settings': {
			governance: { mode: 'solo_owner' },
			settings: [
				{
					key: 'integrations.runtime.retained_collections',
					description: 'Saved collection accounts',
					category: 'integrations',
					version: 1,
					value: null,
					requires_restart: true,
					connection_fields: [{ key: 'RetainedCollectionProviders', label: 'Saved accounts', kind: 'retained' }],
					connection_values: { RetainedCollectionProviders: JSON.stringify(accounts) }
				}
			]
		}
	});
	await page.goto('/admin/platform-settings?connection=integrations.runtime.retained_collections');
	const names = page.getByLabel('Account name');
	await expect(names).toHaveCount(2);
	await names.nth(1).focus();
	await names.nth(1).evaluate((input: HTMLInputElement) => input.setSelectionRange(6, 6));
	await page.keyboard.type('-kept');
	await expect(names.nth(1)).toBeFocused();
	await page.getByRole('button', { name: 'Remove this saved account' }).first().click();
	const dialog = page.getByRole('dialog', { name: 'Remove this saved account?' });
	await expect(dialog).toContainText('stop checking unfinished payments and requests on first');
	await dialog.getByRole('button', { name: 'Keep this account' }).click();
	await expect(names).toHaveCount(2);
	await page.getByRole('button', { name: 'Remove this saved account' }).first().click();
	await dialog.getByRole('button', { name: 'Remove account' }).click();
	await expect(names).toHaveCount(1);
	await expect(names).toHaveValue('second-kept');
	await page.getByLabel('Adapter').selectOption('paystack');
	await expect(page.getByLabel('Contract code')).toHaveCount(0);
});

test('a saved ownership change is not reported as failed when the page cannot refresh', async ({ page }) => {
	let handedOver = false;
	await api(page, {});
	await page.route('**/api/v1/ops/capabilities', (route) => send(route, { roles: ['platform_owner'] }));
	await page.route('**/api/v1/ops/platform-settings', (route) =>
		handedOver ? route.abort('failed') : send(route, { governance: { mode: 'solo_owner' }, settings: [] })
	);
	await page.route('**/api/v1/ops/ownership/transfer', (route) => {
		handedOver = true;
		return send(route, { transferred: true, new_owner_user_id: 'next-owner' });
	});
	await page.goto('/admin/platform-settings');
	await page.getByRole('button', { name: 'Hand over ownership' }).click();
	const dialog = page.getByRole('dialog', { name: 'Hand over ownership' });
	await dialog.getByLabel('Who takes over').fill('next-owner');
	await dialog.getByLabel('Why are you handing it over?').fill('Planned change of owner');
	await dialog.getByRole('checkbox').check();
	await dialog.getByRole('button', { name: 'Hand over ownership' }).click();
	await expect(page.getByText('Ownership handed over.')).toBeVisible();
	await expect(page.getByText('Ownership was not handed over.')).toHaveCount(0);
});

test('someone whose code request timed out can use another contact', async ({ page }) => {
	await api(page, {
		'/api/v1/organizations': { organizations: [{ id: 'org-a', business_type: 'limited_company' }] },
		'/api/v1/organizations/org-a/onboarding': {
			profile: { version: 1, terms_version: '', privacy_version: '' },
			readiness: { ready: true, state: 'ready', requirements: [], missing: [] },
			permissions: { consents: true, business: true },
			current_terms_version: '',
			current_privacy_version: ''
		}
	});
	const contacts: string[] = [];
	await page.route('**/onboarding/contacts/challenges', (route) => {
		contacts.push(route.request().postDataJSON().identifier);
		return contacts.length === 1
			? route.abort('failed')
			: send(route, { challenge_id: 'challenge', expires_at: '2030-01-01T00:00:00Z' });
	});
	await page.goto('/workspace/onboarding?organization=org-a');
	await expect(page.getByRole('button', { name: 'Agreed' })).toHaveCount(0);
	await page.getByLabel('Your email or phone number').fill('first@example.com');
	await page.getByRole('button', { name: 'Send me the code' }).click();
	await expect(page.getByRole('alert').filter({ hasText: 'We have not confirmed the result' })).toBeVisible();
	await page.getByLabel('Your email or phone number').fill('second@example.com');
	await page.getByRole('button', { name: 'Send me the code' }).click();
	await expect(page.getByText('Code sent. Enter it below.')).toBeVisible();
	expect(contacts).toEqual(['first@example.com', 'second@example.com']);
	await page.route('**/onboarding/representative', (route) =>
		send(route, { title: 'step_up_required', executed: false }, 403)
	);
	await page.getByLabel('Full name').fill('Ada Obi');
	await page.getByLabel('What do they do here?').fill('Owner');
	await page.getByRole('button', { name: 'Save', exact: true }).click();
	await expect(page.getByRole('alert').getByRole('link', { name: 'Open security' })).toBeVisible();
});

test('help keeps offering a real retry after a wrong business link', async ({ page }) => {
	await api(page, {});
	await page.goto('/workspace/help?organization=someone-else');
	await expect(page.getByRole('alert')).toBeVisible();
	await page.getByRole('button', { name: 'Try again' }).click();
	await expect(page.getByRole('alert')).toBeVisible();
	await expect(page.getByText(/Create a business account to send/)).toHaveCount(0);
});

test('money received: a claim without goods still opens its sale, and rows read as a table', async ({ page }) => {
	await api(page, {
		'/api/v1/organizations/org-a/payments': {
			payments: [
				{
					id: 'sale-1',
					payment_id: 'pay-1',
					buyer_legal_name: 'Amina Stores',
					amount_kobo: 1000,
					state: 'recognized',
					source_type: 'cash_recorded',
					paid_at: '2026-09-01T10:00:00Z'
				}
			]
		},
		'/api/v1/organizations/org-a/payment-claims': {
			payment_claims: [
				{
					id: 'claim-1',
					state: 'pending',
					amount_kobo: 1000,
					transfer_reference: 'T1',
					paid_at: '2026-09-01T10:00:00Z',
					credit_request_id: 'sale-9'
				}
			]
		}
	});
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto('/workspace/money/received?organization=org-a');
	await expect(page.locator('.claim-list').getByRole('link', { name: 'Open sale' })).toHaveAttribute(
		'href',
		'/workspace/sales/sale-9?organization=org-a'
	);
	const table = page.getByRole('table', { name: 'Payments received' });
	await expect(table.getByRole('columnheader', { name: 'Amount' })).toHaveCount(1);
	await expect(table.getByRole('link', { name: 'Open sale →' })).toBeVisible();
});

test('a failed settings save is announced as an error', async ({ page }) => {
	for (const [path, button] of [
		['billing', /Save/],
		['credit-policy', /Save/]
	] as const) {
		await api(page, {
			'/api/v1/organizations/org-a/onboarding': {
				profile: {
					version: 1,
					default_credit_limit_kobo: 100000,
					default_payment_days: 30,
					default_grace_hours: 24
				},
				permissions: { billing: true, credit_policy: true }
			},
			'/api/v1/organizations/org-a/fee-invoices': { invoices: [] },
			'/api/v1/organizations/org-a/fee-operations': { banks: [], debits: [] },
			'/api/v1/organizations/org-a/fee-authorizations': { available: false, authorizations: [] }
		});
		await page.route(`**/onboarding/${path}`, (route) => send(route, { title: 'version_conflict' }, 409));
		await page.goto(`/workspace/settings/${path}?organization=org-a`);
		await page.getByRole('button', { name: button }).first().click();
		await expect(page.locator('p.error[role="alert"]'), path).toContainText('This changed while you were working');
	}
});
