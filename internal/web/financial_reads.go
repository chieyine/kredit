package web

import (
	"context"
	"kredit/internal/collections"
	"kredit/internal/corrections"
	"kredit/internal/credit"
	"kredit/internal/disputes"
	"kredit/internal/ledger"
	"kredit/internal/organizations"
	"kredit/internal/paymentclaims"
	"kredit/internal/payments"
	"kredit/internal/tradelines"
	"net/http"
	"time"
)

// readMembership distinguishes "not a member" from "could not check". The
// authorization gate needs that difference: a failed lookup must not be
// reported to a business owner as a refusal, and must not be written to the
// audit trail as a denial nobody decided.
func (r *Runtime) readMembership(ctx context.Context, organizationID, userID string) (organizations.Membership, error) {
	return r.Organizations.ReadMembership(ctx, organizationID, userID)
}

func (r *Runtime) getCreditForSupplier(ctx context.Context, requestID, organizationID string) (credit.View, error) {
	if source, ok := r.Credit.(interface {
		GetForSupplierContext(context.Context, string, string) (credit.View, error)
	}); ok {
		return source.GetForSupplierContext(ctx, requestID, organizationID)
	}
	return r.Credit.GetForSupplier(requestID, organizationID)
}

func (r *Runtime) readCreditForSupplier(ctx context.Context, id string) ([]credit.View, error) {
	if source, ok := r.Credit.(interface {
		ReadForSupplier(ctx context.Context, id string) ([]credit.View, error)
	}); ok {
		return source.ReadForSupplier(ctx, id)
	}
	return r.Credit.ListForSupplier(id), nil
}
func (r *Runtime) readCreditForBuyer(ctx context.Context, id string) ([]credit.View, error) {
	if source, ok := r.Credit.(interface {
		ReadForBuyer(ctx context.Context, id string) ([]credit.View, error)
	}); ok {
		return source.ReadForBuyer(ctx, id)
	}
	return r.Credit.ListForBuyer(id), nil
}
func (r *Runtime) readPayments(ctx context.Context, id string) ([]payments.Payment, error) {
	if source, ok := r.Payments.(interface {
		ReadContext(context.Context, string) ([]payments.Payment, error)
	}); ok {
		return source.ReadContext(ctx, id)
	}
	if source, ok := r.Payments.(interface {
		Read(id string) ([]payments.Payment, error)
	}); ok {
		return source.Read(id)
	}
	return r.Payments.List(id)
}

func (r *Runtime) getPayment(ctx context.Context, id string) (payments.Payment, error) {
	if source, ok := r.Payments.(interface {
		GetContext(context.Context, string) (payments.Payment, error)
	}); ok {
		return source.GetContext(ctx, id)
	}
	return r.Payments.Get(id)
}
func (r *Runtime) readDisputesForOrganization(ctx context.Context, id string) ([]disputes.Dispute, error) {
	return r.ScopedDisputes(ctx).ReadForOrganization(id)
}
func (r *Runtime) readDisputesForBuyer(ctx context.Context, id string) ([]disputes.Dispute, error) {
	return r.ScopedDisputes(ctx).ReadForBuyer(id)
}
func (r *Runtime) readDisputesForObligation(ctx context.Context, id string) ([]disputes.Dispute, error) {
	return r.ScopedDisputes(ctx).ReadForObligation(id)
}
func (r *Runtime) readTradeLine(ctx context.Context, id string) (tradelines.TradeLine, bool, error) {
	if source, ok := r.ScopedTradeLines(ctx).(interface {
		ReadLine(id string) (tradelines.TradeLine, bool, error)
	}); ok {
		return source.ReadLine(id)
	}
	line, found := r.ScopedTradeLines(ctx).Get(id)
	return line, found, nil
}
func (r *Runtime) readTradeLinesForSupplier(ctx context.Context, id string) ([]tradelines.TradeLine, error) {
	if source, ok := r.ScopedTradeLines(ctx).(interface {
		ReadForSupplier(id string) ([]tradelines.TradeLine, error)
	}); ok {
		return source.ReadForSupplier(id)
	}
	return r.ScopedTradeLines(ctx).ListForSupplier(id), nil
}
func (r *Runtime) readTradeLinesForBuyer(ctx context.Context, id string) ([]tradelines.TradeLine, error) {
	if source, ok := r.ScopedTradeLines(ctx).(interface {
		ReadForBuyer(id string) ([]tradelines.TradeLine, error)
	}); ok {
		return source.ReadForBuyer(id)
	}
	return r.ScopedTradeLines(ctx).ListForBuyer(id), nil
}
func (r *Runtime) readTradeLinesForBuyerOrganization(ctx context.Context, org string) ([]tradelines.TradeLine, error) {
	if source, ok := r.ScopedTradeLines(ctx).(interface {
		ReadForBuyerOrganization(org string) ([]tradelines.TradeLine, error)
	}); ok {
		return source.ReadForBuyerOrganization(org)
	}
	return r.ScopedTradeLines(ctx).ListForBuyerOrganization(org), nil
}
func (r *Runtime) readPaymentClaimsForBuyer(ctx context.Context, id string) ([]paymentclaims.Claim, error) {
	return r.PaymentClaims.ReadForBuyer(ctx, id)
}
func (r *Runtime) readPaymentClaimsForSupplier(ctx context.Context, id string) ([]paymentclaims.Claim, error) {
	return r.PaymentClaims.ReadForSupplier(ctx, id)
}
func (r *Runtime) readPaymentClaimsForObligation(ctx context.Context, id string) ([]paymentclaims.Claim, error) {
	return r.PaymentClaims.ReadForObligation(ctx, id)
}
func (r *Runtime) collectionEligibilityContext(ctx context.Context, id string, now time.Time) (collections.Eligibility, error) {
	if source, ok := r.Collections.(interface {
		EligibilityContext(context.Context, string, time.Time) (collections.Eligibility, error)
	}); ok {
		return source.EligibilityContext(ctx, id, now)
	}
	return r.Collections.Eligibility(id, now)
}
func (r *Runtime) getCollectionAttemptContext(ctx context.Context, id string) (collections.Attempt, bool) {
	if source, ok := r.Collections.(interface {
		GetAttemptContext(context.Context, string) (collections.Attempt, bool)
	}); ok {
		return source.GetAttemptContext(ctx, id)
	}
	return r.Collections.GetAttempt(id)
}
func (r *Runtime) readCollectionsAttemptsContext(ctx context.Context, id string) ([]collections.Attempt, error) {
	if source, ok := r.Collections.(interface {
		ReadAttemptsContext(context.Context, string) ([]collections.Attempt, error)
	}); ok {
		return source.ReadAttemptsContext(ctx, id)
	}
	if source, ok := r.Collections.(interface {
		ReadAttempts(id string) ([]collections.Attempt, error)
	}); ok {
		return source.ReadAttempts(id)
	}
	return r.Collections.ListAttempts(id), nil
}
func financialReadError(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	writeProblem(w, 503, "financial_data_unavailable", "Financial data could not be loaded; please retry")
	return true
}

