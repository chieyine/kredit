import { expect, test } from '@playwright/test';
import { MutationIntent } from '../src/lib/api/mutation';
import { customerInvitationURL, record } from '../src/lib/api/reliable';
import { Mutation, purchase } from '../src/lib/consumer';
import { InvoiceUpload } from '../src/lib/sale-options';
import { saleNextStep } from '../src/lib/sale-progress';
import { isLocalHost } from '../src/lib/server/local-host';
import { applyPageCachePolicy } from '../src/lib/server/page-cache';
import type { SaleView } from '../src/lib/records';

class MemoryStorage implements Storage {
	data = new Map<string, string>();
	get length() {
		return this.data.size;
	}
	clear() {
		this.data.clear();
	}
	getItem(key: string) {
		return this.data.get(key) ?? null;
	}
	key(index: number) {
		return [...this.data.keys()][index] ?? null;
	}
	removeItem(key: string) {
		this.data.delete(key);
	}
	setItem(key: string, value: string) {
		this.data.set(key, String(value));
	}
}
const originalFetch = globalThis.fetch;
const navigatorDescriptor = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
test.beforeEach(() => {
	Object.defineProperty(globalThis, 'navigator', { configurable: true, value: { onLine: true } });
	// The browser modules read session storage from `window`.
	Object.defineProperty(globalThis, 'window', {
		configurable: true,
		value: { sessionStorage: new MemoryStorage() }
	});
});
test.afterEach(() => {
	globalThis.fetch = originalFetch;
	Reflect.deleteProperty(globalThis, 'window');
	if (navigatorDescriptor) Object.defineProperty(globalThis, 'navigator', navigatorDescriptor);
	else Reflect.deleteProperty(globalThis, 'navigator');
});
const json = (value: unknown, status = 200) =>
	new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } });

test('a permission check that stops a retry never settles the earlier unconfirmed payment', async () => {
	for (const [status, title, says] of [
		[403, 'step_up_required', 'authenticator code'],
		[403, 'organization_forbidden', 'still unconfirmed'],
		[401, 'authentication_required', 'Sign in again']
	] as const) {
		const intent = new MutationIntent('test', '/pay', new MemoryStorage());
		const keys: string[] = [];
		globalThis.fetch = async (_url, init) => {
			keys.push(new Headers(init?.headers).get('Idempotency-Key')!);
			if (keys.length === 1) throw new TypeError('connection lost after the server saved it');
			return keys.length === 2 ? json({ title, executed: false }, status) : json({ saved: true });
		};
		await expect(intent.run({ amount: 1 }, record)).rejects.toMatchObject({ outcome: 'unknown' });
		await expect(intent.run({ amount: 1 }, record)).rejects.toMatchObject({
			outcome: 'unknown',
			code: title,
			message: expect.stringContaining(says)
		});
		expect(intent.unresolved, title).toBe(true);
		await intent.run({ amount: 1 }, record);
		expect(new Set(keys).size, title).toBe(1);
	}
});

const sale = () => ({
	id: 'sale',
	organization_id: 'org',
	buyer_user_id: '',
	target: '+2348030000000',
	state: 'offered',
	customer_name: '',
	case_state: '',
	role: 'seller',
	agreement_hash: 'hash',
	release_eligible: false,
	version: 1,
	events: [],
	paid_kobo: 0,
	refunded_kobo: 0,
	reduction_kobo: 0,
	outstanding_kobo: 1000,
	refund_due_kobo: 0,
	schedule_progress: [],
	terms: {
		item: 'Freezer',
		total_kobo: 1000,
		deposit_kobo: 100,
		quantity: 1,
		count: 1,
		delivery_days: 1,
		threshold_percent: 0,
		schedule: []
	}
});
test('a purchase with missing or impossible terms is never shown as verified', () => {
	expect(purchase(sale()).terms.deposit_kobo).toBe(100);
	for (const [key, value] of [
		['deposit_kobo', undefined],
		['deposit_kobo', -1],
		['deposit_kobo', 1.5],
		['quantity', 0],
		['count', '2'],
		['delivery_days', null],
		['threshold_percent', 101]
	] as const)
		expect(() => purchase({ ...sale(), terms: { ...sale().terms, [key]: value } }), `${key} ${value}`).toThrow();
	for (const key of ['agreement_hash', 'role', 'buyer_user_id'])
		expect(() => purchase({ ...sale(), [key]: undefined }), key).toThrow();
});

