-- +goose Up
-- One rule used to cover reading and changing people, so a colleague who could
-- see an account could also change it, while the administrators who suspend
-- accounts could not see it at all. Reading keeps its old reach. Changing needs
-- the person or a current administrator.
DROP POLICY users_context_isolation ON app.users;
CREATE POLICY users_context_read ON app.users FOR SELECT USING(id=app.current_user_id() OR EXISTS(
 SELECT 1 FROM app.memberships membership WHERE membership.user_id=users.id
 AND membership.organization_id=app.current_organization_id() AND membership.status IN ('invited','active','suspended')));
CREATE POLICY users_staff_read ON app.users FOR SELECT
 USING((SELECT app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer'])));
CREATE POLICY users_self_update ON app.users FOR UPDATE USING(id=app.current_user_id());
CREATE POLICY users_staff_update ON app.users FOR UPDATE
 USING((SELECT app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin'])));

-- +goose StatementBegin
CREATE FUNCTION app.guard_user_change() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app,pg_temp AS $$
DECLARE actor uuid:=app.current_user_id();
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF ROW(NEW.id,NEW.created_at) IS DISTINCT FROM ROW(OLD.id,OLD.created_at) THEN
  RAISE EXCEPTION 'account identity is immutable' USING ERRCODE='42501';
 END IF;
 IF ROW(NEW.status,NEW.version) IS DISTINCT FROM ROW(OLD.status,OLD.version)
  AND (actor IS NOT DISTINCT FROM OLD.id OR NOT app.has_admin_role(actor,ARRAY['platform_owner','platform_admin'])) THEN
  RAISE EXCEPTION 'another administrator must change account access' USING ERRCODE='42501';
 END IF;
 IF ROW(NEW.normalized_email,NEW.normalized_phone,NEW.display_name,NEW.last_authenticated_at)
  IS DISTINCT FROM ROW(OLD.normalized_email,OLD.normalized_phone,OLD.display_name,OLD.last_authenticated_at)
  AND actor IS DISTINCT FROM OLD.id THEN
  RAISE EXCEPTION 'only the account holder can change contact details' USING ERRCODE='42501';
 END IF;
 RETURN NEW;
END $$;

-- An administrator cannot see another person's sessions, so ending them is part
-- of losing access rather than a second statement that can change nothing.
CREATE FUNCTION app.end_sessions_after_access_loss() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
BEGIN
 UPDATE app.sessions SET revoked_at=now() WHERE user_id=NEW.id AND revoked_at IS NULL;
 RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.guard_user_change(),app.end_sessions_after_access_loss() FROM PUBLIC;
CREATE TRIGGER user_change_guard BEFORE UPDATE ON app.users FOR EACH ROW EXECUTE FUNCTION app.guard_user_change();
CREATE TRIGGER user_access_loss AFTER UPDATE OF status ON app.users FOR EACH ROW
 WHEN (OLD.status='active' AND NEW.status<>'active') EXECUTE FUNCTION app.end_sessions_after_access_loss();

-- The same administrators suspend and restore businesses and act on debits.
CREATE POLICY organizations_staff_read ON app.organizations FOR SELECT
 USING((SELECT app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer'])));
CREATE POLICY organizations_staff_update ON app.organizations FOR UPDATE
 USING((SELECT app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin'])));
CREATE POLICY collection_attempt_staff_read ON app.collection_attempts FOR SELECT
 USING((SELECT app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','finance_operator'])));

-- Seller verification history is evidence.
-- +goose StatementBegin
CREATE FUNCTION app.guard_onboarding_revision() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app,pg_temp AS $$
BEGIN
 -- Removing a whole business still removes its history with it.
 IF TG_OP='DELETE' AND current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN OLD; END IF;
 RAISE EXCEPTION 'seller verification history is append-only' USING ERRCODE='42501';
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.guard_onboarding_revision() FROM PUBLIC;
CREATE TRIGGER onboarding_revision_guard BEFORE UPDATE OR DELETE ON app.supplier_onboarding_revisions
 FOR EACH ROW EXECUTE FUNCTION app.guard_onboarding_revision();

-- Expiry follows the database clock, and only background work runs it.
CREATE OR REPLACE FUNCTION app.reconcile_supplier_onboarding(p_now timestamptz) RETURNS TABLE(organization_id uuid)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
    WITH clock AS (SELECT LEAST(p_now,now()) AS at), updated AS (
        UPDATE app.supplier_onboarding_profiles p
        SET kyb_state = CASE WHEN p.kyb_state = 'approved' AND p.kyb_expires_at <= clock.at THEN 'expired' ELSE p.kyb_state END,
            settlement_state = CASE WHEN p.settlement_state IN ('pending_verification','provider_review') AND p.settlement_changed_at <= clock.at - INTERVAL '72 hours' THEN 'expired' ELSE p.settlement_state END,
            readiness_state = 'expired', readiness_changed_at = clock.at,
            version = p.version + 1, updated_at = clock.at
        FROM clock
        WHERE (p.kyb_state = 'approved' AND p.kyb_expires_at <= clock.at)
           OR (p.settlement_state IN ('pending_verification','provider_review') AND p.settlement_changed_at <= clock.at - INTERVAL '72 hours')
        RETURNING p.*
    ), revisions AS (
        INSERT INTO app.supplier_onboarding_revisions
            (id, organization_id, profile_version, change_type, actor_reference, snapshot)
        SELECT pg_catalog.gen_random_uuid(), u.organization_id, u.version, 'requirements.reconciled', 'system:onboarding-reconciliation', to_jsonb(u)
        FROM updated u
        RETURNING supplier_onboarding_revisions.organization_id
    ), outboxed AS (
        INSERT INTO app.outbox_events (aggregate_type, aggregate_id, event_type, payload, idempotency_key)
        SELECT 'supplier_onboarding', u.organization_id::text, 'SupplierOnboardingRequirementExpired',
               jsonb_build_object('organization_id', u.organization_id, 'readiness_state', u.readiness_state, 'kyb_state', u.kyb_state, 'settlement_state', u.settlement_state),
               'supplier-onboarding:' || u.organization_id::text || ':expired:' || u.version::text
        FROM updated u
        ON CONFLICT (idempotency_key) DO NOTHING
        RETURNING aggregate_id
    )
    SELECT revisions.organization_id FROM revisions
$$;
REVOKE ALL ON FUNCTION app.reconcile_supplier_onboarding(timestamptz) FROM PUBLIC;

-- A session is kept alive only by its own signed-in person and never ahead of
-- the database clock.
CREATE OR REPLACE FUNCTION app.touch_session(p_session_id uuid,p_seen_at timestamptz) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
    UPDATE app.sessions
    SET last_seen_at = LEAST(p_seen_at, now() + interval '1 minute')
    WHERE id = p_session_id AND user_id = app.current_user_id() AND revoked_at IS NULL
      AND last_seen_at < LEAST(p_seen_at, now() + interval '1 minute')
$$;

-- A person who asks for a correction cannot also decide it, and a decided
-- request cannot be reopened or reworded.
DROP POLICY correction_org_access ON app.correction_requests;
DROP POLICY correction_requester_access ON app.correction_requests;
CREATE POLICY correction_read ON app.correction_requests FOR SELECT
 USING(organization_id=app.current_organization_id() OR requested_by=app.current_user_id());
CREATE POLICY correction_open ON app.correction_requests FOR INSERT
 WITH CHECK(requested_by=app.current_user_id() AND state='OPEN');
CREATE POLICY correction_review ON app.correction_requests FOR UPDATE
 USING(organization_id=app.current_organization_id() AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer']))
 WITH CHECK(requested_by<>app.current_user_id());
DROP POLICY correction_decision_org_access ON app.correction_decisions;
DROP POLICY correction_decision_requester_read ON app.correction_decisions;
CREATE POLICY correction_decision_read ON app.correction_decisions FOR SELECT USING(EXISTS(
 SELECT 1 FROM app.correction_requests r WHERE r.id=request_id
 AND (r.organization_id=app.current_organization_id() OR r.requested_by=app.current_user_id())));
CREATE POLICY correction_decision_write ON app.correction_decisions FOR INSERT WITH CHECK(
 reviewer_id=app.current_user_id() AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer'])
 AND EXISTS(SELECT 1 FROM app.correction_requests r WHERE r.id=request_id AND r.organization_id=app.current_organization_id()
  AND r.requested_by<>app.current_user_id() AND r.state=outcome));
-- +goose StatementBegin
CREATE FUNCTION app.guard_correction_change() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app,pg_temp AS $$
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF ROW(NEW.id,NEW.organization_id,NEW.subject_type,NEW.subject_id,NEW.source_event_id,NEW.requested_by,NEW.reason,NEW.evidence,NEW.created_at)
  IS DISTINCT FROM ROW(OLD.id,OLD.organization_id,OLD.subject_type,OLD.subject_id,OLD.source_event_id,OLD.requested_by,OLD.reason,OLD.evidence,OLD.created_at) THEN
  RAISE EXCEPTION 'a correction request cannot be reworded' USING ERRCODE='42501';
 END IF;
 IF NEW.state<>OLD.state AND NOT (
  (OLD.state='OPEN' AND NEW.state IN ('UNDER_REVIEW','APPROVED','REJECTED')) OR
  (OLD.state='UNDER_REVIEW' AND NEW.state IN ('APPROVED','REJECTED'))) THEN
  RAISE EXCEPTION 'a decided correction request cannot be reopened' USING ERRCODE='42501';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.guard_correction_change() FROM PUBLIC;
CREATE TRIGGER correction_change_guard BEFORE UPDATE ON app.correction_requests FOR EACH ROW EXECUTE FUNCTION app.guard_correction_change();

-- Contact details of the people a command affects go only to the roles that can
-- issue such a command.
CREATE OR REPLACE FUNCTION app.operations_notice_recipients(p_type text,p_target uuid) RETURNS TABLE(id text,email text,phone text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
 WITH people AS (
  SELECT u.id FROM app.users u WHERE p_type IN ('user','buyer') AND u.id=p_target
  UNION SELECT m.user_id FROM app.memberships m WHERE p_type IN ('organization','supplier') AND m.organization_id=p_target AND m.role IN ('owner','administrator') AND m.status='active'
  UNION SELECT c.buyer_user_id FROM app.collection_attempts a JOIN app.obligations o ON o.id=a.obligation_id JOIN app.credit_requests c ON c.id=o.credit_request_id WHERE p_type='collection' AND a.id=p_target
  UNION SELECT m.user_id FROM app.collection_attempts a JOIN app.obligations o ON o.id=a.obligation_id JOIN app.memberships m ON m.organization_id=o.supplier_organization_id AND m.role IN ('owner','administrator') AND m.status='active' WHERE p_type='collection' AND a.id=p_target
 ) SELECT u.id::text,COALESCE(u.normalized_email,''),COALESCE(u.normalized_phone,'') FROM people p JOIN app.users u ON u.id=p.id
 WHERE app.has_admin_role(app.current_user_id(),CASE
  WHEN p_type='collection' THEN ARRAY['platform_owner','platform_admin','finance_operator']
  ELSE ARRAY['platform_owner','platform_admin','compliance_reviewer'] END)
$$;

-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_app') THEN
  REVOKE UPDATE,DELETE,TRUNCATE ON app.supplier_onboarding_revisions FROM kredit_app;
  REVOKE ALL ON FUNCTION app.reconcile_supplier_onboarding(timestamptz) FROM kredit_app;
 END IF;
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_worker') THEN
  REVOKE UPDATE,DELETE,TRUNCATE ON app.supplier_onboarding_revisions FROM kredit_worker;
  GRANT EXECUTE ON FUNCTION app.reconcile_supplier_onboarding(timestamptz) TO kredit_worker;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Account and review authority requires forward recovery'; END $$;
-- +goose StatementEnd
