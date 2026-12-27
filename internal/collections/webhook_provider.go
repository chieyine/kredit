package collections

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"kredit/internal/ledger"
	"kredit/internal/platform/httpjson"
)

// WebhookProvider is the certified-provider connector boundary. Vendor SDKs
// stay behind the connector and the core receives one stable money contract.
type WebhookProvider struct {
	name, endpoint, token, secret string
	client                        *http.Client
}

func NewWebhookProvider(name, endpoint, token, secret string) (*WebhookProvider, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("valid collection connector endpoint is required")
	}
	host := strings.ToLower(parsed.Hostname())
	if parsed.Scheme == "http" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return nil, errors.New("collection connector endpoint must use HTTPS outside loopback")
	}
	if name == "" || strings.Contains(strings.ToLower(name), "mock") || token == "" || secret == "" {
		return nil, errors.New("certified collection provider, token, and webhook secret are required")
	}
	return &WebhookProvider{name: name, endpoint: strings.TrimRight(endpoint, "/"), token: token, secret: secret, client: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (p *WebhookProvider) Name() string { return p.name }
func (p *WebhookProvider) Capabilities() Capabilities {
	return Capabilities{ProviderSplit: true, AuthorizationSession: true, OneTime: true, Recurring: true, Variable: true, Settlement: true, Reversal: true}
}
func (p *WebhookProvider) Submit(ctx context.Context, input Request) (Response, error) {
	if input.SettlementRoute != nil && input.SettlementRoute.Provider != p.name {
		// A destination registered with another provider means nothing here.
		input.SettlementRoute = nil
	}
	var result Response
	err := p.request(ctx, http.MethodPost, "/collections", input, &result)
	if err == nil && (result.State == "" || result.ProviderCollectionID == "") {
		err = errors.New("collection connector returned an incomplete response")
	}
	return result, err
}
func (p *WebhookProvider) Get(ctx context.Context, id string) (Response, error) {
	if strings.TrimSpace(id) == "" {
		return Response{}, errors.New("provider collection id is required")
	}
	var result Response
	err := p.request(ctx, http.MethodGet, "/collections/"+url.PathEscape(id), nil, &result)
	if err == nil && result.ProviderCollectionID != id {
		err = errors.New("collection connector returned a mismatched collection")
	}
	return result, CollectionLookupError(err)
}

// GetByReference recovers a debit whose submission response was lost, when
// Kredit holds only the reference it sent. The connector must echo the original
// request, so a different debit can never settle this one.
func (p *WebhookProvider) GetByReference(ctx context.Context, input Request) (Response, error) {
	if input.CollectionReference != "" {
		return p.Get(ctx, input.CollectionReference)
	}
	if strings.TrimSpace(input.ExternalReference) == "" {
		return Response{}, errors.New("original collection reference is required")
	}
	var found struct {
		Response
		ExternalReference string
		MandateReference  string
		AmountKobo        ledger.Money
		Currency          string
	}
	if err := p.request(ctx, http.MethodGet, "/collections/by-reference/"+url.PathEscape(input.ExternalReference), nil, &found); err != nil {
		return Response{}, CollectionLookupError(err)
	}
	if found.State == "" || found.ProviderCollectionID == "" {
		return Response{}, errors.New("collection connector returned an incomplete response")
	}
	if found.ExternalReference != input.ExternalReference || found.MandateReference != input.MandateReference || found.AmountKobo != input.AmountKobo || !strings.EqualFold(found.Currency, input.Currency) {
		return Response{}, errors.New("collection connector returned a mismatched collection")
	}
	return found.Response, nil
}
func (p *WebhookProvider) Cancel(ctx context.Context, id string) (Response, error) {
	if strings.TrimSpace(id) == "" {
		return Response{}, errors.New("provider collection id is required")
	}
	var result Response
	err := p.request(ctx, http.MethodPost, "/collections/"+url.PathEscape(id)+"/cancel", map[string]string{"reason": "operator_requested"}, &result)
	if err == nil && result.ProviderCollectionID != id {
		err = errors.New("collection connector returned a mismatched collection")
	}
	return result, err
}
func (p *WebhookProvider) Sign(event Webhook) string {
	event.Signature = ""
	payload, _ := json.Marshal(event)
	mac := hmac.New(sha256.New, []byte(p.secret))
	_, _ = mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}
func (p *WebhookProvider) VerifyWebhook(event Webhook) bool {
	return event.Signature != "" && hmac.Equal([]byte(strings.ToLower(event.Signature)), []byte(p.Sign(event)))
}
func (p *WebhookProvider) request(ctx context.Context, method, path string, input, output any) error {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, p.endpoint+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+p.token)
	request.Header.Set("Accept", "application/json")
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := p.client.Do(request)
	if err != nil {
		return fmt.Errorf("collection connector request failed: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return ResponseError("collection connector", response.StatusCode, response.Body)
	}
	return httpjson.Decode(response.Body, 1<<20, output)
}
