-- +goose Up
-- Money records that can never be true are refused by the database, not only by
-- the code that writes them. Existing rows are not re-checked, so a historical
-- exception cannot stop this release; every new or changed row is.
ALTER TABLE app.settlement_events ADD CONSTRAINT settlement_events_split_check CHECK(gross_amount_kobo=fee_amount_kobo+net_amount_kobo) NOT VALID;
ALTER TABLE app.collection_attempts ADD CONSTRAINT collection_attempts_within_request CHECK(succeeded_amount_kobo<=requested_amount_kobo) NOT VALID,
 ADD CONSTRAINT collection_attempts_number_check CHECK(attempt_number>=1) NOT VALID;
ALTER TABLE app.disputes ADD CONSTRAINT disputes_remaining_within_total CHECK(remaining_disputed_kobo<=total_disputed_kobo) NOT VALID;
ALTER TABLE app.payment_mandates ADD CONSTRAINT payment_mandates_frequency_check CHECK(frequency_ceiling>0) NOT VALID,
 -- Providers report whole days, so a one-day permission may start and end alike.
 ADD CONSTRAINT payment_mandates_period_check CHECK(ends_at>=starts_at) NOT VALID;
ALTER TABLE app.credit_requests ADD CONSTRAINT credit_requests_currency_check CHECK(currency='NGN') NOT VALID,
 ADD CONSTRAINT credit_requests_version_check CHECK(version>0) NOT VALID,
 ADD CONSTRAINT credit_requests_buyer_business_fkey FOREIGN KEY(buyer_business_id) REFERENCES app.businesses(id) NOT VALID,
 -- A sale and its evidence are written together, sale first, so these are
 -- checked when the transaction commits.
 ADD CONSTRAINT credit_requests_agreement_fkey FOREIGN KEY(agreement_version_id) REFERENCES app.agreement_versions(id) DEFERRABLE INITIALLY DEFERRED NOT VALID,
 ADD CONSTRAINT credit_requests_mandate_fkey FOREIGN KEY(mandate_id) REFERENCES app.payment_mandates(id) DEFERRABLE INITIALLY DEFERRED NOT VALID,
 ADD CONSTRAINT credit_requests_acceptance_fkey FOREIGN KEY(acceptance_id) REFERENCES app.agreement_acceptances(id) DEFERRABLE INITIALLY DEFERRED NOT VALID,
 ADD CONSTRAINT credit_requests_release_fkey FOREIGN KEY(release_id) REFERENCES app.goods_releases(id) DEFERRABLE INITIALLY DEFERRED NOT VALID,
 ADD CONSTRAINT credit_requests_receipt_fkey FOREIGN KEY(receipt_id) REFERENCES app.receipt_confirmations(id) DEFERRABLE INITIALLY DEFERRED NOT VALID,
 ADD CONSTRAINT credit_requests_obligation_fkey FOREIGN KEY(obligation_id) REFERENCES app.obligations(id) DEFERRABLE INITIALLY DEFERRED NOT VALID;
ALTER TABLE app.trade_lines ADD CONSTRAINT trade_lines_buyer_business_fkey FOREIGN KEY(buyer_business_id) REFERENCES app.businesses(id) NOT VALID;
ALTER TABLE app.obligations ADD CONSTRAINT obligations_buyer_business_fkey FOREIGN KEY(buyer_business_id) REFERENCES app.businesses(id) NOT VALID,
 ADD CONSTRAINT obligations_ledger_transaction_fkey FOREIGN KEY(ledger_transaction_id) REFERENCES ledger.transactions(id) DEFERRABLE INITIALLY DEFERRED NOT VALID;

-- A bill, its lines, its debit and a split fee all belong to one business. A
-- line's amount is what was still owed when it was billed, already less waivers
-- and collections, so the two figures beside it are not limited by it.
ALTER TABLE app.payments ADD CONSTRAINT payments_supplier_identity UNIQUE(id,supplier_organization_id);
ALTER TABLE app.fees ADD CONSTRAINT fees_supplier_identity UNIQUE(id,supplier_organization_id);
ALTER TABLE app.fee_invoices ADD CONSTRAINT fee_invoices_organization_identity UNIQUE(id,organization_id),
 ADD CONSTRAINT fee_invoices_due_check CHECK(due_at>=issued_at) NOT VALID;
