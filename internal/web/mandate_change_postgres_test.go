package web

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"kredit/internal/config"
	"kredit/internal/credit"
	"kredit/internal/db"
	"kredit/internal/jobs"
	"kredit/internal/ledger"
	"kredit/internal/mandates"
)

// The request that changed a bank permission can end before every sale was
// updated. The worker's own database role must finish it from the saved change,
// and a half-restored permission must not collect meanwhile.
func TestWorkerFinishesAPartlySavedPermissionChange(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("APP_DATABASE_URL") == "" || os.Getenv("RIVER_DATABASE_URL") == "" {
		t.Skip("integration database and restricted logins required")
	}
	ctx := t.Context()
	open := func(url, role string) *db.Pool {
		t.Helper()
		database, err := db.OpenAsRole(ctx, url, role)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(database.Close)
		return database
	}
	admin, err := db.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	cfg := config.Config{Environment: "development", Currency: "NGN", MoneyUnit: "kobo", CollectionProvider: "mock", TokenHashKey: "mandate-change-test", Timezone: "Africa/Lagos"}
	app := NewRuntimeWithDB(cfg, open(os.Getenv("APP_DATABASE_URL"), "kredit_app"))
	worker := NewRuntimeWithDB(cfg.ForWorker(), open(os.Getenv("RIVER_DATABASE_URL"), "kredit_worker"))
	exec := func(query string, args ...any) {
		t.Helper()
		if _, e := admin.Raw().Exec(ctx, query, args...); e != nil {
			t.Fatalf("fixture: %v", e)
		}
	}
	buyer, seller, org, business := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{buyer, seller} {
		exec(`INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, id, id+"@mandate-change.test")
	}
	exec(`INSERT INTO app.organizations(id,legal_name,business_type,business_address,industry) VALUES($1::uuid,'Change supplier','limited_company','test','test')`, org)
	exec(`INSERT INTO app.memberships(organization_id,user_id,role,status) VALUES($1::uuid,$2::uuid,'owner','active')`, org, seller)
	exec(`INSERT INTO app.businesses(id,owner_user_id,legal_name,business_type,business_address,industry) VALUES($1::uuid,$2::uuid,'Change buyer','limited_company','test','test')`, business, buyer)
	exec(`INSERT INTO app.trade_relationships(supplier_organization_id,buyer_business_id,status) VALUES($1::uuid,$2::uuid,'active')`, org, business)
	ended, err := app.Mandates.CreateAuthorizationSession(ctx, mandates.AuthorizationInput{UserID: buyer, BusinessID: business, SupplierOrganizationID: org, AmountCeiling: 9000000, Purpose: "purchase"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	sales := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	states := []string{credit.Active, credit.Active, credit.Cancelled}
	var obligation string
	for i, id := range sales {
		exec(`INSERT INTO app.credit_requests(id,supplier_organization_id,buyer_user_id,buyer_business_id,principal_kobo,goods_description,due_date,collection_at,state,mandate_id,created_by) VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,1000000,'cartons',current_date,now()-interval '1 day',$5,$6::uuid,$7::uuid)`, id, org, buyer, business, states[i], ended.ID, seller)
		view := credit.View{Request: credit.CreditRequest{ID: id, SupplierOrganizationID: org, BuyerUserID: buyer, BuyerBusinessID: business, PrincipalKobo: ledger.Money(1000000), GoodsDescription: "cartons", DueDate: now.Format("2006-01-02"), CollectionAt: now.Add(-24 * time.Hour), State: states[i], MandateID: ended.ID, Currency: "NGN", CreatedBy: seller, CreatedAt: now, UpdatedAt: now, Version: 1}, Mandate: &ended}
		snapshot, _ := json.Marshal(view)
		exec(`INSERT INTO app.credit_aggregate_snapshots(credit_request_id,supplier_organization_id,buyer_user_id,aggregate,version) VALUES($1,$2,$3,$4,1)`, id, org, buyer, snapshot)
		if i == 0 {
			agreement, journal := uuid.NewString(), uuid.NewString()
			obligation = uuid.NewString()
			exec(`INSERT INTO app.agreement_versions(id,credit_request_id,version,canonical_json,document_hash,terms_version,privacy_version,created_by) VALUES($1::uuid,$2::uuid,1,'{}',$3,'v1','v1',$4::uuid)`, agreement, id, "change-"+agreement, seller)
			exec(`INSERT INTO ledger.transactions(id,event_type,reference_type,reference_id,idempotency_key,effective_at) VALUES($1::uuid,'change_fixture','credit_request',$2,$3,now())`, journal, id, "change-fixture-"+id)
			exec(`INSERT INTO app.obligations(id,credit_request_id,agreement_version_id,supplier_organization_id,buyer_business_id,principal_kobo,currency,lifecycle_status,payment_status,outstanding_kobo,base_fee_kobo,ledger_transaction_id,activated_at) VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,1000000,'NGN','ACTIVE','UNPAID',1000000,0,$6::uuid,now())`, obligation, id, agreement, org, business, journal)
			schedule := uuid.NewString()
			exec(`INSERT INTO app.repayment_schedules(id,obligation_id,schedule_type,timezone,allocation_policy,cadence,grace_hours,status) VALUES($1::uuid,$2::uuid,'equal','Africa/Lagos','due_date_order','custom',0,'ACTIVE')`, schedule, obligation)
			exec(`INSERT INTO app.schedule_items(schedule_id,sequence,principal_due_kobo,due_at,grace_hours,collection_at,state) VALUES($1::uuid,1,1000000,now()-interval '1 day',0,now()-interval '1 day','OPEN')`, schedule)
		}
	}
	line := uuid.NewString()
	exec(`INSERT INTO app.trade_lines(id,supplier_organization_id,buyer_user_id,buyer_business_id,approved_limit_kobo,available_limit_kobo,cadence,default_grace_hours,start_at,end_at,state,mandate_id,mandate_active,terms_version) VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,500000,500000,'monthly',24,now()-interval '1 hour',now()+interval '90 days','ACTIVE',$5::uuid,true,'v1')`, line, org, buyer, business, ended.ID)

	finish := func() {
		t.Helper()
		exec(`UPDATE app.mandate_changes SET created_at=now()-interval '5 minutes' WHERE user_id=$1::uuid AND finished_at IS NULL`, buyer)
		if err := worker.enqueueMandateChanges(ctx); err != nil {
			t.Fatal(err)
		}
		var resource string
		if err := admin.Raw().QueryRow(ctx, `SELECT args->>'resource_id' FROM jobs.river_job WHERE args->>'operation'=$1 AND args->>'resource_id' LIKE '%:'||$2 AND state='available' ORDER BY id DESC LIMIT 1`, opFinishMandateChange, buyer).Scan(&resource); err != nil {
			t.Fatalf("the unfinished change was not queued: %v", err)
		}
		if err := worker.HandleCollectionJob(ctx, cfg, jobs.CollectionArgs{Operation: opFinishMandateChange, ResourceID: resource}); err != nil {
			t.Fatal(err)
		}
		exec(`DELETE FROM jobs.river_job WHERE args->>'resource_id'=$1`, resource)
		var unfinished int
		if err := admin.Raw().QueryRow(ctx, `SELECT count(*) FROM app.mandate_changes WHERE user_id=$1::uuid AND finished_at IS NULL`, buyer).Scan(&unfinished); err != nil || unfinished != 0 {
			t.Fatalf("unfinished=%d %v", unfinished, err)
		}
	}
	expect := func(sale, mandateID string, status mandates.Status) {
		t.Helper()
		var savedID, projectedID, projectedStatus string
		if err := admin.Raw().QueryRow(ctx, `SELECT c.mandate_id::text,s.aggregate->'mandate'->>'id',s.aggregate->'mandate'->>'status' FROM app.credit_requests c JOIN app.credit_aggregate_snapshots s ON s.credit_request_id=c.id::text WHERE c.id=$1::uuid`, sale).Scan(&savedID, &projectedID, &projectedStatus); err != nil {
			t.Fatal(err)
		}
		if savedID != mandateID || projectedID != mandateID || projectedStatus != string(status) {
			t.Fatalf("sale has %s / %s %s, want %s %s", savedID, projectedID, projectedStatus, mandateID, status)
		}
	}

	// The bank cancelled it, and then the request ended.
	if _, err = app.Mandates.CancelMandate(ctx, ended.ProviderID, "Cancelled by the buyer"); err != nil {
		t.Fatal(err)
	}
	expect(sales[0], ended.ID, mandates.Active)
	if _, err = app.Mandates.RestoreAuthorization(ctx, ended.ProviderID); !errors.Is(err, mandates.ErrChangeUnfinished) {
		t.Fatalf("a restore began before the cancellation was saved: %v", err)
	}
	finish()
	expect(sales[0], ended.ID, mandates.Cancelled)
	expect(sales[1], ended.ID, mandates.Cancelled)
	var active bool
	var lineMandate string
	readLine := func() {
		t.Helper()
		if err := admin.Raw().QueryRow(ctx, `SELECT mandate_active,mandate_id::text FROM app.trade_lines WHERE id=$1::uuid`, line).Scan(&active, &lineMandate); err != nil {
			t.Fatal(err)
		}
	}
	if readLine(); active {
		t.Fatal("the credit line still has an active permission")
	}

	// The bank restored it; only the first sale was updated.
	restored, err := app.Mandates.RestoreAuthorization(ctx, ended.ProviderID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = app.Credit.SetMandate(sales[0], buyer, restored); err != nil {
		t.Fatal(err)
	}
	debit := func() string {
		_, e := admin.Raw().Exec(ctx, `INSERT INTO app.collection_reservations(obligation_id,outstanding_snapshot_version,reserved_amount_kobo,state,expires_at,idempotency_key) VALUES($1::uuid,1,1000000,'PROCESSING',now()+interval '1 hour',$2)`, obligation, uuid.NewString())
		if e == nil {
			return ""
		}
		return e.Error()
	}
	const blocked = "not saved everywhere yet"
	if got := debit(); !strings.Contains(got, blocked) {
		t.Fatalf("a half-restored permission could collect: %q", got)
	}
	if _, err = app.Mandates.RestoreAuthorization(ctx, ended.ProviderID); !errors.Is(err, mandates.ErrChangeUnfinished) {
		t.Fatalf("a second restore was started: %v", err)
	}
	finish()
	expect(sales[0], restored.ID, mandates.Active)
	expect(sales[1], restored.ID, mandates.Active)
	// A closed sale cannot take a new permission and must not hold up the rest.
	expect(sales[2], ended.ID, mandates.Cancelled)
	if readLine(); !active || lineMandate != restored.ID {
		t.Fatalf("credit line: active=%v mandate=%s", active, lineMandate)
	}
	if got := debit(); strings.Contains(got, blocked) {
		t.Fatal("a finished restore still blocks collection")
	}
}
