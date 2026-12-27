package db

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ownershipFixture runs each check as the application role inside one
// transaction that is always rolled back.
type ownershipFixture struct {
	t  *testing.T
	tx pgx.Tx
}

func newOwnershipFixture(t *testing.T) ownershipFixture {
	t.Helper()
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("integration database required")
	}
	pool, err := pgxpool.New(t.Context(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return ownershipFixture{t, tx}
}

func (f ownershipFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.tx.Exec(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f ownershipFixture) user() string {
	id := uuid.NewString()
	f.exec(`INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, id, id+"@ownership.test")
	return id
}

func (f ownershipFixture) business() string {
	id := uuid.NewString()
	f.exec(`INSERT INTO app.organizations(id,legal_name,business_type,business_address,industry) VALUES($1::uuid,'Ownership fixture','limited_company','Lagos','retail')`, id)
	return id
}

// as runs one statement in the given role and identity and returns its error.
func (f ownershipFixture) as(role, user, business, query string, args ...any) (rows int64, err error) {
	f.t.Helper()
	inner, err := f.tx.Begin(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = inner.Rollback(context.Background()) }()
	if _, err = inner.Exec(f.t.Context(), `SELECT set_config('role',$1,true),set_config('app.current_user_id',$2,true),set_config('app.current_organization_id',$3,true)`, role, user, business); err != nil {
		f.t.Fatal(err)
	}
	tag, err := inner.Exec(f.t.Context(), query, args...)
	return tag.RowsAffected(), err
}

func (f ownershipFixture) sees(want int64, role, user, business, query string, args ...any) {
	f.t.Helper()
	if got, err := f.as(role, user, business, query, args...); err != nil || got != want {
		f.t.Fatalf("%s: %d rows, want %d (%v)", query, got, want, err)
	}
}

func (f ownershipFixture) refused(fragment, role, user, business, query string, args ...any) {
	f.t.Helper()
	if _, err := f.as(role, user, business, query, args...); err == nil || !strings.Contains(err.Error(), fragment) {
		f.t.Fatalf("%s: want an error containing %q, got %v", query, fragment, err)
	}
}

func TestJournalsAreVisibleOnlyToTheirBusiness(t *testing.T) {
	f := newOwnershipFixture(t)
	mine, other, user := f.business(), f.business(), f.user()
	f.exec(`SELECT set_config('app.current_organization_id',$1,true)`, mine)
	journal := uuid.NewString()
	f.exec(`INSERT INTO ledger.transactions(id,event_type,reference_type,reference_id,idempotency_key,effective_at) VALUES($1::uuid,'test','fixture',$2,$2,now())`, journal, "ownership-"+journal)
	f.exec(`INSERT INTO ledger.postings(transaction_id,account_id,debit_kobo,credit_kobo) SELECT $1::uuid,id,100,0 FROM ledger.accounts ORDER BY code LIMIT 1`, journal)
	for _, query := range []string{`SELECT 1 FROM ledger.transactions WHERE id=$1::uuid`, `SELECT 1 FROM ledger.postings WHERE transaction_id=$1::uuid`} {
		f.sees(1, "kredit_app", user, mine, query, journal)
		f.sees(0, "kredit_app", user, other, query, journal)
		f.sees(0, "kredit_app", user, "", query, journal)
	}
}

func TestSupportCasesAndRolesStayWithTheirOwners(t *testing.T) {
	f := newOwnershipFixture(t)
	mine, other, opener, stranger, staff := f.business(), f.business(), f.user(), f.user(), f.user()
	f.exec(`INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'support_agent',$1::uuid,'Ownership fixture')`, staff)
	id := uuid.NewString()
	f.exec(`INSERT INTO app.support_cases(id,organization_id,subject_type,subject_id,opened_by,state) VALUES($1::uuid,$2::uuid,'organization',$2::text,$3::uuid,'OPEN')`, id, mine, opener)
	const read = `SELECT 1 FROM app.support_cases WHERE id=$1::uuid`
	f.sees(1, "kredit_app", opener, mine, read, id)
	f.sees(1, "kredit_app", staff, "", read, id)
	f.sees(0, "kredit_app", stranger, other, read, id)
	f.sees(0, "kredit_app", stranger, "", read, id)
	const roles = `SELECT 1 FROM app.platform_role_assignments WHERE user_id=$1::uuid`
	f.sees(1, "kredit_app", staff, "", roles, staff)
	f.sees(0, "kredit_app", stranger, "", roles, staff)
}

func TestIdentityCheckCannotVerifyItself(t *testing.T) {
	f := newOwnershipFixture(t)
	user := f.user()
	const insert = `INSERT INTO app.native_identity_sessions(user_id,provider,subject_id,kind,full_name,state,expires_at) VALUES($1::uuid,'mono-prove',$1::uuid,'person','Test Person',$2,%s)`
	f.refused("must start unverified", "kredit_app", user, "", fmt.Sprintf(insert, `now()+interval '1 year'`), user, "verified")
	f.sees(1, "kredit_app", user, "", fmt.Sprintf(insert, `NULL`), user, "pending")
}

func TestWorkerReadsConnectionSettingsAndNothingElse(t *testing.T) {
	f := newOwnershipFixture(t)
	f.refused("permission denied", "kredit_worker", "", "", `SELECT * FROM app.platform_settings`)
	f.exec(`INSERT INTO app.platform_settings(key,category,value,updated_by) VALUES('integrations.notifications.sms','features','""'::jsonb,$1::uuid) ON CONFLICT(key) DO NOTHING`, f.user())
	f.sees(1, "kredit_worker", "", "", `SELECT app.connection_setting('integrations.notifications.sms')`)
	f.exec(`INSERT INTO app.platform_settings(key,category,value,updated_by) VALUES('features.disputes','features','true'::jsonb,$1::uuid) ON CONFLICT(key) DO NOTHING`, f.user())
	f.sees(0, "kredit_worker", "", "", `SELECT * FROM app.connection_setting('features.disputes')`)
}

func TestBuyerDisputeLockNeedsTheBuyer(t *testing.T) {
	f := newOwnershipFixture(t)
	f.refused("dispute obligation is unavailable", "kredit_app", f.user(), "", `SELECT * FROM app.lock_buyer_dispute_obligation($1::uuid)`, uuid.NewString())
	f.refused("permission denied", "kredit_worker", "", "", `SELECT * FROM app.lock_buyer_dispute_obligation($1::uuid)`, uuid.NewString())
}

func TestEveryStaffRoleCanConfirmItsOwnAuthority(t *testing.T) {
	f := newOwnershipFixture(t)
	const lock = `SELECT 1 FROM app.platform_role_assignments WHERE user_id=$1::uuid FOR SHARE`
	for _, role := range []string{"support_agent", "compliance_reviewer", "dispute_reviewer", "finance_operator", "policy_manager", "approver", "access_administrator", "platform_admin", "platform_owner"} {
		staff := f.user()
		f.exec(`INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,$2,$1::uuid,'Ownership fixture')`, staff, role)
		f.sees(1, "kredit_app", staff, "", lock, staff)
	}
	reviewer := f.user()
	f.exec(`INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'dispute_reviewer',$1::uuid,'Ownership fixture')`, reviewer)
	f.sees(0, "kredit_app", f.user(), "", lock, reviewer)
	f.refused("SQLSTATE 42501", "kredit_app", reviewer, "", `UPDATE app.platform_role_assignments SET expires_at=now()+interval '1 year' WHERE user_id=$1::uuid`, reviewer)
}
