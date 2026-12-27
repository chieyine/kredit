<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { read, Mutation, money, kobo } from '$lib/consumer';
	import { record, normalizeNigerianPhone, errorText } from '$lib/api/reliable';
	type Rules = {
		version: number;
		enabled: boolean;
		onboarding_kobo: number;
		activation_kobo: number;
		threshold_kobo: number;
		share_bps: number;
		share_months: number;
		initial_limit: number;
	};
	type Wallet = {
		earned_kobo: number;
		matured_kobo: number;
		paid_kobo: number;
		reserved_kobo: number;
		next_available_at: string | null;
	};
	type AgentDetails = {
		code: string;
		name: string;
		phone: string;
		status: string;
		onboarding_limit: number;
		version: number;
		bank_name: string;
		account_name: string;
		account_number: string;
	};
	type Agent = AgentDetails & { id: string; referrals: number; activated: number };
	type Referral = {
		id: string;
		business_name: string;
		created_at: string;
		terms: Omit<Rules, 'version' | 'enabled' | 'initial_limit'>;
		share_ends_at: string | null;
		blocked: boolean;
		progress: string;
		fees_kobo: number;
		checked_at: string | null;
		version: number;
	};
	type Earning = { id: string; kind: string; amount_kobo: number; reason: string; available_at: string };
	type Payout = {
		id: string;
		amount_kobo: number;
		bank_name: string;
		account_name: string;
		account_number: string;
		state: string;
		bank_reference: string | null;
		version: number;
	};
	const listKeys = ['agents', 'referrals', 'earnings', 'payouts'] as const;
	type ListKey = (typeof listKeys)[number];
	type Dashboard = {
		rules: Rules;
		self: AgentDetails | null;
		wallet: Wallet;
		agents: Agent[];
		referrals: Referral[];
		earnings: Earning[];
		payouts: Payout[];
		next: Partial<Record<ListKey, string>>;
	};
	/** Any record an admin can open for review; the rules review opens an empty one. */
	type Reviewable = {
		id?: string;
		version?: number;
		name?: string;
		business_name?: string;
		status?: string;
		onboarding_limit?: number;
		blocked?: boolean;
	};
	let { admin = false }: { admin?: boolean } = $props();
	let data = $state<Dashboard | null>(null),
		error = $state(''),
		message = $state(''),
		busy = $state(false),
		agent = $state(''),
		name = $state(''),
		phone = $state(''),
		bank = $state(''),
		accountName = $state(''),
		account = $state(''),
		consent = $state(false),
		selected = $state<Reviewable | null>(null),
		action = $state(''),
		reason = $state(''),
		reference = $state(''),
		status = $state('active'),
		limit = $state(20),
		blocked = $state(false);
	let onboarding = $state('1000'),
		activation = $state('2000'),
		threshold = $state('5000'),
		share = $state(10),
		months = $state(6),
		initial = $state(20),
		enabled = $state(true);
	const mutation = new Mutation();
	const endpoint = $derived(admin ? '/api/v1/ops/dsa' : '/api/v1/dsa');
	function decode(v: unknown): Dashboard {
		const d = record(v);
		for (const k of listKeys) if (!Array.isArray(d[k])) throw new Error('Referral records were incomplete.');
		const rules = record(d.rules);
		for (const k of [
			'version',
			'onboarding_kobo',
			'activation_kobo',
			'threshold_kobo',
			'share_bps',
			'share_months',
			'initial_limit'
		])
			if (!Number.isSafeInteger(rules[k])) throw new Error('Referral rules were incomplete.');
		if (typeof rules.enabled !== 'boolean') throw new Error('Referral rules were incomplete.');
		record(d.wallet);
		if (d.self !== null && d.self !== undefined) record(d.self);
		if (d.next !== undefined) record(d.next);
		// The lists and wallet are shaped by the server's SQL; the checks above
		// cover what this page computes with before trusting the rest.
		return { ...d, self: d.self ?? null, next: d.next ?? {} } as unknown as Dashboard;
	}
	async function load() {
		busy = true;
		error = '';
		try {
			data = decode(await read(endpoint + (agent ? '?agent=' + encodeURIComponent(agent) : '')));
			const r = data.rules;
			onboarding = String(r.onboarding_kobo / 100);
			activation = String(r.activation_kobo / 100);
			threshold = String(r.threshold_kobo / 100);
			share = r.share_bps / 100;
			months = r.share_months;
			initial = r.initial_limit;
			enabled = r.enabled;
			if (data.self) {
				name = data.self.name;
				phone = data.self.phone;
				bank = data.self.bank_name;
				accountName = data.self.account_name;
				account = data.self.account_number;
			}
		} catch (e) {
			error = errorText(e, 'Could not load referrals.');
		} finally {
			busy = false;
		}
	}
	async function more(key: ListKey) {
		const cursor = data?.next[key];
		if (!cursor) return;
		busy = true;
		error = '';
		try {
			// eslint-disable-next-line svelte/prefer-svelte-reactivity -- built and consumed within one request
			const p = new URLSearchParams();
			if (agent) p.set('agent', agent);
			p.set(key + '_before', cursor);
			const next = decode(await read(endpoint + '?' + p));
			if (data) {
				// Each list is appended with its own element type; a dynamic key
				// would widen the arrays to a union the template cannot use.
				if (key === 'agents') data.agents = [...data.agents, ...next.agents];
				else if (key === 'referrals') data.referrals = [...data.referrals, ...next.referrals];
				else if (key === 'earnings') data.earnings = [...data.earnings, ...next.earnings];
				else data.payouts = [...data.payouts, ...next.payouts];
				data.next[key] = next.next[key];
			}
		} catch (e) {
			error = errorText(e, 'Could not load the next page.');
		} finally {
			busy = false;
		}
	}
	async function send(body: unknown) {
		busy = true;
		error = '';
		try {
			const preparing = record(body).action === 'prepare';
			await mutation.send(endpoint, body, (value) => {
				const result = record(value);
				if (preparing ? typeof result.id !== 'string' || !result.id : result.saved !== true)
					throw new Error('Referral action confirmation was incomplete.');
				return result;
			});
			message = 'Saved. Reward qualification is refreshed automatically; payouts record completed bank transfers.';
			selected = null;
			await load();
		} catch (e) {
			error = errorText(e, 'The action was not confirmed.');
		} finally {
			busy = false;
		}
	}
	async function saveBank() {
		try {
			await send({
				action: data?.self ? 'bank' : 'enrol',
				version: data?.self?.version ?? data?.rules.version,
				name,
				phone: normalizeNigerianPhone(phone),
				bank_name: bank,
				account_name: accountName,
				account_number: account,
				consent
			});
		} catch (e) {
			error = errorText(e, 'Check your details.');
		}
	}
	function choose(row: Reviewable, what: string) {
		selected = row;
		action = what;
		reason = '';
		reference = '';
		status = row.status ?? 'active';
		limit = row.onboarding_limit ?? 20;
		blocked = row.blocked ?? false;
		void tick().then(() => document.getElementById('dsa-review')?.focus());
	}
	// Each action sends only its own fields. The server keeps what it is sent in
	// a permanent record, so an unsaved draft must not travel with it.
	function actionDetails(): Record<string, unknown> {
		if (action === 'agent') return { status, onboarding_limit: limit };
		if (action === 'referral') return { blocked };
		if (action === 'paid') return { bank_reference: reference };
		if (action !== 'rules') return {};
		if (typeof share !== 'number' || !Number.isFinite(share) || share < 0 || share > 50)
			throw new Error('Enter a fee share from 0% to 50%.');
		if (!Number.isInteger(months) || !Number.isInteger(initial))
			throw new Error('Enter whole numbers for the months and the reward limit.');
		return {
			rules: {
				version: data?.rules.version,
				enabled,
				onboarding_kobo: kobo(onboarding),
				activation_kobo: kobo(activation),
				threshold_kobo: kobo(threshold),
				share_bps: Math.round(share * 100),
				share_months: months,
				initial_limit: initial
			}
		};
	}
	async function confirm() {
		try {
			await send({ action, id: selected?.id, version: selected?.version, reason, ...actionDetails() });
		} catch (e) {
			error = errorText(e, 'Check the reward amounts.');
		}
	}
	async function retry() {
		busy = true;
		error = '';
		try {
			await mutation.retry();
			message = 'Previous action confirmed.';
			selected = null;
			await load();
		} catch (e) {
			error = errorText(e, 'Could not confirm the action.');
		} finally {
			busy = false;
		}
	}
	const date = (v: unknown) =>
		typeof v === 'string' ? new Date(v).toLocaleString('en-NG', { timeZone: 'Africa/Lagos' }) : 'Not yet';
	onMount(() => {
		void load();
	});
