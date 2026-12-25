package collections

import (
	"encoding/json"
	"testing"
)

// Connectors are written against this exact text; see PROVIDER-CONTRACTS.md.
func TestSignedWebhookFormatIsStable(t *testing.T) {
	raw, err := json.Marshal(Webhook{EventID: "e", ExternalReference: "r", State: ProviderSucceeded, ProviderCollectionID: "p", SucceededAmountKobo: 5})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"event_id":"e","external_reference":"r","state":"succeeded","provider_collection_id":"p","succeeded_amount_kobo":5,"failure_code":"","retryable":false,"settlement_state":"","settlement_reference":"","signature":""}`
	if string(raw) != want {
		t.Fatalf("signing form changed:\n%s", raw)
	}
}
