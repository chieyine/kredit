package collections

import (
	"context"
	"errors"
	"testing"
	"time"
)

type changedAnswer struct {
	*observedProvider
	answer Response
}

func (p *changedAnswer) GetByReference(context.Context, Request) (Response, error) {
	return p.answer, nil
}

func TestSuccessfulDebitsAreCheckedAgain(t *testing.T) {
	f := financialFixture(t)
	ctx := context.Background()
	p := &changedAnswer{observedProvider: &observedProvider{MockProvider: NewMockProvider("secret")}}
	a, err := f.engine(p).Start(ctx, f.id, "recheck:"+f.id, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// "Settled" is also proof of success when it is the first answer.
	event := Webhook{EventID: "settled-first", ExternalReference: a.ExternalReference, ProviderCollectionID: a.ProviderCollectionID, State: ProviderSettled, SucceededAmountKobo: a.RequestedAmountKobo}
	event.Signature = p.Sign(event)
	if a, err = f.engine(p).ProcessWebhook(ctx, event); err != nil || a.State != AttemptSucceeded {
		t.Fatalf("settled money was not recorded: %+v %v", a, err)
	}
	var outstanding int64
	if err = f.pool.QueryRow(ctx, `SELECT outstanding_kobo FROM app.obligations WHERE id=$1::uuid`, f.id).Scan(&outstanding); err != nil || outstanding != 0 {
		t.Fatalf("outstanding=%d %v", outstanding, err)
	}
	if _, err = f.pool.Exec(ctx, `UPDATE app.collection_attempts SET requested_at=now()-interval '3 days' WHERE id=$1::uuid`, a.ID); err != nil {
		t.Fatal(err)
	}
	claimed := func() (n int) {
		if err := f.pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE attempt_id=$1) FROM app.claim_collection_rechecks(500)`, a.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return
	}
	if claimed() != 1 || claimed() != 0 {
		t.Fatal("each successful debit must be checked once a day")
	}
	p.answer = Response{State: ProviderFailed, ProviderCollectionID: a.ProviderCollectionID}
	if _, err = f.engine(p).Reconcile(f.ctx, a.ID); !errors.Is(err, ErrPaymentNotConfirmed) {
		t.Fatalf("a changed provider answer went unnoticed: %v", err)
	}
	listed := func() (n int) {
		if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM app.financial_discrepancies WHERE kind='provider_dispute' AND target_id=$1`, a.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, test := range []struct {
		reason string
		want   int
	}{{"Provider event refund.processed", 1}, {"", 0}} {
		if _, err = f.pool.Exec(ctx, `SELECT app.flag_collection_dispute($1::uuid,$2)`, a.ID, test.reason); err != nil {
			t.Fatal(err)
		}
		if n := listed(); n != test.want {
			t.Fatalf("reason %q listed %d times", test.reason, n)
		}
	}
}
