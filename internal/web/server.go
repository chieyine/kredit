package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"kredit/internal/access"
	"kredit/internal/config"
	"kredit/internal/db"
	"kredit/internal/idempotency"
	"kredit/internal/observability"
	"kredit/internal/organizations"
	platformlogging "kredit/internal/platform/logging"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
)

type Server struct {
	domainServices
	config       config.Config
	logger       *slog.Logger
	runtime      *Runtime
	startedAt    time.Time
	mux          *http.ServeMux
	rateMu       sync.Mutex
	rate         map[string]rateWindow
	ratePrunedAt time.Time

	securityEvents eventSampler
}

const (
	rateLimitPerMinute        = 120
	webhookRateLimitPerMinute = 3000
	// rateWindowTTL bounds how long an idle client entry stays in the rate
	// table so the map cannot grow without limit.
	rateWindowTTL = 5 * time.Minute

	// The in-process limiter above is per replica, so with N API replicas the
	// real budget is N times this one and it resets on deploy. That is fine for
	// ordinary reads. It is not fine for the routes that issue and verify
	// authentication codes, where the limit is what makes a six-digit code safe,
	// so those routes are additionally counted in PostgreSQL and share one
	// budget across every replica.
	sensitiveRateLimitPerWindow = 20
	// Many people behind one mobile network share an address, and signing in
	// takes two requests. Guessing is limited per contact and per code instead
	// (auth.ErrOTPTargetLimited), so the address limit only stops floods.
	signInRateLimitPerWindow = 200
	sensitiveRateLimitWindow = 10 * time.Minute
)

// sensitiveRateLimitRoute groups the authentication surfaces that share a
// cross-replica budget. Grouping by prefix means an attacker cannot spread the
// same attack across sibling routes to multiply their allowance.
func sensitiveRateLimitRoute(path string) string {
	switch {
	case strings.HasPrefix(path, "/api/v1/auth/"):
		return "auth"
	case strings.HasPrefix(path, "/api/v1/mfa/"):
		return "mfa"
	case strings.HasPrefix(path, "/api/v1/account-recovery/"):
		return "account-recovery"
	case strings.Contains(path, "/onboarding/contacts/"):
		return "onboarding-contact"
	case strings.HasPrefix(path, "/api/v1/buyer-invitations/") && strings.HasSuffix(path, "/otp"):
		return "buyer-invitation-otp"
	case strings.HasPrefix(path, "/api/v1/buyer-invitations/") && strings.HasSuffix(path, "/accept"):
		return "buyer-invitation-accept"
	default:
		return ""
	}
}

// maxRateWindows bounds the memory one replica spends on remembering callers.
const maxRateWindows = 50_000

type rateWindow struct {
	started time.Time
	count   int
}

func NewServer(cfg config.Config, logger *slog.Logger) *Server {
	return NewServerWithRuntime(cfg, logger, NewRuntime(cfg))
}

func NewServerWithRuntime(cfg config.Config, logger *slog.Logger, runtime *Runtime) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{config: cfg, logger: logger, runtime: runtime, startedAt: time.Now().UTC(), mux: http.NewServeMux(), rate: make(map[string]rateWindow)}
	s.registerRoutes()
	return s
}

func (s *Server) Handler() http.Handler {
	handler := http.Handler(s.mux)
	handler = s.withEnabledAdminSurfaces(handler)
	handler = s.withBodyLimit(handler)
	handler = s.withIdempotency(handler)
	handler = s.withRateLimit(handler)
	handler = s.withSecurityHeaders(handler)
	handler = s.withPanicRecovery(handler)
	handler = s.withRequestContext(handler)
	return handler
}

// adminSurface reduces an operations path to the surface it belongs to, which
// is the first path segment after /api/v1/ops/. Sub-paths and identifiers are
// deliberately collapsed so a surface is enabled or disabled as a whole.
func adminSurface(path string) string {
	rest := strings.TrimPrefix(path, "/api/v1/ops/")
	if rest == path {
		return ""
	}
	if index := strings.IndexByte(rest, '/'); index >= 0 {
		rest = rest[:index]
	}
	return rest
}

// adminSurfaceEnabled reports whether this deployment operates the given
// operations surface. An empty configuration means the surface set was never
// enumerated, which internal/config refuses for production; outside production
// it keeps development and the test suites working against the full surface.
func (s *Server) adminSurfaceEnabled(surface string) bool {
	if surface == "" {
		return true
	}
	if len(s.config.AdminSurfaces) == 0 {
		return true
	}
	for _, allowed := range s.config.AdminSurfaces {
		if allowed == "all" || allowed == surface {
			return true
		}
	}
	return false
}

