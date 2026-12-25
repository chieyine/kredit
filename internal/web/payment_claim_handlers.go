package web

import (
	"context"
	"errors"
	"kredit/internal/db"
	"kredit/internal/payments"
	"net/http"
	"strings"
	"time"

	"kredit/internal/access"
	"kredit/internal/audit"
	"kredit/internal/ledger"
	"kredit/internal/notifications"
	"kredit/internal/paymentclaims"
	"kredit/internal/publictoken"
)

type paymentClaimInput struct {
	AmountKobo          int64     `json:"amount_kobo"`
	PaidAt              time.Time `json:"paid_at"`
	SourceAccountMasked string    `json:"source_account_masked"`
	TransferReference   string    `json:"transfer_reference"`
	EvidenceDocumentID  string    `json:"evidence_document_id"`
}

type paymentClaimDecisionInput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func (s *Server) createBuyerPaymentClaim(w http.ResponseWriter, r *http.Request) {
	enabled := s.runtime.PaymentClaimsEnabled
	if s.runtime.BusinessPolicies != nil {
		policy, err := s.runtime.BusinessPolicies.Read(r.Context())
		if err != nil {
			writeProblem(w, 503, "policy_unavailable", "We could not check your business settings. Please try again.")
			return
		}
		enabled = policy.Values.PaymentClaims
	}
	if !enabled {
		writeProblem(w, http.StatusConflict, "feature_disabled", "Off-platform payment claims are disabled")
		return
	}
	_, user, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	requestID, _ := pathID(r, "requestID")
	view, err := s.runtime.Credit.GetForBuyer(requestID, user.ID)
	if err != nil || view.Obligation == nil {
		writeProblem(w, 404, "obligation_not_found", "We could not find an open sale for that.")
		return
	}
	if view.Request.BuyerUserID != user.ID {
		allowed := false
		if s.runtime.Database != nil && view.Request.BuyerBusinessID != "" {
			scoped := &db.ScopedDatabase{Pool: s.runtime.Database.Raw()}
			if err := scoped.QueryRow(db.WithTenantContext(r.Context(), user.ID, ""), `SELECT app.can_purchase($1::uuid, 'claim', 0)`, view.Request.BuyerBusinessID).Scan(&allowed); err != nil {
				writeProblem(w, 503, "purchasing_authority_unavailable", "Your purchasing access could not be checked. Please try again.")
				return
			}
		}
		if !allowed {
			writeProblem(w, 403, "purchasing_authority_required", "You do not have permission to submit payment claims for this purchase.")
			return
		}
	}
	var input paymentClaimInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeProblem(w, 400, "invalid_request", err.Error())
		return
	}
	claim, err := s.runtime.PaymentClaims.Create(r.Context(), paymentclaims.CreateInput{ObligationID: view.Obligation.ID, BuyerUserID: user.ID, AmountKobo: ledger.Money(input.AmountKobo), PaidAt: input.PaidAt, SourceAccountMasked: input.SourceAccountMasked, TransferReference: input.TransferReference, EvidenceDocumentID: input.EvidenceDocumentID, IdempotencyKey: r.Header.Get("Idempotency-Key")})
	if err != nil {
		if errors.Is(err, paymentclaims.ErrReferenceUsed) {
			writeProblem(w, http.StatusConflict, "payment_claim_reference_used", "You already told your supplier about a payment with this transfer reference. Wait for them to check it.")
			return
		}
		writeRefusal(w, "payment_claim_failed", err, "")
		return
	}
	s.runtime.Audit.Append(audit.Event{ActorUserID: user.ID, OrganizationID: claim.SupplierOrganizationID, Action: "payment_claim.opened", ResourceType: "payment_claim", ResourceID: claim.ID, Outcome: "success"})
	_, _ = s.runtime.EmitNotification(r.Context(), notifications.Event{ID: "payment-claim:" + claim.ID, Type: "BuyerPaymentClaimed", OrganizationID: claim.SupplierOrganizationID, Priority: notifications.PriorityCritical, AmountKobo: int64(claim.AmountKobo), Currency: claim.Currency, Reference: claim.ID, NextAction: "Review the payment evidence", SecurePath: "/workspace/money/received"})
	writeJSON(w, 201, map[string]any{"payment_claim": claim})
}

