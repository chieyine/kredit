package web

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"kredit/internal/access"
	"kredit/internal/db"
	"kredit/internal/disputes"
	"kredit/internal/ledger"
	"kredit/internal/mandates"
	"kredit/internal/schedules"
	"kredit/internal/tradelines"
)

func (s *Server) listOrganizationPayments(w http.ResponseWriter, r *http.Request) {
	organizationID, _ := pathID(r, "organizationID")
	_, user, _, ok := s.requireOrganizationAccess(w, r, organizationID, access.PermissionReadFinancial)
	if !ok {
		return
	}
	r = r.WithContext(db.WithTenantContext(r.Context(), user.ID, organizationID))
	items := []map[string]any{}
	sales, err := s.runtime.readCreditForSupplier(r.Context(), organizationID)
	if financialReadError(w, err) {
		return
	}
	salePayments, err := s.runtime.readPaymentsFor(r.Context(), obligationIDs(sales, anyObligation))
	if financialReadError(w, err) {
		return
	}
	for _, view := range sales {
		if view.Obligation == nil {
			continue
		}
		for _, payment := range salePayments[view.Obligation.ID] {
			items = append(items, map[string]any{
				"id": view.Request.ID, "payment_id": payment.ID, "reference": payment.ProviderReference,
				"buyer_legal_name": view.Request.BuyerLegalName, "description": view.Request.GoodsDescription,
				"amount_kobo": payment.AmountKobo, "source_type": payment.SourceType, "state": payment.State,
				"paid_at": payment.PaidAt,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"payments": items})
}

func (s *Server) listOrganizationCollections(w http.ResponseWriter, r *http.Request) {
	organizationID, _ := pathID(r, "organizationID")
	_, user, _, ok := s.requireOrganizationAccess(w, r, organizationID, access.PermissionReadFinancial)
	if !ok {
		return
	}
	r = r.WithContext(db.WithTenantContext(r.Context(), user.ID, organizationID))
	items := []map[string]any{}
	sales, err := s.runtime.readCreditForSupplier(r.Context(), organizationID)
	if financialReadError(w, err) {
		return
	}
	attempts, err := s.runtime.readCollectionAttemptsFor(r.Context(), obligationIDs(sales, anyObligation))
	if financialReadError(w, err) {
		return
	}
	for _, view := range sales {
		if view.Obligation == nil {
			continue
		}
		for _, attempt := range attempts[view.Obligation.ID] {
			items = append(items, map[string]any{
				"id": view.Request.ID, "attempt_id": attempt.ID, "buyer_legal_name": view.Request.BuyerLegalName,
				"description": view.Request.GoodsDescription, "amount_kobo": attempt.RequestedAmountKobo,
				"state": attempt.State, "created_at": attempt.RequestedAt,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"collections": items})
}

func (s *Server) listOrganizationOverdue(w http.ResponseWriter, r *http.Request) {
	organizationID, _ := pathID(r, "organizationID")
	if _, _, _, ok := s.requireOrganizationAccess(w, r, organizationID, access.PermissionReadFinancial); !ok {
		return
	}
	now := time.Now().UTC()
	items := []map[string]any{}
	financialRows, readErr := s.runtime.readCreditForSupplier(r.Context(), organizationID)
	if financialReadError(w, readErr) {
		return
	}
	scheduleItems, err := s.runtime.Schedules.ForContext(r.Context()).ItemsForObligations(obligationIDs(financialRows, owedObligation))
	if financialReadError(w, err) {
		return
	}
	for _, view := range financialRows {
		if view.Obligation == nil || view.Obligation.OutstandingKobo <= 0 {
			continue
		}
		overdue, err := dueNow(scheduleItems[view.Obligation.ID], now)
		if financialReadError(w, err) {
			return
		}
		if overdue > view.Obligation.OutstandingKobo {
			overdue = view.Obligation.OutstandingKobo
		}
		if overdue > 0 {
			items = append(items, map[string]any{"id": view.Request.ID, "buyer_legal_name": view.Request.BuyerLegalName, "description": view.Request.GoodsDescription, "state": "OVERDUE", "amount_kobo": overdue, "due_date": view.Request.DueDate})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"overdue": items})
}

// dueNow adds up what remains on instalments whose collection day has come.
func dueNow(items []schedules.Item, now time.Time) (ledger.Money, error) {
	var total ledger.Money
	for _, item := range items {
		remaining := item.PrincipalDueKobo - item.AllocatedKobo
		if item.State == "PAID" || item.State == "CANCELLED" || now.Before(item.CollectionAt) || remaining <= 0 {
			continue
		}
		sum, err := ledger.CheckedAdd(total, remaining)
		if err != nil {
			return 0, err
		}
		total = sum
	}
	return total, nil
}

func (s *Server) listOrganizationCustomers(w http.ResponseWriter, r *http.Request) {
	organizationID, _ := pathID(r, "organizationID")
	_, user, membership, ok := s.requireOrganizationAccess(w, r, organizationID, access.PermissionReadOrganization)
	if !ok {
		return
	}
	if s.runtime.Database != nil {
		items, err := s.runtime.Reports.CustomerBalances(r.Context(), organizationID)
		if financialReadError(w, err) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"customers": items})
		return
	}
	type customerSummary struct {
		fields       map[string]any
		requestCount int
		outstanding  ledger.Money
		overdue      ledger.Money
	}
	customers := map[string]*customerSummary{}
	buyerRows, err := s.runtime.Buyers.ReadCustomers(r.Context(), user.ID, organizationID)
	if financialReadError(w, err) {
		return
	}
	for _, customer := range buyerRows {
		customers[customer.BuyerUserID+"\x00"+customer.BuyerBusinessID] = &customerSummary{fields: map[string]any{"id": customer.BuyerUserID, "buyer_user_id": customer.BuyerUserID, "buyer_business_id": customer.BuyerBusinessID, "legal_name": customer.LegalName, "trading_name": customer.TradingName, "industry": customer.Industry, "state": customer.Status}}
	}
	financialRows, readErr := s.runtime.readCreditForSupplier(r.Context(), organizationID)
	if financialReadError(w, readErr) {
		return
	}
	for _, view := range financialRows {
		key := view.Request.BuyerUserID + "\x00" + view.Request.BuyerBusinessID
		customer := customers[key]
		if customer == nil {
			customer = &customerSummary{fields: map[string]any{"id": view.Request.BuyerUserID, "buyer_user_id": view.Request.BuyerUserID, "buyer_business_id": view.Request.BuyerBusinessID, "legal_name": view.Request.BuyerLegalName, "trading_name": view.Request.BuyerTradingName, "state": "ACTIVE"}}
			customers[key] = customer
		}
		customer.requestCount++
		if view.Obligation != nil {
			total, err := ledger.CheckedAdd(customer.outstanding, view.Obligation.OutstandingKobo)
			if financialReadError(w, err) {
				return
			}
			customer.outstanding = total
			if view.Obligation.OutstandingKobo > 0 {
				_, scheduleItems, err := s.runtime.Schedules.ForContext(r.Context()).GetForObligation(view.Obligation.ID)
				if financialReadError(w, err) {
					return
				}
				due, err := dueNow(scheduleItems, time.Now())
				if financialReadError(w, err) {
					return
				}
				if due > view.Obligation.OutstandingKobo {
					due = view.Obligation.OutstandingKobo
				}
				if customer.overdue, err = ledger.CheckedAdd(customer.overdue, due); financialReadError(w, err) {
					return
				}
			}
		}
	}
	canReadFinancial := access.Can(membership.Role, access.PermissionReadFinancial)
	type sortableCustomer struct {
		key, legalName string
		fields         map[string]any
	}
	sorted := make([]sortableCustomer, 0, len(customers))
	for key, customer := range customers {
		if canReadFinancial {
			customer.fields["request_count"] = customer.requestCount
			customer.fields["outstanding_kobo"] = int64(customer.outstanding)
			customer.fields["overdue_kobo"] = int64(customer.overdue)
		}
		legalName, _ := customer.fields["legal_name"].(string)
		sorted = append(sorted, sortableCustomer{key: key, legalName: legalName, fields: customer.fields})
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].legalName != sorted[j].legalName {
			return sorted[i].legalName < sorted[j].legalName
		}
		return sorted[i].key < sorted[j].key
	})
	items := make([]map[string]any, 0, len(sorted))
	for _, customer := range sorted {
		items = append(items, customer.fields)
	}
	writeJSON(w, http.StatusOK, map[string]any{"customers": items})
}