test('an unconfirmed consumer action is known after a reload and never blocks another sale', async () => {
	const sent: string[] = [];
	globalThis.fetch = async (url, init) => {
		sent.push(`${url} ${new Headers(init?.headers).get('Idempotency-Key')}`);
		if (sent.length === 1) throw new TypeError('network');
		return json({ saved: true });
	};
	const first = new Mutation();
	await expect(first.send('/sales/a', { version: 1, amount: 5 }, record)).rejects.toMatchObject({ outcome: 'unknown' });
	expect(first.pending?.url).toBe('/sales/a');
	await first.send('/sales/b', { version: 1 }, record);
	// A reload builds a new helper from the same browser storage.
	const reloaded = new Mutation();
	expect(reloaded.pending).toBeNull();
	expect(reloaded.hasUnresolved('/sales/a')).toBe(true);
	expect(reloaded.hasUnresolved('/sales/b')).toBe(false);
	expect(reloaded.recoveryReference('/sales/a')).toMatch(/^kredit-/);
	await expect(reloaded.send('/sales/a', { version: 1, amount: 9 }, record)).rejects.toMatchObject({
		outcome: 'unknown'
	});
	expect(sent).toHaveLength(2);
	await first.retry();
	expect(sent[2]).toBe(sent[0]);
	expect(first.hasUnresolved('/sales/a')).toBe(false);
});

test('a renamed copy of an unconfirmed invoice can be uploaded, with its exact bytes', async () => {
	const bytes = new Uint8Array(70_000).map((_, i) => i % 251);
	const bodies: { file_name: string; content_base64: string }[] = [];
	globalThis.fetch = async (_url, init) => {
		bodies.push(JSON.parse(String(init?.body)));
		if (bodies.length === 1) throw new TypeError('network');
		const digest = await crypto.subtle.digest('SHA-256', Buffer.from(bodies.at(-1)!.content_base64, 'base64'));
		return json({ document: { id: 'doc', sha256: Buffer.from(digest).toString('hex') } });
	};
	const upload = new InvoiceUpload();
	const file = (name: string) => new File([bytes], name, { type: 'application/pdf' });
	await expect(upload.upload('user', 'org', file('one.pdf'))).rejects.toMatchObject({ outcome: 'unknown' });
	await expect(upload.upload('user', 'org', file('two.pdf'))).resolves.toMatchObject({ id: 'doc' });
	expect(Buffer.from(bodies[1].content_base64, 'base64').equals(Buffer.from(bytes))).toBe(true);
	await upload.upload('user', 'org', file('three.pdf'));
	expect(bodies).toHaveLength(2);
});

test('only a link on this Kredit site is offered for sharing', () => {
	const here = 'https://www.kredit.ng';
	expect(customerInvitationURL('https://kredit.ng/buyer-invitations/abc', here)).toBe(
		'https://kredit.ng/buyer-invitations/abc'
	);
	expect(customerInvitationURL('/buyer-invitations/abc', here)).toBe('https://www.kredit.ng/buyer-invitations/abc');
	expect(customerInvitationURL('http://localhost:3000/buyer-invitations/a', 'http://127.0.0.1:5173')).toContain('a');
	for (const bad of [
		'https://external.example/buyer-invitations/abc',
		'https://kredit.ng.evil.example/buyer-invitations/abc',
		'http://kredit.ng/buyer-invitations/abc',
		'https://kredit.ng:8443/buyer-invitations/abc',
		'https://user@kredit.ng/buyer-invitations/abc',
		'https://kredit.ng/signin?next=/buyer-invitations/abc',
		'http://localhost/buyer-invitations/abc',
		'javascript:alert(1)',
		null
	])
		expect(() => customerInvitationURL(bad, here), String(bad)).toThrow('could not be checked');
});

test('every sale state has guidance and an unknown one asks for a check', () => {
	const step = (state: string) => saleNextStep({ request: { state }, obligation: null } as unknown as SaleView);
	for (const state of [
		'RECEIPT_ISSUE_REPORTED',
		'PENDING_BUYER_CONFIRMATION',
		'BUYER_CONFIRMED',
		'ACTIVATED',
		'SUSPENDED',
		'COMPLETED',
		'PAID',
		'OVERDUE',
		'EXPIRED'
	])
		expect(step(state).actor, state).not.toBe('Support');
	for (const state of ['constructor', 'toString', 'NEW_STATE']) expect(step(state).actor, state).toBe('Support');
});

test('the production API address cannot be this machine under another name', () => {
	const host = (value: string) => new URL(value).hostname;
	for (const url of [
		'http://localhost:8080',
		'http://LOCALHOST.:8080',
		'http://api.localhost',
		'http://127.0.0.2',
		'http://127.1',
		'http://2130706433',
		'http://0.0.0.0:8080',
		'http://[::1]:8080',
		'http://[::]',
		'http://[::ffff:127.0.0.1]'
	])
		expect(isLocalHost(host(url)), url).toBe(true);
	for (const url of ['http://api:8080', 'https://api.kredit.ng', 'http://10.0.0.4', 'http://[fd00::1]'])
		expect(isLocalHost(host(url)), url).toBe(false);
});

test('temporary redirects are never cached publicly and a 304 keeps the saved page', () => {
	for (const status of [302, 303, 307]) {
		const response = new Response(null, { status, headers: { location: '/' } });
		applyPageCachePolicy('/pricing', response, 'GET');
		expect(response.headers.get('cache-control'), String(status)).toBe('private, no-store');
	}
	for (const status of [301, 304, 308]) {
		const response = new Response(null, { status });
		applyPageCachePolicy('/pricing', response, 'GET');
		expect(response.headers.get('cache-control'), String(status)).toContain('public');
	}
});