ALTER TABLE app.fee_authorizations ADD CONSTRAINT fee_authorizations_organization_identity UNIQUE(id,organization_id);
ALTER TABLE app.fee_invoice_lines
 ADD CONSTRAINT fee_invoice_lines_invoice_owner FOREIGN KEY(invoice_id,organization_id) REFERENCES app.fee_invoices(id,organization_id) NOT VALID,
 ADD CONSTRAINT fee_invoice_lines_fee_owner FOREIGN KEY(fee_id,organization_id) REFERENCES app.fees(id,supplier_organization_id) NOT VALID;
ALTER TABLE app.fee_debits
 ADD CONSTRAINT fee_debits_invoice_owner FOREIGN KEY(invoice_id,organization_id) REFERENCES app.fee_invoices(id,organization_id) NOT VALID,
 ADD CONSTRAINT fee_debits_authorization_owner FOREIGN KEY(authorization_id,organization_id) REFERENCES app.fee_authorizations(id,organization_id) NOT VALID;
ALTER TABLE app.split_fee_allocations
 ADD CONSTRAINT split_fee_payment_owner FOREIGN KEY(payment_id,supplier_organization_id) REFERENCES app.payments(id,supplier_organization_id) NOT VALID,
 ADD CONSTRAINT split_fee_fee_owner FOREIGN KEY(fee_id,supplier_organization_id) REFERENCES app.fees(id,supplier_organization_id) NOT VALID;

-- Offer rates.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.guard_offer_policy()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app', 'pg_temp'
AS $function$
DECLARE p jsonb; cap bigint; term text; amount jsonb;
BEGIN
 IF TG_OP='UPDATE' THEN
  IF NEW.fee_terms IS DISTINCT FROM OLD.fee_terms THEN RAISE EXCEPTION 'offer fee terms are immutable'; END IF;
  IF NEW.principal_kobo=OLD.principal_kobo THEN RETURN NEW; END IF;
  IF TG_TABLE_NAME='credit_requests' AND OLD.state<>'DRAFT' THEN RAISE EXCEPTION 'accepted principal cannot be amended'; END IF;
 ELSE
  -- Upsert replays retain the original terms and are not new offers.
  IF TG_TABLE_NAME='credit_requests' AND EXISTS(SELECT 1 FROM app.credit_requests WHERE id=NEW.id) THEN RETURN NEW; END IF;
  IF TG_TABLE_NAME='drawdowns' AND EXISTS(SELECT 1 FROM app.drawdowns WHERE id=NEW.id) THEN RETURN NEW; END IF;
 END IF;
 -- Every rate must be a whole number that is really there. A null or a string
 -- must not slip past a range check.
 IF NEW.fee_terms IS NOT NULL AND NEW.fee_terms<>'null'::jsonb THEN
  IF jsonb_typeof(NEW.fee_terms)<>'object' THEN RAISE EXCEPTION 'invalid fee terms'; END IF;
  FOREACH term IN ARRAY ARRAY['base_bps','collection_bps','policy_revision'] LOOP
   amount:=NEW.fee_terms->term;
   IF amount IS NULL OR jsonb_typeof(amount)<>'number' THEN RAISE EXCEPTION 'invalid fee terms'; END IF;
   IF (amount::text)::numeric<>trunc((amount::text)::numeric) OR (amount::text)::numeric<0 OR (term<>'policy_revision' AND (amount::text)::numeric>1000) THEN RAISE EXCEPTION 'invalid fee terms'; END IF;
  END LOOP;
 END IF;
 -- A drawdown already contains the immutable offer. Creating its normalized
 -- credit request at activation is recognition of that offer, not a new quote.
 IF TG_TABLE_NAME='credit_requests' AND TG_OP='INSERT' AND EXISTS(SELECT 1 FROM app.drawdowns WHERE id=NEW.id) THEN
  IF NOT EXISTS(SELECT 1 FROM app.drawdowns d JOIN app.trade_lines l ON l.id=d.trade_line_id WHERE d.id=NEW.id AND d.principal_kobo=NEW.principal_kobo AND COALESCE(d.fee_terms,'null'::jsonb)=COALESCE(NEW.fee_terms,'null'::jsonb) AND l.supplier_organization_id=NEW.supplier_organization_id AND l.buyer_user_id=NEW.buyer_user_id AND l.buyer_business_id=NEW.buyer_business_id) THEN RAISE EXCEPTION 'drawdown recognition must preserve the recorded offer'; END IF;
  RETURN NEW;
 END IF;
 p:=app.business_policy();cap:=COALESCE((p->>'max_principal_kobo')::bigint,0);
 IF cap>0 AND NEW.principal_kobo>cap THEN RAISE EXCEPTION 'principal exceeds current business policy'; END IF;
 IF TG_TABLE_NAME='drawdowns' AND TG_OP='INSERT' THEN
  PERFORM pg_advisory_xact_lock(hashtextextended(NEW.trade_line_id::text,612));
  cap:=COALESCE((p->>'max_drawdowns_per_day')::bigint,0);
  IF cap>0 AND (SELECT count(*) FROM app.drawdowns WHERE trade_line_id=NEW.trade_line_id AND (created_at AT TIME ZONE 'Africa/Lagos')::date=(now() AT TIME ZONE 'Africa/Lagos')::date)>=cap THEN RAISE EXCEPTION 'daily drawdown limit reached'; END IF;
 END IF;
 RETURN NEW;
