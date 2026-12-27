<script lang="ts">
	const safeguards = [
		[
			'Login codes protect your account',
			'Signing in or approving anything that moves money requires a one-time code. Do not share that code with anyone, even if they say they are calling from support.'
		],
		[
			'Every naira and kobo is exact',
			'Every amount is stored in exact kobo, never rounded. Payment references prevent the same transfer from being counted twice.'
		],
		[
			'Only you run your business account',
			'Your workspace belongs to you. Buyers only see their own agreements, and private upload links expire automatically.'
		],
		[
			'Every change leaves a trail',
			'Every edit, approval, or payment is logged with who did it and when, so nobody can argue over what changed.'
		],
		[
			'No surprise bank debits',
			'We only debit an account when the buyer already set up a mandate, the due date and grace days have passed, and there is no dispute on those goods.'
		],
		[
			'Direct help when something looks off',
			'If a payment or sale looks wrong, open a support request with the Kredit reference. Never send us your password, OTP, or bank PIN.'
		]
	];
</script>

<main class="trust-page">
	<section class="trust-hero shell">
		<div>
			<h1>How we protect your account.</h1>
		</div>
		<div class="hero-side">
			<p>
				Login codes, private customer lists, and a full record of every action. If you see anything you did not approve,
				report it right away.
			</p>
			<dl>
				<div>
					<dt>Your business</dt>
					<dd>Only you control it</dd>
				</div>
				<div>
					<dt>Every sale</dt>
					<dd>Logged step by step</dd>
				</div>
				<div>
					<dt>Any issue</dt>
					<dd>Send the reference for review</dd>
				</div>
			</dl>
		</div>
	</section>

	<section class="safeguards shell">
		<div class="section-head">
			<h2>How your account stays safe.</h2>
		</div>
		<div class="safeguard-list">
			{#each safeguards as [title, body], index (index)}<article>
					<span>0{index + 1}</span>
					<h3>{title}</h3>
					<p>{body}</p>
				</article>{/each}
		</div>
	</section>

	<section class="boundaries-section">
		<div class="shell boundaries">
			<article>
				<span>Links you share</span>
				<h2>Shared receipts hide private details.</h2>
				<p>
					A receipt you forward does not show full names, bank details, or private notes. But a private buyer link or
					waybill link is only for the person you are trading with — do not forward it to a group.
				</p>
			</article>
			<article>
				<span>When a debit is delayed</span>
				<h2>We check before trying again.</h2>
				<p>
					If a bank debit is delayed, we do not just fire another one. We ask the bank what happened to the first one
					before trying again.
				</p>
			</article>
		</div>
	</section>

	<section class="reporting shell">
		<div>
			<h2>Notice something strange?</h2>
		</div>
		<div>
			<p>
				Tell us what happened. Never send your password, one-time code, recovery code or bank details, to us or to
				anyone who calls claiming to be from Kredit.
			</p>
			<a href="/legal/complaints">Report a problem <span aria-hidden="true">→</span></a>
		</div>
	</section>

	<aside class="release shell">
		<strong>Before you act</strong>
		<p>
			Look at the sale, the amount and where the payment stands. Private links and sign-in codes are yours alone. Our
			support will never ask you for your bank PIN or a one-time code.
		</p>
	</aside>
</main>

<style>
	.trust-page {
		color: var(--color-foreground);
		background: var(--color-surface);
	}
	.trust-hero {
		display: grid;
		grid-template-columns: 1.35fr 0.65fr;
		gap: clamp(4rem, 10vw, 10rem);
		align-items: end;
		padding-top: clamp(5rem, 10vw, 9rem);
		padding-bottom: clamp(6rem, 10vw, 9rem);
	}
	.trust-hero h1 {
		max-width: 11ch;
		margin: 1.1rem 0 0;
		font-family: var(--font-serif);
		font-size: clamp(4rem, 8vw, 7.5rem);
		font-weight: 500;
		line-height: 0.88;
		letter-spacing: -0.065em;
	}
	.hero-side {
		padding-top: 1.2rem;
		border-top: 1px solid var(--color-foreground);
	}
	.hero-side > p {
		margin: 0 0 2rem;
		color: var(--color-muted);
		font-size: 1.05rem;
		line-height: 1.7;
	}
	.hero-side dl {
		margin: 0;
	}
	.hero-side dl div {
		display: flex;
		justify-content: space-between;
		gap: 2rem;
		padding: 0.75rem 0;
		border-top: 1px solid var(--color-border);
	}
	.hero-side dt {
		color: var(--color-muted);
		font-size: 0.72rem;
	}
	.hero-side dd {
		margin: 0;
		font-size: 0.76rem;
		font-weight: 760;
	}
	.safeguards {
		padding-top: 8rem;
		padding-bottom: 9rem;
		border-top: 1px solid var(--color-border);
	}
	.section-head {
		display: grid;
		grid-template-columns: 0.55fr 1.45fr;
		gap: 3rem;
	}
	.section-head h2 {
		max-width: 12ch;
		margin: 0;
		font-family: var(--font-serif);
		font-size: clamp(3.2rem, 6vw, 6rem);
		font-weight: 500;
		line-height: 0.92;
		letter-spacing: -0.055em;
	}
	.safeguard-list {
		display: grid;
		grid-template-columns: repeat(3, 1fr);
		margin-top: 5rem;
		border-top: 1px solid var(--color-border);
		border-left: 1px solid var(--color-border);
	}
	.safeguard-list article {
		min-height: 15rem;
		padding: 1.6rem;
		border-right: 1px solid var(--color-border);
		border-bottom: 1px solid var(--color-border);
	}
	.safeguard-list span {
		color: var(--color-primary);
		font-size: 0.68rem;
		font-weight: 800;
	}
	.safeguard-list h3 {
		margin: 3.5rem 0 0.7rem;
		font-family: var(--font-serif);
		font-size: 1.35rem;
		font-weight: 500;
	}
	.safeguard-list p {
		margin: 0;
		color: var(--color-muted);
		line-height: 1.65;
	}
	.boundaries-section {
		padding: 8rem 0;
		color: var(--color-foreground);
		background: var(--color-surface-muted);
	}
	.boundaries {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 0;
		border-top: 1px solid var(--color-border);
		border-left: 1px solid var(--color-border);
	}
	.boundaries article {
		min-height: 23rem;
		padding: clamp(2rem, 5vw, 4rem);
		border-right: 1px solid var(--color-border);
		border-bottom: 1px solid var(--color-border);
	}
	.boundaries span {
		color: var(--color-muted);
		font-size: 0.68rem;
		font-weight: 800;
		letter-spacing: 0.1em;
	}
	.boundaries h2 {
		max-width: 13ch;
		margin: 5rem 0 1.2rem;
		font-family: var(--font-serif);
		font-size: clamp(2.4rem, 4vw, 4rem);
		font-weight: 500;
		line-height: 0.98;
		letter-spacing: -0.045em;
	}
	.boundaries p {
		max-width: 31rem;
		margin: 0;
		color: var(--color-muted);
		line-height: 1.7;
	}
	.reporting {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: clamp(4rem, 10vw, 10rem);
		padding-top: 9rem;
		padding-bottom: 8rem;
	}
	.reporting h2 {
		max-width: 13ch;
		margin: 1rem 0 0;
		font-family: var(--font-serif);
		font-size: clamp(3rem, 5vw, 5rem);
		font-weight: 500;
		line-height: 0.95;
		letter-spacing: -0.05em;
	}
	.reporting > div:last-child {
		padding-top: 1.2rem;
		border-top: 1px solid var(--color-foreground);
	}
	.reporting p {
		margin: 0 0 2rem;
		color: var(--color-muted);
		line-height: 1.7;
	}
	.reporting a {
		display: inline-flex;
		gap: 3rem;
		padding: 1rem 1.2rem;
		color: var(--color-on-primary);
		background: var(--color-primary);
		font-weight: 760;
		text-decoration: none;
	}
	.reporting a span {
		color: var(--color-accent-ink);
	}
	.release {
		display: grid;
		grid-template-columns: 0.4fr 1.6fr;
		gap: 3rem;
		margin-bottom: 8rem;
		padding-top: 1.3rem;
		border-top: 3px solid var(--color-accent-ink);
	}
	.release p {
		max-width: 47rem;
		margin: 0;
		color: var(--color-muted);
		line-height: 1.7;
	}
	@media (max-width: 800px) {
		.trust-hero,
		.section-head,
		.reporting {
			grid-template-columns: 1fr;
			gap: 2.5rem;
		}
		.hero-side {
			max-width: 32rem;
		}
		.safeguard-list {
			grid-template-columns: 1fr 1fr;
		}
	}
	@media (max-width: 560px) {
		.trust-hero {
			padding-top: 4rem;
		}
		.safeguards,
		.boundaries-section,
		.reporting {
			padding-top: 6rem;
			padding-bottom: 6rem;
		}
		.safeguard-list,
		.boundaries,
		.release {
			grid-template-columns: 1fr;
		}
		.safeguard-list article {
			min-height: auto;
		}
		.safeguard-list h3 {
			margin-top: 2rem;
		}
		.boundaries article {
			min-height: auto;
		}
		.boundaries h2 {
			margin-top: 3rem;
		}
		.release {
			gap: 1rem;
			margin-bottom: 6rem;
		}
	}
</style>
