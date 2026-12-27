package monnify

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"kredit/internal/collections"
	"kredit/internal/mandates"
	"kredit/internal/providers/bankdebit"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type storeFixture struct {
	bankdebit.RecoveryStore
	v bankdebit.Enrollment
}

func (s *storeFixture) Load(context.Context, string, string) (bankdebit.Enrollment, error) {
	return s.v, nil
}

type transport http.HandlerFunc

func (h transport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h(w, r)
	return w.Result(), nil
}
func setup(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	store := &storeFixture{v: bankdebit.Enrollment{Provider: "monnify-main", Reference: "local", State: "CONFIRMED", Input: mandates.AuthorizationInput{AmountCeiling: 100000}, Result: bankdebit.Result{Reference: "local"}, Details: bankdebit.Details{Email: "buyer@example.test", AccountNumber: "0123456789", BankCode: "058"}}}
	c, e := New("monnify-main", "synthetic-key", "synthetic-secret", "contract", "https://kredit.ng/buyer/mandates", false, store)
	if e != nil {
		t.Fatal(e)
	}
	c.token = "temporary"
	c.expires = time.Now().Add(time.Hour)
	c.http.Transport = transport(handler)
	return c
}
func mandateJSON(w http.ResponseWriter) {
	_ = json.NewEncoder(w).Encode(map[string]any{"requestSuccessful": true, "responseCode": "0", "responseBody": []any{map[string]any{"mandateReference": "local", "mandateCode": "CODE", "mandateStatus": "ACTIVATED", "mandateAmount": 1000, "contractCode": "contract", "customerEmailAddress": "buyer@example.test", "customerAccountNumber": "0123456789", "customerAccountBankCode": "058", "startDate": time.Now().Add(-time.Hour).Format(time.RFC3339), "endDate": time.Now().Add(time.Hour).Format(time.RFC3339)}}})
}
func TestDebitUsesPublishedSchemaAndExactNaira(t *testing.T) {
	posts := 0
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			mandateJSON(w)
			return
		}
		posts++
		if r.URL.Path != "/api/v1/direct-debit/mandate/debit" {
			t.Fatal("wrong endpoint")
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["debitAmount"] != 123.45 || body["mandateCode"] != "CODE" || body["customerEmail"] != "buyer@example.test" || body["paymentReference"] != "saved-ref" || body["amount"] != nil {
			t.Fatalf("incorrect debit contract: %v", body)
		}
		_, _ = w.Write([]byte(`{"requestSuccessful":true,"responseCode":"0","responseBody":{"transactionStatus":"PENDING"}}`))
	})
	out, e := c.Submit(context.Background(), collections.Request{MandateReference: "local", ExternalReference: "saved-ref", AmountKobo: 12345, Currency: "NGN"})
	if e != nil || posts != 1 || out.State != collections.ProviderPending || out.SucceededAmountKobo != 0 {
		t.Fatalf("%+v %v", out, e)
	}
}
func TestStatusLookupBindsOriginalMandate(t *testing.T) {
	for _, field := range []string{"valid", "amount", "reference", "mandate"} {
		t.Run(field, func(t *testing.T) {
			c := setup(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/direct-debit/mandate/" {
					mandateJSON(w)
					return
				}
				if r.URL.Query().Get("paymentReference") != "saved-ref" {
					t.Fatal("wrong reference lookup")
				}
				data := map[string]any{"transactionStatus": "PAID", "paymentReference": "saved-ref", "debitAmount": 123.45, "mandateCode": "CODE"}
				switch field {
				case "amount":
					data["debitAmount"] = 123.46
				case "reference":
					data["paymentReference"] = "other"
				case "mandate":
					data["mandateCode"] = "other"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"requestSuccessful": true, "responseCode": "0", "responseBody": data})
			})
			out, e := c.GetByReference(context.Background(), collections.Request{MandateReference: "local", ExternalReference: "saved-ref", AmountKobo: 12345, Currency: "NGN"})
			if field == "valid" {
				if e != nil || out.SucceededAmountKobo != 12345 || out.SettlementState != collections.ProviderSettlementPending {
					t.Fatalf("%+v %v", out, e)
				}
			} else if e == nil {
				t.Fatal("mismatched debit accepted")
			}
		})
	}
}

