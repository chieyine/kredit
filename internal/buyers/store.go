package buyers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"kredit/internal/identity"
)

var ErrPortalNotFound = errors.New("buyer portal profile not found")

type Invitation struct {
	ID                   string    `json:"id"`
	OrganizationID       string    `json:"organization_id"`
	TargetType           string    `json:"target_type"`
	ProposedLegalName    string    `json:"proposed_legal_name"`
	ProposedTradingName  string    `json:"proposed_trading_name,omitempty"`
	ProposedBusinessType string    `json:"proposed_business_type"`
	ProposedAddress      string    `json:"proposed_address"`
	ProposedIndustry     string    `json:"proposed_industry"`
	Status               string    `json:"status"`
	ExpiresAt            time.Time `json:"expires_at"`
	CreatedAt            time.Time `json:"created_at"`
	AcceptedAt           time.Time `json:"accepted_at,omitzero"`
	AcceptedByUserID     string    `json:"accepted_by_user_id,omitempty"`
}

type InvitationPreview struct {
	ID                   string    `json:"id"`
	OrganizationID       string    `json:"organization_id"`
	TargetType           string    `json:"target_type"`
	ProposedLegalName    string    `json:"proposed_legal_name"`
	ProposedTradingName  string    `json:"proposed_trading_name,omitempty"`
	ProposedBusinessType string    `json:"proposed_business_type"`
	ProposedAddress      string    `json:"proposed_address"`
	ProposedIndustry     string    `json:"proposed_industry"`
	Status               string    `json:"status"`
	ExpiresAt            time.Time `json:"expires_at"`
}

type CreateInvitationInput struct {
	SourceReference string `json:"source_reference,omitempty"`
	Target          string
	TargetType      string
	LegalName       string
	TradingName     string
	BusinessType    string
	BusinessAddress string
	Industry        string
}

const IdentityNoticeVersion = "buyer-identity-v1-2026-09-12"
const IdentityNotice = "I authorise Kredit and its verification provider to check my identity, business details and authority to act for this business. These checks help prevent fraud and confirm who can accept a sale. Read the privacy notice for how this information is used and kept."

type AcceptInput struct {
	WorkspaceID           string
	ConsentsAccepted      bool
	TermsVersion          string
	PrivacyVersion        string
	IdentityNoticeVersion string
	FullName              string
	LegalName             string
	TradingName           string
	BusinessType          string
	BusinessAddress       string
	Industry              string
}

type Person struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	FullName  string    `json:"full_name"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

type Business struct {
	WorkspaceID     string    `json:"workspace_id,omitempty"`
	ID              string    `json:"id"`
	OwnerUserID     string    `json:"owner_user_id"`
	LegalName       string    `json:"legal_name"`
	TradingName     string    `json:"trading_name,omitempty"`
	BusinessType    string    `json:"business_type"`
	BusinessAddress string    `json:"business_address"`
	Industry        string    `json:"industry"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
}

type Representative struct {
	ID              string    `json:"id"`
	BusinessID      string    `json:"business_id"`
	PersonID        string    `json:"person_id"`
	RoleTitle       string    `json:"role_title"`
	AuthorityType   string    `json:"authority_type"`
	AuthorityStatus string    `json:"authority_status"`
	CreatedAt       time.Time `json:"created_at"`
}

type VerificationCase struct {
	ID                string            `json:"id"`
	SubjectType       string            `json:"subject_type"`
	SubjectID         string            `json:"subject_id"`
	Provider          string            `json:"provider"`
	ProviderReference string            `json:"provider_reference"`
	VerificationLevel int               `json:"verification_level"`
	State             string            `json:"state"`
	Reasons           []string          `json:"reasons,omitempty"`
	SafeResult        map[string]string `json:"safe_result,omitempty"`
	StartedAt         time.Time         `json:"started_at"`
	CompletedAt       time.Time         `json:"completed_at,omitzero"`
	ExpiresAt         time.Time         `json:"expires_at,omitzero"`
}

type Consent struct {
	ID          string    `json:"id"`
	UserID      string    `json:"user_id"`
	ConsentType string    `json:"consent_type"`
	Version     string    `json:"version"`
	AcceptedAt  time.Time `json:"accepted_at"`
}

