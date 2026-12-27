package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"testing"

	"kredit/internal/access"
	"kredit/internal/businesspolicy"
	"kredit/internal/config"

	"github.com/jackc/pgx/v5/pgconn"
)

// The browser drops its saved request only when told that nothing happened, so
// an outcome that could follow a commit must never say so.
func TestRefusalsSayNothingHappenedOnlyWhenCertain(t *testing.T) {
	for name, test := range map[string]struct {
		err  error
		want bool
	}{
		"business rule":       {errors.New("amount exceeds the balance"), true},
		"constraint":          {&pgconn.PgError{Code: "23514"}, true},
		"no error given":      {nil, false},
		"timeout":             {fmt.Errorf("commit: %w", context.DeadlineExceeded), false},
		"cancelled":           {context.Canceled, false},
		"connection cut":      {fmt.Errorf("commit: %w", io.ErrUnexpectedEOF), false},
		"network":             {&net.OpError{Op: "read", Err: errors.New("reset")}, false},
		"server shut down":    {&pgconn.PgError{Code: "57P01"}, false},
		"completion unknown":  {&pgconn.PgError{Code: "40003"}, false},
		"unknown library":     {fmt.Errorf("save: %w", &json.SyntaxError{Offset: 1}), false},
		"our own rule type":   {fmt.Errorf("save: %w", requestBodyError{errors.New("x")}), true},
		"one of two unknown":  {errors.Join(errors.New("rule"), &json.SyntaxError{}), false},
		"connection was gone": {errors.New("conn closed"), false},
	} {
		recorder := httptest.NewRecorder()
		writeRefusal(recorder, "write_off_failed", test.err, "not done")
		var body map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		executed, told := body["executed"]
		if recorder.Code != 409 || told != test.want || (told && executed != false) {
			t.Errorf("%s: %d %v", name, recorder.Code, body)
		}
	}
	for code, want := range map[string]bool{"supplier_not_ready": true, "risk_hold_active": true, "idempotency_in_progress": false, "collection_start_failed": false, "mandate_cancellation_failed": false} {
		recorder := httptest.NewRecorder()
		writeProblem(recorder, 409, code, "detail")
		var body map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		if _, told := body["executed"]; told != want {
			t.Errorf("%s: executed present=%v, want %v", code, told, want)
		}
	}
}

func TestSuppliersHaveNoFeeWaiverRoute(t *testing.T) {
	cfg := config.Config{Environment: "development"}
	server := NewServerWithRuntime(cfg, slog.Default(), NewRuntime(cfg))
	request := httptest.NewRequest("POST", "/api/v1/organizations/o/credit-requests/r/fee-waiver", nil)
	if _, pattern := server.mux.Handler(request); pattern != "" {
		t.Fatalf("a supplier can reach the fee waiver through %q", pattern)
	}
}

func TestPolicyFailuresTellPeopleApart(t *testing.T) {
	for name, test := range map[string]struct {
		err  error
		want int
	}{
		"invalid":     {businesspolicy.InvalidError{Cause: errors.New("choose a later date")}, 422},
		"wrong role":  {fmt.Errorf("decide: %w", access.ErrOperatorAuthority), 403},
		"stale":       {errors.New("settings changed; refresh before proposing"), 409},
		"constraint":  {&pgconn.PgError{Code: "23505"}, 409},
		"outage":      {&pgconn.PgError{Code: "57P01"}, 503},
		"timeout":     {context.DeadlineExceeded, 503},
		"no database": {&net.OpError{Op: "dial", Err: errors.New("refused")}, 503},
	} {
		recorder := httptest.NewRecorder()
		policyFailure(recorder, test.err)
		if recorder.Code != test.want {
			t.Errorf("%s: %d, want %d", name, recorder.Code, test.want)
		}
	}
}

func TestGeneralUploadsCannotUseAProtectedPurpose(t *testing.T) {
	for _, purpose := range []string{"dispute_1", "identity_1", "kyb", "director_id", ""} {
		if generalDocumentError(purpose, "financial_agreement") == nil {
			t.Errorf("%q was accepted", purpose)
		}
	}
	if generalDocumentError("credit_invoice", "keep_forever") == nil || generalDocumentError("credit_invoice", "financial_agreement") != nil {
		t.Error("retention class is not checked")
	}
}
