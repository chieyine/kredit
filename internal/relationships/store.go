package relationships

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kredit/internal/platform/paging"
)

type Consent struct {
	ID            string    `json:"id"`
	BuyerUserID   string    `json:"buyer_user_id"`
	SupplierOrgID string    `json:"supplier_organization_id"`
	ConsentType   string    `json:"consent_type"`
	Version       string    `json:"version"`
	EvidenceHash  string    `json:"evidence_hash"`
	Granted       bool      `json:"granted"`
	CreatedAt     time.Time `json:"created_at"`
}

type Store struct {
	mu       sync.RWMutex
	consents []Consent
	counter  int64
}

// Service is the relationship-consent boundary used by HTTP handlers. The
// development store and PostgreSQL implementation intentionally share the
// same contract so production cannot accidentally depend on process memory.
type Service interface {
	AllowsReminders(context.Context, string, string) (bool, error)
	Record(context.Context, string, string, string, string, string, bool) (Consent, error)
	// List reads one page of a buyer's decisions, newest first, and marks where
	// it ended. The mark is empty on the last page.
	List(ctx context.Context, buyerUserID, before string) ([]Consent, string, error)
	// Current reads the decision now in force for each supplier and purpose.
	Current(ctx context.Context, buyerUserID string) ([]Consent, error)
}

var _ Service = (*Store)(nil)

func NewStore() *Store { return &Store{} }

