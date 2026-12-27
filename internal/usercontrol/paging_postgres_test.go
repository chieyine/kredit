//go:build integration

package usercontrol

import (
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"kredit/internal/db"
	"kredit/internal/platform/paging"
)

// Every row must be reachable once, also when rows share one time and when the
// row a page ended on is finished before the next page is read.
func TestRecoveryAndPrivacyListsReachEveryRow(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("APP_DATABASE_URL") == "" {
		t.Skip("integration database required")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	runtime, err := db.OpenAsRole(ctx, os.Getenv("APP_DATABASE_URL"), "kredit_app")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, e := admin.Exec(ctx, query, args...); e != nil {
			t.Fatal(e)
		}
	}
	reviewer, person, mark := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{reviewer, person} {
		exec(`INSERT INTO app.users(id,normalized_email) VALUES($1::uuid,$2)`, id, id+"@paging.test")
	}
	exec(`INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,'platform_admin',$1::uuid,'Paging test reviewer')`, reviewer)
	exec(`INSERT INTO app.privacy_requests(requester_user_id,request_type,state,details) SELECT $1::uuid,'ACCESS','IN_REVIEW','paging' FROM generate_series(1,205)`, person)
	exec(`WITH people AS (INSERT INTO app.users(normalized_email) SELECT $1||'-'||n||'@paging.test' FROM generate_series(1,205) n RETURNING id)
 INSERT INTO app.account_recovery_requests(target_user_id,state,requested_channel,request_fingerprint) SELECT id,'PENDING_REVIEW','email',convert_to($1,'UTF8') FROM people`, mark)
	defer func() {
		exec(`DELETE FROM app.privacy_requests WHERE requester_user_id=$1::uuid`, person)
		exec(`DELETE FROM app.account_recovery_requests WHERE request_fingerprint=convert_to($1,'UTF8')`, mark)
	}()
	s := NewPostgresStore(runtime.Raw(), "synthetic-paging-secret")
	asReviewer := db.WithTenantContext(ctx, reviewer, "")
	read := func(name string, page func(before string) (ids []string, next string, err error), between func(last string)) map[string]bool {
		t.Helper()
		seen, before := map[string]bool{}, ""
		for {
			ids, next, err := page(before)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, id := range ids {
				if seen[id] {
					t.Fatalf("%s: %s appears on two pages", name, id)
				}
				seen[id] = true
			}
			if next == "" {
				return seen
			}
			if len(ids) != paging.Size {
				t.Fatalf("%s: a page of %d says that more remain", name, len(ids))
			}
			if between != nil {
				between(ids[len(ids)-1])
			}
			before = next
		}
	}
	own := read("own requests", func(before string) (ids []string, next string, err error) {
		items, next, err := s.ListPrivacyForUser(ctx, person, before)
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		return ids, next, err
	}, nil)
	if len(own) != 205 {
		t.Fatalf("own requests: %d of 205", len(own))
	}
	review := read("privacy review", func(before string) (ids []string, next string, err error) {
		items, next, err := s.ListPrivacyReview(asReviewer, before)
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		return ids, next, err
	}, nil)
	for id := range own {
		if !review[id] {
			t.Fatalf("privacy review never shows %s", id)
		}
	}
	shown := read("recoveries", func(before string) (ids []string, next string, err error) {
		items, next, err := s.ListRecoveries(asReviewer, RecoveryPendingReview, before)
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		return ids, next, err
	}, func(last string) {
		exec(`UPDATE app.account_recovery_requests SET state='CANCELLED' WHERE id=$1::uuid`, last)
	})
	var mine []string
	if err = admin.QueryRow(ctx, `SELECT array_agg(id::text) FROM app.account_recovery_requests WHERE request_fingerprint=convert_to($1,'UTF8')`, mark).Scan(&mine); err != nil || len(mine) != 205 {
		t.Fatalf("fixture: %d %v", len(mine), err)
	}
	for _, id := range mine {
		if !shown[id] {
			t.Fatalf("the recovery queue never shows %s", id)
		}
	}
	if _, _, err = s.ListPrivacyReview(asReviewer, "not-a-page"); err == nil {
		t.Fatal("an invalid page mark was accepted")
	}
}
