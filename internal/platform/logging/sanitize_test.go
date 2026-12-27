package logging

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestSafePathRemovesQueriesAndOpaqueIdentifiers(t *testing.T) {
	if got := SafePath("/api/v1/buyer-invitations/raw-secret/accept?phone=2348000000000"); got != "/api/v1/buyer-invitations/[redacted]/accept" {
		t.Fatalf("unexpected safe path: %q", got)
	}
	if got := SafePath("/api/v1/credit-requests?account_number=1234"); got != "/api/v1/credit-requests" {
		t.Fatalf("query leaked into safe path: %q", got)
	}
}

func TestSafeAttributesRedactsRestrictedKeys(t *testing.T) {
	got := SafeAttributes(map[string]string{"phone": "2348000000000", "operation": "token=abc"})
	if got["phone"] != "[redacted]" || got["operation"] != "token=[redacted]" {
		t.Fatalf("sensitive attributes were not redacted: %#v", got)
	}
}

func TestSanitizingHandlerRedactsErrorAndSensitiveAttributes(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(NewSanitizingHandler(slog.NewTextHandler(&output, nil)))
	logger.Error("request failed", "error", errors.New("postgres://user:password@db.internal/secret"), "phone", "2348000000000")
	text := output.String()
	if strings.Contains(text, "password") || strings.Contains(text, "2348000000000") {
		t.Fatalf("sensitive log data leaked: %s", text)
	}
}

func TestSafePathRedactsPublicFinancialLinks(t *testing.T) {
	for _, prefix := range []string{"/api/v1/public/receipts/", "/api/v1/public/payment-intents/", "/receipt/", "/pay/", "/c/"} {
		if got := SafePath(prefix + "signed-bearer-link?source=message"); got != prefix+"[redacted]" {
			t.Errorf("public financial token leaked: %q", got)
		}
	}
}

type secretLogValue struct{}

func (secretLogValue) LogValue() slog.Value {
	return slog.GroupValue(slog.String("token", "nested-private-value"))
}

func TestSanitizingHandlerRedactsGroupsAndDeferredValues(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(NewSanitizingHandler(slog.NewJSONHandler(&output, nil)))
	logger.With(slog.Group("context", slog.String("password", "private-password"))).Info("event", slog.Any("details", secretLogValue{}))
	for _, secret := range []string{"private-password", "nested-private-value"} {
		if strings.Contains(output.String(), secret) {
			t.Fatal("structured log leaked sensitive value")
		}
	}
	attributes := SafeAttributes(map[string]string{"authorization": "private-auth", "cookie": "private-cookie"})
	if attributes["authorization"] != "[redacted]" || attributes["cookie"] != "[redacted]" {
		t.Fatal("credential headers were not redacted")
	}
}

func TestSecretsAreRemovedFromJSONHeadersStructsAndPaths(t *testing.T) {
	for _, line := range []string{
		`provider said {"access_token":"hidden-value","status":"ok"}`,
		`provider said {\"password\": \"hidden-value\"}`,
		"Cookie: session=hidden-value; other=hidden-value",
		"api_key=hidden-value",
		"used sk_live_hidden-value and FLWSECK-hidden-value",
	} {
		if got := Redact(line); strings.Contains(got, "hidden-value") {
			t.Errorf("leaked: %s", got)
		}
	}
	if got := Redact("your account: 3 sales are due"); got != "your account: 3 sales are due" {
		t.Errorf("ordinary sentence changed: %s", got)
	}
	var output bytes.Buffer
	logger := slog.New(NewSanitizingHandler(slog.NewJSONHandler(&output, nil)))
	logger.Info("event", "details", struct {
		APIKey string `json:"api_key"`
		Amount int64  `json:"amount"`
	}{"hidden-value", 5000})
	if strings.Contains(output.String(), "hidden-value") || !strings.Contains(output.String(), "5000") {
		t.Errorf("structured value: %s", output.String())
	}
	for _, path := range []string{"/api/v1/buyer/bank-authorization/hidden-value", "/api/v1/buyer-invitations//hidden-value", "/api/v1/Buyer-Invitations/hidden-value/accept"} {
		if got := SafePath(path); strings.Contains(got, "hidden-value") {
			t.Errorf("path leaked: %s", got)
		}
	}
}
