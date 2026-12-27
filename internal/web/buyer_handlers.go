package web

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"kredit/internal/access"
	"kredit/internal/audit"
	"kredit/internal/auth"
	"kredit/internal/buyers"
	"kredit/internal/legalpublication"
)

type buyerInvitationRequest struct {
	SourceReference string `json:"source_reference"`
	Target          string `json:"target"`
	TargetType      string `json:"target_type"`
	LegalName       string `json:"legal_name"`
	TradingName     string `json:"trading_name"`
	BusinessType    string `json:"business_type"`
	BusinessAddress string `json:"business_address"`
	Industry        string `json:"industry"`
}

type buyerInvitationAcceptRequest struct {
	WorkspaceID           string `json:"workspace_id"`
	ConsentsAccepted      bool   `json:"consents_accepted"`
	TermsVersion          string `json:"terms_version"`
	PrivacyVersion        string `json:"privacy_version"`
	IdentityNoticeVersion string `json:"identity_notice_version"`
	ChallengeID           string `json:"challenge_id"`
	Code                  string `json:"code"`
	DeviceLabel           string `json:"device_label"`
	FullName              string `json:"full_name"`
	LegalName             string `json:"legal_name"`
	TradingName           string `json:"trading_name"`
	BusinessType          string `json:"business_type"`
	BusinessAddress       string `json:"business_address"`
	Industry              string `json:"industry"`
}

func (s *Server) createBuyerInvitation(w http.ResponseWriter, r *http.Request) {
	organizationID, err := pathID(r, "organizationID")
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	_, user, _, ok := s.requireOrganizationAccess(w, r, organizationID, access.PermissionInviteBuyers)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	var input buyerInvitationRequest
	if err := decodeJSON(w, r, &input); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	result, err := s.runtime.Buyers.CreateInvitation(r.Context(), user.ID, organizationID, buyers.CreateInvitationInput{SourceReference: input.SourceReference, Target: input.Target, TargetType: strings.ToLower(input.TargetType), LegalName: input.LegalName, TradingName: input.TradingName, BusinessType: input.BusinessType, BusinessAddress: input.BusinessAddress, Industry: input.Industry})
	if err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "buyer_invitation_invalid", err.Error())
		return
	}
	s.runtime.Audit.Append(audit.Event{ActorUserID: user.ID, OrganizationID: organizationID, Action: "buyer.invitation.created", ResourceType: "buyer_invitation", ResourceID: result.Invitation.ID, Outcome: "success", RequestID: requestIDFromContext(r.Context()), Metadata: map[string]string{"target_type": result.Invitation.TargetType}})
	invitationURL := strings.TrimRight(s.config.PublicBaseURL, "/") + "/buyer-invitations/" + result.RawToken
	deliveryState := "sent"
	if result.Replayed {
		deliveryState = "existing_invitation"
	} else if err := s.runtime.Notifications.SendInvitation(r.Context(), input.Target, strings.ToLower(input.TargetType), invitationURL); err != nil {
		deliveryState = "manual_handoff_required"
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"invitation": result.Invitation, "invitation_url": invitationURL, "delivery_state": deliveryState})
}

