package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"kredit/internal/access"
	"kredit/internal/audit"
	"kredit/internal/auth"
	"kredit/internal/identity"
	"kredit/internal/notifications"
	"kredit/internal/onboarding"
	"kredit/internal/settlement"
)

type representativeRequest struct {
	ExpectedVersion int64  `json:"expected_version"`
	Name            string `json:"name"`
	Title           string `json:"title"`
}
type providerReferenceRequest struct {
	ExpectedVersion int64 `json:"expected_version"`
}
type settlementRequest struct {
	ExpectedVersion int64  `json:"expected_version"`
	BankCode        string `json:"bank_code"`
	AccountNumber   string `json:"account_number"`
}

type billingRequest struct {
	ExpectedVersion   int64  `json:"expected_version"`
	Method            string `json:"method"`
	ProviderReference string `json:"provider_reference"`
	Cycle             string `json:"cycle"`
}
type policyRequest struct {
	ExpectedVersion int64 `json:"expected_version"`
	CreditLimitKobo int64 `json:"credit_limit_kobo"`
	PaymentDays     int   `json:"payment_days"`
	GraceHours      int   `json:"grace_hours"`
}
type supplierConsentRequest struct {
	ExpectedVersion int64  `json:"expected_version"`
	TermsVersion    string `json:"terms_version"`
	PrivacyVersion  string `json:"privacy_version"`
}
type onboardingContactRequest struct {
	Identifier string `json:"identifier"`
	Channel    string `json:"channel"`
}
type onboardingContactVerifyRequest struct {
	Identifier  string `json:"identifier"`
	Channel     string `json:"channel"`
	ChallengeID string `json:"challenge_id"`
	Code        string `json:"code"`
}

func (s *Server) getSupplierOnboarding(w http.ResponseWriter, r *http.Request) {
	orgID, err := pathID(r, "organizationID")
	if err != nil {
		writeProblem(w, 400, "invalid_path", err.Error())
		return
	}
	_, user, membership, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionReadOrganization)
	if !ok {
		return
	}
	if err := s.syncOnboardingSecurity(r.Context(), orgID, user.ID); err != nil {
		writeProblem(w, 503, "onboarding_security_unavailable", "Account security requirements could not be checked")
		return
	}
	profile, summary, err := s.runtime.Onboarding.Get(orgID)
	if err != nil {
		writeProblem(w, 404, "onboarding_not_found", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"profile": profile, "readiness": summary, "current_terms_version": summary.CurrentTermsVersion, "current_privacy_version": summary.CurrentPrivacyVersion, "permissions": onboardingPermissions(membership.Role)})
}

func (s *Server) requestOnboardingContactOTP(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	session, user, membership, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionReadOrganization)
	if !ok {
		return
	}
	if membership.Role != access.RoleOwner {
		writeProblem(w, 403, "owner_required", "Only the business owner can confirm the owner's phone or email.")
		return
	}
	if !s.requireFreshMFA(w, session) || !s.requireCSRF(w, r) {
		return
	}
	var in onboardingContactRequest
	if !decodeJSONRequest(w, r, &in) {
		return
	}
	challenge, code, err := s.runtime.Auth.RequestOTPFrom(rateLimitClient(s.clientIP(r)), in.Identifier, in.Channel, auth.PurposeContactVerify)
	if err != nil {
		writeProblem(w, 422, "contact_verification_failed", err.Error())
		return
	}
	// A swallowed delivery failure returns 202 for a code that never arrives and
	// leaves the supplier stuck on an onboarding step with no way to know why.
	// The login OTP route already reports this; report it here too.
	if err := s.runtime.Notifications.SendOTP(r.Context(), challenge.TargetValue, challenge.TargetType, code); err != nil {
		writeProblem(w, http.StatusServiceUnavailable, "otp_delivery_unavailable", "We cannot send codes right now. Please try again shortly.")
		return
	}
	s.runtime.Audit.Append(audit.Event{ActorUserID: user.ID, OrganizationID: orgID, Action: "supplier.onboarding.contact_verification_requested", ResourceType: "supplier_onboarding", ResourceID: orgID, Outcome: "success", RequestID: requestIDFromContext(r.Context()), Metadata: map[string]string{"channel": in.Channel}})
	payload := map[string]any{"challenge_id": challenge.ID, "expires_at": challenge.ExpiresAt}
	if s.config.Environment == "development" {
		payload["development_code"] = code
	}
	writeJSON(w, 202, payload)
}

