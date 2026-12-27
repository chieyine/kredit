-- +goose Up
-- Row rules decide whose records a request can touch. These triggers decide
-- which step each person may record. They apply to the application and worker
-- roles; migrations, seeds and narrow owner functions are not affected.

-- +goose StatementBegin
CREATE FUNCTION app.guard_buyer_verification_step() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
DECLARE me uuid:=app.current_user_id(); reviewer boolean;
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF TG_OP='INSERT' THEN
  IF NEW.user_id IS DISTINCT FROM me OR NEW.state<>'NEW' OR NEW.provider_reference IS NOT NULL OR NEW.started_at IS NOT NULL OR NEW.resolved_by IS NOT NULL OR NEW.resolution_note IS NOT NULL OR NEW.resolved_at IS NOT NULL THEN RAISE EXCEPTION 'a verification request must start unverified' USING ERRCODE='42501'; END IF;
  RETURN NEW;
 END IF;
 reviewer:=app.has_admin_role(me,ARRAY['platform_owner','platform_admin','compliance_reviewer']);
 IF (NEW.resolved_by,NEW.resolution_note,NEW.resolved_at) IS DISTINCT FROM (OLD.resolved_by,OLD.resolution_note,OLD.resolved_at) THEN
  IF NOT reviewer OR NEW.resolved_by IS DISTINCT FROM me OR OLD.state<>'STARTED' OR NEW.state NOT IN ('NEW','CREATED') THEN RAISE EXCEPTION 'provider evidence review is required' USING ERRCODE='42501'; END IF;
  RETURN NEW;
 END IF;
 IF NEW.user_id IS DISTINCT FROM me THEN RAISE EXCEPTION 'only the subject or a recorded review can move this verification' USING ERRCODE='42501'; END IF;
 IF OLD.state='NEW' AND NEW.state IN ('NEW','STARTED') AND NEW.provider_reference IS NULL THEN RETURN NEW; END IF;
 IF OLD.state=NEW.state AND NEW.provider_reference IS NOT DISTINCT FROM OLD.provider_reference THEN RETURN NEW; END IF;
 IF OLD.state='STARTED' AND NEW.state='CREATED' AND EXISTS(SELECT 1 FROM app.verification_cases c WHERE c.subject_type=NEW.subject_type AND c.subject_id=NEW.subject_id AND c.provider=NEW.provider AND c.provider_reference=NEW.provider_reference) THEN RETURN NEW; END IF;
 RAISE EXCEPTION 'this verification step needs the saved provider response' USING ERRCODE='42501';
END $$;
CREATE TRIGGER buyer_verification_step BEFORE INSERT OR UPDATE ON app.buyer_verification_intents FOR EACH ROW EXECUTE FUNCTION app.guard_buyer_verification_step();

CREATE FUNCTION app.guard_mandate_authorization_step() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
DECLARE me uuid:=app.current_user_id();
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF TG_OP='INSERT' THEN
  IF NEW.user_id IS DISTINCT FROM me OR NEW.state<>'STARTED' OR NEW.provider_reference IS NOT NULL OR NEW.resolved_by IS NOT NULL OR NEW.resolution_note IS NOT NULL OR NEW.resolved_at IS NOT NULL THEN RAISE EXCEPTION 'a bank authorization must start unconfirmed' USING ERRCODE='42501'; END IF;
  RETURN NEW;
 END IF;
 IF NEW.state='NOT_CREATED' OR NEW.resolved_by IS NOT NULL OR NEW.resolution_note IS NOT NULL THEN
  IF NEW.resolved_by IS DISTINCT FROM me OR NEW.state='STARTED' OR NOT app.has_admin_role(me,ARRAY['platform_owner','platform_admin','compliance_reviewer']) THEN RAISE EXCEPTION 'provider evidence review is required' USING ERRCODE='42501'; END IF;
  RETURN NEW;
 END IF;
 IF NEW.state='CONFIRMED' AND NEW.user_id=me AND EXISTS(SELECT 1 FROM app.payment_mandates m WHERE m.provider=NEW.provider AND m.provider_mandate_id=NEW.provider_reference AND m.buyer_subject_type='business' AND m.buyer_subject_id=NEW.business_id AND m.supplier_organization_id IS NOT DISTINCT FROM NEW.supplier_organization_id) THEN RETURN NEW; END IF;
 IF to_jsonb(NEW)=to_jsonb(OLD) THEN RETURN NEW; END IF;
 RAISE EXCEPTION 'this authorization step needs the saved provider response' USING ERRCODE='42501';