END $function$;
-- +goose StatementEnd

-- A write-off or waiver without a usable amount is refused instead of telling
-- the buyer about an unknown sum.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.capture_adjustment_notice() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app,pg_temp AS $$
DECLARE buyer uuid; amount numeric;
BEGIN
 IF NEW.action NOT IN ('write_off','fee_waiver') OR NEW.resource_type<>'obligation' THEN RETURN NEW; END IF;
 IF jsonb_typeof(NEW.metadata->'amount_kobo') IS DISTINCT FROM 'number' THEN RAISE EXCEPTION 'an adjustment needs its amount in kobo' USING ERRCODE='23514'; END IF;
 amount:=(NEW.metadata->>'amount_kobo')::numeric;
 IF amount<=0 OR amount<>trunc(amount) OR amount>9007199254740991 THEN RAISE EXCEPTION 'an adjustment needs its amount in kobo' USING ERRCODE='23514'; END IF;
 SELECT c.buyer_user_id INTO STRICT buyer FROM app.obligations o JOIN app.credit_requests c ON c.id=o.credit_request_id WHERE o.id=NEW.resource_id;
 PERFORM app.enqueue_financial_notice('adjustment:'||NEW.id,'FinancialAdjustmentRecorded',buyer,NULL,amount::bigint,NEW.resource_id);
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- Notice before a debit. The runtime must say how long it waited for; saying
-- nothing means the safe minimum, not none. The check runs with owner rights
-- because the buyer's notices are hidden from everybody but the buyer.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.guard_collection_notice() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
DECLARE setting text:=NULLIF(current_setting('app.collection_notice_min_seconds',true),''); minimum_seconds bigint;
BEGIN
 IF NEW.state<>'PROCESSING' OR EXISTS(SELECT 1 FROM app.collection_reservations WHERE id=NEW.id) THEN RETURN NEW; END IF;
 IF setting IS NULL THEN
  -- current_user is the owner here, so the caller is read from the session.
  IF session_user NOT IN ('kredit_app','kredit_worker') AND COALESCE(current_setting('role',true),'') NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
  minimum_seconds:=GREATEST(86400,COALESCE((app.business_policy()->>'notice_hours')::bigint,0)*3600);
 ELSE
  minimum_seconds:=setting::bigint;
  IF minimum_seconds<=0 THEN RETURN NEW; END IF;
 END IF;
 PERFORM 1 FROM app.obligations WHERE id=NEW.obligation_id FOR UPDATE;
 IF EXISTS(SELECT 1 FROM app.repayment_schedules s JOIN app.schedule_items i ON i.schedule_id=s.id
 WHERE s.obligation_id=NEW.obligation_id AND i.state NOT IN ('PAID','CANCELLED') AND i.principal_due_kobo>i.allocated_kobo AND i.collection_at<=now()
 AND NOT EXISTS(SELECT 1 FROM app.outbox_events e JOIN app.notifications n ON n.event_reference='outbox:'||e.id::text
 JOIN app.notification_delivery_receipts receipt ON receipt.notification_id=n.id
 JOIN app.collection_notice_acknowledgements ack
   ON ack.schedule_item_id=i.id
  AND ack.notification_id=n.id
  AND ack.receipt_channel=receipt.channel
  AND ack.receipt_event_id=receipt.event_id
 WHERE e.idempotency_key=app.collection_notice_key(i) AND n.state IN ('delivered','read')
 AND receipt.received_at<=now()-make_interval(secs=>minimum_seconds::double precision)
 AND ack.acknowledged_at<=now()-make_interval(secs=>minimum_seconds::double precision))) THEN
 RAISE EXCEPTION 'confirmed delivery, buyer acknowledgement, and minimum waiting period are required';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.guard_collection_notice() FROM PUBLIC;