func (s *Server) verifyOnboardingContact(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	session, user, membership, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionReadOrganization)
	if !ok {
		return
	}
	if membership.Role != access.RoleOwner {
		writeProblem(w, 403, "owner_required", "Only the business owner can confirm the owner's phone or email.")
		return
	}
	if !s.requireFreshMFA(w, session) || !s.requireCSRF(w, r) {
		return
	}
	var in onboardingContactVerifyRequest
	if !decodeJSONRequest(w, r, &in) {
		return
	}
	if err := s.runtime.Auth.VerifyAndAttachIdentifier(user.ID, in.ChallengeID, in.Code, in.Channel, in.Identifier); err != nil {
		writeProblem(w, 422, "contact_verification_failed", err.Error())
		return
	}
	s.warnReplacedContact(r, user, in.Channel, in.ChallengeID)
	p, summary, err := s.runtime.Onboarding.RecordContactVerified(orgID, user.ID, in.Channel)
	s.finishOnboardingChange(w, r, user, orgID, "supplier.onboarding.contact.verified", p, summary, err)
}

// warnReplacedContact tells the old address that it no longer signs in to this
// account. The new address belongs to whoever made the change, so telling only
// that one would warn nobody.
func (s *Server) warnReplacedContact(r *http.Request, before auth.User, channel, challengeID string) {
	now, err := s.runtime.Auth.UserByID(before.ID)
	if err != nil {
		s.logger.Error("replaced contact could not be warned", "user_id", before.ID, "request_id", requestIDFromContext(r.Context()), "error", err)
		return
	}
	event := notifications.Event{ID: "contact-replaced:" + challengeID, Type: "SupplierSensitiveSettingChanged", RecipientID: before.ID, Priority: notifications.PriorityCritical, DeferDelivery: s.runtime.Database != nil}
	switch {
	case channel == "email" && before.Email != "" && before.Email != now.Email:
		event.Email, event.Reference = before.Email, "sign-in email"
	case channel != "email" && before.Phone != "" && before.Phone != now.Phone:
		event.Phone, event.Reference = before.Phone, "sign-in phone number"
	default:
		return
	}
	if _, err = s.runtime.Notifications.Emit(r.Context(), event); err != nil {
		s.runtime.Metrics.Inc("notification_emit_failures_total")
		s.logger.Error("replaced contact could not be warned", "user_id", before.ID, "request_id", requestIDFromContext(r.Context()), "error", err)
	}
}