END $$;
CREATE TRIGGER mandate_authorization_step BEFORE INSERT OR UPDATE ON app.mandate_authorization_intents FOR EACH ROW EXECUTE FUNCTION app.guard_mandate_authorization_step();

-- A check passes in one of two ways: the registry answer to an operation that
-- is still running, or a named reviewer who is not the subject.
CREATE FUNCTION app.guard_native_identity_step() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
DECLARE me uuid:=app.current_user_id(); reviewed boolean; same_review boolean;
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF TG_OP='INSERT' THEN
  IF NEW.user_id IS DISTINCT FROM me OR NEW.state<>'pending' OR NEW.operation<>'' OR NEW.safe_result<>'{}'::jsonb OR NEW.attempts<>0 OR NEW.reviewed_by IS NOT NULL OR NEW.review_evidence IS NOT NULL OR NEW.expires_at IS NOT NULL OR NEW.phone_reference IS NOT NULL THEN RAISE EXCEPTION 'an identity check must start unverified' USING ERRCODE='42501'; END IF;
  RETURN NEW;
 END IF;
 reviewed:=COALESCE(NEW.reviewed_by=me AND NEW.user_id<>me AND length(btrim(NEW.review_evidence))>=20,false) AND app.has_admin_role(me,ARRAY['platform_owner','platform_admin','compliance_reviewer']);
 same_review:=(NEW.reviewed_by,NEW.review_evidence) IS NOT DISTINCT FROM (OLD.reviewed_by,OLD.review_evidence);
 IF NOT reviewed AND NOT same_review AND NOT COALESCE(OLD.state='verified' AND OLD.expires_at<=now() AND NEW.state='pending' AND NEW.reviewed_by IS NULL AND NEW.review_evidence IS NULL,false) THEN RAISE EXCEPTION 'identity review evidence belongs to the reviewer' USING ERRCODE='42501'; END IF;
 IF NEW.safe_result IS DISTINCT FROM OLD.safe_result AND NEW.safe_result<>'{}'::jsonb AND NOT (OLD.state='in_progress' AND OLD.operation<>'') THEN RAISE EXCEPTION 'identity results come from a running check' USING ERRCODE='42501'; END IF;
 IF NEW.state='failed' AND OLD.state<>'failed' AND NOT reviewed THEN RAISE EXCEPTION 'a reviewer must reject an identity check' USING ERRCODE='42501'; END IF;
 IF NEW.state='verified' AND OLD.state<>'verified' THEN
  IF NEW.expires_at IS NULL OR NEW.expires_at>now()+interval '367 days' THEN RAISE EXCEPTION 'a verified identity needs a renewal date within one year' USING ERRCODE='42501'; END IF;
  IF reviewed THEN
   IF NEW.safe_result IS DISTINCT FROM OLD.safe_result OR (NEW.kind='person' AND NEW.safe_result->>'nin_status' IS DISTINCT FROM 'verified') OR (NEW.kind='business' AND NEW.safe_result->>'cac_status' IS DISTINCT FROM 'verified') OR (NEW.kind='authority' AND NEW.document_id IS NULL) THEN RAISE EXCEPTION 'a reviewer needs the completed registry or document evidence' USING ERRCODE='42501'; END IF;
  ELSIF NOT COALESCE(OLD.state='in_progress' AND NEW.operation='' AND ((OLD.operation='phone_verify' AND NEW.kind='person' AND NEW.safe_result->>'nin_status'='verified') OR (OLD.operation='business_lookup' AND NEW.kind='business' AND NEW.safe_result->>'cac_status'='verified' AND NOT NEW.requires_review)),false) THEN RAISE EXCEPTION 'identity can only be verified by a registry answer or a reviewer' USING ERRCODE='42501';
  END IF;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER native_identity_step BEFORE INSERT OR UPDATE ON app.native_identity_sessions FOR EACH ROW EXECUTE FUNCTION app.guard_native_identity_step();

