<script lang="ts">
	import { getContext, onMount } from 'svelte';
	import { ACCOUNT_CONTEXT, type AccountContext } from '$lib/account-context';
	import { MutationError, MutationIntent } from '$lib/api/mutation';
	import {
		checkedJSON,
		joinPages,
		optionalText,
		pageQuery,
		record,
		text,
		publicError,
		errorText
	} from '$lib/api/reliable';
	import VerifyIdentity from './VerifyIdentity.svelte';
	let {
		review = false,
		subjectID = '',
		subjectIDs,
		personalOnly = false
	}: { review?: boolean; subjectID?: string; subjectIDs?: string[]; personalOnly?: boolean } = $props();
	type Check = {
		subject_id: string;
		id: string;
		provider: string;
		kind: string;
		state: string;
		name: string;
		operation: string;
		version: number;
		document_id: string;
		verified_name: string;
		nin_status: string;
		cac_status: string;
	};
	let items = $state<Check[]>([]),
		loading = $state(true),
		busy = $state(false),
		error = $state(''),
		message = $state(''),
		consentVersion = $state(''),
		loadingMore = $state(false),
		next = $state('');
	let values = $state<Record<string, string>>({}),
		consents = $state<Record<string, boolean>>({}),
		decisions = $state<Record<string, string>>({});
	const account = getContext<AccountContext>(ACCOUNT_CONTEXT);
	const intents: Record<string, MutationIntent> = {};
	// Support references of unconfirmed requests, by check and action.
	let unconfirmed = $state<Record<string, string>>({});
	let unconfirmedUploads = $state<Record<string, { file: File; reference: string }>>({});
	function checkPath(item: Check) {
		return `/api/v1/identity/checks/${encodeURIComponent(item.provider)}/${encodeURIComponent(item.id)}`;
	}
	// Every action moves the check to a new version before the provider is
	// called, so a request saved against an older version is already settled.
	function intentFor(item: Check, action: string) {
		const scope = `${account.userID}:identity:${item.id}:v${item.version}:${action}`;
		return (intents[scope] ??= new MutationIntent(scope, checkPath(item)));
	}
	function showUnconfirmed() {
		const actions = review
			? ['approve', 'reject', 'retry']
			: ['phone_start', 'phone_verify', 'business_lookup', 'renew'];
		const found: Record<string, string> = {};
		for (const item of items)
			for (const action of actions) {
				const intent = intentFor(item, action);
				if (intent.unresolved) found[`${item.id}:${action}`] = intent.recoveryReference || 'Reference unavailable';
			}
		unconfirmed = found;
	}
	function unconfirmedReference(item: Check) {
		return Object.entries(unconfirmed).find(([key]) => key.startsWith(`${item.id}:`))?.[1] ?? '';
	}
	function actionLabel(item: Check, action: string, label: string) {
		return unconfirmed[`${item.id}:${action}`] ? 'Retry the same request' : label;
	}
	function reviewAction(item: Check) {
		return item.state === 'failed' ? 'retry' : (decisions[item.id] ?? 'approve');
	}
	async function load(before = '') {
		if (before) loadingMore = true;
		else loading = true;
		error = '';
		try {
			const result = await checkedJSON(
				`/api/v1/identity/checks${review ? '?review=true' : ''}${pageQuery(before, review ? '&' : '?')}`,
				(value) => {
					const body = record(value);
					if (!Array.isArray(body.cases)) throw new Error('Invalid verification checks');
					return {
						consent: text(body.consent_version),
						next: optionalText(body.next_before),
						items: body.cases.map((value) => {
							const c = record(value);
							if (!Number.isSafeInteger(c.version)) throw new Error('Invalid verification version');
							return {
								subject_id: typeof c.subject_id === 'string' ? c.subject_id : '',
								id: text(c.id),
								provider: text(c.provider),
								kind: text(c.kind),
								state: text(c.state),
								name: text(c.name),
								operation: text(c.operation),
								version: c.version as number,
								document_id: text(c.document_id),
								verified_name:
									typeof record(c.safe_result).verified_name === 'string'
										? text(record(c.safe_result).verified_name)
										: '',
								nin_status:
									typeof record(c.safe_result).nin_status === 'string' ? text(record(c.safe_result).nin_status) : '',
								cac_status:
									typeof record(c.safe_result).cac_status === 'string' ? text(record(c.safe_result).cac_status) : ''
							};
						})
					};
				}
			);
			items = before ? joinPages(items, result.items) : result.items;
			next = result.next;
			consentVersion = result.consent;
			showUnconfirmed();
		} catch (cause) {
			error = publicError(cause, 'Verification checks could not be loaded.');
		} finally {
			loading = loadingMore = false;
		}
	}
	async function act(item: Check, action: string) {
		if (busy) return;
		busy = true;
		error = '';
		message = '';
		try {
			const lookup = action === 'phone_start' || action === 'business_lookup';
			const details = {
				action,
				expected_version: item.version,
				consent_version: lookup && consents[item.id] ? consentVersion : ''
			};
			await intentFor(item, action).run(
				{
					...details,
					value: action === 'phone_verify' ? (values[item.id + ':otp'] ?? '') : lookup ? (values[item.id] ?? '') : '',
					evidence: review ? (values[item.id] ?? '') : ''
				},
				(value) => {
					if (record(value).saved !== true) throw new Error('The check was not confirmed.');
				},
				'POST',
				{
					// A phone number or code could be guessed from a stored digest.
					storedDetails: details,
					guardedByRecord: true,
					settledCodes: [
						'verification_incomplete',
						'verification_account_unavailable',
						'verification_action_unavailable'
					]
				}
			);
			values[item.id] = '';
			values[item.id + ':otp'] = '';
			message = 'Check saved. Refresh your business verification status to apply the result.';
			await load();
		} catch (cause) {
			if (cause instanceof MutationError && cause.outcome === 'rejected' && cause.code) {
				// The saved check says what happened. A code cannot be used twice.
				values[item.id + ':otp'] = '';
				await load();
			}
			error = errorText(cause, 'Verification was not confirmed. Refresh before trying again.');
			showUnconfirmed();
		} finally {
			busy = false;
		}
	}

	function documentPath(item: Check) {
		return `${checkPath(item)}/document`;
	}
	async function upload(item: Check, file: File | undefined) {
		if (!file || busy) return;
		if (file.size > 2 * 1024 * 1024) {
			error = 'Choose a PDF or image up to 2 MB.';
			return;
		}
		busy = true;
		error = '';
		message = '';
		let intent: MutationIntent | null = null;
		try {
			const content = await new Promise<string>((resolve, reject) => {
				const reader = new FileReader();
				reader.onload = () => resolve(String(reader.result).split(',')[1]);
				reader.onerror = () => reject(new Error('The file could not be read.'));
				reader.readAsDataURL(file);
			});
			// One unconfirmed upload must not block a different file for this check.
			const hash = Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', await file.arrayBuffer())), (b) =>
				b.toString(16).padStart(2, '0')
			).join('');
			intent = new MutationIntent(`${account.userID}:identity:${item.id}:document:${hash}`, documentPath(item));
			await intent.run(
				{ file_name: file.name, content_type: file.type, content_base64: content },
				(value) => text(record(record(value).document).id),
				'POST',
				// A later upload of the same file only replaces the attachment with itself.
				{ guardedByRecord: true, settledCodes: ['account_unavailable', 'attachment_incomplete'] }
			);
			delete unconfirmedUploads[item.id];
			message = 'Document saved. It must pass its safety check before review.';
			await load();
		} catch (cause) {
			if (intent?.unresolved) unconfirmedUploads[item.id] = { file, reference: intent.recoveryReference };
			else delete unconfirmedUploads[item.id];
			if (cause instanceof MutationError && cause.outcome === 'rejected' && cause.code) await load();
			error = errorText(cause, 'Document upload was not confirmed.');
		} finally {
			busy = false;
		}
	}
	async function openDocument(item: Check) {
		try {
			const link = await checkedJSON(documentPath(item) + '?download=true', (value) => {
				const url = new URL(text(record(value).url), location.origin);
				if (url.protocol !== 'https:' || url.username || url.password) throw new Error('Invalid document address');
				return url.href;
			});
			location.assign(link);
		} catch (cause) {
			error = publicError(cause, 'The document cannot be opened yet.');
		}
	}
	onMount(() => void load());
