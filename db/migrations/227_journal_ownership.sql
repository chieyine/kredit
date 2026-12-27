-- +goose Up
-- Every journal entry now records which business it belongs to, worked out from
-- the record it refers to rather than trusted from the caller. A business can
-- read and write only its own journal; current platform staff and the
-- background worker keep the wider access reconciliation needs.
ALTER TABLE ledger.transactions ADD COLUMN organization_id uuid REFERENCES app.organizations(id);

-- +goose StatementBegin
CREATE FUNCTION ledger.reference_organization(p_type text,p_reference text) RETURNS uuid
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
DECLARE ref uuid;owner uuid;
BEGIN
 IF NOT pg_input_is_valid(p_reference,'uuid') THEN RETURN NULL; END IF;
 ref:=p_reference::uuid;
 CASE p_type
  WHEN 'obligation','credit_request' THEN
   -- An ordinary sale posts under its credit request, a drawdown under its obligation.
   SELECT supplier_organization_id INTO owner FROM app.obligations WHERE id=ref;
   IF NOT FOUND THEN SELECT supplier_organization_id INTO owner FROM app.credit_requests WHERE id=ref; END IF;
  WHEN 'payment' THEN SELECT o.supplier_organization_id INTO owner FROM app.payments p JOIN app.obligations o ON o.id=p.obligation_id WHERE p.id=ref;
  WHEN 'dispute' THEN SELECT o.supplier_organization_id INTO owner FROM app.disputes d JOIN app.obligations o ON o.id=d.obligation_id WHERE d.id=ref;
  WHEN 'credit_note' THEN SELECT supplier_organization_id INTO owner FROM app.order_credit_notes WHERE id=ref;
  WHEN 'fee_receipt' THEN SELECT organization_id INTO owner FROM app.fee_invoice_receipts WHERE id=ref;
  WHEN 'fee_debit' THEN SELECT organization_id INTO owner FROM app.fee_debits WHERE id=ref;
  WHEN 'fee_bank_receipt' THEN SELECT organization_id INTO owner FROM app.fee_bank_receipts WHERE id=ref;
  WHEN 'seller_settlement_receipt' THEN SELECT supplier_organization_id INTO owner FROM app.seller_settlement_receipts WHERE id=ref;
  WHEN 'consumer_event' THEN SELECT s.organization_id INTO owner FROM app.consumer_events e JOIN app.consumer_sales s ON s.id=e.sale_id WHERE e.id=ref;
  ELSE owner:=NULL;
 END CASE;
 RETURN owner;
END $$;
REVOKE ALL ON FUNCTION ledger.reference_organization(text,text) FROM PUBLIC;

CREATE FUNCTION ledger.own_transaction() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app,ledger AS $$
BEGIN
 -- A drawdown posts its journal before its obligation exists, inside the
 -- selling business's own context, so that context is the fallback.
 -- Referral rewards are the platform's own cost and belong to no business.
 NEW.organization_id:=ledger.reference_organization(NEW.reference_type,NEW.reference_id);
 IF NEW.organization_id IS NULL AND NEW.reference_type NOT LIKE 'dsa%' THEN NEW.organization_id:=app.current_organization_id(); END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION ledger.own_transaction() FROM PUBLIC;
-- +goose StatementEnd

UPDATE ledger.transactions SET organization_id=ledger.reference_organization(reference_type,reference_id);
CREATE TRIGGER own_transaction BEFORE INSERT ON ledger.transactions FOR EACH ROW EXECUTE FUNCTION ledger.own_transaction();
CREATE INDEX transactions_organization_reference_idx ON ledger.transactions(organization_id,reference_type,reference_id);

-- The balance check must see every posting whatever the caller may read.
ALTER FUNCTION ledger.assert_balanced_transaction() SECURITY DEFINER SET search_path=pg_catalog,ledger;
REVOKE ALL ON FUNCTION ledger.assert_balanced_transaction() FROM PUBLIC;

ALTER TABLE ledger.transactions ENABLE ROW LEVEL SECURITY;
ALTER TABLE ledger.postings ENABLE ROW LEVEL SECURITY;
CREATE POLICY journal_business ON ledger.transactions FOR SELECT USING(organization_id=app.current_organization_id());
CREATE POLICY journal_business_write ON ledger.transactions FOR INSERT WITH CHECK(organization_id=app.current_organization_id());
CREATE POLICY journal_staff ON ledger.transactions FOR SELECT USING(app.is_platform_staff(app.current_user_id()));
CREATE POLICY journal_staff_write ON ledger.transactions FOR INSERT WITH CHECK(app.has_admin_role(app.current_user_id(),ARRAY['finance_operator','platform_admin','platform_owner','dispute_reviewer','approver']));
CREATE POLICY journal_worker ON ledger.transactions USING(current_user='kredit_worker') WITH CHECK(current_user='kredit_worker');
CREATE POLICY posting_follows_journal ON ledger.postings FOR SELECT USING(EXISTS(SELECT 1 FROM ledger.transactions t WHERE t.id=transaction_id));
CREATE POLICY posting_follows_journal_write ON ledger.postings FOR INSERT WITH CHECK(EXISTS(SELECT 1 FROM ledger.transactions t WHERE t.id=transaction_id));

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Journal ownership requires forward recovery'; END $$;
-- +goose StatementEnd
