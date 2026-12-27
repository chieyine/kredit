-- +goose Up
-- Owner-rights functions answer for the person asking, not for whoever they
-- name. A business scope with no signed-in person is background work and keeps
-- its access. A named person must belong to that business or be current staff.
CREATE FUNCTION app.acting_for_business(p_organization uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
 SELECT app.current_user_id() IS NULL OR EXISTS(SELECT 1 FROM app.memberships m JOIN app.users u ON u.id=m.user_id
  WHERE m.organization_id=p_organization AND m.user_id=app.current_user_id() AND m.status='active' AND u.status='active')
 OR app.is_platform_staff(app.current_user_id())
$$;
REVOKE ALL ON FUNCTION app.acting_for_business(uuid) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.credit_snapshot_by_id(p_request_id text)
 RETURNS jsonb
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app', 'pg_temp'
 SET row_security TO 'off'
AS $function$
 SELECT aggregate FROM app.credit_aggregate_snapshots WHERE credit_request_id=p_request_id AND ((current_setting('role',true)='kredit_worker' OR (current_setting('role',true)='none' AND pg_has_role(session_user,'kredit_worker','member') AND NOT pg_has_role(session_user,'kredit_app','member'))) OR app.request_authority_current(credit_request_id::uuid)) AND
 ((supplier_organization_id=app.current_organization_id()::text AND app.acting_for_business(app.current_organization_id())) OR buyer_user_id=NULLIF(current_setting('app.current_user_id',true),'') OR app.purchase_request_read(credit_request_id::uuid));
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.credit_snapshot_by_obligation(p_obligation_id text)
 RETURNS TABLE(credit_request_id text, aggregate jsonb)
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app', 'pg_temp'
 SET row_security TO 'off'
AS $function$
 SELECT credit_request_id,aggregate FROM app.credit_aggregate_snapshots WHERE aggregate->'obligation'->>'id'=p_obligation_id AND ((current_setting('role',true)='kredit_worker' OR (current_setting('role',true)='none' AND pg_has_role(session_user,'kredit_worker','member') AND NOT pg_has_role(session_user,'kredit_app','member'))) OR app.request_authority_current(credit_request_id::uuid)) AND
 ((supplier_organization_id=app.current_organization_id()::text AND app.acting_for_business(app.current_organization_id())) OR buyer_user_id=NULLIF(current_setting('app.current_user_id',true),'') OR app.purchase_request_read(credit_request_id::uuid)) LIMIT 1;
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.supplier_customers(p_organization_id uuid)
 RETURNS TABLE(buyer_user_id uuid, buyer_business_id uuid, legal_name text, trading_name text, industry text, status text)
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app', 'pg_temp'
AS $function$
    SELECT b.owner_user_id, b.id, b.legal_name, b.trading_name, b.industry, b.status
    FROM app.trade_relationships r
    JOIN app.businesses b ON b.id = r.buyer_business_id
    WHERE r.supplier_organization_id = p_organization_id
      AND r.status IN ('active', 'paused')
      AND p_organization_id = app.current_organization_id()
      AND app.acting_for_business(p_organization_id)
    ORDER BY b.legal_name
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.trade_line_mandate(p_mandate_id uuid, p_buyer_user_id uuid, p_buyer_business_id uuid, p_supplier_organization_id uuid)
 RETURNS TABLE(id text, provider text, provider_mandate_id text, buyer_business_id text, buyer_user_id text, supplier_organization_id text, amount_ceiling_kobo bigint, state text, created_at timestamp with time zone)
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app', 'pg_temp'
 SET row_security TO 'off'
AS $function$
 SELECT m.id::text,m.provider,m.provider_mandate_id,m.buyer_subject_id::text,b.owner_user_id::text,m.supplier_organization_id::text,m.amount_ceiling_kobo,m.state,m.created_at FROM app.payment_mandates m JOIN app.businesses b ON b.id=m.buyer_subject_id WHERE m.id=p_mandate_id AND m.buyer_subject_type='business' AND m.buyer_subject_id=p_buyer_business_id AND b.owner_user_id=p_buyer_user_id AND m.supplier_organization_id=p_supplier_organization_id
 AND (b.owner_user_id=app.current_user_id() OR (p_supplier_organization_id=app.current_organization_id() AND app.acting_for_business(p_supplier_organization_id)))
 AND ((current_setting('role',true)='kredit_worker' OR (current_setting('role',true)='none' AND pg_has_role(session_user,'kredit_worker','member') AND NOT pg_has_role(session_user,'kredit_app','member'))) OR app.purchasing_authority_current(p_buyer_business_id,p_supplier_organization_id));
$function$;
-- +goose StatementEnd

-- A digest of someone's access changes when their access does, so it is given
-- only to that person.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.idempotency_authority_version(actor uuid)
 RETURNS text
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'app', 'pg_temp'
 SET row_security TO 'off'
AS $function$
 SELECT encode(sha256(convert_to(jsonb_build_object(
 'memberships',(SELECT jsonb_agg(jsonb_build_array(m.id,m.organization_id,m.user_id,m.role,m.status,o.status) ORDER BY m.id)
 FROM app.memberships m JOIN app.organizations o ON o.id=m.organization_id WHERE m.user_id=actor),
 'platform',(SELECT jsonb_agg(jsonb_build_array(a.id,a.role,a.revoked_at,a.expires_at IS NULL OR a.expires_at>statement_timestamp()) ORDER BY a.id)
 FROM app.platform_role_assignments a WHERE a.user_id=actor)
 )::text,'UTF8')),'hex') WHERE actor=app.current_user_id();
$function$;
-- +goose StatementEnd

-- Remaining bank permission, for the buyer who gave it. The general figure is
-- used only inside other owner functions.
CREATE FUNCTION app.own_mandate_unused_capacity(p_mandate uuid) RETURNS numeric
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
 SELECT app.mandate_unused_capacity(m.id) FROM app.payment_mandates m WHERE m.id=p_mandate AND (
  (m.buyer_subject_type='business' AND EXISTS(SELECT 1 FROM app.businesses b WHERE b.id=m.buyer_subject_id AND b.owner_user_id=app.current_user_id())) OR
  (m.buyer_subject_type='person' AND EXISTS(SELECT 1 FROM app.persons p WHERE p.id=m.buyer_subject_id AND p.user_id=app.current_user_id())))
$$;
REVOKE ALL ON FUNCTION app.own_mandate_unused_capacity(uuid) FROM PUBLIC;

-- A message is matched to its notice only on behalf of the notice's recipient.
CREATE OR REPLACE FUNCTION app.notification_for_submission(p_channel text,p_event text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
 SELECT id FROM app.notifications WHERE channel=p_channel AND event_reference=p_event AND recipient_id=app.current_user_id() LIMIT 1
$$;

-- A person's own fee-debit consents, without the bank references and links that
-- belong to the business they may have left.
CREATE FUNCTION app.own_fee_consents() RETURNS TABLE(id uuid,organization_id uuid,provider text,state text,ceiling_kobo bigint,starts_at timestamptz,ends_at timestamptz,consent_version text,created_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
 SELECT a.id,a.organization_id,a.provider,a.state,a.ceiling_kobo,a.starts_at,a.ends_at,a.consent_version,a.created_at
 FROM app.fee_authorizations a WHERE a.created_by=app.current_user_id()
$$;
REVOKE ALL ON FUNCTION app.own_fee_consents() FROM PUBLIC;
DROP POLICY fee_authorization_consent_read ON app.fee_authorizations;

-- Nothing calls these three, and they map any business to its buying profile.
REVOKE ALL ON FUNCTION app.organization_purchasing_profile(uuid),app.purchasing_profile_organization(uuid),app.can_purchase_organization(uuid,text,bigint) FROM PUBLIC;

-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_app') THEN
  REVOKE ALL ON FUNCTION app.organization_purchasing_profile(uuid),app.purchasing_profile_organization(uuid),app.can_purchase_organization(uuid,text,bigint),app.mandate_unused_capacity(uuid),app.fee_notice_scope(text,text,text) FROM kredit_app;
  GRANT EXECUTE ON FUNCTION app.acting_for_business(uuid),app.own_mandate_unused_capacity(uuid),app.own_fee_consents() TO kredit_app;
 END IF;
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_worker') THEN
  REVOKE ALL ON FUNCTION app.organization_purchasing_profile(uuid),app.purchasing_profile_organization(uuid),app.can_purchase_organization(uuid,text,bigint) FROM kredit_worker;
  GRANT EXECUTE ON FUNCTION app.acting_for_business(uuid) TO kredit_worker;
 END IF;
END $$;
-- +goose StatementEnd

-- PostgreSQL looks in the temporary schema first unless it is named, so every
-- owner-rights function now names it last. The rest of each path is unchanged.
-- +goose StatementBegin
DO $$ DECLARE item record; BEGIN
 FOR item IN SELECT p.oid::regprocedure AS name,substr(c,length('search_path=')+1) AS path
  FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace CROSS JOIN LATERAL unnest(p.proconfig) c
  WHERE n.nspname IN ('app','ledger') AND p.prosecdef AND c LIKE 'search_path=%' AND c !~ 'pg_temp"?$'
 LOOP
  EXECUTE format('ALTER FUNCTION %s SET search_path TO %s, pg_temp',item.name,item.path);
 END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Owner function boundaries require forward recovery'; END $$;
-- +goose StatementEnd
