package credit

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"kredit/internal/identifier"
	"kredit/internal/ledger"
	"kredit/internal/mandates"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Any app instance must be able to change a sale that another instance created,
// and a stranger must not.
func TestColdStoresCanChangeASale(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" {
		t.Skip("isolated database required")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	cfg := admin.Config().Copy()
	cfg.ConnConfig.RuntimeParams["role"] = "kredit_app"
	app, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	seller, buyer, stranger, org, business := identifier.New(), identifier.New(), identifier.New(), identifier.New(), identifier.New()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{seller, buyer, stranger} {
		exec(`INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, id, "cold-"+id+"@example.test")
	}
	exec(`INSERT INTO app.organizations(id,legal_name,business_type,business_address,industry) VALUES($1::uuid,'Cold supplier','limited_company','Lagos','retail')`, org)
	exec(`INSERT INTO app.memberships(organization_id,user_id,role,status) VALUES($1::uuid,$2::uuid,'owner','active')`, org, seller)
	exec(`INSERT INTO app.businesses(id,owner_user_id,legal_name,business_type,business_address,industry) VALUES($1::uuid,$2::uuid,'Cold buyer','limited_company','Lagos','retail')`, business, buyer)
	exec(`INSERT INTO app.trade_relationships(supplier_organization_id,buyer_business_id,status) VALUES($1::uuid,$2::uuid,'active')`, org, business)

	cold := func() *PostgresStore {
		return NewPostgresStore(app, NewStore(mandates.NewMockProvider(), ledger.NewPostgresStore(app)))
	}
	due := time.Now().UTC().AddDate(0, 0, 14)
	sale, err := cold().Create(CreateInput{SupplierOrganizationID: org, SupplierLegalName: "Cold supplier", BuyerUserID: buyer, BuyerBusinessID: business, BuyerLegalName: "Cold buyer", PrincipalKobo: 100000, GoodsDescription: "goods", DueDate: due.Format("2006-01-02"), CollectionAt: due.Add(48 * time.Hour), CreatedBy: seller})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cold().Send(sale.ID, stranger); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("a stranger reached the sale: %v", err)
	}
	if _, err := cold().Send(sale.ID, seller); err != nil {
		t.Fatalf("send from a cold instance: %v", err)
	}
	view, err := cold().Review(sale.ID, buyer)
	if err != nil {
		t.Fatalf("review from a cold instance: %v", err)
	}
	if _, err := cold().GetForSupplierContext(ctx, sale.ID, ""); err == nil {
		t.Fatal("a sale was read without naming a supplier")
	}
	var state string
	if err := admin.QueryRow(ctx, `SELECT state FROM app.credit_requests WHERE id=$1::uuid`, sale.ID).Scan(&state); err != nil || state != view.Request.State {
		t.Fatalf("saved state=%q want %q: %v", state, view.Request.State, err)
	}
}