// withEnabledAdminSurfaces refuses operations surfaces this deployment has not
// enabled. Every admin screen is a privileged path that has to be
// access-reviewed and audited, and a pilot needs far fewer of them than the
// product ships; enumerating the ones actually in use keeps the rest
// unreachable rather than merely unused.
//
// A disabled surface answers 404 rather than 403: a caller without a reason to
// know the surface exists is not told that it does.
func (s *Server) withEnabledAdminSurfaces(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if surface := adminSurface(r.URL.Path); !s.adminSurfaceEnabled(surface) {
			if s.logger != nil {
				s.logger.Warn("operations surface is not enabled for this deployment", "surface", surface)
			}
			writeProblem(w, http.StatusNotFound, "not_found", "the requested resource was not found")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// withIdempotency makes retries safe for every financial mutation. The
// Idempotency-Key is mandatory on those routes; allowing a caller to omit it
// would make a timeout indistinguishable from a failed money operation.
func (s *Server) withIdempotency(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Provider handlers authenticate every delivery and deduplicate by their
		// signed event identity. A caller header must not bypass that verification.
		if isWebhookPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" && requiresIdempotencyKey(r) {
			writeProblem(w, http.StatusBadRequest, "idempotency_key_required", "Idempotency-Key is required for this operation")
			return
		}
		if key == "" || r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions || s.runtime.Idempotency == nil {
			next.ServeHTTP(w, r)
			return
		}
		if r.Body == nil {
			r.Body = io.NopCloser(strings.NewReader(""))
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 3<<20+1))
		if err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", "request body could not be read")
			return
		}
		if len(body) > 3<<20 {
			writeProblem(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the 3 MiB limit")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		scope := r.Method + " " + safeRequestPath(r.URL.Path)
		if token := sessionTokenFromRequest(r); token != "" {
			if session, user, err := s.runtime.Auth.SessionFromToken(token); err == nil {
				scope += " user:" + user.ID + " session:" + session.ID + " aal:" + session.AuthenticationLevel
				freshMFA := !session.MFAVerifiedAt.IsZero() && time.Since(session.MFAVerifiedAt) <= 15*time.Minute
				scope += " mfa_fresh:" + strconv.FormatBool(freshMFA)
				if s.runtime.Database != nil {
					var authority string
					if err := s.runtime.scoped().QueryRow(db.WithTenantContext(r.Context(), user.ID, ""), `SELECT app.idempotency_authority_version($1::uuid)`, user.ID).Scan(&authority); err != nil {
						writeProblem(w, http.StatusServiceUnavailable, "authorization_unavailable", "Current permissions could not be verified")
						return
					}
					scope += " authority:" + authority
				}
				if (strings.HasPrefix(r.URL.Path, "/api/v1/ops/") || strings.HasPrefix(r.URL.Path, "/api/v1/identity/checks/")) && s.runtime.Database != nil {
					var roles string
					if err := s.runtime.scoped().QueryRow(db.WithTenantContext(r.Context(), user.ID, ""), `SELECT COALESCE(string_agg(role,',' ORDER BY role),'') FROM app.platform_role_assignments WHERE user_id=$1::uuid AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>now())`, user.ID).Scan(&roles); err != nil {
						writeProblem(w, http.StatusServiceUnavailable, "authorization_unavailable", "current permissions could not be verified")
						return
					}
					scope += " platform:" + roles
				}
				// Cached responses must not survive a membership or role change.
				parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
				for i, part := range parts {
					if part == "organizations" && i+1 < len(parts) && strings.HasPrefix(r.URL.Path, "/api/v1/organizations/") {
						if _, err := uuid.Parse(parts[i+1]); err != nil {
							writeProblem(w, http.StatusBadRequest, "invalid_organization", "Invalid business identifier")
							return
						}
						membership, membershipErr := s.runtime.readMembership(r.Context(), parts[i+1], user.ID)
						if membershipErr != nil && !errors.Is(membershipErr, organizations.ErrMembershipNotFound) {
							writeProblem(w, http.StatusServiceUnavailable, "organization_unavailable", "Business access could not be checked")
							return
						}
						if membershipErr != nil || membership.Status != "active" || membership.Role != access.RoleOwner {
							writeProblem(w, http.StatusForbidden, "organization_forbidden", "organization access could not be verified")
							return
						}

						organization, readErr := s.readOrganization(r.Context(), parts[i+1])
						if readErr != nil {
							writeProblem(w, http.StatusServiceUnavailable, "organization_unavailable", "Business access could not be checked")
							return
						}
						if organization.Status == "suspended" {
							writeProblem(w, http.StatusLocked, "organization_suspended", "Changes are blocked while this business is suspended")
							return
						}
						scope += " membership:" + membership.ID + ":" + string(membership.Role) + ":" + membership.Status
						break
					}
				}
			}
		}
		record, existing, err := s.runtime.Idempotency.Reserve(r.Context(), scope, key, idempotency.HashRequest(r.Method, r.URL.Path, body, runtimeDomainKey(s.config.TokenHashKey, s.config.SessionSigningKey, "idempotency-request")))
		if err != nil {
			if errors.Is(err, idempotency.ErrAmbiguous) {
				writeProblem(w, http.StatusConflict, "idempotency_ambiguous", "This request has conflicting prior records. Contact support with the request key before submitting it again.")
				return
			}
			if errors.Is(err, idempotency.ErrKeyReused) {
				writeProblem(w, http.StatusConflict, "idempotency_conflict", "idempotency key was reused for a different request")
				return
			}
			writeProblem(w, http.StatusServiceUnavailable, "idempotency_unavailable", "idempotency service is unavailable")
			return
		}
		if existing {
			if sessionTokenFromRequest(r) != "" {
				session, _, ok := s.requireAuth(w, r)
				if !ok {
					return
				}
				if (strings.HasPrefix(r.URL.Path, "/api/v1/ops/") || strings.Contains(r.URL.Path, "/onboarding/")) && !s.requireFreshMFA(w, session) {
					return
				}
			}
			if sessionTokenFromRequest(r) != "" && !s.requireCSRF(w, r) {
				return
			}
			// Deduplication survives session and authority changes. Response
			// disclosure does not: fetch the resource through its current read gate.
			if record.Scope != scope {
				writeProblem(w, http.StatusConflict, "idempotency_access_changed", "This request was already recorded under earlier access. Refresh the record to check its result before making another change.")
				return
			}
			if record.CompletedAt.IsZero() {
				writeProblem(w, http.StatusConflict, "idempotency_in_progress", "an identical request is already in progress")
				return
			}
			if record.Status == 0 {
				record.Status = http.StatusOK
			}
			w.Header().Set("X-Idempotent-Replay", "true")
			writeReplay(w, record.Status, record.ResponseBody)
			return
		}

		// Persist an already executed outcome even if the client disconnected.
		// This bounded bookkeeping does not authorize any new domain operation.
		complete := func(status int, body []byte) error {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			return s.runtime.Idempotency.Complete(ctx, scope, key, status, body)
		}
		recorder := newIdempotencyRecorder(w)
		// A panic below unwinds past Complete and leaves the reservation
		// permanently "in progress", so every retry of a financial write would
		// receive 409 until the outcome is resolved. Record the failure instead and
		// re-panic so the recovery middleware still renders the error.
		completed := false
		defer func() {
			if recovered := recover(); recovered != nil {
				if !completed {
					if err := complete(http.StatusInternalServerError, []byte(`{"code":"internal_error","detail":"an unexpected server error occurred"}`)); err != nil {
						s.logger.Error("idempotency failure persistence failed", "scope", scope, "error", err)
					}
				}
				panic(recovered)
			}
		}()
		next.ServeHTTP(recorder, r)
		completed = true
		status, response := recorder.status, replayableBody(recorder.Header(), recorder.body.Bytes())
		if recorder.oversized {
			status = http.StatusConflict
			response = []byte(`{"code":"response_not_replayable","detail":"This request completed, but its full response cannot be replayed. Open the record to check the result."}`)
		}
		if oneTimeCredentialResponse(r.URL.Path) && status < 400 {
			// One-time credentials are delivered once and never copied into the
			// durable response cache. A retry must not create a second credential.
			status = http.StatusConflict
			response = []byte(`{"code":"one_time_response_delivered","detail":"This request has already completed. One-time credentials cannot be replayed."}`)
		}
		if err := complete(status, response); err != nil {
			s.logger.Error("idempotency response persistence failed", "scope", scope, "error", err)
		}
	})
}

// A saved response is JSON. Anything else, such as a CSV download, is kept
// inside this envelope with the headers a browser needs to receive it again.
type savedFile struct {
	ContentType string `json:"content_type"`
	Disposition string `json:"content_disposition,omitempty"`
	Body        []byte `json:"body"`
}

type savedFileEnvelope struct {
	File *savedFile `json:"kredit_saved_file"`
}

func replayableBody(header http.Header, body []byte) []byte {
	if len(body) == 0 || strings.Contains(header.Get("Content-Type"), "json") && json.Valid(body) {
		return body
	}
	encoded, err := json.Marshal(savedFileEnvelope{File: &savedFile{ContentType: header.Get("Content-Type"), Disposition: header.Get("Content-Disposition"), Body: body}})
	if err != nil {
		return []byte(`{"code":"response_not_replayable","detail":"This request completed, but its response cannot be replayed. Open the record to check the result."}`)
	}
	return encoded
}

