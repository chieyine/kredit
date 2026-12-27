//go:build integration

package identity

import (
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"kredit/internal/db"
	"kredit/internal/platform/paging"
)

// Pages run across provider accounts, with checks still open first.
func TestSavedChecksReachEveryRowAcrossAccounts(t *testing.T) {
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
	person := uuid.NewString()
	if _, err = admin.Exec(ctx, `INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, person, person+"@paging.test"); err != nil {
		t.Fatal(err)
	}
	accounts := []*NativeLookup{}
	for _, name := range []string{"first-" + person, "second-" + person} {
		account, err := NewNativeLookup(runtime.Raw(), name, "https://identity.example.test", "synthetic")
		if err != nil {
			t.Fatal(err)
		}
		accounts = append(accounts, account)
		if _, err = admin.Exec(ctx, `INSERT INTO app.native_identity_sessions(user_id,provider,subject_id,kind,state) SELECT $1::uuid,$2,uuidv7(),'business',CASE WHEN n%50=0 THEN 'pending' ELSE 'failed' END FROM generate_series(1,130) n`, person, name); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		_, _ = admin.Exec(ctx, `DELETE FROM app.native_identity_sessions WHERE user_id=$1::uuid`, person)
	}()
	first, next, err := ListNativeCases(WithActor(ctx, person), accounts, false, "")
	if err != nil || len(first) != paging.Size || next == "" {
		t.Fatalf("first page: %d %q %v", len(first), next, err)
	}
	for i, item := range first {
		if (item.State == "pending") != (i < 4) {
			t.Fatalf("row %d is %s; open checks must come first", i, item.State)
		}
	}
	second, last, err := ListNativeCases(WithActor(ctx, person), accounts, false, next)
	if err != nil || last != "" {
		t.Fatalf("second page: %q %v", last, err)
	}
	seen := map[string]bool{}
	for _, item := range append(first, second...) {
		seen[item.ID] = true
	}
	if len(seen) != 260 || len(first)+len(second) != 260 {
		t.Fatalf("read %d rows, %d different, want 260", len(first)+len(second), len(seen))
	}
}
