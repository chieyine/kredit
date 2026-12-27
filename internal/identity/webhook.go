package identity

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
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"kredit/internal/platform/httpjson"
)

// WebhookProvider delegates vendor-specific identity work to an approved
// connector and accepts only Kredit's restricted, safe-result contract.
type WebhookProvider struct {
	name          string
	endpoint      string
	token         string
	webhookSecret string
	client        *http.Client
}

func NewWebhookProvider(name, endpoint, token, webhookSecret string) (*WebhookProvider, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "https" && (parsed.Scheme != "http" || !loopbackHost(parsed.Hostname()))) || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("valid identity connector endpoint is required")
	}
	if strings.TrimSpace(name) == "" || strings.Contains(strings.ToLower(name), "mock") || strings.TrimSpace(token) == "" || strings.TrimSpace(webhookSecret) == "" {
		return nil, errors.New("certified identity provider name, token, and webhook secret are required")
	}
	return &WebhookProvider{name: name, endpoint: strings.TrimRight(endpoint, "/"), token: token, webhookSecret: webhookSecret, client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// loopbackHost allows a connector on this machine, for development and tests.
// Anywhere else, names and phone numbers must travel encrypted.
func loopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

func (p *WebhookProvider) Name() string { return p.name }
func (p *WebhookProvider) Capabilities() ProviderCapabilities {
	return ProviderCapabilities{PersonVerification: true, BusinessVerification: true, AuthorityVerification: true, WebhookVerification: true}
}
func (p *WebhookProvider) CreatePersonVerification(ctx context.Context, input PersonVerificationInput) (VerificationSession, error) {
	return p.create(ctx, "person", input)
}
func (p *WebhookProvider) CreateBusinessVerification(ctx context.Context, input BusinessVerificationInput) (VerificationSession, error) {
	return p.create(ctx, "business", input)
}
func (p *WebhookProvider) CreateAuthorityVerification(ctx context.Context, input AuthorityVerificationInput) (VerificationSession, error) {
	return p.create(ctx, "authority", input)
}
func (p *WebhookProvider) create(ctx context.Context, kind string, input any) (VerificationSession, error) {
	var result VerificationSession
	if err := p.request(ctx, http.MethodPost, "/verifications/"+kind, input, &result); err != nil {
		return VerificationSession{}, err
	}
	if result.ProviderID == "" || result.State == "" {
		return VerificationSession{}, errors.New("identity connector returned an incomplete session")
	}
	result.SafeResult = SafeVerificationResult(result.SafeResult)
	result.Provider = p.name
	return result, nil
}
func (p *WebhookProvider) GetVerification(ctx context.Context, id string) (ProviderVerification, error) {
	if strings.TrimSpace(id) == "" {
		return ProviderVerification{}, errors.New("provider verification id is required")
	}
	var result ProviderVerification
	err := p.request(ctx, http.MethodGet, "/verifications/"+url.PathEscape(id), nil, &result)
	if err == nil && (result.ProviderID != id || strings.TrimSpace(result.SubjectID) == "") {
		err = errors.New("identity connector returned a mismatched verification")
	}
	result.SafeResult = SafeVerificationResult(result.SafeResult)
	return result, err
}

// webhookFreshness covers a connector's retries. The signature covers the event
// time, so an old event cannot be sent again as if it were new.
const webhookFreshness = 24 * time.Hour

// VerifyWebhook proves who sent an event and that it is recent. A caller must
// still ignore one that is older than the state it already holds.
func (p *WebhookProvider) VerifyWebhook(_ context.Context, headers http.Header, body []byte) (VerifiedIdentityEvent, error) {
	signature := strings.TrimSpace(headers.Get("X-Kredit-Signature"))
	mac := hmac.New(sha256.New, []byte(p.webhookSecret))
	_, _ = mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	if signature == "" || !hmac.Equal([]byte(strings.ToLower(signature)), []byte(expected)) {
		return VerifiedIdentityEvent{}, errors.New("identity webhook signature is invalid")
	}
	var event VerifiedIdentityEvent
	if err := json.Unmarshal(body, &event); err != nil {
		return VerifiedIdentityEvent{}, err
	}
	if event.ProviderID == "" || event.SubjectID == "" || event.State == "" {
		return VerifiedIdentityEvent{}, errors.New("identity webhook event is incomplete")
	}
	switch event.State {
	case "pending", "in_progress", "review", "verified", "failed", "rejected", "expired":
	default:
		return VerifiedIdentityEvent{}, errors.New("identity webhook state is not recognised")
	}
	if age := time.Since(event.OccurredAt); event.OccurredAt.IsZero() || age > webhookFreshness || age < -5*time.Minute {
		return VerifiedIdentityEvent{}, errors.New("identity webhook event is not current")
	}
	event.SafeResult = SafeVerificationResult(event.SafeResult)
	return event, nil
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
		// The transport error names the internal address; keep only why it ended.
		if cause := ctx.Err(); cause != nil {
			return fmt.Errorf("identity connector did not answer: %w", cause)
		}
		return errors.New("identity connector could not be reached")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return fmt.Errorf("identity connector returned status %d", response.StatusCode)
	}
	if err := httpjson.Decode(response.Body, 1<<20, output); err != nil {
		return fmt.Errorf("decode identity connector response: %w", err)
	}
	return nil
}
