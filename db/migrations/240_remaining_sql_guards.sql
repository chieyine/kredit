-- +goose Up
-- Wave 38 forward SQL guards (03 #56, #58, #61, and 04 #93).

-- 03 #56: Prevent duplicate active (pending/confirmed) payment claims for the same transfer reference on an obligation.
CREATE UNIQUE INDEX IF NOT EXISTS payment_claims_active_reference_uidx
 ON app.payment_claims (obligation_id, upper(btrim(transfer_reference)))
 WHERE state IN ('pending', 'confirmed');

-- 03 #58: Restrict app.admin_actor_name(uuid) to authorized platform roles.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.admin_actor_name(actor uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT CASE
  WHEN app.has_admin_role(app.current_user_id(), ARRAY['platform_owner','platform_admin','compliance_reviewer','access_administrator','finance_operator','approver'])
  THEN COALESCE((SELECT NULLIF(display_name,'') FROM app.users WHERE id=actor),'Administrator')
  ELSE 'Administrator'
 END;
$$;
-- +goose StatementEnd

-- 03 #61: Escape LIKE wildcards in admin user/org directory lookups and guard UUID cast in admin_audit_directory.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.admin_user_directory(text,integer,uuid)
RETURNS TABLE(id text,display_name text,identifier text,status text,organization_count bigint,last_authenticated_at timestamptz,created_at timestamptz,version bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT * FROM (
  SELECT u.id::text,COALESCE(NULLIF(u.display_name,''),'Kredit user'),COALESCE(u.normalized_email,u.normalized_phone,''),u.status,count(DISTINCT m.organization_id),u.last_authenticated_at,u.created_at,u.version
  FROM app.users u
  LEFT JOIN app.memberships m ON m.user_id=u.id AND m.status IN('active','invited','suspended')
  WHERE ($1='' OR u.id::text=$1 OR lower(COALESCE(u.normalized_email,''))=lower($1) OR COALESCE(u.normalized_phone,'')=$1 OR lower(COALESCE(u.display_name,'')) LIKE '%'||replace(replace(replace(lower($1),'\','\\'),'%','\%'),'_','\_')||'%' ESCAPE '\')
  GROUP BY u.id ORDER BY u.created_at DESC LIMIT greatest(1,least($2,200))
 ) scoped WHERE $3=app.current_user_id() AND app.has_admin_role($3,ARRAY['platform_owner','platform_admin','access_administrator'])
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.admin_organization_directory(text,integer,uuid)
RETURNS TABLE(id text,legal_name text,trading_name text,business_type text,industry text,status text,member_count bigint,open_sales bigint,outstanding_kobo numeric,version bigint,created_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT * FROM (
  SELECT o.id::text,o.legal_name,COALESCE(o.trading_name,''),o.business_type,o.industry,o.status,
   (SELECT count(*) FROM app.memberships m WHERE m.organization_id=o.id AND m.status='active'),
   (SELECT count(*) FROM app.obligations ob WHERE ob.supplier_organization_id=o.id AND ob.lifecycle_status='ACTIVE'),
   (SELECT COALESCE(sum(ob.outstanding_kobo),0) FROM app.obligations ob WHERE ob.supplier_organization_id=o.id AND ob.lifecycle_status='ACTIVE'),
   o.version,o.created_at
  FROM app.organizations o
  WHERE ($1='' OR o.id::text=$1 OR lower(o.legal_name) LIKE '%'||replace(replace(replace(lower($1),'\','\\'),'%','\%'),'_','\_')||'%' ESCAPE '\' OR lower(COALESCE(o.trading_name,'')) LIKE '%'||replace(replace(replace(lower($1),'\','\\'),'%','\%'),'_','\_')||'%' ESCAPE '\')
  ORDER BY o.created_at DESC LIMIT greatest(1,least($2,200))
 ) scoped WHERE $3=app.current_user_id() AND app.has_admin_role($3,ARRAY['platform_owner','platform_admin','access_administrator'])
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.admin_audit_directory(text,integer,uuid)
RETURNS TABLE(id text,occurred_at timestamptz,actor_user_id text,organization_id text,action text,resource_type text,resource_id text,outcome text,severity text,request_id text,metadata jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT * FROM (
  SELECT id::text,occurred_at,COALESCE(actor_user_id::text,''),COALESCE(organization_id::text,''),action,resource_type,COALESCE(resource_id,''),outcome,severity,COALESCE(request_id,''),metadata
  FROM app.audit_events
  WHERE ($1='' OR ($1 ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' AND organization_id=$1::uuid))
  ORDER BY occurred_at DESC LIMIT greatest(1,least($2,200))
 ) scoped WHERE $3=app.current_user_id() AND app.has_admin_role($3,ARRAY['platform_owner','platform_admin','compliance_reviewer'])
$$;
-- +goose StatementEnd

-- 04 #93: Tighten app.audit_events SELECT policy so global (organization_id IS NULL) rows require an authorized platform role.
DROP POLICY IF EXISTS audit_tenant_isolation ON app.audit_events;
DROP POLICY IF EXISTS audit_tenant_select ON app.audit_events;
DROP POLICY IF EXISTS audit_tenant_insert ON app.audit_events;
CREATE POLICY audit_tenant_select ON app.audit_events FOR SELECT
 USING (
  organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::uuid
  OR (
   organization_id IS NULL
   AND app.has_admin_role(app.current_user_id(), ARRAY['platform_owner','platform_admin','compliance_reviewer','access_administrator'])
  )
 );
CREATE POLICY audit_tenant_insert ON app.audit_events FOR INSERT
 WITH CHECK (
  organization_id IS NULL
  OR organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::uuid
  OR app.has_admin_role(app.current_user_id(), ARRAY['platform_owner','platform_admin','compliance_reviewer','access_administrator'])
 );

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Remaining audit SQL guards require forward recovery'; END $$;
-- +goose StatementEnd
