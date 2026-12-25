-- +goose Up
-- Policies on these tables existed but had no effect, because row-level
-- security was never enabled. Access follows the parent record's own policies.
CREATE POLICY acceptance_request_access ON app.agreement_acceptances USING(credit_request_id IN (SELECT id FROM app.credit_requests));
CREATE POLICY release_request_access ON app.goods_releases USING(credit_request_id IN (SELECT id FROM app.credit_requests));
CREATE POLICY receipt_request_access ON app.receipt_confirmations USING(credit_request_id IN (SELECT id FROM app.credit_requests));
CREATE POLICY mandate_request_access ON app.mandates USING(credit_request_id IN (SELECT id FROM app.credit_requests));
CREATE POLICY receipt_dispute_access ON app.drawdown_receipt_disputes USING(drawdown_id IN (SELECT id FROM app.drawdowns));
ALTER TABLE app.agreement_acceptances ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.goods_releases ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.receipt_confirmations ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.mandates ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.drawdown_receipt_disputes ENABLE ROW LEVEL SECURITY;

-- Only a signed-in access manager can change administrator roles, and only the
-- owner can change the owner role. Background work never can.
DROP POLICY platform_role_runtime_access ON app.platform_role_assignments;
CREATE POLICY platform_role_read ON app.platform_role_assignments FOR SELECT USING(current_user IN ('kredit_app','kredit_worker'));
CREATE POLICY platform_role_insert ON app.platform_role_assignments FOR INSERT WITH CHECK(current_user='kredit_app' AND
 app.has_admin_role(app.current_user_id(),CASE WHEN role='platform_owner' THEN ARRAY['platform_owner'] WHEN role IN ('platform_admin','access_administrator') THEN ARRAY['platform_owner','platform_admin'] ELSE ARRAY['platform_owner','platform_admin','access_administrator'] END));
CREATE POLICY platform_role_update ON app.platform_role_assignments FOR UPDATE USING(current_user='kredit_app' AND
 app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','access_administrator'])) WITH CHECK(current_user='kredit_app' AND
 app.has_admin_role(app.current_user_id(),CASE WHEN role='platform_owner' THEN ARRAY['platform_owner'] WHEN role IN ('platform_admin','access_administrator') THEN ARRAY['platform_owner','platform_admin'] ELSE ARRAY['platform_owner','platform_admin','access_administrator'] END));

-- Off-host archives are encrypted before upload from now on.
ALTER TABLE app.backup_runs DROP CONSTRAINT backup_runs_archive_check;
ALTER TABLE app.backup_runs ADD CONSTRAINT backup_runs_archive_check CHECK(archive ~ '^kredit-[0-9]{8}T[0-9]{6}Z\.dump\.gz(\.age)?$');

-- A receipt number belongs to one retailer. A payment that was reversed no
-- longer holds its number.
DROP INDEX app.consumer_receipt_reference;
ALTER TABLE app.consumer_events DROP CONSTRAINT consumer_events_sale_id_action_reference_key;
CREATE UNIQUE INDEX consumer_event_once ON app.consumer_events(sale_id,action,reference) WHERE action NOT IN ('payment','refund');
CREATE INDEX consumer_receipt_lookup ON app.consumer_events(reference) WHERE action IN ('payment','refund');
-- +goose StatementBegin
CREATE FUNCTION app.consumer_receipt_once() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app AS $$
DECLARE org uuid;
BEGIN
 IF NEW.reference='' THEN RETURN NEW; END IF;
 SELECT organization_id INTO org FROM app.consumer_sales WHERE id=NEW.sale_id;
 PERFORM pg_advisory_xact_lock(hashtextextended(org::text||':'||NEW.reference,149));
 IF EXISTS(SELECT 1 FROM app.consumer_events e JOIN app.consumer_sales s ON s.id=e.sale_id
  WHERE e.reference=NEW.reference AND e.action IN ('payment','refund') AND s.organization_id=org
  AND NOT EXISTS(SELECT 1 FROM app.consumer_events r WHERE r.related_id=e.id AND r.action='reverse_payment')) THEN
  RAISE EXCEPTION 'receipt reference is already recorded' USING ERRCODE='23505';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER consumer_receipt_once BEFORE INSERT ON app.consumer_events FOR EACH ROW WHEN (NEW.action IN ('payment','refund')) EXECUTE FUNCTION app.consumer_receipt_once();