type BankAccountReference struct {
	ID                string    `json:"id"`
	OwnerType         string    `json:"owner_type"`
	OwnerID           string    `json:"owner_id"`
	Provider          string    `json:"provider"`
	ProviderReference string    `json:"provider_reference"`
	BankCode          string    `json:"bank_code,omitempty"`
	MaskedAccount     string    `json:"masked_account,omitempty"`
	AccountNameResult string    `json:"account_name_result,omitempty"`
	AccountType       string    `json:"account_type,omitempty"`
	OwnershipState    string    `json:"ownership_state"`
	Active            bool      `json:"active"`
	CreatedAt         time.Time `json:"created_at"`
}

type Portal struct {
	Person            Person                 `json:"person"`
	Business          Business               `json:"business"`
	Representative    Representative         `json:"representative"`
	VerificationCases []VerificationCase     `json:"verification_cases"`
	Consents          []Consent              `json:"consents"`
	BankAccounts      []BankAccountReference `json:"bank_accounts"`
}

type CreateInvitationResult struct {
	Replayed   bool
	Invitation Invitation
	RawToken   string
}

type Customer struct {
	BuyerUserID     string `json:"buyer_user_id"`
	BuyerBusinessID string `json:"buyer_business_id"`
	LegalName       string `json:"legal_name"`
	TradingName     string `json:"trading_name,omitempty"`
	Industry        string `json:"industry"`
	Status          string `json:"status"`
}

type memoryImport struct {
	input  CreateInvitationInput
	result CreateInvitationResult
}

type invitationRecord struct {
	Invitation     Invitation
	targetValue    string
	tokenHash      string
	lookupAttempts int
	lookupWindow   time.Time
	// Kept so the invitation list matches the database store.
	sourceReference, acceptedBusinessID string
}

type Store struct {
	imports             map[string]memoryImport
	acceptMu            sync.Mutex
	mu                  sync.RWMutex
	keys                buyerKeys
	keyErr              error
	identity            identity.IdentityProvider
	invitations         map[string]*invitationRecord
	persons             map[string]*Person
	personsByUser       map[string]string
	businesses          map[string]*Business
	representatives     map[string]*Representative
	verifications       map[string]*VerificationCase
	verificationIntents map[string]string
	consents            map[string][]*Consent
	bankAccounts        map[string][]*BankAccountReference
	now                 func() time.Time
	newID               func() string
	invitationGuard     func(CreateInvitationInput) error
	acceptanceGuard     func(AcceptInput) error
}

// Service is the buyer identity and invitation boundary consumed by HTTP
// handlers. The development store and PostgreSQL implementation intentionally
// share this contract so the runtime cannot accidentally mix persistence
// semantics between environments.
type Service interface {
	InvitationPipeline(context.Context, string, string) ([]InvitationProgress, error)
	ListBusinessProfiles(context.Context, string) ([]Business, error)
	RefreshVerification(context.Context, string) (Portal, error)
	RefreshBusinessVerification(context.Context, string, string) (Portal, error)
	ReadBusinessPortal(context.Context, string, string) (Portal, error)
	SetInvitationGuard(func(CreateInvitationInput) error)
	SetAcceptanceGuard(func(AcceptInput) error)
	CountBusinesses() int
	CreateInvitation(context.Context, string, string, CreateInvitationInput) (CreateInvitationResult, error)
	Preview(string) (InvitationPreview, error)
	InvitationTarget(string) (string, string, error)
	Accept(context.Context, string, string, AcceptInput) (Portal, error)
	Portal(string) (Portal, error)
	ReadPortal(context.Context, string) (Portal, error)
	ReadCustomers(ctx context.Context, actorUserID, organizationID string) ([]Customer, error)
	AddBankAccountReference(string, string, string, BankAccountReference) (BankAccountReference, error)
}

func (s *Store) ReadCustomers(ctx context.Context, _, organizationID string) ([]Customer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := []Customer{}
	seen := map[string]bool{}
	for _, record := range s.invitations {
		invitation := record.Invitation
		if invitation.OrganizationID != organizationID || invitation.Status != "accepted" || seen[invitation.AcceptedByUserID] {
			continue
		}
		for _, business := range s.businesses {
			if business.OwnerUserID == invitation.AcceptedByUserID {
				result = append(result, Customer{BuyerUserID: business.OwnerUserID, BuyerBusinessID: business.ID, LegalName: business.LegalName, TradingName: business.TradingName, Industry: business.Industry, Status: business.Status})
				seen[invitation.AcceptedByUserID] = true
				break
			}
		}
	}
	return result, nil
}

