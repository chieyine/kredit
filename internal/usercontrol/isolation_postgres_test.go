//go:build integration

package usercontrol

import (
	"context"
	"errors"
	"kredit/internal/db"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRecoveryAndPrivacyThroughRestrictedLogin(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("KREDIT_TEST_APP_DATABASE_URL") == "" {
		t.Skip("isolated admin and runtime fixture connections required")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	runtime, err := db.OpenAsRole(ctx, os.Getenv("KREDIT_TEST_APP_DATABASE_URL"), "kredit_app")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	user, reviewer, second := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{user, reviewer, second} {
		if _, err = admin.Exec(ctx, `INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, id, id+"@isolated-recovery.test"); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{reviewer, second} {
		if _, err = admin.Exec(ctx, `INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'platform_admin',$1::uuid,'Synthetic isolation reviewer')`, id); err != nil {
			t.Fatal(err)
		}
	}
	s := NewPostgresStore(runtime.Raw(), "synthetic-isolation-secret")
	var delivered string
	s.SetRecoveryDelivery(func(_ context.Context, r RecoveryRequest, token string) error {
		if r.TargetUserID != user {
			t.Fatal("wrong recovery subject")
		}
		delivered = token
		return nil
	})
	codes, err := s.GenerateRecoveryCodes(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.RequestRecovery(ctx, user+"@isolated-recovery.test", "email", uuid.NewString())
	if err != nil || id == "" {
		t.Fatalf("request: %s %v", id, err)
	}
	if _, err = s.AddRecoveryEvidence(ctx, id, "recovery_code", codes[0]); err != nil {
		t.Fatal(err)
	}
	recovery, err := s.AddRecoveryEvidence(ctx, id, "verified_email", "synthetic verified challenge")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ReviewRecovery(ctx, id, uuid.NewString(), "approve", "Unauthorized review", recovery.Version); err == nil {
		t.Fatal("unassigned reviewer accepted")
	}
	deliver := s.recoveryDelivery
	s.SetRecoveryDelivery(func(context.Context, RecoveryRequest, string) error {
		// The approval is already saved and nothing is locked while sending.
		if _, err := admin.Exec(ctx, `SELECT id FROM app.account_recovery_requests WHERE id=$1::uuid AND state='COOLING_OFF' FOR UPDATE NOWAIT`, id); err != nil {
			t.Errorf("delivery held a lock: %v", err)
		}
		return errors.New("message provider unavailable")
	})
	if _, _, err = s.ReviewRecovery(ctx, id, reviewer, "approve", "Synthetic identity verified", recovery.Version); err == nil {
		t.Fatal("an undelivered approval was accepted")
	}
	if recovery, err = s.Recovery(db.WithTenantContext(ctx, reviewer, ""), id); err != nil || recovery.State != RecoveryPendingReview {
		t.Fatalf("a failed delivery did not return to review: %+v %v", recovery, err)
	}
	s.SetRecoveryDelivery(deliver)
	recovery, _, err = s.ReviewRecovery(ctx, id, reviewer, "approve", "Synthetic identity verified", recovery.Version)
	if err != nil {
		t.Fatal(err)
	}
	// A crash between saving and sending brings the request back to reviewers.
	if _, err = admin.Exec(ctx, `UPDATE app.account_recovery_requests SET delivery_state='sending',reviewed_at=now()-interval '6 minutes' WHERE id=$1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	waiting, _, err := s.ListRecoveries(db.WithTenantContext(ctx, reviewer, ""), RecoveryPendingReview, "")
	if err != nil || !slices.ContainsFunc(waiting, func(r RecoveryRequest) bool { return r.ID == id }) {
		t.Fatalf("an undelivered approval disappeared: %v", err)
	}
	recovery, token, err := s.ReviewRecovery(ctx, id, reviewer, "approve", "Synthetic identity verified", recovery.Version)
	if err != nil || token == "" || token != delivered {
		t.Fatalf("review: %v", err)
	}
	if _, err = s.CompleteRecovery(ctx, id, token); err == nil {
		t.Fatal("cooling off bypassed")
	}
	if _, err = admin.Exec(ctx, `UPDATE app.account_recovery_requests SET cooling_off_until=now()-interval '1 minute' WHERE id=$1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CompleteRecovery(ctx, id, "wrong token"); err == nil {
		t.Fatal("wrong recovery token accepted")
	}
	got, err := s.CompleteRecovery(ctx, id, token)
	if err != nil || got != user {
		t.Fatalf("complete recovery: %s %v", got, err)
	}
	privacy, err := s.CreatePrivacyRequest(ctx, user, "", "PORTABILITY", "Synthetic export request")
	if err != nil {
		t.Fatal(err)
	}
	privacy, err = s.DecidePrivacy(ctx, privacy.ID, reviewer, "APPROVED", "Synthetic identity verified", privacy.Version)
	if err != nil {
		t.Fatal(err)
	}
	var supportCase string
	if err = admin.QueryRow(ctx, `INSERT INTO app.support_cases(subject_type,subject_id,opened_by,state) VALUES('account',$1::text,$1::uuid,'OPEN') RETURNING id::text`, user).Scan(&supportCase); err != nil {
		t.Fatal(err)
	}
	if _, err = admin.Exec(ctx, `INSERT INTO app.support_case_events(case_id,actor_id,action,note) VALUES($1::uuid,$2::uuid,'opened','My own words'),($1::uuid,$3::uuid,'note','Private staff suspicion')`, supportCase, user, reviewer); err != nil {
		t.Fatal(err)
	}
	privacy, err = s.CompletePrivacy(ctx, privacy.ID, reviewer, second, privacy.Version)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := s.PrivacyExport(ctx, privacy.ID, user)
	if err != nil || !strings.Contains(string(payload), user+"@isolated-recovery.test") {
		t.Fatalf("subject export: %v", err)
	}
	if !strings.Contains(string(payload), "My own words") || strings.Contains(string(payload), "Private staff suspicion") || !strings.Contains(string(payload), "other_note_withheld") {
		t.Fatal("the export must hold the person's own notes and only mention that staff notes exist")
	}
	var completedBy string
	if err = admin.QueryRow(ctx, `SELECT actor_user_id::text FROM app.audit_events WHERE resource_type='privacy_requests' AND resource_id=$1 ORDER BY occurred_at DESC,id DESC LIMIT 1`, privacy.ID).Scan(&completedBy); err != nil || completedBy != second {
		t.Fatalf("completion was attributed to %s: %v", completedBy, err)
	}
	if _, err = s.PrivacyExport(ctx, privacy.ID, second); err == nil {
		t.Fatal("another subject read private export")
	}
	if _, err = s.CreatePrivacyRequest(ctx, user, "", "ACCESS", "Pending synthetic review"); err != nil {
		t.Fatal(err)
	}
	if rows, _, err := s.ListPrivacyReview(db.WithTenantContext(ctx, second, ""), ""); err != nil || len(rows) == 0 {
		t.Fatalf("active reviewer cannot read: %v", err)
	}
	if _, err = admin.Exec(ctx, `UPDATE app.platform_role_assignments SET revoked_at=now() WHERE user_id=$1::uuid`, second); err != nil {
		t.Fatal(err)
	}
	if rows, _, err := s.ListPrivacyReview(db.WithTenantContext(ctx, second, ""), ""); err != nil || len(rows) != 0 {
		t.Fatalf("revoked reviewer retained access: %d %v", len(rows), err)
	}
}