func writeReplay(w http.ResponseWriter, status int, body []byte) {
	if len(body) == 0 {
		w.WriteHeader(status)
		return
	}
	contentType := "application/json"
	if bytes.Contains(body, []byte(`"kredit_saved_file"`)) {
		var envelope savedFileEnvelope
		if json.Unmarshal(body, &envelope) == nil && envelope.File != nil {
			contentType, body = envelope.File.ContentType, envelope.File.Body
			if envelope.File.Disposition != "" {
				w.Header().Set("Content-Disposition", envelope.File.Disposition)
			}
		}
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func oneTimeCredentialResponse(path string) bool {
	return (strings.HasPrefix(path, "/api/v1/buyer-invitations/") && (strings.HasSuffix(path, "/accept") || strings.HasSuffix(path, "/otp"))) || strings.HasPrefix(path, "/api/v1/auth/") || strings.HasPrefix(path, "/api/v1/mfa/") ||
		strings.Contains(path, "/recovery-codes/") ||
		(strings.HasPrefix(path, "/api/v1/account-recovery/") && strings.HasSuffix(path, "/complete"))
}

func isWebhookPath(path string) bool {
	return strings.HasPrefix(path, "/api/v1/webhooks/") || strings.HasPrefix(path, "/webhooks/")
}

func requiresIdempotencyKey(r *http.Request) bool {
	if r == nil || (r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch && r.Method != http.MethodDelete) {
		return false
	}
	path := r.URL.Path
	if isWebhookPath(path) {
		return false
	}
	if path == "/api/v1/ops/business-policies/preview" || path == "/api/v1/ops/commands/preview" {
		return false
	}
	if path == "/api/v1/organizations" || strings.HasSuffix(path, "/credit-requests") || strings.HasSuffix(path, "/buyer-invitations") {
		return true
	}
	for _, suffix := range []string{
		"/credit-requests/", "/payments", "/reverse", "/collection", "/retry", "/reconcile", "/disputes", "/decide", "/write-off", "/drawdowns", "/activate", "/suspend", "/resume", "/exports", "/trade-lines",
		// These routes mutate financial state or create durable authority and
		// therefore must be safe to replay after a client timeout.
		"/bank-authorization/", "/accept", "/release", "/receipt", "/adjust", "/settlement", "/mandates", "/confirm", "/send", "/evidence", "/schedule", "/documents", "/payment-claims",
		"/onboarding/", "/notification-preferences", "/recovery-codes", "/account-recovery/", "/privacy-requests", "/support-cases", "/product-feedback",
		"/ops/seller-settlements/", "/identity/checks/", "/ops/billing-review/", "/ops/message-submissions/", "/ops/verification-requests/", "/ops/mandate-authorizations/",
		"/credit-notes/", "/dsa", "/consumer-bank", "/consumer-sales", "/consumer-settings", "/purchases", "/fee-operations/", "/fee-authorizations", "/repayment-customer", "/ops/financial-reconciliation/", "/ops/commands", "/ops/business-policies", "/ops/admin-changes", "/ops/review-assignments", "/buyer/amendments/", "/ops/cases/", "/ops/team/",
		"/ops/platform-settings", "/ops/governance", "/ops/solo-owner/", "/ops/ownership/", "/ops/website/", "/ops/customer-registrations/",
		"/relationships/consents", "/distributor-imports", "/verification/refresh", "/history/corrections",
	} {
		if strings.Contains(path, suffix) {
			return true
		}
	}
	return false
}

type idempotencyRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	body        bytes.Buffer
	oversized   bool
}

func newIdempotencyRecorder(writer http.ResponseWriter) *idempotencyRecorder {
	return &idempotencyRecorder{ResponseWriter: writer, status: http.StatusOK}
}

func (r *idempotencyRecorder) WriteHeader(status int) {
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *idempotencyRecorder) Write(body []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	if !r.oversized {
		if len(body) > 4<<20-r.body.Len() {
			r.oversized = true
			r.body.Reset()
		} else {
			_, _ = r.body.Write(body)
		}
	}
	return r.ResponseWriter.Write(body)
}

func (s *Server) registerRoutes() {
	for _, prefix := range []string{"", "/api/v1"} {
		s.mux.HandleFunc(prefix+"/healthz", s.health)
		s.mux.HandleFunc(prefix+"/health", s.health)
		s.mux.HandleFunc(prefix+"/readyz", s.ready)
		s.mux.HandleFunc(prefix+"/meta", s.meta)
	}
	s.mux.HandleFunc("POST /api/v1/auth/otp/challenges", s.requestOTP)
	s.mux.HandleFunc("POST /api/v1/auth/otp/verify", s.verifyOTP)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.logout)
	s.mux.HandleFunc("GET /api/v1/secure-link", s.resolveSecureLink)
	s.mux.HandleFunc("GET /api/v1/me", s.me)
	s.mux.HandleFunc("POST /api/v1/me/product-feedback", s.submitProductFeedback)
	s.mux.HandleFunc("POST /api/v1/mfa/totp/enroll", s.enrollTOTP)
	s.mux.HandleFunc("POST /api/v1/mfa/totp/verify", s.verifyTOTP)
	s.mux.HandleFunc("POST /api/v1/me/recovery-codes/regenerate", s.regenerateRecoveryCodes)
	s.mux.HandleFunc("POST /api/v1/account-recovery/requests", s.requestAccountRecovery)
	s.mux.HandleFunc("POST /api/v1/account-recovery/requests/{requestID}/evidence", s.addAccountRecoveryEvidence)
	s.mux.HandleFunc("POST /api/v1/account-recovery/requests/{requestID}/complete", s.completeAccountRecovery)
	s.mux.HandleFunc("POST /api/v1/me/account-recovery/{requestID}/cancel", s.cancelAccountRecovery)
	s.mux.HandleFunc("GET /api/v1/ops/account-recovery", s.listRecoveryReviews)
	s.mux.HandleFunc("POST /api/v1/ops/account-recovery/{requestID}/review", s.reviewAccountRecovery)
	s.mux.HandleFunc("GET /api/v1/me/notification-preferences", s.getNotificationPreferences)
	s.mux.HandleFunc("PUT /api/v1/me/notification-preferences", s.updateNotificationPreferences)
	s.mux.HandleFunc("GET /api/v1/me/privacy-requests", s.listMyPrivacyRequests)
	s.mux.HandleFunc("POST /api/v1/me/privacy-requests", s.createPrivacyRequest)
	s.mux.HandleFunc("GET /api/v1/me/privacy-requests/{requestID}/export", s.downloadPrivacyExport)
	s.mux.HandleFunc("GET /api/v1/ops/privacy-requests", s.listPrivacyReviews)
	s.mux.HandleFunc("POST /api/v1/ops/privacy-requests/{requestID}/decide", s.decidePrivacyRequest)
	s.mux.HandleFunc("POST /api/v1/ops/privacy-requests/{requestID}/complete", s.completePrivacyRequest)
	s.mux.HandleFunc("GET /api/v1/organizations", s.listOrganizations)
	s.mux.HandleFunc("POST /api/v1/organizations", s.createOrganization)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}", s.getOrganization)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/audit-events", s.listAuditEvents)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/onboarding", s.getSupplierOnboarding)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/onboarding/contacts/challenges", s.requestOnboardingContactOTP)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/onboarding/contacts/verify", s.verifyOnboardingContact)
	s.mux.HandleFunc("PATCH /api/v1/organizations/{organizationID}/onboarding/representative", s.updateSupplierRepresentative)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/onboarding/kyb", s.submitSupplierKYB)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/onboarding/kyb/reconcile", s.reconcileSupplierKYB)
	s.mux.HandleFunc("PUT /api/v1/organizations/{organizationID}/onboarding/settlement", s.updateSupplierSettlement)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/onboarding/settlement/banks", s.supplierSettlementBanks)
	s.mux.HandleFunc("PUT /api/v1/organizations/{organizationID}/onboarding/billing", s.updateSupplierBilling)
	s.mux.HandleFunc("PUT /api/v1/organizations/{organizationID}/onboarding/credit-policy", s.updateSupplierCreditPolicy)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/onboarding/consents", s.acceptSupplierConsents)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/documents", s.uploadDocument)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/documents/upload-slot", s.createDocumentUploadSlot)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/documents/{documentID}/complete", s.completeDocumentUpload)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/documents/{documentID}/download", s.documentDownload)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/support-cases", s.openSupportCase)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/support-cases", s.listSupportCases)
	s.mux.HandleFunc("PATCH /api/v1/organizations/{organizationID}/support-cases/{caseID}", s.transitionSupportCase)
	s.mux.HandleFunc("POST /api/v1/buyer/relationships/consents", s.recordBuyerConsent)
	s.mux.HandleFunc("GET /api/v1/buyer/relationships/consents", s.listBuyerConsents)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/buyer-invitations", s.createBuyerInvitation)
	s.mux.HandleFunc("GET /api/v1/buyer-invitations/{token}", s.previewBuyerInvitation)
	s.mux.HandleFunc("POST /api/v1/buyer-invitations/{token}/otp", s.requestBuyerInvitationOTP)
	s.mux.HandleFunc("POST /api/v1/buyer-invitations/{token}/accept", s.acceptBuyerInvitation)
	s.mux.HandleFunc("POST /api/v1/buyer/disputes/{disputeID}/documents", s.uploadDisputeDocument)
	s.mux.HandleFunc("GET /api/v1/buyer/disputes/{disputeID}/documents/{documentID}", s.disputeDocument)
	s.mux.HandleFunc("GET /api/v1/buyer/disputes/{disputeID}/documents/{documentID}/download", s.disputeDocument)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/disputes/{disputeID}/documents", s.uploadDisputeDocument)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/disputes/{disputeID}/documents/{documentID}", s.disputeDocument)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/disputes/{disputeID}/documents/{documentID}/download", s.disputeDocument)
	s.mux.HandleFunc("GET /api/v1/ops/disputes/{disputeID}/documents/{documentID}", s.disputeDocument)
	s.mux.HandleFunc("GET /api/v1/ops/disputes/{disputeID}/documents/{documentID}/download", s.disputeDocument)
	s.mux.HandleFunc("GET /api/v1/buyer/credit-requests/{requestID}/invoice", s.buyerInvoice)
	s.mux.HandleFunc("GET /api/v1/buyer/me", s.buyerPortal)
	s.mux.HandleFunc("GET /api/v1/buyer/businesses", s.listBuyerBusinesses)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/distributor-invitations", s.distributorInvitationPipeline)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/distributor-imports", s.distributorImports)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/distributor-imports", s.distributorImports)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/distributor-imports/{batchID}", s.distributorImports)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/distributor-imports/{batchID}", s.distributorImports)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/distributor-imports/{batchID}/rows/{rowNumber}", s.distributorImports)
	s.mux.HandleFunc("POST /api/v1/buyer/me/verification/refresh", s.refreshBuyerVerification)
	s.mux.HandleFunc("GET /api/v1/buyer/credit-requests", s.listBuyerCreditRequests)
	s.mux.HandleFunc("GET /api/v1/buyer/mandates", s.listBuyerMandates)
	s.mux.HandleFunc("GET /api/v1/buyer/bank-authorization/{reference}", s.buyerBankEnrollment)
	s.mux.HandleFunc("POST /api/v1/buyer/bank-authorization/{reference}", s.buyerBankEnrollment)
	s.mux.HandleFunc("POST /api/v1/buyer/mandates/{mandateID}/cancel", s.cancelBuyerMandate)
	s.mux.HandleFunc("POST /api/v1/buyer/mandates/{mandateID}/restore", s.restoreBuyerMandate)
	s.mux.HandleFunc("POST /api/v1/buyer/mandates/{mandateID}/refresh", s.refreshBuyerMandate)
	s.mux.HandleFunc("GET /api/v1/buyer/trade-lines", s.listBuyerTradeLines)
	s.mux.HandleFunc("GET /api/v1/buyer/trade-lines/{lineID}/statement", s.buyerTradeLineStatement)
	s.mux.HandleFunc("GET /api/v1/buyer/trade-lines/{lineID}/drawdowns/{drawdownID}/agreement-document", s.getBuyerDrawdownAgreementDocument)
	s.mux.HandleFunc("POST /api/v1/buyer/trade-lines/{lineID}/drawdowns/{drawdownID}/cancel", s.cancelBuyerDrawdown)
	s.mux.HandleFunc("GET /api/v1/buyer/disputes", s.listBuyerDisputes)
	s.mux.HandleFunc("GET /api/v1/buyer/disputes/{disputeID}", s.getBuyerDispute)
	s.mux.HandleFunc("POST /api/v1/buyer/disputes/{disputeID}/evidence", s.addBuyerDisputeEvidence)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-terms/preview", s.previewCreditTerms)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests", s.createCreditRequest)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/credit-requests", s.listCreditRequests)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/payments", s.listOrganizationPayments)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/collections", s.listOrganizationCollections)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/overdue", s.listOrganizationOverdue)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/due", s.listOrganizationDue)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/customers", s.listOrganizationCustomers)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}", s.getCreditRequest)
	s.mux.HandleFunc("PATCH /api/v1/organizations/{organizationID}/credit-requests/{requestID}", s.updateDraftCreditRequest)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/send", s.sendCreditRequest)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/cancel", s.cancelCreditRequest)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/release", s.releaseCreditRequest)
	s.mux.HandleFunc("GET /api/v1/buyer/credit-requests/{requestID}", s.getBuyerCreditRequest)
	s.mux.HandleFunc("GET /api/v1/buyer/credit-requests/{requestID}/agreement", s.getBuyerAgreement)
	s.mux.HandleFunc("POST /api/v1/buyer/credit-requests/{requestID}/mandate", s.authorizeCreditMandate)
	s.mux.HandleFunc("POST /api/v1/buyer/credit-requests/{requestID}/accept", s.acceptCreditRequest)
	s.mux.HandleFunc("POST /api/v1/buyer/credit-requests/{requestID}/decline", s.declineCreditRequest)
	s.mux.HandleFunc("POST /api/v1/buyer/credit-requests/{requestID}/receipt", s.recordCreditReceipt)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/payments", s.recordPayment)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}/payments", s.listPayments)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}/reconciliation", s.reconcilePayments)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/reconciliation/rebuild", s.rebuildPaymentBalance)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}/agreement-document", s.getSupplierAgreementDocument)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/payments/{paymentID}/reverse", s.reversePayment)
	s.mux.HandleFunc("GET /api/v1/buyer/credit-requests/{requestID}/payments", s.listBuyerPayments)
	s.mux.HandleFunc("GET /api/v1/buyer/credit-requests/{requestID}/agreement-document", s.getBuyerAgreementDocument)
	s.mux.HandleFunc("GET /api/v1/buyer/obligations/{obligationID}", s.getBuyerObligation)
	s.mux.HandleFunc("POST /api/v1/buyer/credit-requests/{requestID}/payment-claims", s.createBuyerPaymentClaim)
	s.mux.HandleFunc("GET /api/v1/buyer/payment-claims", s.listBuyerPaymentClaims)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}/payment-claims", s.listPaymentClaims)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/payment-claims", s.listOrganizationPaymentClaims)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/payment-claims/{claimID}/decide", s.decidePaymentClaim)
	s.mux.HandleFunc("GET /api/v1/public/receipts/{token}", s.publicReceipt)
	s.mux.HandleFunc("POST /api/v1/buyer/credit-requests/{requestID}/payment-link", s.createPaymentLink)
	s.mux.HandleFunc("POST /api/v1/buyer/credit-requests/{requestID}/pay", s.startBuyerVoluntaryPayment)
	s.mux.HandleFunc("GET /api/v1/public/payment-intents/{token}", s.publicPaymentIntent)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}/schedule", s.getSchedule)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/schedule", s.createSchedule)
	s.mux.HandleFunc("GET /api/v1/buyer/credit-requests/{requestID}/schedule", s.getBuyerSchedule)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/trade-lines", s.createTradeLine)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/trade-lines", s.listTradeLines)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/trade-lines/{lineID}", s.getTradeLine)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/trade-lines/{lineID}/drawdowns/{drawdownID}/agreement-document", s.getSupplierDrawdownAgreementDocument)
	s.mux.HandleFunc("PATCH /api/v1/organizations/{organizationID}/trade-lines/{lineID}", s.reduceTradeLineLimit)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/trade-lines/{lineID}/drawdowns", s.reserveDrawdown)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/trade-lines/{lineID}/drawdowns/{drawdownID}/release", s.releaseDrawdown)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/trade-lines/{lineID}/drawdowns/{drawdownID}/cancel", s.cancelDrawdown)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/trade-lines/{lineID}/suspend", s.suspendTradeLine)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/trade-lines/{lineID}/resume", s.resumeTradeLine)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/trade-lines/{lineID}/statement", s.tradeLineStatement)
	s.mux.HandleFunc("POST /api/v1/buyer/trade-lines/{lineID}/drawdowns/{drawdownID}/confirm", s.confirmDrawdown)
	s.mux.HandleFunc("POST /api/v1/buyer/trade-lines/{lineID}/drawdowns/{drawdownID}/receipt", s.receiptDrawdown)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}/collection/eligibility", s.collectionEligibility)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/collection", s.startCollection)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}/collections", s.listCollections)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/collections/{attemptID}/retry", s.retryCollection)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/collections/{attemptID}/reconcile", s.reconcileCollection)
	s.mux.HandleFunc("POST /api/v1/webhooks/collection/{provider}", s.collectionWebhook)
	s.mux.HandleFunc("POST /api/v1/webhooks/paystack/{account}", s.paystackWebhook)
	s.mux.HandleFunc("POST /api/v1/webhooks/bank/{account}", s.nativeBankWebhook)
	s.mux.HandleFunc("POST /api/v1/buyer/schedule-items/{itemID}/collection-notice/acknowledge", s.acknowledgeCollectionNotice)
	s.mux.HandleFunc("POST /webhooks/mono", s.monoWebhook)
	s.mux.HandleFunc("POST /api/v1/webhooks/mono", s.monoWebhook)
	s.mux.HandleFunc("POST /api/v1/buyer/businesses/{businessID}/repayment-customer", s.createRepaymentCustomer)
	s.mux.HandleFunc("GET /api/v1/identity/checks/{provider}/{caseID}/document", s.nativeIdentityDocument)
	s.mux.HandleFunc("POST /api/v1/identity/checks/{provider}/{caseID}/document", s.nativeIdentityDocument)
	s.mux.HandleFunc("GET /api/v1/identity/checks", s.listNativeIdentity)
	s.mux.HandleFunc("POST /api/v1/identity/checks/{provider}/{caseID}", s.actNativeIdentity)
	s.mux.HandleFunc("GET /api/v1/dsa", s.dsa)
	s.mux.HandleFunc("POST /api/v1/dsa", s.dsa)
	s.mux.HandleFunc("GET /api/v1/dsa/code/{code}", s.dsa)
	s.mux.HandleFunc("GET /api/v1/ops/dsa", s.dsa)
	s.mux.HandleFunc("POST /api/v1/ops/dsa", s.dsa)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/dsa", s.dsa)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/consumer-bank", s.consumerSales)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/consumer-sales/summary", s.consumerSummary)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/consumer-sales", s.consumerSales)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/consumer-sales", s.consumerSales)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/consumer-sales/{saleID}", s.consumerSales)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/consumer-sales/{saleID}", s.consumerSales)
	s.mux.HandleFunc("GET /api/v1/buyer/purchases/{saleID}", s.consumerSales)
	s.mux.HandleFunc("POST /api/v1/buyer/purchases/{saleID}", s.consumerSales)
	s.mux.HandleFunc("GET /api/v1/ops/consumer-sales/{saleID}", s.consumerSales)
	s.mux.HandleFunc("POST /api/v1/ops/consumer-sales/{saleID}", s.consumerSales)
	s.mux.HandleFunc("GET /api/v1/ops/organizations/{organizationID}/consumer-settings", s.consumerSales)
	s.mux.HandleFunc("POST /api/v1/ops/organizations/{organizationID}/consumer-settings", s.consumerSales)
	s.mux.HandleFunc("GET /api/v1/buyer/purchases", s.consumerSales)
	s.mux.HandleFunc("GET /api/v1/ops/consumer-sales", s.consumerSales)
	s.mux.HandleFunc("GET /api/v1/ops/seller-settlements", s.sellerSettlements)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/seller-settlements", s.sellerSettlements)
	s.mux.HandleFunc("POST /api/v1/ops/seller-settlements/{organizationID}/{attemptID}", s.recordSellerSettlement)
	s.mux.HandleFunc("GET /api/v1/ops/verification-requests", s.listVerificationRequests)
	s.mux.HandleFunc("POST /api/v1/ops/verification-requests/{attemptID}", s.resolveVerificationRequest)
	s.mux.HandleFunc("GET /api/v1/ops/mandate-authorizations", s.listMandateAuthorizations)
	s.mux.HandleFunc("POST /api/v1/ops/mandate-authorizations/{attemptID}", s.resolveMandateAuthorization)
	s.mux.HandleFunc("GET /api/v1/ops/customer-registrations", s.listCustomerRegistrations)
	s.mux.HandleFunc("POST /api/v1/ops/customer-registrations/{attemptID}", s.resolveCustomerRegistration)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/disputes", s.openDispute)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/disputes", s.listDisputes)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/disputes/{disputeID}", s.getDispute)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/disputes/{disputeID}/evidence", s.addDisputeEvidence)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/disputes/{disputeID}/decide", s.decideDispute)
	s.mux.HandleFunc("POST /api/v1/buyer/credit-requests/{requestID}/disputes", s.openBuyerDispute)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/write-off", s.writeOffObligation)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/operations", s.listOperationActions)
	s.mux.HandleFunc("POST /api/v1/webhooks/messaging/whatsapp", s.whatsappWebhook)
	s.mux.HandleFunc("GET /api/v1/webhooks/meta", s.metaWebhook)
	s.mux.HandleFunc("POST /api/v1/webhooks/meta", s.metaWebhook)
	s.mux.HandleFunc("POST /api/v1/webhooks/notifications/{channel}", s.notificationDeliveryReceipt)
	s.mux.HandleFunc("GET /api/v1/me/notifications", s.myNotifications)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/reports/receivables", s.reportReceivables)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/provider-status", s.providerStatus)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/readiness", s.readinessStatus)
	s.mux.HandleFunc("GET /api/v1/ops/metrics", s.metricsStatus)
	s.mux.HandleFunc("GET /api/v1/ops/metrics/prometheus", s.metricsPrometheus)
	s.mux.HandleFunc("GET /api/v1/pricing", s.publicPricing)
	s.mux.HandleFunc("POST /api/v1/ops/business-policies/preview", s.previewBusinessPolicy)
	s.mux.HandleFunc("GET /api/v1/ops/change-context", s.adminChangeContext)
	s.mux.HandleFunc("GET /api/v1/ops/attention/details", s.adminAttentionDetails)
	s.mux.HandleFunc("GET /api/v1/ops/attention", s.adminAttention)
	s.mux.HandleFunc("GET /api/v1/platform/capabilities", s.platformCapabilities)
	s.mux.HandleFunc("GET /api/v1/ops/setup", s.ownerSetup)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/fee-invoices", s.feeInvoices)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/fee-authorizations", s.feeAuthorizations)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/fee-authorizations", s.feeAuthorizations)
	s.mux.HandleFunc("GET /api/v1/ops/fee-authorizations/{organizationID}", s.feeAuthorizations)
	s.mux.HandleFunc("POST /api/v1/ops/fee-authorizations/{organizationID}", s.feeAuthorizations)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/fee-operations", s.feeOperations)
	s.mux.HandleFunc("GET /api/v1/ops/fee-operations/{organizationID}", s.feeOperations)
	s.mux.HandleFunc("POST /api/v1/ops/fee-operations/{organizationID}", s.feeOperations)
	s.mux.HandleFunc("GET /api/v1/ops/billing-review", s.listBillingReview)
	s.mux.HandleFunc("POST /api/v1/ops/billing-review/{organizationID}", s.approveInvoiceBilling)
	s.mux.HandleFunc("GET /api/v1/ops/fee-invoices/{organizationID}", s.adminFeeInvoices)
	s.mux.HandleFunc("POST /api/v1/ops/fee-invoices/{organizationID}/{invoiceID}/receipts", s.recordFeeInvoiceReceipt)
	s.mux.HandleFunc("GET /api/v1/ops/settlement-review", s.listSettlementReview)
	s.mux.HandleFunc("POST /api/v1/ops/settlement-review/{organizationID}", s.reviewSettlementDestination)
	s.mux.HandleFunc("POST /api/v1/ops/settlement-registrations/{organizationID}/{registrationID}/retry", s.permitSettlementRegistrationRetry)
	s.mux.HandleFunc("GET /api/v1/ops/platform-settings", s.listPlatformSettings)
	s.mux.HandleFunc("POST /api/v1/ops/platform-settings", s.updatePlatformSetting)
	s.mux.HandleFunc("GET /api/v1/ops/platform-settings/history", s.platformSettingsHistory)
	s.mux.HandleFunc("GET /api/v1/ops/governance", s.getPlatformGovernance)
	s.mux.HandleFunc("POST /api/v1/ops/governance", s.setPlatformGovernance)
	s.mux.HandleFunc("POST /api/v1/ops/solo-owner/approve", s.soloOwnerApprove)
	s.mux.HandleFunc("POST /api/v1/ops/ownership/transfer", s.transferOwnership)
	s.mux.HandleFunc("GET /api/v1/website-guides", s.publishedGuides)
	s.mux.HandleFunc("GET /api/v1/website/{page}", s.websiteContent)
	s.mux.HandleFunc("GET /api/v1/ops/website/{page}", s.websiteContent)
	s.mux.HandleFunc("POST /api/v1/ops/website/{page}", s.changeWebsiteContent)
	s.mux.HandleFunc("GET /api/v1/ops/capabilities", s.adminCapabilities)
	s.mux.HandleFunc("GET /api/v1/ops/approval-inbox", s.adminInbox)
	s.mux.HandleFunc("POST /api/v1/ops/review-assignments", s.assignAdminReview)
	s.mux.HandleFunc("GET /api/v1/ops/admin-changes", s.adminChanges)
	s.mux.HandleFunc("POST /api/v1/ops/admin-changes", s.proposeAdminChange)
	s.mux.HandleFunc("POST /api/v1/ops/admin-changes/{changeID}/decision", s.decideAdminChange)
	s.mux.HandleFunc("GET /api/v1/ops/change-history", s.adminHistory)
	s.mux.HandleFunc("GET /api/v1/buyer/amendments", s.buyerChanges)
	s.mux.HandleFunc("POST /api/v1/buyer/amendments/{changeID}/decision", s.decideBuyerChange)
	s.mux.HandleFunc("GET /api/v1/ops/business-policies", s.businessPolicies)
	s.mux.HandleFunc("POST /api/v1/ops/business-policies", s.proposeBusinessPolicy)
	s.mux.HandleFunc("POST /api/v1/ops/business-policies/{changeID}/decision", s.decideBusinessPolicy)
	s.mux.HandleFunc("GET /api/v1/ops/financial-reconciliation", s.financialReviews)
	s.mux.HandleFunc("POST /api/v1/ops/financial-reconciliation/{caseID}/decision", s.decideFinancialReview)
	s.mux.HandleFunc("GET /api/v1/ops/overview", s.operationsOverview)
	s.mux.HandleFunc("GET /api/v1/ops/analytics/scorecard", s.operationsAnalyticsScorecard)
	s.mux.HandleFunc("GET /api/v1/ops/jobs", s.operationsJobs)
	s.mux.HandleFunc("GET /api/v1/ops/provider-events", s.operationsProviderEvents)
	s.mux.HandleFunc("POST /api/v1/ops/commands/preview", s.previewOperationsCommand)
	s.mux.HandleFunc("POST /api/v1/ops/commands", s.executeOperationsCommand)
	s.mux.HandleFunc("GET /api/v1/ops/diagnostics", s.operationsDiagnostics)
	s.mux.HandleFunc("GET /api/v1/ops/provider-work", s.providerWork)
	s.mux.HandleFunc("GET /api/v1/ops/message-submissions", s.listMessageSubmissions)
	s.mux.HandleFunc("POST /api/v1/ops/message-submissions/{submissionID}/resolve", s.resolveMessageSubmission)
	s.mux.HandleFunc("GET /api/v1/ops/search", s.operationsSearch)
	s.mux.HandleFunc("GET /api/v1/ops/users", s.operationsUsers)
	s.mux.HandleFunc("GET /api/v1/ops/organizations", s.operationsOrganizations)
	s.mux.HandleFunc("GET /api/v1/ops/money", s.operationsMoney)
	s.mux.HandleFunc("GET /api/v1/ops/cases", s.operationsCases)
	s.mux.HandleFunc("PATCH /api/v1/ops/cases/{caseID}", s.transitionOperationsCase)
	s.mux.HandleFunc("GET /api/v1/ops/disputes", s.operationsDisputes)
	s.mux.HandleFunc("POST /api/v1/ops/disputes/{disputeID}/decide", s.decideOperationsDispute)
	s.mux.HandleFunc("GET /api/v1/ops/team", s.operationsTeam)
	s.mux.HandleFunc("POST /api/v1/ops/team/{userID}/roles", s.grantOperationsRole)
	s.mux.HandleFunc("DELETE /api/v1/ops/team/roles/{assignmentID}", s.revokeOperationsRole)
	s.mux.HandleFunc("GET /api/v1/ops/audit", s.operationsAudit)
	s.mux.HandleFunc("GET /api/v1/ops/cases/{caseID}", s.operationsCase)
	s.mux.HandleFunc("GET /api/v1/ops/disputes/{disputeID}", s.operationsDispute)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/reports/ageing", s.reportAgeing)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/reports/fees", s.reportFees)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/reports/exports", s.exportReceivables)
	s.mux.HandleFunc("GET /api/v1/buyer/history", s.buyerHistory)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/customers/{buyerUserID}/history", s.supplierCustomerHistory)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/customers/{buyerUserID}/statement", s.supplierCustomerStatement)
	s.mux.HandleFunc("POST /api/v1/buyer/history/corrections", s.openCorrection)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/corrections", s.listCorrections)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/corrections/{correctionID}/decide", s.decideCorrection)
	s.mux.HandleFunc("GET /api/v1/organizations/{organizationID}/credit-requests/{requestID}/deliveries", s.orderDeliveries)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/line-items", s.createLineItems)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/shipments", s.createShipment)
	s.mux.HandleFunc("POST /api/v1/buyer/credit-requests/{requestID}/shipments/{shipmentID}/receipt", s.recordReceipt)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-requests/{requestID}/credit-notes", s.createCreditNote)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/credit-notes/{noteID}/approve", s.approveCreditNote)
	s.mux.HandleFunc("POST /api/v1/organizations/{organizationID}/erp/reconcile", s.erpReconcile)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "kredit-api", "version": s.config.Version})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if len(s.runtime.ProviderFailures) > 0 {
		// Configured adapters that failed construction cannot serve traffic.
		// Keep provider diagnostics private; operations has the detailed status.
		writeProblem(w, http.StatusServiceUnavailable, "provider_initialization_failed", "A configured service could not be initialized.")
		return
	}
	if s.config.Environment == "production" || s.config.Environment == "staging" {
		if s.runtime.Database == nil {
			writeProblem(w, http.StatusServiceUnavailable, "database_unavailable", "database connection is not configured")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := s.runtime.Database.Ping(ctx); err != nil {
			writeProblem(w, http.StatusServiceUnavailable, "database_unavailable", "database health check failed")
			return
		}
		if err := s.runtime.Database.CheckSchema(ctx); err != nil {
			writeProblem(w, http.StatusServiceUnavailable, "database_schema_unavailable", "database migrations are incomplete")
			return
		}
		if err := s.runtime.Database.CheckPersistenceContract(ctx); err != nil {
			writeProblem(w, http.StatusServiceUnavailable, "persistence_contract_incomplete", "database persistence contract is incomplete")
			return
		}
		if !s.runtime.DurableDomainReady() {
			writeProblem(w, http.StatusServiceUnavailable, "durable_repositories_unavailable", "durable domain repositories are not fully wired")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "kredit-api", "version": s.config.Version})
}