var _ Service = (*Store)(nil)

func (s *Store) SetInvitationGuard(guard func(CreateInvitationInput) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invitationGuard = guard
}

func (s *Store) SetAcceptanceGuard(guard func(AcceptInput) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acceptanceGuard = guard
}

func (s *Store) CountBusinesses() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.businesses)
}

func NewStore(tokenHashKey string, provider identity.IdentityProvider) *Store {
	keys, err := newBuyerKeys(tokenHashKey)
	return &Store{
		keys:                keys,
		keyErr:              err,
		imports:             make(map[string]memoryImport),
		identity:            provider,
		invitations:         make(map[string]*invitationRecord),
		persons:             make(map[string]*Person),
		personsByUser:       make(map[string]string),
		businesses:          make(map[string]*Business),
		representatives:     make(map[string]*Representative),
		verifications:       make(map[string]*VerificationCase),
		verificationIntents: make(map[string]string),
		consents:            make(map[string][]*Consent),
		bankAccounts:        make(map[string][]*BankAccountReference),
		now:                 func() time.Time { return time.Now().UTC() },
		newID:               randomID,
	}
}

func (s *Store) CreateInvitation(ctx context.Context, actorUserID, organizationID string, input CreateInvitationInput) (CreateInvitationResult, error) {
	if actorUserID == "" || organizationID == "" {
		return CreateInvitationResult{}, errors.New("actor and organization are required")
	}
	if err := validateInvitationInput(input); err != nil {
		return CreateInvitationResult{}, err
	}
	if s.keyErr != nil {
		return CreateInvitationResult{}, s.keyErr
	}
	if err := ctx.Err(); err != nil {
		return CreateInvitationResult{}, err
	}
	s.mu.RLock()
	guard := s.invitationGuard
	s.mu.RUnlock()
	if guard != nil {
		if err := guard(input); err != nil {
			return CreateInvitationResult{}, err
		}
	}
	rawToken, err := randomToken()
	if err != nil {
		return CreateInvitationResult{}, err
	}
	now := s.now()
	invitation := Invitation{ID: s.newID(), OrganizationID: organizationID, TargetType: input.TargetType, ProposedLegalName: strings.TrimSpace(input.LegalName), ProposedTradingName: strings.TrimSpace(input.TradingName), ProposedBusinessType: strings.TrimSpace(input.BusinessType), ProposedAddress: strings.TrimSpace(input.BusinessAddress), ProposedIndustry: strings.TrimSpace(input.Industry), Status: "pending", ExpiresAt: now.Add(7 * 24 * time.Hour), CreatedAt: now}
	record := &invitationRecord{sourceReference: input.SourceReference, Invitation: invitation, targetValue: normalizeTarget(input.Target), tokenHash: s.hashToken(rawToken)}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := organizationID + ":" + input.SourceReference
	if input.SourceReference != "" {
		if len(input.SourceReference) > 128 {
			return CreateInvitationResult{}, errors.New("import reference is too long")
		}
		if prior, ok := s.imports[key]; ok {
			if prior.input != input {
				return CreateInvitationResult{}, errors.New("this import reference already belongs to different customer details")
			}
			current := s.invitations[s.hashToken(prior.result.RawToken)]
			if current == nil || current.Invitation.Status != "pending" || !current.Invitation.ExpiresAt.After(now) {
				return CreateInvitationResult{}, errors.New("the imported invitation is no longer pending")
			}
			result := prior.result
			result.Replayed = true
			return result, nil
		}
	}
	s.invitations[record.tokenHash] = record
	result := CreateInvitationResult{Invitation: invitation, RawToken: rawToken}
	if input.SourceReference != "" {
		s.imports[key] = memoryImport{input: input, result: result}
	}
	return result, nil
}

func (s *Store) Preview(rawToken string) (InvitationPreview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, err := s.lookupLocked(rawToken)
	if err != nil {
		return InvitationPreview{}, err
	}
	if err := s.recordLookupLocked(record); err != nil {
		return InvitationPreview{}, err
	}
	invitation := record.Invitation
	return InvitationPreview{ID: invitation.ID, OrganizationID: invitation.OrganizationID, TargetType: invitation.TargetType, ProposedLegalName: invitation.ProposedLegalName, ProposedTradingName: invitation.ProposedTradingName, ProposedBusinessType: invitation.ProposedBusinessType, ProposedAddress: invitation.ProposedAddress, ProposedIndustry: invitation.ProposedIndustry, Status: invitation.Status, ExpiresAt: invitation.ExpiresAt}, nil
}