func (s *Server) updateSupplierRepresentative(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	session, user, _, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionManageOrganization)
	if !ok {
		return
	}
	if !s.requireFreshMFA(w, session) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	var in representativeRequest
	if !decodeJSONRequest(w, r, &in) {
		return
	}
	p, sum, err := s.runtime.Onboarding.UpdateRepresentative(orgID, user.ID, onboarding.RepresentativeInput{ExpectedVersion: in.ExpectedVersion, Name: in.Name, Title: in.Title})
	s.finishOnboardingChange(w, r, user, orgID, "supplier.onboarding.representative.updated", p, sum, err)
}
func (s *Server) submitSupplierKYB(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	session, user, _, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionManageOrganization)
	if !ok {
		return
	}
	if !s.requireFreshMFA(w, session) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	var in providerReferenceRequest
	if !decodeJSONRequest(w, r, &in) {
		return
	}
	organization, exists := s.runtime.Organizations.Get(orgID)
	if !exists {
		writeProblem(w, http.StatusNotFound, "organization_not_found", "We could not find that business.")
		return
	}
	profile, _, profileErr := s.runtime.Onboarding.Get(orgID)
	if profileErr != nil || profile.Version != in.ExpectedVersion || in.ExpectedVersion <= 0 {
		writeProblem(w, 409, "onboarding_conflict", "Refresh your setup before starting verification.")
		return
	}
	unregistered := organization.BusinessType == "unregistered_business"
	var verification identity.VerificationSession
	var providerErr error
	if unregistered {
		membership, exists := s.runtime.Organizations.Membership(orgID, user.ID)
		if !exists || membership.Role != access.RoleOwner || membership.Status != "active" {
			writeProblem(w, 403, "owner_required", "The business owner must complete personal verification.")
			return
		}
		if strings.TrimSpace(profile.AuthorizedRepresentativeName) == "" {
			writeProblem(w, 422, "owner_name_required", "Save your full name as it appears on your identity record first.")
			return
		}
		verification, providerErr = s.runtime.Identity.CreatePersonVerification(identity.WithActor(r.Context(), user.ID), identity.PersonVerificationInput{SubjectID: orgID, FullName: profile.AuthorizedRepresentativeName})
	} else {
		verification, providerErr = s.runtime.Identity.CreateBusinessVerification(identity.WithActor(r.Context(), user.ID), identity.BusinessVerificationInput{RequireReview: true, SubjectID: orgID, LegalName: organization.LegalName, BusinessType: organization.BusinessType, Address: organization.BusinessAddress, Registration: organization.RegistrationInfo})
	}
	if providerErr != nil {
		writeProblem(w, http.StatusServiceUnavailable, "kyb_provider_unavailable", providerErr.Error())
		return
	}
	p, sum, err := s.runtime.Onboarding.SubmitKYB(orgID, user.ID, identity.RoutedReference(verification.Provider, verification.ProviderID), in.ExpectedVersion)
	if err == nil {
		state, reason := supplierIdentityDecision(unregistered, profile.AuthorizedRepresentativeName, verification.State, verification.VerificationLevel, verification.SafeResult, verification.ExpiresAt)
		p, sum, err = s.runtime.Onboarding.RecordKYBDecisionForReference(orgID, user.ID, p.KYBProviderReference, p.Version, state, reason, verification.ExpiresAt)
	}
	s.finishOnboardingChange(w, r, user, orgID, "supplier.onboarding.kyb.submitted", p, sum, err)
}

