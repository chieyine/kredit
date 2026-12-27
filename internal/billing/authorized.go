package billing

import (
	"context"
	"crypto/hmac"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"kredit/internal/access"
	"kredit/internal/ledger"
)

type FeeService struct {
	store       *Store
	Active      string
	Providers   map[string]FeeProvider
	Fingerprint func(string) string
}

func NewFeeService(pool *pgxpool.Pool, active string, providers map[string]FeeProvider, fingerprint func(string) string) *FeeService {
	return &FeeService{NewStore(pool), active, providers, fingerprint}
}

type SavedAuthorization struct {
	ID       string    `json:"id"`
	Provider string    `json:"provider"`
	State    string    `json:"state"`
	Customer string    `json:"-"`
	Mandate  string    `json:"mandate_reference"`
	URL      string    `json:"authorization_url"`
	Ceiling  int64     `json:"ceiling_kobo"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
	Approved bool      `json:"approved"`
}

const feeAuthSelect = `SELECT id::text,provider,state,customer_reference,mandate_reference,authorization_url,ceiling_kobo,starts_at,ends_at,approved_by IS NOT NULL FROM app.fee_authorizations WHERE organization_id=$1::uuid`

func scanFeeAuth(row pgx.Row) (SavedAuthorization, error) {
	var a SavedAuthorization
	err := row.Scan(&a.ID, &a.Provider, &a.State, &a.Customer, &a.Mandate, &a.URL, &a.Ceiling, &a.StartsAt, &a.EndsAt, &a.Approved)
	// The bank's link is only for a permission still waiting for the customer.
	if a.State != "mandate_pending" {
		a.URL = ""
	}
	return a, err
}
func (s *FeeService) List(ctx context.Context, org, actor string) ([]SavedAuthorization, error) {
	tx, err := s.store.begin(ctx, org, actor)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, feeAuthSelect+` ORDER BY created_at DESC`, org)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SavedAuthorization{}
	for rows.Next() {
		a, e := scanFeeAuth(rows)
		if e != nil {
			return nil, e
		}
		items = append(items, a)
	}
	return items, rows.Err()
}
func lockFeeOwner(ctx context.Context, tx pgx.Tx, org, actor string) error {
	var role access.Role
	if err := tx.QueryRow(ctx, `SELECT m.role FROM app.memberships m JOIN app.users u ON u.id=m.user_id WHERE m.organization_id=$1::uuid AND m.user_id=$2::uuid AND m.status='active' AND u.status='active' FOR SHARE OF m,u`, org, actor).Scan(&role); err != nil {
		return err
	}
	if !access.Can(role, access.PermissionManageFinancial) {
		return errors.New("current business financial authority required")
	}
	return nil
}
func (s *FeeService) Start(ctx context.Context, org, actor string, in FeeCustomer, ceiling int64, consent string) (SavedAuthorization, error) {
	p := s.Providers[s.Active]
	if p == nil || s.Fingerprint == nil || consent != "seller-fees-v1" || ceiling < 20000 || ceiling > 2500000000 {
		return SavedAuthorization{}, errors.New("accept the fee debit terms and choose a valid lifetime ceiling")
	}
	tx, err := s.store.begin(ctx, org, actor)
	if err != nil {
		return SavedAuthorization{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = lockFeeOwner(ctx, tx, org, actor); err != nil {
		return SavedAuthorization{}, err
	}
	if err = tx.QueryRow(ctx, `SELECT legal_name FROM app.organizations WHERE id=$1::uuid`, org).Scan(&in.BusinessName); err != nil {
		return SavedAuthorization{}, err
	}
	in.Email = strings.TrimSpace(in.Email)
	in.Phone = strings.TrimSpace(in.Phone)
	in.Address = strings.TrimSpace(in.Address)
	addrLen := utf8.RuneCountInString(in.Address)
	if len(in.BVN) != 11 || strings.Trim(in.BVN, "0123456789") != "" || in.Email == "" || in.Phone == "" || addrLen == 0 || addrLen > 100 {
		return SavedAuthorization{}, errors.New("complete the business contact details and shareholder BVN")
	}
	if validator, ok := p.(interface{ ValidateFeeCustomer(FeeCustomer) error }); ok {
		if err = validator.ValidateFeeCustomer(in); err != nil {
			return SavedAuthorization{}, err
		}
	}
	// The mandate starts on today's Lagos date, stored as UTC midnight of that
	// date so its UTC formatting sent to the provider names the same day that
	// sameFeeDay compares. Truncating the UTC clock instead would name
	// yesterday between 00:00 and 01:00 in Lagos.
	year, month, day := time.Now().In(time.FixedZone("Africa/Lagos", 3600)).Date()
	start := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(1, 0, 0)
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO app.fee_authorizations(organization_id,provider,state,ceiling_kobo,starts_at,ends_at,identity_fingerprint,consent_version,created_by) VALUES($1::uuid,$2,'customer_pending',$3,$4,$5,$6,$7,$8::uuid) RETURNING id::text`, org, p.Name(), ceiling, start, end, s.Fingerprint(in.BVN), consent, actor).Scan(&id)
	if err != nil {
		return SavedAuthorization{}, errors.New("an existing fee setup must be completed or paused first")
	}
	if err = auditFeeSetup(ctx, tx, org, actor, id, "start"); err != nil {
		return SavedAuthorization{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return SavedAuthorization{}, err
	}
	customer, err := p.CreateFeeCustomer(ctx, in)
	if err != nil {
		return SavedAuthorization{}, errors.New("customer registration is unconfirmed; use admin recovery before retrying")
	}
	if customer == "" {
		return SavedAuthorization{}, errors.New("customer registration needs review")
	}
	return s.saveCustomer(ctx, org, actor, id, customer)
}
func (s *FeeService) saveCustomer(ctx context.Context, org, actor, id, customer string) (SavedAuthorization, error) {
	tx, err := s.store.begin(ctx, org, actor)
	if err != nil {
		return SavedAuthorization{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE app.fee_authorizations SET customer_reference=$3,state='customer_ready',updated_at=now() WHERE id=$1::uuid AND organization_id=$2::uuid AND state='customer_pending'`, id, org, customer)
	if err != nil {
		return SavedAuthorization{}, err
	}
	if tag.RowsAffected() != 1 {
		return SavedAuthorization{}, errors.New("refresh the saved fee setup")
	}
	a, err := scanFeeAuth(tx.QueryRow(ctx, feeAuthSelect+` AND id=$2::uuid`, org, id))
	if err != nil {
		return a, err
	}
	return a, tx.Commit(ctx)
}
func (s *FeeService) Authorize(ctx context.Context, org, actor, id string) (SavedAuthorization, error) {
	tx, err := s.store.begin(ctx, org, actor)
	if err != nil {
		return SavedAuthorization{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = lockFeeOwner(ctx, tx, org, actor); err != nil {
		return SavedAuthorization{}, err
	}
	a, err := scanFeeAuth(tx.QueryRow(ctx, feeAuthSelect+` AND id=$2::uuid FOR UPDATE`, org, id))
	if err != nil {
		return a, err
	}
	if a.State != "customer_ready" {
		return a, errors.New("this authorization is already started; use its saved link or admin recovery")
	}
	p := s.Providers[a.Provider]
	if p == nil || a.Provider != s.Active {
		return a, errors.New("the original account must be active to create the permission")
	}
	if _, err = tx.Exec(ctx, `UPDATE app.fee_authorizations SET state='mandate_pending',updated_at=now() WHERE id=$1::uuid`, id); err != nil {
		return a, err
	}
	if err = auditFeeSetup(ctx, tx, org, actor, id, "authorize"); err != nil {
		return a, err
	}
	if err = tx.Commit(ctx); err != nil {
		return a, err
	}
	v, err := p.CreateFeeAuthorization(ctx, FeeAuthorization{Customer: a.Customer, Reference: "fee-" + id, Ceiling: a.Ceiling, StartsAt: a.StartsAt, EndsAt: a.EndsAt})
	if err != nil {
		return a, errors.New("bank permission setup is unconfirmed; use admin recovery before retrying")
	}
	tx, err = s.store.begin(ctx, org, actor)
	if err != nil {
		return a, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE app.fee_authorizations SET mandate_reference=$2,authorization_url=$3,updated_at=now() WHERE id=$1::uuid AND state='mandate_pending' AND mandate_reference=''`, id, v.ID, v.URL)
	if err != nil {
		return a, err
	}
	if tag.RowsAffected() != 1 {
		return a, errors.New("this fee setup changed or was cancelled while the bank link was being created; do not open the link")
	}
	a.Mandate, a.URL, a.State = v.ID, v.URL, "mandate_pending"
	return a, tx.Commit(ctx)
}

// Providers return day boundaries in either UTC or Lagos time. Consent is to
// the displayed calendar dates; readiness still uses the exact provider clock.
func sameFeeDay(a, b time.Time) bool {
	loc := time.FixedZone("Africa/Lagos", 3600)
	return !a.IsZero() && !b.IsZero() && a.In(loc).Format("2006-01-02") == b.In(loc).Format("2006-01-02")
}
func sameFeeAuthorization(a SavedAuthorization, v FeeAuthorization) bool {
	return v.ID == a.Mandate && v.Customer == a.Customer && v.Reference == "fee-"+a.ID && v.Ceiling == a.Ceiling && sameFeeDay(v.StartsAt, a.StartsAt) && sameFeeDay(v.EndsAt, a.EndsAt)
}

// sameSavedAuthorization is the check made after asking the provider: the saved
// permission must still be the one the question was about.
func sameSavedAuthorization(a, b SavedAuthorization) bool {
	return a.ID == b.ID && a.Provider == b.Provider && a.State == b.State && a.Customer == b.Customer && a.Mandate == b.Mandate && a.Ceiling == b.Ceiling && a.StartsAt.Equal(b.StartsAt) && a.EndsAt.Equal(b.EndsAt) && a.Approved == b.Approved
}

var errFeeSetupChanged = errors.New("this fee setup changed while the provider was being checked; refresh and try again")

// readAuthorization is the first of three steps. The provider can take up to 25
// seconds to answer, so nothing stays locked, and no connection stays in use,
// while it is asked. The caller locks and compares the row again before writing.
func (s *FeeService) readAuthorization(ctx context.Context, org, actor, id string, authorize func(pgx.Tx) error) (SavedAuthorization, string, error) {
	tx, err := s.store.begin(ctx, org, actor)
	if err != nil {
		return SavedAuthorization{}, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = authorize(tx); err != nil {
		return SavedAuthorization{}, "", err
	}
	a, err := scanFeeAuth(tx.QueryRow(ctx, feeAuthSelect+` AND id=$2::uuid`, org, id))
	if err != nil {
		return a, "", err
	}
	var fingerprint string
	if err = tx.QueryRow(ctx, `SELECT identity_fingerprint FROM app.fee_authorizations WHERE id=$1::uuid AND organization_id=$2::uuid`, id, org).Scan(&fingerprint); err != nil {
		return a, "", err
	}
	return a, fingerprint, tx.Commit(ctx)
}

// lockAuthorization reopens the saved permission for writing and refuses if it
// is no longer the one the provider was asked about.
func (s *FeeService) lockAuthorization(ctx context.Context, tx pgx.Tx, org string, expected SavedAuthorization) error {
	current, err := scanFeeAuth(tx.QueryRow(ctx, feeAuthSelect+` AND id=$2::uuid FOR UPDATE`, org, expected.ID))
	if err != nil {
		return err
	}
	if !sameSavedAuthorization(current, expected) {
		return errFeeSetupChanged
	}
	return nil
}

// Review recovers a saved request or approves a provider-confirmed permission.
// Human evidence alone cannot mark a bank mandate active.
func (s *FeeService) Review(ctx context.Context, org, actor, id, action, reference, evidence string) (SavedAuthorization, error) {
	owner := func(tx pgx.Tx) error {
		return access.LockPlatformAuthority(ctx, tx, actor, access.PermissionPlatformOwner)
	}
	saved, fingerprint, err := s.readAuthorization(ctx, org, actor, id, owner)
	if err != nil {
		return saved, err
	}
	if len(strings.TrimSpace(evidence)) < 20 || len(evidence) > 2000 {
		return saved, errors.New("record the evidence you reviewed")
	}
	p := s.Providers[saved.Provider]
	if p == nil {
		return saved, errors.New("save the original provider account before recovery")
	}
	a := saved
	switch action {
	case "customer":
		if a.State != "customer_pending" {
			return a, errors.New("customer recovery is not pending")
		}
		identity, err := p.FeeCustomerIdentity(ctx, reference)
		if err != nil {
			return a, err
		}
		if s.Fingerprint == nil {
			return a, errors.New("identity fingerprint verifier is not configured")
		}
		if !hmac.Equal([]byte(s.Fingerprint(identity)), []byte(fingerprint)) {
			return a, errors.New("provider customer identity does not match the saved consent")
		}
	case "approve":
		if a.State != "mandate_pending" && a.State != "ready" {
			return a, errors.New("bank permission is not awaiting review")
		}
		if a.Mandate == "" {
			a.Mandate = reference
		}
		v, err := p.ReadFeeAuthorization(ctx, a.Mandate)
		if err != nil {
			return a, err
		}
		if !sameFeeAuthorization(a, v) || !v.Ready {
			return a, errors.New("the original fee mandate must match the customer, reference, ceiling, dates and bank readiness")
		}
	case "cancel":
		if a.State != "customer_pending" && a.State != "customer_ready" && a.State != "mandate_pending" {
			return a, errors.New("only an unfinished fee setup can be cancelled")
		}
		// The original mandate reference may never have been saved. The owner can
		// supply it so the provider can still be asked.
		mandate := a.Mandate
		if mandate == "" {
			mandate = strings.TrimSpace(reference)
		}
		if mandate != "" {
			v, err := p.ReadFeeAuthorization(ctx, mandate)
			if err != nil {
				return a, err
			}
			if v.Reference != "fee-"+a.ID {
				return a, errors.New("that bank permission belongs to another fee setup")
			}
			if v.Ready {
				return a, errors.New("the bank permission is active; approve it instead, or have the bank cancel it first")
			}
		}
	default:
		return a, errors.New("unsupported fee setup review")
	}

	tx, err := s.store.begin(ctx, org, actor)
	if err != nil {
		return a, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = owner(tx); err != nil {
		return a, err
	}
	if err = s.lockAuthorization(ctx, tx, org, saved); err != nil {
		return a, err
	}
	switch action {
	case "customer":
		if _, err = tx.Exec(ctx, `UPDATE app.fee_authorizations SET customer_reference=$2,state='customer_ready',updated_at=now() WHERE id=$1::uuid`, id, reference); err != nil {
			return a, err
		}
	case "approve":
		var billingRef, method string
		if err = tx.QueryRow(ctx, `SELECT billing_provider_reference,billing_method FROM app.supplier_onboarding_profiles WHERE organization_id=$1::uuid FOR UPDATE`, org).Scan(&billingRef, &method); err != nil {
			return a, err
		}
		if method != "authorized_debit" || billingRef != a.ID {
			return a, errors.New("the seller must select this fee permission in billing settings")
		}
		if _, err = tx.Exec(ctx, `UPDATE app.fee_authorizations SET mandate_reference=$2,state='ready',approved_by=$3::uuid,approved_at=now(),updated_at=now() WHERE id=$1::uuid`, id, a.Mandate, actor); err != nil {
			return a, err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.supplier_onboarding_profiles SET billing_state='configured',billing_changed_at=now(),version=version+1 WHERE organization_id=$1::uuid`, org); err != nil {
			return a, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.invoice_billing_approvals(organization_id,billing_reference,payment_instructions,approved_by) VALUES($1::uuid,$2,$3,$4::uuid) ON CONFLICT(organization_id) DO UPDATE SET billing_reference=EXCLUDED.billing_reference,payment_instructions=EXCLUDED.payment_instructions,approved_by=EXCLUDED.approved_by,approved_at=now()`, org, id, evidence, actor); err != nil {
			return a, err
		}
	case "cancel":
		if _, err = tx.Exec(ctx, `UPDATE app.fee_authorizations SET state='cancelled',updated_at=now() WHERE id=$1::uuid`, id); err != nil {
			return a, err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.supplier_onboarding_profiles SET billing_state='pending_verification',billing_changed_at=now(),version=version+1 WHERE organization_id=$1::uuid AND billing_provider_reference=$2`, org, id); err != nil {
			return a, err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app.audit_events(actor_user_id,organization_id,action,resource_type,resource_id,outcome,severity,metadata) VALUES($1::uuid,$2::uuid,'billing.authorization.reviewed','fee_authorization',$3,'success','high',jsonb_build_object('action',$4::text,'evidence',$5::text))`, actor, org, id, action, evidence); err != nil {
		return a, err
	}
	if err = notify(ctx, tx, org, id+":"+action, "FeeAuthorizationReviewed"); err != nil {
		return a, err
	}
	a, err = scanFeeAuth(tx.QueryRow(ctx, feeAuthSelect+` AND id=$2::uuid`, org, id))
	if err != nil {
		return a, err
	}
	return a, tx.Commit(ctx)
}
func (s *FeeService) Pause(ctx context.Context, org, actor, id string) error {
	tx, err := s.store.begin(ctx, org, actor)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = lockFeeOwner(ctx, tx, org, actor); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE app.fee_authorizations SET state='paused',updated_at=now() WHERE organization_id=$1::uuid AND id=$2::uuid AND state IN ('ready','customer_ready')`, org, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("complete or reconcile the pending setup before pausing")
	}
	if _, err = tx.Exec(ctx, `UPDATE app.supplier_onboarding_profiles SET billing_state='pending_verification',billing_changed_at=now(),version=version+1 WHERE organization_id=$1::uuid AND billing_provider_reference=$2`, org, id); err != nil {
		return err
	}
	if err = auditFeeSetup(ctx, tx, org, actor, id, "pause"); err != nil {
		return err
	}
	if err = notify(ctx, tx, org, id+":paused", "FeeAuthorizationPaused"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Run always reconciles old requests; only the currently selected account may
// submit new debits. A failed debit leaves the invoice payable by bank transfer.
func (s *FeeService) Run(ctx context.Context, org string) error {
	tx, err := s.store.begin(ctx, org, "")
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT d.id::text FROM app.fee_debits d WHERE organization_id=$1::uuid AND state='pending' ORDER BY created_at`, org)
	if err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	_ = tx.Rollback(ctx)
	if err != nil {
		return err
	}
	// One unanswered debit must not stop the others, the next bill, or a debit
	// for a different bill. Its error is still returned so the job is retried.
	var unresolved []error
	for _, id := range ids {
		if err = s.reconcile(ctx, org, "", id); err != nil {
			unresolved = append(unresolved, err)
		}
	}
	return errors.Join(append(unresolved, s.issueAndCollect(ctx, org))...)
}

func (s *FeeService) issueAndCollect(ctx context.Context, org string) error {
	if err := s.store.Issue(ctx, org, time.Now()); err != nil {
		return err
	}
	a, selected, err := s.selectedAuthorization(ctx, org)
	if err != nil || !selected {
		return err
	}
	p := s.Providers[a.Provider]
	if p == nil || a.Provider != s.Active {
		return nil
	}
	v, err := p.ReadFeeAuthorization(ctx, a.Mandate)
	if err != nil {
		return err
	}
	if !sameFeeAuthorization(a, v) || !v.Ready {
		return nil
	}
	tx, err := s.store.begin(ctx, org, "")
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = s.lockAuthorization(ctx, tx, org, a); err != nil {
		// Paused, replaced or changed while the bank was answering: collect
		// nothing now. The next run starts from the new permission.
		if errors.Is(err, errFeeSetupChanged) {
			return nil
		}
		return err
	}
	if selected, err = feeDebitSelected(ctx, tx, org, a.ID); err != nil || !selected {
		return err
	}
	var invoice string
	err = tx.QueryRow(ctx, `SELECT i.id::text FROM app.fee_invoices i WHERE i.organization_id=$1::uuid AND i.due_at<=now() AND NOT EXISTS(SELECT 1 FROM app.fee_debits d WHERE d.invoice_id=i.id) AND ((SELECT COALESCE(sum(CASE WHEN f.state IN ('waived','refunded') THEN 0 ELSE GREATEST(0,l.amount_kobo+l.collected_at_issue_kobo-GREATEST(0,f.waived_kobo-l.waived_at_issue_kobo)-LEAST(l.collected_at_issue_kobo,f.collected_kobo)) END),0) FROM app.fee_invoice_lines l JOIN app.fees f ON f.id=l.fee_id WHERE l.invoice_id=i.id)-(SELECT COALESCE(sum(CASE WHEN direction='received' THEN amount_kobo ELSE -amount_kobo END),0) FROM app.fee_invoice_receipts WHERE invoice_id=i.id)) BETWEEN 20000 AND 2500000000 ORDER BY i.due_at LIMIT 1`, org).Scan(&invoice)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "fee-invoice:"+invoice); err != nil {
		return err
	}
	var reserved bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.fee_debits WHERE invoice_id=$1::uuid)`, invoice).Scan(&reserved); err != nil || reserved {
		return err
	}
	lockedFees, e := tx.Query(ctx, `SELECT f.id FROM app.fees f JOIN app.fee_invoice_lines l ON l.fee_id=f.id WHERE l.invoice_id=$1::uuid ORDER BY f.id FOR SHARE OF f`, invoice)
	if e != nil {
		return e
	}
	for lockedFees.Next() {
	}
	e = lockedFees.Err()
	lockedFees.Close()
	if e != nil {
		return e
	}
	bill, err := read(ctx, tx, org, invoice)
	if err != nil {
		return err
	}
	if bill.Outstanding < 20000 || bill.Outstanding > 2500000000 {
		return nil
	}
	var used int64
	if err = tx.QueryRow(ctx, `SELECT COALESCE(sum(amount_kobo),0) FROM app.fee_debits WHERE authorization_id=$1::uuid AND state IN ('pending','succeeded','reversed')`, a.ID).Scan(&used); err != nil {
		return err
	}
	if bill.Outstanding > a.Ceiling-used {
		return nil
	}
	var id string
	if err = tx.QueryRow(ctx, `INSERT INTO app.fee_debits(organization_id,authorization_id,invoice_id,amount_kobo,state) VALUES($1::uuid,$2::uuid,$3::uuid,$4,'pending') RETURNING id::text`, org, a.ID, invoice, bill.Outstanding).Scan(&id); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	_, err = p.SubmitFeeDebit(ctx, FeeDebitRequest{a.Mandate, "fee-debit-" + id, bill.Outstanding})
	if err != nil {
		return errors.New("fee debit result is unconfirmed; the saved reference will be reconciled")
	}
	return s.reconcile(ctx, org, "", id)
}

// selectedAuthorization finds the permission the seller currently pays fees with.
func (s *FeeService) selectedAuthorization(ctx context.Context, org string) (SavedAuthorization, bool, error) {
	tx, err := s.store.begin(ctx, org, "")
	if err != nil {
		return SavedAuthorization{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, err := scanFeeAuth(tx.QueryRow(ctx, feeAuthSelect+` AND state='ready' AND approved_by IS NOT NULL`, org))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, false, nil
	}
	if err != nil {
		return a, false, err
	}
	selected, err := feeDebitSelected(ctx, tx, org, a.ID)
	return a, selected, err
}

func feeDebitSelected(ctx context.Context, tx pgx.Tx, org, authorization string) (selected bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.supplier_onboarding_profiles WHERE organization_id=$1::uuid AND billing_state='configured' AND billing_method='authorized_debit' AND billing_provider_reference=$2 AND NOT EXISTS(SELECT 1 FROM app.fee_debits d WHERE d.authorization_id=$2::uuid AND d.review_required))`, org, authorization).Scan(&selected)
	return selected, err
}

