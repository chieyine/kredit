package paystack

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"kredit/internal/settlement"
)

func TestBankListFollowsEveryPage(t *testing.T) {
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("use_cursor") != "true" {
			t.Error("cursor paging not requested")
		}
		if r.URL.Query().Get("next") == "" {
			_, _ = w.Write([]byte(`{"status":true,"data":[{"code":"058","name":"GTBank"}],"meta":{"next":"page two","perPage":100}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":true,"data":[{"code":"058","name":"GTBank"},{"code":"50211","name":"Kuda"}],"meta":{"next":null}}`))
	})
	banks, err := c.Banks(t.Context())
	if err != nil || len(banks) != 2 || banks[1].Code != "50211" {
		t.Fatalf("%+v %v", banks, err)
	}
	endless := fixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":true,"data":[{"code":"058","name":"GTBank"}],"meta":{"next":"same"}}`))
	})
	if _, err := endless.Banks(t.Context()); err == nil {
		t.Fatal("an endless list was reported as complete")
	}
}

func TestSubaccountErrorsSayWhetherAnythingWasCreated(t *testing.T) {
	in := settlement.Input{Reference: "r", OrganizationID: "o", BankCode: "058", AccountNumber: "0123456789", BusinessName: "Seller"}
	for _, test := range []struct {
		name, email, created string
		resolve, creates     int
		want                 error
	}{
		{name: "spacing and case differ", created: "ada  TRADER", resolve: 200, creates: 1},
		{name: "another holder", created: "SOMEONE ELSE", resolve: 200, creates: 1, want: settlement.ErrUnknown},
		{name: "lookup refused", resolve: 422, want: settlement.ErrNotCreated},
		{name: "invalid email", email: "nope", resolve: 200, want: settlement.ErrNotCreated},
	} {
		t.Run(test.name, func(t *testing.T) {
			creates := 0
			c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/bank/resolve" {
					w.WriteHeader(test.resolve)
					_, _ = w.Write([]byte(`{"status":true,"data":{"account_number":"0123456789","account_name":"Ada Trader"}}`))
					return
				}
				creates++
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if _, sent := body["primary_contact_email"]; sent {
					t.Error("an empty email was sent")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"status": true, "data": map[string]string{"subaccount_code": "ACCT_1", "account_number": "0123456789", "account_name": test.created, "currency": "NGN", "domain": "test"}})
			})
			in.Email = test.email
			_, err := c.CreateDestination(t.Context(), in)
			if !errors.Is(err, test.want) || creates != test.creates {
				t.Fatalf("err=%v creates=%d", err, creates)
			}
		})
	}
}

func TestDotReferencesAreRefused(t *testing.T) {
	c := fixture(t, func(_ http.ResponseWriter, r *http.Request) { t.Errorf("called %s", r.URL) })
	if _, err := c.GetMandate(t.Context(), ".."); err == nil {
		t.Fatal("dot reference was looked up")
	}
}
