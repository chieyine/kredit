-- +goose Up
-- Bank destinations, buyer bank permissions and customer imports each move
-- through fixed steps. The database now holds the runtime roles to them.

-- A receiving account registration keeps its identity and its answer.
-- +goose StatementBegin
CREATE FUNCTION app.guard_settlement_registration() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app,pg_temp AS $$
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF TG_OP='INSERT' THEN
  IF NEW.state<>'STARTED' OR NEW.result IS NOT NULL THEN RAISE EXCEPTION 'a bank registration must start without a result' USING ERRCODE='42501'; END IF;
  RETURN NEW;
 END IF;
 IF ROW(NEW.id,NEW.organization_id,NEW.provider,NEW.connection_identity,NEW.bank_code,NEW.account_last4)
  IS DISTINCT FROM ROW(OLD.id,OLD.organization_id,OLD.provider,OLD.connection_identity,OLD.bank_code,OLD.account_last4) THEN
  RAISE EXCEPTION 'a bank registration cannot be moved to another account' USING ERRCODE='42501';
 END IF;
 IF OLD.result IS NOT NULL AND NEW.result IS DISTINCT FROM OLD.result THEN RAISE EXCEPTION 'the provider answer cannot be changed' USING ERRCODE='42501'; END IF;
 IF NOT ((OLD.state='STARTED' AND NEW.state IN ('READY','REGISTERED','MISMATCHED'))
  OR (OLD.state='READY' AND NEW.state='STARTED')
  OR (OLD.state='MISMATCHED' AND NEW.state='REGISTERED')) THEN
  RAISE EXCEPTION 'a bank registration cannot move from % to %',OLD.state,NEW.state USING ERRCODE='42501';
 END IF;
 RETURN NEW;
END $$;

-- The destination saved with a debit must be the one reviewed for that seller.
-- It is written by both runtime roles, on behalf of the seller only.
CREATE FUNCTION app.guard_settlement_route() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
BEGIN
 IF session_user NOT IN ('kredit_app','kredit_worker') AND COALESCE(current_setting('role',true),'') NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 -- Saving the same collection again repeats this row and changes nothing.
 IF EXISTS(SELECT 1 FROM app.collection_settlement_routes WHERE attempt_id=NEW.attempt_id) THEN RETURN NEW; END IF;
 IF NOT EXISTS(SELECT 1 FROM app.collection_attempts a JOIN app.obligations o ON o.id=a.obligation_id
  WHERE a.id=NEW.attempt_id AND a.obligation_id=NEW.obligation_id AND o.supplier_organization_id=NEW.supplier_organization_id) THEN
  RAISE EXCEPTION 'the settlement destination belongs to another debit' USING ERRCODE='42501';
 END IF;
 IF NOT EXISTS(SELECT 1 FROM app.supplier_onboarding_profiles p JOIN app.settlement_registrations r
  ON r.organization_id=p.organization_id AND r.provider=p.settlement_provider AND r.result->>'provider_reference'=p.settlement_provider_reference
  WHERE p.organization_id=NEW.supplier_organization_id AND p.settlement_state='verified' AND r.state='REGISTERED'
  AND NEW.route->>'provider'=r.provider AND NEW.route->>'connection'=r.connection_identity AND NEW.route->>'destination'=p.settlement_provider_reference) THEN
  RAISE EXCEPTION 'the settlement destination was not reviewed for this seller' USING ERRCODE='42501';
 END IF;
 RETURN NEW;
END $$;

-- A buyer's bank permission request. Only a named administrator's review can
-- return a request that reached the bank to draft.
CREATE FUNCTION app.guard_bank_debit_enrollment() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app,pg_temp AS $$
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF TG_OP='INSERT' THEN
  IF NEW.state<>'DRAFT' OR NEW.version<>1 OR NEW.reviewed_by IS NOT NULL OR NEW.review_note<>'' OR NEW.details_ciphertext<>'' OR NEW.result<>'{}'::jsonb THEN
   RAISE EXCEPTION 'a bank permission must start as a draft' USING ERRCODE='42501';
  END IF;
  RETURN NEW;
 END IF;
 IF ROW(NEW.provider,NEW.reference,NEW.user_id,NEW.input,NEW.created_at) IS DISTINCT FROM ROW(OLD.provider,OLD.reference,OLD.user_id,OLD.input,OLD.created_at) THEN
  RAISE EXCEPTION 'the bank permission request cannot be changed' USING ERRCODE='42501';
 END IF;
 IF NOT ((OLD.state='DRAFT' AND NEW.state IN ('STARTED','CANCELLED')) OR (OLD.state='STARTED' AND NEW.state IN ('CONFIRMED','DRAFT'))
  OR (OLD.state='CANCELLED' AND NEW.state='CANCELLED')) THEN
  RAISE EXCEPTION 'a bank permission cannot move from % to %',OLD.state,NEW.state USING ERRCODE='42501';
 END IF;
 IF NEW.details_ciphertext IS DISTINCT FROM OLD.details_ciphertext AND NOT (OLD.state='DRAFT' AND NEW.state='STARTED') THEN
  RAISE EXCEPTION 'submitted bank details cannot be changed' USING ERRCODE='42501';
 END IF;
 IF NEW.result IS DISTINCT FROM OLD.result AND OLD.state<>'STARTED' THEN RAISE EXCEPTION 'the bank answer cannot be changed' USING ERRCODE='42501'; END IF;
 IF NEW.state='CONFIRMED' AND COALESCE(NEW.result->>'reference','')='' THEN RAISE EXCEPTION 'a confirmed permission needs its bank reference' USING ERRCODE='42501'; END IF;
 IF (NEW.state='DRAFT' OR ROW(NEW.reviewed_by,NEW.review_note) IS DISTINCT FROM ROW(OLD.reviewed_by,OLD.review_note))
  AND NOT (OLD.state='STARTED' AND NEW.review_note<>'' AND app.has_admin_role(NEW.reviewed_by,ARRAY['platform_owner','platform_admin'])) THEN
  RAISE EXCEPTION 'an administrator must review this bank permission' USING ERRCODE='42501';
 END IF;
 RETURN NEW;
