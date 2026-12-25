package collections

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPostgresUnsentDebitReleasesWithoutTellingTheBuyer(t *testing.T) {
	f := financialFixture(t)
	p := &scriptedProvider{MockProvider: NewMockProvider("secret"), submit: func(Request) (Response, error) {
		return Response{}, NotSubmitted(errors.New("authorization lookup failed"))
	}}
	a, err := f.engine(p).Start(context.Background(), f.id, "unsent:"+f.id, time.Now().UTC())
	if err != nil || a.RetryClassification != RetryNotSubmitted {
		t.Fatalf("%+v %v", a, err)
	}
	var reservation, attempt, code string
	var notices int
	if err = f.pool.QueryRow(f.ctx, `SELECT r.state,a.state,a.failure_code,(SELECT count(*) FROM app.outbox_events WHERE aggregate_type='collection' AND aggregate_id=$2) FROM app.collection_attempts a JOIN app.collection_reservations r ON r.id=a.reservation_id WHERE a.id=$1::uuid`, a.ID, f.id).Scan(&reservation, &attempt, &code, &notices); err != nil {
		t.Fatal(err)
	}
	if reservation != ReservationReleased || attempt != AttemptFailed || code != RetryNotSubmitted || notices != 0 {
		t.Fatalf("reservation=%s attempt=%s code=%s notices=%d", reservation, attempt, code, notices)
	}
	p.submit = nil
	b, err := f.engine(p).Retry(context.Background(), a.ID, time.Now().Add(time.Hour).UTC())
	if err != nil || b.State != AttemptSucceeded {
		t.Fatalf("%+v %v", b, err)
	}
	if err = f.pool.QueryRow(f.ctx, `SELECT count(*) FROM app.outbox_events WHERE aggregate_type='collection' AND aggregate_id=$1`, f.id).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("notices=%d %v", notices, err)
	}
}
