package mandates

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"kredit/internal/access"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// attemptPage is how many interrupted requests one list request returns.
const attemptPage = 100

// AttemptLimit reads one more than a page, which shows whether more remain.
const AttemptLimit = attemptPage + 1

var errRecoveryUnavailable = errors.New("mandate recovery is not configured")

type AuthorizationAttempt struct {
	ID         string    `json:"id"`
	BusinessID string    `json:"business_id"`
	Reference  string    `json:"reference"`
	CreatedAt  time.Time `json:"created_at"`
}

// AttemptCursor names the last attempt already shown. Hosted and native bank
// attempts share one order, so one cursor continues both lists.
type AttemptCursor struct {
	CreatedAt time.Time
	ID        string
}

func (c AttemptCursor) String() string {
	return c.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + c.ID
}

func ParseAttemptCursor(value string) (AttemptCursor, error) {
	if value == "" {
		return AttemptCursor{}, nil
	}
	at, id, ok := strings.Cut(value, "|")
	created, err := time.Parse(time.RFC3339Nano, at)
	if !ok || err != nil || id == "" || len(id) > 400 {
		return AttemptCursor{}, errors.New("invalid position in the list")
	}
	return AttemptCursor{CreatedAt: created, ID: id}, nil
}

// MergeAttempts orders both lists together and returns one page of them, with
// the cursor for the next page when more remain.
func MergeAttempts(lists ...[]AuthorizationAttempt) ([]AuthorizationAttempt, string) {
	all := append([]AuthorizationAttempt{}, slices.Concat(lists...)...)
	slices.SortFunc(all, func(a, b AuthorizationAttempt) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	if len(all) <= attemptPage {
		return all, ""
	}
	all = all[:attemptPage]
	last := all[attemptPage-1]
	return all, AttemptCursor{CreatedAt: last.CreatedAt, ID: last.ID}.String()
}

func (p *PostgresProvider) ListAuthorizationAttempts(ctx context.Context, actor string, after AttemptCursor) ([]AuthorizationAttempt, error) {
	if p == nil || p.pool == nil {
		return nil, errRecoveryUnavailable
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = access.LockPlatformReadAuthority(ctx, tx, actor, access.PermissionProviderOperations); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text,business_id::text,reference,created_at FROM app.mandate_authorization_intents WHERE state='STARTED' AND (created_at,id::text COLLATE "C")>($1::timestamptz,$2::text) ORDER BY created_at,id::text COLLATE "C" LIMIT $3`, after.CreatedAt, after.ID, AttemptLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []AuthorizationAttempt{}
	for rows.Next() {
		var item AuthorizationAttempt
		if err = rows.Scan(&item.ID, &item.BusinessID, &item.Reference, &item.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (p *PostgresProvider) ResolveAuthorizationAttempt(ctx context.Context, actor, id, action, providerID, reason string) error {
	if p == nil || p.pool == nil {
		return errRecoveryUnavailable
	}
	providerID, reason = strings.TrimSpace(providerID), strings.TrimSpace(reason)
	if action == "link" && (providerID == "" || len(providerID) > 128) {
		return errors.New("a valid provider reference is required")
	}
	if len(reason) < 20 || len(reason) > 2000 || (action != "link" && action != "not_created") {
		return errors.New("provider evidence and a valid action are required")
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = access.LockPlatformAuthority(ctx, tx, actor, access.PermissionProviderOperations); err != nil {
		return err
	}
	var payload []byte
	var created time.Time
	if err = tx.QueryRow(ctx, `SELECT input,created_at FROM app.mandate_authorization_intents WHERE id=$1::uuid AND state='STARTED' FOR UPDATE`, id).Scan(&payload, &created); err != nil {
		return err
	}
	if time.Since(created) < 2*time.Minute {
		return errors.New("wait two minutes for the original request to finish")
	}
	var input AuthorizationInput
	if err = json.Unmarshal(payload, &input); err != nil {
		return err
	}
	if action == "not_created" {
		_, err = tx.Exec(ctx, `UPDATE app.mandate_authorization_intents SET state='NOT_CREATED',resolved_at=now(),resolved_by=$2::uuid,resolution_note=$3 WHERE id=$1::uuid`, id, actor, reason)
		if err != nil {
			return err
		}
		if err = auditResolution(ctx, tx, actor, id, action, reason); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	// Release the database transaction before requesting authoritative evidence.
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	if p.remote == nil {
		return errors.New("connect the mandate provider before recovery")
	}
	var mandate Mandate
	if recoverer, ok := p.remote.(interface {
		RecoverAuthorization(context.Context, AuthorizationInput, string) (Mandate, error)
	}); ok {
		// Hosted providers may not echo our client reference or local spending
		// cap. Their adapter must verify the buyer independently; the audited
		// operator decision binds this permission to the saved request.
		mandate, err = recoverer.RecoverAuthorization(ctx, input, providerID)
	} else {
		mandate, err = p.remote.GetMandate(ctx, providerID)
		if err == nil && (mandate.Reference == "" || mandate.Reference != input.Reference || mandate.AmountCeiling != input.AmountCeiling || !mandate.Variable || mandate.EndsAt.Before(input.RequiredUntil)) {
			return errors.New("provider mandate does not match the original reference, amount or validity")
		}
	}
	if err != nil {
		return err
	}
	if mandate.ProviderID != providerID || mandate.AmountCeiling <= 0 || mandate.AmountCeiling > input.AmountCeiling {
		return errors.New("recovered permission does not match the saved request")
	}
	if mandate.Status != Active {
		return errors.New("this mandate is not active; recover its original authorization link in the provider dashboard before attaching it")
	}
	_, err = p.saveAuthorization(ctx, input, mandate, id, actor, reason)
	return err
}

// auditResolution records the reviewer's decision in the transaction that makes it.
func auditResolution(ctx context.Context, tx pgx.Tx, actor, id, action, reason string) error {
	_, err := tx.Exec(ctx, `INSERT INTO app.audit_events(actor_user_id,action,resource_type,resource_id,outcome,severity,metadata) VALUES($1::uuid,'mandate_authorization.recovered','mandate_authorization',$2,'success','high',jsonb_build_object('action',$3::text,'evidence',$4::text))`, actor, id, action, reason)
	return err
}
