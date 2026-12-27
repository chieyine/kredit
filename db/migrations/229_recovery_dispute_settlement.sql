-- +goose Up
-- An approval is saved before its private link is sent, so a crash between the
-- two must stay visible to reviewers instead of stranding the account owner.
ALTER TABLE app.account_recovery_requests ADD COLUMN delivery_state text
 CHECK (delivery_state IN ('sending','sent'));
UPDATE app.account_recovery_requests SET delivery_state='sent' WHERE completion_token_hash IS NOT NULL;

-- A bank destination in somebody else's name is kept as evidence but can never
-- be reviewed, approved or reused as a receiving account.
-- +goose StatementBegin
DO $$ DECLARE item record; BEGIN
 FOR item IN SELECT conname FROM pg_constraint WHERE conrelid='app.settlement_registrations'::regclass AND contype='c' AND pg_get_constraintdef(oid) LIKE '%REGISTERED%' LOOP
  EXECUTE format('ALTER TABLE app.settlement_registrations DROP CONSTRAINT %I',item.conname);
 END LOOP;
END $$;
-- +goose StatementEnd
ALTER TABLE app.settlement_registrations ADD CONSTRAINT settlement_registrations_state_check
 CHECK (state IN ('STARTED','READY','REGISTERED','MISMATCHED')),
 ADD CONSTRAINT settlement_registrations_state_result_check CHECK ((state IN ('REGISTERED','MISMATCHED'))=(result IS NOT NULL));

-- A buyer opens a dispute under their own identity. This is the only seller
-- information the transaction needs, so it never adopts the seller's scope.
-- +goose StatementBegin
CREATE FUNCTION app.lock_buyer_dispute_obligation(p_obligation_id uuid)
RETURNS TABLE(supplier_organization_id uuid,buyer_user_id uuid,outstanding_kobo bigint)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
DECLARE actor uuid:=app.current_user_id();
BEGIN
 PERFORM 1 FROM app.users WHERE id=actor AND status='active' FOR SHARE;
 IF NOT FOUND OR NOT app.obligation_authority_current(p_obligation_id) THEN
  RAISE EXCEPTION 'dispute obligation is unavailable' USING ERRCODE='42501';
 END IF;
 RETURN QUERY SELECT o.supplier_organization_id,c.buyer_user_id,o.outstanding_kobo
 FROM app.obligations o JOIN app.credit_requests c ON c.id=o.credit_request_id
 WHERE o.id=p_obligation_id AND c.buyer_user_id=actor
 AND c.supplier_organization_id=o.supplier_organization_id
 FOR UPDATE OF o;
 IF NOT FOUND THEN RAISE EXCEPTION 'dispute obligation is unavailable' USING ERRCODE='42501'; END IF;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.lock_buyer_dispute_obligation(uuid) FROM PUBLIC;
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_app') THEN
  GRANT EXECUTE ON FUNCTION app.lock_buyer_dispute_obligation(uuid) TO kredit_app;
 END IF;
END $$;
-- +goose StatementEnd

-- Staff authority is confirmed by locking the person's own role rows, and a row
-- can only be locked where an update rule shows it. Migration 220 left that rule
-- to access managers, so dispute, compliance and approval staff were refused.
-- This lets anyone lock their own rows and change nothing.
CREATE POLICY platform_role_lock_own ON app.platform_role_assignments FOR UPDATE
 USING(user_id=app.current_user_id()) WITH CHECK(false);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Recovery and dispute guards require forward recovery'; END $$;
-- +goose StatementEnd