CREATE FUNCTION app.guard_fee_authorization_step() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
DECLARE me uuid:=app.current_user_id(); owner boolean;
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF TG_OP='INSERT' THEN
  IF current_user<>'kredit_app' OR NEW.created_by IS DISTINCT FROM me OR NEW.state<>'customer_pending' OR NEW.approved_by IS NOT NULL OR NEW.approved_at IS NOT NULL OR NEW.mandate_reference<>'' OR NEW.customer_reference<>'' OR NEW.authorization_url<>'' THEN RAISE EXCEPTION 'a fee permission must start unapproved' USING ERRCODE='42501'; END IF;
  RETURN NEW;
 END IF;
 IF to_jsonb(NEW)=to_jsonb(OLD) THEN RETURN NEW; END IF;
 -- The worker holds an UPDATE grant only so it can lock the row.
 IF current_user='kredit_worker' THEN RAISE EXCEPTION 'the worker cannot change a fee permission' USING ERRCODE='42501'; END IF;
 owner:=app.has_admin_role(me,ARRAY['platform_owner']);
 IF NEW.state<>OLD.state AND NOT ((OLD.state='customer_pending' AND NEW.state IN ('customer_ready','cancelled')) OR (OLD.state='customer_ready' AND NEW.state IN ('mandate_pending','paused','cancelled')) OR (OLD.state='mandate_pending' AND NEW.state IN ('ready','cancelled')) OR (OLD.state='ready' AND NEW.state='paused') OR (OLD.state='paused' AND NEW.state='mandate_pending')) THEN RAISE EXCEPTION 'invalid fee permission step' USING ERRCODE='42501'; END IF;
 IF NEW.state='cancelled' AND NOT owner THEN RAISE EXCEPTION 'super-admin fee review required' USING ERRCODE='42501'; END IF;
 IF OLD.state='paused' AND NEW.state='mandate_pending' AND (NEW.approved_by IS NOT NULL OR NEW.approved_at IS NOT NULL) THEN RAISE EXCEPTION 'a resumed fee permission needs a new approval' USING ERRCODE='42501'; END IF;
 IF (NEW.approved_by,NEW.approved_at) IS DISTINCT FROM (OLD.approved_by,OLD.approved_at) AND NOT (NEW.approved_by IS NULL AND NEW.approved_at IS NULL) THEN
  IF NOT owner OR NEW.approved_by IS DISTINCT FROM me OR NEW.approved_at IS NULL OR NEW.state<>'ready' THEN RAISE EXCEPTION 'super-admin fee approval required' USING ERRCODE='42501'; END IF;
 END IF;
 IF NEW.state='ready' AND (NEW.approved_by IS NULL OR NEW.approved_at IS NULL OR NEW.mandate_reference='' OR (OLD.state<>'ready' AND NEW.approved_by IS DISTINCT FROM me)) THEN RAISE EXCEPTION 'super-admin fee approval required' USING ERRCODE='42501'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER fee_authorization_step BEFORE INSERT OR UPDATE ON app.fee_authorizations FOR EACH ROW EXECUTE FUNCTION app.guard_fee_authorization_step();
