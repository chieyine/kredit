import { exactKobo, formatKobo, type KoboValue } from './money';
export type FeeTerms = { policy_revision: number; base_bps: number; collection_bps: number; min_fee_kobo?: KoboValue };
export type PaymentProcessor = 'mono' | 'paystack' | 'monnify' | 'flutterwave';
export function validFeeTerms(value: unknown): value is FeeTerms {
	if (!value || typeof value !== 'object') return false;
	const item = value as Partial<FeeTerms>;
	if (
		item.min_fee_kobo !== undefined &&
		item.min_fee_kobo !== null &&
		(exactKobo(item.min_fee_kobo) === null || exactKobo(item.min_fee_kobo)! < 0n)
	)
		return false;
	return (
		Number.isInteger(item.policy_revision) &&
		Number(item.policy_revision) >= 0 &&
		Number.isInteger(item.base_bps) &&
		Number.isInteger(item.collection_bps) &&
		Number(item.base_bps) >= 0 &&
		Number(item.base_bps) <= 1000 &&
		Number(item.collection_bps) >= 0 &&
		Number(item.collection_bps) <= 1000
	);
}
export function feeDisclosure(terms?: FeeTerms | null): string {
	if (!validFeeTerms(terms))
		return 'The fee terms for this sale could not be shown. Refresh the page, and do not accept the sale until they appear.';
	const floor = exactKobo(terms.min_fee_kobo ?? 0);
	return `The seller pays ${terms.base_bps / 100}% once this sale is settled${floor && floor > 0n ? ` (minimum ${formatKobo(floor)}, capped at the sale amount)` : ''}. If payment is overdue and collected by bank debit, a ${terms.collection_bps / 100}% collection fee plus bank/processor charges apply.`;
}
export function feeForKobo(value: KoboValue, basisPoints: number): bigint | null {
	const amount = exactKobo(value);
	if (amount === null || amount < 0n || !Number.isInteger(basisPoints) || basisPoints < 0 || basisPoints > 1000)
		return null;
	return (amount * BigInt(basisPoints)) / 10000n;
}

export function processorFeeForKobo(processor: PaymentProcessor, value: KoboValue): bigint | null {
	const amount = exactKobo(value);
	if (amount === null || amount < 0n) return null;
	if (amount === 0n) return 0n;
	const addVAT = (v: bigint) => v + (v * 75n) / 1000n;
	switch (processor) {
		case 'mono': {
			let base = (amount * 100n) / 10000n;
			if (amount >= 20000n && base < 5500n) base = 5500n;
			if (base > 100000n) base = 100000n;
			return addVAT(base);
		}
		case 'paystack': {
			let fee = (amount * 150n) / 10000n;
			if (amount >= 250000n) fee += 10000n;
			if (fee > 200000n) fee = 200000n;
			return fee;
		}
		case 'monnify': {
			let base = (amount * 150n) / 10000n;
			if (base > 200000n) base = 200000n;
			return addVAT(base);
		}
		case 'flutterwave': {
			const base = (amount * 200n) / 10000n;
			return addVAT(base);
		}
	}
}

export function baseFeeForKobo(value: KoboValue, terms: FeeTerms): bigint | null {
	if (!validFeeTerms(terms)) return null;
	const amount = exactKobo(value),
		percentage = feeForKobo(value, terms.base_bps),
		floor = exactKobo(terms.min_fee_kobo ?? 0);
	if (amount === null || amount < 0n || percentage === null || floor === null) return null;
	const required = percentage > floor ? percentage : floor;
	return amount < required ? amount : required;
}
