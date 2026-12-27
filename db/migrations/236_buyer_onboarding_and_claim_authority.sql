-- +goose Up
-- A business refused at verification stays refused. Only its waiting bank check
-- expires, so the owner is still told about the refusal.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.reconcile_supplier_onboarding(p_now timestamptz) RETURNS TABLE(organization_id uuid)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
    WITH clock AS (SELECT LEAST(p_now,now()) AS at), updated AS (
        UPDATE app.supplier_onboarding_profiles p
        SET kyb_state = CASE WHEN p.kyb_state = 'approved' AND p.kyb_expires_at <= clock.at THEN 'expired' ELSE p.kyb_state END,
            settlement_state = CASE WHEN p.settlement_state IN ('pending_verification','provider_review') AND p.settlement_changed_at <= clock.at - INTERVAL '72 hours' THEN 'expired' ELSE p.settlement_state END,
            readiness_state = CASE WHEN 'rejected' IN (p.kyb_state,p.settlement_state,p.billing_state) THEN 'rejected' ELSE 'expired' END,
            readiness_changed_at = clock.at,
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
-- +goose StatementEnd

-- Customer reminders are read in pages. The first page starts after NULL.
DROP FUNCTION app.consumer_reminder_work();
-- +goose StatementBegin
CREATE FUNCTION app.consumer_reminder_work(p_after uuid,p_limit integer) RETURNS TABLE(sale_id uuid,organization_id uuid,buyer_user_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
 SELECT s.id,s.organization_id,s.buyer_user_id FROM app.consumer_sales s
 WHERE s.state='active' AND s.accepted_at IS NOT NULL AND s.case_state NOT IN ('requested','escalated') AND (p_after IS NULL OR s.id>p_after)
 ORDER BY s.id LIMIT LEAST(GREATEST(p_limit,1),500)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.consumer_reminder_work(uuid,integer) FROM PUBLIC;

-- A payment report is decided once, by a current owner of the seller business
-- who signs the decision in their own name.
-- +goose StatementBegin
CREATE FUNCTION app.guard_payment_claim_decision() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog,app,pg_temp AS $$
BEGIN
 IF current_user<>'kredit_app' THEN RETURN NEW; END IF;
 IF OLD.state<>'pending' OR NEW.state NOT IN ('confirmed','rejected') OR NEW.reviewed_by IS DISTINCT FROM app.current_user_id()
  OR NOT EXISTS(SELECT 1 FROM app.memberships m WHERE m.organization_id=OLD.supplier_organization_id AND m.user_id=app.current_user_id() AND m.role='owner' AND m.status='active') THEN
  RAISE EXCEPTION 'current financial authority is required to decide a payment report' USING ERRCODE='42501';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.guard_payment_claim_decision() FROM PUBLIC;
CREATE TRIGGER payment_claim_decision_guard BEFORE UPDATE ON app.payment_claims FOR EACH ROW EXECUTE FUNCTION app.guard_payment_claim_decision();

-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_worker') THEN
  GRANT EXECUTE ON FUNCTION app.consumer_reminder_work(uuid,integer) TO kredit_worker;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Claim and onboarding authority requires forward recovery'; END $$;
-- +goose StatementEnd
