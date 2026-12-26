-- +goose Up
-- 1. Enforce security_invoker on admin review views so underlying RLS applies.
ALTER VIEW app.admin_review_queue SET (security_invoker = true);
ALTER VIEW app.admin_change_history SET (security_invoker = true);

-- 2. Enable RLS on notification provider routing tables.
ALTER TABLE app.message_routes ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS message_routes_runtime ON app.message_routes;
CREATE POLICY message_routes_runtime ON app.message_routes
  FOR ALL
  USING (current_user IN ('kredit_app', 'kredit_worker'))
  WITH CHECK (current_user IN ('kredit_app', 'kredit_worker'));

-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema='app' AND table_name='message_submissions') THEN
    EXECUTE 'ALTER TABLE app.message_submissions ENABLE ROW LEVEL SECURITY';
    EXECUTE 'DROP POLICY IF EXISTS message_submissions_runtime ON app.message_submissions';
    EXECUTE 'CREATE POLICY message_submissions_runtime ON app.message_submissions FOR ALL USING (current_user IN (''kredit_app'', ''kredit_worker'')) WITH CHECK (current_user IN (''kredit_app'', ''kredit_worker''))';
  END IF;
END $$;
-- +goose StatementEnd

-- 3. Remove direct otp_challenges and request_rate_limits table access from kredit_worker.
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kredit_worker') THEN
    REVOKE ALL ON TABLE app.otp_challenges FROM kredit_worker;
    REVOKE ALL ON TABLE app.request_rate_limits FROM kredit_worker;
  END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'kredit_worker') THEN
    GRANT SELECT, INSERT, UPDATE ON TABLE app.otp_challenges TO kredit_worker;
    GRANT SELECT, INSERT, UPDATE ON TABLE app.request_rate_limits TO kredit_worker;
  END IF;
END $$;
-- +goose StatementEnd
DROP POLICY IF EXISTS message_routes_runtime ON app.message_routes;
ALTER TABLE app.message_routes DISABLE ROW LEVEL SECURITY;
ALTER VIEW app.admin_change_history SET (security_invoker = false);
ALTER VIEW app.admin_review_queue SET (security_invoker = false);
