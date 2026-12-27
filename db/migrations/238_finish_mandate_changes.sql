-- +goose Up
-- A cancelled or restored bank permission must also reach every sale and credit
-- line that uses it. The unfinished change is saved with its first local step,
-- so background work completes it when the request that started it could not.
CREATE TABLE app.mandate_changes(
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 mandate_id uuid NOT NULL REFERENCES app.payment_mandates(id),
 kind text NOT NULL CHECK(kind IN ('cancel','restore')),
 replacement_id uuid REFERENCES app.payment_mandates(id),
 user_id uuid NOT NULL REFERENCES app.users(id),
 reason text,
 created_at timestamptz NOT NULL DEFAULT now(),attempted_at timestamptz,finished_at timestamptz,
 CHECK((kind='restore')=(replacement_id IS NOT NULL))
);
CREATE UNIQUE INDEX mandate_change_open ON app.mandate_changes(mandate_id) WHERE finished_at IS NULL;
CREATE INDEX mandate_change_replacement_open ON app.mandate_changes(replacement_id) WHERE finished_at IS NULL;
ALTER TABLE app.mandate_changes ENABLE ROW LEVEL SECURITY;
CREATE POLICY mandate_change_owner ON app.mandate_changes USING(user_id=app.current_user_id()) WITH CHECK(user_id=app.current_user_id());

-- A restored permission collects nothing until every record that moves to it
-- has moved.
-- +goose StatementBegin
CREATE FUNCTION app.guard_unfinished_mandate_change() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
BEGIN
 IF NOT EXISTS(SELECT 1 FROM app.collection_reservations WHERE id=NEW.id) AND EXISTS(
  SELECT 1 FROM app.obligations o JOIN app.credit_requests c ON c.id=o.credit_request_id
  JOIN app.mandate_changes x ON x.replacement_id=c.mandate_id
  WHERE o.id=NEW.obligation_id AND x.finished_at IS NULL) THEN
  RAISE EXCEPTION 'the restored bank permission is not saved everywhere yet';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER unfinished_mandate_change BEFORE INSERT ON app.collection_reservations
 FOR EACH ROW EXECUTE FUNCTION app.guard_unfinished_mandate_change();

-- Background work learns only which change to finish and for whom. A permission
-- waiting for cancellation is already paused, so that is not tried forever.
CREATE FUNCTION app.claim_mandate_changes(p_limit integer) RETURNS TABLE(change_id text,user_id text)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
 UPDATE app.mandate_changes c SET attempted_at=now() WHERE c.id IN(
  SELECT o.id FROM app.mandate_changes o WHERE o.finished_at IS NULL
  AND COALESCE(o.attempted_at+interval '10 minutes',o.created_at+interval '1 minute')<=now()
  AND (o.kind='restore' OR o.created_at>now()-interval '7 days')
  ORDER BY o.created_at LIMIT LEAST(GREATEST(p_limit,1),200) FOR UPDATE SKIP LOCKED)
 RETURNING c.id::text,c.user_id::text
$$;
REVOKE ALL ON FUNCTION app.guard_unfinished_mandate_change(),app.claim_mandate_changes(integer) FROM PUBLIC;
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_app') THEN
  GRANT SELECT,INSERT ON app.mandate_changes TO kredit_app;
  GRANT UPDATE(finished_at) ON app.mandate_changes TO kredit_app;
 END IF;
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_worker') THEN
  GRANT SELECT ON app.mandate_changes TO kredit_worker;
  GRANT UPDATE(finished_at) ON app.mandate_changes TO kredit_worker;
  GRANT EXECUTE ON FUNCTION app.claim_mandate_changes(integer) TO kredit_worker;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Unfinished bank permission changes require forward recovery'; END $$;
-- +goose StatementEnd