func (s *Server) reconcileSupplierKYB(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	session, user, _, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionManageOrganization)
	if !ok || !s.requireFreshMFA(w, session) || !s.requireCSRF(w, r) {
		return
	}
	profile, _, err := s.runtime.Onboarding.Get(orgID)
	if err != nil || strings.TrimSpace(profile.KYBProviderReference) == "" {
		writeProblem(w, http.StatusConflict, "kyb_not_submitted", "business verification has not been submitted")
		return
	}
	verification, err := identity.GetRouted(identity.WithActor(r.Context(), user.ID), s.runtime.Identity, profile.KYBProviderReference)
	if err != nil {
		writeProblem(w, http.StatusServiceUnavailable, "kyb_provider_unavailable", "business verification status is temporarily unavailable")
		return
	}
	if verification.ProviderID != profile.KYBProviderReference || verification.SubjectID != orgID {
		writeProblem(w, http.StatusConflict, "kyb_provider_identity_mismatch", "the provider result does not match this business verification")
		return
	}
	organization, exists := s.runtime.Organizations.Get(orgID)
	if !exists {
		writeProblem(w, 404, "organization_not_found", "Business not found.")
		return
	}
	state, reason := supplierIdentityDecision(organization.BusinessType == "unregistered_business", profile.AuthorizedRepresentativeName, verification.State, verification.VerificationLevel, verification.SafeResult, verification.ExpiresAt)
	updated, summary, err := s.runtime.Onboarding.RecordKYBDecisionForReference(orgID, user.ID, profile.KYBProviderReference, profile.Version, state, reason, verification.ExpiresAt)
	s.finishOnboardingChange(w, r, user, orgID, "supplier.onboarding.kyb.reconciled", updated, summary, err)
}
func (s *Server) updateSupplierSettlement(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	session, user, _, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionManageFinancial)
	if !ok {
		return
	}
	if !s.requireFreshMFA(w, session) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	var in settlementRequest
	if !decodeJSONRequest(w, r, &in) {
		return
	}

	if s.runtime.Settlement == nil || s.runtime.Database == nil {
		writeProblem(w, 503, "settlement_unavailable", "Bank registration is not configured. Contact support.")
		return
	}
	profile, _, err := s.runtime.Onboarding.Get(orgID)
	if err != nil || profile.Version != in.ExpectedVersion || in.ExpectedVersion <= 0 {
		writeProblem(w, 409, "onboarding_conflict", "Your settings changed. Refresh before submitting.")
		return
	}
	if organization, exists := s.runtime.Organizations.Get(orgID); exists && organization.BusinessType == "unregistered_business" {
		if profile.KYBState != "approved" || profile.KYBReasonCode != "owner_identity_approved" || profile.KYBExpiresAt.IsZero() || !profile.KYBExpiresAt.After(time.Now()) {
			writeProblem(w, 422, "owner_identity_required", "Complete or renew your personal identity check before connecting your receiving account.")
			return
		}
	}
	banks, err := s.runtime.Settlement.Banks(r.Context())
	if err != nil {
		writeProblem(w, 503, "banks_unavailable", "Banks could not be loaded. Try again later.")
		return
	}
	bankName := ""
	for _, bank := range banks {
		if bank.Code == in.BankCode {
			bankName = bank.Name
			break
		}
	}
	if bankName == "" {
		writeProblem(w, 422, "invalid_bank", "Choose a bank from the current list.")
		return
	}
	if err = settlement.ValidateInput(settlement.Input{Reference: "validation", OrganizationID: orgID, BankCode: in.BankCode, AccountNumber: in.AccountNumber}); err != nil {
		writeProblem(w, 422, "invalid_bank_account", err.Error())
		return
	}
	organization, exists := s.runtime.Organizations.Get(orgID)
	if !exists {
		writeProblem(w, 404, "business_not_found", "Your business could not be loaded.")
		return
	}
	businessName := organization.LegalName
	if businessName == "" {
		businessName = organization.TradingName
	}
	// An unregistered trader is paid into their own account. The name is checked
	// before the provider is asked to create a destination wherever it can be.
	var acceptName func(string) bool
	if organization.BusinessType == "unregistered_business" {
		acceptName = func(name string) bool { return identity.NamesMatch(profile.AuthorizedRepresentativeName, name) }
	}
	result, err := settlement.Register(r.Context(), s.runtime.Database.Raw(), s.config.SettingsEncryptionKey, s.runtime.Settlement, settlement.Input{AcceptName: acceptName, OrganizationID: orgID, BankCode: in.BankCode, AccountNumber: in.AccountNumber, BusinessName: businessName, Email: user.Email, Phone: user.Phone})
	in.AccountNumber = ""
	if errors.Is(err, settlement.ErrNameMismatch) {
		writeProblem(w, 422, "owner_bank_mismatch", "Complete your personal identity check and use a bank account in that same full name. A mismatched account cannot receive your sales payments.")
		return
	}
	if errors.Is(err, settlement.ErrNotCreated) {
		writeProblem(w, 422, "bank_account_not_registered", "The bank account could not be checked and nothing was registered. Check the bank, account number and your business contact details, then try again.")
		return
	}
	if err != nil {
		writeProblem(w, 409, "bank_registration_unconfirmed", "The bank registration is unconfirmed. Contact support before submitting a different account.")
		return
	}
	p, sum, err := s.runtime.Onboarding.UpdateSettlement(orgID, user.ID, onboarding.SettlementInput{ExpectedVersion: in.ExpectedVersion, Provider: s.runtime.Settlement.Name(), ProviderReference: result.ProviderReference, BankName: bankName, AccountName: result.AccountName, AccountLast4: result.AccountLast4})

	s.finishOnboardingChange(w, r, user, orgID, "supplier.onboarding.settlement.updated", p, sum, err)
}
func (s *Server) updateSupplierBilling(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	session, user, _, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionManageFinancial)
	if !ok {
		return
	}
	if !s.requireFreshMFA(w, session) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	var in billingRequest
	if !decodeJSONRequest(w, r, &in) {
		return
	}
	p, sum, err := s.runtime.Onboarding.UpdateBilling(orgID, user.ID, onboarding.BillingInput{ExpectedVersion: in.ExpectedVersion, Method: in.Method, ProviderReference: in.ProviderReference, Cycle: in.Cycle})
	s.finishOnboardingChange(w, r, user, orgID, "supplier.onboarding.billing.updated", p, sum, err)
}
func (s *Server) updateSupplierCreditPolicy(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	session, user, _, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionManageOrganization)
	if !ok {
		return
	}
	if !s.requireFreshMFA(w, session) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	var in policyRequest
	if !decodeJSONRequest(w, r, &in) {
		return
	}
	p, sum, err := s.runtime.Onboarding.UpdateCreditPolicy(orgID, user.ID, onboarding.CreditPolicyInput{ExpectedVersion: in.ExpectedVersion, CreditLimitKobo: in.CreditLimitKobo, PaymentDays: in.PaymentDays, GraceHours: in.GraceHours})
	s.finishOnboardingChange(w, r, user, orgID, "supplier.onboarding.credit_policy.updated", p, sum, err)
}
func (s *Server) acceptSupplierConsents(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	session, user, m, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionReadOrganization)
	if !ok {
		return
	}
	if m.Role != access.RoleOwner {
		writeProblem(w, 403, "owner_required", "Only the business owner can accept these terms.")
		return
	}
	if !s.requireFreshMFA(w, session) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	var in supplierConsentRequest
	if !decodeJSONRequest(w, r, &in) {
		return
	}
	p, sum, err := s.runtime.Onboarding.AcceptConsents(orgID, user.ID, in.ExpectedVersion, in.TermsVersion, in.PrivacyVersion)
	s.finishOnboardingChange(w, r, user, orgID, "supplier.onboarding.consents.accepted", p, sum, err)
}

