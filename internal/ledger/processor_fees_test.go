package ledger

import "testing"

func TestProcessorFeeSchedules(t *testing.T) {
	cases := []struct {
		provider string
		amount   Money
		want     Money
	}{
		// Mono: 1% + 7.5% VAT, min NGN 55 >= NGN 200, capped at NGN 1,000 + VAT = NGN 1,075
		{"mono", 5_000_000, 53_750},     // NGN 50,000 -> NGN 500 + 37.50 VAT
		{"mono", 50_000_000, 107_500},   // NGN 500,000 -> capped at NGN 1,075
		{"mono-sweep", 300_000, 5_912},  // NGN 3,000 -> NGN 55 min + 7.5% VAT = NGN 59.12
		// Paystack: 1.5% + NGN 100 (waived < NGN 2,500), capped at NGN 2,000
		{"paystack", 200_000, 3_000},     // NGN 2,000 -> 1.5% = NGN 30
		{"paystack", 5_000_000, 85_000},  // NGN 50,000 -> NGN 750 + 100 = NGN 850
		{"paystack", 50_000_000, 200_000}, // NGN 500,000 -> capped at NGN 2,000
		// Monnify: 1.5% capped at NGN 2,000 + 7.5% VAT = NGN 2,150
		{"monnify", 5_000_000, 80_625},   // NGN 50,000 -> NGN 750 + 56.25 VAT
		{"monnify", 50_000_000, 215_000}, // NGN 500,000 -> capped at NGN 2,150
		// Flutterwave: 2.0% + 7.5% VAT
		{"flutterwave", 50_000_000, 1_075_000}, // NGN 500,000 -> NGN 10,000 + 750 VAT
	}
	for _, tc := range cases {
		got, err := ProcessorFeeForAmount(tc.provider, tc.amount)
		if err != nil {
			t.Fatalf("%s(%d): %v", tc.provider, tc.amount, err)
		}
		if got != tc.want {
			t.Fatalf("%s(%d): got %d want %d", tc.provider, tc.amount, got, tc.want)
		}
	}
}

func TestOverdueCollectionBreakdown(t *testing.T) {
	terms := &FeeTerms{PolicyRevision: 2, BaseBPS: 25, CollectionBPS: 100}
	out, err := terms.OverdueCollection("mono", 50_000_000) // NGN 500,000
	if err != nil {
		t.Fatal(err)
	}
	if out.KreditFee != 500_000 || out.ProcessorFee != 107_500 || out.TotalCharge != 607_500 {
		t.Fatalf("unexpected breakdown: %+v", out)
	}
}
