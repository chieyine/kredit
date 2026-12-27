package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"kredit/internal/platform/logging"
	"kredit/internal/platform/txcleanup"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Event struct {
	ID                  string
	AggregateType       string
	AggregateID         string
	EventType           string
	Payload             json.RawMessage
	IdempotencyKey      string
	State               string
	Attempts            int
	AvailableAt         time.Time
	LastError           string
	CreatedAt           time.Time
	PublishedAt         *time.Time
	ProcessingStartedAt *time.Time
}

// Store is deliberately transaction-first: domain code appends an event with
// the same pgx transaction that changes the aggregate, then a worker publishes
// it asynchronously. This removes the dual-write failure mode.
type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func AppendTx(ctx context.Context, tx pgx.Tx, event Event) (string, error) {
	var s Store
	return s.AppendTx(ctx, tx, event)
}

func (s *Store) AppendTx(ctx context.Context, tx pgx.Tx, event Event) (string, error) {
	if tx == nil {
		return "", errors.New("outbox transaction is required")
	}
	if event.AggregateType == "" || event.AggregateID == "" || event.EventType == "" || event.IdempotencyKey == "" || !json.Valid(event.Payload) {
		return "", errors.New("outbox aggregate, event, key, and valid payload are required")
	}
	var id string
	err := tx.QueryRow(ctx, `
		INSERT INTO app.outbox_events (aggregate_type, aggregate_id, event_type, payload, idempotency_key)
		VALUES ($1,$2,$3,$4::jsonb,$5)
		ON CONFLICT (idempotency_key) DO NOTHING
		RETURNING id::text`, event.AggregateType, event.AggregateID, event.EventType, event.Payload, event.IdempotencyKey).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// Already saved. The API may not read events, so the database compares.
		var saved *string
		if err = tx.QueryRow(ctx, `SELECT app.matching_outbox_event($1,$2,$3,$4,$5::jsonb)::text`, event.IdempotencyKey, event.AggregateType, event.AggregateID, event.EventType, event.Payload).Scan(&saved); err == nil {
			if saved == nil {
				return "", errors.New("outbox idempotency key was reused for a different event")
			}
			return *saved, nil
		}
	}
	if err != nil {
		return "", fmt.Errorf("append outbox event: %w", err)
	}
	return id, nil
}

func (s *Store) Claim(ctx context.Context, limit int) (claimed []Event, retErr error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("outbox database is not configured")
	}
	if limit <= 0 || limit > 500 {
		return nil, errors.New("outbox claim limit must be between 1 and 500")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer txcleanup.Finish(ctx, tx, &retErr)
	// Recovery obeys the same batch bound and nonblocking row-lock policy as
	// claiming. A locked expired event must not stop unrelated pending work.
	// The existing processing_started_at partial index supports this scan.
	// An event that keeps outliving its lease waits as long as one that keeps
	// failing, so it cannot take a worker down every ten minutes for ever.
	if _, err := tx.Exec(ctx, `
		WITH expired AS (
		    SELECT id FROM app.outbox_events
		    WHERE state='processing'
		      AND processing_started_at < now() - interval '10 minutes'
		    ORDER BY processing_started_at, id
		    LIMIT $1
		    FOR UPDATE SKIP LOCKED
		)
		UPDATE app.outbox_events e
		SET state='failed',
		    available_at=CASE WHEN e.attempts >= $2 THEN now() + make_interval(secs => $3) ELSE now() END,
		    last_error=COALESCE(e.last_error, 'processing lease expired'),
		    processing_started_at=NULL
		FROM expired WHERE e.id=expired.id`, limit, extendedDelayAttempts, extendedDelay.Seconds()); err != nil {
		return nil, fmt.Errorf("recover expired outbox claims: %w", err)
	}
	rows, err := tx.Query(ctx, `
		WITH due AS (
		    SELECT id FROM app.outbox_events
		    WHERE state IN ('pending','failed') AND available_at <= now()
		    ORDER BY created_at, id
		    FOR UPDATE SKIP LOCKED
		    LIMIT $1
		), claimed AS (
		    UPDATE app.outbox_events e
		    SET state='processing', attempts=e.attempts+1, processing_started_at=now()
		    FROM due WHERE e.id=due.id
		    RETURNING e.*
		)
		SELECT id::text, aggregate_type, aggregate_id, event_type, payload, idempotency_key, state, attempts, available_at, COALESCE(last_error,''), created_at, published_at, processing_started_at
		FROM claimed ORDER BY created_at, id`, limit)
	if err != nil {
		return nil, err
	}
	events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return events, nil
}

// Completion is fenced to the exact claim. A slow publisher must not overwrite
// an event that another worker reclaimed after its processing lease expired.
var ErrClaimLost = errors.New("outbox processing claim is no longer current")

func (s *Store) MarkPublished(ctx context.Context, event Event) error {
	if s == nil || s.pool == nil || event.ID == "" || event.ProcessingStartedAt == nil {
		return errors.New("outbox database and processing claim are required")
	}
	command, err := s.pool.Exec(ctx, `UPDATE app.outbox_events SET state='published',published_at=now(),last_error=NULL,processing_started_at=NULL WHERE id=$1::uuid AND state='processing' AND attempts=$2 AND processing_started_at=$3`, event.ID, event.Attempts, event.ProcessingStartedAt)
	if err != nil {
		return err
	}
	if command.RowsAffected() != 1 {
		return ErrClaimLost
	}
	return nil
}

// Release returns claimed events that were never attempted. The attempt is not
// counted, and the same fence as completion protects a newer claim.
func (s *Store) Release(ctx context.Context, events []Event) error {
	if s == nil || s.pool == nil {
		return errors.New("outbox database is required")
	}
	ids, attempts, started := make([]string, len(events)), make([]int, len(events)), make([]*time.Time, len(events))
	for i, event := range events {
		ids[i], attempts[i], started[i] = event.ID, event.Attempts, event.ProcessingStartedAt
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE app.outbox_events e
		SET state=CASE WHEN e.attempts > 1 THEN 'failed' ELSE 'pending' END, attempts=e.attempts-1, processing_started_at=NULL
		FROM unnest($1::uuid[],$2::int[],$3::timestamptz[]) AS c(id,attempts,started_at)
		WHERE e.id=c.id AND e.state='processing' AND e.attempts=c.attempts AND e.processing_started_at=c.started_at`, ids, attempts, started)
	return err
}

func (s *Store) MarkFailed(ctx context.Context, event Event, reason string, retryAt time.Time) error {
	if s == nil || s.pool == nil || event.ID == "" || event.ProcessingStartedAt == nil {
		return errors.New("outbox database and processing claim are required")
	}
	command, err := s.pool.Exec(ctx, `UPDATE app.outbox_events SET state='failed',available_at=$2,last_error=$3,processing_started_at=NULL WHERE id=$1::uuid AND state='processing' AND attempts=$4 AND processing_started_at=$5`, event.ID, retryAt, logging.SafeError(errors.New(reason)), event.Attempts, event.ProcessingStartedAt)
	if err != nil {
		return err
	}
	if command.RowsAffected() != 1 {
		return ErrClaimLost
	}
	return nil
}
