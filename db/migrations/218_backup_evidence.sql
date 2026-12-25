-- +goose Up
-- One row per backup that reached off-host storage. The backup job writes it as
-- the database owner; the API reads only the latest time, for the alert.
CREATE TABLE app.backup_runs (
    archive text PRIMARY KEY CHECK (archive ~ '^kredit-[0-9]{8}T[0-9]{6}Z\.dump\.gz$'),
    sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    size_bytes bigint NOT NULL CHECK (size_bytes > 0),
    completed_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE app.backup_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.backup_runs FORCE ROW LEVEL SECURITY;
REVOKE ALL ON app.backup_runs FROM PUBLIC, kredit_app, kredit_worker;

-- Zero means no backup has ever been recorded, so the age alert fires.
-- +goose StatementBegin
CREATE FUNCTION app.backup_metrics()
RETURNS TABLE(metric text, value double precision)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, app
SET row_security = off
AS $$
    SELECT 'backup_last_success_timestamp_seconds'::text, COALESCE(extract(epoch FROM max(completed_at)), 0)::double precision FROM app.backup_runs
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION app.backup_metrics() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.backup_metrics() TO kredit_app;

-- +goose Down
DROP FUNCTION app.backup_metrics();
DROP TABLE app.backup_runs;
