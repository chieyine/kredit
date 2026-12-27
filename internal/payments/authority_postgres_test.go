package payments

import (
	"context"
	"errors"
	"testing"
	"time"

	"kredit/internal/billing"

	"github.com/jackc/pgx/v5"
)

func TestRemovedMemberCannotRecordOrReversePayments(t *testing.T) {
	f := newPaymentFixture(t, 10_000)
	in := RecordInput{ObligationID: f.obligationID, SourceType: SourceSupplierTransfer, AmountKobo: 1_000, RecordedBy: f.userID, IdempotencyKey: f.paymentKeyPrefix + "-before"}
	paid, _, err := f.store().RecordContext(f.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE app.memberships SET status='removed' WHERE organization_id=$1::uuid`, f.organizationID); err != nil {
		t.Fatal(err)
	}
	in.IdempotencyKey = f.paymentKeyPrefix + "-after"
	if _, _, err := f.store().RecordContext(f.ctx, in); err == nil {
		t.Fatal("a removed member recorded a payment")
	}
	if _, err := f.store().ReverseContext(f.ctx, paid.ID, f.userID, "mistake"); err == nil {
		t.Fatal("a removed member reversed a payment")
	}
	var outstanding, events int64
	if err := f.pool.QueryRow(f.ctx, `SELECT outstanding_kobo,(SELECT count(*) FROM app.outbox_events WHERE aggregate_id=$2 AND event_type='ledger.payment_recognized') FROM app.obligations WHERE id=$1::uuid`, f.obligationID, paid.ID).Scan(&outstanding, &events); err != nil {
		t.Fatal(err)
	}
	if outstanding != 9_000 || events != 1 {
		t.Fatalf("outstanding=%d journal events=%d", outstanding, events)
	}
}

func TestOneTransferReferenceCoversOneSaleUntilConfirmed(t *testing.T) {
	f := newPaymentFixture(t, 10_000)
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	other := f.copySale(t, tx)
	in := RecordInput{ObligationID: f.obligationID, SourceType: SourceSupplierTransfer, AmountKobo: 1_000, RecordedBy: f.userID, IdempotencyKey: f.paymentKeyPrefix + "-one", ProviderReference: "TRF-123 456"}
	if _, _, err := f.store().RecordTx(f.ctx, tx, in); err != nil {
		t.Fatal(err)
	}
	in.ObligationID, in.IdempotencyKey, in.ProviderReference = other, f.paymentKeyPrefix+"-two", "trf123456"
	if _, _, err := f.store().RecordTx(f.ctx, tx, in); !errors.Is(err, ErrReferenceUsed) {
		t.Fatalf("one transfer reduced two debts: %v", err)
	}
	in.ConfirmDuplicateReference = true
	if _, _, err := f.store().RecordTx(f.ctx, tx, in); err != nil {
		t.Fatalf("a confirmed split was refused: %v", err)
	}
}

// copySale adds a second open sale for the same supplier and buyer.
func (f *paymentFixture) copySale(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var request, agreement, journal, obligation string
	for _, step := range []struct {
		sql  string
		args []any
		into *string
	}{
		{`INSERT INTO app.credit_requests(supplier_organization_id,buyer_user_id,buyer_business_id,principal_kobo,goods_description,due_date,collection_at,state,created_by) SELECT supplier_organization_id,buyer_user_id,buyer_business_id,principal_kobo,goods_description,due_date,collection_at,state,created_by FROM app.credit_requests WHERE id=$1::uuid RETURNING id::text`, []any{f.requestID}, &request},
		{`INSERT INTO app.agreement_versions(credit_request_id,version,canonical_json,document_hash,terms_version,privacy_version,created_by) VALUES($1::uuid,1,'{}','copy-'||$1,'v1','v1',$2::uuid) RETURNING id::text`, []any{&request, f.userID}, &agreement},
		{`INSERT INTO ledger.transactions(event_type,reference_type,reference_id,idempotency_key,effective_at) VALUES('test','credit_request',$1,'copy-'||$1,now()) RETURNING id::text`, []any{&request}, &journal},
		{`INSERT INTO app.obligations(credit_request_id,agreement_version_id,supplier_organization_id,buyer_business_id,principal_kobo,currency,lifecycle_status,payment_status,outstanding_kobo,base_fee_kobo,ledger_transaction_id,activated_at) SELECT $2::uuid,$3::uuid,supplier_organization_id,buyer_business_id,principal_kobo,currency,lifecycle_status,'UNPAID',principal_kobo,base_fee_kobo,$4::uuid,now() FROM app.obligations WHERE id=$1::uuid RETURNING id::text`, []any{f.obligationID, &request, &agreement, &journal}, &obligation},
	} {
		if err := tx.QueryRow(f.ctx, step.sql, step.args...).Scan(step.into); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(f.ctx, `INSERT INTO app.credit_aggregate_snapshots(credit_request_id,supplier_organization_id,buyer_user_id,aggregate,version) SELECT $2,supplier_organization_id,buyer_user_id,jsonb_set(jsonb_set(aggregate,'{request,id}',to_jsonb($2::text)),'{obligation,id}',to_jsonb($3::text)),1 FROM app.credit_aggregate_snapshots WHERE credit_request_id=$1`, f.requestID, request, obligation); err != nil {
		t.Fatal(err)
	}
	return obligation
}

func TestRefundingAPaidCollectionFeeLeavesACreditAndEvidence(t *testing.T) {
	f := newPaymentFixture(t, 10_000)
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	payment, _, err := f.store().RecordTx(f.ctx, tx, RecordInput{ObligationID: f.obligationID, SourceType: SourceSupplierTransfer, AmountKobo: 1_000, RecordedBy: f.userID, IdempotencyKey: f.paymentKeyPrefix + "-fee"})
	if err != nil {
		t.Fatal(err)
	}
	var fee, invoice string
	if err := tx.QueryRow(f.ctx, `INSERT INTO app.fees(supplier_organization_id,obligation_id,payment_id,fee_type,basis_amount_kobo,rate_basis_points,amount_kobo,currency,state,accrued_at) VALUES($1::uuid,$2::uuid,$3::uuid,'collection',1000,100,10,'NGN','paid',now()) RETURNING id::text`, f.organizationID, f.obligationID, payment.ID).Scan(&fee); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(f.ctx, `INSERT INTO app.fee_invoices(organization_id,billing_reference,cycle,period_end,issued_at,due_at,business_name,business_address,payment_instructions) VALUES($1::uuid,'ref','monthly',now(),now(),now()+interval '7 days','Fixture','Fixture address','Pay the synthetic account') RETURNING id::text`, f.organizationID).Scan(&invoice); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `INSERT INTO app.fee_invoice_lines(invoice_id,fee_id,organization_id,amount_kobo,waived_at_issue_kobo,collected_at_issue_kobo) VALUES($1::uuid,$2::uuid,$3::uuid,10,0,0)`, invoice, fee, f.organizationID); err != nil {
		t.Fatal(err)
	}
	refunded, err := billing.RefundCollectionFeeTx(f.ctx, tx, payment.ID, f.userID, time.Now())
	if err != nil || refunded != 10 {
		t.Fatalf("refund=%d err=%v", refunded, err)
	}
	var state, previous, billed string
	if err := tx.QueryRow(f.ctx, `SELECT f.state,a.metadata->>'previous_state',a.metadata->>'invoice_id' FROM app.fees f JOIN app.audit_events a ON a.resource_id=f.id::text AND a.action='billing.collection_fee.refunded' WHERE f.id=$1::uuid`, fee).Scan(&state, &previous, &billed); err != nil {
		t.Fatal(err)
	}
	if state != "refunded" || previous != "paid" || billed != invoice {
		t.Fatalf("state=%s previous=%s invoice=%s", state, previous, billed)
	}
	if _, err := billing.RefundCollectionFeeTx(f.ctx, tx, payment.ID, f.userID, time.Now()); err == nil {
		t.Fatal("the same fee was refunded twice")
	}
}
