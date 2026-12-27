package onboarding

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresOnboardingPersistsVersionsMasksSettlementAndReconcilesExpiry(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("KREDIT_INTEGRATION=1 and DATABASE_URL are required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	userID, orgID := uuid.NewString(), uuid.NewString()
	_, err = pool.Exec(ctx, `INSERT INTO app.users(id,normalized_email,status) VALUES($1,$2,'active')`, userID, "onboarding-"+userID+"@example.test")
	if err == nil {
		_, err = pool.Exec(ctx, `INSERT INTO app.organizations(id,legal_name,business_type,business_address,industry,status) VALUES($1,'Onboarding Test Ltd','limited_company','Lagos','testing','onboarding')`, orgID)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM app.organizations WHERE id=$1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM app.platform_role_assignments WHERE user_id=$1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM app.users WHERE id=$1`, userID)
	}()
	store := NewPostgresStore(pool)
	p, err := store.Ensure(orgID, userID, true, true)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = store.UpdateRepresentative(orgID, userID, RepresentativeInput{ExpectedVersion: p.Version, Name: "Ada", Title: "Director"})
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = store.UpdateSettlement(orgID, userID, SettlementInput{ExpectedVersion: p.Version, Provider: "provider", ProviderReference: "opaque-provider-reference", BankName: "Demo Bank", AccountName: "Onboarding Test Ltd", AccountLast4: "9876"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'platform_owner',$1::uuid,'Synthetic reviewer')`, userID); err != nil {
		t.Fatal(err)
	}
	p, _, err = store.RecordSettlementDecisionForReference(orgID, userID, "opaque-provider-reference", p.Version, "verified", "")
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewPostgresStore(pool)
	loaded, _, err := restarted.Get(orgID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SettlementAccountLast4 != "9876" || loaded.SettlementProviderReference != "opaque-provider-reference" || loaded.Version != p.Version {
		t.Fatalf("persistence mismatch: %#v", loaded)
	}
	var snapshot string
	err = pool.QueryRow(ctx, `SELECT snapshot::text FROM app.supplier_onboarding_revisions WHERE organization_id=$1 ORDER BY profile_version DESC LIMIT 1`, orgID).Scan(&snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if containsText(snapshot, "1234567890") {
		t.Fatal("full account number leaked into onboarding history")
	}
	p, _, err = store.SubmitKYB(orgID, userID, "kyb-reference", p.Version)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = store.RecordKYBDecisionForReference(orgID, userID, "kyb-reference", p.Version, "approved", "", time.Now().UTC().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `UPDATE app.supplier_onboarding_profiles SET kyb_expires_at=now()-interval '1 minute' WHERE organization_id=$1::uuid`, orgID); err != nil {
		t.Fatal(err)
	}
	changed, err := restarted.Reconcile(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range changed {
		if item.OrganizationID == orgID && item.KYBState == "expired" && item.ReadinessState == "expired" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected reconciliation to durably expire provider evidence")
	}
	var outboxCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM app.outbox_events WHERE aggregate_type='supplier_onboarding' AND aggregate_id=$1 AND event_type='SupplierOnboardingRequirementExpired'`, orgID).Scan(&outboxCount); err != nil || outboxCount != 1 {
		t.Fatalf("expected one atomic expiry outbox event, count=%d err=%v", outboxCount, err)
	}
	// A refused business stays refused when only its bank check runs out.
	if _, err = pool.Exec(ctx, `UPDATE app.supplier_onboarding_profiles SET kyb_state='rejected',readiness_state='rejected',settlement_state='pending_verification',settlement_changed_at=now()-interval '73 hours' WHERE organization_id=$1::uuid`, orgID); err != nil {
		t.Fatal(err)
	}
	if _, err = restarted.Reconcile(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if refused, _, err := restarted.Get(orgID); err != nil || refused.ReadinessState != "rejected" || refused.SettlementState != "expired" {
		t.Fatalf("a refusal was replaced: %s %s %v", refused.ReadinessState, refused.SettlementState, err)
	}
}

func containsText(value, part string) bool {
	for i := 0; i+len(part) <= len(value); i++ {
		if value[i:i+len(part)] == part {
			return true
		}
	}
	return false
}

func TestSettlementApprovalNeedsIdentityAndRegistration(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("KREDIT_INTEGRATION=1 and DATABASE_URL are required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	user, org := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO app.users(id,normalized_email,status) VALUES($1,$2,'active')`, user, "settlement-"+user+"@example.test")
	exec(`INSERT INTO app.organizations(id,legal_name,business_type,business_address,industry,status) VALUES($1,'Ada Stores','unregistered_business','Lagos','testing','onboarding')`, org)
	exec(`INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'platform_owner',$1::uuid,'Synthetic reviewer')`, user)
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM app.settlement_registrations WHERE organization_id=$1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM app.organizations WHERE id=$1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM app.platform_role_assignments WHERE user_id=$1`, user)
		_, _ = pool.Exec(ctx, `DELETE FROM app.users WHERE id=$1`, user)
	}()
	store := NewPostgresStore(pool)
	p, err := store.Ensure(org, user, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if p, _, err = store.UpdateRepresentative(org, user, RepresentativeInput{ExpectedVersion: p.Version, Name: "Ada Trader", Title: "Owner"}); err != nil {
		t.Fatal(err)
	}
	evidence := SettlementEvidence{Provider: "provider", ConnectionIdentity: strings.Repeat("a", 64)}
	submit := func(holder string) {
		t.Helper()
		if p, _, err = store.UpdateSettlement(org, user, SettlementInput{ExpectedVersion: p.Version, Provider: "provider", ProviderReference: "destination", BankName: "Demo Bank", AccountName: holder, AccountLast4: "9876"}); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(want error) {
		t.Helper()
		if _, _, err := store.ApproveSettlement(org, user, "destination", p.Version, evidence, "Reviewed ownership evidence"); !errors.Is(err, want) {
			t.Fatalf("approval: got %v, want %v", err, want)
		}
		if saved, _, err := NewPostgresStore(pool).Get(org); err != nil || saved.SettlementState != "pending_verification" {
			t.Fatalf("a refused approval was saved: %s %v", saved.SettlementState, err)
		}
	}
	submit("Ada Trader")
	refused(ErrSettlementIdentity) // no identity check yet
	if p, _, err = store.SubmitKYB(org, user, "kyb-reference", p.Version); err != nil {
		t.Fatal(err)
	}
	if p, _, err = store.RecordKYBDecisionForReference(org, user, "kyb-reference", p.Version, "approved", "owner_identity_approved", time.Now().UTC().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	refused(ErrSettlementEvidence) // no provider registration
	exec(`INSERT INTO app.settlement_registrations(id,organization_id,provider,connection_identity,bank_code,account_last4,state,result) VALUES($1,$2::uuid,'provider',$3,'058','9876','REGISTERED','{"provider_reference":"destination","account_name":"Ada Trader"}')`, strings.Repeat("b", 32)+strings.ReplaceAll(org, "-", ""), org, evidence.ConnectionIdentity)
	exec(`UPDATE app.settlement_registrations SET state='MISMATCHED' WHERE organization_id=$1::uuid`, org)
	refused(ErrSettlementEvidence) // a mismatched registration is not evidence
	exec(`UPDATE app.settlement_registrations SET state='REGISTERED' WHERE organization_id=$1::uuid`, org)
	submit("Somebody Else")
	refused(ErrSettlementIdentity) // another person's account
	submit("Ada Trader")
	if _, _, err := store.ApproveSettlement(org, user, "destination", p.Version, evidence, "Reviewed ownership evidence"); err != nil {
		t.Fatalf("valid evidence was refused: %v", err)
	}
}
