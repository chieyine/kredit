package settlement

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// namedBank answers with one holder name. early mirrors providers that can read
// the name before they create anything.
type namedBank struct {
	holder  string
	early   bool
	created int
	refuse  error
}

func (b *namedBank) Name() string                          { return "named-bank" }
func (b *namedBank) Banks(context.Context) ([]Bank, error) { return nil, nil }
func (b *namedBank) ConnectionIdentity() string            { return strings.Repeat("a", 64) }
func (b *namedBank) CreateDestination(_ context.Context, in Input) (Destination, error) {
	if b.refuse != nil {
		return Destination{}, b.refuse
	}
	if b.early {
		if err := in.CheckName(b.holder); err != nil {
			return Destination{}, err
		}
	}
	b.created++
	return Destination{ProviderReference: "ref-" + in.Reference[:12], BankCode: in.BankCode, AccountName: b.holder, AccountLast4: in.AccountNumber[6:]}, nil
}

func TestMismatchedAccountNameIsNeverRegistered(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("integration database required")
	}
	pool, err := pgxpool.New(t.Context(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	const key = "isolated-settlement-registration-key-32-bytes"
	for _, early := range []bool{true, false} {
		org := uuid.NewString()
		if _, err := pool.Exec(t.Context(), `INSERT INTO app.organizations(id,legal_name,business_type,business_address,industry) VALUES($1::uuid,'Settlement fixture','limited_company','Lagos','retail')`, org); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM app.settlement_registrations WHERE organization_id=$1::uuid`, org)
			_, _ = pool.Exec(context.Background(), `DELETE FROM app.organizations WHERE id=$1::uuid`, org)
		})
		state := func() (value string) {
			if err := pool.QueryRow(t.Context(), `SELECT state FROM app.settlement_registrations WHERE organization_id=$1::uuid`, org).Scan(&value); err != nil {
				t.Fatal(err)
			}
			return value
		}
		bank := &namedBank{holder: "SOMEONE ELSE", early: early}
		wanted := "ADA TRADER"
		in := Input{OrganizationID: org, BankCode: "058", AccountNumber: "0123456789", AcceptName: func(name string) bool { return strings.EqualFold(name, wanted) }}
		for range 2 {
			if _, err := Register(t.Context(), pool, key, bank, in); !errors.Is(err, ErrNameMismatch) {
				t.Fatalf("early=%t: a mismatched account was accepted: %v", early, err)
			}
		}
		if early && (bank.created != 0 || state() != "READY") {
			t.Fatalf("a refused name still created a destination: created=%d state=%s", bank.created, state())
		}
		if !early && (bank.created != 1 || state() != "MISMATCHED") {
			t.Fatalf("a late mismatch was not kept apart: created=%d state=%s", bank.created, state())
		}
		if early {
			// An account that could not be looked up was never registered, so
			// the seller can simply try again.
			bank.refuse = NotCreated(errors.New("account lookup unavailable"))
			if _, err := Register(t.Context(), pool, key, bank, in); !errors.Is(err, ErrNotCreated) || state() != "READY" {
				t.Fatalf("a failed lookup was treated as a possible registration: %v state=%s", err, state())
			}
			bank.refuse = nil
		}
		// Once the seller's checked name is corrected, the same account works.
		wanted = "someone else"
		if _, err := Register(t.Context(), pool, key, bank, in); err != nil || state() != "REGISTERED" || bank.created != 1 {
			t.Fatalf("early=%t: a corrected name was refused: %v state=%s created=%d", early, err, state(), bank.created)
		}
	}
}