ALTER TABLE app.fee_authorizations ADD CONSTRAINT fee_authorizations_period_check CHECK(ends_at>starts_at) NOT VALID;

CREATE FUNCTION app.guard_fee_debit_step() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF NEW.state<>'pending' OR NEW.checked_at IS NOT NULL OR NEW.review_required THEN RAISE EXCEPTION 'a fee debit must start pending' USING ERRCODE='42501'; END IF;
 IF NOT EXISTS(SELECT 1 FROM app.fee_authorizations a WHERE a.id=NEW.authorization_id AND a.organization_id=NEW.organization_id AND a.state='ready' AND a.approved_by IS NOT NULL) OR NOT EXISTS(SELECT 1 FROM app.fee_invoices i WHERE i.id=NEW.invoice_id AND i.organization_id=NEW.organization_id) THEN RAISE EXCEPTION 'a fee debit needs an approved permission and bill from the same business' USING ERRCODE='42501'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER fee_debit_step BEFORE INSERT ON app.fee_debits FOR EACH ROW EXECUTE FUNCTION app.guard_fee_debit_step();
-- +goose StatementEnd

-- A business reads its own bills. Only billing work and the platform owner
-- write them. The update rules exist so a row can be locked, not changed.
DROP POLICY invoice_tenant ON app.fee_invoices;
CREATE POLICY invoice_read ON app.fee_invoices FOR SELECT USING(organization_id=app.current_organization_id());
CREATE POLICY invoice_issue ON app.fee_invoices FOR INSERT WITH CHECK(organization_id=app.current_organization_id() AND (current_user='kredit_worker' OR app.has_admin_role(app.current_user_id(),ARRAY['platform_owner'])));
DROP POLICY invoice_line_tenant ON app.fee_invoice_lines;
CREATE POLICY invoice_line_read ON app.fee_invoice_lines FOR SELECT USING(organization_id=app.current_organization_id());
CREATE POLICY invoice_line_issue ON app.fee_invoice_lines FOR INSERT WITH CHECK(organization_id=app.current_organization_id()
 AND (current_user='kredit_worker' OR app.has_admin_role(app.current_user_id(),ARRAY['platform_owner']))
 AND EXISTS(SELECT 1 FROM app.fee_invoices i WHERE i.id=invoice_id AND i.organization_id=fee_invoice_lines.organization_id)
 AND EXISTS(SELECT 1 FROM app.fees f WHERE f.id=fee_id AND f.supplier_organization_id=fee_invoice_lines.organization_id));
DROP POLICY invoice_receipt_tenant ON app.fee_invoice_receipts;
CREATE POLICY invoice_receipt_read ON app.fee_invoice_receipts FOR SELECT USING(organization_id=app.current_organization_id());
CREATE POLICY invoice_receipt_record ON app.fee_invoice_receipts FOR INSERT WITH CHECK(organization_id=app.current_organization_id()
 AND recorded_by=app.current_user_id() AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner'])
 AND EXISTS(SELECT 1 FROM app.fee_invoices i WHERE i.id=invoice_id AND i.organization_id=fee_invoice_receipts.organization_id));
DROP POLICY invoice_approval_tenant ON app.invoice_billing_approvals;
CREATE POLICY invoice_approval_read ON app.invoice_billing_approvals FOR SELECT USING(organization_id=app.current_organization_id());
CREATE POLICY invoice_approval_insert ON app.invoice_billing_approvals FOR INSERT WITH CHECK(organization_id=app.current_organization_id() AND approved_by=app.current_user_id() AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner']));
CREATE POLICY invoice_approval_update ON app.invoice_billing_approvals FOR UPDATE USING(organization_id=app.current_organization_id() AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner'])) WITH CHECK(organization_id=app.current_organization_id() AND approved_by=app.current_user_id() AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner']));
DROP POLICY fee_debit_tenant ON app.fee_debits;
CREATE POLICY fee_debit_read ON app.fee_debits FOR SELECT USING(organization_id=app.current_organization_id());
CREATE POLICY fee_debit_insert ON app.fee_debits FOR INSERT WITH CHECK(organization_id=app.current_organization_id() AND (current_user='kredit_worker' OR app.has_admin_role(app.current_user_id(),ARRAY['platform_owner'])));
CREATE POLICY fee_debit_update ON app.fee_debits FOR UPDATE USING(organization_id=app.current_organization_id() AND (current_user='kredit_worker' OR app.has_admin_role(app.current_user_id(),ARRAY['platform_owner'])));

