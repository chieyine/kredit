package payments

import (
	"context"
	"errors"
	"kredit/internal/ledger"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type journalReplayTestRow struct {
	err    error
	values []any
}

func (r journalReplayTestRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanTestValues(r.values, dest)
}

func scanTestValues(values, dest []any) error {
	if len(dest) != len(values) {
		return errors.New("unexpected journal result shape")
	}
	for i, target := range dest {
		reflect.ValueOf(target).Elem().Set(reflect.ValueOf(values[i]))
	}
	return nil
}

type journalReplayTestRows struct {
	pgx.Rows
	rows [][]any
	next int
}

func (r *journalReplayTestRows) Next() bool { r.next++; return r.next <= len(r.rows) }
func (r *journalReplayTestRows) Scan(dest ...any) error {
	return scanTestValues(r.rows[r.next-1], dest)
}
func (r *journalReplayTestRows) Err() error { return nil }
func (r *journalReplayTestRows) Close()     {}

// journalReplayTestTx holds one existing journal of the given amount.
type journalReplayTestTx struct {
	pgx.Tx
	queries   int
	writes    int
	amount    ledger.Money
	lookupErr error
}

func (tx *journalReplayTestTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	tx.queries++
	switch {
	case tx.queries == 1:
		// INSERT ... ON CONFLICT DO NOTHING found an existing journal key.
		return journalReplayTestRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "INSERT"):
		tx.writes++
	case tx.queries == 2:
		return journalReplayTestRow{err: tx.lookupErr, values: []any{"transaction"}}
	}
	at := time.Unix(1800000000, 0)
	return journalReplayTestRow{values: []any{"transaction", "payment_recognized", "payment", "synthetic-reference", "synthetic-key", at, at}}
}

func (tx *journalReplayTestTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &journalReplayTestRows{rows: [][]any{
		{ledger.AccountVoluntarySettlement, tx.amount, ledger.Money(0)},
		{ledger.AccountTradeReceivable, ledger.Money(0), tx.amount},
	}}, nil
}

func (tx *journalReplayTestTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	tx.writes++
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func TestAuditJournalReplayRequiresMatchingIntent(t *testing.T) {
	lookupFailure := errors.New("journal lookup unavailable")
	for _, tc := range []struct {
		name      string
		amount    ledger.Money
		lookupErr error
		wantError bool
	}{
		{name: "different intent", amount: 2501, wantError: true},
		{name: "same intent", amount: 2500},
		{name: "lookup unavailable", amount: 2500, lookupErr: lookupFailure, wantError: true},
		{name: "existing journal not visible", amount: 2500, lookupErr: pgx.ErrNoRows, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &journalReplayTestTx{amount: tc.amount, lookupErr: tc.lookupErr}
			err := (&PostgresStore{}).postLedgerTx(context.Background(), tx, "payment_recognized", "synthetic-reference", "synthetic-key", time.Unix(1800000000, 0), ledger.AccountVoluntarySettlement, ledger.AccountTradeReceivable, 2500)
			if (err != nil) != tc.wantError {
				t.Fatalf("journal replay did not enforce the recorded intent: %v", err)
			}
			if tc.lookupErr != nil && !errors.Is(err, tc.lookupErr) {
				t.Fatalf("lost the journal lookup error: %v", err)
			}
			if tx.writes != 0 {
				t.Fatalf("replay wrote new postings: writes=%d", tx.writes)
			}
		})
	}
}