func (r *Runtime) ScopedTradeLines(ctx context.Context) tradelines.Service {
	if scoped, ok := r.TradeLines.(interface {
		ForContext(context.Context) tradelines.Service
	}); ok {
		return scoped.ForContext(ctx)
	}
	return r.TradeLines
}

func (r *Runtime) ScopedCorrections(ctx context.Context) corrections.Service {
	if scoped, ok := r.Corrections.(interface {
		ForContext(context.Context) corrections.Service
	}); ok {
		return scoped.ForContext(ctx)
	}
	return r.Corrections
}

func (r *Runtime) ScopedDisputes(ctx context.Context) disputes.Service {
	if scoped, ok := r.Disputes.(interface {
		ForContext(context.Context) disputes.Service
	}); ok {
		return scoped.ForContext(ctx)
	}
	return r.Disputes
}

// The list pages read every sale's records in one query each. The in-memory
// stores have no batch form and are read one by one.
func readEach[T any](ids []string, read func(string) ([]T, error)) (map[string][]T, error) {
	found := make(map[string][]T, len(ids))
	for _, id := range ids {
		rows, err := read(id)
		if err != nil {
			return nil, err
		}
		found[id] = rows
	}
	return found, nil
}

func obligationIDs(views []credit.View, include func(credit.Obligation) bool) []string {
	ids := []string{}
	for _, view := range views {
		if view.Obligation != nil && include(*view.Obligation) {
			ids = append(ids, view.Obligation.ID)
		}
	}
	return ids
}

func anyObligation(credit.Obligation) bool    { return true }
func owedObligation(o credit.Obligation) bool { return o.OutstandingKobo > 0 }

func (r *Runtime) readPaymentsFor(ctx context.Context, ids []string) (map[string][]payments.Payment, error) {
	if source, ok := r.Payments.(interface {
		ReadManyContext(context.Context, []string) (map[string][]payments.Payment, error)
	}); ok {
		return source.ReadManyContext(ctx, ids)
	}
	return readEach(ids, func(id string) ([]payments.Payment, error) { return r.readPayments(ctx, id) })
}

func (r *Runtime) readCollectionAttemptsFor(ctx context.Context, ids []string) (map[string][]collections.Attempt, error) {
	if source, ok := r.Collections.(interface {
		ReadManyAttemptsContext(context.Context, []string) (map[string][]collections.Attempt, error)
	}); ok {
		return source.ReadManyAttemptsContext(ctx, ids)
	}
	return readEach(ids, func(id string) ([]collections.Attempt, error) { return r.readCollectionsAttemptsContext(ctx, id) })
}

func (r *Runtime) readPaymentJournals(ctx context.Context, organizationID string, ids []string) (map[string][]ledger.Transaction, error) {
	source, ok := r.Ledger.(interface {
		GetByReferencesContext(context.Context, string, string, []string) ([]ledger.Transaction, error)
	})
	if !ok {
		return readEach(ids, func(id string) ([]ledger.Transaction, error) {
			return r.Ledger.GetByReferenceContext(ctx, organizationID, "payment", id)
		})
	}
	rows, err := source.GetByReferencesContext(ctx, organizationID, "payment", ids)
	if err != nil {
		return nil, err
	}
	found := map[string][]ledger.Transaction{}
	for _, row := range rows {
		found[row.ReferenceID] = append(found[row.ReferenceID], row)
	}
	return found, nil
}
