-- +goose Up
-- The background worker reads saved provider connections at startup and when it
-- sends messages. It gets exactly those rows, still encrypted, and nothing else
-- from the settings table.
-- +goose StatementBegin
CREATE FUNCTION app.connection_setting(p_key text) RETURNS SETOF app.platform_settings
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT * FROM app.platform_settings WHERE key=p_key AND key LIKE 'integrations.%'
$$;
REVOKE ALL ON FUNCTION app.connection_setting(text) FROM PUBLIC;

-- Counts one public opening of an invitation link. False means the link has
-- been opened too often in the current window.
ALTER TABLE app.buyer_invitations ADD COLUMN lookup_window_started_at timestamptz;
CREATE FUNCTION app.record_invitation_lookup(p_invitation uuid,p_limit integer,p_window_seconds integer) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,app AS $$
DECLARE fresh timestamptz:=clock_timestamp()-make_interval(secs=>GREATEST(p_window_seconds,60));
BEGIN
 UPDATE app.buyer_invitations SET
  lookup_attempts=CASE WHEN lookup_window_started_at>fresh THEN lookup_attempts+1 ELSE 1 END,
  lookup_window_started_at=CASE WHEN lookup_window_started_at>fresh THEN lookup_window_started_at ELSE clock_timestamp() END
 WHERE id=p_invitation AND (lookup_window_started_at IS NULL OR lookup_window_started_at<=fresh OR lookup_attempts<LEAST(p_limit,100));
 RETURN FOUND;
END $$;
REVOKE ALL ON FUNCTION app.record_invitation_lookup(uuid,integer,integer) FROM PUBLIC;

-- True when the signed-in person already has a business of this name that they
-- may no longer act for. It answers only about the caller's own businesses.
CREATE FUNCTION app.unavailable_business_match(p_legal_name text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT EXISTS(SELECT 1 FROM app.businesses b
  WHERE lower(btrim(regexp_replace(b.legal_name,'\s+',' ','g')))=lower(btrim(regexp_replace(p_legal_name,'\s+',' ','g')))
  AND (b.owner_user_id=app.current_user_id() OR EXISTS(SELECT 1 FROM app.business_representatives r JOIN app.persons p ON p.id=r.person_id WHERE r.business_id=b.id AND p.user_id=app.current_user_id()))
  AND (b.status IN ('suspended','closed') OR (b.organization_id IS NOT NULL AND NOT app.can_purchase(b.id))))
$$;
REVOKE ALL ON FUNCTION app.unavailable_business_match(text) FROM PUBLIC;

DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_app') THEN
  GRANT EXECUTE ON FUNCTION app.connection_setting(text),app.record_invitation_lookup(uuid,integer,integer),app.unavailable_business_match(text) TO kredit_app;
 END IF;
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_worker') THEN GRANT EXECUTE ON FUNCTION app.connection_setting(text) TO kredit_worker; END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Invitation and settings boundaries require forward recovery'; END $$;
-- +goose StatementEnd
