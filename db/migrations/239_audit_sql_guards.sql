-- +goose Up
-- Wave 37 forward SQL guards (03 #62, #63, #64).

-- 03 #62: Enforce idempotency_command_guard on UPDATE of scope/idempotency_key as well as INSERT.
DROP TRIGGER IF EXISTS idempotency_command_guard ON app.idempotency_records;
CREATE TRIGGER idempotency_command_guard
 BEFORE INSERT OR UPDATE OF scope, idempotency_key ON app.idempotency_records
 FOR EACH ROW EXECUTE FUNCTION app.guard_idempotency_command();

-- 03 #63: Allow active organization owner to void a draft credit note (matching CHECK constraint).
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
 IF OLD.status='draft' AND NEW.status='void' THEN
  IF NEW.obligation_id IS DISTINCT FROM OLD.obligation_id
   OR NEW.approved_by IS DISTINCT FROM app.current_user_id()
   OR NEW.approved_at IS NULL THEN
   RAISE EXCEPTION 'current owner confirmation required to void draft credit note' USING ERRCODE='42501';
  END IF;
 ELSE
  IF NEW.obligation_id IS NULL OR (OLD.obligation_id IS NOT NULL AND NEW.obligation_id<>OLD.obligation_id)
  OR NOT EXISTS(SELECT 1 FROM app.obligations o WHERE o.id=NEW.obligation_id AND o.credit_request_id=NEW.order_id AND o.supplier_organization_id=NEW.supplier_organization_id) THEN
   RAISE EXCEPTION 'a credit note must reduce the debt of its own order' USING ERRCODE='23514';
  END IF;
  IF (OLD.status<>'draft' AND NOT (OLD.status='approved' AND OLD.obligation_id IS NULL)) OR NEW.status<>'approved' OR NEW.approved_by IS DISTINCT FROM app.current_user_id()
  OR NEW.approved_at IS NULL THEN
   RAISE EXCEPTION 'current owner confirmation required' USING ERRCODE='42501';
  END IF;
 END IF;
 SELECT m.user_id INTO reviewer FROM app.memberships m JOIN app.users u ON u.id=m.user_id
 JOIN app.organizations o ON o.id=m.organization_id
 WHERE m.organization_id=NEW.supplier_organization_id AND m.user_id=app.current_user_id()
 AND m.status='active' AND m.role='owner' AND u.status='active' AND o.status NOT IN ('suspended','closed')
 FOR SHARE OF m,u,o;
 IF NOT FOUND THEN RAISE EXCEPTION 'current credit reviewer required' USING ERRCODE='42501'; END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- 03 #64: Normalize receipt references (case + whitespace) in consumer_receipt_once().
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.consumer_receipt_once() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app AS $$
DECLARE
 org uuid;
 norm_ref text := upper(btrim(COALESCE(NEW.reference, '')));
BEGIN
 IF norm_ref='' THEN RETURN NEW; END IF;
 SELECT organization_id INTO org FROM app.consumer_sales WHERE id=NEW.sale_id;
 PERFORM pg_advisory_xact_lock(hashtextextended(org::text||':'||norm_ref,149));
 IF EXISTS(SELECT 1 FROM app.consumer_events e JOIN app.consumer_sales s ON s.id=e.sale_id
  WHERE upper(btrim(e.reference))=norm_ref AND e.action IN ('payment','refund') AND s.organization_id=org
  AND NOT EXISTS(SELECT 1 FROM app.consumer_events r WHERE r.related_id=e.id AND r.action='reverse_payment')) THEN
  RAISE EXCEPTION 'receipt reference is already recorded' USING ERRCODE='23505';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Audit SQL guards require forward recovery'; END $$;
-- +goose StatementEnd
