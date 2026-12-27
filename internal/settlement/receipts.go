package settlement

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"kredit/internal/access"
	"kredit/internal/ledger"
	"kredit/internal/notifications"
	"kredit/internal/payments"
)

type ReceiptStore struct{ pool *pgxpool.Pool }

func NewReceiptStore(pool *pgxpool.Pool) *ReceiptStore { return &ReceiptStore{pool: pool} }

type Payout struct {
	AttemptID      string         `json:"attempt_id"`
	ObligationID   string         `json:"obligation_id"`
	OrganizationID string         `json:"organization_id"`
	Route          map[string]any `json:"route"`
	PaymentID      string         `json:"payment_id"`
	PaymentState   string         `json:"payment_state"`
	Collected      ledger.Money   `json:"collected_kobo"`
	Paid           ledger.Money   `json:"paid_kobo"`
	Returned       ledger.Money   `json:"returned_kobo"`
	Outstanding    ledger.Money   `json:"outstanding_kobo"`
	Overpaid       ledger.Money   `json:"overpaid_kobo,omitempty"`
	Receipts       []BankReceipt  `json:"receipts"`
}
type BankReceipt struct {
	ID         string       `json:"id"`
	Reference  string       `json:"reference"`
	Amount     ledger.Money `json:"amount_kobo"`
	Direction  string       `json:"direction"`
	OccurredAt time.Time    `json:"occurred_at"`
	Evidence   string       `json:"evidence"`
}