// An invitation link may be opened this many times in one window. A window,
// not a lifetime total, because reloading the page or asking for another code
// is normal and must not lock a customer out for the week the link lasts.
const (
	invitationLookupLimit  = 20
	invitationLookupWindow = 15 * time.Minute
)

var (
	ErrLookupLimit         = errors.New("this invitation has been opened too many times; wait a few minutes and try again")
	ErrBusinessUnavailable = errors.New("this business is suspended, closed or no longer managed by you; contact support before continuing")
)

func (s *Store) recordLookupLocked(record *invitationRecord) error {
	if now := s.now(); now.Sub(record.lookupWindow) > invitationLookupWindow {
		record.lookupWindow, record.lookupAttempts = now, 0
	}
	if record.lookupAttempts >= invitationLookupLimit {
		return ErrLookupLimit
	}
	record.lookupAttempts++
	return nil
}

func (s *Store) InvitationTarget(rawToken string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, err := s.lookupLocked(rawToken)
	if err != nil {
		return "", "", err
	}
	if err := s.recordLookupLocked(record); err != nil {
		return "", "", err
	}
	if record.Invitation.Status != "pending" {
		return "", "", errors.New("invitation is no longer available")
	}
	return record.Invitation.TargetType, record.targetValue, nil
}

func (s *Store) Accept(ctx context.Context, rawToken, userID string, input AcceptInput) (Portal, error) {
	if input.WorkspaceID != "" {
		return Portal{}, errors.New("joining an existing business requires the persistent business database")
	}
	if err := ctx.Err(); err != nil {
		return Portal{}, err
	}
	s.acceptMu.Lock()
	defer s.acceptMu.Unlock()
	if !input.ConsentsAccepted || input.TermsVersion == "" || input.PrivacyVersion == "" || input.IdentityNoticeVersion != IdentityNoticeVersion {
		return Portal{}, errors.New("read and accept the current notices before continuing")
	}
	if userID == "" || strings.TrimSpace(input.FullName) == "" {
		return Portal{}, errors.New("authenticated user and full name are required")
	}
	if s.identity == nil {
		return Portal{}, errors.New("identity provider is not configured")
	}
	caps := s.identity.Capabilities()
	if !caps.PersonVerification || !caps.BusinessVerification || !caps.AuthorityVerification {
		return Portal{}, errors.New("identity verification is not configured")
	}
	s.mu.RLock()
	guard := s.acceptanceGuard
	s.mu.RUnlock()
	if guard != nil {
		if err := guard(input); err != nil {
			return Portal{}, err
		}
	}
	s.mu.Lock()
	record, err := s.lookupLocked(rawToken)
	if err != nil {
		s.mu.Unlock()
		return Portal{}, err
	}
	if record.Invitation.Status != "pending" {
		s.mu.Unlock()
		return Portal{}, errors.New("invitation is no longer available")
	}
	invitation := record.Invitation
	legalName := defaultValue(input.LegalName, invitation.ProposedLegalName)
	tradingName := defaultValue(input.TradingName, invitation.ProposedTradingName)
	businessType := defaultValue(input.BusinessType, invitation.ProposedBusinessType)
	address := defaultValue(input.BusinessAddress, invitation.ProposedAddress)
	industry := defaultValue(input.Industry, invitation.ProposedIndustry)
	if legalName == "" || businessType == "" || address == "" || industry == "" {
		s.mu.Unlock()
		return Portal{}, errors.New("complete buyer business details are required")
	}
	now := s.now()
	personID := s.newID()
	businessID := s.newID()
	representativeID := s.newID()
	person := &Person{ID: personID, UserID: userID, FullName: strings.TrimSpace(input.FullName), Status: "invited", CreatedAt: now}
	business := &Business{ID: businessID, OwnerUserID: userID, LegalName: legalName, TradingName: tradingName, BusinessType: businessType, BusinessAddress: address, Industry: industry, Status: "pending_verification", CreatedAt: now}
	if old := s.persons[s.personsByUser[userID]]; old != nil {
		person = old
	}
	for _, old := range s.businesses {
		if old.OwnerUserID == userID && strings.EqualFold(old.LegalName, legalName) && old.BusinessAddress == address && old.BusinessType == businessType {
			business = old
			break
		}
	}
	representative := &Representative{ID: representativeID, BusinessID: business.ID, PersonID: person.ID, RoleTitle: "authorised representative", AuthorityType: "buyer_acceptance", AuthorityStatus: "pending", CreatedAt: now}
	for _, old := range s.representatives {
		if old.BusinessID == business.ID && old.PersonID == person.ID {
			representative = old
			break
		}
	}

	s.persons[person.ID] = person
	s.personsByUser[userID] = person.ID
	s.businesses[business.ID] = business
	s.representatives[representative.ID] = representative
	for _, subject := range []string{person.ID, business.ID, representative.ID} {
		if _, exists := s.verificationIntents[subject]; !exists {
			s.verificationIntents[subject] = "NEW"
		}
	}
	record.Invitation.Status = "accepted"
	record.Invitation.AcceptedAt = s.now()
	record.Invitation.AcceptedByUserID = userID
	record.acceptedBusinessID = business.ID
	s.addConsentLocked(userID, "buyer_portal", input.TermsVersion)
	s.addConsentLocked(userID, "identity_verification", input.IdentityNoticeVersion)
	s.addConsentLocked(userID, "privacy_notice", input.PrivacyVersion)
	portal, _ := s.portalForBusinessLocked(userID, business.ID)
	s.mu.Unlock()
	return portal, nil
}

