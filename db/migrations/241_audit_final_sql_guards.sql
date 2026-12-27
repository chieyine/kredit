-- +goose Up
-- Final forward SQL guards (03 #60 and 03 #65).

-- 03 #60: Guard immutable document evidence columns on UPDATE for runtime roles.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app.guard_document_evidence_immutable() RETURNS trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog,app,pg_temp AS $$
BEGIN
 IF current_user NOT IN ('kredit_app', 'kredit_worker') THEN
  RETURN NEW;
 END IF;
 IF ROW(
  NEW.id, NEW.organization_id, NEW.uploaded_by, NEW.purpose,
  NEW.object_key, NEW.file_name, NEW.content_type, NEW.size_bytes,
  NEW.retention_class, NEW.created_at
 ) IS DISTINCT FROM ROW(
  OLD.id, OLD.organization_id, OLD.uploaded_by, OLD.purpose,
  OLD.object_key, OLD.file_name, OLD.content_type, OLD.size_bytes,
  OLD.retention_class, OLD.created_at
 ) THEN
  RAISE EXCEPTION 'document identity and metadata are immutable' USING ERRCODE='42501';
 END IF;
 IF OLD.upload_completed_at IS NOT NULL
  AND ROW(NEW.sha256, NEW.upload_completed_at) IS DISTINCT FROM ROW(OLD.sha256, OLD.upload_completed_at) THEN
  RAISE EXCEPTION 'completed document digest and timestamp are immutable' USING ERRCODE='42501';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
DROP TRIGGER IF EXISTS guard_document_evidence_immutable ON app.documents;
CREATE TRIGGER guard_document_evidence_immutable
 BEFORE UPDATE ON app.documents
 FOR EACH ROW EXECUTE FUNCTION app.guard_document_evidence_immutable();

-- 03 #65: Add missing indexes on hot foreign keys and worker lookup predicates.
CREATE INDEX IF NOT EXISTS disputes_obligation_idx ON app.disputes(obligation_id);
CREATE INDEX IF NOT EXISTS order_credit_notes_obligation_idx ON app.order_credit_notes(obligation_id) WHERE obligation_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS payment_claims_payment_idx ON app.payment_claims(payment_id) WHERE payment_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS collection_attempts_recheck_idx ON app.collection_attempts(requested_at, id) WHERE succeeded_amount_kobo > 0 AND state IN ('SUCCEEDED', 'PARTIAL');
CREATE INDEX IF NOT EXISTS fee_invoice_lines_invoice_idx ON app.fee_invoice_lines(invoice_id);
CREATE INDEX IF NOT EXISTS fee_invoice_receipts_invoice_idx ON app.fee_invoice_receipts(invoice_id);
CREATE INDEX IF NOT EXISTS fee_debits_authorization_state_idx ON app.fee_debits(authorization_id, state);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Final audit SQL guards require forward recovery'; END $$;
-- +goose StatementEnd
