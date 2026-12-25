package orders

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"kredit/internal/db"
	"kredit/internal/identifier"
	"kredit/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound       = errors.New("record not found")
	ErrInvalidInput   = errors.New("invalid input")
	ErrAlreadyDecided = errors.New("credit note is already approved or closed")
)

type LineItem struct {
	ID                string       `json:"id"`
	OrderID           string       `json:"order_id"`
	SKU               string       `json:"sku"`
	Description       string       `json:"description"`
	UnitPriceKobo     ledger.Money `json:"unit_price_kobo"`
	Quantity          int64        `json:"quantity"`
	FulfilledQuantity int64        `json:"fulfilled_quantity"`
	ReturnedQuantity  int64        `json:"returned_quantity"`
	TotalKobo         ledger.Money `json:"total_kobo"`
	CreatedAt         time.Time    `json:"created_at"`
}

type Shipment struct {
	ID                     string         `json:"id"`
	OrderID                string         `json:"order_id"`
	SupplierOrganizationID string         `json:"supplier_organization_id"`
	TrackingReference      string         `json:"tracking_reference"`
	Carrier                string         `json:"carrier"`
	DispatchedBy           string         `json:"dispatched_by"`
	DispatchedAt           time.Time      `json:"dispatched_at"`
	Status                 string         `json:"status"`
	Items                  []ShipmentItem `json:"items,omitempty"`
}

type ShipmentItem struct {
	ShipmentID string `json:"shipment_id"`
	LineItemID string `json:"line_item_id"`
	Quantity   int64  `json:"quantity"`
}

type DeliveryReceipt struct {
	ID              string    `json:"id"`
	ShipmentID      string    `json:"shipment_id"`
	OrderID         string    `json:"order_id"`
	ReceivedBy      string    `json:"received_by"`
	ReceivedAt      time.Time `json:"received_at"`
	ConditionNotes  string    `json:"condition_notes"`
	SignedProofHash string    `json:"signed_proof_hash"`
}

type CreditNote struct {
	ID                     string       `json:"id"`
	OrderID                string       `json:"order_id"`
	ObligationID           string       `json:"obligation_id,omitempty"`
	SupplierOrganizationID string       `json:"supplier_organization_id"`
	AmountKobo             ledger.Money `json:"amount_kobo"`
	Reason                 string       `json:"reason"`
	IssuedBy               string       `json:"issued_by"`
	ApprovedBy             string       `json:"approved_by,omitempty"`
	Status                 string       `json:"status"`
	CreatedAt              time.Time    `json:"created_at"`
	ApprovedAt             *time.Time   `json:"approved_at,omitempty"`
}

type DispatchInput struct {
	OrderID                string
	SupplierOrganizationID string
	TrackingReference      string
	Carrier                string
	DispatchedBy           string
	Items                  []ShipmentItem
}

type DeliveryInput struct {
	ShipmentID     string
	OrderID        string
	ReceivedBy     string
	ConditionNotes string
	SignedProof    string
}

type CreditNoteInput struct {
	OrderID                string
	ObligationID           string
	SupplierOrganizationID string
	AmountKobo             ledger.Money
	Reason                 string
	IssuedBy               string
}

type Service interface {
	CreateLineItems(ctx context.Context, orderID string, items []LineItem) error
	ListLineItems(ctx context.Context, orderID string) ([]LineItem, error)
	DispatchShipment(ctx context.Context, input DispatchInput) (Shipment, error)
	RecordDeliveryReceipt(ctx context.Context, input DeliveryInput) (DeliveryReceipt, error)
	CreateCreditNote(ctx context.Context, input CreditNoteInput) (CreditNote, error)
	ApproveCreditNote(ctx context.Context, noteID, reviewerID string) error
	ListShipments(ctx context.Context, orderID string) ([]Shipment, error)
	ListCreditNotes(ctx context.Context, orderID string) ([]CreditNote, error)
}

// In-memory Store for unit tests and local simulation
type MemoryStore struct {
	mu          sync.RWMutex
	lineItems   map[string][]LineItem
	shipments   map[string]*Shipment
	receipts    map[string]*DeliveryReceipt
	creditNotes map[string]*CreditNote
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		lineItems:   make(map[string][]LineItem),
		shipments:   make(map[string]*Shipment),
		receipts:    make(map[string]*DeliveryReceipt),
		creditNotes: make(map[string]*CreditNote),
	}
}

