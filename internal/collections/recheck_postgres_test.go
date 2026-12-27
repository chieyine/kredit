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

// probedProvider runs a check while its lookup or cancellation is unanswered.
type probedProvider struct {
	*observedProvider
	during func()
	answer Response
}

func (p *probedProvider) Get(_ context.Context, id string) (Response, error) {
	p.during()
	p.answer.ProviderCollectionID = id
	return p.answer, nil
}
func (p *probedProvider) Cancel(_ context.Context, id string) (Response, error) {
	p.during()
	return Response{State: ProviderReversed, ProviderCollectionID: id}, nil
}

func TestProviderCallsHoldNoLockAndTheirAnswersOutliveTheCaller(t *testing.T) {
	for _, action := range []string{"reconcile", "cancel"} {
		t.Run(action, func(t *testing.T) {
			f := financialFixture(t)
			ctx, disconnect := context.WithCancel(f.ctx)
			p := &probedProvider{observedProvider: &observedProvider{MockProvider: NewMockProvider("secret")}}
			engine := f.engine(p)
			a, err := engine.PostgresEngine.Start(f.ctx, f.id, action+":"+f.id, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			p.answer = Response{State: ProviderSucceeded, SucceededAmountKobo: a.RequestedAmountKobo}
			p.during = func() {
				if held := f.pool.Stat().AcquiredConns(); held != 0 {
					t.Errorf("%d database connections held while the provider answers", held)
				}
				disconnect()
			}
			want := AttemptSucceeded
			if action == "cancel" {
				want = AttemptCancelled
				_, err = engine.PostgresEngine.Cancel(ctx, a.ID)
			} else {
				_, err = engine.PostgresEngine.Reconcile(ctx, a.ID)
			}
			if err != nil {
				t.Fatalf("the provider acted but its answer was lost: %v", err)
			}
			if saved, ok := engine.GetAttemptContext(f.ctx, a.ID); !ok || saved.State != want {
				t.Fatalf("saved state=%s want %s", saved.State, want)
			}
		})
	}
}

func TestCancellationNeverOverwritesAResultThatArrivedFirst(t *testing.T) {
	f := financialFixture(t)
	p := &probedProvider{observedProvider: &observedProvider{MockProvider: NewMockProvider("secret")}}
	engine := f.engine(p)
	a, err := engine.PostgresEngine.Start(f.ctx, f.id, "race:"+f.id, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p.during = func() {
		event := Webhook{EventID: "first", ExternalReference: a.ExternalReference, ProviderCollectionID: a.ProviderCollectionID, State: ProviderSucceeded, SucceededAmountKobo: a.RequestedAmountKobo}
		event.Signature = p.Sign(event)
		if _, err := engine.PostgresEngine.ProcessWebhook(f.ctx, event); err != nil {
			t.Error(err)
		}
	}
	if _, err = engine.PostgresEngine.Cancel(f.ctx, a.ID); err == nil {
		t.Fatal("a paid debit was recorded as cancelled")
	}
	if saved, ok := engine.GetAttemptContext(f.ctx, a.ID); !ok || saved.State != AttemptSucceeded {
		t.Fatalf("state=%s", saved.State)
	}
}