-- A provider's spelling of "reversed" must not block recording the reversal.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.guard_collected_payment_provenance()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app', 'pg_temp'
AS $function$
DECLARE
    attempt_id UUID;
BEGIN
    IF NEW.source_type <> 'kredit_collection' THEN
        RETURN NEW;
    END IF;
    IF NEW.reversal_of IS NOT NULL THEN
        IF NEW.state <> 'reversed' OR NOT EXISTS (
            SELECT 1 FROM app.payments p
            WHERE p.id = NEW.reversal_of
              AND p.reversal_of IS NULL AND p.state = 'reversed'
              AND p.source_type = NEW.source_type
              AND p.obligation_id = NEW.obligation_id
              AND p.buyer_user_id = NEW.buyer_user_id
              AND p.supplier_organization_id = NEW.supplier_organization_id
              AND p.amount_kobo = NEW.amount_kobo AND p.currency = NEW.currency
              AND p.provider IS NOT DISTINCT FROM NEW.provider
              AND p.collection_fee_kobo = NEW.collection_fee_kobo
              AND NEW.idempotency_key = 'reversal:' || p.id::text
        ) THEN
            RAISE EXCEPTION 'invalid collected payment reversal provenance';
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM app.payments p
            JOIN app.collection_attempts a ON p.idempotency_key = 'collection-attempt:' || a.id::text
            WHERE p.id = NEW.reversal_of AND lower(COALESCE(a.settlement_state,'')) = 'reversed'
        ) THEN
            RAISE EXCEPTION 'the provider has not reported this collection as reversed' USING ERRCODE='23514';
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.recorded_by_reference <> 'collection-worker'
       OR NEW.provider IS NULL
       OR NEW.provider_reference IS NULL
       OR NEW.idempotency_key !~ '^collection-attempt:[0-9a-fA-F-]{36}$' THEN
        RAISE EXCEPTION 'invalid collected payment provenance';
    END IF;
    attempt_id := substring(NEW.idempotency_key FROM 20)::uuid;
    IF NOT EXISTS (
        SELECT 1
        FROM app.collection_attempts a
        WHERE a.id = attempt_id
          AND a.obligation_id = NEW.obligation_id
          AND a.provider = NEW.provider
          AND (a.provider_collection_id IS NULL OR a.provider_collection_id = NEW.provider_reference)
          AND a.requested_amount_kobo >= NEW.amount_kobo
          AND a.state IN ('PENDING','SUBMITTED','UNKNOWN')
    ) THEN
        RAISE EXCEPTION 'collected payment is not backed by an active collection attempt';
    END IF;
    RETURN NEW;
END
$function$;
-- +goose StatementEnd