func (s *Server) listBuyerMandates(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	businessID, scopedOK := s.buyerWorkspaceScope(w, r, user.ID)
	if !scopedOK {
		return
	}
	if reader, ok := s.runtime.Mandates.(mandates.BuyerReader); ok {
		items, err := reader.ReadForBuyer(r.Context(), user.ID)
		if financialReadError(w, err) {
			return
		}
		if businessID != "" {
			items = purchasingRows(items, func(item mandates.Mandate) bool { return item.BusinessID == businessID })
		}
		writeJSON(w, http.StatusOK, map[string]any{"mandates": items})
		return
	}
	items := []any{}
	seen := map[string]bool{}
	financialRows, readErr := s.runtime.readCreditForBuyer(r.Context(), user.ID)
	if financialReadError(w, readErr) {
		return
	}
	for _, view := range financialRows {
		if (businessID == "" || view.Request.BuyerBusinessID == businessID) && view.Mandate != nil && !seen[view.Mandate.ID] {
			seen[view.Mandate.ID] = true
			items = append(items, *view.Mandate)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"mandates": items})
}

func (s *Server) listBuyerTradeLines(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	businessID, scopedOK := s.buyerWorkspaceScope(w, r, user.ID)
	if !scopedOK {
		return
	}
	workspaceID := strings.TrimSpace(r.URL.Query().Get("organization"))
	var financialRows []tradelines.TradeLine
	var readErr error
	if workspaceID != "" {
		financialRows, readErr = s.runtime.readTradeLinesForBuyerOrganization(r.Context(), workspaceID)
	} else {
		financialRows, readErr = s.runtime.readTradeLinesForBuyer(r.Context(), user.ID)
	}
	if financialReadError(w, readErr) {
		return
	}
	if businessID != "" {
		financialRows = purchasingRows(financialRows, func(item tradelines.TradeLine) bool { return item.BuyerBusinessID == businessID })
	}
	writeJSON(w, http.StatusOK, map[string]any{"trade_lines": financialRows})
}

func (s *Server) listBuyerDisputes(w http.ResponseWriter, r *http.Request) {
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
	financialRows, readErr := s.runtime.readDisputesForBuyer(r.Context(), user.ID)
	if financialReadError(w, readErr) {
		return
	}
	if businessID != "" {
		financialRows = purchasingRows(financialRows, func(item disputes.Dispute) bool { return obligations[item.ObligationID] })
	}
	writeJSON(w, http.StatusOK, map[string]any{"disputes": financialRows})
}
