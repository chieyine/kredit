package collections

import (
	"context"
	"testing"
	"time"

	"kredit/internal/ledger"
	"kredit/internal/payments"
)

func TestStartVoluntaryBeforeDueDate(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	snapshot := &ObligationSnapshot{
		ID:                  "ob-vol-1",
		BuyerUserID:         "buyer-1",
		Currency:            "NGN",
		Active:              true,
		OutstandingKobo:     50_000_000, // NGN 500,000
		MandateActive:       true,
		MandateReference:    "mandate-1",
		MandateProvider:     "",
		MandateRemainingKobo: 50_000_000,
		CollectionEnabled:   true,
		ProviderSupported:   true,
		Version:             1,
	}
	apply := func(_ string, delta ledger.Money) error { snapshot.OutstandingKobo += delta; return nil }
	paymentStore := payments.NewStore(ledger.NewStore(), func(_ string) (payments.ObligationSnapshot, error) {
		return payments.ObligationSnapshot{ID: snapshot.ID, BuyerUserID: snapshot.BuyerUserID, PrincipalKobo: 50_000_000, OutstandingKobo: snapshot.OutstandingKobo, Currency: "NGN"}, nil
	}, apply)
	provider := NewMockProvider("secret")
	// Scheduled due amount is 0 because due date has not arrived yet.
	engine := NewEngine(provider, paymentStore, func(_ string) (ObligationSnapshot, error) { return *snapshot, nil }, func(_ string, _ time.Time) (ledger.Money, error) { return 0, nil })
	engine.SetFeatureEnabled(true)

	// Scheduled collection is not eligible yet because nothing is due.
	if _, err := engine.Start(context.Background(), "ob-vol-1", "sched-key-1", now); err == nil {
		t.Fatal("expected scheduled Start to reject when nothing is due")
	}

	// Partial voluntary payment below NGN 5,000 must fail.
	if _, err := engine.StartVoluntary(context.Background(), "ob-vol-1", 200_000, "vol-key-small", now); err == nil {
		t.Fatal("expected partial payment below NGN 5,000 to be rejected")
	}

	// Partial voluntary payment of NGN 200,000 succeeds before due date.
	attempt, err := engine.StartVoluntary(context.Background(), "ob-vol-1", 20_000_000, "vol-key-1", now)
	if err != nil {
		t.Fatalf("expected voluntary partial payment to succeed, got %v", err)
	}
	if attempt.RequestedAmountKobo != 20_000_000 || attempt.State != AttemptSucceeded {
		t.Fatalf("unexpected attempt: %+v", attempt)
	}
	if snapshot.OutstandingKobo != 30_000_000 {
		t.Fatalf("expected remaining balance 30_000_000, got %d", snapshot.OutstandingKobo)
	}
}
