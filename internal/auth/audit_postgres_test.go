//go:build integration

package auth

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"kredit/internal/db"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresAbandonedTOTPEnrollmentCanRestart(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" {
		t.Skip("integration database required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := NewPostgresStore(pool, "audit-totp")
	u, err := s.FindOrCreateUser("audit-totp-"+time.Now().Format("150405.000000000")+"@example.test", "email")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM app.mfa_methods WHERE user_id=$1::uuid`, u.ID)
		_, _ = pool.Exec(ctx, `DELETE FROM app.users WHERE id=$1::uuid`, u.ID)
	}()
	runtimeCfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	runtimeCfg.ConnConfig.RuntimeParams["role"] = "kredit_app"
	runtimePool, err := pgxpool.NewWithConfig(ctx, runtimeCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer runtimePool.Close()
	got, err := NewPostgresStore(runtimePool, "audit-totp").UserByID(u.ID)
	if err != nil || got.ID != u.ID {
		t.Fatalf("runtime role could not load recovery recipient: user=%+v err=%v", got, err)
	}
	first, err := s.BeginTOTPEnrollment(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.BeginTOTPEnrollment(u.ID)
	if err != nil || first.Secret == second.Secret {
		t.Fatalf("restart=%v", err)
	}
	if err = s.VerifyTOTP(u.ID, TOTPCode(first.Secret, time.Now())); err == nil {
		t.Fatal("abandoned secret remained valid")
	}
	if err = s.VerifyTOTP(u.ID, TOTPCode(second.Secret, time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginTOTPEnrollment(u.ID); err == nil {
		t.Fatal("verified authenticator was replaced")
	}
}

func TestPostgresStepUpRejectsInactiveAccount(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" {
		t.Skip("integration database required")
	}
	pool, err := pgxpool.New(t.Context(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := NewPostgresStore(pool, "audit-inactive-totp")
	challenge, code, err := s.RequestOTP("audit-inactive-"+time.Now().Format("150405.000000000")+"@example.test", "email", "login")
	if err != nil {
		t.Fatal(err)
	}
	user, _, token, err := s.VerifyOTP(challenge.ID, code, "audit")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, table := range []string{"app.sessions", "app.mfa_methods"} {
			_, _ = pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id=$1::uuid", user.ID)
		}
		_, _ = pool.Exec(context.Background(), "DELETE FROM app.users WHERE id=$1::uuid", user.ID)
		_, _ = pool.Exec(context.Background(), "DELETE FROM app.otp_challenges WHERE id=$1::uuid", challenge.ID)
	}()
	method, err := s.BeginTOTPEnrollment(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), "UPDATE app.users SET status='suspended' WHERE id=$1::uuid", user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginTOTPEnrollment(user.ID); err == nil {
		t.Fatal("suspended account replaced MFA enrollment")
	}
	if err := s.VerifyTOTP(user.ID, TOTPCode(method.Secret, s.now())); err == nil {
		t.Fatal("suspended account verified MFA enrollment")
	}
	if _, _, err := s.StepUpSession(token, TOTPCode(method.Secret, s.now())); err == nil {
		t.Fatal("suspended account obtained elevated session")
	}
	if _, err := pool.Exec(t.Context(), "UPDATE app.users SET status='active' WHERE id=$1::uuid", user.ID); err != nil {
		t.Fatal(err)
	}
	// Losing access ends the open session; a restored person signs in again.
	if _, _, err := s.StepUpSession(token, TOTPCode(method.Secret, s.now())); err == nil {
		t.Fatal("a session from before the suspension came back to life")
	}
	// Skip the resend wait.
	if _, err := pool.Exec(t.Context(), "DELETE FROM app.otp_challenges WHERE id=$1::uuid", challenge.ID); err != nil {
		t.Fatal(err)
	}
	again, code, err := s.RequestOTP(user.Email, "email", "login")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM app.otp_challenges WHERE id=$1::uuid", again.ID)
	}()
	if _, _, token, err = s.VerifyOTP(again.ID, code, "audit"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.StepUpSession(token, TOTPCode(method.Secret, s.now())); err != nil {
		t.Fatalf("active account could not verify: %v", err)
	}
}

func TestPostgresCodeGuessingIsLimitedPerContact(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" {
		t.Skip("integration database required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := NewPostgresStore(pool, "audit-otp-budget")
	target := "otp-budget-" + time.Now().Format("150405.000000000") + "@example.test"
	challenge, _, err := s.RequestOTP(target, "email", "login")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `UPDATE app.otp_challenges SET attempt_count=$2,last_sent_at=now()-interval '10 minutes' WHERE id=$1::uuid`, challenge.ID, maxWrongCodes); err != nil {
		t.Skipf("attempt count is capped per code: %v", err)
	}
	if _, _, err = s.RequestOTP(target, "email", "login"); !errors.Is(err, ErrOTPTargetLimited) {
		t.Fatalf("guessing could continue with a new code: %v", err)
	}
	if _, err = pool.Exec(ctx, `UPDATE app.otp_challenges SET last_sent_at=now()-interval '2 hours' WHERE id=$1::uuid`, challenge.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.RequestOTP(target, "email", "login"); err != nil {
		t.Fatalf("the limit did not end: %v", err)
	}
}

func TestPostgresCodesAreLimitedPerCallerAndNeverCreateAPersonForRecovery(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" {
		t.Skip("integration database required")
	}
	ctx := context.Background()
	pool, err := db.OpenAsRole(ctx, os.Getenv("KREDIT_TEST_APP_DATABASE_URL"), "kredit_app")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := NewPostgresStore(pool.Raw(), "audit-otp-caller")
	now := time.Now().UTC().Add(-30 * time.Minute)
	s.now = func() time.Time { return now }
	stamp := time.Now().Format("150405.000000000")
	target, other := "caller-"+stamp+"@example.test", "taken-"+stamp+"@example.test"
	for i := 0; i <= maxUnusedCodesPerClient; i++ {
		now = now.Add(31 * time.Second)
		_, _, err = s.RequestOTPFrom("attacker", target, "email", PurposeLogin)
	}
	if !errors.Is(err, ErrOTPTargetLimited) {
		t.Fatalf("one caller kept sending codes: %v", err)
	}
	challenge, code, err := s.RequestOTPFrom("owner", target, "email", PurposeRecovery)
	if err != nil {
		t.Fatalf("the contact's owner was locked out: %v", err)
	}
	stranger, err := s.FindOrCreateUser(other, "email")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmOTPForUser(stranger.ID, challenge.ID, code, "email", target, PurposeRecovery); err == nil {
		t.Fatal("a code confirmed a contact the person does not have")
	}
	var people int
	admin, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err = admin.QueryRow(ctx, `SELECT count(*) FROM app.users WHERE normalized_email=$1`, target).Scan(&people); err != nil || people != 0 {
		t.Fatalf("recovery evidence created %d people: %v", people, err)
	}
	now = now.Add(31 * time.Second)
	challenge, code, err = s.RequestOTPFrom("owner", other, "email", PurposeRecovery)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmOTPForUser(stranger.ID, challenge.ID, code, "email", other, PurposeRecovery); err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmOTPForUser(stranger.ID, challenge.ID, code, "email", other, PurposeRecovery); err == nil {
		t.Fatal("a recovery code was used twice")
	}
	// A contact that belongs to someone else gives a clear answer.
	person, err := s.FindOrCreateUser("mover-"+stamp+"@example.test", "email")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(31 * time.Second)
	challenge, code, err = s.RequestOTPFrom("owner", other, "email", PurposeContactVerify)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.VerifyAndAttachIdentifier(person.ID, challenge.ID, code, "email", other); !errors.Is(err, ErrContactTaken) {
		t.Fatalf("taken contact error = %v", err)
	}
}