func TestReversalEventsNameKreditsOwnDebit(t *testing.T) {
	c := setup(t, nil)
	for _, test := range []struct{ body, want string }{
		{`{"eventType":"SUCCESSFUL_TRANSACTION","eventData":{"paymentReference":"saved"}}`, "saved"},
		{`{"eventType":"SUCCESSFUL_REFUND","eventData":{"paymentReference":"kredit-1"}}`, "kredit-1"},
		{`{"eventType":"SUCCESSFUL_REFUND","eventData":{"paymentReference":"another-shop"}}`, ""},
		{`{"eventType":"SETTLEMENT","eventData":{}}`, ""},
	} {
		m := hmac.New(sha512.New, []byte(c.secret))
		m.Write([]byte(test.body))
		headers := http.Header{}
		headers.Set("monnify-signature", hex.EncodeToString(m.Sum(nil)))
		n, err := c.ParseNotice(headers, []byte(test.body))
		if err != nil || n.PaymentReference != test.want {
			t.Errorf("%s: %+v %v", test.body, n, err)
		}
	}
}

func TestKeyForTheOtherEnvironmentIsRefused(t *testing.T) {
	for _, test := range []struct {
		key, callback string
		live, ok      bool
	}{
		{"MK_TEST_A", "https://kredit.ng/x", false, true},
		{"MK_PROD_A", "https://kredit.ng/x", true, true},
		{"MK_TEST_A", "https://kredit.ng/x", true, false},
		{"MK_PROD_A", "https://kredit.ng/x", false, false},
		{"MK_TEST_A", "https://:443/x", false, false},
		{"MK_TEST_A", "https://kredit.ng/x#part", false, false},
	} {
		if _, err := New("m", test.key, "secret", "contract", test.callback, test.live, &storeFixture{}); (err == nil) != test.ok {
			t.Errorf("%+v: %v", test, err)
		}
	}
}

func TestRefusedTokenIsReplacedOnlyForReads(t *testing.T) {
	logins, reads, debits := 0, 0, 0
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/login" {
			logins++
			_, _ = w.Write([]byte(`{"requestSuccessful":true,"responseCode":"0","responseBody":{"accessToken":"fresh","expiresIn":3600}}`))
			return
		}
		if r.Method == "GET" {
			reads++
			if r.Header.Get("Authorization") != "Bearer fresh" {
				w.WriteHeader(401)
				return
			}
			mandateJSON(w)
			return
		}
		debits++
		w.WriteHeader(401)
	})
	if _, err := c.GetMandate(t.Context(), "local"); err != nil || logins != 1 || reads != 2 {
		t.Fatalf("read was not retried once: %v logins=%d reads=%d", err, logins, reads)
	}
	_, err := c.Submit(t.Context(), collections.Request{MandateReference: "local", ExternalReference: "saved-ref", AmountKobo: 12345, Currency: "NGN"})
	if err == nil || debits != 1 {
		t.Fatalf("debit was sent %d times: %v", debits, err)
	}
}

func TestSlowSignInDoesNotHoldOtherCallers(t *testing.T) {
	release, logins := make(chan struct{}), atomic.Int32{}
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/login" {
			logins.Add(1)
			<-release
			_, _ = w.Write([]byte(`{"requestSuccessful":true,"responseCode":"0","responseBody":{"accessToken":"fresh","expiresIn":3600}}`))
			return
		}
		mandateJSON(w)
	})
	c.token = ""
	first := make(chan error, 1)
	go func() { _, err := c.GetMandate(context.Background(), "local"); first <- err }()
	hurried, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.GetMandate(hurried, "local"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("caller waited past its deadline: %v", err)
	}
	close(release)
	if err := <-first; err != nil || logins.Load() != 1 {
		t.Fatalf("shared sign-in: %v logins=%d", err, logins.Load())
	}
}

func TestUnknownBankIsRefusedBeforeTheSavedRequestStarts(t *testing.T) {
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/banks" {
			t.Errorf("called %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"requestSuccessful":true,"responseCode":"0","responseBody":[{"code":"058","name":"GTBank"}]}`))
	})
	// The store has no Begin, so reaching it would panic.
	if _, err := c.CompleteEnrollment(t.Context(), "local", "buyer", bankdebit.Details{BankCode: "999"}); err == nil {
		t.Fatal("unlisted bank accepted")
	}
}

func TestDatesWithoutOffsetNeverLengthenPermission(t *testing.T) {
	start, e1 := startDate("2026-01-02T10:00:00")
	end, e2 := endDate("2026-01-02T10:00:00")
	if e1 != nil || e2 != nil || !start.Equal(time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)) || !end.Equal(time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("start=%v end=%v %v %v", start, end, e1, e2)
	}
	if exact, err := endDate("2026-01-02T10:00:00Z"); err != nil || !exact.Equal(start) {
		t.Fatalf("a stated offset was changed: %v %v", exact, err)
	}
}
