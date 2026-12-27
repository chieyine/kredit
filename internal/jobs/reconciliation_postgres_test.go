package jobs

import (
	"context"
	"os"
	"strings"
	"testing"

	"kredit/internal/identifier"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestReconciliationReportsEveryBadJournal(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("isolated integration database required")
	}
	pool, err := pgxpool.New(t.Context(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// The oldest identifiers are listed first, and these sort before any real one.
	ids := []string{"00000000-0000-7000-8000-000000000001", "00000000-0000-7000-8000-000000000002"}
	remove := func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM ledger.transactions WHERE id=ANY($1::uuid[])`, ids); err != nil {
			t.Error(err)
		}
	}
	remove()
	defer remove()
	for _, id := range ids {
		if _, err = pool.Exec(t.Context(), `INSERT INTO ledger.transactions(id,event_type,reference_type,reference_id,idempotency_key,effective_at) VALUES($1::uuid,'test','test',uuidv7(),$2,now())`, id, identifier.New()); err != nil {
			t.Fatal(err)
		}
	}
	if err = reconcileLedger(t.Context(), pool, nil); err == nil || !strings.Contains(err.Error(), strings.Join(ids, ",")) {
		t.Fatalf("reconciliation exceptions = %v", err)
	}
}
