package ledger

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReconciliationReport is a safe aggregate result for operator output. It
// contains no customer or provider payloads.
//
// Totals cover every entry ever posted and can outgrow 64 bits.
type ReconciliationReport struct {
	TransactionCount int64    `json:"transaction_count"`
	DebitKobo        *big.Int `json:"debit_kobo"`
	CreditKobo       *big.Int `json:"credit_kobo"`
	UnbalancedCount  int64    `json:"unbalanced_transaction_count"`
	// UnbalancedIDs lists the oldest maxReportedIDs of them.
	UnbalancedIDs []string `json:"unbalanced_transaction_ids"`
}

func (r ReconciliationReport) Balanced() bool {
	return r.UnbalancedCount == 0 && r.DebitKobo != nil && r.CreditKobo != nil && r.DebitKobo.Cmp(r.CreditKobo) == 0
}

const (
	maxReportedIDs = 100
	// The runtime statement limit suits requests, not a scan of the journal.
	defaultReconcileTime = 5 * time.Minute
)

// Reconcile checks every journal transaction, not only the global debit and
// credit totals. A global total can balance while two individual transactions
// are malformed, so each transaction is grouped independently.
//
// The statement may run until shortly before the caller's deadline.
func Reconcile(ctx context.Context, pool *pgxpool.Pool) (ReconciliationReport, error) {
	if pool == nil {
		return ReconciliationReport{}, fmt.Errorf("ledger database is not configured")
	}
	limit := defaultReconcileTime
	if deadline, ok := ctx.Deadline(); ok {
		limit = max(time.Second, time.Until(deadline)-5*time.Second)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return ReconciliationReport{}, fmt.Errorf("reconcile ledger: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT set_config('statement_timeout',$1,true)`, fmt.Sprint(limit.Milliseconds())); err != nil {
		return ReconciliationReport{}, fmt.Errorf("reconcile ledger: %w", err)
	}
	return reconcileQuery(ctx, tx)
}

func reconcileQuery(ctx context.Context, query interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (ReconciliationReport, error) {
	var report ReconciliationReport
	var debit, credit string
	// One statement gives totals and exceptions the same database snapshot.
	// Start from journal headers so a header with no postings cannot disappear.
	err := query.QueryRow(ctx, `
		WITH balances AS (
			SELECT t.id, count(p.id) AS posting_count,
			       COALESCE(sum(p.debit_kobo),0) AS debit,
			       COALESCE(sum(p.credit_kobo),0) AS credit
			FROM ledger.transactions t
			LEFT JOIN ledger.postings p ON p.transaction_id=t.id
			GROUP BY t.id
		), totals AS (
			SELECT count(*) AS transactions, COALESCE(sum(debit),0)::text AS debit, COALESCE(sum(credit),0)::text AS credit,
			       count(*) FILTER (WHERE debit<>credit OR posting_count<2) AS unbalanced
			FROM balances
		)
		SELECT transactions, debit, credit, unbalanced,
		       ARRAY(SELECT id::text FROM balances WHERE debit<>credit OR posting_count<2 ORDER BY id LIMIT $1)
		FROM totals`, maxReportedIDs).Scan(&report.TransactionCount, &debit, &credit, &report.UnbalancedCount, &report.UnbalancedIDs)
	if err != nil {
		return ReconciliationReport{}, fmt.Errorf("reconcile ledger: %w", err)
	}
	var debitOK, creditOK bool
	report.DebitKobo, debitOK = new(big.Int).SetString(debit, 10)
	report.CreditKobo, creditOK = new(big.Int).SetString(credit, 10)
	if !debitOK || !creditOK {
		return ReconciliationReport{}, fmt.Errorf("reconcile ledger: totals are not whole kobo")
	}
	return report, nil
}