// ErrDebitNotFound is the provider's own statement that it has no such debit.
var ErrDebitNotFound = errors.New("the provider has no record of this fee debit")

// savedDebit is what the provider is asked about. A debit is overdue after 24
// hours, which leaves time for a slow provider to register it.
type savedDebit struct {
	Provider, Mandate, State, Invoice string
	Amount                            int64
	// Overdue is measured on the database clock that recorded the debit.
	Overdue bool
}

func (d savedDebit) same(o savedDebit) bool {
	return d.Provider == o.Provider && d.Mandate == o.Mandate && d.State == o.State && d.Amount == o.Amount
}

const savedDebitSelect = `SELECT a.provider,a.mandate_reference,d.state,d.invoice_id::text,d.amount_kobo,d.created_at<=now()-interval '24 hours' FROM app.fee_debits d JOIN app.fee_authorizations a ON a.id=d.authorization_id WHERE d.id=$1::uuid AND d.organization_id=$2::uuid`

func scanSavedDebit(row pgx.Row) (savedDebit, error) {
	var d savedDebit
	err := row.Scan(&d.Provider, &d.Mandate, &d.State, &d.Invoice, &d.Amount, &d.Overdue)
	return d, err
}

func (s *FeeService) readDebit(ctx context.Context, org, actor, id string, authorize func(pgx.Tx) error) (savedDebit, error) {
	tx, err := s.store.begin(ctx, org, actor)
	if err != nil {
		return savedDebit{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if authorize != nil {
		if err = authorize(tx); err != nil {
			return savedDebit{}, err
		}
	}
	d, err := scanSavedDebit(tx.QueryRow(ctx, savedDebitSelect, id, org))
	if err != nil {
		return d, err
	}
	return d, tx.Commit(ctx)
}

// reconcile asks the provider for a pending debit's result and records it. The
// actor is empty for background work and the owner for a manual check.
func (s *FeeService) reconcile(ctx context.Context, org, actor, id string) error {
	debit, err := s.readDebit(ctx, org, actor, id, nil)
	if err != nil || debit.State != "pending" {
		return err
	}
	p := s.Providers[debit.Provider]
	if p == nil {
		return errors.New("original fee account is unavailable")
	}
	result, err := p.ReadFeeDebit(ctx, FeeDebitRequest{debit.Mandate, "fee-debit-" + id, debit.Amount})
	if errors.Is(err, ErrDebitNotFound) && debit.Overdue {
		// The provider says, long after sending, that it never had this debit.
		// The bill stays payable by bank transfer.
		result, err = FeeDebitResult{State: "failed"}, nil
	}
	if err != nil {
		return err
	}
	if result.State != "succeeded" && result.State != "failed" {
		return nil
	}
	if result.State == "succeeded" && result.Amount != debit.Amount {
		return errors.New("fee debit amount requires reconciliation")
	}
	tx, err := s.store.begin(ctx, org, actor)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = lockInvoiceFees(ctx, tx, org, debit.Invoice); err != nil {
		return err
	}
	current, err := scanSavedDebit(tx.QueryRow(ctx, savedDebitSelect+` FOR UPDATE OF d`, id, org))
	if err != nil {
		return err
	}
	if current.State != "pending" {
		// Another check recorded the result first.
		return nil
	}
	if !current.same(debit) {
		return errFeeSetupChanged
	}
	if _, err = tx.Exec(ctx, `UPDATE app.fee_debits SET state=$2,checked_at=now() WHERE id=$1::uuid`, id, result.State); err != nil {
		return err
	}
	if result.State == "succeeded" {
		if _, err = ledger.NewPostgresStore(nil).PostFeeProviderDebitTx(ctx, tx, id, ledger.Money(debit.Amount), time.Now()); err != nil {
			return err
		}
		if err = settleFeeStates(ctx, tx, org, debit.Invoice, time.Now()); err != nil {
			return err
		}
	}
	if err = notify(ctx, tx, org, id, "FeeDebit"+result.State); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *FeeService) Resume(ctx context.Context, org, actor, id string) error {
	owner := func(tx pgx.Tx) error { return lockFeeOwner(ctx, tx, org, actor) }
	a, _, err := s.readAuthorization(ctx, org, actor, id, owner)
	if err != nil {
		return err
	}
	if a.State != "paused" || a.Mandate == "" || a.Provider != s.Active {
		return errors.New("choose a current, previously authorised fee permission")
	}
	p := s.Providers[a.Provider]
	if p == nil {
		return errors.New("original provider account is unavailable")
	}
	v, err := p.ReadFeeAuthorization(ctx, a.Mandate)
	if err != nil {
		return err
	}
	if !sameFeeAuthorization(a, v) || !v.Ready {
		return errors.New("the bank permission must still be current and ready")
	}
	tx, err := s.store.begin(ctx, org, actor)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = owner(tx); err != nil {
		return err
	}
	if err = s.lockAuthorization(ctx, tx, org, a); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE app.fee_authorizations SET state='mandate_pending',approved_by=NULL,approved_at=NULL,updated_at=now() WHERE id=$1::uuid`, id); err != nil {
		return err
	}
	if err = auditFeeSetup(ctx, tx, org, actor, id, "resume"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Notice is a signal to check the original account. A callback cannot approve
// the seller's fee arrangement or prove that funds reached Kredit's bank.
func (s *FeeService) Notice(ctx context.Context, provider, reference, mandate, event string, review bool) (bool, error) {
	var org, authorization string
	var debit *string
	err := s.store.pool.QueryRow(ctx, `SELECT organization_id::text,authorization_id::text,debit_id::text FROM app.fee_notice_scope($1,$2,$3)`, provider, reference, mandate).Scan(&org, &authorization, &debit)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A disputed debit is held for review, and its notice saved, before the
	// provider is asked anything. If that question then fails, the hold stays.
	if err = s.recordNotice(ctx, org, authorization, event, mandate, debit, review, true); err != nil {
		return true, err
	}
	if debit != nil {
		if err = s.reconcile(ctx, org, "", *debit); err != nil {
			return true, err
		}
	}
	if review {
		return true, nil
	}
	return true, s.recordNotice(ctx, org, authorization, event, mandate, debit, review, false)
}

// recordNotice runs once before the provider is asked, to check the notice and
// hold a disputed debit, and once after, to tell the seller about a change.
func (s *FeeService) recordNotice(ctx context.Context, org, authorization, event, mandate string, debit *string, review, before bool) error {
	tx, err := s.store.begin(ctx, org, "")
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if before {
		a, err := scanFeeAuth(tx.QueryRow(ctx, feeAuthSelect+` AND id=$2::uuid`, org, authorization))
		if err != nil {
			return err
		}
		if debit != nil && !review && a.Mandate != mandate {
			return errors.New("fee notice mandate does not match its saved request")
		}
		if !review {
			return nil
		}
		if debit != nil {
			tag, err := tx.Exec(ctx, `UPDATE app.fee_debits SET review_required=true WHERE id=$1::uuid AND organization_id=$2::uuid`, *debit, org)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errors.New("the disputed fee debit could not be held for review")
			}
		}
	}
	kind := "FeeBankPermissionChanged"
	if debit != nil {
		kind = "FeeDebitStatusChanged"
	}
	if review {
		kind = "FeeDebitNeedsReview"
	}
	if err = notify(ctx, tx, org, authorization+":"+event, kind); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func auditFeeSetup(ctx context.Context, tx pgx.Tx, org, actor, id, action string) error {
	_, err := tx.Exec(ctx, `INSERT INTO app.audit_events(actor_user_id,organization_id,action,resource_type,resource_id,outcome,severity,metadata) VALUES($1::uuid,$2::uuid,'billing.authorization.changed','fee_authorization',$3,'success','high',jsonb_build_object('action',$4::text))`, actor, org, id, action)
	return err
}