func (s *ReceiptStore) begin(ctx context.Context, actor, org string) (pgx.Tx, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('app.current_organization_id',$2,true)`, actor, org); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// payoutPageSize bounds one page of the settlement worklist.
const payoutPageSize = 200

// List reads one page of payouts, newest first. The returned cursor is empty on
// the last page; otherwise pass it back as before to read older payouts.
func (s *ReceiptStore) List(ctx context.Context, actor, org, before string) ([]Payout, string, error) {
	return s.list(ctx, actor, org, before, payoutPageSize)
}
func (s *ReceiptStore) list(ctx context.Context, actor, org, before string, size int) ([]Payout, string, error) {
	tx, err := s.begin(ctx, actor, org)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if org == "" {
		err = access.LockPlatformAuthority(ctx, tx, actor, access.PermissionPlatformOwner)
	} else {
		err = requireFinancialReader(ctx, tx, actor, org)
	}
	if err != nil {
		return nil, "", err
	}
	rows, err := tx.Query(ctx, `SELECT attempt_id::text,supplier_organization_id::text FROM app.collection_settlement_routes WHERE ($1='' OR supplier_organization_id=NULLIF($1,'')::uuid) AND ($2='' OR (created_at,attempt_id)<(SELECT c.created_at,c.attempt_id FROM app.collection_settlement_routes c WHERE c.attempt_id=NULLIF($2,'')::uuid)) ORDER BY created_at DESC,attempt_id DESC LIMIT $3`, org, before, size+1)
	if err != nil {
		return nil, "", err
	}
	var ids, owners []string
	for rows.Next() {
		var id, owner string
		if err = rows.Scan(&id, &owner); err != nil {
			break
		}
		ids, owners = append(ids, id), append(owners, owner)
	}
	rows.Close()
	if err == nil {
		err = rows.Err()
	}
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(ids) > size {
		ids, owners = ids[:size], owners[:size]
		next = ids[size-1]
	}
	// Payments and fee allocations are visible only inside their own business's
	// scope, so an owner's page is read one business at a time.
	attempts := map[string][]string{}
	for i, id := range ids {
		attempts[owners[i]] = append(attempts[owners[i]], id)
	}
	found := map[string]Payout{}
	for owner, group := range attempts {
		if _, err = tx.Exec(ctx, `SELECT set_config('app.current_organization_id',$1,true)`, owner); err != nil {
			return nil, "", err
		}
		payouts, err := readPayouts(ctx, tx, group, owner)
		if err != nil {
			return nil, "", err
		}
		for _, v := range payouts {
			found[v.AttemptID] = v
		}
	}
	items := make([]Payout, 0, len(ids))
	for _, id := range ids {
		v, ok := found[id]
		if !ok {
			return nil, "", errors.New("a settlement record changed while it was being read")
		}
		items = append(items, v)
	}
	return items, next, tx.Commit(ctx)
}

// requireFinancialReader confirms current membership. Unlike the authority a
// financial command needs, it lets a suspended business still see its payouts.
func requireFinancialReader(ctx context.Context, tx pgx.Tx, actor, org string) error {
	var role access.Role
	err := tx.QueryRow(ctx, `SELECT m.role FROM app.memberships m JOIN app.users u ON u.id=m.user_id WHERE m.organization_id=$1::uuid AND m.user_id=NULLIF($2,'')::uuid AND m.status='active' AND u.status='active'`, org, actor).Scan(&role)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err != nil || !access.Can(role, access.PermissionReadFinancial) {
		return errors.New("current business permission is required")
	}
	return nil
}
func readPayout(ctx context.Context, tx pgx.Tx, attempt, org string) (Payout, error) {
	items, err := readPayouts(ctx, tx, []string{attempt}, org)
	if err != nil {
		return Payout{}, err
	}
	if len(items) != 1 {
		return Payout{}, pgx.ErrNoRows
	}
	return items[0], nil
}

// readPayouts reads payments, fee allocations and bank receipts in one
// statement, so every payout is internally consistent.
func readPayouts(ctx context.Context, tx pgx.Tx, attempts []string, org string) ([]Payout, error) {
	rows, err := tx.Query(ctx, `SELECT r.attempt_id::text,r.obligation_id::text,r.route,COALESCE(p.id::text,''),COALESCE(p.state,''),COALESCE(p.amount_kobo,0),
 (SELECT COALESCE(sum(x.amount_kobo),0) FROM app.split_fee_allocations x WHERE x.payment_id=p.id)::bigint,
 (SELECT COALESCE(jsonb_agg(jsonb_build_object('id',b.id,'reference',b.bank_reference,'amount_kobo',b.amount_kobo,'direction',b.direction,'occurred_at',b.occurred_at,'evidence',b.evidence) ORDER BY b.created_at,b.id),'[]'::jsonb) FROM app.seller_settlement_receipts b WHERE b.attempt_id=r.attempt_id AND b.supplier_organization_id=r.supplier_organization_id)
 FROM app.collection_settlement_routes r LEFT JOIN app.payments p ON p.idempotency_key='collection-attempt:'||r.attempt_id::text AND p.source_type='kredit_collection' AND p.obligation_id=r.obligation_id AND p.supplier_organization_id=r.supplier_organization_id
 WHERE r.attempt_id=ANY($1::uuid[]) AND r.supplier_organization_id=$2::uuid`, attempts, org)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Payout{}
	for rows.Next() {
		v := Payout{OrganizationID: org}
		var route, receipts []byte
		var allocated ledger.Money
		if err = rows.Scan(&v.AttemptID, &v.ObligationID, &route, &v.PaymentID, &v.PaymentState, &v.Collected, &allocated, &receipts); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(route, &v.Route); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(receipts, &v.Receipts); err != nil {
			return nil, err
		}
		if err = v.total(allocated); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

// total derives the balances from the receipts. A seller who holds more than
// the collection earned them is reported, never rounded up to a settled payout.
func (v *Payout) total(allocated ledger.Money) error {
	var err error
	for _, receipt := range v.Receipts {
		into := &v.Paid
		if receipt.Direction != "paid" {
			into = &v.Returned
		}
		if *into, err = ledger.CheckedAdd(*into, receipt.Amount); err != nil {
			return err
		}
	}
	if v.PaymentState != "recognized" {
		return nil
	}
	due, err := ledger.CheckedAdd(v.Collected, v.Returned)
	if err != nil {
		return err
	}
	out, err := ledger.CheckedAdd(allocated, v.Paid)
	if err != nil {
		return err
	}
	if due >= out {
		v.Outstanding = due - out
	} else {
		v.Overpaid = out - due
	}
	return nil
}

// sameReceipt accepts an exact replay, however the bank reference was typed.
func sameReceipt(old, in BankReceipt) bool {
	return old.Amount == in.Amount && old.Direction == in.Direction && old.OccurredAt.Equal(in.OccurredAt) && old.Evidence == in.Evidence
}

var errReferenceUsed = errors.New("that bank reference is already recorded for another seller settlement; check its history before recording it again")

func (s *ReceiptStore) Record(ctx context.Context, actor, org, attempt string, in BankReceipt) (Payout, error) {
	in.OccurredAt = in.OccurredAt.UTC().Truncate(time.Microsecond)
	in.Reference = strings.TrimSpace(in.Reference)
	in.Evidence = strings.TrimSpace(in.Evidence)
	reference := payments.NormalizeReference(in.Reference)
	if reference == "" || len(in.Reference) > 160 || in.Amount <= 0 || len(in.Evidence) < 20 || len(in.Evidence) > 2000 || in.OccurredAt.IsZero() || in.OccurredAt.After(time.Now()) || (in.Direction != "paid" && in.Direction != "returned") {
		return Payout{}, errors.New("record the completed bank transfer reference, amount, date, direction and evidence")
	}
	tx, err := s.begin(ctx, actor, org)
	if err != nil {
		return Payout{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = access.LockPlatformAuthority(ctx, tx, actor, access.PermissionPlatformOwner); err != nil {
		return Payout{}, err
	}
	var obligation string
	if err = tx.QueryRow(ctx, `SELECT obligation_id::text FROM app.collection_settlement_routes WHERE attempt_id=$1::uuid AND supplier_organization_id=$2::uuid`, attempt, org).Scan(&obligation); err != nil {
		return Payout{}, err
	}
	if _, err = tx.Exec(ctx, `SELECT id FROM app.obligations WHERE id=$1::uuid FOR UPDATE`, obligation); err != nil {
		return Payout{}, err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('seller-settlement:'||$1,0))`, attempt); err != nil {
		return Payout{}, err
	}
	// One bank transfer is one receipt for the whole platform, whichever way its
	// reference was typed.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('seller-settlement-reference:'||$1,0))`, reference); err != nil {
		return Payout{}, err
	}
	v, err := readPayout(ctx, tx, attempt, org)
	if err != nil {
		return v, err
	}
	var firstPaid time.Time
	for _, old := range v.Receipts {
		if payments.NormalizeReference(old.Reference) == reference {
			if !sameReceipt(old, in) {
				return v, errors.New("that bank reference already has different evidence")
			}
			return v, tx.Commit(ctx)
		}
		if old.Direction == "paid" && (firstPaid.IsZero() || old.OccurredAt.Before(firstPaid)) {
			firstPaid = old.OccurredAt
		}
	}
	var used bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.seller_settlement_receipts WHERE upper(regexp_replace(bank_reference,'[^A-Za-z0-9]','','g'))=$1)`, reference).Scan(&used); err != nil {
		return v, err
	}
	if used {
		return v, errReferenceUsed
	}
	if v.PaymentID == "" {
		return v, errors.New("a recognized customer payment is required before recording seller settlement")
	}
	if (in.Direction == "paid" && (v.PaymentState != "recognized" || in.Amount > v.Outstanding)) || (in.Direction == "returned" && in.Amount > v.Paid-v.Returned) {
		return v, errors.New("the transfer exceeds the unsettled or returnable amount")
	}
	var paidAt time.Time
	if err = tx.QueryRow(ctx, `SELECT paid_at FROM app.payments WHERE id=$1::uuid`, v.PaymentID).Scan(&paidAt); err != nil {
		return v, err
	}
	if in.OccurredAt.Before(paidAt) {
		return v, errors.New("seller settlement cannot predate the customer payment")
	}
	if in.Direction == "returned" && in.OccurredAt.Before(firstPaid) {
		return v, errors.New("a returned transfer cannot predate the first transfer to the seller")
	}
	err = tx.QueryRow(ctx, `INSERT INTO app.seller_settlement_receipts(payment_id,attempt_id,supplier_organization_id,bank_reference,amount_kobo,direction,occurred_at,recorded_by,evidence) VALUES($1::uuid,$2::uuid,$3::uuid,$4,$5,$6,$7,$8::uuid,$9) RETURNING id::text`, v.PaymentID, attempt, org, in.Reference, in.Amount, in.Direction, in.OccurredAt, actor, in.Evidence).Scan(&in.ID)
	var duplicate *pgconn.PgError
	if errors.As(err, &duplicate) && duplicate.Code == "23505" {
		return v, errReferenceUsed
	}
	if err != nil {
		return v, err
	}
	if _, err = ledger.NewPostgresStore(s.pool).PostSellerSettlementTx(ctx, tx, in.ID, in.Amount, in.Direction, in.OccurredAt); err != nil {
		return v, err
	}
	meta, _ := json.Marshal(map[string]any{"attempt_id": attempt, "payment_id": v.PaymentID, "amount_kobo": in.Amount, "direction": in.Direction})
	if _, err = tx.Exec(ctx, `INSERT INTO app.audit_events(actor_user_id,organization_id,action,resource_type,resource_id,outcome,severity,metadata) VALUES($1::uuid,$2::uuid,'seller.settlement.recorded','seller_settlement_receipt',$3,'success','high',$4::jsonb)`, actor, org, in.ID, meta); err != nil {
		return v, err
	}
	notice := notifications.Event{ID: "seller-settlement:" + in.ID, Type: "SellerSettlementRecorded", OrganizationID: org, Priority: notifications.PriorityCritical, Reference: attempt, NextAction: "Open your bank settings to review the recorded seller payout or return.", SecurePath: "/workspace/settings/settlement"}
	payload, err := json.Marshal(map[string]any{"notification": notice})
	if err != nil {
		return v, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app.outbox_events(aggregate_type,aggregate_id,event_type,payload,idempotency_key) VALUES('seller_settlement_receipt',$1,'notification.requested',$2::jsonb,$3)`, in.ID, payload, notice.ID); err != nil {
		return v, err
	}
	updated, err := readPayout(ctx, tx, attempt, org)
	if err != nil {
		return v, err
	}
	return updated, tx.Commit(ctx)
}