func (s *Server) requireFreshMFA(w http.ResponseWriter, session auth.Session) bool {
	if session.AuthenticationLevel != auth.AAL2 || session.MFAVerifiedAt.IsZero() || time.Since(session.MFAVerifiedAt) > 15*time.Minute {
		writeProblem(w, 403, "step_up_required", "Please prove it is really you first. Open your authenticator app and enter the code.")
		return false
	}
	return true
}
func (s *Server) finishOnboardingChange(w http.ResponseWriter, r *http.Request, user auth.User, orgID, action string, p onboarding.Profile, sum onboarding.Summary, err error) {
	if err != nil {
		code := 422
		if errors.Is(err, onboarding.ErrVersionConflict) {
			code = 409
		}
		writeProblem(w, code, "onboarding_update_failed", err.Error())
		return
	}
	s.runtime.Audit.Append(audit.Event{ActorUserID: user.ID, OrganizationID: orgID, Action: action, ResourceType: "supplier_onboarding", ResourceID: orgID, Outcome: "success", RequestID: requestIDFromContext(r.Context()), Metadata: map[string]string{"readiness_state": sum.State}})
	if s.runtime.Database == nil && (strings.Contains(action, "settlement") || strings.Contains(action, "billing")) {
		_, _ = s.runtime.EmitNotification(r.Context(), notifications.Event{ID: action + ":" + orgID + ":" + fmt.Sprint(p.Version), Type: "SupplierSensitiveSettingChanged", OrganizationID: orgID, Priority: notifications.PriorityCritical, Reference: action, NextAction: "Review the change in supplier settings.", SecurePath: "/workspace/onboarding"})
	}
	if strings.Contains(action, "kyb") {
		_, _ = s.runtime.EmitNotification(r.Context(), notifications.Event{ID: "supplier-kyb:" + orgID + ":" + fmt.Sprint(p.Version), Type: "SupplierVerificationOutcome", OrganizationID: orgID, Priority: notifications.PriorityCritical, Reference: p.KYBState, NextAction: "Review your business verification result.", SecurePath: "/workspace/onboarding"})
	}
	if sum.Ready && p.ReadinessChangedAt.Equal(p.UpdatedAt) {
		_, _ = s.runtime.EmitNotification(r.Context(), notifications.Event{ID: "supplier-pilot-ready:" + orgID + ":" + fmt.Sprint(p.Version), Type: "SupplierPilotReady", OrganizationID: orgID, Priority: notifications.PriorityCritical, Reference: orgID, NextAction: "Create your first sale.", SecurePath: "/workspace/onboarding"})
	}
	writeJSON(w, 200, map[string]any{"profile": p, "readiness": sum})
}

