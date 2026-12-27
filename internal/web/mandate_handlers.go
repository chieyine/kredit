package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"kredit/internal/audit"
	"kredit/internal/credit"
	"kredit/internal/db"
	"kredit/internal/jobs"
	"kredit/internal/mandates"
	"kredit/internal/notifications"
	"kredit/internal/tradelines"
)

type mandateCancellationInput struct {
	Reason string `json:"reason"`
}

func (s *Server) cancelBuyerMandate(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	mandateID, _ := pathID(r, "mandateID")
	var input mandateCancellationInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeProblem(w, 400, "invalid_request", err.Error())
		return
	}
	current, views, found, readErr := s.runtime.findBuyerMandate(r.Context(), user.ID, mandateID)
	if financialReadError(w, readErr) {
		return
	}
	if !found {
		writeProblem(w, 404, "mandate_not_found", "We could not find that bank debit permission.")
		return
	}
	// Once the bank has accepted the change, a closed browser must not stop
	// Kredit from saving it everywhere.
	saving, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer stop()
	cancelled, err := s.runtime.Mandates.CancelMandate(mandates.WithProvider(r.Context(), current.Provider), current.ProviderID, input.Reason)
	if err != nil {
		writeProblem(w, 409, "mandate_cancellation_failed", err.Error())
		return
	}
	moved, err := s.runtime.saveMandateChange(saving, user.ID, current, cancelled, views)
	if err != nil {
		s.finishMandateLater(w, saving, user.ID, current, cancelled, err)
		return
	}
	for _, view := range views {
		s.runtime.Audit.Append(audit.Event{ActorUserID: user.ID, OrganizationID: view.Request.SupplierOrganizationID, Action: "mandate.cancelled", ResourceType: "payment_mandate", ResourceID: cancelled.ID, Outcome: "success"})
	}
	s.runtime.announceMandateCancelled(r.Context(), cancelled, views)
	writeJSON(w, 200, map[string]any{"mandate": cancelled, "affected_credit_requests": moved})
}

func (s *Server) restoreBuyerMandate(w http.ResponseWriter, r *http.Request) {
	session, user, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	// Restoring turns bank debits back on. A buyer may give a first permission
	// without an authenticator app, so ask for one only when it is set up.
	enrolled, err := s.mfaEnrolled(user.ID)
	if err != nil {
		writeProblem(w, 503, "authentication_unavailable", "Your sign-in protection could not be checked. Try again.")
		return
	}
	if enrolled && !s.requireFreshMFA(w, session) {
		return
	}
	mandateID, _ := pathID(r, "mandateID")
	current, views, found, readErr := s.runtime.findBuyerMandate(r.Context(), user.ID, mandateID)
	if financialReadError(w, readErr) {
		return
	}
	if !found {
		writeProblem(w, 404, "mandate_not_found", "We could not find that bank debit permission.")
		return
	}
	saving, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer stop()
	// An earlier change may have been saved only in part. Finish that one: asking
	// the bank again would create a second permission for the same sales.
	if store, ok := s.runtime.Mandates.(mandates.ChangeStore); ok {
		change, open, changeErr := store.OpenChange(saving, user.ID, current.ID)
		if changeErr != nil {
			writeProblem(w, 503, "mandate_unavailable", "Your bank permission could not be checked. Try again.")
			return
		}
		if open {
			saved, moved, finishErr := s.runtime.finishMandateChange(saving, change)
			if finishErr != nil {
				s.finishMandateLater(w, saving, user.ID, current, current, finishErr)
				return
			}
			if change.Kind == mandates.ChangeRestore {
				writeJSON(w, 201, map[string]any{"mandate": saved, "affected_credit_requests": moved})
				return
			}
		}
	}
	restored, err := s.runtime.Mandates.RestoreAuthorization(mandates.WithProvider(r.Context(), current.Provider), current.ProviderID)
	if err != nil {
		writeProblem(w, 409, "mandate_restore_failed", err.Error())
		return
	}
	moved, err := s.runtime.saveMandateChange(saving, user.ID, current, restored, views)
	if err != nil {
		s.finishMandateLater(w, saving, user.ID, current, restored, err)
		return
	}
	for _, view := range views {
		s.runtime.Audit.Append(audit.Event{ActorUserID: user.ID, OrganizationID: view.Request.SupplierOrganizationID, Action: "mandate.restored", ResourceType: "payment_mandate", ResourceID: restored.ID, Outcome: "success"})
	}
	writeJSON(w, 201, map[string]any{"mandate": restored, "affected_credit_requests": moved})
}

func (s *Server) mfaEnrolled(userID string) (bool, error) {
	if checker, ok := s.runtime.Auth.(interface{ IsMFAEnrolledErr(string) (bool, error) }); ok {
		return checker.IsMFAEnrolledErr(userID)
	}
	return s.runtime.Auth.IsMFAEnrolled(userID), nil
}