func verificationComplete(session identity.VerificationSession) bool {
	return strings.EqualFold(session.State, "verified") && session.VerificationLevel >= 2
}

func (s *Store) Portal(userID string) (Portal, error) {
	return s.ReadPortal(context.Background(), userID)
}

func (s *Store) ReadPortal(ctx context.Context, userID string) (Portal, error) {
	return s.ReadBusinessPortal(ctx, userID, "")
}
func (s *Store) ReadBusinessPortal(ctx context.Context, userID, businessID string) (Portal, error) {
	if err := ctx.Err(); err != nil {
		return Portal{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	portal, ok := s.portalForBusinessLocked(userID, businessID)
	if !ok {
		return Portal{}, ErrPortalNotFound
	}
	return portal, nil
}

func (s *Store) AddBankAccountReference(userID, ownerType, ownerID string, reference BankAccountReference) (BankAccountReference, error) {
	if userID == "" || ownerID == "" || reference.Provider == "" || reference.ProviderReference == "" {
		return BankAccountReference{}, errors.New("bank account provider reference is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	owned := false
	switch ownerType {
	case "person":
		person := s.persons[ownerID]
		owned = person != nil && person.UserID == userID
	case "business":
		business := s.businesses[ownerID]
		owned = business != nil && business.OwnerUserID == userID
	}
	if !owned {
		return BankAccountReference{}, errors.New("bank account owner is not accessible")
	}
	reference.ID = s.newID()
	reference.OwnerType = ownerType
	reference.OwnerID = ownerID
	reference.Active = true
	reference.OwnershipState = defaultValue(reference.OwnershipState, "pending")
	reference.CreatedAt = s.now()
	s.bankAccounts[userID] = append(s.bankAccounts[userID], &reference)
	return reference, nil
}

func (s *Store) lookupLocked(rawToken string) (*invitationRecord, error) {
	if strings.TrimSpace(rawToken) == "" {
		return nil, errors.New("invitation token is required")
	}
	record, ok := s.invitations[s.hashToken(rawToken)]
	if !ok || !s.now().Before(record.Invitation.ExpiresAt) {
		return nil, errors.New("invitation is invalid or expired")
	}
	return record, nil
}

func (s *Store) addVerificationLocked(subjectID, subjectType string, session identity.VerificationSession) {
	var verification *VerificationCase
	for _, old := range s.verifications {
		if old.SubjectID == subjectID && old.Provider == session.Provider && old.ProviderReference == session.ProviderID {
			verification = old
			break
		}
	}
	if verification == nil {
		verification = &VerificationCase{ID: s.newID(), SubjectType: subjectType, SubjectID: subjectID, Provider: session.Provider, ProviderReference: session.ProviderID, StartedAt: s.now()}
	}
	verification.State = strings.ToLower(session.State)
	verification.VerificationLevel = session.VerificationLevel
	verification.SafeResult = identity.SafeVerificationResult(session.SafeResult)
	verification.ExpiresAt = session.ExpiresAt
	if verification.State == "verified" || verification.State == "failed" || verification.State == "rejected" {
		verification.CompletedAt = s.now()
	} else {
		verification.CompletedAt = time.Time{}
	}
	s.verifications[verification.ID] = verification
}

func (s *Store) addConsentLocked(userID, consentType, version string) {
	s.consents[userID] = append(s.consents[userID], &Consent{ID: s.newID(), UserID: userID, ConsentType: consentType, Version: version, AcceptedAt: s.now()})
}

func (s *Store) portalForBusinessLocked(userID, businessID string) (Portal, bool) {
	personID := s.personsByUser[userID]
	person, ok := s.persons[personID]
	if !ok {
		return Portal{}, false
	}
	var business *Business
	var representative *Representative
	for _, candidate := range s.representatives {
		if candidate.PersonID == person.ID && (businessID == "" || candidate.BusinessID == businessID) && (representative == nil || candidate.CreatedAt.After(representative.CreatedAt) || (candidate.CreatedAt.Equal(representative.CreatedAt) && candidate.ID > representative.ID)) {
			representative = candidate
			business = s.businesses[candidate.BusinessID]
		}
	}
	if business == nil || representative == nil {
		return Portal{}, false
	}
	verificationCases := make([]VerificationCase, 0)
	for _, verification := range s.verifications {
		if verification.SubjectID == person.ID || verification.SubjectID == business.ID || verification.SubjectID == representative.ID {
			verificationCases = append(verificationCases, cloneVerification(*verification))
		}
	}
	consents := make([]Consent, 0, len(s.consents[userID]))
	for _, consent := range s.consents[userID] {
		consents = append(consents, *consent)
	}
	accounts := make([]BankAccountReference, 0, len(s.bankAccounts[userID]))
	for _, account := range s.bankAccounts[userID] {
		accounts = append(accounts, *account)
	}
	return Portal{Person: clonePerson(*person), Business: cloneBusiness(*business), Representative: cloneRepresentative(*representative), VerificationCases: verificationCases, Consents: consents, BankAccounts: accounts}, true
}

func validateInvitationInput(input CreateInvitationInput) error {
	if normalizeTarget(input.Target) == "" || (input.TargetType != "phone" && input.TargetType != "email") {
		return errors.New("valid buyer target and target type are required")
	}
	if strings.TrimSpace(input.LegalName) == "" || strings.TrimSpace(input.BusinessType) == "" || strings.TrimSpace(input.BusinessAddress) == "" || strings.TrimSpace(input.Industry) == "" {
		return errors.New("buyer legal name, business type, address, and industry are required")
	}
	target := normalizeTarget(input.Target)
	if input.TargetType == "email" && !importEmail.MatchString(target) {
		return errors.New("enter a valid email address")
	}
	if input.TargetType == "phone" && !importPhone.MatchString(target) {
		return errors.New("enter a Nigerian phone number starting with +234")
	}
	switch strings.TrimSpace(input.BusinessType) {
	case "unregistered_business", "registered_business", "sole_proprietor", "limited_company", "partnership":
	default:
		return errors.New("choose a listed business type")
	}
	for _, value := range []string{input.Target, input.LegalName, input.TradingName, input.BusinessAddress, input.Industry} {
		if len(value) > 500 || strings.ContainsRune(value, 0) {
			return errors.New("customer details must be plain text of at most 500 characters")
		}
	}
	return nil
}

func normalizeTarget(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if strings.Contains(value, "@") {
		return value
	}
	for _, separator := range []string{" ", "-", "(", ")"} {
		value = strings.ReplaceAll(value, separator, "")
	}
	return value
}

func defaultValue(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return strings.TrimSpace(fallback)
	}
	return strings.TrimSpace(value)
}

func (s *Store) hashToken(token string) string {
	return hex.EncodeToString(s.keys.hashToken(token))
}

func randomToken() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func randomID() string {
	token, err := randomToken()
	if err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return token[:32]
}

func cloneMap(input map[string]string) map[string]string {
	if input == nil {
		return nil
	}
	output := make(map[string]string, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func clonePerson(value Person) Person                         { return value }
func cloneBusiness(value Business) Business                   { return value }
func cloneRepresentative(value Representative) Representative { return value }
func cloneVerification(value VerificationCase) VerificationCase {
	value.SafeResult = cloneMap(value.SafeResult)
	value.Reasons = append([]string(nil), value.Reasons...)
	return value
}