-- Consumer sales: the database accepts only the steps the sale rules allow.
ALTER TABLE app.consumer_events ADD CONSTRAINT consumer_events_action_check CHECK(action IN ('accept','decline','claim','payment','reject_claim','reverse_payment','release','received','cancel','request_return','escalate','approve_return','reject_return','reduce_price','refund')) NOT VALID;
ALTER TABLE app.consumer_events ADD CONSTRAINT consumer_events_money_check CHECK(action NOT IN ('payment','refund','claim','reduce_price','reverse_payment') OR amount_kobo>0) NOT VALID;
ALTER TABLE app.settlement_registrations ADD CONSTRAINT settlement_registrations_id_organization_key UNIQUE(id,organization_id);
ALTER TABLE app.consumer_settings ADD CONSTRAINT consumer_settings_registration_organization_fkey FOREIGN KEY(registration_id,organization_id) REFERENCES app.settlement_registrations(id,organization_id) NOT VALID;
-- +goose StatementBegin
CREATE FUNCTION app.guard_consumer_sale_step() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
DECLARE me uuid:=app.current_user_id(); admin boolean; seller boolean; buyer boolean;
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF TG_OP='INSERT' THEN
  IF NEW.state<>'offered' OR NEW.buyer_user_id IS NOT NULL OR NEW.accepted_at IS NOT NULL OR NEW.released_at IS NOT NULL OR NEW.received_at IS NOT NULL OR NEW.case_state<>'' OR NEW.version<>1 THEN RAISE EXCEPTION 'a consumer sale must start as an offer' USING ERRCODE='42501'; END IF;
  RETURN NEW;
 END IF;
 IF to_jsonb(NEW)=to_jsonb(OLD) THEN RETURN NEW; END IF;
 admin:=app.has_admin_role(me,ARRAY['platform_owner']);
 seller:=admin OR app.consumer_seller_role(OLD.organization_id,ARRAY['owner','administrator','finance','collections','sales']);
 buyer:=OLD.buyer_user_id=me OR (OLD.buyer_user_id IS NULL AND app.consumer_contact_matches(OLD.target_type,OLD.target_value));
 IF NEW.version<>OLD.version+1 THEN RAISE EXCEPTION 'this purchase changed; refresh it before continuing' USING ERRCODE='40001'; END IF;
 IF OLD.accepted_at IS NOT NULL AND NEW.accepted_at IS DISTINCT FROM OLD.accepted_at THEN RAISE EXCEPTION 'Consumer acceptance is immutable' USING ERRCODE='42501'; END IF;
 IF NEW.buyer_user_id IS DISTINCT FROM OLD.buyer_user_id AND NEW.accepted_at IS NULL THEN RAISE EXCEPTION 'Customer acceptance required' USING ERRCODE='42501'; END IF;
 IF OLD.released_at IS NOT NULL AND NEW.released_at IS DISTINCT FROM OLD.released_at OR OLD.received_at IS NOT NULL AND NEW.received_at IS DISTINCT FROM OLD.received_at THEN RAISE EXCEPTION 'delivery evidence is immutable' USING ERRCODE='42501'; END IF;
 IF NEW.released_at IS NOT NULL AND OLD.released_at IS NULL AND (OLD.state<>'active' OR OLD.accepted_at IS NULL) THEN RAISE EXCEPTION 'delivery needs an accepted, active purchase' USING ERRCODE='42501'; END IF;
 IF NEW.received_at IS NOT NULL AND OLD.received_at IS NULL AND (OLD.released_at IS NULL OR OLD.state='cancelled') THEN RAISE EXCEPTION 'receipt needs a recorded delivery' USING ERRCODE='42501'; END IF;
 IF NEW.state<>OLD.state THEN
  IF NOT ((OLD.state='offered' AND NEW.state='active' AND NEW.accepted_at IS NOT NULL AND COALESCE(buyer,false))
   OR (OLD.state='offered' AND NEW.state='cancelled' AND (COALESCE(buyer,false) OR seller))
   OR (OLD.state='active' AND NEW.state='completed' AND NEW.received_at IS NOT NULL AND NEW.case_state NOT IN ('requested','escalated'))
   OR (OLD.state='completed' AND NEW.state='active' AND seller)
   OR (OLD.state IN ('active','completed') AND NEW.state='cancelled' AND NEW.case_state='approved'
    AND ((OLD.released_at IS NULL AND (COALESCE(buyer,false) OR seller)) OR (OLD.case_state='requested' AND seller) OR (OLD.case_state='escalated' AND admin))))
  THEN RAISE EXCEPTION 'invalid consumer sale step' USING ERRCODE='42501'; END IF;
 END IF;
 IF NEW.case_state<>OLD.case_state THEN
  IF NOT ((NEW.case_state='requested' AND OLD.case_state NOT IN ('requested','escalated') AND OLD.released_at IS NOT NULL AND OLD.state<>'cancelled' AND COALESCE(buyer,false))
   OR (NEW.case_state='escalated' AND OLD.case_state='rejected' AND COALESCE(buyer,false))
   OR (NEW.case_state='rejected' AND ((OLD.case_state='requested' AND seller) OR (OLD.case_state='escalated' AND admin)))
   OR (NEW.case_state='approved' AND NEW.state='cancelled'))
  THEN RAISE EXCEPTION 'invalid consumer return decision' USING ERRCODE='42501'; END IF;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER consumer_sale_step BEFORE INSERT OR UPDATE ON app.consumer_sales FOR EACH ROW EXECUTE FUNCTION app.guard_consumer_sale_step();