// finishMandateLater answers for a permission change that the bank accepted but
// Kredit saved only in part, and asks the worker to finish it now. The saved
// change is also found by the worker's own schedule, so a lost job costs time only.
func (s *Server) finishMandateLater(w http.ResponseWriter, ctx context.Context, userID string, previous, next mandates.Mandate, cause error) {
	s.logger.Error("bank permission saved only in part", "mandate_id", next.ID, "provider", next.Provider, "status", string(next.Status), "error", cause)
	writeProblem(w, 503, "mandate_sync_pending", "Your bank permission changed, but it is not saved on every purchase yet. We will finish it for you in a few minutes.")
	store, ok := s.runtime.Mandates.(mandates.ChangeStore)
	if s.runtime.WebhookJobs == nil || !ok {
		return
	}
	change, open, err := store.OpenChange(ctx, userID, previous.ID)
	if err == nil && open {
		err = s.runtime.enqueueMandateChange(ctx, change.ID, userID)
	}
	if err != nil {
		s.logger.Error("bank permission repair could not be queued", "mandate_id", next.ID, "error", err)
	}
}

func (r *Runtime) findBuyerMandate(ctx context.Context, userID, id string) (mandates.Mandate, []credit.View, bool, error) {
	views, err := r.readCreditForBuyer(ctx, userID)
	if err != nil {
		return mandates.Mandate{}, nil, false, err
	}
	matching := []credit.View{}
	var current mandates.Mandate
	for _, view := range views {
		if view.Mandate == nil || (view.Mandate.ID != id && view.Mandate.ProviderID != id) {
			continue
		}
		if current.ID == "" {
			current = *view.Mandate
		}
		matching = append(matching, view)
	}
	if reader, ok := r.Mandates.(mandates.BuyerReader); ok {
		items, err := reader.ReadForBuyer(ctx, userID)
		if err != nil {
			return mandates.Mandate{}, nil, false, err
		}
		current = mandates.Mandate{}
		for _, item := range items {
			if item.ID == id || item.ProviderID == id {
				current = item
				break
			}
		}
	}
	// Two providers may use the same reference for different permissions.
	same := matching[:0]
	for _, view := range matching {
		if view.Mandate.Provider == current.Provider {
			same = append(same, view)
		}
	}
	return current, same, current.ID != "", nil
}

// saveMandateChange moves every record from the previous permission to the next
// one and then closes the saved change. Until it is closed, a restored
// permission collects nothing.
func (r *Runtime) saveMandateChange(ctx context.Context, userID string, previous, next mandates.Mandate, views []credit.View) (int, error) {
	moved, err := r.applyMandateToBuyerResources(ctx, userID, previous, next, views)
	if err != nil {
		return moved, err
	}
	store, ok := r.Mandates.(mandates.ChangeStore)
	if !ok {
		return moved, nil
	}
	change, open, err := store.OpenChange(ctx, userID, previous.ID)
	if err != nil || !open {
		return moved, err
	}
	// Another change to the same permission is not this one's to close.
	if (change.Kind == mandates.ChangeCancel && next.ID == previous.ID) || (change.Kind == mandates.ChangeRestore && next.ID == change.ReplacementID) {
		err = store.FinishChange(ctx, change)
	}
	return moved, err
}

// The caller chooses the deadline; the context must carry the tenant identity the
// trade-line store applies to its RLS session settings.
//
// A few records can never take a different permission: closed requests, credit
// lines that already have sales, and purchases the new permission has no room
// for. They keep the ended one, which collects nothing.
func (r *Runtime) applyMandateToBuyerResources(ctx context.Context, userID string, previous, next mandates.Mandate, views []credit.View) (int, error) {
	replaced := previous.ID != next.ID
	moved := 0
	for _, view := range views {
		if replaced && (view.Request.State == credit.Cancelled || view.Request.State == credit.Declined) {
			continue
		}
		if _, err := r.Credit.SetMandate(view.Request.ID, userID, next); err != nil {
			var refused *pgconn.PgError
			if replaced && errors.As(err, &refused) && refused.Code == "23514" {
				slog.Warn("a purchase kept its ended bank permission", "credit_request_id", view.Request.ID, "mandate_id", next.ID)
				continue
			}
			return moved, err
		}
		moved++
	}
	scoped := db.WithTenantContext(ctx, userID, "")
	lines, err := r.readTradeLinesForBuyer(scoped, userID)
	if err != nil {
		return moved, err
	}
	for _, line := range lines {
		if line.MandateID != previous.ID && line.MandateID != previous.ProviderID {
			continue
		}
		if _, err := r.ScopedTradeLines(scoped).SetMandateState(line.ID, next.ID, next.Status == mandates.Active); err != nil {
			var refused *pgconn.PgError
			if replaced && (errors.Is(err, tradelines.ErrPermissionFixed) || (errors.As(err, &refused) && refused.Code == "23514")) {
				slog.Warn("a credit line kept its ended bank permission", "trade_line_id", line.ID, "mandate_id", next.ID)
				continue
			}
			return moved, err
		}
	}
	return moved, nil
}

const opFinishMandateChange = "finish_mandate_change"

