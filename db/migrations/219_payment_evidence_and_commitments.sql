-- +goose Up
-- Approved credit notes reduce a balance, so the balance check must count them.
CREATE OR REPLACE VIEW app.financial_discrepancies_base WITH (security_invoker=true) AS
WITH forgiven AS (
 SELECT o.id,COALESCE(SUM(p.credit_kobo-p.debit_kobo),0) amount
 FROM app.obligations o
 JOIN ledger.transactions t ON (t.event_type='write_off' AND t.reference_type='obligation' AND t.reference_id=o.id::text)
 OR (t.event_type='dispute_adjustment' AND t.reference_type='dispute' AND EXISTS(SELECT 1 FROM app.disputes d WHERE d.id::text=t.reference_id AND d.obligation_id=o.id))
 OR (t.event_type='credit_note' AND t.reference_type='credit_note' AND EXISTS(SELECT 1 FROM app.order_credit_notes n WHERE n.id::text=t.reference_id AND n.obligation_id=o.id AND n.status IN ('approved','applied')))
 JOIN ledger.postings p ON p.transaction_id=t.id JOIN ledger.accounts a ON a.id=p.account_id AND a.code='TRADE_RECEIVABLE_CONTROL' GROUP BY o.id
), paid AS (SELECT obligation_id,SUM(amount_kobo) amount FROM app.payments WHERE state='recognized' GROUP BY obligation_id)
SELECT 'ledger'::text kind,t.id::text target_id,COALESCE(SUM(p.debit_kobo),0) expected,COALESCE(SUM(p.credit_kobo),0) actual
 FROM ledger.transactions t LEFT JOIN ledger.postings p ON p.transaction_id=t.id GROUP BY t.id HAVING count(p.id)=0 OR SUM(p.debit_kobo)<>SUM(p.credit_kobo)
UNION ALL
SELECT 'balance',o.id::text,o.principal_kobo-COALESCE(p.amount,0)-COALESCE(f.amount,0),o.outstanding_kobo
 FROM app.obligations o LEFT JOIN paid p ON p.obligation_id=o.id LEFT JOIN forgiven f ON f.id=o.id
 WHERE o.outstanding_kobo<>o.principal_kobo-COALESCE(p.amount,0)-COALESCE(f.amount,0)
UNION ALL
SELECT 'schedule',o.id::text,o.outstanding_kobo,COALESCE(SUM(i.principal_due_kobo-i.allocated_kobo) FILTER(WHERE i.state<>'CANCELLED'),0)
 FROM app.obligations o LEFT JOIN app.repayment_schedules s ON s.obligation_id=o.id LEFT JOIN app.schedule_items i ON i.schedule_id=s.id
 GROUP BY o.id HAVING count(i.id)=0 OR o.outstanding_kobo<>COALESCE(SUM(i.principal_due_kobo-i.allocated_kobo) FILTER(WHERE i.state<>'CANCELLED'),0)
UNION ALL
SELECT 'collection_payment',a.id::text,a.succeeded_amount_kobo,COALESCE(p.amount_kobo,0)
 FROM app.collection_attempts a LEFT JOIN app.payments p ON p.idempotency_key='collection-attempt:'||a.id::text
 WHERE a.succeeded_amount_kobo<>COALESCE(p.amount_kobo,0)
 OR (p.id IS NOT NULL AND (p.obligation_id<>a.obligation_id OR p.provider<>a.provider OR p.provider_reference IS DISTINCT FROM a.provider_collection_id))
UNION ALL
SELECT 'settlement',s.id::text,s.gross_amount_kobo,s.fee_amount_kobo::numeric+s.net_amount_kobo
 FROM app.settlement_events s LEFT JOIN app.payments p ON p.id=s.payment_id
 WHERE s.gross_amount_kobo<>s.fee_amount_kobo::numeric+s.net_amount_kobo OR p.id IS NULL
 OR p.amount_kobo<>s.gross_amount_kobo OR p.supplier_organization_id<>s.supplier_organization_id OR p.provider<>s.provider
 OR (s.expected_at<now() AND s.actual_at IS NULL)