func (s *Server) meta(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"service":     "kredit-api",
		"version":     s.config.Version,
		"environment": s.config.Environment,
		"timezone":    s.config.Timezone,
		"currency":    s.config.Currency,
		"money_unit":  s.config.MoneyUnit,
	})
}

func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Permitted-Cross-Domain-Policies", "none")
		w.Header().Set("X-DNS-Prefetch-Control", "off")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		if s.config.Environment != "development" {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withBodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (strings.HasPrefix(r.URL.Path, "/api/") || isWebhookPath(r.URL.Path)) && r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, 3<<20)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withPanicRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				s.logger.Error("http panic recovered", "request_id", requestIDFromContext(r.Context()), "panic", platformlogging.Redact(fmt.Sprint(recovered)))
				writeProblem(w, http.StatusInternalServerError, "internal_error", "an unexpected server error occurred")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/api/v1/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		key, limit := rateLimitClient(s.clientIP(r)), rateLimitPerMinute
		if isWebhookPath(r.URL.Path) {
			// Providers send bursts from few addresses, and a refused event delays
			// a payment. Every event must still carry a valid signature.
			key, limit = "webhook\x00"+key, webhookRateLimitPerMinute
		}
		now := time.Now()
		s.rateMu.Lock()
		s.pruneRateWindows(now)
		window, known := s.rate[key]
		if !known && len(s.rate) >= maxRateWindows {
			s.dropRateWindows(now)
		}
		if window.started.IsZero() || now.Sub(window.started) >= time.Minute {
			window = rateWindow{started: now}
		}
		window.count++
		s.rate[key] = window
		s.rateMu.Unlock()
		if window.count > limit {
			w.Header().Set("Retry-After", "60")
			writeProblem(w, http.StatusTooManyRequests, "rate_limited", "too many requests")
			return
		}
		if !s.withinSharedAuthenticationBudget(w, r, key) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// withinSharedAuthenticationBudget enforces the cross-replica limit for
