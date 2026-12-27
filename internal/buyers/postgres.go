package buyers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"kredit/internal/db"
	"kredit/internal/identity"
	"kredit/internal/onboarding"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore is the durable buyer identity boundary. Invitation lookup is
// performed through a SECURITY DEFINER function because the public token does
// not reveal an organisation context; all subsequent writes use request-local
// user and organisation RLS settings.
type PostgresStore struct {
	pool          *pgxpool.Pool
	keys          buyerKeys
	keyErr        error
	identity      identity.IdentityProvider
	guardMu       sync.RWMutex
	inviteGuard   func(CreateInvitationInput) error
	acceptGuard   func(AcceptInput) error
	businessLimit int64
}

var _ Service = (*PostgresStore)(nil)

func NewPostgresStore(pool *pgxpool.Pool, tokenHashKey string, provider identity.IdentityProvider) *PostgresStore {
	keys, err := newBuyerKeys(tokenHashKey)
	return &PostgresStore{pool: pool, keys: keys, keyErr: err, identity: provider}
}

func (s *PostgresStore) SetInvitationGuard(guard func(CreateInvitationInput) error) {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	s.inviteGuard = guard
}

func (s *PostgresStore) SetAcceptanceGuard(guard func(AcceptInput) error) {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	s.acceptGuard = guard
}

func (s *PostgresStore) SetBusinessLimit(limit int64) {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	s.businessLimit = limit
}

func (s *PostgresStore) CountBusinesses() int {
	if s == nil || s.pool == nil {
		return 0
	}
	var count int
	if err := s.pool.QueryRow(context.Background(), `SELECT app.business_count()`).Scan(&count); err != nil {
		return 0
	}
	return count
}

func (s *PostgresStore) CreateInvitation(ctx context.Context, actorUserID, organizationID string, input CreateInvitationInput) (CreateInvitationResult, error) {
	if strings.TrimSpace(actorUserID) == "" || strings.TrimSpace(organizationID) == "" {
		return CreateInvitationResult{}, errors.New("actor and organization are required")
	}
	if err := validateInvitationInput(input); err != nil {
		return CreateInvitationResult{}, err
	}
	if s.keyErr != nil {
		return CreateInvitationResult{}, s.keyErr
	}
	s.guardMu.RLock()
	guard := s.inviteGuard
	s.guardMu.RUnlock()
	if guard != nil {
		if err := guard(input); err != nil {
			return CreateInvitationResult{}, err
		}
	}
	// Lock the sender's membership, account and business first, so a removal or
	// suspension that lands between the page check and this write still wins.
	tx, err := s.importTx(ctx, actorUserID, organizationID)
	if err != nil {
		return CreateInvitationResult{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	result, err := s.createInvitationTx(ctx, tx, actorUserID, organizationID, input, false)
	if err != nil {
		return CreateInvitationResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CreateInvitationResult{}, err
	}
	return result, nil
}

// The caller owns the transaction so an import row and its invitation commit together.
func (s *PostgresStore) createInvitationTx(ctx context.Context, tx pgx.Tx, actorUserID, organizationID string, input CreateInvitationInput, acceptedReplay bool) (CreateInvitationResult, error) {
	rawToken, err := randomToken()
	if err != nil {
		return CreateInvitationResult{}, err
	}
	now := time.Now().UTC()
	expires := now.Add(7 * 24 * time.Hour)
	id := newUUID()
	ciphertext, err := s.keys.encrypt(invitationPlace("target_ciphertext", organizationID, id), []byte(normalizeTarget(input.Target)))
	if err != nil {
		return CreateInvitationResult{}, err
	}
	if len(input.SourceReference) > 128 {
		return CreateInvitationResult{}, errors.New("import reference is too long")
	}
	if input.SourceReference != "" {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 616))`, organizationID+":"+input.SourceReference); err != nil {
			return CreateInvitationResult{}, err
		}
		if result, found, err := s.replayImport(ctx, tx, organizationID, input, acceptedReplay); err != nil || found {
			return result, err
		}
	}
	var invitation Invitation
	if err := tx.QueryRow(ctx, `
		INSERT INTO app.buyer_invitations
			(id, organization_id, target_type, target_hash, target_ciphertext,
			 proposed_legal_name, proposed_trading_name, proposed_business_type,
			 proposed_address, proposed_industry, status, created_by, created_at, expires_at, token_hash)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7,''), $8, $9, $10, 'pending', $11, $12, $13, $14)
		RETURNING id::text, organization_id::text, target_type,
			proposed_legal_name, COALESCE(proposed_trading_name,''),
			proposed_business_type, proposed_address, proposed_industry,
			status, expires_at, created_at`, id, organizationID, input.TargetType,
		s.keys.hashTarget(input.TargetType, input.Target), ciphertext,
		strings.TrimSpace(input.LegalName), strings.TrimSpace(input.TradingName),
		strings.TrimSpace(input.BusinessType), strings.TrimSpace(input.BusinessAddress),
		strings.TrimSpace(input.Industry), actorUserID, now, expires, s.keys.hashToken(rawToken)).Scan(
		&invitation.ID, &invitation.OrganizationID, &invitation.TargetType,
		&invitation.ProposedLegalName, &invitation.ProposedTradingName,
		&invitation.ProposedBusinessType, &invitation.ProposedAddress,
		&invitation.ProposedIndustry, &invitation.Status, &invitation.ExpiresAt,
		&invitation.CreatedAt); err != nil {
		return CreateInvitationResult{}, fmt.Errorf("create buyer invitation: %w", err)
	}
	if input.SourceReference != "" {
		encrypted, err := s.keys.encrypt(invitationPlace("token_ciphertext", organizationID, id), []byte(rawToken))
		if err != nil {
			return CreateInvitationResult{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE app.buyer_invitations SET source_reference=$2,source_fingerprint=$3,token_ciphertext=$4 WHERE id=$1::uuid`, id, input.SourceReference, invitationFingerprint(input), encrypted); err != nil {
			return CreateInvitationResult{}, err
		}
	}
	return CreateInvitationResult{Invitation: invitation, RawToken: rawToken}, nil
}