func (s *Server) previewBuyerInvitation(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	preview, err := s.runtime.Buyers.Preview(token)
	if err != nil {
		writeProblem(w, http.StatusNotFound, "buyer_invitation_invalid", "This invitation has expired, or it is not valid. Ask the seller to send you a new link.")
		return
	}
	organization, ok := s.runtime.Organizations.Get(preview.OrganizationID)
	if !ok {
		writeProblem(w, http.StatusNotFound, "organization_not_found", "We could not find that seller.")
		return
	}
	versions, err := legalpublication.SettingsReader(s.runtime.PlatformSettings)()
	if err != nil {
		writeProblem(w, 503, "notices_unavailable", "We could not load the current notices. Please try again.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"legal_versions": versions, "identity_notice": buyers.IdentityNotice, "identity_notice_version": buyers.IdentityNoticeVersion, "invitation": preview, "supplier": map[string]string{"legal_name": organization.LegalName, "trading_name": organization.TradingName, "industry": organization.Industry}})
}

func (s *Server) requestBuyerInvitationOTP(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	targetType, target, err := s.runtime.Buyers.InvitationTarget(token)
	if err != nil {
		writeProblem(w, http.StatusNotFound, "buyer_invitation_invalid", "This invitation has expired, or it is not valid. Ask the seller to send you a new link.")
		return
	}
	challenge, code, err := s.runtime.Auth.RequestOTPFrom(rateLimitClient(s.clientIP(r)), target, targetType, auth.PurposeBuyerInvitation)
	if err != nil {
		writeProblem(w, http.StatusTooManyRequests, "otp_unavailable", err.Error())
		return
	}
	if err := s.runtime.Notifications.SendOTP(r.Context(), challenge.TargetValue, challenge.TargetType, code); err != nil {
		writeProblem(w, http.StatusServiceUnavailable, "otp_delivery_unavailable", "We cannot send codes right now. Please try again shortly.")
		return
	}
	s.runtime.Audit.Append(audit.Event{Action: "buyer.invitation.otp_requested", ResourceType: "otp_challenge", ResourceID: challenge.ID, Outcome: "success", RequestID: requestIDFromContext(r.Context()), Metadata: map[string]string{"target_type": targetType, "purpose": "buyer_invitation"}})
	response := map[string]any{"challenge_id": challenge.ID, "expires_at": challenge.ExpiresAt, "target_type": targetType, "message": "If the invitation contact can receive this code, a verification code has been sent."}
	if s.config.Environment == "development" {
		response["development_code"] = code
	}
	writeJSON(w, http.StatusAccepted, response)
}

func (s *Server) acceptBuyerInvitation(w http.ResponseWriter, r *http.Request) {
	// Accepting signs the person in, so it needs the same origin check as login.
	if !s.requireSameOrigin(w, r) {
		return
	}
	token := r.PathValue("token")
	targetType, target, err := s.runtime.Buyers.InvitationTarget(token)
	if err != nil {
		writeProblem(w, http.StatusNotFound, "buyer_invitation_invalid", "This invitation has expired, or it is not valid. Ask the seller to send you a new link.")
		return
	}
	var input buyerInvitationAcceptRequest
	if err := decodeJSON(w, r, &input); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	versions, err := legalpublication.SettingsReader(s.runtime.PlatformSettings)()
	if err != nil {
		writeProblem(w, 503, "notices_unavailable", "We could not load the current notices. Please try again.")
		return
	}
	if !input.ConsentsAccepted || input.TermsVersion != versions.Terms || input.PrivacyVersion != versions.Privacy || input.IdentityNoticeVersion != buyers.IdentityNoticeVersion {
		writeProblem(w, 422, "notices_required", "Read and accept the current notices before continuing. Refresh this page if they have changed.")
		return
	}
	user, session, rawSessionToken, err := s.runtime.Auth.VerifyOTPForTarget(input.ChallengeID, input.Code, input.DeviceLabel, targetType, target, auth.PurposeBuyerInvitation)
	if err != nil {
		writeProblem(w, http.StatusUnauthorized, "otp_invalid", err.Error())
		return
	}
	s.runtime.UserControl.BindUser(user.ID, user.Email, user.Phone)
	portal, err := s.runtime.Buyers.Accept(r.Context(), token, user.ID, buyers.AcceptInput{WorkspaceID: input.WorkspaceID, ConsentsAccepted: input.ConsentsAccepted, TermsVersion: input.TermsVersion, PrivacyVersion: input.PrivacyVersion, IdentityNoticeVersion: input.IdentityNoticeVersion, FullName: input.FullName, LegalName: input.LegalName, TradingName: input.TradingName, BusinessType: input.BusinessType, BusinessAddress: input.BusinessAddress, Industry: input.Industry})
	if err != nil {
		_ = s.runtime.Auth.RevokeSession(rawSessionToken)
		writeProblem(w, http.StatusUnprocessableEntity, "buyer_onboarding_failed", err.Error())
		return
	}
	if !setSessionCookies(w, s.config.Environment != "development", rawSessionToken) {
		_ = s.runtime.Auth.RevokeSession(rawSessionToken)
		writeProblem(w, http.StatusServiceUnavailable, "session_unavailable", "We could not sign you in safely. Please try again.")
		return
	}
	s.runtime.Audit.Append(audit.Event{ActorUserID: user.ID, Action: "buyer.invitation.accepted", ResourceType: "buyer_invitation", ResourceID: portal.Business.ID, Outcome: "success", RequestID: requestIDFromContext(r.Context()), Metadata: map[string]string{"authentication_level": session.AuthenticationLevel}})
	writeJSON(w, http.StatusCreated, map[string]any{"user": user, "session": session, "portal": portal})
}

func (s *Server) buyerPortal(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	portal, err := s.runtime.Buyers.ReadBusinessPortal(r.Context(), user.ID, r.URL.Query().Get("business_id"))
	if err != nil {
		if errors.Is(err, buyers.ErrPortalNotFound) {
			writeProblem(w, http.StatusNotFound, "buyer_profile_not_found", "We could not find your customer account.")
		} else {
			writeProblem(w, http.StatusServiceUnavailable, "buyer_profile_unavailable", "We could not load your customer account. Please try again.")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"portal": portal, "verification_current": buyers.VerificationCurrent(portal, time.Now())})
}

func (s *Server) refreshBuyerVerification(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok || !s.requireCSRF(w, r) {
		return
	}
	portal, err := s.runtime.Buyers.RefreshBusinessVerification(r.Context(), user.ID, r.URL.Query().Get("business_id"))
	if err != nil {
		writeProblem(w, 503, "verification_pending", "Your details are saved, but verification could not finish. Try checking again later. If this continues, contact support.")
		return
	}
	writeJSON(w, 200, map[string]any{"portal": portal, "verification_current": buyers.VerificationCurrent(portal, time.Now())})
}

func (s *Server) listBuyerBusinesses(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	items, err := s.runtime.Buyers.ListBusinessProfiles(r.Context(), user.ID)
	if err != nil {
		writeProblem(w, 503, "businesses_unavailable", "Your purchasing businesses could not be loaded.")
		return
	}
	writeJSON(w, 200, map[string]any{"businesses": items})
}

func (s *Server) distributorInvitationPipeline(w http.ResponseWriter, r *http.Request) {
	org, err := pathID(r, "organizationID")
	if err != nil {
		writeProblem(w, 400, "invalid_business", err.Error())
		return
	}
	_, user, _, ok := s.requireOrganizationAccess(w, r, org, access.PermissionReadOrganization)
	if !ok {
		return
	}
	items, err := s.runtime.Buyers.InvitationPipeline(r.Context(), user.ID, org)
	if err != nil {
		writeProblem(w, 503, "invitations_unavailable", "Your distributor invitations could not be loaded.")
		return
	}
	writeJSON(w, 200, map[string]any{"invitations": items})
}
