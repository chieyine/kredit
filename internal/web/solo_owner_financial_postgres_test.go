package web

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"kredit/internal/auth"
	"kredit/internal/config"
	"kredit/internal/db"
	"kredit/internal/operations"
	"kredit/internal/schedules"

	"github.com/google/uuid"
)

// The solo owner's "Approve my own change" must work through the restricted
// login that production uses, which cannot see a supplier's rows by default.
func TestSoloOwnerApprovesOwnFinancialChangeAsRestrictedRole(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" || os.Getenv("APP_DATABASE_URL") == "" {
		t.Skip("integration database and restricted login required")
	}
	t.Setenv("SETTINGS_ENCRYPTION_KEY", "isolated-test-settings-encryption-root-32-bytes")
	ctx := context.Background()
	admin, err := db.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	restricted, err := db.OpenAsRole(ctx, os.Getenv("APP_DATABASE_URL"), "kredit_app")
	if err != nil {
		t.Fatal(err)
	}
	defer restricted.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, e := admin.Raw().Exec(ctx, query, args...); e != nil {
			t.Fatalf("fixture: %v", e)
		}
	}
	cfg := config.Config{Environment: "development", Version: "test", Currency: "NGN", MoneyUnit: "kobo", CollectionProvider: "mock", TokenHashKey: "solo-owner-financial-test-secret", PublicBaseURL: "http://localhost"}
	runtime := NewRuntimeWithDB(cfg, restricted)
	server := NewServerWithRuntime(cfg, slog.Default(), runtime)

	challenge, code, err := runtime.Auth.RequestOTP(uuid.NewString()+"@solo-owner.test", "email", "login")
	if err != nil {
		t.Fatal(err)
	}
	user, _, token, err := runtime.Auth.VerifyOTP(challenge.ID, code, "test")
	if err != nil {
		t.Fatal(err)
	}
	method, err := runtime.Auth.BeginTOTPEnrollment(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, session, err := runtime.Auth.StepUpSession(token, auth.TOTPCode(method.Secret, time.Now().UTC()))
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'platform_owner',$1::uuid,'Solo owner financial test')`, user.ID)
	defer closeTestOperator(t, admin.Raw(), user.ID, challenge.ID)

	org, seller, buyer, business, sale, agreement, obligation, journal := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{seller, buyer} {
		exec(`INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, id, id+"@solo-owner.test")
	}
	exec(`INSERT INTO app.organizations(id,legal_name,business_type,business_address,industry) VALUES($1::uuid,'Solo test supplier','limited_company','synthetic','test')`, org)
	exec(`INSERT INTO app.memberships(organization_id,user_id,role,status) VALUES($1::uuid,$2::uuid,'owner','active')`, org, seller)
	exec(`INSERT INTO app.businesses(id,owner_user_id,legal_name,business_type,business_address,industry) VALUES($1::uuid,$2::uuid,'Solo test buyer','limited_company','synthetic','test')`, business, buyer)
	exec(`INSERT INTO app.trade_relationships(supplier_organization_id,buyer_business_id,status) VALUES($1::uuid,$2::uuid,'active')`, org, business)
	exec(`INSERT INTO app.credit_requests(id,supplier_organization_id,buyer_user_id,buyer_business_id,principal_kobo,goods_description,due_date,collection_at,state,created_by) VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,5000000,'cartons',current_date+7,now()+interval '7 days','ACTIVE',$5::uuid)`, sale, org, buyer, business, seller)
	exec(`INSERT INTO app.agreement_versions(id,credit_request_id,version,canonical_json,document_hash,terms_version,privacy_version,created_by) VALUES($1::uuid,$2::uuid,1,'{}',$3,'v1','v1',$4::uuid)`, agreement, sale, "solo-"+agreement, seller)
	exec(`INSERT INTO ledger.transactions(id,event_type,reference_type,reference_id,idempotency_key,effective_at) VALUES($1::uuid,'solo_fixture','credit_request',$2,$3,now())`, journal, sale, "solo-fixture-"+sale)
	exec(`INSERT INTO app.obligations(id,credit_request_id,agreement_version_id,supplier_organization_id,buyer_business_id,principal_kobo,currency,lifecycle_status,payment_status,outstanding_kobo,base_fee_kobo,ledger_transaction_id,activated_at) VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,5000000,'NGN','ACTIVE','UNPAID',5000000,0,$6::uuid,now())`, obligation, sale, agreement, org, business, journal)
	snapshot, _ := json.Marshal(map[string]any{"request": map[string]any{"id": sale, "supplier_organization_id": org, "obligation_id": obligation, "version": 1}, "obligation": map[string]any{"id": obligation, "outstanding_kobo": 5000000, "payment_status": "UNPAID"}})
	exec(`INSERT INTO app.credit_aggregate_snapshots(credit_request_id,supplier_organization_id,buyer_user_id,aggregate,version) VALUES($1,$2,$3,$4,1)`, sale, org, buyer, snapshot)
	due := time.Now().UTC().AddDate(0, 0, 7)
	if _, _, err = schedules.NewPostgresStore(admin.Raw()).CreateDefault(obligation, 5000000, due.Format("2006-01-02"), due, 0); err != nil {
		t.Fatal(err)
	}

	store, ok := runtime.Operations.(*operations.PostgresStore)
	if !ok {
		t.Fatal("durable operations required")
	}
	change := operations.ChangeProposal{ID: uuid.NewString(), ObligationID: obligation, Kind: "write_off", Reason: "Documented correction above the threshold", Values: operations.ChangeValues{Amount: 2000000}, ExpiresAt: time.Now().Add(48 * time.Hour).Truncate(time.Microsecond)}
	if err = store.ProposeChange(db.WithTenantContext(ctx, user.ID, org), user.ID, change); err != nil {
		t.Fatal(err)
	}
	approve := func(target string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"target_type": "financial_change", "target_id": target, "reason": "Reviewed against the source records", "confirm": true})
		request := httptest.NewRequest(http.MethodPost, "/api/v1/ops/solo-owner/approve", bytes.NewReader(body))
		request.Header.Set("Idempotency-Key", uuid.NewString())
		request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		request.AddCookie(&http.Cookie{Name: csrfCookieName, Value: "solo-owner-csrf-1234"})
		request.Header.Set("X-CSRF-Token", "solo-owner-csrf-1234")
		request.Header.Set("Origin", "http://localhost")
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, request)
		return response
	}
	if response := approve(uuid.NewString()); response.Code == http.StatusOK {
		t.Fatal("an unknown change was approved")
	}
	if response := approve(change.ID); response.Code != http.StatusOK {
		t.Fatalf("own change was not approved: %d %s", response.Code, response.Body)
	}
	var outstanding int64
	if err = admin.Raw().QueryRow(ctx, `SELECT outstanding_kobo FROM app.obligations WHERE id=$1::uuid`, obligation).Scan(&outstanding); err != nil || outstanding != 3000000 {
		t.Fatalf("approved write-off was not applied: %d %v", outstanding, err)
	}

	// A saved balance that drifted is reported by the check and changed only by
	// the separate, protected rebuild.
	exec(`UPDATE app.memberships SET user_id=$2::uuid WHERE organization_id=$1::uuid`, org, user.ID)
	exec(`UPDATE app.obligations SET outstanding_kobo=2900000 WHERE id=$1::uuid`, obligation)
	call := func(method, path, key string, csrf bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/api/v1/organizations/"+org+"/credit-requests/"+sale+path, nil)
		request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		request.AddCookie(&http.Cookie{Name: csrfCookieName, Value: "solo-owner-csrf-1234"})
		request.Header.Set("Origin", "http://localhost")
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		if csrf {
			request.Header.Set("X-CSRF-Token", "solo-owner-csrf-1234")
		}
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, request)
		return response
	}
	balance := func(want int64) {
		t.Helper()
		if err := admin.Raw().QueryRow(ctx, `SELECT outstanding_kobo FROM app.obligations WHERE id=$1::uuid`, obligation).Scan(&outstanding); err != nil || outstanding != want {
			t.Fatalf("balance is %d, want %d (%v)", outstanding, want, err)
		}
	}
	var report struct {
		Saved   int64 `json:"cached_outstanding_kobo"`
		Rebuilt int64 `json:"rebuilt_outstanding_kobo"`
	}
	response := call(http.MethodGet, "/reconciliation", "", false)
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil || response.Code != http.StatusOK || report.Saved != 2900000 || report.Rebuilt != 3000000 {
		t.Fatalf("drift was not reported: %d %s", response.Code, response.Body)
	}
	balance(2900000)
	if response := call(http.MethodPost, "/reconciliation/rebuild", uuid.NewString(), false); response.Code != http.StatusForbidden {
		t.Fatalf("rebuild without a CSRF token: %d %s", response.Code, response.Body)
	}
	if response := call(http.MethodPost, "/reconciliation/rebuild", "", true); response.Code < 400 {
		t.Fatalf("rebuild without an idempotency key: %d", response.Code)
	}
	balance(2900000)
	if response := call(http.MethodPost, "/reconciliation/rebuild", uuid.NewString(), true); response.Code != http.StatusOK {
		t.Fatalf("rebuild failed: %d %s", response.Code, response.Body)
	}
	balance(3000000)
}
