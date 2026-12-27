/** Explicit outcomes for unreliable networks. Financial writes are never retried automatically. */
export type Decoder<T> = (value: unknown) => T;
export type Resource<T> =
	| { state: 'loading'; scope: string }
	| { state: 'ready'; scope: string; data: T; checkedAt: string }
	| { state: 'error'; scope: string; message: string; status: number };

/** Explicitly authored client guidance; never construct this from server diagnostics. */
export class UserFacingError extends Error {}

export class RequestError extends Error {
	status: number;
	code: string;
	/** The server confirmed that it refused the change before making it. */
	nothingChanged: boolean;
	constructor(message: string, status = 0, code = 'request_unavailable', nothingChanged = false) {
		super(message);
		this.name = 'RequestError';
		this.status = status;
		this.code = code;
		this.nothingChanged = nothingChanged;
	}
}
export function record(value: unknown): Record<string, unknown> {
	if (!value || typeof value !== 'object' || Array.isArray(value))
		throw new RequestError('The response was incomplete.', 0, 'invalid_response');
	return value as Record<string, unknown>;
}
export function text(value: unknown): string {
	if (typeof value !== 'string') throw new RequestError('The response was incomplete.', 0, 'invalid_response');
	return value;
}
/** A string field that may be absent: missing or non-string values read as ''. */
export function optionalText(value: unknown): string {
	return typeof value === 'string' ? value : '';
}
/** A numeric field that may be absent: missing or non-finite values read as 0. */
export function optionalNumber(value: unknown): number {
	return typeof value === 'number' && Number.isFinite(value) ? value : 0;
}
export function rows<T>(key: string, decode: Decoder<T>): Decoder<T[]> {
	return (value) => {
		const list = record(value)[key];
		if (!Array.isArray(list)) throw new RequestError('We could not verify this list.', 0, 'invalid_response');
		return list.map(decode);
	};
}
/** One page of a list, and the mark to send as `before` for the page after it. */
export function pageOf<T>(key: string, decode: Decoder<T>): Decoder<{ items: T[]; next: string }> {
	return (value) => ({ items: rows(key, decode)(value), next: optionalText(record(value).next_before) });
}
/** Adds a page below the rows on screen. A row that moved between pages is shown once. */
export function joinPages<T extends { id: string }>(shown: T[], more: T[]): T[] {
	const known = new Set(shown.map((item) => item.id));
	return [...shown, ...more.filter((item) => !known.has(item.id))];
}
/** The query that asks for the page after `before`; nothing for the first page. */
export function pageQuery(before: string, joiner = '?'): string {
	return before ? `${joiner}before=${encodeURIComponent(before)}` : '';
}
/**
 * The sentence to show for a caught error. Errors thrown by our own code carry
 * text written for the person. Browser failures do not: a dropped connection,
 * a timeout or a garbled response arrives as "Failed to fetch" or similar, so
 * those show the caller's own sentence instead.
 */
export function errorText(cause: unknown, fallback: string): string {
	if (!(cause instanceof Error)) return fallback;
	if (cause instanceof TypeError || cause instanceof SyntaxError) return fallback;
	if (cause.name === 'AbortError' || cause.name === 'TimeoutError') return fallback;
	return cause.message || fallback;
}
export function publicError(error: unknown, subject = 'these details'): string {
	if (error instanceof UserFacingError) return error.message;
	if (error instanceof RequestError && ['idempotency_access_changed', 'idempotency_ambiguous'].includes(error.code))
		return refusal(error.status, error.code);
	if (error instanceof RequestError && error.status === 401)
		return 'Your session has ended. Sign in again to continue.';
	// A missing second step is not a missing permission: say what to do.
	if (error instanceof RequestError && error.code === 'step_up_required')
		return 'Confirm it is you with your authenticator code, then try again.';
	if (error instanceof RequestError && error.status === 403)
		return 'Your account does not have permission to open these details.';
	if (error instanceof RequestError && error.status === 429) return 'Too many requests. Wait a moment, then try again.';
	// Callers pass either what was being read ("your team") or, for an action,
	// the whole sentence to show ("The change is unconfirmed. Refresh…").
	if (/[.!?]$/.test(subject)) return subject;
	return `We could not check ${subject}. Check your connection and try again.`;
}
export async function boundedFetch(url: string, init: RequestInit = {}, timeoutMs = 20000): Promise<Response> {
	// fetch resolves when headers arrive. Keep cancellation active while the
	// caller consumes the body, including cancellation after this function returns.
	const deadline = AbortSignal.timeout(timeoutMs);
	const signal = init.signal ? AbortSignal.any([init.signal, deadline]) : deadline;
	return fetch(url, { ...init, credentials: 'include', cache: 'no-store', signal });
}
/**
 * Problems whose detail the API writes for the person acting (for example a
 * consumer-sale rule such as "payment time must be after acceptance"). Every
 * other detail is treated as internal and never shown.
 */
