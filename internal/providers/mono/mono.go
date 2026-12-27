// Package mono contains all Mono Sweep API and webhook vocabulary. Core Kredit
// packages only exchange provider-neutral mandates, debit requests, and events.
package mono

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"kredit/internal/collections"
	"kredit/internal/identifier"
	"kredit/internal/ledger"
	"kredit/internal/mandates"
)

const DefaultBaseURL = "https://api.withmono.com"

type CustomerResolver func(context.Context, string, string) (string, error)

type Client struct {
	accountName                                 string
	initiationDisabled                          bool
	live                                        bool
	baseURL, secret, webhookSecret, redirectURL string
	partial                                     bool
	resolve                                     CustomerResolver
	http                                        *http.Client
	now                                         func() time.Time
}

// New builds a sandbox client. Use NewLive for a deployment that is entitled to
// move real money; the two differ in which provider events they will accept.
func New(baseURL, secret, webhookSecret, redirectURL string, partial bool, resolver CustomerResolver) (*Client, error) {
	return newClient(baseURL, secret, webhookSecret, redirectURL, partial, resolver, false)
}

func newClient(baseURL, secret, webhookSecret, redirectURL string, partial bool, resolver CustomerResolver, live bool) (*Client, error) {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("mono HTTPS API endpoint is required")
	}
	if secret == "" || webhookSecret == "" || redirectURL == "" || resolver == nil {
		return nil, errors.New("mono secret, webhook secret, redirect URL, and customer resolver are required")
	}
	if strings.ContainsAny(secret+webhookSecret, "\r\n") {
		return nil, errors.New("mono credentials must not contain line breaks")
	}
	prefix := "test_sk_"
	if live {
		prefix = "live_sk_"
	}
	if !strings.HasPrefix(secret, prefix) {
		return nil, errors.New("mono secret key does not match this environment")
	}
	// The webhook secret is sent as a plain header, so only its length protects it.
	if live && len(webhookSecret) < 32 {
		return nil, errors.New("mono live webhook secret must have at least 32 characters")
	}
	redirect, err := url.Parse(redirectURL)
	if err != nil || redirect.Scheme != "https" || redirect.Hostname() == "" || redirect.User != nil || redirect.Fragment != "" {
		return nil, errors.New("mono HTTPS return URL is required")
	}
	return &Client{live: live, baseURL: strings.TrimRight(baseURL, "/"), secret: secret, webhookSecret: webhookSecret, redirectURL: redirectURL, partial: partial, resolve: resolver, http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, now: func() time.Time { return time.Now().UTC() }}, nil
}

// NewLive builds a client entitled to accept live provider events. It is the
// only constructor that will process a webhook whose live_mode is true, so a
// sandbox deployment can never act on production bank traffic and a production
// deployment is never silently limited to sandbox events.
func NewLive(baseURL, secret, webhookSecret, redirectURL string, partial bool, resolver CustomerResolver) (*Client, error) {
	return newClient(baseURL, secret, webhookSecret, redirectURL, partial, resolver, true)
}

// ReconciliationOnly returns an immutable configuration that can observe and
// cancel existing mandates, but cannot create customers, mandates or debits.
func (c *Client) ReconciliationOnly() *Client {
	copy := *c
	copy.initiationDisabled = true
	return &copy
}
func (c *Client) Name() string {
	if c.accountName != "" {
		return c.accountName
	}
	return "mono-sweep"
}
func (c *Client) WithAccountName(name string) *Client {
	copy := *c
	copy.accountName = name
	return &copy
}
func (c *Client) Capabilities() collections.Capabilities {
	return collections.Capabilities{ProviderSplit: !c.partial, MinimumAmountKobo: 20000, MaximumAmountKobo: 2500000000, AuthorizationSession: true, Recurring: true, Variable: true, MultiAccount: true, PartialRecovery: c.partial}
}

