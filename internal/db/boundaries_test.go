package db

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// boundaryTx runs fixtures as the owner and is always rolled back.
func boundaryTx(t *testing.T) (context.Context, pgx.Tx) {
	t.Helper()
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("integration database required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	return ctx, tx
}

func must(t *testing.T, ctx context.Context, tx pgx.Tx, query string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(ctx, query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// refusedWith runs one statement in a savepoint and requires it to fail.
func refusedWith(t *testing.T, ctx context.Context, tx pgx.Tx, text, query string, args ...any) {
	t.Helper()
	must(t, ctx, tx, "SAVEPOINT attempt")
	_, err := tx.Exec(ctx, query, args...)
	must(t, ctx, tx, "ROLLBACK TO SAVEPOINT attempt")
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Fatalf("expected %q, got %v", text, err)
	}
}

func boundaryUser(t *testing.T, ctx context.Context, tx pgx.Tx) string {
	id := uuid.NewString()
	must(t, ctx, tx, `INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, id, id+"@boundary.test")
	return id
}

func boundaryOrganization(t *testing.T, ctx context.Context, tx pgx.Tx) string {
	id := uuid.NewString()
	must(t, ctx, tx, `INSERT INTO app.organizations(id,legal_name,business_type,business_address,industry) VALUES($1::uuid,'Boundary fixture','limited_company','test','test')`, id)
	return id
}

func TestEveryRowPolicyIsInForce(t *testing.T) {
	ctx, tx := boundaryTx(t)
	rows, err := tx.Query(ctx, `SELECT DISTINCT c.oid::regclass::text FROM pg_policy p JOIN pg_class c ON c.oid=p.polrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname IN ('app','ledger') AND NOT c.relrowsecurity`)
	if err != nil {
		t.Fatal(err)
	}
	if ignored, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(ignored) > 0 {
		t.Fatalf("tables whose policies are ignored: %v %v", ignored, err)
	}
}

func TestAdministratorRolesNeedAnAccessManager(t *testing.T) {
	ctx, tx := boundaryTx(t)
	stranger, manager, target := boundaryUser(t, ctx, tx), boundaryUser(t, ctx, tx), boundaryUser(t, ctx, tx)
	must(t, ctx, tx, `INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'access_administrator',$1::uuid,'Boundary fixture')`, manager)
	grant := `INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,$2,$3::uuid,'Boundary fixture')`
	must(t, ctx, tx, `SET LOCAL ROLE kredit_worker`)
	refusedWith(t, ctx, tx, "permission denied", grant, target, "support_agent", manager)
	must(t, ctx, tx, `SET LOCAL ROLE kredit_app`)
	refusedWith(t, ctx, tx, "row-level security", grant, target, "support_agent", manager)
	must(t, ctx, tx, `SELECT set_config('app.current_user_id',$1,true)`, stranger)
	refusedWith(t, ctx, tx, "row-level security", grant, target, "support_agent", stranger)
	must(t, ctx, tx, `SELECT set_config('app.current_user_id',$1,true)`, manager)
	refusedWith(t, ctx, tx, "row-level security", grant, target, "platform_owner", manager)
	refusedWith(t, ctx, tx, "row-level security", grant, manager, "platform_admin", manager)
	must(t, ctx, tx, grant, target, "support_agent", manager)
}

func TestReceiptNumbersBelongToOneRetailer(t *testing.T) {
	ctx, tx := boundaryTx(t)
	owner := boundaryUser(t, ctx, tx)
	// The permission trigger is tested with the consumer store.
	must(t, ctx, tx, `ALTER TABLE app.consumer_events DISABLE TRIGGER consumer_event_permission_guard`)
	sale := func(org string) string {
		id := uuid.NewString()
		must(t, ctx, tx, `INSERT INTO app.consumer_sales(id,organization_id,created_by,target_type,target_value,terms,agreement_hash) VALUES($1::uuid,$2::uuid,$3::uuid,'email','x@boundary.test','{}','h')`, id, org, owner)
		return id
	}
	first, other := boundaryOrganization(t, ctx, tx), boundaryOrganization(t, ctx, tx)
	one, two, elsewhere := sale(first), sale(first), sale(other)
	insert := `INSERT INTO app.consumer_events(id,sale_id,actor_id,action,amount_kobo,reference,related_id) VALUES($1::uuid,$2::uuid,$3::uuid,$4,100,$5,$6::uuid)`
	payment := uuid.NewString()
	must(t, ctx, tx, insert, payment, one, owner, "payment", "RCPT-1", nil)
	refusedWith(t, ctx, tx, "already recorded", insert, uuid.NewString(), two, owner, "payment", "RCPT-1", nil)
	must(t, ctx, tx, insert, uuid.NewString(), elsewhere, owner, "payment", "RCPT-1", nil)
	must(t, ctx, tx, insert, uuid.NewString(), one, owner, "reverse_payment", "", payment)
	must(t, ctx, tx, insert, uuid.NewString(), one, owner, "payment", "RCPT-1", nil)
}

func TestOneBankPermissionCannotBePromisedTwice(t *testing.T) {
	ctx, tx := boundaryTx(t)
	buyer, org := boundaryUser(t, ctx, tx), boundaryOrganization(t, ctx, tx)
	business, mandate := uuid.NewString(), uuid.NewString()
	must(t, ctx, tx, `INSERT INTO app.businesses(id,owner_user_id,legal_name,business_type,business_address,industry) VALUES($1::uuid,$2::uuid,'Fixture buyer','limited_company','Lagos','retail')`, business, buyer)
	must(t, ctx, tx, `INSERT INTO app.payment_mandates(id,buyer_subject_type,buyer_subject_id,provider,provider_mandate_id,mandate_type,amount_ceiling_kobo,state,accepted_disclosure_version) VALUES($1::uuid,'business',$2::uuid,'boundary',$1,'variable',10000,'active','v1')`, mandate, business)
	request := `INSERT INTO app.credit_requests(supplier_organization_id,buyer_user_id,buyer_business_id,principal_kobo,goods_description,due_date,collection_at,state,created_by,mandate_id) VALUES($1::uuid,$2::uuid,$3::uuid,$4,'goods',current_date+7,now()+interval '7 days','DRAFT',$2::uuid,$5::uuid)`
	must(t, ctx, tx, request, org, buyer, business, 6000, mandate)
	refusedWith(t, ctx, tx, "already committed", request, org, buyer, business, 6000, mandate)
	must(t, ctx, tx, request, org, buyer, business, 4000, mandate)
}

func TestExpiredPersonalExportsAreErased(t *testing.T) {
	ctx, tx := boundaryTx(t)
	user := boundaryUser(t, ctx, tx)
	var request, payload string
	if err := tx.QueryRow(ctx, `INSERT INTO app.privacy_requests(requester_user_id,request_type,details) VALUES($1::uuid,'ACCESS','Boundary fixture') RETURNING id::text`, user).Scan(&request); err != nil {
		t.Fatal(err)
	}
	must(t, ctx, tx, `INSERT INTO app.privacy_exports(request_id,object_reference,content_sha256,payload,expires_at) VALUES($1::uuid,'boundary',repeat('a',64),'{"email":"private"}',now()-interval '1 minute')`, request)
	must(t, ctx, tx, `SET LOCAL ROLE kredit_worker`)
	must(t, ctx, tx, `SELECT app.purge_expired_private_data()`)
	must(t, ctx, tx, `RESET ROLE`)
	if err := tx.QueryRow(ctx, `SELECT payload::text FROM app.privacy_exports WHERE request_id=$1::uuid`, request).Scan(&payload); err != nil || payload != "{}" {
		t.Fatalf("expired export kept: %s %v", payload, err)
	}
}
