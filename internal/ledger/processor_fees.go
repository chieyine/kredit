package ledger

import (
	"errors"
	"strings"
)

// OverdueCollectionBreakdown separates Kredit's collection fee from the
// pass-through bank/processor fee for an overdue bank collection.
type OverdueCollectionBreakdown struct {
	Processor    string `json:"processor"`
	KreditFee    Money  `json:"kredit_fee_kobo"`
	ProcessorFee Money  `json:"processor_fee_kobo"`
	TotalCharge  Money  `json:"total_charge_kobo"`
}

// ProcessorFeeForAmount returns the published Nigerian processor charge (in kobo)
// for a single Naira collection of `amount` kobo on the given provider.
func ProcessorFeeForAmount(provider string, amount Money) (Money, error) {
	if amount < 0 {
		return 0, errors.New("amount cannot be negative")
	}
	if amount == 0 {
		return 0, nil
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "mono", "mono-sweep":
		// 1.0% capped at NGN 1,000 (100,000 kobo), min NGN 55 (5,500 kobo) >= NGN 200, + 7.5% VAT.
		base, err := FeeAtRate(amount, 100)
		if err != nil {
			return 0, err
		}
		if amount >= 20_000 && base < 5_500 {
			base = 5_500
		}
		if base > 100_000 {
			base = 100_000
		}
		return addVAT(base), nil
	case "paystack":
		// 1.5% + NGN 100 (waived under NGN 2,500), capped at NGN 2,000 (200,000 kobo).
		fee, err := FeeAtRate(amount, 150)
		if err != nil {
			return 0, err
		}
		if amount >= 250_000 {
			fee += 10_000
		}
		if fee > 200_000 {
			fee = 200_000
		}
		return fee, nil
	case "monnify":
		// 1.5% capped at NGN 2,000 (200,000 kobo), + 7.5% VAT.
		base, err := FeeAtRate(amount, 150)
		if err != nil {
			return 0, err
		}
		if base > 200_000 {
			base = 200_000
		}
		return addVAT(base), nil
	case "flutterwave":
		// 2.0% + 7.5% VAT on standard public Nigeria pricing.
		base, err := FeeAtRate(amount, 200)
		if err != nil {
			return 0, err
		}
		return addVAT(base), nil
	default:
		return 0, nil
	}
}

func addVAT(amount Money) Money {
	return amount + (amount*75)/1000
}

// OverdueCollection computes Kredit's collection fee plus the pass-through
// charge for the active payment processor.
func (f *FeeTerms) OverdueCollection(provider string, amount Money) (OverdueCollectionBreakdown, error) {
	kreditFee, err := f.Collection(amount)
	if err != nil {
		return OverdueCollectionBreakdown{}, err
	}
	processorFee, err := ProcessorFeeForAmount(provider, amount)
	if err != nil {
		return OverdueCollectionBreakdown{}, err
	}
	return OverdueCollectionBreakdown{
		Processor:    strings.ToLower(strings.TrimSpace(provider)),
		KreditFee:    kreditFee,
		ProcessorFee: processorFee,
		TotalCharge:  kreditFee + processorFee,
	}, nil
}