// authentication routes. It fails closed: if the shared counter cannot be
// reached, the request is refused rather than admitted without a limit, because
// the limit is the control that makes these routes safe.
func (s *Server) withinSharedAuthenticationBudget(w http.ResponseWriter, r *http.Request, client string) bool {
	route := sensitiveRateLimitRoute(r.URL.Path)
	if route == "" || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	if s.runtime == nil || s.runtime.Database == nil || s.runtime.Database.Raw() == nil {
		// No shared store is configured, which is the development default. The
		// per-process limiter above already applied.
		return true
	}
	digest := hmac.New(sha256.New, []byte(runtimeDomainKey(s.config.OTPHMACKey, s.config.TokenHashKey, "shared-rate-limit")))
	_, _ = digest.Write([]byte(route + "\x00" + client))
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	var attempts int
	if err := s.runtime.Database.Raw().QueryRow(ctx,
		`SELECT app.record_rate_limit_attempt($1, $2)`,
		digest.Sum(nil), sensitiveRateLimitWindow).Scan(&attempts); err != nil {
		s.logger.Error("shared authentication rate limit unavailable", "route", route, "error", err)
		w.Header().Set("Retry-After", "60")
		writeProblem(w, http.StatusServiceUnavailable, "rate_limit_unavailable", "verification is temporarily unavailable; please retry")
		return false
	}
	limit := sensitiveRateLimitPerWindow
	if route == "auth" || route == "buyer-invitation-accept" {
		limit = signInRateLimitPerWindow
	}
	if attempts > limit {
		s.recordSecurityEvent(r, "auth.rate_limited", "rate_limit", "denied", "warning")
		w.Header().Set("Retry-After", fmt.Sprint(int(sensitiveRateLimitWindow.Seconds())))
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "too many verification attempts; please wait before trying again")
		return false
	}
	return true
}

