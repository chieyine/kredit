package mono

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kredit/internal/collections"
	"kredit/internal/mandates"
)

func testClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	client, err := New(server.URL, "test_sk_fixture", "fixture-webhook-secret", "https://kredit.example/return", true, func(context.Context, string, string) (string, error) { return "customer-reference", nil })
	if err != nil {
		t.Fatal(err)
	}
	client.http.Transport = server.Client().Transport
	return client
}
func TestVariableSweepAuthorizationIsPending(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v2/payments/initiate" || r.Header.Get("mono-sec-key") != "test_sk_fixture" {
			t.Errorf("invalid mandate request")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Fatal("invalid JSON")
		}
		if body["mandate_type"] != "sweep" || body["debit_type"] != "variable" || body["allow_partial_sweep"] != true || body["amount"] != float64(50000000) {
			t.Errorf("wrong variable sweep body: %v", body)
		}
		if _, ok := body["bvn"]; ok {
			t.Error("mandate should delegate BVN entry to hosted flow")
		}
		if _, err := w.Write([]byte(`{"status":"successful","data":{"mandate_id":"mmc_test","mono_url":"https://authorise.mono.co/test"}}`)); err != nil {
			t.Error(err)
		}
	})
	m, err := c.CreateAuthorizationSession(context.Background(), mandates.AuthorizationInput{UserID: "buyer", BusinessID: "business", AmountCeiling: 50000000, Purpose: "invoice"})
	if err != nil || m.Status != mandates.Pending || m.AuthorizationURL == "" || m.AmountCeiling != 50000000 {
		t.Fatalf("mandate=%+v err=%v", m, err)
	}
}
func TestActivationRequiresReadyFlag(t *testing.T) {
	for _, tc := range []struct {
		status string
		ready  bool
		want   mandates.Status
	}{{"approved", false, mandates.Pending}, {"approved", true, mandates.Active}, {"cancelled", true, mandates.Cancelled}, {"expired", false, mandates.Expired}} {
		t.Run(tc.status+map[bool]string{true: "-ready", false: "-not-ready"}[tc.ready], func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewEncoder(w).Encode(map[string]any{"status": "successful", "data": map[string]any{"id": "mmc_test", "mandate_type": "sweep", "debit_type": "variable", "status": tc.status, "approved": true, "ready_to_debit": tc.ready, "amount": 50000000}}); err != nil {
					t.Error(err)
				}
			})
			m, err := c.GetMandate(context.Background(), "mmc_test")
			if err != nil || m.Status != tc.want {
				t.Fatalf("got %s err=%v", m.Status, err)
			}
		})
	}
}
func TestPartialSweepUsesCollectedAmountNotRequestedAmount(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/payments/mandates/mmc_test/debit" {
			t.Errorf("wrong path %s", r.URL.Path)
		}
		if _, err := w.Write([]byte(`{"status":"successful","data":{"status":"partial-debit-successful","amount":50000000,"collected_amount":30000000,"pending_amount":20000000}}`)); err != nil {
			t.Error(err)
		}
	})
	out, err := c.Submit(context.Background(), collections.Request{MandateReference: "mmc_test", ExternalReference: "kredit-test", AmountKobo: 50000000, Currency: "NGN"})
	if err != nil || out.State != collections.ProviderPartial || out.SucceededAmountKobo != 30000000 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestDebitResultsMatchConfiguredEnvironment(t *testing.T) {
	for _, live := range []bool{false, true} {
		for _, responseLive := range []bool{false, true} {
			c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
				if err := json.NewEncoder(w).Encode(map[string]any{
					"status": "successful",
					"data":   map[string]any{"status": "successful", "amount": 100000, "mandate": "mmc_test", "reference": "kredit-test", "live_mode": responseLive, "currency": "NGN"},
				}); err != nil {
					t.Error(err)
				}
			})
			c.live = live
			input := collections.Request{MandateReference: "mmc_test", ExternalReference: "kredit-test", AmountKobo: 100000, Currency: "NGN"}
			for _, operation := range []func(context.Context, collections.Request) (collections.Response, error){c.Submit, c.GetByReference} {
				result, err := operation(context.Background(), input)
				if err != nil {
					t.Fatal(err)
				}
				if live == responseLive {
					if result.State != collections.ProviderSucceeded || result.SucceededAmountKobo != 100000 {
						t.Fatalf("matching environment was not credited: live=%v result=%+v", live, result)
					}
				} else if result.State != collections.ProviderPending || result.SucceededAmountKobo != 0 {
					t.Fatalf("foreign environment credited money: live=%v responseLive=%v result=%+v", live, responseLive, result)
				}
			}
		}
	}
}

