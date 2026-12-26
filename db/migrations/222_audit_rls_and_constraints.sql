-- +goose Up
-- 1. Enforce at most one reversal row per payment across all source types
--    (prevents duplicate reversal rows when different idempotency keys are used).
CREATE UNIQUE INDEX IF NOT EXISTS payments_one_reversal_per_payment_idx
  ON app.payments (reversal_of)
  WHERE reversal_of IS NOT NULL;

-- 2. Restrict app.audit_events so tenant contexts cannot read or write
--    platform-level (organization_id IS NULL) audit events.
DROP POLICY IF EXISTS audit_tenant_isolation ON app.audit_events;
CREATE POLICY audit_tenant_isolation ON app.audit_events
  USING (
    organization_id IS NOT NULL
    AND organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID
  )
  WITH CHECK (
    organization_id IS NOT NULL
    AND organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID
  );

DROP POLICY IF EXISTS audit_platform_events_read ON app.audit_events;
CREATE POLICY audit_platform_events_read ON app.audit_events
  FOR SELECT
  USING (
    organization_id IS NULL
    AND (
      NULLIF(current_setting('app.current_organization_id', true), '') IS NULL
      OR app.has_admin_role(app.current_user_id(), ARRAY['platform_owner','platform_admin','compliance_reviewer'])
    )
  );

DROP POLICY IF EXISTS audit_platform_events_insert ON app.audit_events;
CREATE POLICY audit_platform_events_insert ON app.audit_events
  FOR INSERT
  WITH CHECK (organization_id IS NULL);

-- 3. Remove direct SELECT access to app.platform_settings (which stores encrypted
--    connector secrets) from kredit_worker; workers use narrow SECURITY DEFINER helpers.
REVOKE SELECT ON app.platform_settings FROM kredit_worker;

-- +goose Down
GRANT SELECT ON app.platform_settings TO kredit_worker;
DROP POLICY IF EXISTS audit_platform_events_insert ON app.audit_events;
DROP POLICY IF EXISTS audit_platform_events_read ON app.audit_events;
DROP POLICY IF EXISTS audit_tenant_isolation ON app.audit_events;
CREATE POLICY audit_tenant_isolation ON app.audit_events
  USING (organization_id IS NULL OR organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID)
  WITH CHECK (organization_id IS NULL OR organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID);
DROP INDEX IF EXISTS app.payments_one_reversal_per_payment_idx;