// rateLimitClient counts a whole IPv6 network as one caller, because one
// connection can use any address in it.
func rateLimitClient(address string) string {
	parsed := net.ParseIP(address)
	if parsed == nil || parsed.To4() != nil {
		return address
	}
	return parsed.Mask(net.CIDRMask(64, 128)).String()
}

// dropRateWindows makes room when more callers are active than are worth
// remembering. Finished windows go first, then the callers with least use, so
// one that is over its limit is not forgotten by a flood of new addresses.
func (s *Server) dropRateWindows(now time.Time) {
	for key, window := range s.rate {
		if now.Sub(window.started) >= time.Minute {
			delete(s.rate, key)
		}
	}
	for threshold := 1; len(s.rate) > maxRateWindows*3/4; threshold *= 8 {
		for key, window := range s.rate {
			if window.count <= threshold {
				delete(s.rate, key)
				if len(s.rate) <= maxRateWindows*3/4 {
					break
				}
			}
		}
	}
}

func (s *Server) pruneRateWindows(now time.Time) {
	if now.Sub(s.ratePrunedAt) < time.Minute {
		return
	}
	s.ratePrunedAt = now
	for key, window := range s.rate {
		if now.Sub(window.started) >= rateWindowTTL {
			delete(s.rate, key)
		}
	}
}

