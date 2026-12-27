<script lang="ts">
	import IdentityChecks from '$lib/components/IdentityChecks.svelte';
	import { getContext, onMount } from 'svelte';
	import { ACCOUNT_CONTEXT, type AccountContext } from '$lib/account-context';
	import { checkedJSON, LatestRequest, record, rows, text, publicError, RequestError } from '$lib/api/reliable';
	import { MutationIntent, MutationError, type RunOptions } from '$lib/api/mutation';
	import { settingsProfile, type SettingsProfile } from '$lib/api/onboarding-settings';
	import { productLabel } from '$lib/product-language';
	const account = getContext<AccountContext>(ACCOUNT_CONTEXT);
	let businessType = '',
		orgID = '',
		profile: SettingsProfile = { version: 0 },
		readiness: Readiness = { ready: false, state: '', requirements: [], missing: [] },
		permissions: Record<string, boolean> = {},
		terms = '',
		privacy = '',
		loading = true,
		busy = false,
		message = '',
		failure = '',
		needsSecurity = false;
	let repName = '',
		repTitle = '',
		contact = '',
		channel = 'email',
		challengeID = '',
		code = '';
	let loadError = '';
	const reads = new LatestRequest();
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- idempotency keys are never rendered
	const intents = new Map<string, MutationIntent>();
	type Requirement = { code: string; label: string; manage_path: string; complete: boolean };
	type Readiness = { ready: boolean; state: string; requirements: Requirement[]; missing: Requirement[] };
	type SetupResult = {
		profile?: SettingsProfile;
		readiness?: Readiness;
		challenge_id?: string;
		development_code?: string;
	};
	function summary(value: unknown): Readiness {
		const data = record(value);
		if (
			typeof data.ready !== 'boolean' ||
			typeof data.state !== 'string' ||
			!Array.isArray(data.missing) ||
			!Array.isArray(data.requirements)
		)
			throw new Error('Incomplete setup');
		const requirement = (value: unknown): Requirement => {
			const row = record(value);
			if (!text(row.code) || !text(row.label)) throw new Error('Incomplete step');
			const path = text(row.manage_path);
			if (
				typeof row.complete !== 'boolean' ||
				!(path.startsWith('/workspace/') || path.startsWith('/account/')) ||
				// eslint-disable-next-line no-control-regex -- the control characters are the input being rejected
				/[\\\x00-\x1f]/.test(path)
			)
				throw new Error('Incomplete step');
			return { code: text(row.code), label: text(row.label), manage_path: path, complete: row.complete };
		};
		const all = data.requirements.map(requirement),
			missing = data.missing.map(requirement);
		if (
			new Set(all.map((row) => row.code)).size !== all.length ||
			missing.length !== all.filter((row) => !row.complete).length ||
			missing.some((row) => row.complete || !all.some((item) => item.code === row.code && !item.complete))
		)
			throw new Error('Inconsistent setup progress');
		if (data.ready !== (missing.length === 0)) throw new Error('Inconsistent setup readiness');
		return { ready: data.ready, state: data.state, requirements: all, missing };
	}

	async function load() {
		const request = reads.begin();
		loading = true;
		loadError = '';
		try {
			const orgs = await checkedJSON(
				'/api/v1/organizations',
				rows('organizations', (value) => {
					const row = record(value),
						id = text(row.id);
					if (!id) throw new Error('Missing business');
					return { id, type: text(row.business_type) };
				}),
				{ signal: request.signal }
			);
			if (!request.current()) return;
			const selected = new URLSearchParams(location.search).get('organization');
			orgID = selected ? (orgs.some((o) => o.id === selected) ? selected : '') : (orgs[0]?.id ?? '');
			if (!orgID) {
				if (selected) throw new Error('Business access could not be verified');
				return;
			}
			businessType = orgs.find((o) => o.id === orgID)?.type ?? '';
			const d = await checkedJSON(
				`/api/v1/organizations/${encodeURIComponent(orgID)}/onboarding`,
				(value) => {
					const d = record(value);
					const permissions: Record<string, boolean> = {};
					for (const [key, value] of Object.entries(record(d.permissions))) {
						if (typeof value !== 'boolean') throw new Error('Incomplete permissions');
						permissions[key] = value;
					}
					return {
						profile: settingsProfile(d.profile),
						readiness: summary(d.readiness),
						permissions,
						terms: text(d.current_terms_version),
						privacy: text(d.current_privacy_version)
					};
				},
				{ signal: request.signal }
			);
			if (!request.current()) return;
			profile = d.profile;
			readiness = d.readiness;
			permissions = d.permissions;
			terms = d.terms;
			privacy = d.privacy;
			repName = String(profile.authorized_representative_name ?? '');
			repTitle = String(profile.authorized_representative_title ?? '');
		} catch (cause) {
			if (request.current()) loadError = publicError(cause, 'your setup');
		} finally {
			if (request.current()) loading = false;
		}
	}
	async function mutate(path: string, method: string, body: unknown, options: RunOptions = {}) {
		if (busy || loading || loadError || !orgID) return null;
		busy = true;
		message = '';
		failure = '';
		needsSecurity = false;
		try {
			const url = `/api/v1/organizations/${encodeURIComponent(orgID)}/onboarding/${path}`;
			let intent = intents.get(url);
			if (!intent) {
				intent = new MutationIntent(`onboarding:${account.userID}`, url);
				intents.set(url, intent);
			}
			const d = await intent.run(
				body,
				(value): SetupResult => {
					const d = record(value);
					if (path === 'contacts/challenges') {
						const challengeID = text(d.challenge_id);
						if (!challengeID || !Number.isFinite(Date.parse(text(d.expires_at)))) throw new Error('Incomplete code');
						return {
							challenge_id: challengeID,
							development_code: d.development_code === undefined ? undefined : text(d.development_code)
						};
					}
					return { profile: settingsProfile(d.profile), readiness: summary(d.readiness) };
				},
				method,
				options
			);
			if (d.profile && d.readiness) {
				profile = d.profile;
				readiness = d.readiness;
			}
			message = 'Saved. Your setup has been updated.';
			return d;
		} catch (cause) {
			failure = cause instanceof MutationError ? cause.message : publicError(cause, 'this setup step');
			needsSecurity =
				(cause instanceof MutationError || cause instanceof RequestError) && cause.code === 'step_up_required';
			return null;
		} finally {
			busy = false;
		}
	}
	async function saveRepresentative() {
		await mutate('representative', 'PATCH', { expected_version: profile.version, name: repName, title: repTitle });
	}
	// Asking for another code, or trying another one, is always safe: the server
	// checks each code against its own record. Someone whose first request timed
	// out can then switch contact at once. The contact and code are never stored.
	const codeRequest = (storedDetails: unknown): RunOptions => ({ guardedByRecord: true, storedDetails });
	async function requestContact() {
		const d = await mutate('contacts/challenges', 'POST', { identifier: contact, channel }, codeRequest({ channel }));
		if (d) {
			challengeID = d.challenge_id ?? '';
			code = d.development_code ?? '';
			message = 'Code sent. Enter it below.';
		}
	}
	async function verifyContact() {
		const d = await mutate(
			'contacts/verify',
			'POST',
			{
				identifier: contact,
				channel,
				challenge_id: challengeID,
				code
			},
			codeRequest({ channel, challenge_id: challengeID })
		);
		if (d) {
			challengeID = '';
			code = '';
			contact = '';
		}
	}
	async function submitKYB() {
		await mutate('kyb', 'POST', { expected_version: profile.version });
	}
	async function refreshKYB() {
		await mutate('kyb/reconcile', 'POST', {});
	}
	$: agreed = Boolean(terms && privacy) && profile.terms_version === terms && profile.privacy_version === privacy;
	async function acceptConsents() {
		await mutate('consents', 'POST', {
			expected_version: profile.version,
			terms_version: terms,
			privacy_version: privacy
		});
	}
	function simpleStep(code: string, label: string) {
		return (
			(
				{
					business_identity: 'Who runs this business',
					email_verified: 'Confirm your email',
					phone_verified: 'Confirm your phone number',
					kyb_approved: 'Check your business or your ID',
					settlement_verified: 'Where we send your money',
					billing_configured: 'How you pay Kredit fees',
					credit_policy: 'Your normal sale settings',
					current_consents: 'Agree to the terms',
					owner_mfa: 'Extra sign-in safety for you'
				} as Record<string, string>
			)[code] ?? label
		);
	}
	onMount(() => {
		void load();
		return () => reads.cancel();
	});