func TestAuditJournalReplayPostgresMatchesAllFields(t *testing.T) {
	f := newPaymentFixture(t, 10000)
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	at := time.Unix(1800000000, 123456000).UTC()
	key := f.paymentKeyPrefix + "-journal-fields"
	if err := f.store().postLedgerTx(f.ctx, tx, "payment_recognized", f.obligationID, key, at, ledger.AccountVoluntarySettlement, ledger.AccountTradeReceivable, 2500); err != nil {
		t.Fatal(err)
	}
	for _, sameTime := range []time.Time{at, at.In(time.FixedZone("WAT", 3600)), at.Add(789 * time.Nanosecond)} {
		if err := f.store().postLedgerTx(f.ctx, tx, "payment_recognized", f.obligationID, key, sameTime, ledger.AccountVoluntarySettlement, ledger.AccountTradeReceivable, 2500); err != nil {
			t.Fatalf("equivalent journal replay failed: %v", err)
		}
	}
	for _, tc := range []struct {
		name, event, reference, debit, credit string
		at                                    time.Time
		amount                                ledger.Money
	}{
		{"event", "payment_reversed", f.obligationID, ledger.AccountVoluntarySettlement, ledger.AccountTradeReceivable, at, 2500},
		{"reference", "payment_recognized", f.requestID, ledger.AccountVoluntarySettlement, ledger.AccountTradeReceivable, at, 2500},
		{"timestamp", "payment_recognized", f.obligationID, ledger.AccountVoluntarySettlement, ledger.AccountTradeReceivable, at.Add(time.Microsecond), 2500},
		{"amount", "payment_recognized", f.obligationID, ledger.AccountVoluntarySettlement, ledger.AccountTradeReceivable, at, 2501},
		{"debit account", "payment_recognized", f.obligationID, ledger.AccountCollectionSettlement, ledger.AccountTradeReceivable, at, 2500},
		{"direction", "payment_recognized", f.obligationID, ledger.AccountTradeReceivable, ledger.AccountVoluntarySettlement, at, 2500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := f.store().postLedgerTx(f.ctx, tx, tc.event, tc.reference, key, tc.at, tc.debit, tc.credit, tc.amount); err == nil {
				t.Fatal("mismatched journal replay was accepted")
			}
		})
	}
	var postings int
	if err := tx.QueryRow(f.ctx, `SELECT count(*) FROM ledger.postings p JOIN ledger.transactions t ON t.id=p.transaction_id WHERE t.idempotency_key=$1`, key).Scan(&postings); err != nil || postings != 2 {
		t.Fatalf("replay altered original postings: count=%d error=%v", postings, err)
	}
}

func TestAuditPaymentRejectsUnrelatedExistingJournalAtomically(t *testing.T) {
	f := newPaymentFixture(t, 10000)
	at := time.Now().UTC().Truncate(time.Microsecond)
	key := f.paymentKeyPrefix + "-foreign-journal"
	journalKey := "payment:" + scopedKey(RecordInput{SourceType: SourceVoluntary, IdempotencyKey: key}, f.organizationID)
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// Simulate conflicting retained evidence. Do not rewrite or delete it to
	// make a new payment appear reconciled.
	if err := f.store().postLedgerTx(f.ctx, tx, "payment_recognized", f.requestID, journalKey, at, ledger.AccountVoluntarySettlement, ledger.AccountTradeReceivable, 2500); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	_, _, err = f.store().RecordContext(f.ctx, RecordInput{ObligationID: f.obligationID, SourceType: SourceVoluntary, AmountKobo: 2500, RecordedBy: f.userID, PaidAt: at, IdempotencyKey: key})
	if err == nil {
		t.Fatal("payment committed against an unrelated existing journal")
	}
	var outstanding, allocated int64
	var payments, outboxEvents int
	if err := f.pool.QueryRow(f.ctx, `SELECT outstanding_kobo FROM app.obligations WHERE id=$1::uuid`, f.obligationID).Scan(&outstanding); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT COALESCE(sum(i.allocated_kobo),0) FROM app.schedule_items i JOIN app.repayment_schedules s ON s.id=i.schedule_id WHERE s.obligation_id=$1::uuid`, f.obligationID).Scan(&allocated); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM app.payments WHERE idempotency_key=$1`, key).Scan(&payments); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM app.outbox_events WHERE idempotency_key=$1`, journalKey).Scan(&outboxEvents); err != nil {
		t.Fatal(err)
	}
	if outstanding != 10000 || allocated != 0 || payments != 0 || outboxEvents != 0 {
		t.Fatalf("conflicting journal left partial financial state: outstanding=%d allocated=%d payments=%d events=%d", outstanding, allocated, payments, outboxEvents)
	}
}
