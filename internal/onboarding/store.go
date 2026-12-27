package onboarding

import (
	"errors"
	"strings"
	"sync"
	"time"

	"kredit/internal/identifier"
	"kredit/internal/identity"
	"kredit/internal/legalpublication"
)

// ErrVersionConflict means the profile changed since the caller last read it.
var ErrVersionConflict = errors.New("onboarding profile version conflict")

const (
	CurrentTermsVersion   = legalpublication.TermsVersion
	CurrentPrivacyVersion = legalpublication.PrivacyVersion
	StateIncomplete       = "incomplete"
	StateProviderReview   = "provider_review"
	StatePilotReady       = "pilot_ready"
)

type Profile struct {
	OrganizationID                string    `json:"organization_id"`
	Version                       int64     `json:"version"`
	AuthorizedRepresentativeName  string    `json:"authorized_representative_name"`
	AuthorizedRepresentativeTitle string    `json:"authorized_representative_title"`
	OwnerEmailVerifiedAt          time.Time `json:"owner_email_verified_at,omitzero"`
	OwnerPhoneVerifiedAt          time.Time `json:"owner_phone_verified_at,omitzero"`
	KYBState                      string    `json:"kyb_state"`
	KYBProviderReference          string    `json:"kyb_provider_reference,omitempty"`
	KYBReasonCode                 string    `json:"kyb_reason_code,omitempty"`
	KYBSubmittedAt                time.Time `json:"kyb_submitted_at,omitzero"`
	KYBDecidedAt                  time.Time `json:"kyb_decided_at,omitzero"`
	KYBExpiresAt                  time.Time `json:"kyb_expires_at,omitzero"`
	SettlementState               string    `json:"settlement_state"`
	SettlementProvider            string    `json:"settlement_provider,omitempty"`
	SettlementProviderReference   string    `json:"settlement_provider_reference,omitempty"`
	SettlementBankName            string    `json:"settlement_bank_name,omitempty"`
	SettlementAccountName         string    `json:"settlement_account_name,omitempty"`
	SettlementAccountLast4        string    `json:"settlement_account_last4,omitempty"`
	SettlementReasonCode          string    `json:"settlement_reason_code,omitempty"`
	SettlementChangedAt           time.Time `json:"settlement_changed_at,omitzero"`
	BillingState                  string    `json:"billing_state"`
	BillingMethod                 string    `json:"billing_method,omitempty"`
	BillingProviderReference      string    `json:"billing_provider_reference,omitempty"`
	BillingCycle                  string    `json:"billing_cycle,omitempty"`
	BillingChangedAt              time.Time `json:"billing_changed_at,omitzero"`
	DefaultCreditLimitKobo        int64     `json:"default_credit_limit_kobo,omitempty"`
	DefaultPaymentDays            int       `json:"default_payment_days,omitempty"`
	DefaultGraceHours             int       `json:"default_grace_hours,omitempty"`
	DefaultCreditPolicyUpdatedAt  time.Time `json:"default_credit_policy_updated_at,omitzero"`
	TermsVersion                  string    `json:"terms_version,omitempty"`
	TermsAcceptedAt               time.Time `json:"terms_accepted_at,omitzero"`
	PrivacyVersion                string    `json:"privacy_version,omitempty"`
	PrivacyAcceptedAt             time.Time `json:"privacy_accepted_at,omitzero"`
	OwnerMFAVerifiedAt            time.Time `json:"owner_mfa_verified_at,omitzero"`
	ReadinessState                string    `json:"readiness_state"`
	ReadinessChangedAt            time.Time `json:"readiness_changed_at"`
	CreatedAt                     time.Time `json:"created_at"`
	UpdatedAt                     time.Time `json:"updated_at"`
}

type Requirement struct {
	Code       string `json:"code"`
	Label      string `json:"label"`
	Complete   bool   `json:"complete"`
	ManagePath string `json:"manage_path,omitempty"`
}

type Summary struct {
	CurrentTermsVersion   string        `json:"current_terms_version"`
	CurrentPrivacyVersion string        `json:"current_privacy_version"`
	State                 string        `json:"state"`
	Ready                 bool          `json:"ready"`
	Version               int64         `json:"version"`
	Requirements          []Requirement `json:"requirements"`
	Missing               []Requirement `json:"missing"`
}