UNION ALL
SELECT 'settlement_missing',a.id::text,a.succeeded_amount_kobo,0
 FROM app.collection_attempts a WHERE a.succeeded_amount_kobo>0 AND lower(COALESCE(a.settlement_state,'')) IN ('settled','completed','success')
 AND NOT EXISTS(SELECT 1 FROM app.settlement_events s WHERE s.provider=a.provider AND s.provider_settlement_reference=a.settlement_reference AND s.actual_at IS NOT NULL);

-- Reviewers who can see a debt must see the notes that explain its balance.
CREATE POLICY credit_notes_financial_review ON app.order_credit_notes FOR SELECT USING (
 app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','finance_operator','approver','compliance_reviewer']));

-- A successful debit can still be returned weeks later. Remember when each one
-- was last confirmed with its provider, and whether the provider disputes it.
CREATE TABLE app.collection_rechecks(
 attempt_id uuid PRIMARY KEY REFERENCES app.collection_attempts(id),
 checked_at timestamptz NOT NULL DEFAULT now(),
 disputed_at timestamptz,
 dispute_reason text NOT NULL DEFAULT '' CHECK(length(dispute_reason)<=200)
);
ALTER TABLE app.collection_rechecks ENABLE ROW LEVEL SECURITY;
CREATE POLICY collection_rechecks_read ON app.collection_rechecks FOR SELECT USING(EXISTS(SELECT 1 FROM app.collection_attempts a WHERE a.id=attempt_id));

-- +goose StatementBegin
CREATE FUNCTION app.claim_collection_rechecks(p_limit integer) RETURNS TABLE(attempt_id text,organization_id text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 WITH due AS (
  SELECT a.id,o.supplier_organization_id org FROM app.collection_attempts a JOIN app.obligations o ON o.id=a.obligation_id
  LEFT JOIN app.collection_rechecks r ON r.attempt_id=a.id
  WHERE a.succeeded_amount_kobo>0 AND a.state IN ('SUCCEEDED','PARTIAL') AND lower(COALESCE(a.settlement_state,''))<>'reversed'
  AND a.requested_at BETWEEN now()-interval '120 days' AND now()-interval '1 day'
  AND COALESCE(r.checked_at,'-infinity')<now()-interval '1 day'
  ORDER BY COALESCE(r.checked_at,'-infinity'),a.id LIMIT greatest(1,least(p_limit,500))
 ), saved AS (
  INSERT INTO app.collection_rechecks(attempt_id) SELECT id FROM due ON CONFLICT ON CONSTRAINT collection_rechecks_pkey DO UPDATE SET checked_at=now()
 ) SELECT id::text,org::text FROM due
$$;
CREATE FUNCTION app.flag_collection_dispute(p_attempt uuid,p_reason text) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 INSERT INTO app.collection_rechecks(attempt_id,disputed_at,dispute_reason) VALUES(p_attempt,CASE WHEN p_reason<>'' THEN now() END,left(p_reason,200))
 ON CONFLICT(attempt_id) DO UPDATE SET disputed_at=CASE WHEN p_reason='' THEN NULL ELSE COALESCE(collection_rechecks.disputed_at,now()) END,dispute_reason=left(p_reason,200)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.claim_collection_rechecks(integer),app.flag_collection_dispute(uuid,text) FROM PUBLIC;

CREATE OR REPLACE VIEW app.financial_discrepancies WITH (security_invoker=true) AS
 SELECT * FROM app.financial_discrepancies_base
 UNION ALL
 SELECT 'provider_reversal',a.id::text,0::numeric,p.amount_kobo::numeric
 FROM app.collection_attempts a JOIN app.payments p ON p.idempotency_key='collection-attempt:'||a.id::text
 WHERE lower(COALESCE(a.settlement_state,''))='reversed' AND p.state='recognized'
 UNION ALL
 SELECT 'settlement_without_payment',a.id::text,a.requested_amount_kobo::numeric,0::numeric
 FROM app.collection_attempts a WHERE lower(COALESCE(a.settlement_state,'')) IN ('settled','completed','success') AND a.succeeded_amount_kobo=0
 UNION ALL
 SELECT 'provider_dispute',a.id::text,0::numeric,p.amount_kobo::numeric
 FROM app.collection_rechecks r JOIN app.collection_attempts a ON a.id=r.attempt_id JOIN app.payments p ON p.idempotency_key='collection-attempt:'||a.id::text
 WHERE r.disputed_at IS NOT NULL AND lower(COALESCE(a.settlement_state,''))<>'reversed' AND p.state='recognized';

-- An abandoned fee permission can be closed so the business can start again.
ALTER TABLE app.fee_authorizations DROP CONSTRAINT fee_authorizations_state_check;
ALTER TABLE app.fee_authorizations ADD CONSTRAINT fee_authorizations_state_check CHECK(state IN ('customer_pending','customer_ready','mandate_pending','ready','paused','cancelled'));
DROP INDEX app.fee_auth_one_open;
CREATE UNIQUE INDEX fee_auth_one_open ON app.fee_authorizations(organization_id) WHERE state NOT IN ('paused','cancelled');

-- What a bank permission can still promise: its limit, less money already taken
-- and debts or credit lines that already rely on it.
-- +goose StatementBegin
CREATE FUNCTION app.mandate_unused_capacity(p_mandate uuid) RETURNS numeric
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT m.amount_ceiling_kobo
 -COALESCE((SELECT SUM(a.succeeded_amount_kobo) FROM app.collection_attempts a JOIN app.collection_reservations r ON r.id=a.reservation_id WHERE r.mandate_id=m.id),0)
 -COALESCE((SELECT SUM(COALESCE(o.outstanding_kobo,c.principal_kobo)) FROM app.credit_requests c LEFT JOIN app.obligations o ON o.credit_request_id=c.id WHERE c.mandate_id=m.id AND c.state NOT IN ('CANCELLED','EXPIRED','DECLINED','CLOSED')),0)
 -COALESCE((SELECT SUM(GREATEST(l.approved_limit_kobo-l.current_exposure_kobo,0)) FROM app.trade_lines l WHERE l.mandate_id=m.id AND l.state='ACTIVE'),0)
 FROM app.payment_mandates m WHERE m.id=p_mandate
$$;
-- Two sales can choose the same permission at once. The second is refused here,
-- under the permission's lock, before anyone relies on it. Goods already
-- delivered on a credit line are recorded regardless.
CREATE FUNCTION app.guard_mandate_commitment() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app AS $$
BEGIN
 IF NEW.mandate_id IS NULL OR NEW.state='ACTIVE' OR (TG_OP='UPDATE' AND NEW.mandate_id IS NOT DISTINCT FROM OLD.mandate_id) THEN RETURN NULL; END IF;
 PERFORM 1 FROM app.payment_mandates WHERE id=NEW.mandate_id FOR UPDATE;
 IF app.mandate_unused_capacity(NEW.mandate_id)<0 THEN RAISE EXCEPTION 'this bank permission is already committed to other purchases; start a new one' USING ERRCODE='23514'; END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.mandate_unused_capacity(uuid) FROM PUBLIC;
CREATE TRIGGER credit_mandate_commitment AFTER INSERT OR UPDATE OF mandate_id ON app.credit_requests FOR EACH ROW EXECUTE FUNCTION app.guard_mandate_commitment();

-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_app') THEN
  GRANT SELECT ON app.collection_rechecks TO kredit_app;
  GRANT EXECUTE ON FUNCTION app.mandate_unused_capacity(uuid) TO kredit_app;
 END IF;
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_worker') THEN
  GRANT SELECT ON app.collection_rechecks TO kredit_worker;
  GRANT EXECUTE ON FUNCTION app.claim_collection_rechecks(integer),app.flag_collection_dispute(uuid,text) TO kredit_worker;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Payment evidence guards require forward recovery'; END $$;
-- +goose StatementEnd
