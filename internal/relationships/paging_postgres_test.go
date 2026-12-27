//go:build integration

package relationships

import (
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"kredit/internal/db"
)

// A decision still in force must be found even when newer decisions about other
// suppliers fill the first page.
func TestConsentHistoryPagesAndKeepsTheDecisionInForce(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("APP_DATABASE_URL") == "" {
		t.Skip("integration database required")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	runtime, err := db.OpenAsRole(ctx, os.Getenv("APP_DATABASE_URL"), "kredit_app")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	buyer, quiet, busy := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, e := admin.Exec(ctx, query, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, buyer, buyer+"@paging.test")
	for _, id := range []string{quiet, busy} {
		exec(`INSERT INTO app.organizations(id,legal_name,business_type,business_address,industry) VALUES($1::uuid,'Paging supplier','limited_company','test','test')`, id)
	}
	const insert = `INSERT INTO app.relationship_consents(buyer_user_id,supplier_organization_id,consent_type,version,evidence_hash,granted,created_at) SELECT $1::uuid,$2::uuid,'payment_reminders','v1','synthetic',n%2=1,now()-$4::interval FROM generate_series(1,$3::integer) n`
	exec(insert, buyer, quiet, 1, "1 day")
	exec(insert, buyer, busy, 204, "0")
	s := NewPostgresStore(runtime.Raw())
	first, next, err := s.List(ctx, buyer, "")
	if err != nil || len(first) != 200 || next == "" {
		t.Fatalf("first page: %d %q %v", len(first), next, err)
	}
	second, last, err := s.List(ctx, buyer, next)
	if err != nil || len(second) != 5 || last != "" {
		t.Fatalf("second page: %d %q %v", len(second), last, err)
	}
	seen := map[string]bool{}
	for _, item := range append(first, second...) {
		seen[item.ID] = true
	}
	current, err := s.Current(ctx, buyer)
	if err != nil || len(seen) != 205 || len(current) != 2 {
		t.Fatalf("different=%d current=%d %v", len(seen), len(current), err)
	}
	for _, item := range current {
		if item.SupplierOrgID == quiet && !item.Granted {
			t.Fatal("the older permission still in force was lost")
		}
	}
}
