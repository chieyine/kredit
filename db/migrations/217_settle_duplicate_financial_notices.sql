-- +goose Up
-- The request handler already queued these messages. The database's own copy was
-- refused on every retry because its wording differed, which kept the delivery
-- alert on. A business notice is stored under its ID plus the owner's.
UPDATE app.outbox_events e SET state='published',published_at=now(),last_error=NULL,processing_started_at=NULL
WHERE e.aggregate_type='financial_notice' AND e.state='failed'
AND e.last_error LIKE '%different or unverifiable intent%'
AND EXISTS(SELECT 1 FROM app.notifications n
 WHERE n.template=e.payload#>>'{notification,Type}'
 AND n.event_reference=(e.payload#>>'{notification,ID}')||CASE WHEN e.payload#>>'{notification,RecipientID}'='' THEN ':'||n.recipient_id::text ELSE '' END);

-- +goose Down
SELECT 1;
