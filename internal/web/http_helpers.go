package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"unicode/utf8"

	platformlogging "kredit/internal/platform/logging"

	"github.com/jackc/pgx/v5/pgconn"
)

func decodeJSON(w http.ResponseWriter, r *http.Request, destination any) error {
	return decodeJSONLimit(w, r, destination, 1<<20)
}

func decodeJSONLimit(w http.ResponseWriter, r *http.Request, destination any, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("request body must contain one JSON object")
	}
	return nil
}

// decodeJSONRequest keeps request-body failures consistent across handlers.
// A handler must never return an empty success response merely because its
// JSON body was malformed, too large, or contained an unsupported field.
func decodeJSONRequest(w http.ResponseWriter, r *http.Request, destination any) bool {
	if err := decodeJSON(w, r, destination); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
		return false
	}
	return true
}

func writeProblem(w http.ResponseWriter, status int, code, detail string) {
	sendProblem(w, status, code, detail, refusedBeforeWriting[code])
}

// refusedBeforeWriting lists the conflict, lock and rate-limit codes that are
// only ever sent before the requested change starts. The browser may then drop
// the saved request and let the person correct it. Leave a code out when any
// use of it can follow a write or a provider call.
var refusedBeforeWriting = map[string]bool{
	"collection_not_reversed":        true,
	"dispute_closed":                 true,
	"feature_disabled":               true,
	"order_conflict":                 true,
	"order_debt_not_active":          true,
	"organization_suspended":         true,
	"payment_claim_already_recorded": true,
	"payment_claim_reference_used":   true,
	"payment_reference_used":         true,
	"rate_limited":                   true,
	"recovery_cooling_off":           true,
	"risk_hold_active":               true,
	"supplier_not_ready":             true,
	"supplier_onboarding_required":   true,
	"support_case_closed":            true,
}

// writeRefusal reports a failed change made in a single database transaction.
// A rule or constraint that stopped it rolled everything back, so nothing
// happened. A lost connection or a timeout may have followed the commit, so
// the browser must keep treating that result as unknown.
func writeRefusal(w http.ResponseWriter, code string, err error, detail string) {
	if err != nil {
		detail = err.Error()
	}
	sendProblem(w, http.StatusConflict, code, detail, rolledBack(err))
}

func rolledBack(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return false
	}
	var network net.Error
	if errors.As(err, &network) {
		return false
	}
	var database *pgconn.PgError
	if errors.As(err, &database) {
		// Connection loss, operator shutdown and "completion unknown".
		return !strings.HasPrefix(database.Code, "08") && !strings.HasPrefix(database.Code, "57P") && database.Code != "40003"
	}
	return !strings.Contains(err.Error(), "conn closed") && !strings.Contains(err.Error(), "closed pool")
}

func sendProblem(w http.ResponseWriter, status int, code, detail string, nothingChanged bool) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	problem := map[string]any{
		"type":   "https://api.kredit.ng/problems/" + code,
		"title":  code,
		"status": status,
		"detail": safeProblemDetail(status, code, detail),
	}
	if nothingChanged {
		problem["executed"] = false
	}
	_ = json.NewEncoder(w).Encode(problem)
}

func safeProblemDetail(status int, code, detail string) string {
	if status >= http.StatusInternalServerError {
		return "the operation could not be completed"
	}
	detail = platformlogging.Redact(strings.TrimSpace(detail))
	lower := strings.ToLower(detail + " " + code)
	for _, marker := range []string{"postgres", "pgx", "sql:", "sqlstate", "database", "connection", "provider", "secret", "password", "token", "stack", "panic", "http://", "https://"} {
		if strings.Contains(lower, marker) {
			return "the operation could not be completed"
		}
	}
	if len(detail) > 512 {
		// Truncate on a rune boundary. Cutting mid-sequence emits invalid UTF-8
		// into a problem+json body, which the encoder then rewrites with
		// replacement characters.
		cut := 512
		for cut > 0 && !utf8.RuneStart(detail[cut]) {
			cut--
		}
		return detail[:cut]
	}
	return detail
}

func pathID(r *http.Request, name string) (string, error) {
	value := r.PathValue(name)
	if value == "" {
		return "", fmt.Errorf("missing path parameter %s", name)
	}
	return value, nil
}
