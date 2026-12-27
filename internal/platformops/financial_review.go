package platformops

import (
	"context"
	"encoding/json"
	"errors"
	"kredit/internal/access"
	"strings"
	"time"
)

var ErrFinancialDifferenceUnresolved = errors.New("financial discrepancy remains unresolved")

// RefreshFinancialReviews records discrepancies without changing balances or
// inventing provider settlements. Reappearing discrepancies reopen the case.
func (s *Store) RefreshFinancialReviews(ctx context.Context) error {
	if s == nil || s.pool == nil {
		return errors.New("financial review database unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('financial-review-refresh',0))`); err != nil {
		return err
	}
	// One reading of the discrepancies serves every case. A case that returns
	// after being resolved belongs to nobody again: its last reviewer may be gone.
	_, err = tx.Exec(ctx, `WITH seen AS (
  INSERT INTO app.financial_review_cases AS c(kind,target_id,expected,actual)
  SELECT kind,target_id,expected,actual FROM app.financial_review_differences(false)
  ON CONFLICT(kind,target_id) DO UPDATE SET expected=EXCLUDED.expected,actual=EXCLUDED.actual,last_seen_at=now(),state='OPEN',resolved_at=NULL,
   owner_id=CASE WHEN c.state='RESOLVED' THEN NULL ELSE c.owner_id END
  RETURNING new.id,old.state AS previous,old.expected IS DISTINCT FROM new.expected OR old.actual IS DISTINCT FROM new.actual AS changed
 )
 INSERT INTO app.financial_review_events(case_id,action,reason)
 SELECT id,CASE WHEN previous='RESOLVED' THEN 'REOPENED' ELSE 'DETECTED' END,'Durable financial records disagree'
 FROM seen WHERE previous='RESOLVED' OR changed`)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) FinancialReviews(ctx context.Context) (json.RawMessage, error) {
	var result []byte
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(c)||jsonb_build_object('expected',c.expected::text,'actual',c.actual::text,'history',(SELECT COALESCE(jsonb_agg(to_jsonb(e) ORDER BY e.occurred_at,e.id),'[]'::jsonb) FROM app.financial_review_events e WHERE e.case_id=c.id)) ORDER BY c.first_seen_at),'[]'::jsonb) FROM app.financial_review_cases c WHERE c.state='OPEN'`).Scan(&result)
	return result, err
}

// Resolve requires current evidence to agree, an assigned owner, and a written
// reason. This endpoint never accepts a replacement balance or settlement.
func (s *Store) DecideFinancialReview(ctx context.Context, id, actor, action, reason string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if s == nil || s.pool == nil {
		return errors.New("financial review database unavailable")
	}
	if action != "claim" && action != "resolve" && action != "release" && action != "takeover" {
		return errors.New("action must be claim, resolve, release, or takeover")
	}
	if len(strings.TrimSpace(reason)) < 8 || len(reason) > 2000 {
		return errors.New("reason must contain 8 to 2000 characters")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('financial-review-refresh',0))`); err != nil {
		return err
	}
	if err = access.LockPlatformAuthority(ctx, tx, actor, access.PermissionProviderOperations); err != nil {
		return err
	}
	if action == "takeover" {
		if err = access.LockPlatformAuthority(ctx, tx, actor, access.PermissionPlatformOwner); err != nil {
			return err
		}
	}
	var owner, kind, target, state string
	if err = tx.QueryRow(ctx, `SELECT COALESCE(owner_id::text,''),kind,target_id,state FROM app.financial_review_cases WHERE id=$1::uuid FOR UPDATE`, id).Scan(&owner, &kind, &target, &state); err != nil {
		return err
	}
	if state != "OPEN" {
		return errors.New("case is already resolved")
	}
	if owner != "" && owner != actor && action != "takeover" {
		return errors.New("case is assigned to another reviewer")
	}
	switch action {
	case "release":
		if owner != actor {
			return errors.New("only the assigned reviewer may release this case")
		}
		_, err = tx.Exec(ctx, `UPDATE app.financial_review_cases SET owner_id=NULL WHERE id=$1::uuid`, id)
	case "resolve":
		if owner != actor {
			return errors.New("claim this case before resolving it")
		}
		// Read without stopping payments: one statement already sees one consistent
		// moment, and a difference saved a moment later reopens the case.
		var mismatch bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.financial_review_differences(false) WHERE kind=$1 AND target_id=$2)`, kind, target).Scan(&mismatch); err != nil {
			return err
		}
		if mismatch {
			return ErrFinancialDifferenceUnresolved
		}
		_, err = tx.Exec(ctx, `UPDATE app.financial_review_cases SET state='RESOLVED',resolved_at=now() WHERE id=$1::uuid`, id)
	default:
		_, err = tx.Exec(ctx, `UPDATE app.financial_review_cases SET owner_id=$2::uuid WHERE id=$1::uuid`, id, actor)
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app.financial_review_events(case_id,actor_id,action,reason) VALUES($1::uuid,$2::uuid,$3,$4)`, id, actor, strings.ToUpper(action), reviewDecisionReason(action, owner, reason)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Preserve the previous assignment without adding mutable ownership history.
func reviewDecisionReason(action, previousOwner, reason string) string {
	if action == "release" || action == "takeover" {
		return "Previous owner: " + previousOwner + ". " + strings.TrimSpace(reason)
	}
	return strings.TrimSpace(reason)
}
