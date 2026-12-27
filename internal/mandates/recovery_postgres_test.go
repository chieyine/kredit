package mandates

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"kredit/internal/db"
)

// hostedRemote answers with a permission the customer has not approved yet.
type hostedRemote struct {
	*MockProvider
	name     string
	answer   Mandate
	onCreate func()
}

func (p *hostedRemote) Name() string { return p.name }
func (p *hostedRemote) CreateAuthorizationSession(_ context.Context, in AuthorizationInput) (Mandate, error) {
	if p.onCreate != nil {
		p.onCreate()
	}
	p.answer = Mandate{ProviderID: "remote-" + in.Reference, Reference: in.Reference, Status: Pending, AmountCeiling: in.AmountCeiling, Variable: true, EndsAt: time.Now().AddDate(1, 0, 0)}
	return p.answer, nil
}
func (p *hostedRemote) GetMandate(context.Context, string) (Mandate, error) { return p.answer, nil }

func TestPendingPermissionsAndRecoveryAreRecordedCorrectly(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("APP_DATABASE_URL") == "" {
		t.Skip("integration database required")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	app, err := db.OpenAsRole(ctx, os.Getenv("APP_DATABASE_URL"), "kredit_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	buyer, operator := uuid.NewString(), uuid.NewString()
	var business string
	for _, id := range []string{buyer, operator} {
		if _, err = pool.Exec(ctx, `INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, id, id+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = pool.Exec(ctx, `INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'platform_admin',$1::uuid,'Mandate recovery test')`, operator); err != nil {
		t.Fatal(err)
	}
	if err = pool.QueryRow(ctx, `INSERT INTO app.businesses(owner_user_id,legal_name,business_type,business_address,industry) VALUES($1::uuid,'Buyer','limited_company','Test','Test') RETURNING id::text`, buyer).Scan(&business); err != nil {
		t.Fatal(err)
	}
	remote := &hostedRemote{MockProvider: NewMockProvider(), name: "recovery-" + buyer[:8]}
	p := NewPostgresProviderWithRemote(app.Raw(), remote)

	// The customer's browser goes away while the provider is answering.
	request, leave := context.WithCancel(ctx)
	remote.onCreate = leave
	created, err := p.CreateAuthorizationSession(request, AuthorizationInput{UserID: buyer, BusinessID: business, AmountCeiling: 50000, Purpose: "first"})
	if err != nil {
		t.Fatalf("a created permission was not recorded after the caller left: %v", err)
	}
	remote.onCreate = nil

	notices := func() (count int) {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM app.outbox_events WHERE aggregate_type='payment_mandate' AND aggregate_id=$1 AND payload->>'event'='MANDATE_REVOKED'`, created.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	remote.answer.Status, remote.answer.InactiveOnly = Paused, true
	if m, err := p.GetMandate(ctx, created.ProviderID); err != nil || m.Status != Pending || notices() != 0 {
		t.Fatalf("a permission never approved was reported as revoked: %+v %v notices=%d", m.Status, err, notices())
	}
	remote.answer.Status, remote.answer.InactiveOnly = Active, false
	if m, err := p.GetMandate(ctx, created.ProviderID); err != nil || m.Status != Active {
		t.Fatalf("approval was not recorded: %+v %v", m.Status, err)
	}
	remote.answer.Status, remote.answer.InactiveOnly = Paused, true
	if m, err := p.GetMandate(ctx, created.ProviderID); err != nil || m.Status != Paused || notices() != 1 {
		t.Fatalf("a real deactivation was hidden: %+v %v notices=%d", m.Status, err, notices())
	}

	// More interrupted requests than one page, two of them at the same moment.
	started := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	ids := map[string]bool{}
	var last string
	for i := range AttemptLimit + 4 {
		id, reference := uuid.NewString(), strings.ReplaceAll(uuid.NewString(), "-", "")
		input := fmt.Sprintf(`{"UserID":%q,"BusinessID":%q,"AmountCeiling":50000,"Reference":%q}`, buyer, business, reference)
		if _, err = pool.Exec(ctx, `INSERT INTO app.mandate_authorization_intents(id,user_id,business_id,provider,purpose,reference,input,created_at) VALUES($1::uuid,$2::uuid,$3::uuid,$4,$5,$6,$7::jsonb,$8)`, id, buyer, business, remote.name, fmt.Sprintf("purpose-%d", i), reference, input, started.Add(time.Duration(i/2)*time.Second)); err != nil {
			t.Fatal(err)
		}
		ids[id], last = true, id
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM app.mandate_authorization_intents WHERE business_id=$1::uuid AND state='STARTED'`, business)
	})
	seen := map[string]int{}
	next, pages := "", 0
	for {
		cursor, err := ParseAttemptCursor(next)
		if err != nil {
			t.Fatal(err)
		}
		items, err := p.ListAuthorizationAttempts(ctx, operator, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if items, next = MergeAttempts(items); len(items) > attemptPage {
			t.Fatalf("page has %d rows", len(items))
		}
		for _, item := range items {
			seen[item.ID]++
		}
		if pages++; next == "" || pages > 50 {
			break
		}
	}
	for id := range ids {
		if seen[id] != 1 {
			t.Fatalf("attempt %s was listed %d times", id, seen[id])
		}
	}

	if err = p.ResolveAuthorizationAttempt(ctx, operator, last, "not_created", "", "  Provider dashboard has no such mandate  "); err != nil {
		t.Fatal(err)
	}
	var linked, reference string
	if err = pool.QueryRow(ctx, `SELECT id::text,reference FROM app.mandate_authorization_intents WHERE business_id=$1::uuid AND state='STARTED' ORDER BY created_at LIMIT 1`, business).Scan(&linked, &reference); err != nil {
		t.Fatal(err)
	}
	remote.answer = Mandate{ProviderID: "found-" + reference, Reference: reference, Status: Active, AmountCeiling: 50000, Variable: true, EndsAt: time.Now().AddDate(1, 0, 0)}
	if err = p.ResolveAuthorizationAttempt(ctx, operator, linked, "link", "found-"+reference, "Matched the reference in the provider dashboard"); err != nil {
		t.Fatal(err)
	}
	for id, action := range map[string]string{last: "not_created", linked: "link"} {
		var actor, recorded, note string
		if err = pool.QueryRow(ctx, `SELECT a.actor_user_id::text,a.metadata->>'action',i.resolution_note FROM app.audit_events a JOIN app.mandate_authorization_intents i ON i.id::text=a.resource_id WHERE a.action='mandate_authorization.recovered' AND a.resource_id=$1`, id).Scan(&actor, &recorded, &note); err != nil {
			t.Fatalf("%s left no audit record: %v", action, err)
		}
		if actor != operator || recorded != action || note != strings.TrimSpace(note) {
			t.Fatalf("audit record: actor=%s action=%s note=%q", actor, recorded, note)
		}
	}
}
