package platformops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestExternalIntentIsDurableAndClaimedOnce(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("isolated seeded integration database required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// Immutable command evidence is intentionally retained only in the isolated
	// audit database. This fixture does not invoke a provider or change balances.
	key := fmt.Sprintf("external-intent-%d", time.Now().UnixNano())
	var actor, obligation, reservation, attempt string
	if err = pool.QueryRow(ctx, `INSERT INTO app.users(normalized_email) VALUES($1) RETURNING id::text`, key+"@example.test").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'platform_admin',$1::uuid,'Isolated command fixture')`, actor); err != nil {
		t.Fatal(err)
	}
	if err = pool.QueryRow(ctx, `SELECT id::text FROM app.obligations ORDER BY activated_at,id LIMIT 1`).Scan(&obligation); err != nil {
		t.Fatal("seed the isolated audit database before running this test: ", err)
	}
	if err = pool.QueryRow(ctx, `INSERT INTO app.collection_reservations(obligation_id,outstanding_snapshot_version,reserved_amount_kobo,state,expires_at,idempotency_key) VALUES($1::uuid,1,1,'RELEASED',now(),$2) RETURNING id::text`, obligation, key).Scan(&reservation); err != nil {
		t.Fatal(err)
	}
	if err = pool.QueryRow(ctx, `INSERT INTO app.collection_attempts(reservation_id,obligation_id,provider,external_reference,requested_amount_kobo,state) VALUES($1::uuid,$2::uuid,'isolated-fixture',$3,1,'FAILED') RETURNING id::text`, reservation, obligation, key).Scan(&attempt); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO app.collection_attempt_index(attempt_id,external_reference,obligation_id) VALUES($1::uuid,$2,$3::uuid)`, attempt, key, obligation); err != nil {
		t.Fatal(err)
	}
	var supplier string
	if err = pool.QueryRow(ctx, `SELECT supplier_organization_id::text FROM app.obligations WHERE id=$1::uuid`, obligation).Scan(&supplier); err != nil {
		t.Fatal(err)
	}
	// The application's own role: the operator belongs to neither business.
	config := pool.Config().Copy()
	config.ConnConfig.RuntimeParams["role"] = "kredit_app"
	appPool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer appPool.Close()
	store := NewStore(appPool)
	in := CommandInput{Type: "retry_collection", TargetType: "collection", TargetID: attempt, Reason: "Isolated retry safety fixture", ExpectedVersion: 1, IdempotencyKey: key}
	misdirected := in
	misdirected.OrganizationID = "00000000-0000-7000-8000-000000000009"
	if _, won, err := store.BeginExternalCommand(ctx, actor, misdirected); err == nil || won {
		t.Fatal("a command was recorded against a business that does not own the debit")
	}
	var claimed atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, won, err := store.BeginExternalCommand(ctx, actor, in)
			if err != nil {
				t.Error(err)
			}
			if won {
				claimed.Add(1)
			}
		})
	}
	wg.Wait()
	if claimed.Load() != 1 {
		t.Fatalf("provider action claimed %d times", claimed.Load())
	}
	saved, found, err := NewStore(pool).ReplayCommand(ctx, actor, in)
	if err != nil || !found || saved.State != "PREVIEWED" {
		t.Fatalf("intent did not survive restart: %+v %v", saved, err)
	}
	other := in
	other.IdempotencyKey += "-new"
	if _, won, err := store.BeginExternalCommand(ctx, actor, other); err == nil || won {
		t.Fatal("new key repeated unresolved external action")
	}
	changed := in
	changed.Reason = "Changed operation must be refused"
	if _, won, err := store.BeginExternalCommand(ctx, actor, changed); err == nil || won {
		t.Fatal("changed intent reused old key")
	}
	in.ExternalResult = map[string]any{"id": attempt, "state": "FAILED"}
	completed, err := store.FinishExternalCommand(ctx, actor, in)
	if err != nil || completed.State != "APPLIED" || completed.ID != saved.ID || completed.OrganizationID != supplier {
		t.Fatalf("result was not attached to original intent: %+v %v", completed, err)
	}
	if _, err = store.FinishExternalCommand(ctx, actor, in); err != nil {
		t.Fatal(err)
	}
	var outcomes int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM app.operations_command_events WHERE command_id=$1::uuid AND state='APPLIED'`, saved.ID).Scan(&outcomes); err != nil || outcomes != 1 {
		t.Fatalf("duplicate terminal outcomes: %d %v", outcomes, err)
	}
	// Proof that nothing was sent frees the debit at once.
	refused := in
	refused.IdempotencyKey, refused.ExternalResult = key+"-refused", nil
	if _, won, err := store.BeginExternalCommand(ctx, actor, refused); err != nil || !won {
		t.Fatalf("claim: %v", err)
	}
	if rejected, err := store.RejectExternalCommand(ctx, actor, refused, "retry is not yet eligible"); err != nil || rejected.State != "REJECTED" {
		t.Fatalf("refusal was not recorded: %+v %v", rejected, err)
	}
	if _, err := store.FinishExternalCommand(ctx, actor, in); err != nil {
		t.Fatal(err)
	}
	refused.ExternalResult = map[string]any{"state": "SUBMITTED"}
	if _, err := store.FinishExternalCommand(ctx, actor, refused); err == nil {
		t.Fatal("a refused command later reported a result")
	}
	// Without a result, a command blocks the next one only for five minutes.
	unanswered := in
	unanswered.IdempotencyKey, unanswered.ExternalResult = key+"-unanswered", nil
	if _, won, err := store.BeginExternalCommand(ctx, actor, unanswered); err != nil || !won {
		t.Fatalf("a refused command still blocks: %v", err)
	}
	if _, won, err := store.BeginExternalCommand(ctx, actor, other); !errors.Is(err, ErrOperationUnfinished) || won {
		t.Fatalf("two operations at once: %v", err)
	}
	// History is immutable, so its age is changed with the triggers off.
	aging, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = aging.Rollback(ctx) }()
	if _, err = aging.Exec(ctx, `SET LOCAL session_replication_role=replica`); err != nil {
		t.Fatal(err)
	}
	if _, err = aging.Exec(ctx, `UPDATE app.operations_commands SET created_at=now()-interval '6 minutes' WHERE target_id=$1`, attempt); err != nil {
		t.Fatal(err)
	}
	if err = aging.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	recovery := in
	recovery.IdempotencyKey, recovery.ExternalResult = key+"-recovery", nil
	if _, won, err := store.BeginExternalCommand(ctx, actor, recovery); err != nil || !won {
		t.Fatalf("an unanswered operation can never be recovered: %v", err)
	}
	if _, err = pool.Exec(ctx, `UPDATE app.platform_role_assignments SET revoked_at=now() WHERE user_id=$1::uuid`, actor); err != nil {
		t.Fatal(err)
	}
	if _, won, err := store.BeginExternalCommand(ctx, actor, other); err == nil || won {
		t.Fatal("revoked operator claimed a provider action")
	}
}