</script>

<section class="feature-page">
	<h2>{review ? 'Review identity and business authority' : 'Complete your verification'}</h2>
	<p>
		{review
			? 'Check the identity evidence and the document authorising this person to act for the business. Approval is recorded with your account and evidence reference.'
			: 'Unregistered traders verify their personal identity with a NIN-linked phone. Registered businesses also complete a CAC check. Never send your NIN or verification code to support.'}
	</p>
	{#if review}<VerifyIdentity />{/if}
	{#if message}<p role="status">{message}</p>{/if}{#if error}<p role="alert">{error}</p>{/if}
	<button disabled={busy || loading} onclick={() => load()}>Refresh saved checks</button>
	{#if loading}<p>Loading checks…</p>{:else if items.length === 0 && !error}<p>
			No saved interactive checks. Start or refresh your business verification first.
		</p>{/if}
	{#each items.filter((item) => (!subjectID || item.subject_id === subjectID) && (!subjectIDs || subjectIDs.includes(item.subject_id)) && (!personalOnly || item.kind === 'person')) as item (item.id)}<article
		>
			<h3>
				{item.kind === 'authority'
					? 'Authority to act for the business'
					: item.kind === 'person'
						? 'Personal identity'
						: 'Business registration'}
			</h3>
			<p>{item.name} · {item.state} · {item.provider}</p>
			{#if item.verified_name}<p>Provider-confirmed name: {item.verified_name}</p>{/if}{#if item.nin_status}<p>
					Identity evidence: {item.nin_status}
				</p>{/if}{#if item.cac_status}<p>Registration evidence: {item.cac_status}</p>{/if}{#if item.document_id}<button
					disabled={busy}
					onclick={() => openDocument(item)}>Open saved evidence document</button
				>{/if}{#if !review && !['verified', 'failed'].includes(item.state)}<label
					>Supporting authority or identity document (PDF or image, up to 2 MB)<input
						type="file"
						accept="application/pdf,image/jpeg,image/png"
						disabled={busy}
						onchange={(event) => void upload(item, event.currentTarget.files?.[0])}
					/></label
				>{/if}
			{#if unconfirmedUploads[item.id]}<p role="status">
					The upload of {unconfirmedUploads[item.id].file.name} is unconfirmed. Retry the same file, or refresh the saved
					checks. <a href="/contact">Contact support</a> with this reference:
					<code>{unconfirmedUploads[item.id].reference || 'Reference unavailable'}</code>.
				</p>
				<button disabled={busy} onclick={() => upload(item, unconfirmedUploads[item.id].file)}
					>Retry the same upload</button
				>{/if}
			{#if unconfirmedReference(item)}<p role="status">
					The last request is unconfirmed. Retry it with the same details, or refresh the saved checks. Changed details
					are sent as a new request. <a href="/contact">Contact support</a> with this reference:
					<code>{unconfirmedReference(item)}</code>.
				</p>{/if}
			{#if item.operation}<p>
					The last request is awaiting confirmation. Phone codes expire after five minutes; you can then request a new
					code. For a business lookup, support must review the saved request.
				</p>{/if}
			{#if !['verified', 'failed'].includes(item.state) || (review && item.state === 'failed')}
				{#if review}<form
						onsubmit={(event) => {
							event.preventDefault();
							void act(item, reviewAction(item));
						}}
					>
						{#if item.state === 'failed'}<p>
								Reopen this rejected check after reviewing the appeal. The previous decision remains in the audit
								history; fresh evidence is required.
							</p>{:else}<label
								>Decision<select bind:value={decisions[item.id]}
									><option value="approve">Approve with supporting evidence</option><option value="reject"
										>Reject</option
									><option value="retry">Release an interrupted lookup after evidence review</option></select
								></label
							>{/if}<label
							>Evidence reviewed<textarea
								bind:value={values[item.id]}
								required
								minlength="20"
								maxlength="2000"
								placeholder="Document reference, authority checked and reason. No identity numbers or secrets."
							></textarea></label
						>
						<p>
							Approval permits this check to satisfy account verification. The other required checks must also be
							current.
						</p>
						<button disabled={busy || (Boolean(item.operation) && decisions[item.id] !== 'retry')}
							>{actionLabel(item, reviewAction(item), 'Record decision')}</button
						>
					</form>
				{:else if item.state === 'expired'}<button disabled={busy} onclick={() => act(item, 'renew')}
						>{actionLabel(item, 'renew', 'Renew this check')}</button
					>{:else if item.kind === 'person'}<form
						onsubmit={(event) => {
							event.preventDefault();
							void act(item, 'phone_start');
						}}
					>
						<label
							>NIN-linked phone<input
								bind:value={values[item.id]}
								type="tel"
								autocomplete="tel"
								required
								maxlength="14"
							/></label
						><label
							><input type="checkbox" bind:checked={consents[item.id]} required />I authorise Mono to retrieve my
							NIN-linked identity for Kredit’s account checks.</label
						><button disabled={busy}>{actionLabel(item, 'phone_start', 'Send verification code')}</button>
					</form>
					<form
						onsubmit={(event) => {
							event.preventDefault();
							void act(item, 'phone_verify');
						}}
					>
						<label
							>Code received<input
								bind:value={values[item.id + ':otp']}
								inputmode="numeric"
								autocomplete="one-time-code"
								required
								pattern={'[0-9]{4,8}'}
							/></label
						><button disabled={busy}>{actionLabel(item, 'phone_verify', 'Verify code')}</button>
					</form>
				{:else if item.kind === 'business'}<form
						onsubmit={(event) => {
							event.preventDefault();
							void act(item, 'business_lookup');
						}}
					>
						<label>CAC registration number<input bind:value={values[item.id]} required maxlength="40" /></label><label
							><input type="checkbox" bind:checked={consents[item.id]} required />I authorise Kredit to check this
							business’s registration through Mono.</label
						><button disabled={busy || Boolean(item.operation)}
							>{actionLabel(item, 'business_lookup', 'Check registration')}</button
						>
					</form>
				{:else}<p>
						Support will review your authority to act for this business. Upload the signed authority document above.
					</p>
					<a href="/workspace/help">Contact support</a>{/if}
			{/if}
		</article>{/each}
	{#if next}<button disabled={busy || loading || loadingMore} onclick={() => load(next)}
			>{loadingMore ? 'Loading…' : 'Show older checks'}</button
		>{/if}
</section>

<style>
	section {
		margin-block: 1.5rem;
	}
	article {
		padding: 1.25rem;
		margin-top: 1rem;
		border: 1px solid var(--color-border);
		background: var(--color-surface);
	}
	form {
		margin-block: 1rem;
	}
	p {
		line-height: 1.6;
	}
	code {
		overflow-wrap: anywhere;
	}
</style>
