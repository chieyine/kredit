package collections

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kredit/internal/ledger"
	"kredit/internal/payments"
)

// scriptedProvider answers each submission and lookup from the test.
type scriptedProvider struct {
	*MockProvider
	submit  func(Request) (Response, error)
	lookup  func(Request) (Response, error)
	maximum ledger.Money
	submits int
}

func (p *scriptedProvider) Submit(_ context.Context, r Request) (Response, error) {
	p.submits++
	if p.submit != nil {
		return p.submit(r)
	}
	return Response{State: ProviderSucceeded, ProviderCollectionID: "id-" + r.ExternalReference, SucceededAmountKobo: r.AmountKobo}, nil
}
func (p *scriptedProvider) GetByReference(_ context.Context, r Request) (Response, error) {
	return p.lookup(r)
}
func (p *scriptedProvider) Capabilities() Capabilities {
	c := p.MockProvider.Capabilities()
	c.MaximumAmountKobo = p.maximum
	return c
}

type instalment struct {
	at     time.Time
	amount ledger.Money
}

func scriptedEngine(p Provider, schedule *[]instalment) (*Engine, *ObligationSnapshot, *time.Time) {
	clock := time.Now().UTC()
	s := &ObligationSnapshot{ID: "obl", BuyerUserID: "buyer", Currency: "NGN", Active: true, OutstandingKobo: 100000, MandateActive: true, MandateReference: "mandate-1", MandateRemainingKobo: 100000, CollectionEnabled: true, ProviderSupported: true, Version: 1}
	store := payments.NewStore(ledger.NewStore(), func(string) (payments.ObligationSnapshot, error) {
		return payments.ObligationSnapshot{ID: s.ID, BuyerUserID: s.BuyerUserID, PrincipalKobo: 100000, OutstandingKobo: s.OutstandingKobo, Currency: "NGN"}, nil
	}, func(_ string, delta ledger.Money) error { s.OutstandingKobo += delta; return nil })
	e := NewEngine(p, store, func(string) (ObligationSnapshot, error) { return *s, nil }, func(_ string, at time.Time) (ledger.Money, error) {
		var due ledger.Money
		for _, item := range *schedule {
			if !at.Before(item.at) {
				due += item.amount
			}
		}
		paid := 100000 - s.OutstandingKobo
		return max(0, due-paid), nil
	})
	e.now = func() time.Time { return clock }
	return e, s, &clock
}