func (s *PostgresStore) Preview(rawToken string) (InvitationPreview, error) {
	row, err := s.lookup(rawToken)
	if err != nil {
		return InvitationPreview{}, err
	}
	if err := s.recordLookup(row.ID); err != nil {
		return InvitationPreview{}, err
	}
	return InvitationPreview{ID: row.ID, OrganizationID: row.OrganizationID, TargetType: row.TargetType, ProposedLegalName: row.LegalName, ProposedTradingName: row.TradingName, ProposedBusinessType: row.BusinessType, ProposedAddress: row.Address, ProposedIndustry: row.Industry, Status: row.Status, ExpiresAt: row.ExpiresAt}, nil
}

func (s *PostgresStore) InvitationTarget(rawToken string) (string, string, error) {
	row, err := s.lookup(rawToken)
	if err != nil {
		return "", "", err
	}
	if err := s.recordLookup(row.ID); err != nil {
		return "", "", err
	}
	if row.Status != "pending" {
		return "", "", errors.New("invitation is no longer available")
	}
	value, err := s.keys.decrypt(invitationPlace("target_ciphertext", row.OrganizationID, row.ID), row.TargetCiphertext)
	if err != nil {
		return "", "", errors.New("invitation target is unavailable")
	}
	return row.TargetType, string(value), nil
}