export const userCopyProblems = new Set([
	'purchase_action_invalid',
	'purchase_invalid',
	'collection_not_reversed',
	'consumer_bank_unconfirmed',
	'order_debt_not_active',
	'payment_claim_already_recorded',
	'payment_claim_reference_used',
	'payment_reference_used',
	'supplier_not_ready',
	'supplier_onboarding_required'
]);
function refusal(status: number, code: string): string {
	if (code === 'idempotency_access_changed')
		return 'This request was already recorded. Refresh the record to check its result before making another change.';
	if (code === 'idempotency_ambiguous')
		return 'This request needs review. Contact support with the request key before submitting it again.';
	if (code === 'mfa_invalid') return 'That authenticator code did not work. Check the six digits and try again.';
	if (code === 'recovery_codes_unavailable')
		return 'Backup codes could not be created. Refresh your safety settings and try again.';
	if (status === 401) return 'Your session has ended. Sign in again to continue.';
	if (code === 'step_up_required') return 'Confirm it is you with your authenticator code, then try again.';
	if (status === 403) return 'This business is not available to your account.';
	if (status === 404 || status === 410)
		return 'We could not find this. It may have been removed or the link has expired.';
	if (status === 423)
		return 'Changes like this are paused on this account right now. Contact Kredit support if you are not sure why.';
	if (status === 409) return 'This changed while you were working on it. Refresh the page and try again.';
	if (status === 429) return 'Too many requests. Wait a moment, then try again.';
	if (status >= 500) return 'Kredit could not finish this just now. Try again in a moment.';
	return 'This was not accepted. Check the details and try again.';
}
export async function checkedJSON<T>(url: string, decode: Decoder<T>, init: RequestInit = {}): Promise<T> {
	// Keep this deadline alive through body decoding, not merely until headers arrive.
	const controller = new AbortController();
	const abort = () => controller.abort();
	if (init.signal?.aborted) abort();
	else init.signal?.addEventListener('abort', abort, { once: true });
	const timer = setTimeout(abort, 20000);
	try {
		const response = await fetch(url, {
			...init,
			credentials: 'include',
			cache: 'no-store',
			signal: controller.signal
		});
		let payload: unknown;
		try {
			payload = response.status === 204 ? {} : await response.json();
		} catch {
			throw new RequestError(
				'We could not verify the response.',
				response.ok ? 0 : response.status,
				'invalid_response'
			);
		}
		if (!response.ok) {
			const problem =
				payload && typeof payload === 'object' && !Array.isArray(payload) ? (payload as Record<string, unknown>) : {};
			const code =
				typeof problem.code === 'string'
					? problem.code
					: typeof problem.title === 'string'
						? problem.title
						: 'request_unavailable';
			// Storage/provider diagnostics are not safe public copy, but many pages
			// show this message as it stands, so it says what kind of refusal it was.
			const written = userCopyProblems.has(code) && typeof problem.detail === 'string' ? problem.detail : '';
			throw new RequestError(
				written || refusal(response.status, code),
				response.status,
				code,
				problem.executed === false
			);
		}
		return decode(payload);
	} finally {
		clearTimeout(timer);
		init.signal?.removeEventListener('abort', abort);
	}
}
export async function readResource<T>(
	scope: string,
	url: string,
	decode: Decoder<T>,
	signal?: AbortSignal,
	subject = 'these details'
): Promise<Resource<T>> {
	try {
		return {
			state: 'ready',
			scope,
			data: await checkedJSON(url, decode, { signal }),
			checkedAt: new Date().toISOString()
		};
	} catch (error) {
		return {
			state: 'error',
			scope,
			message: publicError(error, subject),
			status: error instanceof RequestError ? error.status : 0
		};
	}
}
/** A business switch or teardown invalidates every older response. */
export class LatestRequest {
	private controller: AbortController | null = null;
	private generation = 0;
	begin() {
		this.cancel();
		const generation = this.generation;
		const controller = new AbortController();
		this.controller = controller;
		return { signal: controller.signal, current: () => generation === this.generation && !controller.signal.aborted };
	}
	cancel() {
		this.generation += 1;
		this.controller?.abort();
		this.controller = null;
	}
}
export function randomKey(): string {
	if (!globalThis.crypto?.getRandomValues)
		throw new RequestError('This browser cannot securely submit the request. Use an updated browser.');
	return `kredit-${Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, '0')).join('')}`;
}
export function csrfHeader(): Record<string, string> {
	if (typeof document === 'undefined') return {};
	const raw = document.cookie
		.split(';')
		.map((cookie) => cookie.trim())
		.find((cookie) => cookie.startsWith('kredit_csrf='));
	const token = raw ? raw.slice('kredit_csrf='.length) : '';
	return token ? { 'X-CSRF-Token': token } : {};
}
export function clearPrivateBrowserData(): void {
	if (typeof window === 'undefined') return;
	for (const storage of [() => window.sessionStorage, () => window.localStorage]) {
		try {
			const store = storage();
			for (let index = store.length - 1; index >= 0; index -= 1) {
				const key = store.key(index);
				// Everything Kredit writes about a person or their business goes when
				// they sign out. An allowlist of exact keys silently kept anything a
				// later feature added, which is how private customer notes came to
				// outlive the session on a shared phone. The rule is now the reverse:
				// our namespace is cleared, apart from the two device preferences that
				// contain nothing about anybody.
				if (!key || !/^kredit[.:_-]/.test(key)) continue;
				if (key === 'kredit:low-data') continue;
				store.removeItem(key);
			}
		} catch {
			/* Server revocation remains authoritative when browser storage is unavailable. */
		}
	}
}
export function safeNext(value: string | null, origin: string): string {
	// eslint-disable-next-line no-control-regex -- the control characters are the input being rejected
	if (!value || !value.startsWith('/') || value.startsWith('//') || /[\\\x00-\x1f]/.test(value)) return '/start';
	try {
		const parsed = new URL(value, origin);
		return parsed.origin === origin && parsed.pathname !== '/signin' && !parsed.pathname.startsWith('/signin/')
			? parsed.pathname + parsed.search + parsed.hash
			: '/start';
	} catch {
		return '/start';
	}
}
const LOOPBACK_HOST = /^(?:localhost|127(?:\.\d+){3}|\[::1\])$/;
/**
 * A customer invitation link that is safe to share as a Kredit link. The API
 * builds it from its public address, which may be the same site with or without
 * "www", or another local port in development. Any other site is refused.
 */