func TestLaterInstalmentIsCollectedAfterAnEarlierFinalFailure(t *testing.T) {
	ctx := context.Background()
	p := &scriptedProvider{MockProvider: NewMockProvider("s"), submit: func(r Request) (Response, error) {
		return Response{State: ProviderFailed, ProviderCollectionID: "x", FailureCode: "provider_declined"}, nil
	}}
	start := time.Now().UTC()
	schedule := []instalment{{start.Add(-time.Hour), 40000}, {start.AddDate(0, 1, 0), 60000}}
	e, _, clock := scriptedEngine(p, &schedule)
	first, err := e.Start(ctx, "obl", "january", *clock)
	if err != nil || first.RetryClassification != "final" {
		t.Fatalf("%+v %v", first, err)
	}
	eligibility, err := e.Eligibility("obl", *clock)
	if err != nil || eligibility.Eligible || strings.Join(eligibility.Reasons, ",") != ReasonAttemptsExhausted {
		t.Fatalf("the same failed debt stayed collectable: %+v %v", eligibility, err)
	}
	if _, err = e.Start(ctx, "obl", "january-again", *clock); err == nil || p.submits != 1 {
		t.Fatal("a final failure was repeated for the same debt")
	}
	*clock = clock.AddDate(0, 1, 1)
	p.submit = nil
	second, err := e.Start(ctx, "obl", "february", *clock)
	if err != nil || second.State != AttemptSucceeded || second.AttemptNumber != 1 || second.RequestedAmountKobo != 100000 {
		t.Fatalf("later instalment blocked: %+v %v", second, err)
	}

	// The same debt on a new bank permission is a new instruction.
	e, s, clock := scriptedEngine(p, &schedule)
	p.submit = func(Request) (Response, error) {
		return Response{State: ProviderFailed, ProviderCollectionID: "x", FailureCode: "provider_declined"}, nil
	}
	if _, err = e.Start(ctx, "obl", "january", *clock); err != nil {
		t.Fatal(err)
	}
	s.MandateReference = "mandate-2"
	p.submit = nil
	if a, err := e.Start(ctx, "obl", "new-permission", clock.Add(time.Minute)); err != nil || a.State != AttemptSucceeded {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestDebitThatWasNeverSentIsReleasedAndRetried(t *testing.T) {
	ctx := context.Background()
	p := &scriptedProvider{MockProvider: NewMockProvider("s"), submit: func(Request) (Response, error) {
		return Response{}, NotSubmitted(errors.New("authorization lookup timed out"))
	}}
	start := time.Now().UTC()
	schedule := []instalment{{start.Add(-time.Hour), 100000}}
	e, _, clock := scriptedEngine(p, &schedule)
	e.SetMaxRetries(1)
	a, err := e.Start(ctx, "obl", "first", *clock)
	if err != nil || a.State != AttemptFailed || a.RetryClassification != RetryNotSubmitted || a.NextRetryAt.Sub(*clock) != notSubmittedRetryDelay {
		t.Fatalf("%+v %v", a, err)
	}
	if e.reservations[a.ReservationID].State != ReservationReleased {
		t.Fatal("the unsent debit kept its reservation")
	}
	if _, err = e.Retry(ctx, a.ID, *clock); err == nil {
		t.Fatal("retried without waiting")
	}
	*clock = clock.Add(time.Hour)
	p.submit = nil
	b, err := e.Retry(ctx, a.ID, *clock)
	if err != nil || b.State != AttemptSucceeded || b.AttemptNumber != 1 || b.ExternalReference == a.ExternalReference {
		t.Fatalf("an unsent debit used up a retry: %+v %v", b, err)
	}
	// Any other submission error may follow a charge and must stay unknown.
	p.submit = func(Request) (Response, error) { return Response{}, errors.New("connection reset") }
	e, _, clock = scriptedEngine(p, &schedule)
	if a, err = e.Start(ctx, "obl", "ambiguous", *clock); err != nil || a.State != AttemptUnknown {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestUnknownDebitIsReleasedOnlyOnLateProviderDenial(t *testing.T) {
	ctx := context.Background()
	denied := func(Request) (Response, error) { return Response{}, CollectionLookupError(ErrRecordMissing) }
	p := &scriptedProvider{MockProvider: NewMockProvider("s"), submit: func(Request) (Response, error) { return Response{}, errors.New("timeout") }, lookup: denied}
	schedule := []instalment{{time.Now().Add(-time.Hour), 100000}}
	e, _, clock := scriptedEngine(p, &schedule)
	a, _ := e.Start(ctx, "obl", "k", *clock)
	*clock = clock.Add(NotReceivedAfter - time.Minute)
	if _, err := e.ResolveNotReceived(ctx, a.ID); !errors.Is(err, ErrCollectionNotFound) {
		t.Fatalf("released too early: %v", err)
	}
	*clock = clock.Add(2 * time.Minute)
	if _, err := e.Reconcile(ctx, a.ID); !errors.Is(err, ErrCollectionNotFound) {
		t.Fatal("automatic reconciliation must never release a debit")
	}
	p.lookup = func(Request) (Response, error) {
		return Response{}, errors.New("collection connector returned HTTP 502")
	}
	if _, err := e.ResolveNotReceived(ctx, a.ID); err == nil {
		t.Fatal("an outage released a debit")
	}
	if got, _ := e.GetAttempt(a.ID); got.State != AttemptUnknown {
		t.Fatalf("%+v", got)
	}
	p.lookup = denied
	if got, err := e.ResolveNotReceived(ctx, a.ID); err != nil || got.RetryClassification != RetryNotSubmitted {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestBreakerDistinguishesUnsentDebitsAndMissingRecords(t *testing.T) {
	ctx := context.Background()
	p := &scriptedProvider{MockProvider: NewMockProvider("s"), lookup: func(Request) (Response, error) { return Response{}, ErrCollectionNotFound }}
	r := NewResilientProvider(p, 1, time.Minute)
	if _, err := r.GetByReference(ctx, Request{}); !errors.Is(err, ErrCollectionNotFound) || r.Health().State != CircuitClosed {
		t.Fatalf("a missing record opened the circuit: %v", err)
	}
	p.submit = func(Request) (Response, error) { return Response{}, errors.New("timeout") }
	if _, err := r.Submit(ctx, Request{}); err == nil || errors.Is(err, ErrNotSubmitted) {
		t.Fatalf("an ambiguous submission was called unsent: %v", err)
	}
	if _, err := r.Submit(ctx, Request{}); !errors.Is(err, ErrNotSubmitted) || p.submits != 1 {
		t.Fatalf("open circuit: %v", err)
	}
}

func TestResponseErrorNeedsTheProvidersOwnWords(t *testing.T) {
	for _, c := range []struct {
		status  int
		body    string
		missing bool
	}{
		{404, `{"message":"Transaction not found"}`, true},
		{400, `{"status":"error","message":"No transaction was found for this id"}`, true},
		{404, `<html>not found</html>`, false},
		{404, `{"message":"Cannot GET /v4/path"}`, false},
		{500, `{"message":"Transaction not found"}`, false},
		{401, `{"message":"key not found"}`, false},
	} {
		if got := errors.Is(ResponseError("p", c.status, strings.NewReader(c.body)), ErrRecordMissing); got != c.missing {
			t.Errorf("%d %s: missing=%v", c.status, c.body, got)
		}
	}
}

func TestDecline(t *testing.T) {
	for reason, want := range map[string]bool{"insufficient_funds": true, "Insufficient Funds": true, "51": true, "Do not honour": false, "": false, "Account closed": false} {
		if _, got := Decline(reason); got != want {
			t.Errorf("%q retryable=%v", reason, got)
		}
	}
}

func TestConnectorRecoversALostResponseByReference(t *testing.T) {
	want := Request{ExternalReference: "kredit-1", MandateReference: "m-1", AmountKobo: 5000, Currency: "NGN"}
	body, status := "", 200
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/collections/by-reference/kredit-1" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	p, err := NewWebhookProvider("connector", server.URL, "token", "secret")
	if err != nil {
		t.Fatal(err)
	}
	body = `{"State":"succeeded","ProviderCollectionID":"c-1","SucceededAmountKobo":5000,"ExternalReference":"kredit-1","MandateReference":"m-1","AmountKobo":5000,"Currency":"NGN"}`
	if got, err := p.GetByReference(context.Background(), want); err != nil || got.ProviderCollectionID != "c-1" || got.SucceededAmountKobo != 5000 {
		t.Fatalf("%+v %v", got, err)
	}
	good := body
	for _, change := range [][2]string{{`"AmountKobo":5000,"Currency"`, `"AmountKobo":6000,"Currency"`}, {`"m-1"`, `"m-2"`}, {`"kredit-1"`, `"kredit-2"`}, {`"NGN"`, `"USD"`}} {
		body = strings.Replace(good, change[0], change[1], 1)
		if _, err = p.GetByReference(context.Background(), want); err == nil {
			t.Fatalf("accepted a different debit: %s", body)
		}
	}
	status, body = 404, `{"error":"collection not found"}`
	if _, err = p.GetByReference(context.Background(), want); !errors.Is(err, ErrCollectionNotFound) {
		t.Fatal(err)
	}
}

func TestEligibilityAppliesTheRoutingPolicy(t *testing.T) {
	p := &routingProvider{name: "naira-only", capabilities: Capabilities{OneTime: true, Recurring: true, Variable: true, SupportedCurrencies: []string{"NGN"}}}
	schedule := []instalment{{time.Now().Add(-time.Hour), 40000}}
	e, s, clock := scriptedEngine(p, &schedule)
	check := func(want string) {
		t.Helper()
		got, err := e.Eligibility("obl", *clock)
		if err != nil || strings.Join(got.Reasons, ",") != want {
			t.Fatalf("reasons=%v want %q: %v", got.Reasons, want, err)
		}
	}
	check("")
	s.Currency = "USD"
	check(ReasonCurrencyNotSupported)
	s.Currency = "NGN"
	p.capabilities.Variable = false
	check(CapabilityRefusal(CapabilityVariable))
	p.capabilities.Variable = true
	e.SetRequireApproval(true)
	check(ReasonProviderNotApproved)
	if _, err := e.Start(t.Context(), "obl", "unapproved", *clock); err == nil || p.submits != 0 {
		t.Fatal("an unapproved provider was asked to debit")
	}
}

func TestReconcileUsesTheRecordedCurrencyAndSettlementAmount(t *testing.T) {
	p := &scriptedProvider{MockProvider: NewMockProvider("s")}
	schedule := []instalment{{time.Now().Add(-time.Hour), 40000}}
	e, _, clock := scriptedEngine(p, &schedule)
	a, err := e.Start(t.Context(), "obl", "settle", *clock)
	if err != nil || a.Currency != "NGN" {
		t.Fatalf("%+v %v", a, err)
	}
	e.attempts[a.ID].Currency = "GHS"
	var asked string
	answer := Response{State: ProviderSettled, ProviderCollectionID: a.ProviderCollectionID, SucceededAmountKobo: 20000}
	p.lookup = func(r Request) (Response, error) { asked = r.Currency; return answer, nil }
	if _, err = e.Reconcile(t.Context(), a.ID); !errors.Is(err, ErrPaymentNotConfirmed) || asked != "GHS" {
		t.Fatalf("a different settled amount was accepted: %q %v", asked, err)
	}
	answer.SucceededAmountKobo = 0
	e.attempts[a.ID].Currency = "" // saved before the currency was recorded
	if got, err := e.Reconcile(t.Context(), a.ID); err != nil || got.SettlementState != ProviderSettled || asked != "NGN" {
		t.Fatalf("%q %+v %v", asked, got, err)
	}
}

func TestSimultaneousAttemptsHaveOneOrder(t *testing.T) {
	now := time.Now()
	older := Attempt{ID: "z", ObligationID: "obl", AttemptNumber: 1, RequestedAt: now}
	newer := Attempt{ID: "a", ObligationID: "obl", AttemptNumber: 2, RequestedAt: now}
	e := &Engine{attempts: map[string]*Attempt{"z": &older, "a": &newer}}
	for range 50 {
		if e.latestAttemptLocked("obl") != &newer {
			t.Fatal("the latest attempt depends on map order")
		}
	}
}
