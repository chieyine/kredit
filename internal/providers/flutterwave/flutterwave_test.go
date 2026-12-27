package flutterwave

import (
	"context"
	"encoding/json"
	"errors"
	"kredit/internal/collections"
	"kredit/internal/mandates"
	"kredit/internal/providers/bankdebit"
	"kredit/internal/settlement"
	"net/http"
	"net/http/httptest"
	"strings"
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
	store := &storeFixture{v: bankdebit.Enrollment{Provider: "flw-main", Reference: "local", State: "CONFIRMED", Input: mandates.AuthorizationInput{AmountCeiling: 100000}, Result: bankdebit.Result{Reference: "vendor-ref"}, Details: bankdebit.Details{Email: "buyer@example.test", AccountNumber: "0123456789", BankCode: "058"}}}
	c, e := New("flw-main", "FLWSECK_TEST-synthetic", strings.Repeat("s", 32), false, store)
	if e != nil {
		t.Fatal(e)
	}
	c.http.Transport = transport(handler)
	return c
}
func TestDebitRequiresActiveTokenAndKeepsExactAmount(t *testing.T) {
	for _, status := range []string{"APPROVED", "ACTIVE"} {
		t.Run(status, func(t *testing.T) {
			posts := 0
			c := setup(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"reference": "vendor-ref", "narration": "Kredit bank permission local", "status": status, "token": "private-token", "currency": "NGN", "amount": 1000, "start_date": time.Now().Add(-time.Hour), "end_date": time.Now().Add(time.Hour)}})
					return
				}
				posts++
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["amount"] != 123.45 || body["tx_ref"] != "saved-ref" || body["type"] != "account" {
					t.Errorf("incorrect debit payload: %v", body)
				}
				_, _ = w.Write([]byte(`{"status":"success","data":{"status":"successful"}}`))
			})
			out, e := c.Submit(context.Background(), collections.Request{ExternalReference: "saved-ref", MandateReference: "local", AmountKobo: 12345, Currency: "NGN"})
			if status == "APPROVED" {
				if e == nil || posts != 0 {
					t.Fatal("debited before activation")
				}
			} else if e != nil || posts != 1 || out.State != collections.ProviderPending || out.SucceededAmountKobo != 0 {
				t.Fatalf("%+v %v", out, e)
			}
		})
	}
}
func TestPaymentVerificationRejectsDifferentBankAndAmounts(t *testing.T) {
	for _, field := range []string{"valid", "amount", "reference", "account", "bank", "currency"} {
		t.Run(field, func(t *testing.T) {
			c := setup(t, func(w http.ResponseWriter, r *http.Request) {
				data := map[string]any{"tx_ref": "saved-ref", "amount": 123.45, "currency": "NGN", "status": "successful", "payment_type": "account", "auth_model": "EMANDATE", "customer": map[string]string{"email": "buyer@example.test"}, "account": map[string]string{"account_number": "0123456789", "bank_code": "058"}}
				switch field {
				case "amount":
					data["amount"] = 123.46
				case "reference":
					data["tx_ref"] = "other"
				case "account":
					data["account"] = map[string]string{"account_number": "9876543210", "bank_code": "058"}
				case "bank":
					data["account"] = map[string]string{"account_number": "0123456789", "bank_code": "044"}
				case "currency":
					data["currency"] = "USD"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": data})
			})
			out, e := c.GetByReference(context.Background(), collections.Request{ExternalReference: "saved-ref", MandateReference: "local", AmountKobo: 12345, Currency: "NGN"})
			if field == "valid" {
				if e != nil || out.SucceededAmountKobo != 12345 || out.SettlementState != collections.ProviderSettlementPending {
					t.Fatalf("%+v %v", out, e)
				}
			} else if e == nil {
				t.Fatal("mismatched payment accepted")
			}
		})
	}
}
func TestNativeWebhookRejectsWrongSecret(t *testing.T) {
	c := setup(t, nil)
	raw := []byte(`{"event":"charge.completed","data":{"tx_ref":"saved"}}`)
	headers := http.Header{"Verif-Hash": []string{c.webhookSecret}}
	if _, e := c.ParseNotice(headers, raw); e != nil {
		t.Fatal(e)
	}
	headers.Set("verif-hash", "wrong")
	if _, e := c.ParseNotice(headers, raw); e == nil {
		t.Fatal("accepted unauthenticated event")
	}
}

func TestRefundEventsNameKreditsOwnDebit(t *testing.T) {
	c := setup(t, nil)
	for body, want := range map[string]string{
		`{"event":"refund.completed","data":{"tx_ref":"kredit-1"}}`:     "kredit-1",
		`{"event":"refund.completed","data":{"tx_ref":"another-shop"}}`: "",
		`{"event":"transfer.completed","data":{"reference":"x"}}`:       "",
	} {
		n, err := c.ParseNotice(http.Header{"Verif-Hash": []string{c.webhookSecret}}, []byte(body))
		if err != nil || n.PaymentReference != want {
			t.Errorf("%s: %+v %v", body, n, err)
		}
	}
}

func TestPermissionEventsFromOtherProductsAreIgnored(t *testing.T) {
	c := setup(t, nil)
	for narration, want := range map[string]string{"Kredit bank permission abc": "abc", "Another shop": ""} {
		n, err := c.ParseNotice(http.Header{"Verif-Hash": []string{c.webhookSecret}}, []byte(`{"event":"account.tokenize","data":{"narration":"`+narration+`"}}`))
		if err != nil || n.MandateReference != want || (want == "" && n.EventID != "") {
			t.Errorf("%s: %+v %v", narration, n, err)
		}
	}
}

func TestDotReferenceNeverReachesAnotherEndpoint(t *testing.T) {
	c := setup(t, func(_ http.ResponseWriter, r *http.Request) { t.Errorf("called %s", r.URL) })
	c.store.(*storeFixture).v.Result.Reference = ".."
	if _, err := c.GetMandate(t.Context(), "local"); err == nil {
		t.Fatal("dot reference was looked up")
	}
	if _, err := c.CancelMandate(t.Context(), "local", "withdrawn"); err == nil {
		t.Fatal("dot reference was cancelled")
	}
}

type beginFixture struct{ storeFixture }

func (s *beginFixture) Begin(context.Context, string, string, string, bankdebit.Details) (bankdebit.Enrollment, error) {
	return s.v, nil
}
func (s *beginFixture) Confirm(context.Context, bankdebit.Enrollment, bankdebit.Result) error {
	return nil
}

func TestPermissionNeverExceedsTheLongestAllowedPeriod(t *testing.T) {
	required := time.Now().Add(maximumPermission - time.Hour)
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		end, err := time.Parse(time.RFC3339, body["end_date"].(string))
		if err != nil || end.After(time.Now().Add(maximumPermission)) || end.Before(required.Truncate(time.Second)) {
			t.Errorf("end date %v does not fit", body["end_date"])
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"reference":"vendor-ref","currency":"NGN","amount":1000,"mandate_consent":{"bank_name":"Bank","account_name":"Name","account_number":"0123456789","amount":50}}}`))
	})
	c.store = &beginFixture{storeFixture{v: bankdebit.Enrollment{Reference: "local", Input: mandates.AuthorizationInput{AmountCeiling: 100000, RequiredUntil: required}}}}
	if _, err := c.CompleteEnrollment(t.Context(), "local", "buyer", bankdebit.Details{BankCode: "058"}); err != nil {
		t.Fatal(err)
	}
}

func TestSellerPayoutsUseTheFullBankListAndSeparateLookupFailures(t *testing.T) {
	created := 0
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/banks/NG":
			_, _ = w.Write([]byte(`{"status":"success","data":[{"id":1,"code":"090267","name":"Payout only bank"},{"id":2,"code":"","name":"Broken"}]}`))
		case "/v3/accounts/resolve":
			w.WriteHeader(400)
		default:
			created++
		}
	})
	banks, err := c.ForSettlement().Banks(t.Context())
	if err != nil || len(banks) != 1 || banks[0].Code != "090267" {
		t.Fatalf("%+v %v", banks, err)
	}
	in := settlement.Input{Reference: "r", OrganizationID: "o", BankCode: "058", AccountNumber: "0123456789", BusinessName: "Seller", Phone: "08012345678", Email: "seller@example.test"}
	if _, err := c.CreateDestination(t.Context(), in); !errors.Is(err, settlement.ErrNotCreated) || created != 0 {
		t.Fatalf("a failed account lookup was called uncertain: %v", err)
	}
	in.Email = "not an email"
	if _, err := c.CreateDestination(t.Context(), in); !errors.Is(err, settlement.ErrNotCreated) || created != 0 {
		t.Fatalf("invalid email was sent: %v", err)
	}
}