func (s *Store) Record(_ context.Context, buyerUserID, supplierOrgID, consentType, version, evidenceHash string, granted bool) (Consent, error) {
	if strings.TrimSpace(buyerUserID) == "" || strings.TrimSpace(supplierOrgID) == "" || strings.TrimSpace(consentType) == "" || strings.TrimSpace(version) == "" || strings.TrimSpace(evidenceHash) == "" {
		return Consent{}, errors.New("consent identity, version, and evidence are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counter++
	item := Consent{ID: "consent-" + time.Now().UTC().Format("20060102150405.000000000"), BuyerUserID: buyerUserID, SupplierOrgID: supplierOrgID, ConsentType: consentType, Version: version, EvidenceHash: evidenceHash, Granted: granted, CreatedAt: time.Now().UTC()}
	s.consents = append(s.consents, item)
	return item, nil
}

func (s *Store) List(_ context.Context, buyerUserID, _ string) ([]Consent, string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Consent, 0)
	for _, item := range s.consents {
		if item.BuyerUserID == buyerUserID {
			result = append(result, item)
		}
	}
	return result, "", nil
}

func (s *Store) Current(ctx context.Context, buyerUserID string) ([]Consent, error) {
	all, _, err := s.List(ctx, buyerUserID, "")
	latest := map[[2]string]int{}
	result := []Consent{}
	for _, item := range all {
		key := [2]string{item.SupplierOrgID, item.ConsentType}
		if at, found := latest[key]; found {
			result[at] = item
			continue
		}
		latest[key] = len(result)
		result = append(result, item)
	}
	return result, err
}

// PostgresStore persists consent evidence in the tenant-scoped relationship
// table. UUID validation is deliberate: production identifiers must be
// database identifiers, while the in-memory implementation remains available
// for deterministic development tests.
type PostgresStore struct {
	pool *pgxpool.Pool
}

var _ Service = (*PostgresStore)(nil)

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func (s *PostgresStore) Record(ctx context.Context, buyerUserID, supplierOrgID, consentType, version, evidenceHash string, granted bool) (Consent, error) {
	if strings.TrimSpace(buyerUserID) == "" || strings.TrimSpace(supplierOrgID) == "" || strings.TrimSpace(consentType) == "" || strings.TrimSpace(version) == "" || strings.TrimSpace(evidenceHash) == "" {
		return Consent{}, errors.New("consent identity, version, and evidence are required")
	}
	if s == nil || s.pool == nil {
		return Consent{}, errors.New("relationship database is not configured")
	}
	var item Consent
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Consent{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true), set_config('app.current_organization_id', $2, true)`, buyerUserID, supplierOrgID); err != nil {
		return Consent{}, err
	}
	var related bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM app.trade_relationships relationship
			JOIN app.businesses business ON business.id = relationship.buyer_business_id
			WHERE relationship.supplier_organization_id = $2::uuid
			  AND business.owner_user_id = $1::uuid
			  AND relationship.status IN ('invited', 'active')
  ) OR EXISTS(SELECT 1 FROM app.trade_lines WHERE buyer_user_id=$1::uuid AND supplier_organization_id=$2::uuid)
    OR EXISTS(SELECT 1 FROM app.credit_requests WHERE buyer_user_id=$1::uuid AND supplier_organization_id=$2::uuid)`, buyerUserID, supplierOrgID).Scan(&related); err != nil {
		return Consent{}, err
	}
	if !related && !granted {
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.relationship_consents WHERE buyer_user_id=$1::uuid AND supplier_organization_id=$2::uuid AND consent_type=$3)`, buyerUserID, supplierOrgID, consentType).Scan(&related); err != nil {
			return Consent{}, err
		}
	}
	if !related {
		return Consent{}, errors.New("buyer has no active relationship with this supplier")
	}

	if err := tx.QueryRow(ctx, `
			INSERT INTO app.relationship_consents
				(buyer_user_id, supplier_organization_id, consent_type, version, evidence_hash, granted)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6)
			RETURNING id::text, buyer_user_id::text, supplier_organization_id::text,
				consent_type, version, evidence_hash, granted, created_at`,
		buyerUserID, supplierOrgID, consentType, version, evidenceHash, granted,
	).Scan(&item.ID, &item.BuyerUserID, &item.SupplierOrgID, &item.ConsentType, &item.Version, &item.EvidenceHash, &item.Granted, &item.CreatedAt); err != nil {
		return Consent{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Consent{}, err
	}
	return item, nil
}

const consentColumns = `id::text,buyer_user_id::text,supplier_organization_id::text,consent_type,version,evidence_hash,granted,created_at`

func (s *PostgresStore) List(ctx context.Context, buyerUserID, before string) ([]Consent, string, error) {
	after, err := paging.Parse(before)
	if err != nil {
		return nil, "", err
	}
	query, args := `SELECT `+consentColumns+` FROM app.relationship_consents WHERE buyer_user_id=$1::uuid`, []any{buyerUserID, paging.Size}
	if after != nil {
		query, args = query+` AND (created_at,id)<($3::timestamptz,$4::uuid)`, append(args, after.At, after.ID)
	}
	items, err := s.read(ctx, buyerUserID, query+` ORDER BY created_at DESC,id DESC LIMIT $2`, args...)
	if err != nil || len(items) < paging.Size {
		return items, "", err
	}
	last := items[len(items)-1]
	return items, paging.Cursor{At: last.CreatedAt, ID: last.ID}.String(), nil
}

func (s *PostgresStore) Current(ctx context.Context, buyerUserID string) ([]Consent, error) {
	return s.read(ctx, buyerUserID, `SELECT DISTINCT ON(supplier_organization_id,consent_type) `+consentColumns+` FROM app.relationship_consents WHERE buyer_user_id=$1::uuid ORDER BY supplier_organization_id,consent_type,created_at DESC,id DESC LIMIT 5000`, buyerUserID)
}

func (s *PostgresStore) read(ctx context.Context, buyerUserID, query string, args ...any) ([]Consent, error) {
	if s == nil || s.pool == nil || strings.TrimSpace(buyerUserID) == "" {
		return nil, errors.New("relationship database and buyer identity are required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, buyerUserID); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Consent, 0)
	for rows.Next() {
		var item Consent
		if err := rows.Scan(&item.ID, &item.BuyerUserID, &item.SupplierOrgID, &item.ConsentType, &item.Version, &item.EvidenceHash, &item.Granted, &item.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) AllowsReminders(_ context.Context, buyer, org string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := len(s.consents) - 1; i >= 0; i-- {
		c := s.consents[i]
		if c.BuyerUserID == buyer && c.SupplierOrgID == org && c.ConsentType == "payment_reminders" {
			return c.Granted, nil
		}
	}
	return false, nil
}
func (s *PostgresStore) AllowsReminders(ctx context.Context, buyer, org string) (bool, error) {
	if s.pool == nil {
		return false, errors.New("relationship database unavailable")
	}
	if buyer == "" || org == "" {
		return false, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('app.current_organization_id',$2,true)`, buyer, org); err != nil {
		return false, err
	}
	var granted bool
	err = tx.QueryRow(ctx, `SELECT COALESCE((SELECT granted FROM app.relationship_consents WHERE buyer_user_id=$1::uuid AND supplier_organization_id=$2::uuid AND consent_type='payment_reminders' ORDER BY created_at DESC,id DESC LIMIT 1),false)`, buyer, org).Scan(&granted)
	return granted, err
}
