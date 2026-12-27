package payments

import "testing"

func TestRequestKeysAreScopedToTheirSeller(t *testing.T) {
	manual := RecordInput{SourceType: SourceCashRecorded, IdempotencyKey: "pay-1"}
	if scopedKey(manual, "a") == scopedKey(manual, "b") {
		t.Fatal("two sellers share one request key")
	}
	for _, input := range []RecordInput{
		{SourceType: SourceCollected, IdempotencyKey: CollectionKeyPrefix + "1"},
		{SourceType: SourceBuyerClaim, IdempotencyKey: "payment-claim:1"},
	} {
		if scopedKey(input, "a") != input.IdempotencyKey {
			t.Fatalf("a system key changed: %q", scopedKey(input, "a"))
		}
	}
}