func (s *PostgresStore) Accept(ctx context.Context, rawToken, userID string, input AcceptInput) (Portal, error) {
	if !input.ConsentsAccepted || input.TermsVersion == "" || input.PrivacyVersion == "" || input.IdentityNoticeVersion != IdentityNoticeVersion {
		return Portal{}, errors.New("read and accept the current notices before continuing")
	}
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(input.FullName) == "" {
		return Portal{}, errors.New("authenticated user and full name are required")
	}
	if s.identity == nil {
		return Portal{}, errors.New("identity provider is not configured")
	}
	caps := s.identity.Capabilities()
	if !caps.PersonVerification || !caps.BusinessVerification || !caps.AuthorityVerification {
		return Portal{}, errors.New("identity verification is not configured")
	}
	s.guardMu.RLock()
	guard := s.acceptGuard
	limit := s.businessLimit
	s.guardMu.RUnlock()
	if guard != nil {
		if err := guard(input); err != nil {
			return Portal{}, err
		}
	}
	row, err := s.lookup(rawToken)
	if err != nil {
		return Portal{}, err
	}
	if row.Status == "accepted" && row.AcceptedByUserID != nil && *row.AcceptedByUserID == userID {
		tx, err := s.beginTxContext(ctx, userID, row.OrganizationID)
		if err != nil {
			return Portal{}, err
		}
		var acceptedBusiness string
		err = tx.QueryRow(ctx, `SELECT COALESCE(accepted_business_id::text,'') FROM app.buyer_invitations WHERE id=$1::uuid AND accepted_by_user_id=$2::uuid`, row.ID, userID).Scan(&acceptedBusiness)
		_ = tx.Rollback(ctx)
		if err != nil || acceptedBusiness == "" {
			return Portal{}, errors.New("the accepted business could not be confirmed")
		}
		return s.ReadBusinessPortal(ctx, userID, acceptedBusiness)
	}
	if row.Status != "pending" {
		return Portal{}, errors.New("invitation is no longer available")
	}
	legalName := defaultValue(input.LegalName, row.LegalName)
	tradingName := defaultValue(input.TradingName, row.TradingName)
	businessType := defaultValue(input.BusinessType, row.BusinessType)
	address := defaultValue(input.BusinessAddress, row.Address)
	industry := defaultValue(input.Industry, row.Industry)
	if legalName == "" || businessType == "" || address == "" || industry == "" {
		return Portal{}, errors.New("complete buyer business details are required")
	}
	tx, err := s.beginTxContext(ctx, userID, row.OrganizationID)
	if err != nil {
		return Portal{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if limit > 0 {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('buyer-business-limit',0))`); err != nil {
			return Portal{}, err
		}
	}
	// Serialize identity reuse for concurrent invitations for the same user.
	var lockedUser string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM app.users WHERE id=$1::uuid FOR UPDATE`, userID).Scan(&lockedUser); err != nil {
		return Portal{}, err
	}
	if input.WorkspaceID != "" {
		if _, err := uuid.Parse(input.WorkspaceID); err != nil {
			return Portal{}, errors.New("invalid business workspace")
		}
		if input.WorkspaceID == row.OrganizationID {
			return Portal{}, errors.New("a business cannot trade with itself")
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_organization_id',$1,true)`, input.WorkspaceID); err != nil {
			return Portal{}, err
		}
		err := tx.QueryRow(ctx, `SELECT o.legal_name,COALESCE(o.trading_name,''),o.business_type,o.business_address,o.industry FROM app.organizations o JOIN app.memberships m ON m.organization_id=o.id WHERE o.id=$1::uuid AND m.user_id=$2::uuid AND m.role='owner' AND m.status='active' AND o.status NOT IN ('suspended','closed') FOR UPDATE OF m`, input.WorkspaceID, userID).Scan(&legalName, &tradingName, &businessType, &address, &industry)
		if err != nil {
			return Portal{}, errors.New("current owner authority for this business is required")
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_organization_id',$1,true)`, row.OrganizationID); err != nil {
			return Portal{}, err
		}
	}
	personID, businessID, representativeID := newUUID(), newUUID(), newUUID()
	err = tx.QueryRow(ctx, `SELECT id::text FROM app.persons WHERE user_id=$1::uuid`, userID).Scan(&personID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Portal{}, err
	}
	// A selected workspace is an identity, not a name/address match. Its
	// purchasing profile must survive changes to the business's contact details.
	err = tx.QueryRow(ctx, `SELECT id::text FROM app.businesses WHERE owner_user_id=$1::uuid AND (($5<>'' AND organization_id=NULLIF($5,'')::uuid) OR ($5='' AND lower(legal_name)=lower($2) AND business_address=$3 AND business_type=$4)) ORDER BY created_at,id LIMIT 1`, userID, legalName, address, businessType, input.WorkspaceID).Scan(&businessID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Portal{}, err
	}

	if errors.Is(err, pgx.ErrNoRows) && input.WorkspaceID == "" {
		// Row security hides a suspended, closed or taken-over business from its
		// former owner, so "not found" alone must not create a fresh one.
		var blocked bool
		if err := tx.QueryRow(ctx, `SELECT app.unavailable_business_match($1)`, legalName).Scan(&blocked); err != nil {
			return Portal{}, err
		}
		if blocked {
			return Portal{}, ErrBusinessUnavailable
		}
	}
	if errors.Is(err, pgx.ErrNoRows) && limit > 0 {
		var count int64
		if err := tx.QueryRow(ctx, `SELECT app.business_count()`).Scan(&count); err != nil {
			return Portal{}, err
		}
		if count >= limit {
			return Portal{}, errors.New("buyer business limit reached")
		}
	}
	err = tx.QueryRow(ctx, `SELECT id::text FROM app.business_representatives WHERE business_id=$1::uuid AND person_id=$2::uuid AND authority_verification_status IN ('pending','verified')`, businessID, personID).Scan(&representativeID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Portal{}, err
	}

	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `INSERT INTO app.persons (id, user_id, full_name, status, created_at) VALUES ($1, $2, $3, 'pending_verification', $4) ON CONFLICT (user_id) DO NOTHING`, personID, userID, strings.TrimSpace(input.FullName), now); err != nil {
		return Portal{}, fmt.Errorf("create buyer person: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO app.businesses (id, owner_user_id, legal_name, trading_name, business_type, business_address, industry, status, created_at) VALUES ($1, $2, $3, NULLIF($4,''), $5, $6, $7, 'pending_verification', $8) ON CONFLICT (id) DO NOTHING`, businessID, userID, legalName, tradingName, businessType, address, industry, now); err != nil {
		return Portal{}, fmt.Errorf("create buyer business: %w", err)
	}
	if input.WorkspaceID != "" {
		if _, err := tx.Exec(ctx, `UPDATE app.businesses SET organization_id=$2::uuid,legal_name=$3,trading_name=NULLIF($4,''),business_type=$5,business_address=$6,industry=$7 WHERE id=$1::uuid AND (organization_id IS NULL OR organization_id=$2::uuid)`, businessID, input.WorkspaceID, legalName, tradingName, businessType, address, industry); err != nil {
			return Portal{}, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO app.business_representatives (id, business_id, person_id, role_title, authority_type, authority_verification_status, created_at) VALUES ($1, $2, $3, $4, $5, 'pending', $6) ON CONFLICT (id) DO NOTHING`, representativeID, businessID, personID, "authorised representative", "buyer_acceptance", now); err != nil {
		return Portal{}, fmt.Errorf("create buyer representative: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO app.trade_relationships (supplier_organization_id,buyer_business_id,status) VALUES ($1::uuid,$2::uuid,'active') ON CONFLICT (supplier_organization_id,buyer_business_id) DO UPDATE SET status='active',updated_at=now()`, row.OrganizationID, businessID); err != nil {
		return Portal{}, fmt.Errorf("create supplier buyer relationship: %w", err)
	}
	for kind, subject := range map[string]string{"person": personID, "business": businessID, "authority": representativeID} {
		if _, err := tx.Exec(ctx, `INSERT INTO app.buyer_verification_intents(user_id,subject_type,subject_id,provider) VALUES($1::uuid,$2,$3::uuid,$4) ON CONFLICT(subject_type,subject_id,provider) DO NOTHING`, userID, kind, subject, s.identity.Name()); err != nil {
			return Portal{}, err
		}
	}
	for consent, version := range map[string]string{"buyer_portal": input.TermsVersion, "identity_verification": input.IdentityNoticeVersion, "privacy_notice": input.PrivacyVersion} {
		if _, err := tx.Exec(ctx, `INSERT INTO app.identity_consents (id, user_id, consent_type, version, accepted_at) VALUES ($1, $2, $3, $4, $5)`, newUUID(), userID, consent, version, now); err != nil {
			return Portal{}, fmt.Errorf("record buyer consent: %w", err)
		}
	}
	result, err := tx.Exec(ctx, `UPDATE app.buyer_invitations SET status = 'accepted', accepted_at = $2, accepted_by_user_id = $3, accepted_business_id = $4::uuid WHERE id = $1 AND status = 'pending' AND expires_at > clock_timestamp()`, row.ID, now, userID, businessID)
	if err != nil || result.RowsAffected() != 1 {
		return Portal{}, errors.New("invitation was accepted by another session")
	}
	var workspaceID string
	if err := tx.QueryRow(ctx, `SELECT app.ensure_business_workspace($1::uuid)::text`, businessID).Scan(&workspaceID); err != nil {
		return Portal{}, fmt.Errorf("create business workspace: %w", err)
	}
	if workspaceID == row.OrganizationID {
		return Portal{}, errors.New("a business cannot trade with itself")
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_organization_id',$1,true)`, workspaceID); err != nil {
		return Portal{}, err
	}
	var emailVerified, phoneVerified bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(normalized_email,'')<>'',COALESCE(normalized_phone,'')<>'' FROM app.users WHERE id=$1::uuid`, userID).Scan(&emailVerified, &phoneVerified); err != nil {
		return Portal{}, err
	}
	if _, err := onboarding.EnsureProfileTx(ctx, tx, workspaceID, userID, emailVerified, phoneVerified, now); err != nil {
		return Portal{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Portal{}, fmt.Errorf("commit buyer acceptance: %w", err)
	}
	// Verification starts through the saved account's explicit refresh action.
	// Do not delay the sign-in response behind three remote provider requests.
	return s.ReadBusinessPortal(ctx, userID, businessID)
}

func (s *PostgresStore) ListCustomers(organizationID string) []Customer {
	if s == nil || s.pool == nil || strings.TrimSpace(organizationID) == "" {
		return []Customer{}
	}
	ctx := context.Background()
	tx, err := s.beginTx("", organizationID)
	if err != nil {
		return []Customer{}
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT buyer_user_id::text,buyer_business_id::text,legal_name,COALESCE(trading_name,''),industry,status FROM app.supplier_customers($1::uuid)`, organizationID)
	if err != nil {
		return []Customer{}
	}
	defer rows.Close()
	result := []Customer{}
	for rows.Next() {
		var customer Customer
		if err := rows.Scan(&customer.BuyerUserID, &customer.BuyerBusinessID, &customer.LegalName, &customer.TradingName, &customer.Industry, &customer.Status); err != nil {
			return []Customer{}
		}
		result = append(result, customer)
	}
	if rows.Err() != nil {
		return []Customer{}
	}
	return result
}

func (s *PostgresStore) Portal(userID string) (Portal, error) {
	return s.ReadPortal(context.Background(), userID)
}

func (s *PostgresStore) ReadPortal(ctx context.Context, userID string) (Portal, error) {
	return s.ReadBusinessPortal(ctx, userID, "")
}
func (s *PostgresStore) ReadBusinessPortal(ctx context.Context, userID, businessID string) (Portal, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := s.beginTxContext(ctx, userID, "")
	if err != nil {
		return Portal{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var person Person
	if err := tx.QueryRow(ctx, `SELECT id::text, user_id::text, full_name, status, created_at FROM app.persons WHERE user_id = $1`, userID).Scan(&person.ID, &person.UserID, &person.FullName, &person.Status, &person.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Portal{}, ErrPortalNotFound
		}
		return Portal{}, fmt.Errorf("load buyer profile: %w", err)
	}
	var business Business
	var representative Representative
	if err := tx.QueryRow(ctx, `SELECT b.id::text, b.owner_user_id::text, b.legal_name, COALESCE(b.trading_name,''), b.business_type, b.business_address, b.industry, b.status, b.created_at, COALESCE(b.organization_id::text,''), r.id::text, r.person_id::text, r.role_title, r.authority_type, r.authority_verification_status, r.created_at FROM app.businesses b JOIN app.business_representatives r ON r.business_id = b.id WHERE (b.owner_user_id = $1 OR app.can_purchase(b.id)) AND r.person_id = $2 AND ($3='' OR b.id=NULLIF($3,'')::uuid) ORDER BY b.created_at DESC, b.id DESC, r.created_at DESC, r.id DESC LIMIT 1`, userID, person.ID, businessID).Scan(&business.ID, &business.OwnerUserID, &business.LegalName, &business.TradingName, &business.BusinessType, &business.BusinessAddress, &business.Industry, &business.Status, &business.CreatedAt, &business.WorkspaceID, &representative.ID, &representative.PersonID, &representative.RoleTitle, &representative.AuthorityType, &representative.AuthorityStatus, &representative.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Portal{}, ErrPortalNotFound
		}
		return Portal{}, fmt.Errorf("load buyer profile: %w", err)
	}
	representative.BusinessID = business.ID
	verificationCases := make([]VerificationCase, 0)
	rows, err := tx.Query(ctx, `SELECT id::text, subject_type, subject_id::text, provider, provider_reference, verification_level, state, reasons, safe_result, started_at, completed_at, expires_at FROM app.verification_cases WHERE subject_id IN ($1::uuid, $2::uuid, $3::uuid) ORDER BY started_at`, person.ID, business.ID, representative.ID)
	if err != nil {
		return Portal{}, fmt.Errorf("load buyer verification: %w", err)
	}
	for rows.Next() {
		var item VerificationCase
		var reasons []string
		// Stored results are written as strings, but older rows (the demo seed
		// among them) hold JSON booleans. Read either rather than failing the
		// whole account page on one stored flag.
		var stored map[string]any
		var completed, expires *time.Time
		if err := rows.Scan(&item.ID, &item.SubjectType, &item.SubjectID, &item.Provider, &item.ProviderReference, &item.VerificationLevel, &item.State, &reasons, &stored, &item.StartedAt, &completed, &expires); err != nil {
			rows.Close()
			return Portal{}, err
		}
		item.Reasons, item.SafeResult = reasons, safeResultText(stored)
		if completed != nil {
			item.CompletedAt = *completed
		}
		if expires != nil {
			item.ExpiresAt = *expires
		}
		verificationCases = append(verificationCases, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Portal{}, err
	}
	consents := make([]Consent, 0)
	consentRows, err := tx.Query(ctx, `SELECT id::text, user_id::text, consent_type, version, accepted_at FROM app.identity_consents WHERE user_id = $1 ORDER BY accepted_at`, userID)
	if err != nil {
		return Portal{}, err
	}
	for consentRows.Next() {
		var item Consent
		if err := consentRows.Scan(&item.ID, &item.UserID, &item.ConsentType, &item.Version, &item.AcceptedAt); err != nil {
			consentRows.Close()
			return Portal{}, err
		}
		consents = append(consents, item)
	}
	consentRows.Close()
	if err := consentRows.Err(); err != nil {
		return Portal{}, err
	}
	accounts := make([]BankAccountReference, 0)
	accountRows, err := tx.Query(ctx, `SELECT id::text, owner_type, owner_id::text, provider, provider_reference, COALESCE(bank_code,''), COALESCE(masked_account,''), COALESCE(account_name_result,''), COALESCE(account_type,''), ownership_state, active, created_at FROM app.bank_account_references WHERE (owner_type = 'person' AND owner_id = $1) OR (owner_type = 'business' AND owner_id = $2) ORDER BY created_at`, person.ID, business.ID)
	if err != nil {
		return Portal{}, err
	}
	for accountRows.Next() {
		var item BankAccountReference
		if err := accountRows.Scan(&item.ID, &item.OwnerType, &item.OwnerID, &item.Provider, &item.ProviderReference, &item.BankCode, &item.MaskedAccount, &item.AccountNameResult, &item.AccountType, &item.OwnershipState, &item.Active, &item.CreatedAt); err != nil {
			accountRows.Close()
			return Portal{}, err
		}
		accounts = append(accounts, item)
	}
	accountRows.Close()
	if err := accountRows.Err(); err != nil {
		return Portal{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Portal{}, err
	}
	return Portal{Person: person, Business: business, Representative: representative, VerificationCases: verificationCases, Consents: consents, BankAccounts: accounts}, nil
}

func safeResultText(stored map[string]any) map[string]string {
	if stored == nil {
		return nil
	}
	result := make(map[string]string, len(stored))
	for key, value := range stored {
		if text, ok := value.(string); ok {
			result[key] = text
		} else {
			result[key] = fmt.Sprint(value)
		}
	}
	return result
}

func (s *PostgresStore) AddBankAccountReference(userID, ownerType, ownerID string, reference BankAccountReference) (BankAccountReference, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(ownerID) == "" || reference.Provider == "" || reference.ProviderReference == "" {
		return BankAccountReference{}, errors.New("bank account provider reference is required")
	}
	if ownerType != "person" && ownerType != "business" {
		return BankAccountReference{}, errors.New("invalid bank account owner type")
	}
	tx, err := s.beginTx(userID, "")
	if err != nil {
		return BankAccountReference{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	reference.ID, reference.OwnerType, reference.OwnerID = newUUID(), ownerType, ownerID
	reference.Active = true
	// Always start pending; ownership can only become verified through provider evidence.
	reference.OwnershipState = "pending"
	reference.AccountNameResult = ""
	reference.CreatedAt = time.Now().UTC()
	if err := tx.QueryRow(context.Background(), `INSERT INTO app.bank_account_references (id, owner_type, owner_id, provider, provider_reference, bank_code, masked_account, account_name_result, account_type, ownership_state, active, created_at) VALUES ($1, $2, $3, $4, $5, NULLIF($6,''), NULLIF($7,''), NULLIF($8,''), NULLIF($9,''), $10, true, $11) RETURNING id::text`, reference.ID, reference.OwnerType, reference.OwnerID, reference.Provider, reference.ProviderReference, reference.BankCode, reference.MaskedAccount, reference.AccountNameResult, reference.AccountType, reference.OwnershipState, reference.CreatedAt).Scan(&reference.ID); err != nil {
		return BankAccountReference{}, fmt.Errorf("save bank account reference: %w", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		return BankAccountReference{}, err
	}
	return reference, nil
}

type invitationRow struct {
	ID, OrganizationID, TargetType                                  string
	TargetHash, TargetCiphertext                                    []byte
	LegalName, TradingName, BusinessType, Address, Industry, Status string
	CreatedAt, ExpiresAt                                            time.Time
	AcceptedAt                                                      *time.Time
	AcceptedByUserID                                                *string
}

func (s *PostgresStore) lookup(rawToken string) (invitationRow, error) {
	if s == nil || s.pool == nil {
		return invitationRow{}, errors.New("buyer database is not configured")
	}
	if s.keyErr != nil {
		return invitationRow{}, s.keyErr
	}
	if strings.TrimSpace(rawToken) == "" {
		return invitationRow{}, errors.New("invitation token is required")
	}
	row, err := s.lookupHash(s.keys.hashToken(rawToken))
	if errors.Is(err, pgx.ErrNoRows) {
		row, err = s.lookupHash(s.keys.legacyTokenHash(rawToken))
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return invitationRow{}, errors.New("invitation is invalid or expired")
	}
	if err != nil {
		return invitationRow{}, fmt.Errorf("lookup buyer invitation: %w", err)
	}
	return row, nil
}

func (s *PostgresStore) lookupHash(hash []byte) (invitationRow, error) {
	var row invitationRow
	err := s.pool.QueryRow(context.Background(), `SELECT id::text, organization_id::text, target_type, target_hash, target_ciphertext, proposed_legal_name, COALESCE(proposed_trading_name,''), proposed_business_type, proposed_address, proposed_industry, status, created_at, expires_at, accepted_at, accepted_by_user_id::text FROM app.buyer_invitation_by_token_hash($1)`, hash).Scan(&row.ID, &row.OrganizationID, &row.TargetType, &row.TargetHash, &row.TargetCiphertext, &row.LegalName, &row.TradingName, &row.BusinessType, &row.Address, &row.Industry, &row.Status, &row.CreatedAt, &row.ExpiresAt, &row.AcceptedAt, &row.AcceptedByUserID)
	return row, err
}

func invitationPlace(column, organizationID, id string) sealedPlace {
	return sealedPlace{table: "buyer_invitations", column: column, organizationID: organizationID, rowID: id}
}

// recordLookup counts one public use of an invitation link and refuses it once
// the link has been opened too often in the current window. Acceptance itself
// does not count: it already spends a one-time code.
func (s *PostgresStore) recordLookup(id string) error {
	var allowed bool
	if err := s.pool.QueryRow(context.Background(), `SELECT app.record_invitation_lookup($1::uuid,$2,$3)`, id, invitationLookupLimit, int(invitationLookupWindow/time.Second)).Scan(&allowed); err != nil {
		return fmt.Errorf("record invitation lookup: %w", err)
	}
	if !allowed {
		return ErrLookupLimit
	}
	return nil
}

func (s *PostgresStore) beginTx(userID, organizationID string) (pgx.Tx, error) {
	return s.beginTxContext(context.Background(), userID, organizationID)
}

func (s *PostgresStore) beginTxContext(ctx context.Context, userID, organizationID string) (pgx.Tx, error) {
	if userID == "" {
		identity, _ := db.TenantFromContext(ctx)
		userID = identity.UserID
	}
	if s == nil || s.pool == nil {
		return nil, errors.New("buyer database is not configured")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true), set_config('app.current_organization_id', $2, true)`, userID, organizationID); err != nil {
		_ = tx.Rollback(context.Background())
		return nil, err
	}
	return tx, nil
}

func insertVerification(ctx context.Context, tx pgx.Tx, subjectID, subjectType string, session identity.VerificationSession, now time.Time) error {
	var expires any
	if !session.ExpiresAt.IsZero() {
		expires = session.ExpiresAt
	}
	reasons, _ := json.Marshal([]string{})
	safe, err := json.Marshal(identity.SafeVerificationResult(session.SafeResult))
	if err != nil {
		return err
	}
	result, err := tx.Exec(ctx, `INSERT INTO app.verification_cases (id, subject_type, subject_id, provider, provider_reference, verification_level, state, reasons, safe_result, started_at, completed_at, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10::timestamptz, CASE WHEN $7 IN ('verified','failed','expired') THEN $10::timestamptz END, $11::timestamptz) ON CONFLICT(provider,provider_reference) DO UPDATE SET state=EXCLUDED.state,reasons=EXCLUDED.reasons,safe_result=EXCLUDED.safe_result,verification_level=EXCLUDED.verification_level,completed_at=EXCLUDED.completed_at,expires_at=EXCLUDED.expires_at WHERE app.verification_cases.subject_id=EXCLUDED.subject_id AND app.verification_cases.subject_type=EXCLUDED.subject_type`, newUUID(), subjectType, subjectID, session.Provider, session.ProviderID, session.VerificationLevel, session.State, reasons, safe, now, expires)
	if err != nil {
		return fmt.Errorf("save verification case: %w", err)
	}
	if result.RowsAffected() != 1 {
		return errors.New("verification provider reference belongs to another identity")
	}
	return nil
}

func newUUID() string {
	if value, err := uuid.NewV7(); err == nil {
		return value.String()
	}
	return uuid.New().String()
}

func (s *PostgresStore) ReadCustomers(organizationID string) ([]Customer, error) {
	if s == nil || s.pool == nil || strings.TrimSpace(organizationID) == "" {
		return nil, errors.New("customer database or organization is unavailable")
	}
	ctx := context.Background()
	tx, err := s.beginTx("", organizationID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT buyer_user_id::text,buyer_business_id::text,legal_name,COALESCE(trading_name,''),industry,status FROM app.supplier_customers($1::uuid)`, organizationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Customer{}
	for rows.Next() {
		var customer Customer
		if err := rows.Scan(&customer.BuyerUserID, &customer.BuyerBusinessID, &customer.LegalName, &customer.TradingName, &customer.Industry, &customer.Status); err != nil {
			return nil, err
		}
		result = append(result, customer)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
