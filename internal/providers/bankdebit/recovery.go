package bankdebit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"kredit/internal/access"
	"kredit/internal/mandates"
)

func (s *Store) Pending(ctx context.Context, actor string, after mandates.AttemptCursor) ([]mandates.AuthorizationAttempt, error) {
	if s == nil || s.pool == nil {
		return nil, ErrEnrollmentUnavailable
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return nil, e
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if e = access.LockPlatformReadAuthority(ctx, tx, actor, access.PermissionProviderOperations); e != nil {
		return nil, e
	}
	if _, e = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, actor); e != nil {
		return nil, e
	}
	rows, e := tx.Query(ctx, `SELECT id,reference,business_id,created_at FROM (SELECT 'native:'||provider||':'||reference AS id,reference,COALESCE(input->>'BusinessID','') AS business_id,created_at FROM app.bank_debit_enrollments WHERE state='STARTED') started WHERE (created_at,id COLLATE "C")>($1::timestamptz,$2::text) ORDER BY created_at,id COLLATE "C" LIMIT $3`, after.CreatedAt, after.ID, mandates.AttemptLimit)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	result := []mandates.AuthorizationAttempt{}
	for rows.Next() {
		var v mandates.AuthorizationAttempt
		if e = rows.Scan(&v.ID, &v.Reference, &v.BusinessID, &v.CreatedAt); e != nil {
			return nil, e
		}
		result = append(result, v)
	}
	return result, rows.Err()
}
func (s *Store) Review(ctx context.Context, actor, provider, ref string) (Enrollment, error) {
	if s == nil || s.pool == nil {
		return Enrollment{}, ErrEnrollmentUnavailable
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return Enrollment{}, e
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if e = access.LockPlatformAuthority(ctx, tx, actor, access.PermissionProviderOperations); e != nil {
		return Enrollment{}, e
	}
	var owner string
	if e = tx.QueryRow(ctx, `SELECT buyer_user_id FROM app.payment_mandate_by_provider($1,$2)`, provider, ref).Scan(&owner); e != nil {
		return Enrollment{}, classifyEnrollmentLookupError(e)
	}
	if _, e = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, owner); e != nil {
		return Enrollment{}, e
	}
	v, e := s.read(ctx, tx, provider, ref, true)
	if e != nil {
		return v, classifyEnrollmentLookupError(e)
	}
	var cooledDown bool
	if e = tx.QueryRow(ctx, `SELECT updated_at <= now() - interval '2 minutes' FROM app.bank_debit_enrollments WHERE provider=$1 AND reference=$2`, provider, ref).Scan(&cooledDown); e != nil {
		return v, classifyEnrollmentLookupError(e)
	}
	if v.State != "STARTED" || !cooledDown {
		return v, errors.New("wait for the original bank request to finish before reviewing it")
	}
	return v, tx.Commit(ctx)
}
func (s *Store) Resolve(ctx context.Context, actor string, v Enrollment, action string, result Result, reason string) error {
	if s == nil || s.pool == nil {
		return ErrEnrollmentUnavailable
	}
	reasonLen := utf8.RuneCountInString(strings.TrimSpace(reason))
	if reasonLen < 20 || utf8.RuneCountInString(reason) > 2000 || (action != "link" && action != "not_created") {
		return errors.New("provider evidence and a valid recovery action are required")
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if e = access.LockPlatformAuthority(ctx, tx, actor, access.PermissionProviderOperations); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, v.Input.UserID); e != nil {
		return e
	}
	locked, e := s.read(ctx, tx, v.Provider, v.Reference, true)
	if e != nil {
		return e
	}
	if locked.State != "STARTED" || locked.Version != v.Version {
		return errors.New("bank authorization has already changed")
	}
	state := "CONFIRMED"
	if action == "not_created" {
		state = "DRAFT"
		result = Result{}
	} else if result.Reference == "" {
		return errors.New("verified provider reference required")
	}
	b, e := json.Marshal(result)
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `UPDATE app.bank_debit_enrollments SET state=$3,result=$4::jsonb,reviewed_by=$5::uuid,review_note=$6,version=version+1,updated_at=now() WHERE provider=$1 AND reference=$2`, v.Provider, v.Reference, state, b, actor, reason)
	if e != nil {
		return e
	}
	return tx.Commit(ctx)
}

type Recoverer interface {
	Recover(context.Context, string, string, string, string, string) error
}