export function customerInvitationURL(value: unknown, here = location.origin): string {
	const page = new URL(here);
	let link: URL;
	try {
		link = new URL(text(value), page);
	} catch {
		throw new UserFacingError('The customer link could not be checked. Contact Kredit support.');
	}
	const site = (host: string) => host.replace(/^www\./, '');
	const sameSite =
		link.origin === page.origin ||
		(link.protocol === 'https:' && !link.port && !page.port && site(link.hostname) === site(page.hostname)) ||
		(LOOPBACK_HOST.test(link.hostname) && LOOPBACK_HOST.test(page.hostname));
	if (
		!sameSite ||
		!['https:', 'http:'].includes(link.protocol) ||
		(page.protocol === 'https:' && link.protocol !== 'https:') ||
		link.username ||
		link.password ||
		!/^\/buyer-invitations\/[^/]+$/.test(link.pathname)
	)
		throw new UserFacingError('The customer link could not be checked. Contact Kredit support.');
	return link.href;
}
export function normalizeNigerianPhone(value: string): string {
	const compact = value.trim().replace(/[\s()-]/g, '');
	if (/^0\d{10}$/.test(compact)) return '+234' + compact.slice(1);
	if (/^234\d{10}$/.test(compact)) return '+' + compact;
	if (/^\+234\d{10}$/.test(compact)) return compact;
	throw new RequestError(
		'Enter an 11-digit Nigerian phone number, or a number starting with +234.',
		400,
		'invalid_phone'
	);
}
