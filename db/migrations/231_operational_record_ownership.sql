-- +goose Up
-- These tables were readable and writable by every request the application
-- served. Each now follows the work that uses it: background work, current
-- platform staff, or the person a record describes. Worker access sits inside
-- the same rule as staff access so no separate blanket rule widens it.

-- Provider events: background work processes them, administrators retry them.
DROP POLICY provider_webhook_runtime_access ON app.provider_webhook_inbox;
CREATE POLICY provider_webhook_read ON app.provider_webhook_inbox FOR SELECT
 USING(current_user='kredit_worker' OR app.is_platform_staff(app.current_user_id()));
CREATE POLICY provider_webhook_receive ON app.provider_webhook_inbox FOR INSERT WITH CHECK(current_user='kredit_worker');
CREATE POLICY provider_webhook_update ON app.provider_webhook_inbox FOR UPDATE
 USING(current_user='kredit_worker' OR app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin']));

DROP POLICY dead_letter_runtime_access ON app.job_dead_letters;
CREATE POLICY dead_letter_read ON app.job_dead_letters FOR SELECT
 USING(current_user='kredit_worker' OR app.is_platform_staff(app.current_user_id()));
CREATE POLICY dead_letter_record ON app.job_dead_letters FOR INSERT WITH CHECK(current_user='kredit_worker');
CREATE POLICY dead_letter_update ON app.job_dead_letters FOR UPDATE USING(current_user='kredit_worker');

-- Usage events: anyone's request may add one, staff read them all, and a person
-- reads the ones about themselves.
DROP POLICY analytics_runtime_access ON app.analytics_events;
DROP POLICY analytics_support_access ON app.analytics_events;
DROP POLICY analytics_worker_access ON app.analytics_events;
CREATE POLICY analytics_read ON app.analytics_events FOR SELECT
 USING(current_user='kredit_worker' OR subject_id_hash=encode(sha256(convert_to(app.current_user_id()::text,'UTF8')),'hex')
  OR app.is_platform_staff(app.current_user_id()));
CREATE POLICY analytics_record ON app.analytics_events FOR INSERT WITH CHECK(current_user IN ('kredit_app','kredit_worker'));

-- Incoming chat messages arrive before anyone is identified.
DROP POLICY messaging_runtime_access ON app.messaging_events;
DROP POLICY messaging_support_access ON app.messaging_events;
DROP POLICY messaging_worker_access ON app.messaging_events;
CREATE POLICY messaging_provider_only ON app.messaging_events
 USING(current_user='kredit_worker' OR app.current_user_id() IS NULL);

-- Suspensions and holds are staff decisions and are not disclosed.
DROP POLICY platform_suspensions_runtime ON app.platform_suspensions;
CREATE POLICY platform_suspension_staff ON app.platform_suspensions
 USING(app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin']));
DROP POLICY risk_holds_runtime ON app.risk_holds;
CREATE POLICY risk_hold_staff ON app.risk_holds
 USING(app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer']));

-- A hold must stop a sale or a debit whoever is asking, so the check answers
-- yes or no without showing the hold.
CREATE FUNCTION app.risk_hold_active(p_target_type text,p_target_id uuid,p_scope text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
 SELECT EXISTS(SELECT 1 FROM app.risk_holds WHERE target_type=p_target_type AND target_id=p_target_id
  AND lifted_at IS NULL AND expires_at>now() AND scope IN (p_scope,'all_sensitive'))
$$;
REVOKE ALL ON FUNCTION app.risk_hold_active(text,uuid,text) FROM PUBLIC;

DROP POLICY reconciliation_cases_runtime ON app.reconciliation_cases;
CREATE POLICY reconciliation_case_read ON app.reconciliation_cases FOR SELECT USING(app.is_platform_staff(app.current_user_id()));
CREATE POLICY reconciliation_case_open ON app.reconciliation_cases FOR INSERT WITH CHECK(requested_by=app.current_user_id()
 AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','finance_operator']));

DROP POLICY financial_review_cases_runtime ON app.financial_review_cases;
CREATE POLICY financial_review_read ON app.financial_review_cases FOR SELECT
 USING(current_user='kredit_worker' OR app.is_platform_staff(app.current_user_id()));
CREATE POLICY financial_review_detect ON app.financial_review_cases FOR INSERT WITH CHECK(current_user='kredit_worker');
CREATE POLICY financial_review_decide ON app.financial_review_cases FOR UPDATE
 USING(current_user='kredit_worker' OR app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin']));
DROP POLICY financial_review_events_runtime ON app.financial_review_events;
CREATE POLICY financial_review_event_read ON app.financial_review_events FOR SELECT
 USING(current_user='kredit_worker' OR app.is_platform_staff(app.current_user_id()));
CREATE POLICY financial_review_event_write ON app.financial_review_events FOR INSERT
 WITH CHECK(CASE WHEN current_user='kredit_worker' THEN true ELSE actor_id=app.current_user_id()
  AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin']) END);

-- Delivery proof belongs to the notice it proves.
DROP POLICY notification_receipts_runtime ON app.notification_delivery_receipts;
CREATE POLICY notification_receipt_recipient ON app.notification_delivery_receipts
 USING(EXISTS(SELECT 1 FROM app.notifications n WHERE n.id=notification_id AND n.recipient_id=app.current_user_id()));

-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_app') THEN GRANT EXECUTE ON FUNCTION app.risk_hold_active(text,uuid,text) TO kredit_app; END IF;
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_worker') THEN GRANT EXECUTE ON FUNCTION app.risk_hold_active(text,uuid,text) TO kredit_worker; END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Operational record ownership requires forward recovery'; END $$;
-- +goose StatementEnd
