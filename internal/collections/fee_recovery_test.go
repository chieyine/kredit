package collections

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"kredit/internal/billing"
	"kredit/internal/onboarding"
)

type absentFeeProvider struct {
	*feeProviderFixture
	answer error
}

func (p *absentFeeProvider) ReadFeeDebit(ctx context.Context, r billing.FeeDebitRequest) (billing.FeeDebitResult, error) {
	if p.answer != nil {
		return billing.FeeDebitResult{}, p.answer
	}
	return p.feeProviderFixture.ReadFeeDebit(ctx, r)
}

func TestUnansweredFeeDebitsAndSetupsCanBeClosed(t *testing.T) {
	f := financialFixture(t)
	ctx := context.Background()
	app := feeApp(t, f)
	p := &absentFeeProvider{feeProviderFixture: &feeProviderFixture{state: "pending"}}
	svc := billing.NewFeeService(app, p.Name(), map[string]billing.FeeProvider{p.Name(): p}, func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) })
	worker := billing.NewFeeService(feeWorker(t, f), p.Name(), svc.Providers, svc.Fingerprint)
	os := onboarding.NewPostgresStore(app)
	profile, err := os.Ensure(f.organization, f.user, true, true)
	if err != nil {
		t.Fatal(err)
	}
	customer := billing.FeeCustomer{Email: "synthetic@example.test", Phone: "08012345678", Address: "Synthetic address", BVN: "12345678901"}
	evidence := "Synthetic written confirmation from the provider"
	abandoned, err := svc.Start(ctx, f.organization, f.user, customer, 100000, "seller-fees-v1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Start(ctx, f.organization, f.user, customer, 200000, "seller-fees-v1"); err == nil {
		t.Fatal("two fee setups are open")
	}
	if _, err = svc.Review(ctx, f.organization, f.user, abandoned.ID, "cancel", "", evidence); err != nil {
		t.Fatalf("an unfinished setup could not be cancelled: %v", err)
	}
	a, err := svc.Start(ctx, f.organization, f.user, customer, 100000, "seller-fees-v1")
	if err != nil || a.ID == abandoned.ID {
		t.Fatalf("the business cannot start again: %v", err)
	}
	if a, err = svc.Authorize(ctx, f.organization, f.user, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Review(ctx, f.organization, f.user, a.ID, "cancel", "", evidence); err == nil {
		t.Fatal("a permission the bank shows as active was cancelled")
	}
	if _, _, err = os.UpdateBilling(f.organization, f.user, onboarding.BillingInput{ExpectedVersion: profile.Version, Method: "authorized_debit", ProviderReference: a.ID, Cycle: "monthly"}); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Review(ctx, f.organization, f.user, a.ID, "approve", "", evidence); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(ctx, `INSERT INTO app.fees(supplier_organization_id,obligation_id,fee_type,basis_amount_kobo,rate_basis_points,amount_kobo,currency,state,accrued_at) VALUES($1::uuid,$2::uuid,'base_service',50000000,1,30000,'NGN','accrued',now()-interval '40 days')`, f.organization, f.id); err != nil {
		t.Fatal(err)
	}
	if err = billing.NewStore(feeWorker(t, f)).Issue(ctx, f.organization, time.Now().AddDate(0, 0, -8)); err != nil {
		t.Fatal(err)
	}
	if err = worker.Run(ctx, f.organization); err != nil {
		t.Fatal(err)
	}
	state := func() (id, state string) {
		if err := f.pool.QueryRow(ctx, `SELECT id::text,state FROM app.fee_debits WHERE organization_id=$1::uuid`, f.organization).Scan(&id, &state); err != nil {
			t.Fatal(err)
		}
		return
	}
	debit, before := state()
	if before != "pending" {
		t.Fatalf("state=%s", before)
	}
	p.answer = billing.ErrDebitNotFound
	if err = worker.Run(ctx, f.organization); err == nil {
		t.Fatal("a fresh debit was given up on")
	}
	if err = svc.ReviewDebit(ctx, f.organization, f.user, debit, "not_received", evidence); err == nil {
		t.Fatal("a fresh debit was closed")
	}
	// The saved request is immutable, so only the test clock moves.
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`ALTER TABLE app.fee_debits DISABLE TRIGGER fee_debit_immutable`, nil},
		{`UPDATE app.fee_debits SET created_at=now()-interval '2 days' WHERE organization_id=$1`, []any{f.organization}},
		{`ALTER TABLE app.fee_debits ENABLE TRIGGER fee_debit_immutable`, nil},
	} {
		if _, err = tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	p.answer = nil
	if err = svc.ReviewDebit(ctx, f.organization, f.user, debit, "not_received", evidence); err == nil {
		t.Fatal("a debit the provider can show was closed")
	}
	p.answer = errors.New("provider unavailable")
	if err = worker.Run(ctx, f.organization); err == nil {
		t.Fatal("an outage was treated as an answer")
	}
	if _, now := state(); now != "pending" {
		t.Fatalf("an outage closed the debit: %s", now)
	}
	p.answer = billing.ErrDebitNotFound
	if err = worker.Run(ctx, f.organization); err != nil {
		t.Fatal(err)
	}
	if _, now := state(); now != "failed" {
		t.Fatalf("a debit the provider never had stays open: %s", now)
	}
}
