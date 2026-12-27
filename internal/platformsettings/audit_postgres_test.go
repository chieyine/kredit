package platformsettings

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"kredit/internal/audit"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSettingAndItsAuditEventAreSavedTogether(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("integration database required")
	}
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["role"] = "kredit_app"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := NewPostgresStore(pool, nil, nil)
	before, err := store.GetGovernance(ctx)
	if err != nil {
		t.Skip("governance is not initialized in this database")
	}
	reference := uuid.NewString()
	event := audit.Event{Action: "governance_mode.updated", ResourceType: "platform_governance", RequestID: reference, Metadata: map[string]string{"mode": before.Mode}}
	if _, err = store.SetGovernance(audit.Attach(ctx, event), "", before.Mode, "Isolated audit fixture"); err != nil {
		t.Fatal(err)
	}
	var metadata []byte
	if err = pool.QueryRow(ctx, `SELECT metadata FROM app.audit_events WHERE request_id=$1`, reference).Scan(&metadata); err != nil {
		t.Fatal("the change has no audit event: ", err)
	}
	var saved map[string]string
	if err = json.Unmarshal(metadata, &saved); err != nil || saved["previous_mode"] != before.Mode {
		t.Fatalf("audit metadata %s %v", metadata, err)
	}
	// An event that cannot be saved stops the change.
	event.Outcome = "not-an-outcome"
	if _, err = store.SetGovernance(audit.Attach(ctx, event), "", before.Mode, "Must not be saved"); err == nil {
		t.Fatal("the change was saved without its audit event")
	}
	if after, err := store.GetGovernance(ctx); err != nil || after.Reason != "Isolated audit fixture" {
		t.Fatalf("unaudited change persisted: %+v %v", after, err)
	}
}