func (m *MemoryStore) CreateLineItems(ctx context.Context, orderID string, items []LineItem) error {
	if err := validateLineItems(orderID, items); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	stored := append([]LineItem(nil), items...)
	for i := range stored {
		stored[i].ID = identifier.New()
		stored[i].OrderID = orderID
		stored[i].TotalKobo = stored[i].UnitPriceKobo * ledger.Money(stored[i].Quantity)
		stored[i].CreatedAt = time.Now().UTC()
	}
	m.lineItems[orderID] = append(m.lineItems[orderID], stored...)
	return nil
}

func (m *MemoryStore) ListLineItems(ctx context.Context, orderID string) ([]LineItem, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	items, ok := m.lineItems[orderID]
	if !ok {
		return []LineItem{}, nil
	}
	out := make([]LineItem, len(items))
	copy(out, items)
	return out, nil
}

func (m *MemoryStore) DispatchShipment(ctx context.Context, input DispatchInput) (Shipment, error) {
	if err := validateDispatch(input); err != nil {
		return Shipment{}, err
	}
	if err := ctx.Err(); err != nil {
		return Shipment{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Validate the whole batch before changing any line. A bad later item
	// must not leave an earlier line partially fulfilled.
	positions := make(map[string]int, len(m.lineItems[input.OrderID]))
	for i, it := range m.lineItems[input.OrderID] {
		positions[it.ID] = i
	}
	for _, it := range input.Items {
		index, ok := positions[it.LineItemID]
		if !ok {
			return Shipment{}, ErrInvalidInput
		}
		line := m.lineItems[input.OrderID][index]
		if it.Quantity > line.Quantity-line.FulfilledQuantity {
			return Shipment{}, ErrInvalidInput
		}
	}
	shipment := Shipment{ID: identifier.New(), OrderID: input.OrderID, SupplierOrganizationID: input.SupplierOrganizationID,
		TrackingReference: input.TrackingReference, Carrier: input.Carrier, DispatchedBy: input.DispatchedBy,
		DispatchedAt: time.Now().UTC(), Status: "in_transit", Items: make([]ShipmentItem, len(input.Items))}
	for i, it := range input.Items {
		m.lineItems[input.OrderID][positions[it.LineItemID]].FulfilledQuantity += it.Quantity
		shipment.Items[i] = ShipmentItem{ShipmentID: shipment.ID, LineItemID: it.LineItemID, Quantity: it.Quantity}
	}
	m.shipments[shipment.ID] = &shipment
	return cloneShipment(shipment), nil
}

func (m *MemoryStore) ListShipments(ctx context.Context, orderID string) ([]Shipment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Shipment{}
	for _, s := range m.shipments {
		if s.OrderID == orderID {
			out = append(out, cloneShipment(*s))
		}
	}
	return out, nil
}

func (m *MemoryStore) RecordDeliveryReceipt(ctx context.Context, input DeliveryInput) (DeliveryReceipt, error) {
	if err := validateDelivery(input); err != nil {
		return DeliveryReceipt{}, err
	}
	if err := ctx.Err(); err != nil {
		return DeliveryReceipt{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	shipment, ok := m.shipments[input.ShipmentID]
	if !ok || shipment.OrderID != input.OrderID {
		return DeliveryReceipt{}, ErrNotFound
	}
	hash := sha256.Sum256([]byte(input.SignedProof))
	proof := hex.EncodeToString(hash[:])
	for _, existing := range m.receipts {
		if existing.ShipmentID == input.ShipmentID {
			if sameReceiptIntent(*existing, input, proof) {
				return *existing, nil
			}
			return DeliveryReceipt{}, ErrConflict
		}
	}
	if shipment.Status != "in_transit" {
		return DeliveryReceipt{}, ErrConflict
	}
	receipt := DeliveryReceipt{ID: identifier.New(), ShipmentID: input.ShipmentID, OrderID: input.OrderID,
		ReceivedBy: input.ReceivedBy, ReceivedAt: time.Now().UTC(), ConditionNotes: input.ConditionNotes, SignedProofHash: proof}
	m.receipts[receipt.ID] = &receipt
	shipment.Status = "delivered"
	return receipt, nil
}

func (m *MemoryStore) CreateCreditNote(ctx context.Context, input CreditNoteInput) (CreditNote, error) {
	if err := validateCreditNote(input); err != nil {
		return CreditNote{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cn := &CreditNote{
		ID:                     identifier.New(),
		OrderID:                input.OrderID,
		ObligationID:           input.ObligationID,
		SupplierOrganizationID: input.SupplierOrganizationID,
		AmountKobo:             input.AmountKobo,
		Reason:                 input.Reason,
		IssuedBy:               input.IssuedBy,
		Status:                 "draft",
		CreatedAt:              time.Now().UTC(),
	}
	m.creditNotes[cn.ID] = cn
	return cloneCreditNote(*cn), nil
}

func (m *MemoryStore) ApproveCreditNote(ctx context.Context, noteID, reviewerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cn, ok := m.creditNotes[noteID]
	if !ok {
		return ErrNotFound
	}
	if reviewerID == "" {
		return ErrInvalidInput
	}
	if identity, ok := db.TenantFromContext(ctx); ok && (identity.UserID != reviewerID || identity.OrganizationID != cn.SupplierOrganizationID) {
		return ErrAuthority
	}
	if cn.Status != "draft" {
		return ErrAlreadyDecided
	}
	// This store has no ledger, so it can never truthfully apply a reduction.
	if cn.ObligationID == "" {
		return ErrDebtNotActive
	}
	return ErrFinancialApplicationUnavailable
}

func (m *MemoryStore) ListCreditNotes(ctx context.Context, orderID string) ([]CreditNote, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []CreditNote{}
	for _, cn := range m.creditNotes {
		if cn.OrderID == orderID {
			out = append(out, cloneCreditNote(*cn))
		}
	}
	return out, nil
}

// PostgresStore implements Service with SQL and Row-Level Security
type PostgresStore struct {
	pool   *pgxpool.Pool
	ledger ledger.Service
}

func NewPostgresStore(pool *pgxpool.Pool, l ...ledger.Service) *PostgresStore {
	var led ledger.Service
	if len(l) > 0 {
		led = l[0]
	}
	return &PostgresStore{pool: pool, ledger: led}
}

func (p *PostgresStore) beginTx(ctx context.Context, explicitOrg, explicitUser string) (pgx.Tx, error) {
	if p.pool == nil {
		return nil, errors.New("database pool unavailable")
	}
	identity, _ := db.TenantFromContext(ctx)
	if (identity.UserID != "" && explicitUser != "" && identity.UserID != explicitUser) ||
		(identity.OrganizationID != "" && explicitOrg != "" && identity.OrganizationID != explicitOrg) {
		return nil, ErrAuthority
	}
	if identity.UserID == "" {
		identity.UserID = explicitUser
	}
	if identity.OrganizationID == "" {
		identity.OrganizationID = explicitOrg
	}
	if identity.UserID == "" {
		return nil, ErrAuthority
	}
	return (&db.ScopedDatabase{Pool: p.pool}).Begin(db.WithTenantContext(ctx, identity.UserID, identity.OrganizationID))
}

func (p *PostgresStore) CreateLineItems(ctx context.Context, orderID string, items []LineItem) error {
	if err := validateLineItems(orderID, items); err != nil {
		return err
	}
	tx, err := p.beginTx(ctx, "", "")
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockSupplierOrder(ctx, tx, orderID, []string{"owner", "administrator", "sales"}); err != nil {
		return err
	}
	for _, it := range items {
		total := it.UnitPriceKobo * ledger.Money(it.Quantity)
		_, err := tx.Exec(ctx, `
			INSERT INTO app.order_line_items (order_id, sku, description, unit_price_kobo, quantity, fulfilled_quantity, returned_quantity, total_kobo)
			VALUES ($1::uuid, $2, $3, $4, $5, 0, 0, $6)
		`, orderID, it.SKU, it.Description, int64(it.UnitPriceKobo), it.Quantity, int64(total))
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (p *PostgresStore) ListLineItems(ctx context.Context, orderID string) ([]LineItem, error) {
	tx, err := p.beginTx(ctx, "", "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		SELECT id::text, order_id::text, sku, description, unit_price_kobo, quantity, fulfilled_quantity, returned_quantity, total_kobo, created_at
		FROM app.order_line_items
		WHERE order_id = $1::uuid
		ORDER BY created_at, id
	`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LineItem{}
	for rows.Next() {
		var it LineItem
		var up, tot int64
		if err := rows.Scan(&it.ID, &it.OrderID, &it.SKU, &it.Description, &up, &it.Quantity, &it.FulfilledQuantity, &it.ReturnedQuantity, &tot, &it.CreatedAt); err != nil {
			return nil, err
		}
		it.UnitPriceKobo = ledger.Money(up)
		it.TotalKobo = ledger.Money(tot)
		out = append(out, it)
	}
	return out, rows.Err()
}

func (p *PostgresStore) DispatchShipment(ctx context.Context, input DispatchInput) (Shipment, error) {
	if err := validateDispatch(input); err != nil {
		return Shipment{}, err
	}
	tx, err := p.beginTx(ctx, input.SupplierOrganizationID, input.DispatchedBy)
	if err != nil {
		return Shipment{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockSupplierOrder(ctx, tx, input.OrderID, []string{"owner", "administrator", "sales"}); err != nil {
		return Shipment{}, err
	}
	var shipment Shipment
	err = tx.QueryRow(ctx, `INSERT INTO app.order_shipments(order_id,supplier_organization_id,tracking_reference,carrier,dispatched_by,status)
        VALUES($1::uuid,$2::uuid,$3,$4,$5::uuid,'in_transit')
        RETURNING id::text,order_id::text,supplier_organization_id::text,tracking_reference,carrier,dispatched_by::text,dispatched_at,status`,
		input.OrderID, input.SupplierOrganizationID, input.TrackingReference, input.Carrier, input.DispatchedBy).
		Scan(&shipment.ID, &shipment.OrderID, &shipment.SupplierOrganizationID, &shipment.TrackingReference, &shipment.Carrier, &shipment.DispatchedBy, &shipment.DispatchedAt, &shipment.Status)
	if err != nil {
		return Shipment{}, err
	}
	for _, item := range sortedShipmentItems(input.Items) {
		// A composite foreign key binds both parents to this order. The
		// database trigger increments fulfillment once, with a locked,
		// bounded update. Never increment again at the application layer.
		if _, err = tx.Exec(ctx, `INSERT INTO app.order_shipment_items(shipment_id,line_item_id,order_id,quantity)
            VALUES($1::uuid,$2::uuid,$3::uuid,$4)`, shipment.ID, item.LineItemID, input.OrderID, item.Quantity); err != nil {
			return Shipment{}, err
		}
		shipment.Items = append(shipment.Items, ShipmentItem{ShipmentID: shipment.ID, LineItemID: item.LineItemID, Quantity: item.Quantity})
	}
	return shipment, tx.Commit(ctx)
}

func (p *PostgresStore) RecordDeliveryReceipt(ctx context.Context, input DeliveryInput) (DeliveryReceipt, error) {
	if err := validateDelivery(input); err != nil {
		return DeliveryReceipt{}, err
	}
	hash := sha256.Sum256([]byte(input.SignedProof))
	proof := hex.EncodeToString(hash[:])
	tx, err := p.beginTx(ctx, "", input.ReceivedBy)
	if err != nil {
		return DeliveryReceipt{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var receipt DeliveryReceipt
	const columns = `id::text,shipment_id::text,order_id::text,received_by::text,received_at,condition_notes,signed_proof_hash`
	err = tx.QueryRow(ctx, `INSERT INTO app.order_delivery_receipts(shipment_id,order_id,received_by,condition_notes,signed_proof_hash)
        VALUES($1::uuid,$2::uuid,$3::uuid,$4,$5) ON CONFLICT(shipment_id) DO NOTHING RETURNING `+columns,
		input.ShipmentID, input.OrderID, input.ReceivedBy, input.ConditionNotes, proof).
		Scan(&receipt.ID, &receipt.ShipmentID, &receipt.OrderID, &receipt.ReceivedBy, &receipt.ReceivedAt, &receipt.ConditionNotes, &receipt.SignedProofHash)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `SELECT `+columns+` FROM app.order_delivery_receipts WHERE shipment_id=$1::uuid`, input.ShipmentID).
			Scan(&receipt.ID, &receipt.ShipmentID, &receipt.OrderID, &receipt.ReceivedBy, &receipt.ReceivedAt, &receipt.ConditionNotes, &receipt.SignedProofHash)
		if err == nil && !sameReceiptIntent(receipt, input, proof) {
			return DeliveryReceipt{}, ErrConflict
		}
	}
	if err != nil {
		return DeliveryReceipt{}, err
	}
	// The AFTER INSERT trigger performs the narrowly authorized transition.
	// A buyer receives no general UPDATE privilege on supplier shipments.
	return receipt, tx.Commit(ctx)
}

func (p *PostgresStore) CreateCreditNote(ctx context.Context, input CreditNoteInput) (CreditNote, error) {
	if err := validateCreditNote(input); err != nil {
		return CreditNote{}, err
	}
	tx, err := p.beginTx(ctx, input.SupplierOrganizationID, input.IssuedBy)
	if err != nil {
		return CreditNote{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockSupplierOrder(ctx, tx, input.OrderID, []string{"owner", "administrator", "sales"}); err != nil {
		return CreditNote{}, err
	}
	var canonical string
	err = tx.QueryRow(ctx, `SELECT id::text FROM app.obligations WHERE credit_request_id=$1::uuid AND supplier_organization_id=$2::uuid`, input.OrderID, input.SupplierOrganizationID).Scan(&canonical)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return CreditNote{}, err
	}
	if input.ObligationID != "" && input.ObligationID != canonical {
		return CreditNote{}, ErrInvalidInput
	}
	input.ObligationID = canonical

	var cn CreditNote
	var amount int64
	var obID *string
	if input.ObligationID != "" {
		obID = &input.ObligationID
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO app.order_credit_notes (order_id, obligation_id, supplier_organization_id, amount_kobo, reason, issued_by, status)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6::uuid, 'draft')
		RETURNING id::text, order_id::text, COALESCE(obligation_id::text, ''), supplier_organization_id::text, amount_kobo, reason, issued_by::text, status, created_at
	`, input.OrderID, obID, input.SupplierOrganizationID, int64(input.AmountKobo), input.Reason, input.IssuedBy).
		Scan(&cn.ID, &cn.OrderID, &cn.ObligationID, &cn.SupplierOrganizationID, &amount, &cn.Reason, &cn.IssuedBy, &cn.Status, &cn.CreatedAt)
	if err != nil {
		return CreditNote{}, err
	}
	cn.AmountKobo = ledger.Money(amount)
	if err := tx.Commit(ctx); err != nil {
		return CreditNote{}, err
	}
	return cn, nil
}

// ledgerAdjuster is the ledger's transactional adjustment method. Approving a
// credit note forgives debt, so the journal entry and the balance it forgives
// have to commit or roll back together; ledger.PostAdjustment opens its own
// transaction and cannot do that.
type ledgerAdjuster interface {
	PostAdjustmentTx(context.Context, pgx.Tx, string, ledger.Money, string, time.Time, string) (ledger.Transaction, error)
}

// ApproveCreditNote forgives buyer debt, so it follows the same sequence as
// operations.adjustTx (the write-off path): lock the obligation, refuse an
// amount it cannot cover, refuse to consume principal a bank is already
// collecting, post the journal inside this transaction, reduce the schedule,
// then move the balance through the one shared writer.
func (p *PostgresStore) ApproveCreditNote(ctx context.Context, noteID, reviewerID string) error {
	tx, err := p.beginTx(ctx, "", reviewerID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var orderID, state, approvedBy string
	err = tx.QueryRow(ctx, `SELECT order_id::text FROM app.order_credit_notes WHERE id=$1::uuid`, noteID).Scan(&orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err = lockSupplierOrder(ctx, tx, orderID, []string{"owner"}); err != nil {
		return err
	}
	var bound string
	err = tx.QueryRow(ctx, `SELECT status,COALESCE(approved_by::text,''),COALESCE(obligation_id::text,'') FROM app.order_credit_notes WHERE id=$1::uuid FOR UPDATE`, noteID).Scan(&state, &approvedBy, &bound)
	if err != nil {
		return err
	}
	// A note approved with no obligation reduced nothing. Notes approved that
	// way before migration 216 are completed here instead of replayed as done.
	unapplied := state == "approved" && bound == ""
	if state == "approved" && !unapplied && approvedBy == reviewerID {
		return tx.Commit(ctx)
	}
	if state != "draft" && !unapplied {
		return ErrAlreadyDecided
	}
	// A note drafted before the customer confirmed receipt was saved without an
	// obligation. Bind it to the order's own one now, or keep it a draft.
	var canonical string
	err = tx.QueryRow(ctx, `SELECT id::text FROM app.obligations WHERE credit_request_id=$1::uuid`, orderID).Scan(&canonical)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrDebtNotActive
	}
	if err != nil {
		return err
	}

	var obligation, suppOrgID string
	var amountKobo int64
	err = tx.QueryRow(ctx, `
		UPDATE app.order_credit_notes
		SET status = 'approved', approved_by = $2::uuid, approved_at = now(), obligation_id = COALESCE(obligation_id, $3::uuid)
		WHERE id = $1::uuid AND (status = 'draft' OR obligation_id IS NULL)
		RETURNING obligation_id::text, supplier_organization_id::text, amount_kobo
	`, noteID, reviewerID, canonical).Scan(&obligation, &suppOrgID, &amountKobo)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAlreadyDecided
		}
		return err
	}

	amount := ledger.Money(amountKobo)

	var requestID string
	var outstanding, principal ledger.Money
	if err = tx.QueryRow(ctx, `SELECT credit_request_id::text,outstanding_kobo,principal_kobo FROM app.obligations WHERE id=$1::uuid AND supplier_organization_id=$2::uuid AND credit_request_id=$3::uuid FOR UPDATE`, obligation, suppOrgID, orderID).Scan(&requestID, &outstanding, &principal); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	// Clamping the balance while posting the full amount to the journal would
	// leave the difference as a permanent ledger discrepancy. Refuse instead.
	if amount > outstanding {
		return fmt.Errorf("%w: credit note of %d kobo exceeds the %d kobo outstanding", ErrInvalidInput, amountKobo, int64(outstanding))
	}
	if err = db.GuardUnreservedReduction(ctx, tx, obligation, int64(outstanding-amount)); err != nil {
		return err
	}
	adjuster, ok := p.ledger.(ledgerAdjuster)
	if !ok {
		return errors.New("credit notes against an obligation require a ledger that posts inside this transaction")
	}
	if _, err = adjuster.PostAdjustmentTx(ctx, tx, noteID, amount, "credit_note", time.Now().UTC(), "credit-note-approval:"+noteID); err != nil {
		return err
	}
	if err = db.ReduceSchedulePrincipalTx(ctx, tx, obligation, outstanding, amount, false); err != nil {
		return err
	}
	if err = db.UpdateObligationBalanceTx(ctx, tx, requestID, obligation, outstanding-amount, principal); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *PostgresStore) ListCreditNotes(ctx context.Context, orderID string) ([]CreditNote, error) {
	tx, err := p.beginTx(ctx, "", "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT id::text, order_id::text, COALESCE(obligation_id::text, ''), supplier_organization_id::text, amount_kobo, reason, issued_by::text, COALESCE(approved_by::text, ''), status, created_at, approved_at
		FROM app.order_credit_notes
		WHERE order_id = $1::uuid
		ORDER BY created_at DESC
	`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CreditNote{}
	for rows.Next() {
		var cn CreditNote
		var amount int64
		if err := rows.Scan(&cn.ID, &cn.OrderID, &cn.ObligationID, &cn.SupplierOrganizationID, &amount, &cn.Reason, &cn.IssuedBy, &cn.ApprovedBy, &cn.Status, &cn.CreatedAt, &cn.ApprovedAt); err != nil {
			return nil, err
		}
		cn.AmountKobo = ledger.Money(amount)
		out = append(out, cn)
	}
	return out, rows.Err()
}

func (p *PostgresStore) ListShipments(ctx context.Context, orderID string) ([]Shipment, error) {
	tx, err := p.beginTx(ctx, "", "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT s.id::text,s.order_id::text,s.supplier_organization_id::text,
        s.tracking_reference,s.carrier,s.dispatched_by::text,s.dispatched_at,s.status,
        i.line_item_id::text,i.quantity
        FROM app.order_shipments s LEFT JOIN app.order_shipment_items i
        ON i.shipment_id=s.id AND i.order_id=s.order_id
        WHERE s.order_id=$1::uuid ORDER BY s.dispatched_at DESC,s.id DESC,i.line_item_id`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Shipment{}
	for rows.Next() {
		var shipment Shipment
		var lineID *string
		var quantity *int64
		if err := rows.Scan(&shipment.ID, &shipment.OrderID, &shipment.SupplierOrganizationID,
			&shipment.TrackingReference, &shipment.Carrier, &shipment.DispatchedBy, &shipment.DispatchedAt,
			&shipment.Status, &lineID, &quantity); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != shipment.ID {
			shipment.Items = []ShipmentItem{}
			out = append(out, shipment)
		}
		if lineID != nil && quantity != nil {
			out[len(out)-1].Items = append(out[len(out)-1].Items, ShipmentItem{ShipmentID: shipment.ID, LineItemID: *lineID, Quantity: *quantity})
		}
	}
	return out, rows.Err()
}