type envelope[T any] struct {
	Status    string    `json:"status"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
	Data      T         `json:"data"`
}
type mandateData struct {
	ID          string    `json:"id"`
	MandateID   string    `json:"mandate_id"`
	Status      string    `json:"status"`
	Reference   string    `json:"reference"`
	Amount      int64     `json:"amount"`
	Balance     int64     `json:"balance"`
	MandateType string    `json:"mandate_type"`
	DebitType   string    `json:"debit_type"`
	MonoURL     string    `json:"mono_url"`
	Approved    bool      `json:"approved"`
	Ready       bool      `json:"ready_to_debit"`
	Start       time.Time `json:"-"`
	End         time.Time `json:"-"`
	StartRaw    string    `json:"start_date"`
	EndRaw      string    `json:"end_date"`
}
type debitData struct {
	Currency        string `json:"currency"`
	LiveMode        bool   `json:"live_mode"`
	Amount          int64  `json:"amount"`
	Collected       int64  `json:"collected_amount"`
	Pending         int64  `json:"pending_amount"`
	Status          string `json:"status"`
	Mandate         string `json:"mandate"`
	Reference       string `json:"reference"`
	ReferenceNumber string `json:"reference_number"`
	ResponseCode    string `json:"response_code"`
	Message         string `json:"message"`
}

func (c *Client) CreateAuthorizationSession(ctx context.Context, in mandates.AuthorizationInput) (mandates.Mandate, error) {
	if c.initiationDisabled {
		return mandates.Mandate{}, errors.New("new Mono authorizations are disabled")
	}
	if strings.TrimSpace(in.UserID) == "" || strings.TrimSpace(in.BusinessID) == "" || strings.TrimSpace(in.Purpose) == "" || in.AmountCeiling <= 0 {
		return mandates.Mandate{}, errors.New("buyer, business, purpose, and positive mandate ceiling are required")
	}
	customer, err := c.resolve(ctx, in.UserID, in.BusinessID)
	if err != nil || customer == "" {
		return mandates.Mandate{}, errors.New("registered Mono customer binding is required")
	}
	start := c.now()
	end := start.AddDate(1, 0, 0)
	if in.RequiredUntil.After(end) {
		end = in.RequiredUntil.Add(24 * time.Hour)
	}
	reference := in.Reference
	if reference == "" {
		reference = strings.ReplaceAll(identifier.FromKey("mono-mandate", in.BusinessID+":"+in.Purpose), "-", "")
	}
	if !validReference(reference) {
		return mandates.Mandate{}, errors.New("valid authorization reference is required")
	}
	body := map[string]any{"amount": in.AmountCeiling, "type": "recurring-debit", "method": "mandate", "mandate_type": "sweep", "debit_type": "variable", "allow_partial_sweep": c.partial, "description": "Kredit trade credit repayments", "reference": reference, "redirect_url": c.redirectURL, "customer": map[string]string{"id": customer}, "start_date": lagosDate(start), "end_date": lagosDate(end), "meta": map[string]string{"kredit_business_id": in.BusinessID}}
	var out envelope[mandateData]
	if err = c.request(ctx, http.MethodPost, "/v2/payments/initiate", body, &out); err != nil {
		return mandates.Mandate{}, err
	}
	id := out.Data.MandateID
	if id == "" {
		id = out.Data.ID
	}
	if !successfulEnvelope(out.Status) || !validReference(id) || (out.Data.Reference != "" && out.Data.Reference != reference) || validateHostedAuthorizationURL(out.Data.MonoURL) != nil {
		return mandates.Mandate{}, errors.New("mono returned an incomplete mandate authorization")
	}
	return mandates.Mandate{ProviderAdapter: "mono", Reference: reference, SupplierOrganizationID: in.SupplierOrganizationID, Provider: c.Name(), ProviderID: id, UserID: in.UserID, BusinessID: in.BusinessID, Status: mandates.Pending, AmountCeiling: in.AmountCeiling, AuthorizationURL: out.Data.MonoURL, StartsAt: start, EndsAt: end, Variable: true, MultiAccount: true, PartialRecovery: c.partial, CreatedAt: c.now()}, nil
}
func (c *Client) GetMandate(ctx context.Context, id string) (mandates.Mandate, error) {
	if !validReference(id) {
		return mandates.Mandate{}, errors.New("valid mandate reference is required")
	}
	var out envelope[mandateData]
	if err := c.request(ctx, http.MethodGet, "/v3/payments/mandates/"+url.PathEscape(id), nil, &out); err != nil {
		return mandates.Mandate{}, err
	}
	d := out.Data
	if !successfulEnvelope(out.Status) || d.ID != id || d.Amount <= 0 || d.MandateType != "sweep" || d.DebitType != "variable" {
		return mandates.Mandate{}, errors.New("mono mandate identity or ceiling was not confirmed")
	}
	status := mandates.Pending
	switch strings.ToLower(d.Status) {
	case "cancelled":
		status = mandates.Cancelled
	case "paused", "suspended":
		status = mandates.Paused
	case "expired":
		status = mandates.Expired
	case "failed", "rejected":
		status = mandates.Failed
	}
	if status == mandates.Pending && strings.ToLower(d.Status) == "approved" && d.Approved && d.Ready {
		status = mandates.Active
	}
	start, err := parseMandateDate(d.StartRaw)
	if err != nil {
		return mandates.Mandate{}, err
	}
	end, err := parseMandateDate(d.EndRaw)
	if err != nil || (!start.IsZero() && !end.IsZero() && !end.After(start)) {
		return mandates.Mandate{}, errors.New("mono mandate validity dates are invalid")
	}
	if status == mandates.Active {
		if !end.IsZero() && !c.now().Before(end) {
			status = mandates.Expired
		} else if !start.IsZero() && c.now().Before(start) {
			status = mandates.Pending
		}
	}
	return mandates.Mandate{ProviderAdapter: "mono", Reference: d.Reference, Provider: c.Name(), ProviderID: id, Status: status, AmountCeiling: d.Amount, StartsAt: start, EndsAt: end, Variable: true, MultiAccount: true, PartialRecovery: c.partial}, nil
}
func (c *Client) CancelMandate(ctx context.Context, id, _ string) (mandates.Mandate, error) {
	if !validReference(id) {
		return mandates.Mandate{}, errors.New("valid mandate reference is required")
	}
	var out envelope[json.RawMessage]
	if err := c.request(ctx, http.MethodPatch, "/v3/payments/mandates/"+url.PathEscape(id)+"/cancel", nil, &out); err != nil {
		return mandates.Mandate{}, err
	}
	if !successfulEnvelope(out.Status) {
		return mandates.Mandate{}, errors.New("mono did not confirm mandate cancellation")
	}
	return mandates.Mandate{ProviderAdapter: "mono", Provider: c.Name(), ProviderID: id, Status: mandates.Cancelled}, nil
}
func (c *Client) RestoreAuthorization(context.Context, string) (mandates.Mandate, error) {
	return mandates.Mandate{}, errors.New("a cancelled Mono mandate requires fresh customer authorization")
}

func (c *Client) Submit(ctx context.Context, in collections.Request) (collections.Response, error) {
	if c.initiationDisabled {
		return collections.Response{}, collections.NotSubmitted(errors.New("new Mono collections are disabled"))
	}
	if in.AmountKobo < 20000 || in.AmountKobo > 2500000000 || in.Currency != "NGN" || !validReference(in.ExternalReference) {
		return collections.Response{}, collections.NotSubmitted(errors.New("kredit supports debits between NGN 200 and NGN 25 million with a valid reference"))
	}
	if !validReference(in.MandateReference) {
		return collections.Response{}, collections.NotSubmitted(errors.New("active provider mandate is required"))
	}
	narration := fmt.Sprintf("Kredit repayment Ref:%s", in.ExternalReference)
	body := map[string]any{"amount": in.AmountKobo, "reference": in.ExternalReference, "narration": narration}
	if route := in.SettlementRoute; route != nil {
		if route.Method != "" && route.Method != "provider_split" && route.Method != "reviewed_transfer" {
			return collections.Response{}, collections.NotSubmitted(errors.New("unsupported settlement routing method"))
		}
		if route.Method == "provider_split" {
			if c.partial || route.Provider != c.Name() || route.Connection != c.ConnectionIdentity() || route.NetAmountKobo <= 0 || route.FeeAmountKobo < 0 || route.NetAmountKobo+route.FeeAmountKobo != in.AmountKobo || !validReference(route.Destination) {
				return collections.Response{}, collections.NotSubmitted(errors.New("the original settlement account and exact split must match this collection"))
			}
			body["split"] = map[string]any{"type": "fixed", "fee_bearer": "business", "distribution": []map[string]any{{"account": route.Destination, "value": route.NetAmountKobo}}}
		}
	}
	var out envelope[debitData]
	if err := c.request(ctx, http.MethodPost, "/v3/payments/mandates/"+url.PathEscape(in.MandateReference)+"/debit", body, &out); err != nil {
		return collections.Response{}, err
	}
	if !successfulEnvelope(out.Status) || (out.Data.Reference != "" && out.Data.Reference != in.ExternalReference) || (out.Data.Mandate != "" && out.Data.Mandate != in.MandateReference) {
		return collections.Response{}, errors.New("mono did not confirm a matching debit response; reconciliation required")
	}
	return debitResponse(out.Data, in.MandateReference, in.ExternalReference, in.AmountKobo, c.live), nil
}
func (c *Client) Get(context.Context, string) (collections.Response, error) {
	return collections.Response{}, errors.New("mono debit lookup requires the persisted mandate and reference")
}
func (c *Client) GetByReference(ctx context.Context, in collections.Request) (collections.Response, error) {
	if !validReference(in.MandateReference) || !validReference(in.ExternalReference) || in.AmountKobo <= 0 || (in.Currency != "" && in.Currency != "NGN") {
		return collections.Response{}, errors.New("persisted NGN debit amount, mandate, and reference are required")
	}
	var out envelope[debitData]
	path := "/v3/payments/mandates/" + url.PathEscape(in.MandateReference) + "/debit/" + url.PathEscape(in.ExternalReference)
	if err := c.request(ctx, http.MethodGet, path, nil, &out); err != nil {
		return collections.Response{}, collections.CollectionLookupError(err)
	}
	if !successfulEnvelope(out.Status) || out.Data.Reference != in.ExternalReference || out.Data.Mandate != in.MandateReference {
		return collections.Response{}, errors.New("mono debit identity did not match the persisted request")
	}
	return debitResponse(out.Data, in.MandateReference, in.ExternalReference, in.AmountKobo, c.live), nil
}
func debitResponse(d debitData, mandate, reference string, requested ledger.Money, live bool) collections.Response {
	// Malformed monetary evidence is an unknown outcome, not a failed debit.
	// Keep reconciliation/reservation semantics rather than guessing a payment.
	if requested <= 0 || d.Amount < 0 || d.Collected < 0 || d.Pending < 0 || d.LiveMode != live || (d.Currency != "" && d.Currency != "NGN") {
		return collections.Response{State: collections.ProviderPending}
	}
	state := collections.ProviderPending
	amount := ledger.Money(d.Amount)
	if d.Collected > 0 {
		amount = ledger.Money(d.Collected)
	}
	switch strings.ToLower(d.Status) {
	case "successful":
		state = collections.ProviderSucceeded
	case "partial-debit-successful":
		state = collections.ProviderPartial
	case "failed":
		state = collections.ProviderFailed
	}
	// Timeout/duplicate/processing codes do not prove that money stayed put,
	// even when the envelope labels the attempt failed.
	if state == collections.ProviderFailed {
		switch strings.ToLower(d.ResponseCode) {
		case "01", "09", "26", "68", "94", "97", "m01":
			state = collections.ProviderPending
		}
	}
	// A final full-success result cannot also report an outstanding sweep.
	if state == collections.ProviderSucceeded && d.Pending > 0 {
		state = collections.ProviderPending
	}
	if state == collections.ProviderPartial {
		amount = ledger.Money(d.Collected)
	}
	if state == collections.ProviderFailed && d.Collected > 0 {
		state = collections.ProviderPartial
	}
	if state == collections.ProviderPending || state == collections.ProviderFailed {
		amount = 0
	}
	if (state == collections.ProviderSucceeded || state == collections.ProviderPartial) && (amount <= 0 || amount > requested) {
		state = collections.ProviderPending
		amount = 0
	}
	return collections.Response{State: state, ProviderCollectionID: mandate + ":" + reference, SucceededAmountKobo: amount, FailureCode: d.ResponseCode, Retryable: state == collections.ProviderFailed && retryableFailureCode(d.ResponseCode)}
}
func successfulEnvelope(status string) bool { return status == "successful" || status == "success" }

func validReference(value string) bool {
	return value != "" && len(value) <= 256 && strings.TrimSpace(value) == value && value != "." && value != ".." && !strings.ContainsAny(value, "/\\?#\x00\r\n")
}

// lagosDate names the calendar day in Nigeria, which is how the provider reads
// mandate start and end dates. The UTC date is still yesterday between 00:00
// and 01:00 in Lagos.
func lagosDate(t time.Time) string {
	return t.In(time.FixedZone("Africa/Lagos", 3600)).Format("2006-01-02")
}

func parseMandateDate(value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, errors.New("mono mandate validity dates are invalid")
}
func (c *Client) Sign(event collections.Webhook) string {
	event.Signature = ""
	encoded, _ := json.Marshal(event)
	mac := hmac.New(sha256.New, []byte(c.webhookSecret))
	mac.Write(encoded)
	return hex.EncodeToString(mac.Sum(nil))
}
func (c *Client) VerifyWebhook(event collections.Webhook) bool {
	return event.Signature != "" && hmac.Equal([]byte(event.Signature), []byte(c.Sign(event)))
} // Raw Mono payloads are verified and translated before this boundary.
func (c *Client) request(ctx context.Context, method, path string, input, output any) error {
	var body io.Reader
	if input != nil {
		b, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	r.Header.Set("mono-sec-key", c.secret)
	r.Header.Set("Accept", "application/json")
	if input != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(r)
	if err != nil {
		return errors.New("mono request outcome is unknown; reconcile before retrying")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return collections.ResponseError("mono", resp.StatusCode, resp.Body)
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(payload) > 1<<20 || json.Unmarshal(payload, output) != nil {
		return errors.New("mono returned an invalid response")
	}
	return nil
}
func (c *Client) VerifySecret(value string) bool {
	return value != "" && subtle.ConstantTimeCompare([]byte(value), []byte(c.webhookSecret)) == 1
}

// The default account limit is personal-account safe until a contracted corporate
// account classification is available. Never infer the account type from a name.
func retryableFailureCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "51", "61", "65", "91", "92":
		return true
	default:
		return false
	}
}