func (s *Server) listBuyerPaymentClaims(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	businessID, scopedOK := s.buyerWorkspaceScope(w, r, user.ID)
	if !scopedOK {
		return
	}
	obligations, scopedOK := s.buyerWorkspaceObligations(w, r, user.ID, businessID)
	if !scopedOK {
		return
	}
	financialRows, readErr := s.runtime.readPaymentClaimsForBuyer(r.Context(), user.ID)
	if financialReadError(w, readErr) {
		return
	}
	if businessID != "" {
		financialRows = purchasingRows(financialRows, func(item paymentclaims.Claim) bool { return obligations[item.ObligationID] })
	}
	writeJSON(w, 200, map[string]any{"payment_claims": financialRows})
}

func (s *Server) listPaymentClaims(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	requestID, _ := pathID(r, "requestID")
	if _, _, _, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionReadFinancial); !ok {
		return
	}
	view, err := s.runtime.getCreditForSupplier(r.Context(), requestID, orgID)
	if err != nil || view.Obligation == nil {
		writeProblem(w, 404, "obligation_not_found", "We could not find that sale.")
		return
	}
	financialRows, readErr := s.runtime.readPaymentClaimsForObligation(db.WithOrganizationContext(r.Context(), orgID), view.Obligation.ID)
	if financialReadError(w, readErr) {
		return
	}
	writeJSON(w, 200, map[string]any{"payment_claims": financialRows})
}

func (s *Server) listOrganizationPaymentClaims(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	if _, _, _, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionReadFinancial); !ok {
		return
	}
	financialRows, readErr := s.runtime.readPaymentClaimsForSupplier(r.Context(), orgID)
	if financialReadError(w, readErr) {
		return
	}
	// A reported transfer is only answerable if the seller can tell whose it
	// is, so each claim carries the customer and the sale it was made against.
	sales, err := s.runtime.readCreditForSupplier(r.Context(), orgID)
	if financialReadError(w, err) {
		return
	}
	type saleContext struct{ requestID, buyer, goods string }
	byObligation := make(map[string]saleContext, len(sales))
	for _, view := range sales {
		if view.Obligation != nil {
			byObligation[view.Obligation.ID] = saleContext{view.Request.ID, view.Request.BuyerLegalName, view.Request.GoodsDescription}
		}
	}
	type claimRow struct {
		paymentclaims.Claim
		CreditRequestID  string `json:"credit_request_id,omitempty"`
		BuyerLegalName   string `json:"buyer_legal_name,omitempty"`
		GoodsDescription string `json:"goods_description,omitempty"`
	}
	rows := make([]claimRow, 0, len(financialRows))
	for _, claim := range financialRows {
		sale := byObligation[claim.ObligationID]
		rows = append(rows, claimRow{Claim: claim, CreditRequestID: sale.requestID, BuyerLegalName: sale.buyer, GoodsDescription: sale.goods})
	}
	writeJSON(w, 200, map[string]any{"payment_claims": rows})
}

func (s *Server) decidePaymentClaim(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	claimID, _ := pathID(r, "claimID")
	_, user, _, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionManageFinancial)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	r = r.WithContext(db.WithTenantContext(r.Context(), user.ID, orgID))
	claim, err := s.runtime.PaymentClaims.Get(r.Context(), claimID)
	if err != nil && !errors.Is(err, paymentclaims.ErrNotFound) {
		writeProblem(w, 503, "payment_claim_unavailable", "We could not load that reported payment. Please try again.")
		return
	}
	if err != nil || claim.SupplierOrganizationID != orgID {
		writeProblem(w, 404, "payment_claim_not_found", "We could not find that reported payment.")
		return
	}
	var input paymentClaimDecisionInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeProblem(w, 400, "invalid_request", err.Error())
		return
	}
	decision := strings.ToLower(strings.TrimSpace(input.Decision))
	if decision == paymentclaims.Confirmed {
		claim, err = s.runtime.PaymentClaims.Confirm(r.Context(), claim.ID, user.ID, input.Reason, s.runtime.Payments)
	} else {
		claim, err = s.runtime.PaymentClaims.Decide(r.Context(), claim.ID, user.ID, decision, input.Reason, "")
	}
	if err != nil {
		if errors.Is(err, payments.ErrReferenceUsed) {
			writeProblem(w, http.StatusConflict, "payment_claim_already_recorded", "This sale already has a payment with the same transfer reference. Check the payment history; reject this report if it is the same transfer.")
			return
		}
		writeRefusal(w, "payment_claim_decision_failed", err, "")
		return
	}
	s.runtime.Audit.Append(audit.Event{ActorUserID: user.ID, OrganizationID: orgID, Action: "payment_claim." + decision, ResourceType: "payment_claim", ResourceID: claim.ID, Outcome: "success"})
	_, _ = s.runtime.EmitNotification(r.Context(), notifications.Event{ID: "payment-claim-decision:" + claim.ID, Type: "PaymentClaimDecision", RecipientID: claim.BuyerUserID, Priority: notifications.PriorityCritical, AmountKobo: int64(claim.AmountKobo), Currency: claim.Currency, Reference: claim.ID, NextAction: "Review the supplier decision", SecurePath: "/workspace/purchases/payments"})
	paymentID := claim.PaymentID
	response := map[string]any{"payment_claim": claim}
	if paymentID != "" {
		if token, issueErr := s.issuePublicToken("receipt", paymentID, 365*24*time.Hour); issueErr == nil {
			response["receipt_url"] = strings.TrimRight(s.config.PublicBaseURL, "/") + "/receipt/" + token
		}
	}
	writeJSON(w, 200, response)
}