func TestUnknownOrMalformedOutcomesDoNotCreditMoney(t *testing.T) {
	for _, d := range []debitData{{Status: "successful", Amount: 50000000, Currency: "USD"}, {Status: "successful", Amount: 50000000, LiveMode: true}, {Status: "processing", Amount: 50000000}, {Status: "unrecognized", Amount: 50000000}, {Status: "successful"}, {Status: "partial-debit-successful", Amount: 50000000}, {Status: "successful", Amount: 60000000}} {
		out := debitResponse(d, "mandate", "reference", 50000000, false)
		if out.State != collections.ProviderPending || out.SucceededAmountKobo != 0 {
			t.Errorf("unsafe outcome %+v", out)
		}
	}
}
func TestWebhookAuthenticationAndSensitiveDataDiscard(t *testing.T) {
	c := testClient(t, func(http.ResponseWriter, *http.Request) {})
	raw := []byte(`{"event_id":"evt-1","event":"events.mandates.debit.successful","data":{"mandate":"mmc_test","reference_number":"kredit-test","amount":50000000,"bvn":"12345678901","account_details":{"account_number":"0123456789"}}}`)
	if _, err := c.ParseWebhook("bad", raw); err == nil {
		t.Fatal("accepted forged webhook")
	}
	event, err := c.ParseWebhook("fixture-webhook-secret", raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(event)
	if strings.Contains(string(encoded), "12345678901") || strings.Contains(string(encoded), "0123456789") || strings.Contains(string(encoded), "amount") {
		t.Fatal("sensitive or non-authoritative payload persisted")
	}
	again, _ := c.ParseWebhook("fixture-webhook-secret", raw)
	if again != event {
		t.Fatal("duplicate webhook changed identity")
	}
	signed := collections.Webhook{EventID: "a", ExternalReference: "b", State: collections.ProviderSucceeded, SucceededAmountKobo: 10}
	signed.Signature = c.Sign(signed)
	if !c.VerifyWebhook(signed) {
		t.Fatal("internal signature invalid")
	}
	signed.ProviderCollectionID = "tampered"
	if c.VerifyWebhook(signed) {
		t.Fatal("tampered financial identity verified")
	}
}
func TestReferenceLookupWorksWithoutSubmissionResponse(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v3/payments/mandates/mmc_test/debit/kredit-test" {
			t.Errorf("bad lookup path")
		}
		if _, err := w.Write([]byte(`{"status":"successful","data":{"status":"successful","amount":50000000,"mandate":"mmc_test","reference":"kredit-test"}}`)); err != nil {
			t.Error(err)
		}
	})
	out, err := c.GetByReference(context.Background(), collections.Request{MandateReference: "mmc_test", ExternalReference: "kredit-test", AmountKobo: 50000000})
	if err != nil || out.State != collections.ProviderSucceeded {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}
