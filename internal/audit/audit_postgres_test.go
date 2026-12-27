//go:build integration

package audit

import (
	"context"
	"errors"
	"kredit/internal/db"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresActivityAllowsMissingRequestID(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" {
		t.Skip("integration database required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var org string
	if err = pool.QueryRow(ctx, `INSERT INTO app.organizations(legal_name,business_type,business_address,industry) VALUES('Audit event org','limited_company','Lagos','retail') RETURNING id::text`).Scan(&org); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, `DELETE FROM app.audit_events WHERE organization_id=$1::uuid;DELETE FROM app.organizations WHERE id=$1::uuid`, org)
	app, err := db.OpenAsRole(ctx, os.Getenv("APP_DATABASE_URL"), "kredit_app")
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	s := NewPostgresStore(app.Raw())
	e := s.Append(Event{OrganizationID: org, Action: "system.reconciled", ResourceType: "system"})
	if e.ID == "" {
		t.Fatal("event with no request id was dropped")
	}
	if _, err = s.ReadForOrganization(ctx, org, ""); err == nil {
		t.Fatal("events were returned to an unidentified reader")
	}
	reader := db.WithTenantContext(ctx, uuid.NewString(), org)
	items, err := s.ReadForOrganization(reader, org, "")
	if err != nil || len(items) < 1 || items[0].ID != e.ID || items[0].RequestID != "" {
		t.Fatalf("events=%+v %v", items, err)
	}
	older, err := s.ReadForOrganization(reader, org, e.ID)
	if err != nil || len(older) != len(items)-1 {
		t.Fatalf("next page=%+v %v", older, err)
	}
	if _, err = s.ReadForOrganization(reader, org, uuid.NewString()); !errors.Is(err, ErrPageNotFound) {
		t.Fatalf("unknown page: %v", err)
	}
	if _, err = s.Record(ctx, Event{OrganizationID: "not-an-id", Action: "system.reconciled", ResourceType: "system"}); err == nil {
		t.Fatal("an unsaved event was reported as recorded")
	}
}