CREATE FUNCTION app.guard_consumer_settings_author() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
BEGIN
 IF current_user IN ('kredit_app','kredit_worker') AND NEW.updated_by IS DISTINCT FROM app.current_user_id() THEN RAISE EXCEPTION 'receiving account changes are recorded against the person making them' USING ERRCODE='42501'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER consumer_settings_author BEFORE INSERT OR UPDATE ON app.consumer_settings FOR EACH ROW EXECUTE FUNCTION app.guard_consumer_settings_author();

-- A suspended or closed retailer cannot make or accept offers.
CREATE OR REPLACE FUNCTION app.consumer_retailer_ready(org uuid) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app AS $$
DECLARE ready boolean;
BEGIN
 -- Serialize exceptional restrictions with setup, offers and acceptance.
 PERFORM pg_advisory_xact_lock(hashtextextended('consumer-eligibility:'||org::text,0));
 PERFORM 1 FROM app.organizations WHERE id=org AND status NOT IN ('suspended','closed') FOR SHARE;
 IF NOT FOUND THEN RETURN false; END IF;
 IF EXISTS(SELECT 1 FROM app.consumer_restrictions WHERE organization_id=org AND blocked) THEN RETURN false; END IF;
 SELECT p.readiness_state='pilot_ready' AND p.kyb_state='approved'
 AND (p.kyb_expires_at IS NULL OR p.kyb_expires_at>now()) AND p.settlement_state='verified' AND p.billing_state='configured'
 AND r.state='REGISTERED' AND r.provider=p.settlement_provider AND r.result->>'provider_reference'=p.settlement_provider_reference
 AND r.account_last4=right(c.account_number,4) AND r.result->>'account_name'=c.account_name
 INTO ready FROM app.consumer_settings c JOIN app.supplier_onboarding_profiles p USING(organization_id)
 JOIN app.settlement_registrations r ON r.id=c.registration_id AND r.organization_id=org
 WHERE c.organization_id=org FOR SHARE OF c,p,r;
 RETURN COALESCE(ready,false);
