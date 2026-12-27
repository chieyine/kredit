package identity

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestMockProviderReturnsSafeVerifiedResults(t *testing.T) {
	provider := NewMockProvider()
	session, err := provider.CreatePersonVerification(context.Background(), PersonVerificationInput{SubjectID: "person-1", FullName: "Ada Example"})
	if err != nil {
		t.Fatal(err)
	}
	if session.State != "verified" || session.VerificationLevel != 2 {
		t.Fatalf("unexpected verification session: %+v", session)
	}
	result, err := provider.GetVerification(context.Background(), session.ProviderID)
	if err != nil {
		t.Fatal(err)
	}
	if result.SafeResult["verified_name"] != "Ada Example" {
		t.Fatalf("unexpected safe result: %+v", result.SafeResult)
	}
}

func TestUnavailableProviderFailsClosed(t *testing.T) {
	p := NewUnavailableProvider("identity adapter missing")
	if p.Capabilities() != (ProviderCapabilities{}) {
		t.Fatal("unavailable provider must expose no capabilities")
	}
	if _, err := p.CreatePersonVerification(context.Background(), PersonVerificationInput{SubjectID: "person-1", FullName: "Test"}); err == nil {
		t.Fatal("expected unavailable identity provider error")
	}
}

func TestCompaniesInDifferentRegistersNeverMatch(t *testing.T) {
	for _, test := range []struct {
		asked, returned string
		want            bool
	}{
		{"RC 12345", "rc-12345", true}, {"RC12345", "12345", true}, {"12345", "BN12345", true},
		{"RC12345", "BN12345", false}, {"BN12345", "IT12345", false}, {"RC", "", false}, {"", "", false}, {"RC12345", "RC12346", false},
	} {
		if got := sameRegistration(test.asked, test.returned); got != test.want {
			t.Errorf("%q and %q: %v", test.asked, test.returned, got)
		}
	}
	if NamesMatch("", "") || NamesMatch("  ", "Ada") {
		t.Error("an empty name matched")
	}
}

func TestIdentityEventsMustBeRecentAndKnown(t *testing.T) {
	provider, err := NewWebhookProvider("connector", "https://identity.example.test", "connector-token-for-tests-only-0001", "connector-secret-for-tests-only-0001")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = NewWebhookProvider("connector", "http://identity.example.test", "connector-token-for-tests-only-0001", "connector-secret-for-tests-only-0001"); err == nil {
		t.Error("an unencrypted connector was accepted")
	}
	for name, test := range map[string]struct {
		state string
		age   time.Duration
		want  bool
	}{
		"current":       {"verified", time.Minute, true},
		"replayed":      {"verified", 48 * time.Hour, false},
		"future":        {"verified", -time.Hour, false},
		"unknown state": {"approved_by_me", time.Minute, false},
	} {
		body, _ := json.Marshal(VerifiedIdentityEvent{ProviderID: "ref-1", SubjectID: "subject-1", State: test.state, OccurredAt: time.Now().UTC().Add(-test.age)})
		mac := hmac.New(sha256.New, []byte("connector-secret-for-tests-only-0001"))
		_, _ = mac.Write(body)
		headers := http.Header{"X-Kredit-Signature": {hex.EncodeToString(mac.Sum(nil))}}
		if _, err := provider.VerifyWebhook(context.Background(), headers, body); (err == nil) != test.want {
			t.Errorf("%s: %v", name, err)
		}
	}
}