-- References that a supplier types are not provider evidence and must not block
-- another supplier. The same reference on one debt still needs confirmation.
DROP INDEX app.payments_provider_reference_idx;
CREATE UNIQUE INDEX payments_provider_reference_idx ON app.payments(provider,provider_reference) WHERE provider_reference IS NOT NULL AND source_type IN ('kredit_collection','integrated_voluntary');

-- +goose StatementBegin
-- Links a message submission to its notification without opening other people's
-- notifications to the sending service.
CREATE FUNCTION app.notification_for_submission(p_channel text,p_event text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT id FROM app.notifications WHERE channel=p_channel AND event_reference=p_event LIMIT 1
$$;

-- Contact details of the people an operations command affects, for the operator
-- who may run such commands.
CREATE FUNCTION app.operations_notice_recipients(p_type text,p_target uuid) RETURNS TABLE(id text,email text,phone text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 WITH people AS (
  SELECT u.id FROM app.users u WHERE p_type IN ('user','buyer') AND u.id=p_target
  UNION SELECT m.user_id FROM app.memberships m WHERE p_type IN ('organization','supplier') AND m.organization_id=p_target AND m.role IN ('owner','administrator') AND m.status='active'
  UNION SELECT c.buyer_user_id FROM app.collection_attempts a JOIN app.obligations o ON o.id=a.obligation_id JOIN app.credit_requests c ON c.id=o.credit_request_id WHERE p_type='collection' AND a.id=p_target
  UNION SELECT m.user_id FROM app.collection_attempts a JOIN app.obligations o ON o.id=a.obligation_id JOIN app.memberships m ON m.organization_id=o.supplier_organization_id AND m.role IN ('owner','administrator') AND m.status='active' WHERE p_type='collection' AND a.id=p_target
 ) SELECT u.id::text,COALESCE(u.normalized_email,''),COALESCE(u.normalized_phone,'') FROM people p JOIN app.users u ON u.id=p.id
 WHERE EXISTS(SELECT 1 FROM app.platform_role_assignments r JOIN app.users a ON a.id=r.user_id WHERE r.user_id=app.current_user_id() AND r.revoked_at IS NULL AND (r.expires_at IS NULL OR r.expires_at>now()) AND a.status='active')
$$;

-- Personal exports are readable for seven days and then erased. The hash and
-- the request history stay as evidence that the export was made.
CREATE FUNCTION app.purge_expired_private_data() RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 WITH exports AS (UPDATE app.privacy_exports SET payload='{}'::jsonb WHERE expires_at<=now() AND payload<>'{}'::jsonb RETURNING 1),
 codes AS (DELETE FROM app.otp_challenges WHERE expires_at<now()-interval '1 day' RETURNING 1)
 SELECT (SELECT count(*) FROM exports)+(SELECT count(*) FROM codes)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.consumer_receipt_once(),app.notification_for_submission(text,text),app.operations_notice_recipients(text,uuid),app.purge_expired_private_data() FROM PUBLIC;

-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_app') THEN
  GRANT EXECUTE ON FUNCTION app.notification_for_submission(text,text),app.operations_notice_recipients(text,uuid) TO kredit_app;
 END IF;
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_worker') THEN
  GRANT EXECUTE ON FUNCTION app.notification_for_submission(text,text),app.purge_expired_private_data() TO kredit_worker;
  REVOKE INSERT,UPDATE,DELETE ON app.platform_role_assignments,app.legal_holds,app.risk_holds,app.platform_suspensions FROM kredit_worker;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Access boundaries require forward recovery'; END $$;
-- +goose StatementEnd