func (s *Server) publicReceipt(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	paymentID, err := publictoken.Parse(runtimeDomainKey(s.config.TokenHashKey, s.config.SessionSigningKey, "public-receipts"), token, "receipt", time.Now().UTC())
	if err != nil {
		writeProblem(w, http.StatusGone, "receipt_unavailable", "Receipt link is invalid or expired")
		return
	}
	reader, ok := s.runtime.Payments.(interface {
		PublicReceiptContext(context.Context, string) (payments.Receipt, error)
	})
	if !ok {
		writeProblem(w, 503, "receipt_unavailable", "The receipt could not be loaded.")
		return
	}
	receipt, err := reader.PublicReceiptContext(r.Context(), paymentID)
	if err != nil {
		writeProblem(w, 404, "receipt_not_found", "We could not find that receipt.")
		return
	}
	writeJSON(w, 200, map[string]any{"receipt": receipt})
}

func (s *Server) createPaymentLink(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	requestID, _ := pathID(r, "requestID")
	view, err := s.runtime.Credit.GetForBuyer(requestID, user.ID)
	if err != nil || view.Obligation == nil || view.Request.BuyerUserID != user.ID {
		writeProblem(w, 404, "obligation_not_found", "We could not find an open sale for that.")
		return
	}
	token, err := s.issuePublicToken("payment", requestID, time.Hour)
	if err != nil {
		writeProblem(w, 500, "payment_link_failed", "We could not create the payment link. Please try again.")
		return
	}
	s.trackOptionalActivity(r, user.ID, "payment_link.created", requestID, "product_improvement", map[string]string{"surface": "buyer_portal"})
	writeJSON(w, 201, map[string]any{"payment_url": strings.TrimRight(s.config.PublicBaseURL, "/") + "/pay/" + token, "expires_in_seconds": 3600})
}

func (s *Server) publicPaymentIntent(w http.ResponseWriter, r *http.Request) {
	requestID, err := publictoken.Parse(runtimeDomainKey(s.config.TokenHashKey, s.config.SessionSigningKey, "public-payments"), r.PathValue("token"), "payment", time.Now().UTC())
	if err != nil {
		writeProblem(w, 410, "payment_link_unavailable", "This payment link has expired, or it is not valid. Ask the seller for a new one.")
		return
	}
	view, err := s.runtime.Credit.GetPublic(requestID)
	if err != nil || view.Obligation == nil {
		writeProblem(w, 404, "obligation_not_found", "We could not find that sale.")
		return
	}
	writeJSON(w, 200, map[string]any{"payment_intent": map[string]any{"reference": view.Request.ID, "supplier_name": view.Request.SupplierTradingName, "description": view.Request.GoodsDescription, "amount_kobo": view.Obligation.OutstandingKobo, "currency": view.Obligation.Currency, "payment_status": view.Obligation.PaymentStatus, "provider_action": "This page shows the sale balance. Sign in to review the sale or report a transfer you have already made. It does not take a payment."}})
}

func (s *Server) issuePublicToken(purpose, id string, duration time.Duration) (string, error) {
	return publictoken.Issue(runtimeDomainKey(s.config.TokenHashKey, s.config.SessionSigningKey, "public-"+purpose+"s"), purpose, id, time.Now().UTC().Add(duration))
}
