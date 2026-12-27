package observability

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

var financialMetricNames = []string{
	"ledger_discrepancies", "balance_discrepancies", "schedule_discrepancies",
	"collection_payment_discrepancies", "settlement_discrepancies",
	"collection_unknown_states", "notification_dead_letters", "outbox_delivery_failures",
	"provider_webhook_oldest_unprocessed_seconds", "collection_oldest_unresolved_seconds",
	"financial_reviews_open", "financial_reviews_unassigned", "financial_review_oldest_open_seconds",
	"drawdown_receipt_issues_open", "drawdown_receipt_issue_oldest_open_seconds",
	"river_pending_jobs", "river_discarded_jobs", "active_obligations", "negative_outstanding_balances",
	"backup_last_success_timestamp_seconds",
	"worker_heartbeat_age_seconds",
}

// DurableFinancialMetrics returns platform-wide database aggregates, not process
// counters or tenant-filtered guesses. Missing/invalid instrumentation is an
// error, never a fabricated zero. The SQL function exposes no customer records.
// A worker that never reported, or whose record was removed, counts as silent
// since 1970. A worker that stopped normally ages from the moment it stopped.
func DurableFinancialMetrics(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	if pool == nil {
		return "", errors.New("financial monitoring database is unavailable")
	}
	rows, err := pool.Query(ctx, `SELECT metric,value FROM app.phase5_financial_metrics() UNION ALL SELECT metric,value FROM app.recovery_queue_metrics() UNION ALL SELECT metric,value FROM app.backup_metrics()
		UNION ALL SELECT 'worker_heartbeat_age_seconds',GREATEST(0,EXTRACT(epoch FROM clock_timestamp()-COALESCE((SELECT max(updated_at) FROM app.runtime_process_instances WHERE process='worker'),'epoch'::timestamptz)))::double precision`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	allowed := make(map[string]bool, len(financialMetricNames))
	for _, name := range financialMetricNames {
		allowed[name] = true
	}
	values := make(map[string]float64, len(allowed))
	for rows.Next() {
		var name string
		var value float64
		if err := rows.Scan(&name, &value); err != nil {
			return "", err
		}
		if _, duplicate := values[name]; !allowed[name] || duplicate || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
			return "", errors.New("invalid financial monitoring result")
		}
		values[name] = value
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(values) != len(allowed) {
		return "", errors.New("financial monitoring result is incomplete")
	}
	names := append([]string(nil), financialMetricNames...)
	sort.Strings(names)
	var out strings.Builder
	for _, name := range names {
		fmt.Fprintf(&out, "# TYPE kredit_%s gauge\nkredit_%s %s\n", name, name, strconv.FormatFloat(values[name], 'f', -1, 64))
	}
	return out.String(), nil
}
