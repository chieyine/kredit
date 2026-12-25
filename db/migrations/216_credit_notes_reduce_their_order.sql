-- +goose Up
-- A credit note drafted before activation kept no obligation, and its approval
-- changed no balance. Approval now requires and records the order's obligation.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.guard_order_credit_note() RETURNS trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog,app,pg_temp AS $$
DECLARE reviewer uuid;
BEGIN
 IF TG_OP='INSERT' THEN
  IF NEW.status<>'draft' OR NEW.issued_by IS DISTINCT FROM app.current_user_id()
   OR NEW.approved_by IS NOT NULL OR NEW.approved_at IS NOT NULL THEN
   RAISE EXCEPTION 'credit note must start as an unapproved draft' USING ERRCODE='23514';
  END IF;
  RETURN NEW;
 END IF;
 IF (NEW.id,NEW.order_id,NEW.supplier_organization_id,NEW.amount_kobo,NEW.reason,NEW.issued_by,NEW.created_at)
 IS DISTINCT FROM (OLD.id,OLD.order_id,OLD.supplier_organization_id,OLD.amount_kobo,OLD.reason,OLD.issued_by,OLD.created_at) THEN
  RAISE EXCEPTION 'credit note intent is immutable' USING ERRCODE='23514';
 END IF;
 -- A draft written before activation has no obligation. Approval binds it to the
 -- order's own obligation; an existing binding never changes.
 IF NEW.obligation_id IS NULL OR (OLD.obligation_id IS NOT NULL AND NEW.obligation_id<>OLD.obligation_id)
 OR NOT EXISTS(SELECT 1 FROM app.obligations o WHERE o.id=NEW.obligation_id AND o.credit_request_id=NEW.order_id AND o.supplier_organization_id=NEW.supplier_organization_id) THEN
  RAISE EXCEPTION 'a credit note must reduce the debt of its own order' USING ERRCODE='23514';
 END IF;
 -- An approved note with no obligation was never applied and may be completed.
 IF (OLD.status<>'draft' AND NOT (OLD.status='approved' AND OLD.obligation_id IS NULL)) OR NEW.status<>'approved' OR NEW.approved_by IS DISTINCT FROM app.current_user_id()
 OR NEW.approved_at IS NULL THEN
  RAISE EXCEPTION 'current owner confirmation required' USING ERRCODE='42501';
 END IF;
 -- Lock current reviewer membership against concurrent revocation.
 SELECT m.user_id INTO reviewer FROM app.memberships m JOIN app.users u ON u.id=m.user_id
 JOIN app.organizations o ON o.id=m.organization_id
 WHERE m.organization_id=NEW.supplier_organization_id AND m.user_id=app.current_user_id()
 AND m.status='active' AND m.role='owner' AND u.status='active' AND o.status NOT IN ('suspended','closed')
 FOR SHARE OF m,u,o;
 IF NOT FOUND THEN RAISE EXCEPTION 'current credit reviewer required' USING ERRCODE='42501'; END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
GRANT UPDATE(obligation_id) ON app.order_credit_notes TO kredit_app;

-- +goose Down
REVOKE UPDATE(obligation_id) ON app.order_credit_notes FROM kredit_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.guard_order_credit_note() RETURNS trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog,app,pg_temp AS $$
DECLARE reviewer uuid;
BEGIN
 IF TG_OP='INSERT' THEN
  IF NEW.status<>'draft' OR NEW.issued_by IS DISTINCT FROM app.current_user_id()
   OR NEW.approved_by IS NOT NULL OR NEW.approved_at IS NOT NULL THEN
   RAISE EXCEPTION 'credit note must start as an unapproved draft' USING ERRCODE='23514';
  END IF;
  RETURN NEW;
 END IF;
 IF (NEW.id,NEW.order_id,NEW.obligation_id,NEW.supplier_organization_id,NEW.amount_kobo,NEW.reason,NEW.issued_by,NEW.created_at)
 IS DISTINCT FROM (OLD.id,OLD.order_id,OLD.obligation_id,OLD.supplier_organization_id,OLD.amount_kobo,OLD.reason,OLD.issued_by,OLD.created_at) THEN
  RAISE EXCEPTION 'credit note intent is immutable' USING ERRCODE='23514';
 END IF;
 IF OLD.status<>'draft' OR NEW.status<>'approved' OR NEW.approved_by IS DISTINCT FROM app.current_user_id()
 OR NEW.approved_at IS NULL THEN
  RAISE EXCEPTION 'current owner confirmation required' USING ERRCODE='42501';
 END IF;
 -- Lock current reviewer membership against concurrent revocation.
 SELECT m.user_id INTO reviewer FROM app.memberships m JOIN app.users u ON u.id=m.user_id
 JOIN app.organizations o ON o.id=m.organization_id
 WHERE m.organization_id=NEW.supplier_organization_id AND m.user_id=app.current_user_id()
 AND m.status='active' AND m.role='owner' AND u.status='active' AND o.status NOT IN ('suspended','closed')
 FOR SHARE OF m,u,o;
 IF NOT FOUND THEN RAISE EXCEPTION 'current credit reviewer required' USING ERRCODE='42501'; END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