func (r *Runtime) enqueueMandateChange(ctx context.Context, changeID, userID string) error {
	return r.WebhookJobs.EnqueueCollection(ctx, jobs.CollectionArgs{Operation: opFinishMandateChange, ResourceID: changeID + ":" + userID})
}

// enqueueMandateChanges finds changes that the request which started them could
// not finish.
func (r *Runtime) enqueueMandateChanges(ctx context.Context) error {
	rows, err := r.Database.Raw().Query(ctx, `SELECT change_id,user_id FROM app.claim_mandate_changes(200)`)
	if err != nil {
		return err
	}
	type item struct{ ID, UserID string }
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[item])
	if err != nil {
		return err
	}
	var failed []error
	for _, v := range items {
		failed = append(failed, r.enqueueMandateChange(ctx, v.ID, v.UserID))
	}
	return errors.Join(failed...)
}

func (r *Runtime) finishQueuedMandateChange(ctx context.Context, resource string) error {
	store, ok := r.Mandates.(mandates.ChangeStore)
	id, userID, valid := strings.Cut(resource, ":")
	if !ok || !valid {
		return errors.New("bank permission change is unavailable")
	}
	change, open, err := store.OpenChange(ctx, userID, id)
	if err != nil || !open {
		return err
	}
	_, _, err = r.finishMandateChange(ctx, change)
	return err
}

// finishMandateChange completes a saved change from wherever it stopped. It uses
// what the bank says now, not what it said when the change began.
func (r *Runtime) finishMandateChange(ctx context.Context, change mandates.Change) (mandates.Mandate, int, error) {
	previous, views, found, err := r.findBuyerMandate(ctx, change.UserID, change.MandateID)
	if err != nil {
		return mandates.Mandate{}, 0, err
	}
	target := previous
	if change.Kind == mandates.ChangeRestore && found {
		target, _, found, err = r.findBuyerMandate(ctx, change.UserID, change.ReplacementID)
		if err != nil {
			return mandates.Mandate{}, 0, err
		}
	}
	if !found {
		return mandates.Mandate{}, 0, errors.New("the changed bank permission could not be found")
	}
	provider := mandates.WithProvider(ctx, target.Provider)
	next, err := r.Mandates.GetMandate(provider, target.ProviderID)
	if change.Kind == mandates.ChangeCancel && (err != nil || (next.Status != mandates.Cancelled && next.Status != mandates.Expired)) {
		next, err = r.Mandates.CancelMandate(provider, target.ProviderID, change.Reason)
	}
	if err != nil {
		return mandates.Mandate{}, 0, err
	}
	action := "mandate.cancelled"
	if change.Kind == mandates.ChangeRestore {
		action = "mandate.restored"
	}
	for _, view := range views {
		if err = r.recordProviderAudit(ctx, audit.Event{OrganizationID: view.Request.SupplierOrganizationID, Action: action, ResourceType: "payment_mandate", ResourceID: next.ID, Outcome: "success", Metadata: map[string]string{"change_id": change.ID}}); err != nil {
			return mandates.Mandate{}, 0, err
		}
	}
	moved, err := r.saveMandateChange(ctx, change.UserID, previous, next, views)
	if err != nil {
		return mandates.Mandate{}, moved, err
	}
	if change.Kind == mandates.ChangeCancel {
		r.announceMandateCancelled(ctx, next, views)
	}
	return next, moved, nil
}

func (r *Runtime) announceMandateCancelled(ctx context.Context, cancelled mandates.Mandate, views []credit.View) {
	for _, view := range views {
		_, _ = r.EmitNotification(ctx, notifications.Event{ID: "mandate-cancelled:" + cancelled.ID + ":" + view.Request.SupplierOrganizationID, Type: "MandateCancelled", OrganizationID: view.Request.SupplierOrganizationID, Priority: notifications.PriorityCritical, AmountKobo: int64(cancelled.AmountCeiling), Currency: "NGN", Reference: cancelled.ID, NextAction: "Review outstanding credit and suspend new release", SecurePath: "/workspace/money/collections"})
	}
}

// Refresh is explicitly requested by the owner; a plain list remains read-only.
func (s *Server) refreshBuyerMandate(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok || !s.requireCSRF(w, r) {
		return
	}
	id, _ := pathID(r, "mandateID")
	current, views, found, err := s.runtime.findBuyerMandate(r.Context(), user.ID, id)
	if financialReadError(w, err) {
		return
	}
	if !found {
		writeProblem(w, 404, "mandate_not_found", "We could not find that bank permission.")
		return
	}
	updated, err := s.runtime.Mandates.GetMandate(mandates.WithProvider(r.Context(), current.Provider), current.ProviderID)
	if err != nil {
		writeProblem(w, 409, "mandate_unconfirmed", "Your bank has not confirmed this permission yet. Please check again shortly.")
		return
	}
	if _, err = s.runtime.applyMandateToBuyerResources(r.Context(), user.ID, current, updated, views); err != nil {
		writeProblem(w, 503, "mandate_sync_pending", "Your bank permission is being updated. Please check again.")
		return
	}
	writeJSON(w, 200, map[string]any{"mandate": updated})
}
