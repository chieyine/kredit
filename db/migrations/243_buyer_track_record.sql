-- +goose Up
CREATE OR REPLACE FUNCTION app.buyer_track_record(p_buyer_user_id uuid)
RETURNS TABLE(settled_count bigint, overdue_count bigint, open_dispute_count bigint)
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = app, pg_temp
AS $$
  SELECT
    COALESCE((
      SELECT count(*)
      FROM app.obligations o
      JOIN app.credit_requests c ON c.id = o.credit_request_id
      WHERE c.buyer_user_id = p_buyer_user_id
        AND o.outstanding_kobo = 0
        AND o.lifecycle_status = 'SETTLED'
    ), 0)::bigint,
    COALESCE((
      SELECT count(DISTINCT o.id)
      FROM app.obligations o
      JOIN app.credit_requests c ON c.id = o.credit_request_id
      JOIN app.repayment_schedules r ON r.obligation_id = o.id
      JOIN app.schedule_items i ON i.schedule_id = r.id
      WHERE c.buyer_user_id = p_buyer_user_id
        AND o.outstanding_kobo > 0
        AND i.state NOT IN ('PAID', 'CANCELLED')
        AND i.collection_at <= now()
    ), 0)::bigint,
    COALESCE((
      SELECT count(*)
      FROM app.disputes d
      JOIN app.obligations o ON o.id = d.obligation_id
      JOIN app.credit_requests c ON c.id = o.credit_request_id
      WHERE c.buyer_user_id = p_buyer_user_id
        AND d.state NOT IN ('RESOLVED', 'CLOSED', 'REJECTED')
    ), 0)::bigint;
$$;

GRANT EXECUTE ON FUNCTION app.buyer_track_record(uuid) TO kredit_app, kredit_worker;

-- +goose Down
DROP FUNCTION IF EXISTS app.buyer_track_record(uuid);
