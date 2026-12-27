package platformops

import (
	"context"
	"os"
	"testing"
	"time"

	"kredit/internal/db"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Account controls run under the restricted application role, where row rules
// once hid every account from the administrators who act on them.
func TestAccountControlsWorkUnderTheApplicationRole(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" || os.Getenv("KREDIT_TEST_APP_DATABASE_URL") == "" {
		t.Skip("isolated integration database required")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	runtime, err := db.OpenAsRole(ctx, os.Getenv("KREDIT_TEST_APP_DATABASE_URL"), "kredit_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Close)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	operator, person, org, session := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{operator, person} {
		exec(`INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, id, id+"@controls.test")
	}
	exec(`INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'platform_admin',$1::uuid,'Isolated control fixture')`, operator)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `UPDATE app.platform_role_assignments SET revoked_at=now() WHERE user_id=$1::uuid`, operator)
	})
	exec(`INSERT INTO app.organizations(id,legal_name,business_type,business_address,industry) VALUES($1::uuid,'Control fixture','limited_company','Lagos','retail')`, org)
	exec(`INSERT INTO app.sessions(id,user_id,token_hash,authentication_level,expires_at) VALUES($1::uuid,$2::uuid,decode(md5($1::text),'hex'),'AAL1',now()+interval '1 day')`, session, person)

	store := NewStore(runtime.Raw())
	ctx = db.WithTenantContext(ctx, operator, "")
	run := func(kind, targetType, target string) Command {
		t.Helper()
		in := CommandInput{Type: kind, TargetType: targetType, TargetID: target, Reason: "Isolated control fixture", IdempotencyKey: uuid.NewString()}
		if kind == "place_risk_hold" {
			in.Scope, in.ExpiresAt = "collection", time.Now().Add(time.Hour)
		}
		preview, err := store.PreviewCommand(ctx, in)
		if err != nil {
			t.Fatalf("preview %s: %v", kind, err)
		}
		in.ExpectedVersion = preview.CurrentVersion
		command, err := store.ExecuteCommand(ctx, operator, in)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		return command
	}
	status := func(want, table, id string) {
		t.Helper()
		var got string
		if err := admin.QueryRow(ctx, `SELECT status FROM app.`+table+` WHERE id=$1::uuid`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("%s is %q, want %q (%v)", table, got, want, err)
		}
	}
	suspension := func(target string) (id string) {
		t.Helper()
		if err := admin.QueryRow(ctx, `SELECT id::text FROM app.platform_suspensions WHERE target_id=$1::uuid AND lifted_at IS NULL`, target).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	run("suspend_user", "user", person)
	status("suspended", "users", person)
	var ended bool
	if err := admin.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM app.sessions WHERE id=$1::uuid`, session).Scan(&ended); err != nil || !ended {
		t.Fatalf("a suspended person kept a session: %v", err)
	}
	run("restore_user", "user", suspension(person))
	status("active", "users", person)
	run("suspend_organization", "organization", org)
	status("suspended", "organizations", org)
	run("restore_organization", "organization", suspension(org))

	run("place_risk_hold", "buyer", person)
	held, err := store.ActiveHold(context.Background(), "buyer", person, "collection")
	if err != nil || !held {
		t.Fatalf("a hold must be found without a signed-in person: %v %v", held, err)
	}
}
