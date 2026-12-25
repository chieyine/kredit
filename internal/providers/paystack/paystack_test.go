package paystack

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"kredit/internal/collections"
	"kredit/internal/mandates"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fixture(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()

	c, err := New("paystack-main", "sk_test_synthetic", "https://kredit.ng/buyer/mandates", false, func(context.Context, string) (string, error) { return "buyer@example.test", nil })
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = handlerTransport(handler)
	return c
}
func TestHostedAuthorizationAndExactKoboCharge(t *testing.T) {
	var chargeCount int
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk_test_synthetic" {
			t.Error("missing authentication")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/customer/authorization/initialize":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["channel"] != "direct_debit" || body["email"] != "buyer@example.test" || body["callback_url"] != "https://kredit.ng/buyer/mandates" {
				t.Error("incorrect authorization payload")
			}
			_, _ = w.Write([]byte(`{"status":true,"data":{"reference":"original-auth","redirect_url":"https://link.paystack.com/example"}}`))
		case "/customer/authorization/verify/original-auth":
			_, _ = w.Write([]byte(`{"status":true,"data":{"authorization_code":"AUTH_secret","channel":"direct_debit","active":true,"customer":{"email":"buyer@example.test"}}}`))
		case "/transaction/charge_authorization":
			chargeCount++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["amount"] != float64(12345) || body["reference"] != "reserved-ref" || body["authorization_code"] != "AUTH_secret" {
				t.Error("amount/reference/permission changed")
			}
			_, _ = w.Write([]byte(`{"status":true,"data":{"status":"success"}}`))
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(400)
		}
	})
	m, err := c.CreateAuthorizationSession(context.Background(), mandates.AuthorizationInput{UserID: "buyer", AmountCeiling: 12345})
	if err != nil || m.Status != mandates.Pending {
		t.Fatalf("%+v %v", m, err)
	}
	encoded, _ := json.Marshal(m)
	if strings.Contains(string(encoded), "AUTH_secret") {
		t.Fatal("authorization secret exposed")
	}
	out, err := c.Submit(context.Background(), collections.Request{MandateReference: m.ProviderID, ExternalReference: "reserved-ref", AmountKobo: 12345, Currency: "NGN"})
	if err != nil || out.State != collections.ProviderPending || out.SucceededAmountKobo != 0 || chargeCount != 1 {
		t.Fatalf("unverified money recognized: %+v %v", out, err)
	}
}
func TestVerificationBindsEveryPaymentFact(t *testing.T) {
	for _, field := range []string{"valid", "reference", "amount", "currency", "domain", "authorization", "email"} {
		t.Run(field, func(t *testing.T) {
			c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/customer/") {
					_, _ = w.Write([]byte(`{"status":true,"data":{"authorization_code":"AUTH_secret","channel":"direct_debit","active":false,"customer":{"email":"buyer@example.test"}}}`))
					return
				}
				data := map[string]any{"reference": "reserved-ref", "amount": 12345, "currency": "NGN", "domain": "test", "status": "success", "authorization": map[string]string{"authorization_code": "AUTH_secret", "channel": "direct_debit"}, "customer": map[string]string{"email": "buyer@example.test"}}
				switch field {
				case "reference":
					data[field] = "other"
				case "amount":
					data[field] = 12346
				case "currency":
					data[field] = "USD"
				case "domain":
					data[field] = "live"
				case "authorization":
					data[field] = map[string]string{"authorization_code": "another", "channel": "direct_debit"}
				case "email":
					data["customer"] = map[string]string{"email": "other@example.test"}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"status": true, "data": data})
			})
			out, err := c.GetByReference(context.Background(), collections.Request{MandateReference: "original-auth", ExternalReference: "reserved-ref", AmountKobo: 12345, Currency: "NGN"})
			if field == "valid" {
				if err != nil || out.SucceededAmountKobo != 12345 || out.SettlementState != collections.ProviderSettlementPending {
					t.Fatalf("%+v %v", out, err)
				}
			} else if err == nil {
				t.Fatal("mismatched payment accepted")
			}
		})
	}
}
func TestUnknownOutcomeNeverRetransmits(t *testing.T) {
	calls := 0
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(503) })
	_, err := c.GetByReference(context.Background(), collections.Request{ExternalReference: "saved", MandateReference: "original", AmountKobo: 100, Currency: "NGN"})
	if err == nil || calls != 1 {
		t.Fatal("ambiguous lookup must remain unresolved")
	}
}
func TestNativeWebhookSignatureAndEnvironment(t *testing.T) {
	c := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("webhook must not contact provider") })
	raw := []byte(`{"event":"charge.success","data":{"reference":"reserved-ref","domain":"test"}}`)
	m := hmac.New(sha512.New, []byte(c.secret))
	m.Write(raw)
	sig := hex.EncodeToString(m.Sum(nil))
	n, err := c.ParseWebhook(sig, raw)
	if err != nil || n.Reference != "reserved-ref" {
		t.Fatal(err)
	}
	if _, err = c.ParseWebhook(sig, append(raw, ' ')); err == nil {
		t.Fatal("altered payload accepted")
	}
	c.live = true
	if _, err = c.ParseWebhook(sig, raw); err == nil {
		t.Fatal("test payment accepted in production")
	}
}

