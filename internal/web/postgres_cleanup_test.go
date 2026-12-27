package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// closeTestOperator takes away everything a test operator could still use.
// The account row stays, closed: the append-only audit and settings history
// point at it, and the database refuses to delete either.
func closeTestOperator(t *testing.T, pool *pgxpool.Pool, userID, challengeID string) {
	t.Helper()
	for _, step := range []struct{ query, id string }{
		{`DELETE FROM app.platform_role_assignments WHERE user_id=$1::uuid`, userID},
		{`DELETE FROM app.mfa_methods WHERE user_id=$1::uuid`, userID},
		{`DELETE FROM app.sessions WHERE user_id=$1::uuid`, userID},
		{`DELETE FROM app.otp_challenges WHERE id=$1::uuid`, challengeID},
		{`UPDATE app.users SET status='closed' WHERE id=$1::uuid`, userID},
	} {
		if _, err := pool.Exec(context.Background(), step.query, step.id); err != nil {
			// On a new database this operator is the only owner, and the
			// database rightly refuses to leave the platform without one.
			if strings.Contains(err.Error(), "retain an active owner without an expiry") {
				t.Logf("kept the only owner: %v", err)
				continue
			}
			t.Errorf("clean up %q: %v", step.query, err)
		}
	}
}

// restoreWebsiteSettings puts back the public pages a test publishes over.
func restoreWebsiteSettings(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var before json.RawMessage
	const all = `SELECT COALESCE(jsonb_agg(to_jsonb(s)),'[]'::jsonb) FROM app.platform_settings s WHERE key LIKE 'website.%'`
	if err := pool.QueryRow(context.Background(), all).Scan(&before); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err = tx.Exec(ctx, `DELETE FROM app.platform_settings WHERE key LIKE 'website.%'`); err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO app.platform_settings SELECT * FROM jsonb_populate_recordset(NULL::app.platform_settings,$1::jsonb)`, before)
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			t.Errorf("restore website pages: %v", err)
		}
	})
}