type Revision struct {
	ID             string    `json:"id"`
	OrganizationID string    `json:"organization_id"`
	ProfileVersion int64     `json:"profile_version"`
	ChangeType     string    `json:"change_type"`
	ActorUserID    string    `json:"actor_user_id,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

type RepresentativeInput struct {
	ExpectedVersion int64
	Name, Title     string
}
type SettlementInput struct {
	ExpectedVersion                                                  int64
	Provider, ProviderReference, BankName, AccountName, AccountLast4 string
}
type BillingInput struct {
	ExpectedVersion                  int64
	Method, ProviderReference, Cycle string
}
type CreditPolicyInput struct {
	ExpectedVersion int64
	PaymentDays     int
	GraceHours      int
	CreditLimitKobo int64
}

type Service interface {
	Ensure(organizationID, actorUserID string, emailVerified, phoneVerified bool) (Profile, error)
	Get(organizationID string) (Profile, Summary, error)
	UpdateRepresentative(organizationID, actorUserID string, input RepresentativeInput) (Profile, Summary, error)
	RecordContactVerified(organizationID, actorUserID, channel string) (Profile, Summary, error)
	SubmitKYB(organizationID, actorUserID, providerReference string, expectedVersion int64) (Profile, Summary, error)
	RecordKYBDecisionForReference(organizationID, actorUserID, providerReference string, expectedVersion int64, state, reason string, expiresAt time.Time) (Profile, Summary, error)
	UpdateSettlement(organizationID, actorUserID string, input SettlementInput) (Profile, Summary, error)
	ApproveSettlement(organizationID, actorUserID, providerReference string, expectedVersion int64, evidence SettlementEvidence, reason string) (Profile, Summary, error)
	RecordSettlementDecisionForReference(organizationID, actorUserID, providerReference string, expectedVersion int64, state, reason string) (Profile, Summary, error)
	UpdateBilling(organizationID, actorUserID string, input BillingInput) (Profile, Summary, error)
	ApproveInvoiceBilling(organizationID, actorUserID, reference string, version int64, instructions string) (Profile, Summary, error)
	UpdateCreditPolicy(organizationID, actorUserID string, input CreditPolicyInput) (Profile, Summary, error)
	AcceptConsents(organizationID, actorUserID string, expectedVersion int64, termsVersion, privacyVersion string) (Profile, Summary, error)
	SyncSecurity(organizationID, actorUserID string, ownerMFA bool) (Profile, Summary, error)
	Reconcile(now time.Time) ([]Profile, error)
}

type Store struct {
	legalReader legalpublication.Reader
	mu          sync.RWMutex
	profiles    map[string]*Profile
	revisions   map[string][]Revision
	now         func() time.Time
}

func NewStore() *Store {
	return &Store{profiles: map[string]*Profile{}, revisions: map[string][]Revision{}, now: func() time.Time { return time.Now().UTC() }}
}

func (s *Store) Ensure(org, actor string, email, phone bool) (Profile, error) {
	if strings.TrimSpace(org) == "" {
		return Profile{}, errors.New("organization is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.profiles[org]; p != nil {
		return *p, nil
	}
	now := s.now()
	p := &Profile{OrganizationID: org, Version: 1, KYBState: "not_started", SettlementState: "not_started", BillingState: "not_started", ReadinessState: StateIncomplete, ReadinessChangedAt: now, CreatedAt: now, UpdatedAt: now}
	if email {
		p.OwnerEmailVerifiedAt = now
	}
	if phone {
		p.OwnerPhoneVerifiedAt = now
	}
	s.profiles[org] = p
	s.revisionLocked(p, actor, "profile.created")
	return *p, nil
}

func (s *Store) Get(org string) (Profile, Summary, error) {
	versions, err := legalpublication.Resolve(s.legalReader)
	if err != nil {
		return Profile{}, Summary{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	p := s.profiles[org]
	if p == nil {
		return Profile{}, Summary{}, errors.New("onboarding profile not found")
	}
	return *p, summarize(*p, s.now(), versions), nil
}

func (s *Store) mutate(org, actor, change string, expected int64, fn func(*Profile, legalpublication.Versions) error) (Profile, Summary, error) {
	versions, err := legalpublication.Resolve(s.legalReader)
	if err != nil {
		return Profile{}, Summary{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.profiles[org]
	if p == nil {
		return Profile{}, Summary{}, errors.New("onboarding profile not found")
	}
	if expected > 0 && p.Version != int64(expected) {
		return Profile{}, Summary{}, ErrVersionConflict
	}
	candidate := *p
	if err := fn(&candidate, versions); err != nil {
		return Profile{}, Summary{}, err
	}
	*p = candidate
	now := s.now()
	oldState := p.ReadinessState
	p.Version++
	p.UpdatedAt = now
	p.ReadinessState = summarize(*p, now, versions).State
	if oldState != p.ReadinessState {
		p.ReadinessChangedAt = now
	}
	s.revisionLocked(p, actor, change)
	return *p, summarize(*p, now, versions), nil
}

func (s *Store) UpdateRepresentative(org, actor string, in RepresentativeInput) (Profile, Summary, error) {
	if in.ExpectedVersion <= 0 {
		return Profile{}, Summary{}, errors.New("onboarding profile version is required")
	}
	return s.mutate(org, actor, "representative.updated", in.ExpectedVersion, func(p *Profile, _ legalpublication.Versions) error {
		if p.KYBReasonCode == "owner_identity_approved" && !identity.NamesMatch(p.AuthorizedRepresentativeName, in.Name) {
			return errors.New("your verified owner name cannot be replaced; contact support to correct identity evidence")
		}
		p.AuthorizedRepresentativeName = strings.TrimSpace(in.Name)
		p.AuthorizedRepresentativeTitle = strings.TrimSpace(in.Title)
		if p.AuthorizedRepresentativeName == "" || p.AuthorizedRepresentativeTitle == "" {
			return errors.New("representative name and title are required")
		}
		if len(p.AuthorizedRepresentativeName) > 200 || len(p.AuthorizedRepresentativeTitle) > 200 {
			return errors.New("representative name and title must be at most 200 characters")
		}
		return nil
	})
}
func (s *Store) RecordContactVerified(org, actor, channel string) (Profile, Summary, error) {
	return s.mutate(org, actor, "contact.verified", 0, func(p *Profile, _ legalpublication.Versions) error {
		switch channel {
		case "email":
			p.OwnerEmailVerifiedAt = s.now()
		case "phone":
			p.OwnerPhoneVerifiedAt = s.now()
		default:
			return errors.New("contact channel must be email or phone")
		}
		return nil
	})
}
func (s *Store) SubmitKYB(org, actor, ref string, expected int64) (Profile, Summary, error) {
	if expected <= 0 {
		return Profile{}, Summary{}, errors.New("onboarding profile version is required")
	}
	return s.mutate(org, actor, "kyb.submitted", expected, func(p *Profile, _ legalpublication.Versions) error {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return errors.New("KYB provider reference is required")
		}
		p.KYBProviderReference, p.KYBState, p.KYBReasonCode, p.KYBSubmittedAt = ref, "submitted", "", s.now()
		p.KYBDecidedAt, p.KYBExpiresAt = time.Time{}, time.Time{}
		return nil
	})
}

var errDecisionTarget = errors.New("the provider reference and onboarding version being decided are required")

func (s *Store) RecordKYBDecisionForReference(org, actor, providerReference string, expectedVersion int64, state, reason string, expires time.Time) (Profile, Summary, error) {
	if providerReference == "" || expectedVersion <= 0 {
		return Profile{}, Summary{}, errDecisionTarget
	}
	return s.mutate(org, actor, "kyb.decision", expectedVersion, func(p *Profile, _ legalpublication.Versions) error {
		if state != "provider_review" && state != "approved" && state != "rejected" && state != "expired" {
			return errors.New("invalid KYB provider state")
		}
		if state == "approved" && !expires.After(s.now()) {
			return errors.New("an approval needs a future expiry date")
		}
		if p.KYBProviderReference == "" {
			return errors.New("KYB has not been submitted")
		}
		if p.KYBProviderReference != providerReference {
			return errors.New("KYB provider reference changed; refresh before applying the result")
		}
		p.KYBState, p.KYBReasonCode, p.KYBDecidedAt, p.KYBExpiresAt = state, strings.TrimSpace(reason), s.now(), expires
		return nil
	})
}
func (s *Store) UpdateSettlement(org, actor string, in SettlementInput) (Profile, Summary, error) {
	if in.ExpectedVersion <= 0 {
		return Profile{}, Summary{}, errors.New("onboarding profile version is required")
	}
	return s.mutate(org, actor, "settlement.updated", in.ExpectedVersion, func(p *Profile, _ legalpublication.Versions) error {
		if strings.TrimSpace(in.Provider) == "" || strings.TrimSpace(in.ProviderReference) == "" || len(strings.TrimSpace(in.AccountLast4)) != 4 {
			return errors.New("provider reference and four masked account digits are required")
		}
		if len(strings.TrimSpace(in.Provider)) > 200 || len(strings.TrimSpace(in.ProviderReference)) > 200 || len(strings.TrimSpace(in.BankName)) > 200 || len(strings.TrimSpace(in.AccountName)) > 200 {
			return errors.New("settlement details must be at most 200 characters")
		}
		for _, r := range in.AccountLast4 {
			if r < '0' || r > '9' {
				return errors.New("account last4 must contain digits only")
			}
		}
		p.SettlementProvider, p.SettlementProviderReference, p.SettlementBankName, p.SettlementAccountName, p.SettlementAccountLast4 = strings.TrimSpace(in.Provider), strings.TrimSpace(in.ProviderReference), strings.TrimSpace(in.BankName), strings.TrimSpace(in.AccountName), strings.TrimSpace(in.AccountLast4)
		p.SettlementState, p.SettlementReasonCode, p.SettlementChangedAt = "pending_verification", "", s.now()
		return nil
	})
}

// SettlementEvidence names the provider connection that must have registered the
// account being approved.
type SettlementEvidence struct{ Provider, ConnectionIdentity string }

// ErrSettlementEvidence means the account could not be approved from its records.
var ErrSettlementEvidence = errors.New("the original provider registration could not be confirmed")

// ErrSettlementIdentity means the seller's own verification does not support it.
var ErrSettlementIdentity = errors.New("complete business verification before approving its bank account")

// ApproveSettlement needs the durable registration record, which this
// development store does not keep.
func (s *Store) ApproveSettlement(string, string, string, int64, SettlementEvidence, string) (Profile, Summary, error) {
	return Profile{}, Summary{}, ErrSettlementEvidence
}
func (s *Store) RecordSettlementDecisionForReference(org, actor, ref string, version int64, state, reason string) (Profile, Summary, error) {
	if ref == "" || version <= 0 {
		return Profile{}, Summary{}, errDecisionTarget
	}
	return s.mutate(org, actor, "settlement.decision", version, func(p *Profile, _ legalpublication.Versions) error {
		if state != "provider_review" && state != "verified" && state != "rejected" && state != "expired" {
			return errors.New("invalid settlement provider state")
		}
		if p.SettlementProviderReference != ref {
			return errors.New("settlement reference changed; refresh before applying the decision")
		}
		if p.SettlementProviderReference == "" {
			return errors.New("settlement destination has not been submitted")
		}
		p.SettlementState, p.SettlementReasonCode, p.SettlementChangedAt = state, strings.TrimSpace(reason), s.now()
		return nil
	})
}
func (s *Store) UpdateBilling(org, actor string, in BillingInput) (Profile, Summary, error) {
	if in.ExpectedVersion <= 0 {
		return Profile{}, Summary{}, errors.New("onboarding profile version is required")
	}
	return s.mutate(org, actor, "billing.updated", in.ExpectedVersion, func(p *Profile, _ legalpublication.Versions) error {
		if in.Method != "split_settlement" && in.Method != "authorized_debit" && in.Method != "consolidated_invoice" {
			return errors.New("invalid billing method")
		}
		if in.Method == "consolidated_invoice" || in.Method == "split_settlement" {
			in.ProviderReference = "invoice-" + identifier.New()
		}
		if strings.TrimSpace(in.ProviderReference) == "" {
			return errors.New("billing provider reference is required")
		}
		if len(strings.TrimSpace(in.ProviderReference)) > 200 {
			return errors.New("billing provider reference must be at most 200 characters")
		}
		if in.Cycle != "per_settlement" && in.Cycle != "weekly" && in.Cycle != "monthly" {
			return errors.New("choose a supported billing cycle")
		}
		if (in.Method == "split_settlement") != (in.Cycle == "per_settlement") {
			return errors.New("split settlement uses each payment; debit and invoice billing use a weekly or monthly cycle")
		}
		p.BillingMethod, p.BillingProviderReference, p.BillingCycle, p.BillingState, p.BillingChangedAt = in.Method, strings.TrimSpace(in.ProviderReference), in.Cycle, "pending_verification", s.now()
		return nil
	})
}
func (s *Store) UpdateCreditPolicy(org, actor string, in CreditPolicyInput) (Profile, Summary, error) {
	if in.ExpectedVersion <= 0 {
		return Profile{}, Summary{}, errors.New("onboarding profile version is required")
	}
	return s.mutate(org, actor, "credit_policy.updated", in.ExpectedVersion, func(p *Profile, _ legalpublication.Versions) error {
		if in.CreditLimitKobo <= 0 || in.PaymentDays < 1 || in.PaymentDays > 365 || in.GraceHours < 0 || in.GraceHours > 720 {
			return errors.New("valid credit limit, payment days, and grace hours are required")
		}
		p.DefaultCreditLimitKobo, p.DefaultPaymentDays, p.DefaultGraceHours, p.DefaultCreditPolicyUpdatedAt = in.CreditLimitKobo, in.PaymentDays, in.GraceHours, s.now()
		return nil
	})
}
func (s *Store) AcceptConsents(org, actor string, expected int64, terms, privacy string) (Profile, Summary, error) {
	if expected <= 0 {
		return Profile{}, Summary{}, errors.New("onboarding profile version is required")
	}
	return s.mutate(org, actor, "consents.accepted", expected, func(p *Profile, versions legalpublication.Versions) error {
		if terms != versions.Terms || privacy != versions.Privacy {
			return errors.New("current terms and privacy versions must be accepted")
		}
		now := s.now()
		p.TermsVersion, p.PrivacyVersion, p.TermsAcceptedAt, p.PrivacyAcceptedAt = terms, privacy, now, now
		return nil
	})
}
func (s *Store) SyncSecurity(org, actor string, ownerMFA bool) (Profile, Summary, error) {
	s.mu.RLock()
	current := s.profiles[org]
	if current != nil && (!current.OwnerMFAVerifiedAt.IsZero()) == ownerMFA {
		profile := *current
		s.mu.RUnlock()
		versions, err := legalpublication.Resolve(s.legalReader)
		if err != nil {
			return Profile{}, Summary{}, err
		}
		return profile, summarize(profile, s.now(), versions), nil
	}
	s.mu.RUnlock()
	return s.mutate(org, actor, "security.synced", 0, func(p *Profile, _ legalpublication.Versions) error {
		if ownerMFA && p.OwnerMFAVerifiedAt.IsZero() {
			p.OwnerMFAVerifiedAt = s.now()
		} else if !ownerMFA {
			p.OwnerMFAVerifiedAt = time.Time{}
		}
		return nil
	})
}

func (s *Store) Reconcile(now time.Time) ([]Profile, error) {
	versions, err := legalpublication.Resolve(s.legalReader)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var changed []Profile
	for _, p := range s.profiles {
		expired := (p.KYBState == "approved" && !p.KYBExpiresAt.IsZero() && !now.Before(p.KYBExpiresAt))
		if expired {
			p.KYBState = "expired"
		}
		// The same limit as app.reconcile_supplier_onboarding.
		if (p.SettlementState == "pending_verification" || p.SettlementState == "provider_review") && !p.SettlementChangedAt.After(now.Add(-72*time.Hour)) {
			p.SettlementState, expired = "expired", true
		}
		state := summarize(*p, now, versions).State
		if expired || state != p.ReadinessState {
			p.ReadinessState = state
			p.ReadinessChangedAt = now
			p.UpdatedAt = now
			p.Version++
			s.revisionLocked(p, "system", "requirements.reconciled")
			changed = append(changed, *p)
		}
	}
	return changed, nil
}

func summarize(p Profile, now time.Time, selected ...legalpublication.Versions) Summary {
	versions := legalpublication.Initial()
	if len(selected) > 0 {
		versions = selected[0]
	}
	kybApproved := p.KYBState == "approved" && (p.KYBExpiresAt.IsZero() || now.Before(p.KYBExpiresAt))
	reqs := []Requirement{
		{Code: "business_identity", Label: "Add your business details and who represents it", Complete: p.AuthorizedRepresentativeName != "" && p.AuthorizedRepresentativeTitle != "", ManagePath: "/workspace/onboarding"},
		{Code: "email_verified", Label: "Confirm the owner’s email address", Complete: !p.OwnerEmailVerifiedAt.IsZero(), ManagePath: "/workspace/onboarding"},
		{Code: "phone_verified", Label: "Confirm the owner’s phone number", Complete: !p.OwnerPhoneVerifiedAt.IsZero(), ManagePath: "/workspace/onboarding"},
		{Code: "kyb_approved", Label: "Get your business verified", Complete: kybApproved, ManagePath: "/workspace/onboarding"},
		{Code: "settlement_verified", Label: "Add the bank account you are paid into", Complete: p.SettlementState == "verified" && (p.KYBReasonCode != "owner_identity_approved" || identity.NamesMatch(p.AuthorizedRepresentativeName, p.SettlementAccountName)), ManagePath: "/workspace/settings/settlement"},
		{Code: "billing_configured", Label: "Choose how you pay Kredit fees", Complete: p.BillingState == "configured", ManagePath: "/workspace/settings/billing"},
		{Code: "credit_policy", Label: "Set your default credit terms", Complete: !p.DefaultCreditPolicyUpdatedAt.IsZero(), ManagePath: "/workspace/settings/credit-policy"},
		{Code: "current_consents", Label: "Accept the current terms and privacy notice", Complete: p.TermsVersion == versions.Terms && p.PrivacyVersion == versions.Privacy, ManagePath: "/workspace/onboarding"},
		{Code: "owner_mfa", Label: "Turn on two-step sign-in for the owner", Complete: !p.OwnerMFAVerifiedAt.IsZero(), ManagePath: "/account/security"},
	}
	missing := []Requirement{}
	for _, r := range reqs {
		if !r.Complete {
			missing = append(missing, r)
		}
	}
	state := StateIncomplete
	if len(missing) == 0 {
		state = StatePilotReady
	} else if p.KYBState == "rejected" || p.SettlementState == "rejected" || p.BillingState == "rejected" {
		state = "rejected"
	} else if p.KYBState == "expired" || p.SettlementState == "expired" || p.BillingState == "expired" {
		state = "expired"
	} else if p.KYBState == "submitted" || p.KYBState == "provider_review" || p.SettlementState == "pending_verification" || p.SettlementState == "provider_review" {
		state = StateProviderReview
	}
	return Summary{CurrentTermsVersion: versions.Terms, CurrentPrivacyVersion: versions.Privacy, State: state, Ready: state == StatePilotReady, Version: p.Version, Requirements: reqs, Missing: missing}
}

func (s *Store) revisionLocked(p *Profile, actor, change string) {
	s.revisions[p.OrganizationID] = append(s.revisions[p.OrganizationID], Revision{ID: identifier.New(), OrganizationID: p.OrganizationID, ProfileVersion: p.Version, ChangeType: change, ActorUserID: actor, CreatedAt: s.now()})
}

// SetLegalReader is configured before the store begins serving requests.
func (s *Store) SetLegalReader(reader legalpublication.Reader) { s.legalReader = reader }

// Approval is bound to the exact arrangement the seller requested.
func (s *Store) ApproveInvoiceBilling(org, actor, ref string, version int64, instructions string) (Profile, Summary, error) {
	if version <= 0 || ref == "" || len(strings.TrimSpace(instructions)) < 20 || len(instructions) > 2000 {
		return Profile{}, Summary{}, errors.New("review the current arrangement and provide payment instructions")
	}
	return s.mutate(org, actor, "billing.approved", version, func(p *Profile, _ legalpublication.Versions) error {
		if p.BillingState != "pending_verification" || (p.BillingMethod != "consolidated_invoice" && p.BillingMethod != "split_settlement") || p.BillingProviderReference != ref {
			return errors.New("billing arrangement changed; refresh before approving")
		}
		if p.BillingMethod == "split_settlement" && p.SettlementState != "verified" {
			return errors.New("verify the seller bank before approving fee deductions")
		}
		p.BillingState = "configured"
		p.BillingChangedAt = s.now()
		return nil
	})
}