-- Bank permission ownership and capacity.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.guard_collection_reservation()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app', 'pg_temp'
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
   IF ceiling IS NULL OR mbuyer IS DISTINCT FROM buyer OR (msupplier IS NOT NULL AND msupplier IS DISTINCT FROM supplier) THEN RAISE EXCEPTION 'mandate ownership mismatch'; END IF;
   -- These providers issue time-limited permissions, so a missing date is lost
   -- evidence. Paystack permissions have no end date and rely on their state.
   IF (mstart IS NULL OR mend IS NULL) AND EXISTS(SELECT 1 FROM app.payment_mandates WHERE id=mid AND (provider='mono-sweep' OR metadata->>'provider_adapter' IN ('mono','flutterwave','monnify'))) THEN RAISE EXCEPTION 'mandate validity period is not recorded'; END IF;
   IF mstate <> 'active' OR mstart>now() OR mend<=now() THEN RAISE EXCEPTION 'mandate is not active in validity period'; END IF;
   -- A reversed debit still counts: the bank does not give back permission it
   -- has used, so treating it as free could ask for more than was approved.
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

-- Debts settled with help from a credit note or a dispute decision count as
-- repaid. A write-off is a loss: it never counts as paid on time and does not
-- shorten the average time to payment.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.pilot_metric(timestamp with time zone, timestamp with time zone, text, text)
 RETURNS double precision
 LANGUAGE plpgsql
 STABLE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app', 'pg_temp'