// clientIP is the key for every authentication rate limit: the per-replica
// window below, the cross-replica budget on sign-in routes, and the
// account-recovery throttle. A caller that can choose its own key has no limit
// at all, so an address is only believed when it is proved.
//
// The signed header from the frontend proxy is the proof. An unsigned X-Real-IP
// is believed only when no signing key is configured at all and the peer is a
// private address, which is the development and single-host case. This used to
// be safe because the API had no published port and only Caddy could reach it;
// that stopped being true when the stack began publishing 127.0.0.1:8080 for an
// external ingress, so the fallback is now explicitly scoped instead of
// resting on deployment topology.
func (s *Server) clientIP(r *http.Request) string {
	address := r.Header.Get("X-Kredit-Client-IP")
	stamp := r.Header.Get("X-Kredit-Client-Timestamp")
	signature, err := hex.DecodeString(r.Header.Get("X-Kredit-Client-Signature"))
	seconds, stampErr := strconv.ParseInt(stamp, 10, 64)
	age := time.Now().Unix() - seconds
	signingKey := strings.TrimSpace(s.config.FrontendProxySigningKey)
	if signingKey != "" && err == nil && stampErr == nil && age >= -30 && age <= 60 && net.ParseIP(address) != nil {
		mac := hmac.New(sha256.New, []byte(signingKey))
		_, _ = fmt.Fprintf(mac, "%s\n%s\n%s\n%s", stamp, r.Method, r.URL.RequestURI(), address)
		if hmac.Equal(signature, mac.Sum(nil)) {
			return net.ParseIP(address).String()
		}
	}
	remote := remoteHost(r)
	// An unsigned X-Real-IP is believed only from a peer the operator has named,
	// or — when nothing is configured at all — from a private peer, which is the
	// development case. Once a signing key exists, every legitimate forwarded
	// address arrives signed, so honouring a bare header would leave the bypass
	// open to anything that can reach the API on the private network.
	trusted := len(s.config.TrustedProxies) > 0
	if (trusted && trustedProxyPeer(s.config.TrustedProxies, remote)) || (!trusted && signingKey == "" && isPrivateOrLoopback(remote)) {
		if parsed := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); parsed != nil {
			return parsed.String()
		}
	}
	if remote != "" {
		return remote
	}
	return "unknown"
}