func (s *Server) syncOnboardingSecurity(ctx context.Context, orgID, actor string) error {
	owner, err := s.runtime.Organizations.ReadOwner(ctx, orgID)
	if err != nil {
		return err
	}
	_, _, err = s.runtime.Onboarding.SyncSecurity(orgID, actor, s.runtime.Auth.IsMFAEnrolled(owner.UserID))
	return err
}

func onboardingPermissions(role access.Role) map[string]bool {
	return map[string]bool{"business": access.Can(role, access.PermissionManageOrganization), "settlement": access.Can(role, access.PermissionManageFinancial), "billing": access.Can(role, access.PermissionManageFinancial), "credit_policy": access.Can(role, access.PermissionManageOrganization), "consents": role == access.RoleOwner}
}

func (s *Server) requireSupplierReady(w http.ResponseWriter, r *http.Request, organizationID, actorUserID, action string) bool {
	if err := s.syncOnboardingSecurity(r.Context(), organizationID, actorUserID); err != nil {
		writeProblem(w, 503, "onboarding_security_unavailable", "Account security requirements could not be checked")
		return false
	}
	_, summary, err := s.runtime.Onboarding.Get(organizationID)
	if err != nil {
		writeProblem(w, http.StatusConflict, "supplier_onboarding_required", "Finish setting up your business before "+action+".")
		return false
	}
	if summary.Ready {
		return true
	}
	steps := make([]string, 0, len(summary.Missing))
	for _, requirement := range summary.Missing {
		steps = append(steps, requirement.Label)
	}
	writeProblem(w, http.StatusConflict, "supplier_not_ready", fmt.Sprintf("Finish these setup steps before %s: %s.", action, strings.Join(steps, "; ")))
	return false
}

func ownerContactEvidence(user auth.User) (bool, bool) { return user.Email != "", user.Phone != "" }

// The personal route approves the trader, never claims CAC registration.
func supplierIdentityDecision(unregistered bool, name, state string, level int, safe map[string]string, expires time.Time) (string, string) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "verified", "approved":
		if unregistered {
			if level < 2 || expires.IsZero() || !expires.After(time.Now()) || (safe["nin_status"] != "verified" && safe["bvn_status"] != "verified") || !identity.NamesMatch(name, safe["verified_name"]) {
				return "provider_review", "owner_identity_evidence_required"
			}
			return "approved", "owner_identity_approved"
		}
		// An approval that never ends is held for review instead.
		if !expires.After(time.Now()) {
			return "provider_review", "provider_expiry_required"
		}
		return "approved", "provider_approved"
	case "expired":
		return "expired", "provider_expired"
	case "failed", "rejected":
		return "rejected", "provider_rejected"
	default:
		return "provider_review", ""
	}
}
