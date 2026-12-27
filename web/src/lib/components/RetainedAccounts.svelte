<script lang="ts">
	import OwnerDialog from './OwnerDialog.svelte';
	type Account = {
		api_key?: string;
		contract_code?: string;
		adapter?: string;
		partial?: boolean;
		name: string;
		endpoint: string;
		token: string;
		webhook_secret: string;
	};
	let {
		value = $bindable(''),
		disabled = false,
		identity = false
	}: { value: string | number | boolean; disabled?: boolean; identity?: boolean } = $props();
	// Rows keep their own identity, so removing one never moves another's typing.
	type Row = { id: number; account: Account };
	let accounts = $state<Row[]>([]),
		error = $state(''),
		removing = $state<Row | null>(null);
	let nextID = 0;
	/** What this form last wrote, so its own edits are not read back as new input. */
	let written: string | null = null;
	$effect(() => {
		if (value === written) return;
		written = null;
		try {
			const parsed = JSON.parse(typeof value === 'string' && value ? value : '[]');
			if (!Array.isArray(parsed)) throw new Error('Invalid accounts');
			if (parsed.length > 8) {
				error = `There are ${parsed.length} saved accounts, but only 8 can be edited here. Contact technical support.`;
				return;
			}
			accounts = parsed.map((item) => {
				if (
					!item ||
					typeof item.name !== 'string' ||
					typeof item.endpoint !== 'string' ||
					typeof item.token !== 'string' ||
					typeof item.webhook_secret !== 'string'
				)
					throw new Error('Invalid account');
				return { id: nextID++, account: item };
			});
			error = '';
		} catch {
			error = 'Saved accounts could not be read. Refresh the settings before editing.';
		}
	});
	function changed() {
		written = JSON.stringify(accounts.map((row) => row.account));
		value = written;
	}
	/** Details the chosen adapter does not use must not be saved with it. */
	function changeAdapter(account: Account) {
		if (['flutterwave', 'monnify'].includes(account.adapter ?? '')) account.endpoint = '';
		if (account.adapter !== 'monnify') {
			delete account.api_key;
			delete account.contract_code;
		}
		if (account.adapter !== 'mono') delete account.partial;
		changed();
	}
	function add() {
		if (accounts.length >= 8) return;
		accounts.push({ id: nextID++, account: { name: '', endpoint: '', token: '', webhook_secret: '' } });
		changed();
	}
	function remove() {
		accounts = accounts.filter((row) => row.id !== removing?.id);
		removing = null;
		changed();
	}
</script>

<div class="accounts">
	<p>
		Save an account here before switching to another provider. Existing requests keep their original account. New
		requests use the active provider.
	</p>
	<p>
		Keep the same name and provider account for existing work. A new account needs a different name. Choose the adapter
		that originally handled these requests.
	</p>
	{#if error}<p role="alert">{error}</p>{:else}{#each accounts as row, index (row.id)}{@const account = row.account}
			<fieldset {disabled}>
				<legend>Saved account {index + 1}</legend><label
					>Adapter<select bind:value={account.adapter} onchange={() => changeAdapter(account)}
						><option value="">Connector</option><option value="mono"
							>{identity ? 'Mono lookup' : 'Mono bank collections'}</option
						>{#if !identity}<option value="paystack">Paystack direct debit</option><option value="flutterwave"
								>Flutterwave direct debit</option
							><option value="monnify">Monnify direct debit</option>{/if}</select
					></label
				>{#if !identity && account.adapter === 'mono'}<label
						><input type="checkbox" bind:checked={account.partial} onchange={changed} />This account used partial
						recovery</label
					>{/if}<label
					>Account name<input
						bind:value={account.name}
						oninput={changed}
						required
						pattern={String.raw`[A-Za-z0-9][A-Za-z0-9_\-]{1,63}`}
						maxlength="64"
					/></label
				>{#if !['flutterwave', 'monnify'].includes(account.adapter ?? '')}<label
						>Connection address<input
							type="url"
							bind:value={account.endpoint}
							oninput={changed}
							required={account.adapter !== 'paystack'}
						/></label
					>{/if}{#if account.adapter === 'monnify'}<label
						>API key<input
							type="password"
							bind:value={account.api_key}
							oninput={changed}
							autocomplete="new-password"
							placeholder="Leave blank to keep saved key"
						/></label
					><label>Contract code<input bind:value={account.contract_code} oninput={changed} /></label>{/if}<label
					>Access token<input
						type="password"
						bind:value={account.token}
						oninput={changed}
						autocomplete="new-password"
						placeholder="Leave blank to keep saved token"
					/></label
				><label
					>Webhook signing secret<input
						type="password"
						bind:value={account.webhook_secret}
						oninput={changed}
						autocomplete="new-password"
						placeholder="Leave blank to keep saved secret"
					/></label
				><button type="button" onclick={() => (removing = row)}>Remove this saved account</button>
			</fieldset>{/each}<button type="button" disabled={disabled || accounts.length >= 8} onclick={add}
			>Add saved account</button
		>{#if accounts.length >= 8}<p>
				You can save up to 8 accounts. Remove one that is no longer needed to add another.
			</p>{/if}
		<p>
			Removing an account stops status checks for its unfinished work. Keep it until all requests and financial records
			have been reconciled.
		</p>{/if}
</div>
{#if removing}<OwnerDialog
		open
		title="Remove this saved account?"
		description={`Kredit will stop checking unfinished payments and requests on ${removing.account.name || 'this account'}. Remove it only when all of its work is reconciled.`}
		onclose={() => (removing = null)}
	>
		<div class="remove-actions">
			<button type="button" onclick={() => (removing = null)}>Keep this account</button><button
				type="button"
				class="danger"
				onclick={remove}>Remove account</button
			>
		</div>
	</OwnerDialog>{/if}

<style>
	.accounts {
		grid-column: 1/-1;
	}
	fieldset {
		display: grid;
		gap: 0.7rem;
		padding: 1rem;
		margin-block: 0.8rem;
	}
	label {
		display: grid;
		gap: 0.3rem;
	}
	input,
	button {
		padding: 0.65rem;
		font: inherit;
	}
	p {
		line-height: 1.5;
	}
	.remove-actions {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		justify-content: flex-end;
	}
	.danger {
		color: var(--color-destructive);
	}
</style>
