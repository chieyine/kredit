import {
	checkedJSON,
	csrfHeader,
	randomKey,
	RequestError,
	UserFacingError,
	userCopyProblems,
	type Decoder
} from './reliable';

type StoredIntent = { version: 1; key: string; fingerprint: string; createdAt: string };
export class MutationError extends UserFacingError {
	outcome: 'not_sent' | 'rejected' | 'unknown';
	constructor(
		message: string,
		outcome: MutationError['outcome'],
		readonly recoveryReference = '',
		readonly code = ''
	) {
		super(recoveryReference ? `${message} Support reference: ${recoveryReference}.` : message);
		this.name = 'MutationError';
		this.outcome = outcome;
	}
}
export type RunOptions = {
	/**
	 * The fields that may be digested into browser storage. Pass this when the
	 * payload holds a value short enough to guess from its digest, such as a BVN,
	 * phone number or one-time code. The whole payload is then compared in memory
	 * only, and after a reload the server's keyed digest makes that comparison.
	 */
	storedDetails?: unknown;
	/**
	 * The server's own record stops this action taking effect twice under two
	 * keys, for example by checking an expected version. Changed details, or a
	 * request too old to retry, may then go out under a new key.
	 */
	guardedByRecord?: boolean;
	/** 409 codes that are the server's final answer, so the same key can add nothing. */
	settledCodes?: readonly string[];
};
function canonical(value: unknown): unknown {
	if (Array.isArray(value)) return value.map(canonical);
	if (value && typeof value === 'object')
		return Object.fromEntries(
			Object.entries(value)
				.filter(([, v]) => v !== undefined)
				.sort(([a], [b]) => a.localeCompare(b))
				.map(([k, v]) => [k, canonical(v)])
		);
	if (typeof value === 'number' && !Number.isFinite(value))
		throw new MutationError('Check the amount before continuing.', 'not_sent');
	return value;
}
/** Persist only a random request identity, timestamp and payload digest; never payment evidence or credentials. */
export class MutationIntent {
	private storage: Storage | null = null;
	private storageKey: string;
	private saved: StoredIntent | null = null;
	/** Digest of the whole payload last sent. Never stored. */
	private sentDigest = '';
	private blocked = false;
	private busy = false;
	private bornAt = new Date().toISOString();
	private url: string;
	constructor(scope: string, url: string, storage?: Storage) {
		this.url = url;
		this.storageKey = `kredit.intent.v1:${encodeURIComponent(scope)}:${encodeURIComponent(url)}`;
		try {
			this.storage = storage ?? (typeof window === 'undefined' ? null : window.sessionStorage);
			const raw = this.storage?.getItem(this.storageKey);
			if (raw) {
				const item = JSON.parse(raw) as Partial<StoredIntent>;
				if (
					item.version !== 1 ||
					typeof item.key !== 'string' ||
					!/^kredit-[0-9a-f]{32}$/.test(item.key) ||
					typeof item.fingerprint !== 'string' ||
					!/^[0-9a-f]{64}$/.test(item.fingerprint) ||
					typeof item.createdAt !== 'string' ||
					!Number.isFinite(Date.parse(item.createdAt))
				)
					this.blocked = true;
				else {
					this.saved = item as StoredIntent;
					this.bornAt = item.createdAt;
				}
			}
		} catch {
			this.blocked = true;
		}
	}
	get createdAt() {
		return this.bornAt;
	}
	get recoveryReference() {
		return this.saved?.key ?? '';
	}
	get unresolved() {
		return this.blocked || this.saved !== null;
	}
	private retain(item: StoredIntent) {
		if (!this.storage)
			throw new MutationError(
				'Your browser cannot keep this request safe. Enable site storage or use another browser before submitting.',
				'not_sent'
			);
		this.storage.setItem(this.storageKey, JSON.stringify(item));
		this.saved = item;
	}
	private clear() {
		try {
			this.storage?.removeItem(this.storageKey);
		} catch {
			this.blocked = true;
			throw new MutationError(
				'The response arrived, but this browser could not clear its saved request. Check the record before making another change.',
				'unknown',
				this.recoveryReference
			);
		}
		this.saved = null;
		this.sentDigest = '';
		this.bornAt = new Date().toISOString();
	}
	private async digest(method: string, body: string | undefined): Promise<string> {
		const bytes = new TextEncoder().encode(`${method}\n${this.url}\n${body ?? ''}`);
		return Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', bytes)), (byte) =>
			byte.toString(16).padStart(2, '0')
		).join('');
	}
	async run<T>(payload: unknown, decode: Decoder<T>, method = 'POST', options: RunOptions = {}): Promise<T> {
		if (this.busy) throw new MutationError('This request is still being checked.', 'not_sent');
		if (this.blocked)
			throw new MutationError(
				'An earlier request could not be verified. Check the record or contact support before submitting another.',
				'unknown',
				this.recoveryReference
			);
		if (typeof navigator !== 'undefined' && !navigator.onLine) {
			if (this.unresolved)
				throw new MutationError(
					'You are offline and an earlier request is still unconfirmed. Reconnect before checking its record or retrying the same details.',
					'unknown',
					this.recoveryReference
				);
			throw new MutationError('You are offline. This request has not been sent.', 'not_sent');
		}
		this.busy = true;
		let sent = false;
		let wasUnresolved = this.saved !== null;
		try {
			const body = payload === undefined ? undefined : JSON.stringify(canonical(payload));
			if (!globalThis.crypto?.subtle)
				throw new MutationError('Use an updated, secure browser to submit this request.', 'not_sent');
			const digest = await this.digest(method, body);
			const fingerprint =
				options.storedDetails === undefined
					? digest
					: await this.digest(method, JSON.stringify(canonical(options.storedDetails)));
			const changed =
				this.saved !== null &&
				(this.saved.fingerprint !== fingerprint || (this.sentDigest !== '' && this.sentDigest !== digest));
			const tooOld = this.saved !== null && Date.now() - Date.parse(this.saved.createdAt) > 15 * 60 * 1000;
			if (options.guardedByRecord && (changed || tooOld)) {
				this.clear();
				wasUnresolved = false;
			}
			if (this.saved && changed)
				throw new MutationError(
					'Your earlier request may already have completed. Check the record or retry with the same details before making a different request.',
					'unknown',
					this.recoveryReference
				);
			// Do not silently expire unknown requests and submit them under a fresh key.
			if (this.saved && tooOld)
				throw new MutationError(
					'This earlier request needs a record check. Do not submit it again; open the sale history or contact support.',
					'unknown',
					this.recoveryReference
				);
			const item: StoredIntent = this.saved ?? {
				version: 1,
				key: randomKey(),
				fingerprint,
				createdAt: new Date().toISOString()
			};
			this.retain(item);
			this.sentDigest = digest;
			sent = true;
			const result = await checkedJSON(this.url, decode, {
				method,
				headers: {
					...csrfHeader(),
					'Idempotency-Key': item.key,
					...(body === undefined ? {} : { 'Content-Type': 'application/json' })
				},
				body
			});
			this.clear();
			return result;
		} catch (error) {
			if (error instanceof MutationError) throw error;
			if (sent && error instanceof RequestError && error.status === 409 && error.code === 'purchase_changed') {
				this.clear();
				throw new MutationError('The record changed. Refresh it before making another change.', 'rejected');
			}
			if (sent && error instanceof RequestError && error.status === 409) {
				// This key already belongs to other details, so these were not acted on.
				const conflict = error.code === 'idempotency_conflict';
				const recorded = error.code === 'idempotency_access_changed';
				if (options.settledCodes?.includes(error.code) || (options.guardedByRecord && (conflict || recorded))) {
					this.clear();
					throw new MutationError(
						conflict
							? 'These details differ from your earlier request, so they were not used. Refresh the record, check the details and try again.'
							: recorded
								? error.message
								: 'This was not completed. Refresh the record to check its result before trying again.',
						'rejected',
						'',
						error.code
					);
				}
			}
			// This response is emitted only before a financial-review write occurs.
			if (
				sent &&
				error instanceof RequestError &&
				error.status === 409 &&
				error.code === 'financial_difference_unresolved'
			) {
				this.clear();
				throw new MutationError(
					'Financial discrepancy remains unresolved. Correct the underlying records before closing this review.',
					'rejected'
				);
			}
			// The server says it refused this change before making it. A sign-in,
			// permission, lock or rate-limit check can stop a retry before the
			// original is looked up, so those settle only a first attempt.
			if (
				sent &&
				error instanceof RequestError &&
				error.nothingChanged &&
				(!wasUnresolved || ![401, 403, 423, 429].includes(error.status))
			) {
				this.clear();
				throw new MutationError(
					error.status !== 409 || userCopyProblems.has(error.code)
						? error.message
						: 'This was not accepted, and nothing was changed. Refresh the record, check the details and try again.',
					'rejected',
					'',
					error.code
				);
			}
			if (
				sent &&
				!wasUnresolved &&
				error instanceof RequestError &&
				error.code !== 'invalid_response' &&
				[400, 401, 403, 404, 422].includes(error.status)
			) {
				this.clear();
				const message =
					error.status === 401
						? 'Your session has ended. Sign in again before continuing.'
						: error.status === 403
							? error.code === 'step_up_required'
								? 'Confirm your identity with your authenticator code, then try again.'
								: 'Your account cannot perform this action. Check your permissions.'
							: userCopyProblems.has(error.code)
								? error.message
								: 'The request was not accepted. Check the details and try again.';
				throw new MutationError(message, 'rejected', '', error.code);
			}
			// This retry was stopped before the original was looked up, so the
			// original may still have gone through.
			if (sent && error instanceof RequestError && [401, 403].includes(error.status))
				throw new MutationError(
					error.status === 401
						? 'Your session has ended, and your earlier request is still unconfirmed. Sign in again and check the record before making another change.'
						: error.code === 'step_up_required'
							? 'Your earlier request is still unconfirmed. Confirm it is you with your authenticator code, then retry the same details.'
							: 'Your earlier request is still unconfirmed, and your account could not retry it. Check the record before making another change.',
					'unknown',
					this.recoveryReference,
					error.code
				);
			throw new MutationError(
				sent
					? 'We have not confirmed the result. Check the record or retry the same request; do not submit it as a new request.'
					: 'This request has not been sent. Check your browser and connection.',
				sent ? 'unknown' : 'not_sent',
				sent ? this.recoveryReference : ''
			);
		} finally {
			this.busy = false;
		}
	}
}