</script>

<svelte:head><title>Set up your account — Kredit</title></svelte:head>
<main class="shell workspace onboarding">
	<header>
		<p class="eyebrow">Set up your account</p>
		<h1>Set up your business.</h1>
		<p class="lede">
			Complete the checks needed to sell from this business. You can manage supplier purchases and prepare drafts while
			selling setup is in progress.
		</p>
		<p class="unregistered">
			<strong>No CAC? Choose “Not registered yet”.</strong> Confirm your identity and add a bank account in the same full
			name. You can sell to businesses or individuals once the setup checks are complete.
		</p>
	</header>
	{#if loading}<p>Opening your setup…</p>{:else if loadError}<p role="alert">{loadError}</p>
		<button onclick={load}>Try again</button>{:else if !orgID}<section class="card">
			<h2>Add your business first</h2>
			<p>Add your business details, then come back here.</p>
			<a href="/workspace/today">Go to my dashboard →</a>
		</section>{:else}
		<section class="activation">
			<div>
				<p class="eyebrow">Build your network</p>
				<h2>One setup for your business.</h2>
				<p>
					Complete the steps below, then invite distributors or retailers. Use the same workspace for supplier purchases
					and customer sales.
				</p>
			</div>
			<div>
				<a class="activation-cta" href={`/workspace/partners/customers?organization=${encodeURIComponent(orgID)}`}
					>Prepare your customer network →</a
				><small>Live sales remain subject to business, authority, bank and transaction checks.</small>
			</div>
		</section>
		<section class="readiness" class:ready={readiness.ready}>
			<div>
				<p class="eyebrow">Selling readiness</p>
				<h2>{readiness.ready ? 'Account setup complete' : productLabel(readiness.state, 'Finish the steps below')}</h2>
				<p>
					{readiness.ready
						? 'Your business setup is complete. We will check each sale and payment before it goes ahead.'
						: `${readiness.missing?.length ?? 0} thing${(readiness.missing?.length ?? 0) === 1 ? '' : 's'} still to do before selling setup is complete.`}
				</p>
			</div>
			<strong>{readiness.requirements.filter((r) => r.complete).length}/{readiness.requirements?.length}</strong>
		</section>
		{#if failure}<p class="error" role="alert">
				{failure}
				{#if needsSecurity}<a href="/account/security">Open security</a>{/if}
			</p>{/if}
		{#if message}<p class="notice" role="status">{message}</p>{/if}
		<section class="steps" aria-label="Setup progress">
			{#each readiness.requirements ?? [] as requirement (requirement.code)}<article class:done={requirement.complete}>
					<span>{requirement.complete ? '✓' : '○'}</span>
					<div>
						<strong>{simpleStep(requirement.code, requirement.label)}</strong>{#if !requirement.complete}<a
								href={`${requirement.manage_path}${requirement.manage_path.includes('?') ? '&' : '?'}organization=${encodeURIComponent(orgID)}`}
								>Do this now →</a
							>{/if}
					</div>
				</article>{/each}
		</section>
		<div class="forms">
			{#if permissions.business}<section class="card">
					<p class="step">1 · Who is in charge</p>
					<h2>Who is responsible for this business?</h2>
					<label>Full name<input disabled={busy} bind:value={repName} autocomplete="name" /></label><label
						>What do they do here?<input
							disabled={busy}
							bind:value={repTitle}
							placeholder="For example: owner or manager"
						/></label
					><button disabled={busy || !repName || !repTitle} onclick={saveRepresentative}>Save</button>
				</section>{/if}
			{#if permissions.consents}<section class="card">
					<p class="step">2 · Your phone or email</p>
					<h2>Confirm we can reach you</h2>
					<div class="row">
						<label
							>Send the code by<select disabled={busy || Boolean(challengeID)} bind:value={channel}
								><option value="email">Email</option><option value="phone">WhatsApp</option></select
							></label
						><label
							>Your email or phone number<input
								disabled={busy || Boolean(challengeID)}
								bind:value={contact}
								type={channel === 'phone' ? 'tel' : 'email'}
								autocomplete={channel === 'phone' ? 'tel' : 'email'}
								placeholder={channel === 'phone' ? '+234…' : 'you@business.com'}
							/></label
						>
					</div>
					{#if challengeID}<label
							>The six-digit code<input
								disabled={busy}
								bind:value={code}
								inputmode="numeric"
								autocomplete="one-time-code"
								pattern={'[0-9]{6}'}
								maxlength="6"
							/></label
						><button disabled={busy || !/^\d{6}$/.test(code)} onclick={verifyContact}>Confirm my {channel}</button
						><button
							disabled={busy}
							onclick={() => {
								challengeID = '';
								code = '';
								message = '';
								failure = '';
							}}>Use another contact or request a new code</button
						>{:else}<button disabled={busy || !contact} onclick={requestContact}>Send me the code</button>{/if}
				</section>{/if}
			{#if permissions.business}<section class="card">
					<p class="step">3 · Check your business</p>
					<h2>
						{businessType === 'unregistered_business' ? 'Verify the business owner' : 'Verify your registered business'}
					</h2>
					<p>
						<strong
							>{businessType === 'unregistered_business'
								? 'Not registered with CAC · Personal identity route'
								: 'Registered business · Business verification route'}</strong
						>
					</p>
					<p>
						Not registered? The owner completes a personal identity check using the full name saved above. Registered
						businesses complete business verification. We will never ask for your password or your bank PIN. Anybody who
						does is not us.
					</p>
					{#if profile.kyb_provider_reference && !['approved', 'rejected'].includes(profile.kyb_state ?? '')}<button
							disabled={busy}
							onclick={refreshKYB}>Check my status again</button
						>{:else}<button disabled={busy} onclick={submitKYB}>Start the check</button>{/if}<small
						>Where this stands: {productLabel(profile.kyb_state)}</small
					>
				</section>{/if}
			{#if permissions.consents}<section class="card">
					<p class="step">4 · The rules</p>
					<h2>Read what you are agreeing to</h2>
					<p>
						Please read the <a href={`/legal/terms?version=${encodeURIComponent(terms)}`}>terms</a> and the
						<a href={`/legal/privacy?version=${encodeURIComponent(privacy)}`}>privacy notice</a> before you agree to them.
					</p>
					<button disabled={busy || agreed || !terms || !privacy} onclick={acceptConsents}
						>{agreed ? 'Agreed' : 'I have read them and I agree'}</button
					>
				</section>{/if}
			<section class="card links">
				<p class="step">5 · Payments and security</p>
				<h2>Finish these before money moves</h2>
				<a href={`/workspace/settings/settlement?organization=${encodeURIComponent(orgID)}`}
					>Where we send your money →</a
				><a href={`/workspace/settings/billing?organization=${encodeURIComponent(orgID)}`}>How you pay Kredit fees →</a
				><a href="/account/security">Extra sign-in safety →</a>
			</section>
		</div>{/if}
	{#if orgID && !loading && !loadError}
		<IdentityChecks subjectID={orgID} personalOnly={businessType === 'unregistered_business'} />
	{/if}
</main>

<style>
	.onboarding header {
		max-width: 58rem;
	}
	.onboarding h1 {
		max-width: 30ch;
		font-family: var(--font-serif);
		font-size: clamp(1.75rem, 3.6vw, 2.45rem);
		font-weight: 500;
		line-height: 1.2;
		letter-spacing: -0.05em;
	}
	.unregistered {
		max-width: 50rem;
		line-height: 1.6;
		padding: 1rem;
		border-left: 4px solid var(--color-primary);
		background: var(--color-background);
	}
	.activation {
		display: grid;
		grid-template-columns: 1fr auto;
		gap: 3rem;
		align-items: center;
		margin: 2rem 0;
		padding: 1.5rem 1.7rem;
		color: var(--color-on-primary);
		background: var(--color-primary);
		box-shadow: 8px 8px 0 var(--color-primary);
	}
	.activation .eyebrow {
		color: var(--color-on-primary);
	}
	.activation h2 {
		margin: 0.4rem 0;
		font-family: var(--font-serif);
		font-size: clamp(2rem, 4vw, 3rem);
		font-weight: 500;
	}
	.activation p:last-child {
		max-width: 45rem;
		color: var(--color-on-primary-muted);
		line-height: 1.6;
	}
	.activation > div:last-child {
		display: grid;
		gap: 0.7rem;
		max-width: 18rem;
	}
	.activation-cta {
		display: inline-flex;
		padding: 0.85rem 1rem;
		background: var(--color-surface);
		color: var(--color-primary);
		font-weight: 850;
		text-decoration: none;
	}
	.activation small {
		color: var(--color-on-primary-muted);
		line-height: 1.45;
	}
	.readiness {
		display: flex;
		justify-content: space-between;
		align-items: center;
		margin: 2rem 0;
		padding: 1.4rem;
		border: 1px solid var(--color-warning);
		background: var(--color-surface);
	}
	.readiness.ready {
		border-color: var(--color-positive);
		background: var(--color-surface);
	}
	.readiness h2,
	.readiness p {
		margin: 0.2rem 0;
	}
	.readiness > strong {
		font-size: 2rem;
	}
	.steps {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 0.65rem;
		margin: 1.5rem 0;
	}
	.steps article {
		display: flex;
		gap: 0.7rem;
		padding: 0.9rem;
		border: 1px solid var(--color-border);
		background: var(--color-surface);
	}
	.steps article.done span {
		color: var(--color-positive);
	}
	.steps article div {
		display: grid;
		gap: 0.25rem;
	}
	.forms {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 1rem;
	}
	.card {
		display: grid;
		align-content: start;
		gap: 0.75rem;
		padding: 1.3rem;
		border: 1px solid var(--color-border);
		border-radius: 0;
		background: var(--color-surface);
	}
	.card h2,
	.card p {
		margin: 0;
	}
	.card label {
		display: grid;
		gap: 0.35rem;
		font-weight: 700;
	}
	.card input,
	.card select,
	.card button {
		box-sizing: border-box;
		width: 100%;
		padding: 0.75rem;
		border: 1px solid var(--color-border);
		border-radius: 0;
		font: inherit;
	}
	.card button {
		background: var(--color-primary);
		color: var(--color-on-primary);
		font-weight: 800;
		cursor: pointer;
	}

	.row {
		display: grid;
		grid-template-columns: 8rem 1fr;
		gap: 0.5rem;
	}
	.links a {
		font-weight: 750;
	}
	.step {
		color: var(--color-primary);
		font-weight: 800;
	}
	.notice {
		padding: 1rem;
		background: var(--color-background);
	}
	@media (max-width: 720px) {
		.activation,
		.steps,
		.forms {
			grid-template-columns: 1fr;
		}
		.activation {
			gap: 1rem;
			box-shadow: 6px 6px 0 var(--color-primary);
		}
		.activation > div:last-child {
			max-width: none;
		}
		.row {
			grid-template-columns: 1fr;
		}
		.readiness > strong {
			font-size: 1.4rem;
		}
	}
</style>
