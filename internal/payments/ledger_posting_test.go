package payments

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// postingResultTx answers posting inserts in order: false means the account
// does not exist, so the insert returned no row.
type postingResultTx struct {
	pgx.Tx
	results []bool
	calls   int
}

func (t *postingResultTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "INSERT INTO ledger.postings"):
		found := t.results[t.calls]
		t.calls++
		if !found {
			return journalReplayTestRow{err: pgx.ErrNoRows}
		}
		return journalReplayTestRow{values: []any{int64(1)}}
	case strings.Contains(sql, "INSERT INTO ledger.transactions"):
		return journalReplayTestRow{values: []any{"transaction"}}
	}
	return journalReplayTestRow{values: []any{"transaction", "payment_recognized", "payment", "payment", "key", time.Now(), time.Now()}}
}

func (t *postingResultTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &journalReplayTestRows{}, nil
}

func TestPaymentRequiresBothLedgerPostings(t *testing.T) {
	for _, tc := range []struct {
		name      string
		results   []bool
		wantError bool
	}{
		{"missing debit account", []bool{false}, true},
		{"missing credit account", []bool{true, false}, true},
		{"both accounts", []bool{true, true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &postingResultTx{results: tc.results}
			err := (&PostgresStore{}).postLedgerTx(context.Background(), tx, "payment_recognized", "payment", "key", time.Now(), "debit", "credit", 100)
			if (err != nil) != tc.wantError {
				t.Fatalf("posting error=%v; want failure=%v", err, tc.wantError)
			}
			if tx.calls != len(tc.results) {
				t.Fatalf("attempted %d postings, want %d", tx.calls, len(tc.results))
			}
		})
	}
}
