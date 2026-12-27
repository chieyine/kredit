package collections

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"kredit/internal/identifier"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kredit/internal/onboarding"
	"kredit/internal/settlement"
)

func TestFrozenSettlementAndBankReceiptPermissions(t *testing.T) {
	f := financialFixture(t)
	ctx := context.Background()
	provider := NewMockProvider("settlement-fixture")
	engine := f.engine(provider)
	engine.RequireSettlementRoute()
	if _, err := engine.Start(ctx, f.id, "unconfigured:"+f.id, time.Now()); err == nil {
		t.Fatal("debit without bank destination")
	}
	if _, err := onboarding.NewPostgresStore(f.pool).Ensure(f.organization, f.user, true, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE app.supplier_onboarding_profiles SET settlement_state='verified',settlement_provider=$2,settlement_provider_reference='original-destination',settlement_account_name='Original Seller',settlement_account_last4='7890',settlement_bank_name='Synthetic Bank',billing_state='configured',billing_method='consolidated_invoice',billing_provider_reference='synthetic-invoice' WHERE organization_id=$1::uuid`, f.organization, provider.Name()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO app.settlement_registrations(id,organization_id,provider,connection_identity,bank_code,account_last4,state,result) VALUES($1,$2::uuid,$3,'0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef','000013','7890','REGISTERED','{"provider_reference":"original-destination"}')`, fmt.Sprintf("%x", sha256.Sum256([]byte(f.id))), f.organization, provider.Name()); err != nil {
		t.Fatal(err)
	}
	a, err := engine.Start(ctx, f.id, "with-route:"+f.id, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if a.SettlementRoute == nil || a.SettlementRoute.Destination != "original-destination" {
		t.Fatal("destination was not frozen")
	}
	if _, err = f.pool.Exec(ctx, `UPDATE app.supplier_onboarding_profiles SET settlement_provider_reference='changed-destination' WHERE organization_id=$1::uuid`, f.organization); err != nil {
		t.Fatal(err)
	}
	saved, ok := f.engine(provider).GetAttempt(a.ID)
	if !ok || saved.SettlementRoute == nil || saved.SettlementRoute.Destination != "original-destination" {
		t.Fatal("bank change redirected saved collection")
	}
	if _, err = f.pool.Exec(ctx, `INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'platform_owner',$1::uuid,'Synthetic settlement owner')`, f.user); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(f.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["role"] = "kredit_app"
	app, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	store := settlement.NewReceiptStore(app)
	items, _, err := store.List(ctx, f.user, "", "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range items {
		if item.AttemptID == a.ID {
			found = true
			if item.Outstanding != a.SucceededAmountKobo {
				t.Fatal("debit was incorrectly treated as seller payout")
			}
		}
	}
	if !found {
		t.Fatal("settlement absent from owner queue")
	}
	older, _, err := store.List(ctx, f.user, "", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range older {
		if item.AttemptID == a.ID {
			t.Fatal("the next page repeated its cursor")
		}
	}
	in := settlement.BankReceipt{Reference: "synthetic-bank:" + a.ID, Amount: 10000000, Direction: "paid", OccurredAt: time.Now().Truncate(time.Microsecond), Evidence: "Verified synthetic bank credit to original destination"}
	if _, err = store.Record(ctx, "", f.organization, a.ID, in); err == nil {
		t.Fatal("anonymous settlement accepted")
	}
	for i := 0; i < 2; i++ {
		v, err := store.Record(ctx, f.user, f.organization, a.ID, in)
		if err != nil || v.Paid != in.Amount {
			t.Fatal("receipt replay", err)
		}
	}
	retyped := in
	retyped.Reference = strings.ToUpper(strings.ReplaceAll(in.Reference, "-", " "))
	if v, err := store.Record(ctx, f.user, f.organization, a.ID, retyped); err != nil || v.Paid != in.Amount || len(v.Receipts) != 1 {
		t.Fatal("one bank transfer was posted twice under a retyped reference", v.Paid, err)
	}
	early := in
	early.Reference, early.Direction, early.Amount, early.OccurredAt = in.Reference+"-early", "returned", 1000, in.OccurredAt.Add(-time.Millisecond)
	if _, err = store.Record(ctx, f.user, f.organization, a.ID, early); err == nil {
		t.Fatal("money was returned before it was paid")
	}
	if _, _, err = store.List(ctx, identifier.New(), f.organization, ""); err == nil {
		t.Fatal("a person outside the business read its payouts")
	}
	excess := in
	excess.Reference += "-excess"
	excess.Amount = a.SucceededAmountKobo
	if _, err = store.Record(ctx, f.user, f.organization, a.ID, excess); err == nil {
		t.Fatal("overpayment accepted")
	}
	returned := in
	returned.Reference += "-return"
	returned.Direction = "returned"
	returned.Amount = 5000000
	v, err := store.Record(ctx, f.user, f.organization, a.ID, returned)
	if err != nil || v.Returned != returned.Amount {
		t.Fatal("returned bank transfer", err)
	}
	var outstanding int64
	if err = f.pool.QueryRow(ctx, `SELECT outstanding_kobo FROM app.obligations WHERE id=$1::uuid`, f.id).Scan(&outstanding); err != nil || outstanding != 0 {
		t.Fatal("settlement changed customer debt", err)
	}
	raw, _ := json.Marshal(map[string]string{"destination": "altered"})
	if _, err = app.Exec(ctx, `UPDATE app.collection_settlement_routes SET route=$2::jsonb WHERE attempt_id=$1::uuid`, a.ID, raw); err == nil {
		t.Fatal("frozen route was mutable")
	}
}

func TestSellerBankAtAnotherProviderIsNeverSplit(t *testing.T) {
	f := financialFixture(t)
	ctx := context.Background()
	caps := Capabilities{ProviderSplit: true, OneTime: true, Recurring: true, Variable: true}
	debiting := &routingProvider{name: "debiting-" + f.id, capabilities: caps}
	engine := f.engine(debiting)
	// Both providers can split, so only the mismatch can prevent it.
	if err := engine.base.RegisterActiveProvider(&routingProvider{name: "other-" + f.id, capabilities: caps}, 1); err != nil {
		t.Fatal(err)
	}
	engine.RequireSettlementRoute()
	if _, err := onboarding.NewPostgresStore(f.pool).Ensure(f.organization, f.user, true, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE app.supplier_onboarding_profiles SET settlement_state='verified',settlement_provider=$2,settlement_provider_reference='other-destination',settlement_account_name='Seller',settlement_account_last4='7890',settlement_bank_name='Synthetic Bank',billing_state='configured',billing_method='consolidated_invoice',billing_provider_reference='synthetic-invoice' WHERE organization_id=$1::uuid`, f.organization, "other-"+f.id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO app.settlement_registrations(id,organization_id,provider,connection_identity,bank_code,account_last4,state,result) VALUES($1,$2::uuid,$3,$1,'000013','7890','REGISTERED','{"provider_reference":"other-destination"}')`, fmt.Sprintf("%x", sha256.Sum256([]byte(f.id))), f.organization, "other-"+f.id); err != nil {
		t.Fatal(err)
	}
	a, err := engine.Start(ctx, f.id, "other-bank:"+f.id, time.Now())
	if err != nil || a.SettlementRoute == nil || a.SettlementRoute.Method != "reviewed_transfer" {
		t.Fatalf("another provider's destination was used for a split: %+v %v", a.SettlementRoute, err)
	}
}