AS $function$
DECLARE result double precision;
BEGIN
IF NOT app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer']) THEN RAISE EXCEPTION 'scorecard authority required'; END IF;
 IF $1 IS NULL OR $2 IS NULL OR $1 >= $2 OR $2-$1>interval '366 days' THEN RAISE EXCEPTION 'invalid scorecard window'; END IF;
 IF $3 IS NULL OR ($3<>'' AND NOT pg_input_is_valid($3,'uuid')) THEN RAISE EXCEPTION 'invalid scorecard organization'; END IF;
 CASE $4
 WHEN 'gross_trade_credit_volume' THEN SELECT * INTO result FROM (SELECT COALESCE(sum(principal_kobo),0)::float8 FROM app.obligations WHERE activated_at >= $1 AND activated_at < $2 AND ($3='' OR supplier_organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'active_suppliers' THEN SELECT * INTO result FROM (SELECT count(DISTINCT supplier_organization_id)::float8 FROM app.obligations WHERE activated_at >= $1 AND activated_at < $2 AND ($3='' OR supplier_organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'time_to_first_accepted_sale' THEN SELECT * INTO result FROM (WITH firsts AS (SELECT c.supplier_organization_id,min(a.accepted_at) accepted_at FROM app.agreement_acceptances a JOIN app.credit_requests c ON c.id=a.credit_request_id WHERE a.accepted_at >= $1 AND a.accepted_at < $2 AND ($3='' OR c.supplier_organization_id=NULLIF($3,'')::uuid) GROUP BY c.supplier_organization_id) SELECT COALESCE(avg(extract(epoch FROM (f.accepted_at-p.created_at))/3600),0)::float8 FROM firsts f JOIN app.supplier_onboarding_profiles p ON p.organization_id=f.supplier_organization_id) metric_value;
 WHEN 'sent_to_acceptance' THEN SELECT * INTO result FROM (SELECT CASE WHEN count(*) FILTER(WHERE name='credit.sent')=0 THEN 0 ELSE 100.0*count(*) FILTER(WHERE name='credit.accepted')/count(*) FILTER(WHERE name='credit.sent') END::float8 FROM app.analytics_events WHERE occurred_at >= $1 AND occurred_at < $2 AND ($3='' OR organization_id_hash=encode(public.digest($3,'sha256'),'hex'))) metric_value;
 WHEN 'invitation_to_verification' THEN SELECT * INTO result FROM (SELECT CASE WHEN count(*)=0 THEN 0 ELSE 100.0*count(*) FILTER(WHERE EXISTS(SELECT 1 FROM app.businesses b WHERE b.owner_user_id=i.accepted_by_user_id AND b.status='verified'))/count(*) END::float8 FROM app.buyer_invitations i WHERE i.created_at >= $1 AND i.created_at < $2 AND ($3='' OR i.organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'acceptance_to_release' THEN SELECT * INTO result FROM (SELECT COALESCE(avg(extract(epoch FROM (g.released_at-a.accepted_at))/3600),0)::float8 FROM app.agreement_acceptances a JOIN app.goods_releases g USING(credit_request_id) JOIN app.credit_requests c ON c.id=a.credit_request_id WHERE g.released_at >= $1 AND g.released_at < $2 AND ($3='' OR c.supplier_organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'release_to_receipt' THEN SELECT * INTO result FROM (SELECT COALESCE(avg(extract(epoch FROM (r.received_at-g.released_at))/3600),0)::float8 FROM app.goods_releases g JOIN app.receipt_confirmations r USING(credit_request_id) JOIN app.credit_requests c ON c.id=g.credit_request_id WHERE r.received_at >= $1 AND r.received_at < $2 AND ($3='' OR c.supplier_organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'days_to_payment' THEN SELECT * INTO result FROM (WITH paid AS (
 SELECT o.id,o.activated_at,max(p.paid_at) paid_at
 FROM app.obligations o JOIN app.payments p ON p.obligation_id=o.id AND p.state='recognized'
 WHERE o.payment_status='PAID' AND ($3='' OR o.supplier_organization_id=NULLIF($3,'')::uuid)
 AND NOT EXISTS(SELECT 1 FROM app.operation_actions w WHERE w.resource_id=o.id AND w.action='write_off')
 GROUP BY o.id,o.activated_at
 HAVING max(p.paid_at)>=$1 AND max(p.paid_at)<$2
) SELECT COALESCE(avg(extract(epoch FROM (paid_at-activated_at))/86400),0)::float8 FROM paid) metric_value;
 WHEN 'repeat_sale_rate' THEN SELECT * INTO result FROM (WITH pairs AS (SELECT supplier_organization_id,buyer_business_id,count(*) n FROM app.obligations WHERE activated_at >= $1 AND activated_at < $2 AND ($3='' OR supplier_organization_id=NULLIF($3,'')::uuid) GROUP BY supplier_organization_id,buyer_business_id) SELECT CASE WHEN count(*)=0 THEN 0 ELSE 100.0*count(*) FILTER(WHERE n>1)/count(*) END::float8 FROM pairs) metric_value;
 WHEN 'trade_line_utilization' THEN SELECT * INTO result FROM (SELECT CASE WHEN COALESCE(sum(approved_limit_kobo),0)=0 THEN 0 ELSE 100.0*sum(current_exposure_kobo+reserved_pending_kobo)/sum(approved_limit_kobo) END::float8 FROM app.trade_lines WHERE state='ACTIVE' AND $1::timestamptz < $2::timestamptz AND ($3='' OR supplier_organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'supplier_retention' THEN SELECT * INTO result FROM (WITH previous AS (SELECT DISTINCT supplier_organization_id FROM app.obligations WHERE activated_at >= $1::timestamptz-($2::timestamptz-$1::timestamptz) AND activated_at < $1 AND ($3='' OR supplier_organization_id=NULLIF($3,'')::uuid)), current_window AS (SELECT DISTINCT supplier_organization_id FROM app.obligations WHERE activated_at >= $1 AND activated_at < $2 AND ($3='' OR supplier_organization_id=NULLIF($3,'')::uuid)) SELECT CASE WHEN (SELECT count(*) FROM previous)=0 THEN 0 ELSE 100.0*(SELECT count(*) FROM previous p JOIN current_window c USING(supplier_organization_id))/(SELECT count(*) FROM previous) END::float8) metric_value;
 WHEN 'on_time_payment_rate' THEN SELECT * INTO result FROM (WITH paid AS (
 SELECT o.id,o.credit_request_id,sum(p.amount_kobo) AS paid_kobo
 FROM app.obligations o JOIN app.payments p ON p.obligation_id=o.id AND p.state='recognized'
 WHERE o.payment_status='PAID' AND ($3='' OR o.supplier_organization_id=NULLIF($3,'')::uuid)
 GROUP BY o.id,o.credit_request_id
 HAVING max(p.paid_at)>=$1 AND max(p.paid_at)<$2
), timely AS (
 SELECT o.id,COALESCE(bool_and(pa.payment_id IS NOT NULL AND p.paid_at<=COALESCE(i.collection_at,c.collection_at)),false)
  AND COALESCE(sum(pa.amount_kobo),0)=o.paid_kobo
  AND NOT EXISTS(SELECT 1 FROM app.operation_actions w WHERE w.resource_id=o.id AND w.action='write_off') AS on_time
 FROM paid o JOIN app.credit_requests c ON c.id=o.credit_request_id
 JOIN app.payments p ON p.obligation_id=o.id AND p.state='recognized'
 LEFT JOIN app.payment_allocations pa ON pa.payment_id=p.id
 LEFT JOIN app.schedule_items i ON i.id=pa.schedule_item_id
 GROUP BY o.id,o.paid_kobo
) SELECT CASE WHEN count(*)=0 THEN 0 ELSE 100.0*count(*) FILTER(WHERE on_time)/count(*) END::float8 FROM timely) metric_value;
 WHEN 'failed_collection_recovery' THEN SELECT * INTO result FROM (WITH failed AS (
 SELECT ca.obligation_id,min(COALESCE(ca.final_at,ca.requested_at)) failed_at
 FROM app.collection_attempts ca JOIN app.obligations o ON o.id=ca.obligation_id
 WHERE ca.state='FAILED' AND ca.requested_at>=$1 AND ca.requested_at<$2
  AND ($3='' OR o.supplier_organization_id=NULLIF($3,'')::uuid)
 GROUP BY ca.obligation_id
), recovered AS (
 SELECT f.obligation_id FROM failed f WHERE EXISTS(
  SELECT 1 FROM app.collection_attempts ca WHERE ca.obligation_id=f.obligation_id
   AND ca.state IN('SUCCEEDED','PARTIAL') AND ca.succeeded_amount_kobo>0
   AND ca.requested_at>=f.failed_at AND ca.final_at<$2
 )
) SELECT CASE WHEN (SELECT count(*) FROM failed)=0 THEN 0
 ELSE 100.0*(SELECT count(*) FROM recovered)/(SELECT count(*) FROM failed) END::float8) metric_value;
 WHEN 'dispute_rate' THEN SELECT * INTO result FROM (SELECT CASE WHEN count(DISTINCT o.id)=0 THEN 0 ELSE 100.0*count(DISTINCT d.obligation_id)/count(DISTINCT o.id) END::float8 FROM app.obligations o LEFT JOIN app.disputes d ON d.obligation_id=o.id AND d.opened_at >= $1 AND d.opened_at < $2 WHERE o.activated_at >= $1 AND o.activated_at < $2 AND ($3='' OR o.supplier_organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'receipt_issue_rate' THEN SELECT * INTO result FROM (SELECT CASE WHEN count(*)=0 THEN 0 ELSE 100.0*count(*) FILTER(WHERE r.state='issue_raised')/count(*) END::float8 FROM app.receipt_confirmations r JOIN app.credit_requests c ON c.id=r.credit_request_id WHERE r.received_at >= $1 AND r.received_at < $2 AND ($3='' OR c.supplier_organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'provider_reliability' THEN SELECT * INTO result FROM (SELECT CASE WHEN count(*)=0 THEN NULL ELSE 100.0*count(*) FILTER(WHERE ca.state IN('SUCCEEDED','PARTIAL'))/count(*) END::float8 FROM app.collection_attempts ca JOIN app.obligations o ON o.id=ca.obligation_id WHERE ca.final_at >= $1 AND ca.final_at < $2 AND ca.state IN('SUCCEEDED','PARTIAL','FAILED','CANCELLED') AND ($3='' OR o.supplier_organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'recognized_loss_rate' THEN SELECT * INTO result FROM (WITH losses AS (SELECT resource_id,COALESCE(sum(CASE WHEN metadata->>'amount_kobo' ~ '^[0-9]{1,18}$' THEN (metadata->>'amount_kobo')::bigint ELSE 0 END),0) amount FROM app.operation_actions WHERE action='write_off' AND created_at >= $1 AND created_at < $2 AND ($3='' OR organization_id=NULLIF($3,'')::uuid) GROUP BY resource_id), exposure AS (SELECT COALESCE(sum(o.principal_kobo),0) principal FROM app.obligations o WHERE EXISTS(SELECT 1 FROM losses l WHERE l.resource_id=o.id)) SELECT CASE WHEN exposure.principal=0 THEN 0 ELSE 100.0*(SELECT COALESCE(sum(amount),0) FROM losses)/exposure.principal END::float8 FROM exposure) metric_value;
 WHEN 'support_intervention_rate' THEN SELECT * INTO result FROM (WITH active AS (SELECT count(DISTINCT supplier_organization_id) n FROM app.obligations WHERE activated_at >= $1 AND activated_at < $2 AND ($3='' OR supplier_organization_id=NULLIF($3,'')::uuid)), cases AS (SELECT count(*) n FROM app.support_cases WHERE created_at >= $1 AND created_at < $2 AND ($3='' OR organization_id=NULLIF($3,'')::uuid)) SELECT CASE WHEN active.n=0 THEN 0 ELSE 100.0*cases.n/active.n END::float8 FROM active,cases) metric_value;
 WHEN 'accessibility_defects' THEN SELECT * INTO result FROM (SELECT count(*)::float8 FROM app.support_cases WHERE subject_type='accessibility_defect' AND created_at < $2 AND state IN('OPEN','IN_PROGRESS') AND $1::timestamptz < $2::timestamptz AND ($3='' OR organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'mandate_authorization_dropoff' THEN SELECT * INTO result FROM (SELECT CASE WHEN count(*)=0 THEN 0 ELSE 100.0*count(*) FILTER(WHERE m.activated_at IS NULL AND m.status<>'ACTIVE')/count(*) END::float8 FROM app.mandates m JOIN app.credit_requests c ON c.id=m.credit_request_id WHERE m.created_at >= $1 AND m.created_at < $2 AND ($3='' OR c.supplier_organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'voluntary_payment_share' THEN SELECT * INTO result FROM (SELECT CASE WHEN COALESCE(sum(amount_kobo) FILTER(WHERE source_type<>'adjustment'),0)=0 THEN 0 ELSE 100.0*COALESCE(sum(amount_kobo) FILTER(WHERE source_type NOT IN ('kredit_collection','collected','adjustment')),0)/sum(amount_kobo) FILTER(WHERE source_type<>'adjustment') END::float8 FROM app.payments WHERE state='recognized' AND recognized_at >= $1 AND recognized_at < $2 AND ($3='' OR supplier_organization_id=NULLIF($3,'')::uuid)) metric_value;
 WHEN 'deemed_acceptance_share' THEN
 SELECT CASE WHEN count(*)=0 THEN 0 ELSE
  100.0*count(*) FILTER(WHERE EXISTS(SELECT 1 FROM app.system_acceptances sa WHERE sa.credit_request_id=o.credit_request_id)) / count(*) END::float8
 INTO result FROM app.obligations o
 WHERE o.activated_at >= $1 AND o.activated_at < $2
 AND ($3='' OR o.supplier_organization_id=NULLIF($3,'')::uuid);
 WHEN 'manual_touches_per_obligation' THEN SELECT * INTO result FROM (WITH activated AS (SELECT count(*) n FROM app.obligations WHERE activated_at >= $1 AND activated_at < $2 AND ($3='' OR supplier_organization_id=NULLIF($3,'')::uuid)), touches AS (SELECT (SELECT count(*) FROM app.support_cases WHERE created_at >= $1 AND created_at < $2 AND ($3='' OR organization_id=NULLIF($3,'')::uuid)) + (SELECT count(*) FROM app.operation_actions WHERE created_at >= $1 AND created_at < $2 AND ($3='' OR organization_id=NULLIF($3,'')::uuid)) + (SELECT count(*) FROM app.correction_requests WHERE created_at >= $1 AND created_at < $2 AND ($3='' OR organization_id=NULLIF($3,'')::uuid)) + (SELECT count(*) FROM app.disputes WHERE opened_at >= $1 AND opened_at < $2 AND ($3='' OR supplier_organization_id=NULLIF($3,'')::uuid)) n) SELECT CASE WHEN activated.n=0 THEN 0 ELSE touches.n::float8/activated.n END::float8 FROM activated,touches) metric_value;
 ELSE RAISE EXCEPTION 'unknown scorecard metric';
 END CASE;
 RETURN result;
END $function$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Money integrity guards require forward recovery'; END $$;
-- +goose StatementEnd