func remoteHost(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && host != "" {
		return host
	}
	if r.RemoteAddr != "" {
		return r.RemoteAddr
	}
	return ""
}

// trustedProxyPeer reports whether an address was named in API_TRUSTED_PROXIES.
// Entries are exact addresses or CIDR blocks; config validation rejects anything
// else at load, so an unparseable entry can never widen this silently.
func trustedProxyPeer(allowed []string, host string) bool {
	parsed := net.ParseIP(host)
	if parsed == nil {
		return false
	}
	for _, entry := range allowed {
		if _, network, err := net.ParseCIDR(entry); err == nil {
			if network.Contains(parsed) {
				return true
			}
			continue
		}
		if candidate := net.ParseIP(entry); candidate != nil && candidate.Equal(parsed) {
			return true
		}
	}
	return false
}

func isPrivateOrLoopback(host string) bool {
	parsed := net.ParseIP(host)
	if parsed == nil {
		return false
	}
	return parsed.IsLoopback() || parsed.IsPrivate() || parsed.IsLinkLocalUnicast()
}

func (s *Server) metricsStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireMetricsAccess(w, r) {
		return
	}
	if s.runtime.Metrics == nil {
		writeJSON(w, http.StatusOK, map[string]any{"counters": map[string]uint64{}})
		return
	}
	writeJSON(w, http.StatusOK, s.runtime.Metrics.Snapshot())
}

func (s *Server) metricsPrometheus(w http.ResponseWriter, r *http.Request) {
	if !s.requireMetricsAccess(w, r) {
		return
	}
	if s.runtime.Metrics == nil {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		w.WriteHeader(http.StatusOK)
		return
	}
	durable := ""
	if s.runtime.Database != nil {
		var err error
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		durable, err = observability.DurableFinancialMetrics(ctx, s.runtime.Database.Raw())
		if err != nil {
			writeProblem(w, 503, "metrics_unavailable", "We could not load that money data. Please try again.")
			return
		}
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, s.runtime.Metrics.Prometheus()+durable)
}

func (s *Server) requireMetricsAccess(w http.ResponseWriter, r *http.Request) bool {
	if s.config.MetricsScrapeToken != "" && hmac.Equal([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.config.MetricsScrapeToken)) {
		return true
	}
	_, _, _, ok := s.requirePlatformAccess(w, r, access.PermissionProviderOperations)
	return ok
}

func (s *Server) withRequestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if !validRequestID(requestID) {
			requestID = newRequestID()
		}
		traceID := traceIDFromRequest(r)
		w.Header().Set("X-Request-ID", requestID)
		w.Header().Set("X-Trace-ID", traceID)
		identity := &requestIdentity{}
		ctx := context.WithValue(r.Context(), requestIDKey, requestID)
		ctx = context.WithValue(ctx, traceIDKey, traceID)
		ctx = context.WithValue(ctx, requestIdentityKey, identity)
		ctx = observability.ExtractTraceContext(ctx, map[string]string{"traceparent": r.Header.Get("traceparent")})
		ctx, span := s.runtime.Tracer.Start(ctx, "http.request", attribute.String("http.method", r.Method))
		r = r.WithContext(ctx)
		observer := &responseObserver{ResponseWriter: w}
		started := time.Now()
		next.ServeHTTP(observer, r)
		duration := time.Since(started)
		status := observer.status
		if status == 0 {
			status = http.StatusOK
		}
		if s.runtime.Metrics != nil {
			s.runtime.Metrics.Inc("http_requests_total")
			s.runtime.Metrics.Inc(fmt.Sprintf("http_responses_%dxx", status/100))
			s.runtime.Metrics.ObserveDuration("http_request_duration", duration)
		}
		route := r.Pattern
		if route == "" {
			route = safeRequestPath(r.URL.Path)
		}
		span.SetAttributes(attribute.String("http.route", safeRequestPath(route)), attribute.Int("http.status_code", status), attribute.Int64("http.duration_ms", duration.Milliseconds()))
		span.End()
		attributes := []any{"method", r.Method, "path", safeRequestPath(r.URL.RequestURI()), "request_id", requestID, "trace_id", traceID, "status", status, "duration_ms", duration.Milliseconds()}
		// The identity was resolved by the handler's own authentication check;
		// looking the session up again here would cost a database round trip
		// on every authenticated request just to write a log line.
		if identity.userID != "" {
			attributes = append(attributes, "user_id", identity.userID, "authentication_level", identity.authenticationLevel)
		}
		s.logger.Info("http request", attributes...)
	})
}

func safeRequestPath(path string) string {
	return platformlogging.SafePath(path)
}

func validRequestID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if character < 0x21 || character > 0x7e {
			return false
		}
	}
	return true
}

type contextKey string

const (
	requestIDKey       contextKey = "request_id"
	traceIDKey         contextKey = "trace_id"
	requestIdentityKey contextKey = "request_identity"
)

// requestIdentity carries the authenticated caller from the handler back out
// to the request logger. It is written at most once per request, by
// requireAuth, on the goroutine serving that request.
type requestIdentity struct {
	userID              string
	authenticationLevel string
}

func noteRequestIdentity(ctx context.Context, userID, authenticationLevel string) {
	if identity, ok := ctx.Value(requestIdentityKey).(*requestIdentity); ok && identity != nil {
		identity.userID = userID
		identity.authenticationLevel = authenticationLevel
	}
}

func requestIDFromContext(ctx context.Context) string {
	requestID, _ := ctx.Value(requestIDKey).(string)
	return requestID
}

func traceIDFromRequest(r *http.Request) string {
	if r != nil {
		parts := strings.Split(r.Header.Get("traceparent"), "-")
		if len(parts) == 4 && len(parts[1]) == 32 && isHex(parts[1]) && len(parts[2]) == 16 && isHex(parts[2]) {
			return strings.ToLower(parts[1])
		}
	}
	return newTraceID()
}

func isHex(value string) bool {
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') && (character < 'A' || character > 'F') {
			return false
		}
	}
	return true
}

func newRequestID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(value[:])
}

func newTraceID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(value[:])
}

type responseObserver struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (o *responseObserver) WriteHeader(status int) {
	if o.status != 0 {
		return
	}
	o.status = status
	o.ResponseWriter.WriteHeader(status)
}

func (o *responseObserver) Write(body []byte) (int, error) {
	if o.status == 0 {
		o.WriteHeader(http.StatusOK)
	}
	count, err := o.ResponseWriter.Write(body)
	o.bytes += count
	return count, err
}

func (o *responseObserver) Unwrap() http.ResponseWriter { return o.ResponseWriter }

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