</script>

<main class="shell workspace feature-page dsa">
	<header class="feature-heading">
		<div>
			<p class="eyebrow">{admin ? 'Super admin · Growth' : 'Your agent account'}</p>
			<h1>{admin ? 'Field agents' : 'Your introductions. Your rewards.'}</h1>
			<p class="lede">
				{admin
					? 'Manage your agents, earned rewards and bank payouts.'
					: 'Introduce businesses you know. Follow their progress and your earnings here.'}
			</p>
		</div>
		<button class="secondary" disabled={busy} onclick={load}>{busy ? 'Refreshing…' : 'Refresh records'}</button>
	</header>
	<nav class="feature-tabs" aria-label="Field agent sections">
		<a href="#dsa-earnings">Earnings</a><a href="#dsa-businesses">Businesses</a><a href="#dsa-payouts">Payouts</a><a
			href="#dsa-details">{admin ? 'Agent controls' : 'Your details'}</a
		>
	</nav>
	{#if error}<p role="alert" class="error">{error}</p>
		{#if mutation.pending}<button disabled={busy} onclick={retry}>Retry the same unconfirmed action</button
			>{/if}{/if}{#if message}<p role="status">{message}</p>{/if}
	<p class="security-link">
		<a href="/account/security">Account safety →</a><span
			>Confirm your identity before changing details or payouts.</span
		>
	</p>
	{#if data}
		<section id="dsa-earnings" class="reward-summary">
			<p class="eyebrow">Your rewards</p>
			<h2>Earnings</h2>
			<div class="metric-grid">
				<p>Earned after adjustments<br /><strong>{money(data.wallet.earned_kobo)}</strong></p>
				<p>Paid<br /><strong>{money(data.wallet.paid_kobo)}</strong></p>
				<p>Reserved for bank payout<br /><strong>{money(data.wallet.reserved_kobo)}</strong></p>
				<p>
					Available before holds<br /><strong
						>{money(
							Math.max(
								0,
								Math.min(data.wallet.earned_kobo, data.wallet.matured_kobo) -
									data.wallet.paid_kobo -
									data.wallet.reserved_kobo
							)
						)}</strong
					>
				</p>
			</div>
			<p>
				Balance after paid and reserved payouts: {money(
					data.wallet.earned_kobo - data.wallet.paid_kobo - data.wallet.reserved_kobo
				)}. Next reward date: {date(data.wallet.next_available_at)}.
			</p>
		</section>
		<details class="programme-terms">
			<summary>How rewards work<span>How onboarding, activation and the fee share work</span></summary>
			<div class="disclosure-body">
				<p>
					{money(data.rules.onboarding_kobo)} for a new CAC-verified business whose owner confirms your introduction and completes
					contact and bank checks. {money(data.rules.activation_kobo)} after an accepted sale and at least {money(
						data.rules.threshold_kobo
					)} in eligible Kredit fees received. Then {data.rules.share_bps / 100}% of additional eligible fees for {data
						.rules.share_months} months.
				</p>
				<p>
					Fees exclude taxes, provider charges, waivers, refunds and reversals. Retailer-confirmed customer receipts
					alone do not qualify. Positive rewards have a seven-day hold and become due on the following Monday.
					Bank-detail changes also have a seven-day hold. Each referral keeps the terms recorded when its owner confirms
					it.
				</p>
				<p>
					CAC registration is a requirement for this onboarding reward, not for creating a Kredit account. One reward
					per legal business. No self-referrals, duplicate accounts or fabricated activity. Your initial onboarding
					reward limit is {data.self?.onboarding_limit ?? data.rules.initial_limit}; verified referrals above the limit
					wait until it is increased. Introductions must be confirmed within 30 days of business registration on Kredit
					and before its first accepted sale. Reversals can reduce your balance, including after a payout.
				</p>
				<p>
					This is a referral programme with no salary or guaranteed earnings. Use permission-based introductions, do not
					upload bank customer lists or claim a bank endorses Kredit. If employed elsewhere, confirm you are permitted
					to participate. You must not handle merchant sign-in codes or customer money.
				</p>
			</div>
		</details>
		{#if !admin}<section id="dsa-details">
				<p class="eyebrow">Profile & payment details</p>
				<h2>{data.self ? 'Your agent details' : 'Join the programme'}</h2>
				{#if data.self}<p class="agent-code">
						<span class="status" class:status-active={data.self.status === 'active'}>{data.self.status}</span><span
							>Your code <strong>{data.self.code}</strong></span
						>
					</p>
					<label
						>Your referral link<input
							readonly
							value={`https://kredit.ng/join?ref=${data.self.code}`}
							onclick={(e) => e.currentTarget.select()}
						/></label
					>{/if}
				<form
					onsubmit={(e) => {
						e.preventDefault();
						void saveBank();
					}}
				>
					<fieldset disabled={busy}>
						<div class="grid">
							<label>Full name<input bind:value={name} minlength="3" maxlength="120" required /></label><label
								>WhatsApp number<input bind:value={phone} type="tel" required /></label
							><label>Bank name<input bind:value={bank} minlength="3" maxlength="120" required /></label><label
								>Account name<input bind:value={accountName} minlength="3" maxlength="120" required /></label
							><label>Account number<input bind:value={account} pattern={'[0-9]{10}'} maxlength="10" required /></label>
						</div>
						<label
							><input type="checkbox" bind:checked={consent} required />I accept these terms, confirm these are my
							payout details and have permission to make these introductions.</label
						><button class="primary">{data.self ? 'Update my details' : 'Join and get my referral link'}</button>
					</fieldset>
				</form>
			</section>{/if}

		{#if admin}<section id="dsa-details">
				<p class="eyebrow">Your sales network</p>
				<h2>Agent controls</h2>
				<label>Filter by agent ID<input bind:value={agent} disabled={busy} /></label><button
					disabled={busy}
					onclick={load}>Apply filter</button
				><button
					disabled={busy}
					onclick={() => {
						agent = '';
						void load();
					}}>All agents</button
				>
				{#each data.agents as a (a.id)}<article>
						<h3>{a.name}</h3>
						<p>{a.phone} · {a.code} · {a.status}</p>
						<p>{a.referrals} businesses · {a.activated} activated · Onboarding reward limit: {a.onboarding_limit}</p>
						<p class="reference">{a.id}</p>
						<button disabled={busy} onclick={() => choose(a, 'agent')}>Status and limit</button><button
							disabled={busy}
							onclick={() => choose(a, 'prepare')}>Prepare available payout</button
						>
					</article>{/each}{#if data.next.agents}<button onclick={() => more('agents')} disabled={busy}
						>More agents</button
					>{/if}
				<details>
					<summary>Change future referral rewards</summary>
					<div class="grid">
						<label>Onboarding reward (₦)<input bind:value={onboarding} /></label><label
							>Activation reward (₦)<input bind:value={activation} /></label
						><label>Collected-fee threshold (₦)<input bind:value={threshold} /></label><label
							>Fee share (%)<input type="number" bind:value={share} min="0" max="50" step="0.01" /></label
						><label>Months<input type="number" bind:value={months} min="1" max="12" /></label><label
							>Initial onboarding reward limit<input type="number" bind:value={initial} min="1" max="1000" /></label
						>
					</div>
					<label><input type="checkbox" bind:checked={enabled} />Accept new agents and referrals</label><button
						disabled={busy}
						onclick={() => choose({}, 'rules')}>Review changes</button
					>
				</details>
			</section>{/if}
		<section id="dsa-businesses">
			<p class="eyebrow">Referral progress</p>
			<h2>Referred businesses</h2>
			{#each data.referrals as r, i (i)}<article>
					<h3>{r.business_name}</h3>
					<p>{r.progress}{r.blocked ? ' · Restricted' : ''}</p>
					<p>Eligible fees: {money(r.fees_kobo)} · Last checked: {date(r.checked_at)}</p>
					<p>Confirmed: {date(r.created_at)} · Share ends: {date(r.share_ends_at)}</p>
					<details>
						<summary>Agreed rewards</summary>
						<p>
							{money(r.terms.onboarding_kobo)} onboarding; {money(r.terms.activation_kobo)} after {money(
								r.terms.threshold_kobo
							)} in eligible fees; {r.terms.share_bps / 100}% for {r.terms.share_months} months.
						</p>
					</details>
					{#if admin}<button disabled={busy} onclick={() => choose(r, 'referral')}>Review restriction</button>{/if}
				</article>{:else}<div class="empty-state">
					<h3>Your next introduction starts here.</h3>
					<p>Businesses appear after their owner confirms your referral code.</p>
				</div>{/each}{#if data.next.referrals}<button onclick={() => more('referrals')} disabled={busy}
					>More businesses</button
				>{/if}
		</section>
		<section class="reward-history">
			<p class="eyebrow">Adjustments</p>
			<h2>Reward history</h2>
			{#each data.earnings as r, i (i)}<article>
					<strong>{money(r.amount_kobo)} · {r.kind}</strong>
					<p>{r.reason} · Due: {date(r.available_at)}</p>
				</article>{:else}<div class="empty-state">
					<h3>No rewards yet.</h3>
					<p>Once a reward qualifies, whether from onboarding, activation or the fee share, it shows up here.</p>
				</div>{/each}{#if data.next.earnings}<button onclick={() => more('earnings')} disabled={busy}
					>Older rewards</button
				>{/if}
		</section>
		<section id="dsa-payouts">
			<p class="eyebrow">Money sent to your bank</p>
			<h2>Payouts</h2>
			{#each data.payouts as p (p.id)}<article>
					<div class="record-heading">
						<strong>{money(p.amount_kobo)}</strong><span class="status" class:status-paid={p.state === 'paid'}
							>{p.state}</span
						>
					</div>
					<p>{p.bank_name} · {p.account_name} · {p.account_number}</p>
					<p class="reference">{p.id} · {p.bank_reference ?? 'Bank reference pending'}</p>
					{#if admin && p.state === 'pending'}<p>
							Check the receiving name in your bank before sending. This page records transfers; it does not send money.
							Refresh the agent balance before sending if rewards have changed.
						</p>
						<button disabled={busy} onclick={() => choose(p, 'paid')}>Record completed transfer</button><button
							disabled={busy}
							onclick={() => choose(p, 'cancel')}>Cancel unsent payout</button
						>{/if}
				</article>{:else}<div class="empty-state">
					<h3>No payouts recorded yet.</h3>
					<p>Prepared and completed transfers will appear here with their status.</p>
				</div>{/each}{#if data.next.payouts}<button onclick={() => more('payouts')} disabled={busy}
					>Older payouts</button
				>{/if}
		</section>
		{#if admin && selected}<section class="review" id="dsa-review" tabindex="-1">
				<h2>Review: {action}</h2>
				<p>{selected.name ?? selected.business_name ?? selected.id ?? 'Future reward settings'}</p>
				{#if action === 'prepare'}<p>
						Reserve this agent’s matured balance after refreshing fee evidence. Complete the bank transfer separately,
						then record its reference. Cancel the reservation if no transfer was sent.
					</p>{/if}
				<form
					onsubmit={(e) => {
						e.preventDefault();
						void confirm();
					}}
				>
					<fieldset disabled={busy}>
						{#if action === 'agent'}<label
								>Status<select bind:value={status}
									><option value="active">Active</option><option value="suspended">Suspended</option></select
								></label
							><label
								>Onboarding reward limit<input type="number" bind:value={limit} min="0" max="100000" required /></label
							>{/if}{#if action === 'referral'}<label
								><input type="checkbox" bind:checked={blocked} />Restrict this referral and reverse its rewards</label
							>{/if}{#if action === 'paid'}<label
								>Completed bank reference<input bind:value={reference} minlength="3" maxlength="200" required /></label
							>{/if}<label
							>Reason or completed bank evidence<textarea bind:value={reason} minlength="20" maxlength="2000" required
							></textarea></label
						><button class="primary">Confirm</button><button type="button" onclick={() => (selected = null)}
							>Go back</button
						>
					</fieldset>
				</form>
			</section>{/if}
	{:else}<div class="empty-state" role="status">
			<h2>{busy ? 'Loading your referral records…' : 'Records unavailable'}</h2>
			<p>{busy ? 'Checking your account and reward history.' : 'Use Refresh records to try again.'}</p>
		</div>{/if}
</main>