func TestProviderErrorsDoNotExposeRestrictedValues(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		if _, err := w.Write([]byte(`{"bvn":"12345678901","message":"secret credential"}`)); err != nil {
			t.Error(err)
		}
	})
	_, err := c.GetMandate(context.Background(), "mmc_test")
	if err == nil || strings.Contains(err.Error(), "12345678901") || strings.Contains(err.Error(), "secret credential") {
		t.Fatalf("unsafe error: %v", err)
	}
}
func TestCustomerResponseOnlyReturnsReference(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"status":"successful","data":{"id":"customer-reference","bvn":"12345678901","identification_no":"12345678901"}}`)); err != nil {
			t.Error(err)
		}
	})
	id, err := c.CreateCustomer(context.Background(), CustomerInput{FirstName: "Test", LastName: "Buyer", Email: "buyer@example.test", Phone: "08000000000", Address: "Test", BVN: "12345678901", ConsentVersion: "v1"})
	if err != nil || id != "customer-reference" {
		t.Fatalf("id=%s err=%v", id, err)
	}
}

func TestReconciliationModeRejectsNewMoneyActionsButAllowsLookup(t *testing.T) {
	calls := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if _, err := w.Write([]byte(`{"status":"successful","data":{"id":"mmc_test","mandate_type":"sweep","debit_type":"variable","status":"approved","approved":true,"ready_to_debit":true,"amount":50000000}}`)); err != nil {
			t.Error(err)
		}
	}).ReconciliationOnly()
	if _, err := c.CreateCustomer(context.Background(), CustomerInput{}); err == nil {
		t.Fatal("customer creation permitted")
	}
	if _, err := c.CreateAuthorizationSession(context.Background(), mandates.AuthorizationInput{}); err == nil {
		t.Fatal("new authorization permitted")
	}
	if _, err := c.Submit(context.Background(), collections.Request{}); err == nil {
		t.Fatal("new debit permitted")
	}
	if calls != 0 {
		t.Fatal("provider called for disabled mutation")
	}
	if _, err := c.GetMandate(context.Background(), "mmc_test"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("reconciliation did not reach provider")
	}
}

func TestCustomerRecoveryRequiresUnmaskedMatchingReferenceEvidence(t *testing.T) {
	for _, body := range []string{`{"status":"successful","data":{"id":"other","bvn":"12345678901"}}`, `{"status":"successful","data":{"id":"customer-reference","bvn":"*******8901"}}`} {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/v2/customers/customer-reference" {
				t.Error("incorrect recovery request")
			}
			_, _ = w.Write([]byte(body))
		})
		if _, err := c.CustomerIdentity(context.Background(), "customer-reference"); err == nil {
			t.Fatal("inadequate evidence accepted")
		}
	}
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"successful","data":{"id":"customer-reference","identification_type":"bvn","identification_no":"12345678901"}}`))
	})
	if identity, err := c.CustomerIdentity(context.Background(), "customer-reference"); err != nil || identity != "12345678901" {
		t.Fatalf("expected verified transient identity: %v", err)
	}
}

func TestClientsRefuseTheOtherEnvironmentAndWeakSettings(t *testing.T) {
	resolve := func(context.Context, string, string) (string, error) { return "", nil }
	long := strings.Repeat("w", 32)
	for _, test := range []struct {
		name, key, hook, redirect string
		live, ok                  bool
	}{
		{"sandbox", "test_sk_a", "short", "https://kredit.example/x", false, true},
		{"live", "live_sk_a", long, "https://kredit.example/x", true, true},
		{"live with sandbox key", "test_sk_a", long, "https://kredit.example/x", true, false},
		{"sandbox with live key", "live_sk_a", long, "https://kredit.example/x", false, false},
		{"weak live webhook", "live_sk_a", "short", "https://kredit.example/x", true, false},
		{"line break", "test_sk_a\r\nX: y", long, "https://kredit.example/x", false, false},
		{"no host", "test_sk_a", long, "https://:443/x", false, false},
	} {
		build := New
		if test.live {
			build = NewLive
		}
		c, err := build("", test.key, test.hook, test.redirect, false, resolve)
		if (err == nil) != test.ok || (err == nil && c.live != test.live) {
			t.Errorf("%s: %v", test.name, err)
		}
	}
}

func TestCancellationAcceptsBothSuccessWords(t *testing.T) {
	for status, ok := range map[string]bool{"success": true, "successful": true, "failed": false} {
		c := testClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"status":"` + status + `"}`)) })
		if _, err := c.CancelMandate(t.Context(), "mandate", ""); (err == nil) != ok {
			t.Errorf("%s: %v", status, err)
		}
	}
}

func TestCustomerDetailsAreCheckedBeforeRegistration(t *testing.T) {
	good := CustomerInput{FirstName: "Ada", LastName: "Trading", Email: "ada@example.test", Phone: "+2348012345678", Address: strings.Repeat("\u1ecd", 100), BVN: "12345678901", ConsentVersion: "v1"}
	if _, err := ValidateCustomerInput(good); err != nil {
		t.Fatalf("a hundred letters were counted as bytes: %v", err)
	}
	for name, change := range map[string]func(*CustomerInput){
		"email":        func(in *CustomerInput) { in.Email = "ada" },
		"named email":  func(in *CustomerInput) { in.Email = "Ada <ada@example.test>" },
		"phone":        func(in *CustomerInput) { in.Phone = "0801-234" },
		"long address": func(in *CustomerInput) { in.Address += "x" },
		"long name":    func(in *CustomerInput) { in.LastName = strings.Repeat("x", 101) },
	} {
		in := good
		change(&in)
		if _, err := ValidateCustomerInput(in); err == nil {
			t.Errorf("invalid %s accepted", name)
		}
	}
}
