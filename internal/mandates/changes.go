package mandates

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"kredit/internal/db"
)

// Change is a cancelled or restored permission that has not yet reached every
// sale and credit line that uses it.
type Change struct {
	ID, MandateID, Kind, ReplacementID, UserID, Reason string
}

const (
	ChangeCancel  = "cancel"
	ChangeRestore = "restore"
)

var ErrChangeUnfinished = errors.New("an earlier change to this bank permission is still being saved")

// ChangeStore finds and closes the change saved with a permission's first local
// step, so that a repeat completes it instead of starting another one.
type ChangeStore interface {
	// OpenChange matches a change by its own or its original permission's ID.
	OpenChange(ctx context.Context, userID, id string) (Change, bool, error)
	FinishChange(ctx context.Context, change Change) error
}

type changeStore struct{ pool *pgxpool.Pool }

func (s changeStore) OpenChange(ctx context.Context, userID, id string) (Change, bool, error) {
	var c Change
	err := (&db.ScopedDatabase{Pool: s.pool}).QueryRow(db.WithTenantContext(ctx, userID, ""), `SELECT id::text,mandate_id::text,kind,COALESCE(replacement_id::text,''),user_id::text,COALESCE(reason,'') FROM app.mandate_changes WHERE $1 IN (id::text,mandate_id::text) AND finished_at IS NULL`, id).Scan(&c.ID, &c.MandateID, &c.Kind, &c.ReplacementID, &c.UserID, &c.Reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return Change{}, false, nil
	}
	return c, err == nil, err
}

func (s changeStore) FinishChange(ctx context.Context, change Change) error {
	_, err := (&db.ScopedDatabase{Pool: s.pool}).Exec(db.WithTenantContext(ctx, change.UserID, ""), `UPDATE app.mandate_changes SET finished_at=now() WHERE id=$1::uuid AND finished_at IS NULL`, change.ID)
	return err
}

func (p *PostgresProvider) OpenChange(ctx context.Context, userID, id string) (Change, bool, error) {
	return changeStore{p.pool}.OpenChange(ctx, userID, id)
}
func (p *PostgresProvider) FinishChange(ctx context.Context, change Change) error {
	return changeStore{p.pool}.FinishChange(ctx, change)
}
func (r *Router) OpenChange(ctx context.Context, userID, id string) (Change, bool, error) {
	return changeStore{r.pool}.OpenChange(ctx, userID, id)
}
func (r *Router) FinishChange(ctx context.Context, change Change) error {
	return changeStore{r.pool}.FinishChange(ctx, change)
}

// recordRestore must share the transaction that saves the replacement: from that
// moment every record on the ended permission has somewhere to move.
func recordRestore(ctx context.Context, tx pgx.Tx, endedID string, replacement Mandate) error {
	_, err := tx.Exec(ctx, `INSERT INTO app.mandate_changes(mandate_id,kind,replacement_id,user_id) VALUES($1::uuid,'restore',$2::uuid,$3::uuid)`, endedID, replacement.ID, replacement.UserID)
	return err
}
