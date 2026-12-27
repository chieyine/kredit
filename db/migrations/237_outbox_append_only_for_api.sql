-- +goose Up
-- The API only adds events. Their contents cover every business, and only the
-- background worker delivers them, so the API may no longer read a message or
-- change its state. The columns it keeps are those its own screens look up.
CREATE FUNCTION app.matching_outbox_event(p_key text, p_aggregate_type text, p_aggregate_id text, p_event_type text, p_payload jsonb) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app,pg_temp AS $$
  SELECT e.id FROM app.outbox_events e
  WHERE e.idempotency_key=p_key AND e.aggregate_type=p_aggregate_type AND e.aggregate_id=p_aggregate_id
    AND e.event_type=p_event_type AND e.payload=p_payload
$$;
COMMENT ON FUNCTION app.matching_outbox_event(text,text,text,text,jsonb) IS 'Identity of an already saved event, only for a caller that presents the same event.';
REVOKE ALL ON FUNCTION app.matching_outbox_event(text,text,text,text,jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.matching_outbox_event(text,text,text,text,jsonb) TO kredit_app,kredit_worker;
REVOKE ALL ON app.outbox_events FROM kredit_app;
GRANT INSERT, SELECT(id,idempotency_key,state) ON app.outbox_events TO kredit_app;

-- +goose Down
GRANT SELECT,INSERT,UPDATE ON app.outbox_events TO kredit_app;
DROP FUNCTION app.matching_outbox_event(text,text,text,text,jsonb);
