package settlement

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Register persists a send fence before calling the provider. It never stores
// the full bank account number. A lost response is held for operator recovery.
func Register(ctx context.Context, pool *pgxpool.Pool, key string, provider Provider, in Input) (Destination, error) {
	if pool == nil || len(key) < 32 || provider == nil {
		return Destination{}, errors.New("bank registration is unavailable")
	}
	in.Reference = RegistrationID(key, in.OrganizationID, provider.Name(), provider.ConnectionIdentity(), in.BankCode, in.AccountNumber)
	if err := ValidateInput(in); err != nil {
		return Destination{}, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Destination{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_organization_id',$1,true)`, in.OrganizationID); err != nil {
		return Destination{}, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO app.settlement_registrations(id,organization_id,provider,connection_identity,bank_code,account_last4,state) VALUES($1,$2::uuid,$3,$4,$5,$6,'STARTED') ON CONFLICT(id) DO NOTHING`, in.Reference, in.OrganizationID, provider.Name(), provider.ConnectionIdentity(), in.BankCode, in.AccountNumber[6:])
	if err != nil {
		return Destination{}, err
	}
	if tag.RowsAffected() == 0 {
		var state string
		var raw []byte
		if err = tx.QueryRow(ctx, `SELECT state,result FROM app.settlement_registrations WHERE id=$1 AND organization_id=$2::uuid`, in.Reference, in.OrganizationID).Scan(&state, &raw); err != nil {
			return Destination{}, err
		}

		if state == "REGISTERED" || state == "MISMATCHED" {
			var result Destination
			if json.Unmarshal(raw, &result) != nil || ValidateDestination(in, result) != nil {
				return Destination{}, ErrUnknown
			}
			if err := in.CheckName(result.AccountName); err != nil {
				return Destination{}, err
			}
			// The seller's checked name was corrected and now matches.
			if state == "MISMATCHED" {
				if _, err := tx.Exec(ctx, `UPDATE app.settlement_registrations SET state='REGISTERED',updated_at=now() WHERE id=$1 AND state='MISMATCHED'`, in.Reference); err != nil {
					return Destination{}, ErrUnknown
				}
			}
			return result, tx.Commit(ctx)
		}
		if state != "READY" {
			return Destination{}, ErrUnknown
		}
		tag, err = tx.Exec(ctx, `UPDATE app.settlement_registrations SET state='STARTED',created_at=now(),updated_at=now() WHERE id=$1 AND state='READY'`, in.Reference)
		if err != nil || tag.RowsAffected() != 1 {
			return Destination{}, ErrUnknown
		}

	}
	if err = tx.Commit(ctx); err != nil {
		return Destination{}, ErrUnknown
	}
	result, err := provider.CreateDestination(ctx, in)
	if errors.Is(err, ErrNameMismatch) || errors.Is(err, ErrNotCreated) {
		// The provider refused before creating anything, so a different account
		// may be submitted at once.
		if saveErr := finishRegistration(ctx, pool, in, "READY", nil); saveErr != nil {
			return Destination{}, saveErr
		}
		return Destination{}, err
	}
	if err != nil {
		return Destination{}, ErrUnknown
	}
	if err = ValidateDestination(in, result); err != nil {
		return Destination{}, err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return Destination{}, ErrUnknown
	}
	// Some providers only reveal the holder's name after creating the
	// destination. It is kept as evidence but cannot be used or approved.
	nameErr := in.CheckName(result.AccountName)
	state := "REGISTERED"
	if nameErr != nil {
		state = "MISMATCHED"
	}
	if err := finishRegistration(ctx, pool, in, state, raw); err != nil {
		return Destination{}, err
	}
	if nameErr != nil {
		return Destination{}, nameErr
	}
	return result, nil
}

func finishRegistration(ctx context.Context, pool *pgxpool.Pool, in Input, state string, result []byte) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return ErrUnknown
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_organization_id',$1,true)`, in.OrganizationID); err != nil {
		return ErrUnknown
	}
	tag, err := tx.Exec(ctx, `UPDATE app.settlement_registrations SET state=$2,result=$3::jsonb,updated_at=now() WHERE id=$1 AND state='STARTED'`, in.Reference, state, result)
	if err != nil || tag.RowsAffected() != 1 {
		return ErrUnknown
	}
	if err = tx.Commit(ctx); err != nil {
		return ErrUnknown
	}
	return nil
}

// RegistrationID binds the complete account to its original provider registration.
func RegistrationID(key, org, provider, connection, bank, account string) string {
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(org + "\x00" + provider + "\x00" + connection + "\x00" + bank + "\x00" + account))
	return hex.EncodeToString(mac.Sum(nil))
}
