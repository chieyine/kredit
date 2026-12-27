package paymentclaims

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"kredit/internal/access"
	"kredit/internal/db"
	"kredit/internal/identifier"
	"kredit/internal/ledger"
	"kredit/internal/payments"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresStore struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool, now: func() time.Time { return time.Now().UTC() }}
}

func (s *PostgresStore) Create(ctx context.Context, input CreateInput) (Claim, error) {
	if s == nil || s.pool == nil {
		return Claim{}, errors.New("payment claim database is unavailable")
	}
	if input.ObligationID == "" || input.BuyerUserID == "" || input.AmountKobo <= 0 || input.TransferReference == "" || input.IdempotencyKey == "" {
		return Claim{}, errors.New("obligation, buyer, positive amount, transfer reference, and idempotency key are required")
	}
	if identity, ok := db.TenantFromContext(ctx); ok && identity.UserID != "" && identity.UserID != input.BuyerUserID {
		return Claim{}, errors.New("payment claim buyer does not match the authenticated actor")
	}
	input.SourceAccountMasked = strings.TrimSpace(input.SourceAccountMasked)
	input.TransferReference = strings.TrimSpace(input.TransferReference)
	input.EvidenceDocumentID = strings.TrimSpace(input.EvidenceDocumentID)
	input.IdempotencyKey = strings.TrimSpace(input.IdempotencyKey)
	if input.TransferReference == "" || input.IdempotencyKey == "" {
		return Claim{}, errors.New("transfer reference and idempotency key are required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Claim{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// CreateInput's buyer is supplied by the authenticated handler. Always clear
	// supplier scope: a claim must not borrow the seller's financial permissions.
	if err = db.SetTenantContext(db.WithTenantContext(ctx, input.BuyerUserID, ""), tx); err != nil {
		return Claim{}, err
	}
	// Serialize retries even if a reused key names another obligation. Never
	// disclose the existing claim until its owner and full intent match.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "payment-claim:"+input.IdempotencyKey); err != nil {
		return Claim{}, err
	}
	var existing Claim
	err = tx.QueryRow(ctx, claimSelect+` WHERE idempotency_key=$1`, input.IdempotencyKey).Scan(claimFields(&existing)...)
	if err == nil {
		if !sameClaimIntent(existing, input) {
			return Claim{}, errors.New("idempotency key belongs to a different payment claim")
		}
		return existing, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Claim{}, err
	}
	var remaining ledger.Money
	var supplier, currency string
	// The narrow capability verifies current owner/delegated claim authority and holds the
	// common obligation lock without giving buyers UPDATE rights to the debt.
	err = tx.QueryRow(ctx, `SELECT outstanding_kobo,supplier_organization_id::text,currency FROM app.lock_buyer_payment_claim($1::uuid)`, input.ObligationID).Scan(&remaining, &supplier, &currency)
	if err != nil {
		return Claim{}, err
	}
	if input.AmountKobo > remaining {
		return Claim{}, errors.New("claim exceeds outstanding amount")
	}
	now := s.now()
	if input.PaidAt.IsZero() {
		input.PaidAt = now
	}
	if input.PaidAt.After(now.Add(5 * time.Minute)) {
		return Claim{}, errors.New("payment date cannot be in the future")
	}
	// The obligation lock above serializes this check. A repeated or often
	// unconfirmed report is still saved for the supplier to review, but it no
	// longer holds back collection.
	reference := payments.NormalizeReference(input.TransferReference)
	if len(reference) < 3 {
		return Claim{}, errors.New("transfer reference must include at least 3 letters or numbers")
	}
	if input.EvidenceDocumentID != "" {
		var clean bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.documents WHERE id=$1::uuid AND uploaded_by=$2::uuid AND scan_state='CLEAN' AND upload_completed_at IS NOT NULL)`, input.EvidenceDocumentID, input.BuyerUserID).Scan(&clean); err != nil {
			return Claim{}, err
		}
		if !clean {
			return Claim{}, errors.New("evidence document must be uploaded by you and pass security scanning")
		}
	}
	var used, repeated bool
	var unconfirmed int
	if err = tx.QueryRow(ctx, `WITH earlier AS (SELECT state,hold_expires_at,upper(regexp_replace(transfer_reference,'[^A-Za-z0-9]','','g'))=$2 AND $2<>'' same FROM app.payment_claims WHERE obligation_id=$1::uuid)
 SELECT COALESCE(bool_or(same AND (state='confirmed' OR state='pending' AND hold_expires_at>now())),false) OR EXISTS(SELECT 1 FROM app.payments WHERE obligation_id=$1::uuid AND state='recognized' AND $2<>'' AND upper(regexp_replace(COALESCE(provider_reference,''),'[^A-Za-z0-9]','','g'))=$2),
 COALESCE(bool_or(same AND (state IN ('rejected','expired') OR state='pending' AND hold_expires_at<=now())),false),
 count(*) FILTER(WHERE state IN ('rejected','expired') OR state='pending' AND hold_expires_at<=now()) FROM earlier`, input.ObligationID, reference).Scan(&used, &repeated, &unconfirmed); err != nil {
		return Claim{}, err
	}
	if used {
		return Claim{}, ErrReferenceUsed
	}
	hold := !repeated && unconfirmed < maxUnconfirmedClaims
	var claim Claim
	err = tx.QueryRow(ctx, `INSERT INTO app.payment_claims
  (id,obligation_id,buyer_user_id,supplier_organization_id,amount_kobo,currency,paid_at,source_account_masked,transfer_reference,evidence_document_id,hold_expires_at,idempotency_key)
  VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,$6,$7,NULLIF($8,''),$9,NULLIF($10,'')::uuid,CASE WHEN $13 THEN $11::timestamptz ELSE now()+interval '1 microsecond' END,$12)
  RETURNING id::text,obligation_id::text,buyer_user_id::text,supplier_organization_id::text,amount_kobo,currency,paid_at,COALESCE(source_account_masked,''),transfer_reference,COALESCE(evidence_document_id::text,''),state,hold_expires_at,COALESCE(reviewed_by::text,''),COALESCE(review_reason,''),COALESCE(payment_id::text,''),created_at,reviewed_at`,
		identifier.New(), input.ObligationID, input.BuyerUserID, supplier, int64(input.AmountKobo), currency, input.PaidAt, input.SourceAccountMasked, input.TransferReference, input.EvidenceDocumentID, now.Add(24*time.Hour), input.IdempotencyKey, hold).Scan(claimFields(&claim)...)
	if err != nil {
		return Claim{}, err
	}
	return claim, tx.Commit(ctx)
}

func (s *PostgresStore) beginScoped(ctx context.Context) (pgx.Tx, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("payment claim database is unavailable")
	}
	if _, ok := db.TenantFromContext(ctx); !ok {
		return nil, errors.New("authorized payment claim context is required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if err = db.SetTenantContext(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func (s *PostgresStore) Get(ctx context.Context, id string) (Claim, error) {
	tx, err := s.beginScoped(ctx)
	if err != nil {
		return Claim{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var claim Claim
	identity, _ := db.TenantFromContext(ctx)
	err = tx.QueryRow(ctx, claimSelect+` WHERE id=$1::uuid AND ($2='' OR supplier_organization_id=NULLIF($2,'')::uuid)`, id, identity.OrganizationID).Scan(claimFields(&claim)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Claim{}, ErrNotFound
	}
	if err != nil {
		return Claim{}, err
	}
	return claim, tx.Commit(ctx)
}

// lockReview holds the reviewer's current authority, then the debt, for the rest
// of the transaction. Collection takes the debt before its claims, so a review
// does too.
func lockReview(ctx context.Context, tx pgx.Tx, actor, organization, id string) error {
	if err := access.LockOrganizationAuthority(ctx, tx, actor, organization, access.PermissionManageFinancial); err != nil {
		return err
	}
	var obligation string
	err := tx.QueryRow(ctx, `SELECT obligation_id::text FROM app.payment_claims WHERE id=$1::uuid AND supplier_organization_id=$2::uuid`, id, organization).Scan(&obligation)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err = db.SetObligationContext(ctx, tx, obligation); err != nil {
		return err
	}
	return tx.QueryRow(ctx, `SELECT id::text FROM app.obligations WHERE id=$1::uuid FOR UPDATE`, obligation).Scan(&obligation)
}

func (s *PostgresStore) Decide(ctx context.Context, id, actor, decision, reason, paymentID string) (Claim, error) {
	if decision != Rejected || paymentID != "" {
		return Claim{}, errors.New("confirmation requires the transactional payment confirmation flow")
	}
	reason = strings.TrimSpace(reason)
	identity, ok := db.TenantFromContext(ctx)
	if !ok || identity.OrganizationID == "" || identity.UserID != actor || strings.TrimSpace(actor) == "" || reason == "" {
		return Claim{}, errors.New("authorized supplier reviewer and reason are required")
	}
	tx, err := s.beginScoped(ctx)
	if err != nil {
		return Claim{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = lockReview(ctx, tx, actor, identity.OrganizationID, id); err != nil {
		return Claim{}, err
	}
	var claim Claim
	err = tx.QueryRow(ctx, `UPDATE app.payment_claims SET state='rejected',reviewed_by=$2::uuid,review_reason=$3,reviewed_at=now() WHERE id=$1::uuid AND supplier_organization_id=$4::uuid AND state='pending' RETURNING id::text,obligation_id::text,buyer_user_id::text,supplier_organization_id::text,amount_kobo,currency,paid_at,COALESCE(source_account_masked,''),transfer_reference,COALESCE(evidence_document_id::text,''),state,hold_expires_at,COALESCE(reviewed_by::text,''),COALESCE(review_reason,''),COALESCE(payment_id::text,''),created_at,reviewed_at`, id, actor, reason, identity.OrganizationID).Scan(claimFields(&claim)...)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, claimSelect+` WHERE id=$1::uuid AND supplier_organization_id=$2::uuid`, id, identity.OrganizationID).Scan(claimFields(&claim)...)
		if errors.Is(err, pgx.ErrNoRows) {
			return Claim{}, ErrNotFound
		}
		if err != nil {
			return Claim{}, err
		}
		if claim.State != Rejected || claim.ReviewedBy != actor || claim.ReviewReason != reason {
			return Claim{}, errors.New("payment claim was already decided with different review details")
		}
	} else if err != nil {
		return Claim{}, err
	}
	return claim, tx.Commit(ctx)
}

func (s *PostgresStore) ActiveHold(ctx context.Context, obligationID string, at time.Time) ledger.Money {
	tx, err := s.beginScoped(ctx)
	if err != nil {
		slog.Warn("payment claim hold lookup failed closed", "stage", "begin", "error", err)
		return ledger.Money(1<<63 - 1)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var total ledger.Money
	if err = tx.QueryRow(ctx, `SELECT COALESCE(SUM(amount_kobo),0) FROM app.payment_claims WHERE obligation_id=$1::uuid AND state='pending' AND hold_expires_at>$2`, obligationID, at).Scan(&total); err != nil {
		slog.Warn("payment claim hold lookup failed closed", "stage", "query", "error", err)
		return ledger.Money(1<<63 - 1)
	}
	if err = tx.Commit(ctx); err != nil {
		slog.Warn("payment claim hold lookup failed closed", "stage", "commit", "error", err)
		return ledger.Money(1<<63 - 1)
	}
	return total
}

const claimSelect = `SELECT id::text,obligation_id::text,buyer_user_id::text,supplier_organization_id::text,amount_kobo,currency,paid_at,COALESCE(source_account_masked,''),transfer_reference,COALESCE(evidence_document_id::text,''),state,hold_expires_at,COALESCE(reviewed_by::text,''),COALESCE(review_reason,''),COALESCE(payment_id::text,''),created_at,reviewed_at FROM app.payment_claims`

func claimFields(claim *Claim) []any {
	return []any{&claim.ID, &claim.ObligationID, &claim.BuyerUserID, &claim.SupplierOrganizationID, &claim.AmountKobo, &claim.Currency, &claim.PaidAt, &claim.SourceAccountMasked, &claim.TransferReference, &claim.EvidenceDocumentID, &claim.State, &claim.HoldExpiresAt, &claim.ReviewedBy, &claim.ReviewReason, &claim.PaymentID, &claim.CreatedAt, &claim.ReviewedAt}
}

type transactionalRecorder interface {
	RecordTx(context.Context, pgx.Tx, payments.RecordInput) (payments.Payment, payments.Allocation, error)
	AfterCommit(string)
}

func (s *PostgresStore) Confirm(ctx context.Context, id, actor, reason string, recorder payments.Service) (Claim, error) {
	pg, ok := recorder.(transactionalRecorder)
	if !ok || strings.TrimSpace(actor) == "" || strings.TrimSpace(reason) == "" {
		return Claim{}, errors.New("reviewer, reason, and transactional payment service are required")
	}
	identity, authorized := db.TenantFromContext(ctx)
	if !authorized || identity.OrganizationID == "" || identity.UserID != actor {
		return Claim{}, errors.New("authorized supplier reviewer context is required")
	}
	tx, err := s.beginScoped(ctx)
	if err != nil {
		return Claim{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = lockReview(ctx, tx, actor, identity.OrganizationID, id); err != nil {
		return Claim{}, err
	}
	var claim Claim
	if err = tx.QueryRow(ctx, claimSelect+` WHERE id=$1::uuid FOR UPDATE`, id).Scan(claimFields(&claim)...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Claim{}, ErrNotFound
		}
		return Claim{}, err
	}
	if claim.State == Confirmed {
		if !sameReview(claim, actor, reason) {
			return Claim{}, ErrReviewConflict
		}
		return claim, tx.Commit(ctx)
	}
	if claim.State != Pending {
		return Claim{}, errors.New("payment claim is not pending")
	}
	payment, _, err := pg.RecordTx(ctx, tx, claimPaymentInput(claim, actor))
	if err != nil {
		return Claim{}, err
	}
	var reviewed time.Time
	if err = tx.QueryRow(ctx, `UPDATE app.payment_claims SET state='confirmed',reviewed_by=$2::uuid,review_reason=$3,payment_id=$4::uuid,reviewed_at=now() WHERE id=$1::uuid RETURNING reviewed_at`, id, actor, strings.TrimSpace(reason), payment.ID).Scan(&reviewed); err != nil {
		return Claim{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return Claim{}, err
	}
	pg.AfterCommit(claim.ObligationID)
	claim.State = Confirmed
	claim.ReviewedBy = actor
	claim.ReviewReason = strings.TrimSpace(reason)
	claim.PaymentID = payment.ID
	claim.ReviewedAt = &reviewed
	return claim, nil
}

func (s *PostgresStore) readList(ctx context.Context, where, id string) ([]Claim, error) {
	tx, err := s.beginScoped(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, claimSelect+` WHERE `+where+` ORDER BY created_at DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Claim{}
	for rows.Next() {
		var claim Claim
		if err = rows.Scan(claimFields(&claim)...); err != nil {
			return nil, err
		}
		result = append(result, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return result, tx.Commit(ctx)
}

func (s *PostgresStore) ReadForBuyer(ctx context.Context, id string) ([]Claim, error) {
	if identity, ok := db.TenantFromContext(ctx); !ok || identity.UserID == "" || identity.UserID != id {
		return nil, errors.New("tenant identity mismatch")
	}
	return s.readList(db.WithTenantContext(ctx, id, ""), `buyer_user_id=$1::uuid`, id)
}

func (s *PostgresStore) ReadForSupplier(ctx context.Context, id string) ([]Claim, error) {
	if identity, ok := db.TenantFromContext(ctx); !ok || identity.OrganizationID == "" || identity.OrganizationID != id {
		return nil, errors.New("organization identity mismatch")
	}
	return s.readList(db.WithOrganizationContext(ctx, id), `supplier_organization_id=$1::uuid`, id)
}

func (s *PostgresStore) ReadForObligation(ctx context.Context, id string) ([]Claim, error) {
	return s.readList(ctx, `obligation_id=$1::uuid`, id)
}