type handlerTransport http.HandlerFunc

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	h(recorder, r)
	return recorder.Result(), nil
}

func TestRecoveryRequiresOriginalBuyer(t *testing.T) {
	for _, email := range []string{"buyer@example.test", "someone-else@example.test"} {
		c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": true, "data": map[string]any{"authorization_code": "AUTH_secret", "channel": "direct_debit", "active": true, "customer": map[string]string{"email": email}}})
		})
		m, e := c.RecoverAuthorization(context.Background(), mandates.AuthorizationInput{UserID: "buyer", Reference: "saved-local-ref", AmountCeiling: 12345}, "provider-ref")
		if email == "buyer@example.test" {
			if e != nil || m.AmountCeiling != 12345 || m.ProviderID != "provider-ref" {
				t.Fatalf("%+v %v", m, e)
			}
		} else if e == nil {
			t.Fatal("another buyer's authorization was attached")
		}
	}
}

func TestDeclineReasonsAndMissingRecords(t *testing.T) {
	request := collections.Request{MandateReference: "original-auth", ExternalReference: "reserved-ref", AmountKobo: 12345, Currency: "NGN"}
	verify := func(status, code string) (collections.Response, error) {
		c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/customer/") {
				_, _ = w.Write([]byte(`{"status":true,"data":{"authorization_code":"AUTH_secret","channel":"direct_debit","active":true,"customer":{"email":"buyer@example.test"}}}`))
				return
			}
			if status == "missing" {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"status":false,"message":"Transaction reference not found."}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": true, "data": map[string]any{"reference": "reserved-ref", "amount": 12345, "currency": "NGN", "domain": "test", "status": status, "gateway_response_code": code, "authorization": map[string]string{"authorization_code": "AUTH_secret", "channel": "direct_debit"}, "customer": map[string]string{"email": "buyer@example.test"}}})
		})
		return c.GetByReference(context.Background(), request)
	}
	if out, err := verify("failed", "insufficient_funds"); err != nil || out.State != collections.ProviderFailed || !out.Retryable {
		t.Fatalf("an empty account must stay retryable: %+v %v", out, err)
	}
	if out, err := verify("failed", "account_closed"); err != nil || out.State != collections.ProviderFailed || out.Retryable {
		t.Fatalf("a final decline must not be retried: %+v %v", out, err)
	}
	if out, err := verify("reversed", ""); err != nil || out.State != collections.ProviderReversed || out.SucceededAmountKobo != 0 {
		t.Fatalf("a reversal must be recorded as evidence: %+v %v", out, err)
	}
	if _, err := verify("missing", ""); !errors.Is(err, collections.ErrCollectionNotFound) {
		t.Fatalf("a missing record was not recognised: %v", err)
	}
	unavailable := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			t.Error("a debit was sent without a readable authorization")
		}
		w.WriteHeader(503)
	})
	if _, err := unavailable.Submit(context.Background(), request); !errors.Is(err, collections.ErrNotSubmitted) {
		t.Fatalf("a debit that never left was not marked unsent: %v", err)
	}
}

func TestRefundAndDisputeEventsNameTheOriginalDebit(t *testing.T) {
	c := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("webhook must not contact provider") })
	for _, test := range []struct{ body, want string }{
		{`{"event":"refund.processed","data":{"transaction_reference":"kredit-1","domain":"test"}}`, "kredit-1"},
		{`{"event":"charge.dispute.create","data":{"transaction":{"reference":"kredit-2"},"domain":"test"}}`, "kredit-2"},
		{`{"event":"refund.processed","data":{"transaction_reference":"another-shop"}}`, ""},
		{`{"event":"refund.processed","data":{}}`, ""},
		{`{"event":"transfer.success","data":{"reference":"kredit-3"}}`, ""},
	} {
		m := hmac.New(sha512.New, []byte(c.secret))
		m.Write([]byte(test.body))
		n, err := c.ParseWebhook(hex.EncodeToString(m.Sum(nil)), []byte(test.body))
		if err != nil || n.Reference != test.want {
			t.Errorf("%s: %+v %v", test.body, n, err)
		}
	}
}
