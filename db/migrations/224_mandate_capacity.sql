-- +goose Up
-- One definition of the money a reservation still holds: what was reserved, less
-- what has been taken, until the bank gives a final answer. Money taken is
-- already counted from the attempts, so it must not be held a second time.
-- +goose StatementBegin
CREATE FUNCTION app.reservation_held_kobo(p_reservation uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT CASE
  WHEN r.state NOT IN ('PROCESSING','COMPLETED') THEN 0
  WHEN r.state='COMPLETED' AND EXISTS(SELECT 1 FROM app.collection_attempts a WHERE a.reservation_id=r.id)
   AND NOT EXISTS(SELECT 1 FROM app.collection_attempts a WHERE a.reservation_id=r.id AND a.state IN ('PENDING','SUBMITTED','UNKNOWN')) THEN 0
  ELSE GREATEST(0,r.reserved_amount_kobo-COALESCE((SELECT SUM(a.succeeded_amount_kobo) FROM app.collection_attempts a WHERE a.reservation_id=r.id),0)) END::bigint
 FROM app.collection_reservations r WHERE r.id=p_reservation
$$;
REVOKE ALL ON FUNCTION app.reservation_held_kobo(uuid) FROM PUBLIC;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.guard_collection_reservation()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app'
AS $function$
DECLARE provider_name text; insufficient_count bigint; other_count bigint; due_now NUMERIC; blocked NUMERIC; claimed NUMERIC; lifecycle TEXT; buyer_user UUID; remaining BIGINT; ceiling BIGINT; used BIGINT; held BIGINT; mid UUID; mstate TEXT; mstart TIMESTAMPTZ; mend TIMESTAMPTZ; buyer UUID; supplier UUID; mbuyer UUID; msupplier UUID;
BEGIN
 IF EXISTS(SELECT 1 FROM app.collection_reservations WHERE id=NEW.id) THEN RETURN NEW; END IF;
 SELECT o.outstanding_kobo,c.mandate_id,c.buyer_business_id,c.supplier_organization_id,c.buyer_user_id,o.lifecycle_status INTO remaining,mid,buyer,supplier,buyer_user,lifecycle FROM app.obligations o JOIN app.credit_requests c ON c.id=o.credit_request_id WHERE o.id=NEW.obligation_id FOR UPDATE OF o;
 IF remaining IS NULL OR lifecycle <> 'ACTIVE' THEN RAISE EXCEPTION 'obligation is not active'; END IF;
 SELECT COALESCE(SUM(GREATEST(i.principal_due_kobo-i.allocated_kobo,0)),0) INTO due_now
 FROM app.schedule_items i JOIN app.repayment_schedules s ON s.id=i.schedule_id
 WHERE s.obligation_id=NEW.obligation_id AND i.state NOT IN ('PAID','CANCELLED') AND i.collection_at<=now();
 SELECT COALESCE(SUM(CASE WHEN collection_effect='FULL_BLOCK' THEN remaining WHEN collection_effect='CONTESTED_ONLY' THEN remaining_disputed_kobo ELSE 0 END),0) INTO blocked
 FROM app.disputes WHERE obligation_id=NEW.obligation_id AND state IN ('OPEN','UNDER_REVIEW','PARTIALLY_RESOLVED');
 SELECT COALESCE(SUM(amount_kobo),0) INTO claimed FROM app.payment_claims WHERE obligation_id=NEW.obligation_id AND state='pending' AND hold_expires_at>now();
 IF NEW.reserved_amount_kobo > GREATEST(0,LEAST(remaining,due_now)-blocked-claimed) THEN RAISE EXCEPTION 'collection exceeds current due and undisputed balance'; END IF;
 IF EXISTS(SELECT 1 FROM app.risk_holds WHERE ((target_type='buyer' AND target_id=buyer_user) OR (target_type='supplier' AND target_id=supplier)) AND scope IN ('collection','all_sensitive') AND lifted_at IS NULL AND expires_at>now()) THEN RAISE EXCEPTION 'collection is on hold'; END IF;
 IF NEW.reserved_amount_kobo > remaining THEN RAISE EXCEPTION 'collection exceeds authoritative outstanding balance'; END IF;
 IF EXISTS(SELECT 1 FROM app.collection_reservations WHERE obligation_id=NEW.obligation_id AND (state='PROCESSING' OR app.reservation_held_kobo(id)>0)) THEN RAISE EXCEPTION 'collection already reserved'; END IF;
 IF mid IS NOT NULL THEN
   SELECT amount_ceiling_kobo,state,starts_at,ends_at,buyer_subject_id,supplier_organization_id INTO ceiling,mstate,mstart,mend,mbuyer,msupplier FROM app.payment_mandates WHERE id=mid FOR UPDATE;
   IF ceiling IS NULL OR mbuyer<>buyer OR (msupplier IS NOT NULL AND msupplier<>supplier) THEN RAISE EXCEPTION 'mandate ownership mismatch'; END IF;
   -- These providers issue time-limited permissions, so a missing date is lost
   -- evidence. Paystack permissions have no end date and rely on their state.
   IF (mstart IS NULL OR mend IS NULL) AND EXISTS(SELECT 1 FROM app.payment_mandates WHERE id=mid AND (provider='mono-sweep' OR metadata->>'provider_adapter' IN ('mono','flutterwave','monnify'))) THEN RAISE EXCEPTION 'mandate validity period is not recorded'; END IF;
   IF mstate <> 'active' OR mstart>now() OR mend<=now() THEN RAISE EXCEPTION 'mandate is not active in validity period'; END IF;
   SELECT COALESCE(SUM(a.succeeded_amount_kobo),0) INTO used FROM app.collection_attempts a JOIN app.collection_reservations r ON r.id=a.reservation_id WHERE r.mandate_id=mid;
   SELECT COALESCE(SUM(app.reservation_held_kobo(id)),0) INTO held FROM app.collection_reservations WHERE mandate_id=mid AND state IN ('PROCESSING','COMPLETED');
   IF NEW.reserved_amount_kobo > ceiling-used-held THEN RAISE EXCEPTION 'mandate capacity exhausted'; END IF;
   SELECT provider INTO provider_name FROM app.payment_mandates WHERE id=mid;
   IF provider_name='mono-sweep' OR EXISTS(SELECT 1 FROM app.payment_mandates WHERE id=mid AND metadata->>'provider_adapter'='mono') THEN
     IF NEW.reserved_amount_kobo NOT BETWEEN 20000 AND 2500000000 THEN RAISE EXCEPTION 'Mono debit amount is outside the supported range'; END IF;
     SELECT count(*) FILTER(WHERE a.failure_code='51'),count(*) FILTER(WHERE COALESCE(a.failure_code,'') NOT IN ('51','not_submitted'))
       INTO insufficient_count,other_count FROM app.collection_attempts a JOIN app.collection_reservations r ON r.id=a.reservation_id
       WHERE r.mandate_id=mid AND a.state='FAILED' AND (a.requested_at AT TIME ZONE 'Africa/Lagos')::date=(now() AT TIME ZONE 'Africa/Lagos')::date;
     IF insufficient_count>=5 OR other_count>=10 THEN RAISE EXCEPTION 'Mono daily failed-attempt limit reached'; END IF;
     IF EXISTS(SELECT 1 FROM app.collection_reservations r WHERE r.mandate_id=mid AND (r.state='PROCESSING' OR app.reservation_held_kobo(r.id)>0)) THEN RAISE EXCEPTION 'Reconcile the existing mandate debit before collecting again'; END IF;
   END IF;
   -- An unassigned permission belongs to the first supplier that collects on it.
   IF msupplier IS NULL THEN
     IF EXISTS(SELECT 1 FROM app.collection_reservations r JOIN app.obligations o ON o.id=r.obligation_id WHERE r.mandate_id=mid AND o.supplier_organization_id<>supplier) THEN RAISE EXCEPTION 'mandate ownership mismatch'; END IF;
     UPDATE app.payment_mandates SET supplier_organization_id=supplier,metadata=CASE WHEN metadata ? 'id' THEN metadata||jsonb_build_object('supplier_organization_id',supplier::text) ELSE metadata END WHERE id=mid;
   END IF;
   NEW.mandate_id := mid;
 END IF;
 RETURN NEW;
END $function$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.collection_mandate_capacity(p_obligation uuid)
 RETURNS bigint
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app'
AS $function$
 SELECT GREATEST(0,m.amount_ceiling_kobo-COALESCE((SELECT SUM(a.succeeded_amount_kobo) FROM app.collection_attempts a JOIN app.collection_reservations r ON r.id=a.reservation_id WHERE r.mandate_id=m.id),0)-COALESCE((SELECT SUM(app.reservation_held_kobo(r.id)) FROM app.collection_reservations r WHERE r.mandate_id=m.id AND r.obligation_id<>o.id AND r.state IN ('PROCESSING','COMPLETED')),0))::bigint
 FROM app.credit_requests c JOIN app.obligations o ON o.credit_request_id=c.id JOIN app.payment_mandates m ON m.id=c.mandate_id
 WHERE o.id=p_obligation AND o.supplier_organization_id=NULLIF(current_setting('app.current_organization_id',true),'')::uuid
 AND m.buyer_subject_type='business' AND m.buyer_subject_id=c.buyer_business_id
 AND (m.supplier_organization_id IS NULL OR m.supplier_organization_id=o.supplier_organization_id)
$function$;
-- +goose StatementEnd

-- A larger sale, a reopened sale and every credit-line change can promise more
-- of a bank permission, so each is checked under that permission's lock. Goods
-- already delivered, and sales reopened by a returned payment, are recorded
-- regardless.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.guard_mandate_commitment() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app AS $$
DECLARE closed text[]:=ARRAY['CANCELLED','EXPIRED','DECLINED','CLOSED'];
BEGIN
 IF NEW.mandate_id IS NULL OR NEW.state=ANY(closed) THEN RETURN NULL; END IF;
 IF TG_OP='INSERT' THEN
  IF NEW.state='ACTIVE' THEN RETURN NULL; END IF;
 ELSIF NEW.mandate_id IS NOT DISTINCT FROM OLD.mandate_id AND NEW.principal_kobo>OLD.principal_kobo THEN NULL;
 ELSIF NEW.state='ACTIVE' OR (NEW.mandate_id IS NOT DISTINCT FROM OLD.mandate_id AND NOT OLD.state=ANY(closed)) THEN RETURN NULL;
 END IF;
 PERFORM 1 FROM app.payment_mandates WHERE id=NEW.mandate_id FOR UPDATE;
 IF app.mandate_unused_capacity(NEW.mandate_id)<0 THEN RAISE EXCEPTION 'this bank permission is already committed to other purchases; start a new one' USING ERRCODE='23514'; END IF;
 RETURN NULL;
END $$;
CREATE FUNCTION app.guard_trade_line_commitment() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app AS $$
BEGIN
 IF NEW.mandate_id IS NULL OR NEW.state<>'ACTIVE' THEN RETURN NULL; END IF;
 IF TG_OP='UPDATE' AND OLD.state='ACTIVE' AND NEW.mandate_id IS NOT DISTINCT FROM OLD.mandate_id AND NEW.approved_limit_kobo<=OLD.approved_limit_kobo THEN RETURN NULL; END IF;
 PERFORM 1 FROM app.payment_mandates WHERE id=NEW.mandate_id FOR UPDATE;
 IF app.mandate_unused_capacity(NEW.mandate_id)<0 THEN RAISE EXCEPTION 'this bank permission is already committed to other purchases; start a new one' USING ERRCODE='23514'; END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
DROP TRIGGER credit_mandate_commitment ON app.credit_requests;
CREATE TRIGGER credit_mandate_commitment AFTER INSERT OR UPDATE OF mandate_id,principal_kobo,state ON app.credit_requests FOR EACH ROW EXECUTE FUNCTION app.guard_mandate_commitment();
CREATE TRIGGER trade_line_mandate_commitment AFTER INSERT OR UPDATE OF mandate_id,approved_limit_kobo,state ON app.trade_lines FOR EACH ROW EXECUTE FUNCTION app.guard_trade_line_commitment();

-- The cap covers what a buyer has been promised by every supplier. Tenant rules
-- hide other suppliers' lines, so this answers only yes or no.
-- +goose StatementBegin
CREATE FUNCTION app.trade_line_cap_allows(p_business uuid,p_limit bigint,p_cap bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app AS $$
DECLARE committed numeric;
BEGIN
 IF p_limit IS NULL OR p_limit<=0 OR p_cap IS NULL OR p_cap<=0 THEN RETURN false; END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('trade-line-cap:'||p_business::text,0));
 SELECT COALESCE(SUM(GREATEST(approved_limit_kobo,current_exposure_kobo+reserved_pending_kobo)),0) INTO committed
 FROM app.trade_lines WHERE buyer_business_id=p_business AND state NOT IN ('CLOSED','EXPIRED');
 RETURN committed+p_limit<=p_cap;
END $$;
REVOKE ALL ON FUNCTION app.trade_line_cap_allows(uuid,bigint,bigint) FROM PUBLIC;
-- The validity period and room left on a permission the caller may already use.
CREATE FUNCTION app.trade_line_mandate_cover(p_mandate uuid,p_buyer uuid,p_business uuid,p_supplier uuid)
RETURNS TABLE(starts_at timestamptz,ends_at timestamptz,unused_kobo bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT m.starts_at,m.ends_at,GREATEST(0,app.mandate_unused_capacity(m.id))::bigint FROM app.payment_mandates m
 WHERE m.id=p_mandate AND EXISTS(SELECT 1 FROM app.trade_line_mandate(p_mandate,p_buyer,p_business,p_supplier))
$$;
REVOKE ALL ON FUNCTION app.trade_line_mandate_cover(uuid,uuid,uuid,uuid) FROM PUBLIC;
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_app') THEN
  GRANT EXECUTE ON FUNCTION app.trade_line_cap_allows(uuid,bigint,bigint),app.trade_line_mandate_cover(uuid,uuid,uuid,uuid) TO kredit_app;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Mandate capacity guards require forward recovery'; END $$;
-- +goose StatementEnd