END $$;

-- An agent enrols active with the programme's starting limit. A changed
-- receiving account always restarts the payout waiting period.
CREATE OR REPLACE FUNCTION app.guard_dsa_agent() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
DECLARE runtime boolean:=current_user IN ('kredit_app','kredit_worker');
BEGIN
 IF TG_OP='INSERT' THEN
  IF runtime AND NOT app.has_admin_role(app.current_user_id(),ARRAY['platform_owner']) AND (NEW.status<>'active' OR NEW.version<>1 OR NEW.onboarding_limit>COALESCE((SELECT initial_limit FROM app.dsa_program WHERE id=1),0)) THEN RAISE EXCEPTION 'Super Admin required for agent status and limits' USING ERRCODE='42501'; END IF;
  IF runtime THEN NEW.created_at:=now();NEW.terms_accepted_at:=now();NEW.bank_updated_at:=now(); END IF;
  RETURN NEW;
 END IF;
 IF NEW.user_id<>OLD.user_id OR NEW.code<>OLD.code OR NEW.created_at<>OLD.created_at OR NEW.terms_version<>OLD.terms_version OR NEW.terms_accepted_at<>OLD.terms_accepted_at THEN RAISE EXCEPTION 'Agent identity and enrolment terms are immutable'; END IF;
 IF (NEW.status<>OLD.status OR NEW.onboarding_limit<>OLD.onboarding_limit) AND runtime AND NOT app.has_admin_role(app.current_user_id(),ARRAY['platform_owner']) THEN RAISE EXCEPTION 'Super Admin required for agent status and limits'; END IF;
 IF runtime THEN
  IF (NEW.bank_name,NEW.account_name,NEW.account_number) IS DISTINCT FROM (OLD.bank_name,OLD.account_name,OLD.account_number) THEN NEW.bank_updated_at:=now();
  ELSIF NEW.bank_updated_at<OLD.bank_updated_at THEN NEW.bank_updated_at:=OLD.bank_updated_at; END IF;
 END IF;
 RETURN NEW;
END $$;
DROP TRIGGER dsa_agent_guard ON app.dsa_agents;
CREATE TRIGGER dsa_agent_guard BEFORE INSERT OR UPDATE ON app.dsa_agents FOR EACH ROW EXECUTE FUNCTION app.guard_dsa_agent();

-- The update rule for platform roles checked only the new role. An access
-- administrator could therefore turn an owner's row into a lesser one.
CREATE FUNCTION app.guard_platform_role() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF NEW.user_id IS DISTINCT FROM OLD.user_id OR NEW.role IS DISTINCT FROM OLD.role THEN RAISE EXCEPTION 'a platform role is granted to one person and cannot be moved' USING ERRCODE='42501'; END IF;
 IF NOT app.has_admin_role(app.current_user_id(),CASE WHEN OLD.role='platform_owner' THEN ARRAY['platform_owner'] WHEN OLD.role IN ('platform_admin','access_administrator') THEN ARRAY['platform_owner','platform_admin'] ELSE ARRAY['platform_owner','platform_admin','access_administrator'] END) THEN RAISE EXCEPTION 'higher platform authority is required' USING ERRCODE='42501'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER platform_role_authority BEFORE UPDATE ON app.platform_role_assignments FOR EACH ROW EXECUTE FUNCTION app.guard_platform_role();
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Workflow authority guards require forward recovery'; END $$;
-- +goose StatementEnd
