package orders

import (
	"testing"

	"kredit/internal/ledger"

	"github.com/google/uuid"
)

// A note drafted before the customer confirmed receipt has no obligation yet.
// Applying it must reduce the debt that exists by then, and must finish notes
// that an earlier version marked approved without reducing anything.
func TestCreditNoteDraftedBeforeActivationReducesTheDebt(t *testing.T) {
	f := newAuditFixture(t)
	store := NewPostgresStore(f.runtime.Raw(), ledger.NewPostgresStore(f.runtime.Raw()))
	insert := func(status string) string {
		t.Helper()
		id := uuid.NewString()
		tx, err := f.admin.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(f.ctx) }()
		// Recreates rows as earlier versions stored them.
		if _, err = tx.Exec(f.ctx, `SET LOCAL session_replication_role=replica`); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, `INSERT INTO app.order_credit_notes(id,order_id,supplier_organization_id,amount_kobo,reason,issued_by,status,approved_by,approved_at)
			VALUES($1::uuid,$2::uuid,$3::uuid,2500,'damaged cartons',$4::uuid,$5,CASE WHEN $5='approved' THEN $4::uuid END,CASE WHEN $5='approved' THEN now() END)`, id, f.order[0], f.org, f.owner, status); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
		return id
	}
	outstanding := int64(10000)
	for _, status := range []string{"draft", "approved"} {
		id := insert(status)
		for range 2 { // the second call is a replay
			if err := store.ApproveCreditNote(f.as(f.owner), id, f.owner); err != nil {
				t.Fatalf("%s note: %v", status, err)
			}
		}
		outstanding -= 2500
		if n := f.scalar(t, `SELECT outstanding_kobo FROM app.obligations WHERE id=$1::uuid`, f.obligation[0]); n != outstanding {
			t.Fatalf("%s note left %d kobo outstanding, want %d", status, n, outstanding)
		}
		if n := f.scalar(t, `SELECT count(*) FROM app.order_credit_notes WHERE id=$1::uuid AND obligation_id=$2::uuid AND status='approved'`, id, f.obligation[0]); n != 1 {
			t.Fatalf("%s note was not bound to its own obligation", status)
		}
		if n := f.scalar(t, `SELECT count(*) FROM ledger.transactions WHERE reference_id=$1`, id); n != 1 {
			t.Fatalf("%s note posted %d journals", status, n)
		}
	}
}
