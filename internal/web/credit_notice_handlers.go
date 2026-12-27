package web

import (
	"errors"
	"kredit/internal/access"
	"kredit/internal/operations"
	"kredit/internal/whatsapp"
	"net/http"

	"github.com/google/uuid"
)

func (s *Server) listOperationActions(w http.ResponseWriter, r *http.Request) {
	orgID, _ := pathID(r, "organizationID")
	if _, _, _, ok := s.requireOrganizationAccess(w, r, orgID, access.PermissionReadAudit); !ok {
		return
	}
	before := r.URL.Query().Get("before")
	if before != "" {
		if _, err := uuid.Parse(before); err != nil {
			writeProblem(w, 400, "invalid_cursor", "Invalid page reference.")
			return
		}
	}
	actions, err := s.runtime.Operations.ListForOrganization(r.Context(), orgID, before)
	if err != nil {
		writeProblem(w, http.StatusServiceUnavailable, "operation_history_unavailable", "We could not load your business activity. Please try again.")
		return
	}
	next := ""
	if len(actions) == operations.PageSize {
		next = actions[len(actions)-1].ID
	}
	writeJSON(w, 200, map[string]any{"actions": actions, "next_cursor": next})
}

func (s *Server) whatsappWebhook(w http.ResponseWriter, r *http.Request) {
	var event whatsapp.Event
	if err := decodeJSON(w, r, &event); err != nil {
		writeProblem(w, 400, "invalid_webhook", err.Error())
		return
	}
	command, err := s.runtime.WhatsApp.Handle(r.Context(), event)
	var syntaxErr *whatsapp.CommandSyntaxError
	switch {
	case err == nil:
	case errors.Is(err, whatsapp.ErrInvalidEvent):
		writeProblem(w, http.StatusUnauthorized, "whatsapp_webhook_rejected", "The webhook signature is not valid.")
		return
	case errors.Is(err, whatsapp.ErrEventConflict):
		writeProblem(w, http.StatusConflict, "whatsapp_event_conflict", "This event identifier was already used for a different message.")
		return
	case errors.As(err, &syntaxErr):
		// The message is authentic and recorded. Acknowledge it so the
		// provider does not retry text the parser cannot read.
		writeJSON(w, http.StatusOK, map[string]any{"command": command, "understood": false})
		return
	default:
		s.logger.Error("whatsapp webhook failed", "error", err)
		writeProblem(w, http.StatusServiceUnavailable, "whatsapp_webhook_unavailable", "The message could not be recorded. Please retry.")
		return
	}
	response := map[string]any{"command": command, "understood": true}
	if command.RequiresConfirmation {
		response["confirmation_summary"] = whatsapp.ConfirmationSummary(command)
		response["secure_action_required"] = true
	}
	writeJSON(w, 200, response)
}
func (s *Server) myNotifications(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	deliveries, err := s.runtime.Notifications.ListDeliveries(r.Context(), user.ID)
	if err != nil {
		s.logger.Error("notifications could not be listed", "error", err)
		writeProblem(w, http.StatusServiceUnavailable, "notifications_unavailable", "Your notifications could not be loaded. Please try again.")
		return
	}
	writeJSON(w, 200, map[string]any{"notifications": deliveries})
}

// Credit and release holds apply to both parties. Reporting payments, declining
// offers and recording delivery problems remain available while a hold is active.
