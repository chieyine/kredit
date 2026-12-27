package web

import (
	"errors"
	"net/http"
	"strings"

	"kredit/internal/audit"
	"kredit/internal/feedback"
	"kredit/internal/organizations"
)

func (s *Server) submitProductFeedback(w http.ResponseWriter, r *http.Request) {
	_, user, ok := s.requireAuth(w, r)
	if !ok || !s.requireCSRF(w, r) {
		return
	}
	var input feedback.Input
	if !decodeJSONRequest(w, r, &input) {
		return
	}
	input.UserID = user.ID
	input.Area = strings.TrimSpace(input.Area)
	input.OrganizationID = strings.TrimSpace(input.OrganizationID)
	if input.Area == "seller" {
		membership, membershipErr := s.runtime.readMembership(r.Context(), input.OrganizationID, user.ID)
		if membershipErr != nil && !errors.Is(membershipErr, organizations.ErrMembershipNotFound) {
			writeProblem(w, http.StatusServiceUnavailable, "organization_check_unavailable", "We could not verify access to this business. Please try again.")
			return
		}
		if membershipErr != nil || membership.Status != "active" {
			writeProblem(w, http.StatusForbidden, "organization_forbidden", "you do not have access to this business")
			return
		}
	}
	entry, err := s.runtime.Feedback.Submit(r.Context(), input)
	if errors.Is(err, feedback.ErrUnavailable) {
		writeProblem(w, http.StatusServiceUnavailable, "feedback_unavailable", "We could not confirm that your answer was saved. Please try again.")
		return
	}
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_feedback", err.Error())
		return
	}
	s.runtime.Audit.Append(audit.Event{ActorUserID: user.ID, OrganizationID: input.OrganizationID, Action: "product.feedback_submitted", ResourceType: "product_feedback", Outcome: "success", Severity: "notice", RequestID: requestIDFromContext(r.Context()), Metadata: map[string]string{"area": entry.Area, "screen": entry.Screen}})
	writeJSON(w, http.StatusCreated, map[string]any{"feedback": entry, "message": "Thank you. Your answer will help us make Kredit easier to use."})
}