END $$;

-- A customer import keeps the file it was checked against.
CREATE FUNCTION app.guard_import_batch() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app,pg_temp AS $$
DECLARE actor uuid:=app.current_user_id();
BEGIN
 IF current_user NOT IN ('kredit_app','kredit_worker') THEN RETURN NEW; END IF;
 IF TG_OP='INSERT' THEN
  IF NEW.state<>'draft' OR NEW.approved_by IS NOT NULL OR NEW.cancelled_by IS NOT NULL OR NEW.created_by IS DISTINCT FROM actor THEN
   RAISE EXCEPTION 'a customer import must start as your own draft' USING ERRCODE='42501';
  END IF;
  RETURN NEW;
 END IF;
 IF ROW(NEW.id,NEW.organization_id,NEW.source_hash,NEW.payload_hash,NEW.payload_ciphertext,NEW.row_count,NEW.created_by,NEW.created_at)
  IS DISTINCT FROM ROW(OLD.id,OLD.organization_id,OLD.source_hash,OLD.payload_hash,OLD.payload_ciphertext,OLD.row_count,OLD.created_by,OLD.created_at) THEN
  RAISE EXCEPTION 'an imported file cannot be changed' USING ERRCODE='42501';
 END IF;
 IF NOT ((OLD.state='draft' AND NEW.state IN ('approved','cancelled')) OR (OLD.state='approved' AND NEW.state IN ('completed','cancelled'))
  OR (OLD.state='completed' AND NEW.state='completed')) THEN
  RAISE EXCEPTION 'a customer import cannot move from % to %',OLD.state,NEW.state USING ERRCODE='42501';
 END IF;
 IF ROW(NEW.approved_by,NEW.approved_at) IS DISTINCT FROM ROW(OLD.approved_by,OLD.approved_at) AND NOT (OLD.state='draft' AND NEW.state='approved')
  OR ROW(NEW.cancelled_by,NEW.cancelled_at) IS DISTINCT FROM ROW(OLD.cancelled_by,OLD.cancelled_at) AND NEW.state<>'cancelled'
  OR NEW.state='approved' AND NEW.approved_by IS DISTINCT FROM actor
  OR NEW.state='cancelled' AND NEW.cancelled_by IS DISTINCT FROM actor THEN
  RAISE EXCEPTION 'an import decision must be recorded in your own name' USING ERRCODE='42501';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.guard_settlement_registration(),app.guard_settlement_route(),app.guard_bank_debit_enrollment(),app.guard_import_batch() FROM PUBLIC;
CREATE TRIGGER settlement_registration_guard BEFORE INSERT OR UPDATE ON app.settlement_registrations FOR EACH ROW EXECUTE FUNCTION app.guard_settlement_registration();
CREATE TRIGGER settlement_route_guard BEFORE INSERT ON app.collection_settlement_routes FOR EACH ROW EXECUTE FUNCTION app.guard_settlement_route();
CREATE TRIGGER bank_debit_enrollment_guard BEFORE INSERT OR UPDATE ON app.bank_debit_enrollments FOR EACH ROW EXECUTE FUNCTION app.guard_bank_debit_enrollment();
CREATE TRIGGER import_batch_guard BEFORE INSERT OR UPDATE ON app.distributor_import_batches FOR EACH ROW EXECUTE FUNCTION app.guard_import_batch();

-- Staff read every saved destination; only the seller's own work writes one.
DROP POLICY collection_route_access ON app.collection_settlement_routes;
CREATE POLICY collection_route_read ON app.collection_settlement_routes FOR SELECT
 USING(current_user='kredit_worker' OR supplier_organization_id=app.current_organization_id() OR app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin']));
CREATE POLICY collection_route_save ON app.collection_settlement_routes FOR INSERT WITH CHECK(supplier_organization_id=app.current_organization_id());

DROP POLICY distributor_import_batch_authority ON app.distributor_import_batches;
CREATE POLICY distributor_import_batch_authority ON app.distributor_import_batches USING(organization_id=app.current_organization_id() AND EXISTS(
 SELECT 1 FROM app.memberships m JOIN app.users u ON u.id=m.user_id WHERE m.organization_id=distributor_import_batches.organization_id
 AND m.user_id=app.current_user_id() AND m.status='active' AND m.role='owner' AND u.status='active'));

-- Background work reads bank permissions to use them and never writes them.
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_worker') THEN
  REVOKE INSERT,UPDATE,DELETE ON app.bank_debit_enrollments FROM kredit_worker;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Bank destination guards require forward recovery'; END $$;
-- +goose StatementEnd
