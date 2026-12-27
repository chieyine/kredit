package collections

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"kredit/internal/ledger"
)

type Capability string

const (
	CapabilityAuthorization Capability = "authorization_session"
	CapabilityOneTime       Capability = "one_time_collection"
	CapabilityRecurring     Capability = "recurring_collection"
	CapabilityVariable      Capability = "variable_amount_collection"
	CapabilitySettlement    Capability = "settlement_reconciliation"
	CapabilityReversal      Capability = "reversal"
	CapabilityMultiAccount  Capability = "multi_account_collection"
	// PartialRecovery and AutomaticRetries were capability flags before they
	// were named capabilities. They are named here so Capabilities.Supports is
	// total: a routing rule that asks for a capability no constant covers must
	// refuse, not silently pass.
	CapabilityPartialRecovery  Capability = "partial_recovery"
	CapabilityAutomaticRetries Capability = "automatic_retries"
)

func (c Capability) known() bool {
	switch c {
	case CapabilityAuthorization, CapabilityOneTime, CapabilityRecurring, CapabilityVariable, CapabilitySettlement, CapabilityReversal, CapabilityMultiAccount, CapabilityPartialRecovery, CapabilityAutomaticRetries:
		return true
	}
	return false
}

type Capabilities struct {
	MinimumAmountKobo    ledger.Money `json:"minimum_amount_kobo,omitempty"`
	MaximumAmountKobo    ledger.Money `json:"maximum_amount_kobo,omitempty"`
	AuthorizationSession bool         `json:"authorization_session"`
	OneTime              bool         `json:"one_time_collection"`
	Recurring            bool         `json:"recurring_collection"`
	Variable             bool         `json:"variable_amount_collection"`
	ProviderSplit        bool         `json:"provider_split"`
	Settlement           bool         `json:"settlement_reconciliation"`
	Reversal             bool         `json:"reversal"`
	MultiAccount         bool         `json:"multi_account_collection"`
	PartialRecovery      bool         `json:"partial_recovery"`
	AutomaticRetries     bool         `json:"automatic_retries"`
	// SupportedCurrencies is empty when a provider has not declared one, which
	// is read as "unspecified" and never as "none". Only a provider that
	// declares its currencies can be refused for currency.
	SupportedCurrencies []string `json:"supported_currencies,omitempty"`
}

// Supports answers a capability question with one boolean so routing rules do
// not each repeat the mapping. An unrecognised capability is not supported:
// routing fails closed on a capability this build does not know about.
func (c Capabilities) Supports(capability Capability) bool {
	switch capability {
	case CapabilityAuthorization:
		return c.AuthorizationSession
	case CapabilityOneTime:
		return c.OneTime
	case CapabilityRecurring:
		return c.Recurring
	case CapabilityVariable:
		return c.Variable
	case CapabilitySettlement:
		return c.Settlement
	case CapabilityReversal:
		return c.Reversal
	case CapabilityMultiAccount:
		return c.MultiAccount
	case CapabilityPartialRecovery:
		return c.PartialRecovery
	case CapabilityAutomaticRetries:
		return c.AutomaticRetries
	default:
		return false
	}
}

// SupportsCurrency is true when the provider has not declared its currencies,
// or has declared this one. An empty request currency is always supported:
// the obligation carries the currency, and routing is not the place that
// decides an obligation has none.
func (c Capabilities) SupportsCurrency(currency string) bool {
	wanted := strings.ToUpper(strings.TrimSpace(currency))
	if wanted == "" || len(c.SupportedCurrencies) == 0 {
		return true
	}
	for _, supported := range c.SupportedCurrencies {
		if strings.EqualFold(strings.TrimSpace(supported), wanted) {
			return true
		}
	}
	return false
}

// ReferenceLookupProvider reconciles ambiguous submissions without requiring a
// response ID. The original persisted request is the authoritative identity.
type ReferenceLookupProvider interface {
	GetByReference(context.Context, Request) (Response, error)
}

type CapabilityProvider interface{ Capabilities() Capabilities }
type WebhookSigner interface{ Sign(Webhook) string }
type CancellationProvider interface {
	Cancel(context.Context, string) (Response, error)
}

const (
	ProviderSucceeded         = "succeeded"
	ProviderPartial           = "partial"
	ProviderFailed            = "failed"
	ProviderPending           = "pending"
	ProviderTimeout           = "timeout"
	ProviderSettled           = "settled"
	ProviderSettlementPending = "settlement_pending"
	ProviderReversed          = "reversed"
)

type Request struct {
	SettlementRoute     *SettlementRoute `json:"settlement_route,omitempty"`
	CollectionReference string
	MandateReference    string
	ExternalReference   string
	ObligationID        string
	BuyerUserID         string
	AmountKobo          ledger.Money
	Currency            string
}
type Response struct {
	State                string
	ProviderCollectionID string
	SucceededAmountKobo  ledger.Money
	FailureCode          string
	Retryable            bool
	SettlementState      string
	SettlementReference  string
}

// Webhook is the signed notification a connector sends. Its signature is the
// lowercase hex HMAC-SHA256 of this struct's compact JSON, in this field order,
// with every field present and "signature" set to "".
type Webhook struct {
	EventID              string       `json:"event_id"`
	ExternalReference    string       `json:"external_reference"`
	State                string       `json:"state"`
	ProviderCollectionID string       `json:"provider_collection_id"`
	SucceededAmountKobo  ledger.Money `json:"succeeded_amount_kobo"`
	FailureCode          string       `json:"failure_code"`
	Retryable            bool         `json:"retryable"`
	SettlementState      string       `json:"settlement_state"`
	SettlementReference  string       `json:"settlement_reference"`
	Signature            string       `json:"signature"`
}
type Provider interface {
	Name() string
	Submit(context.Context, Request) (Response, error)
	Get(context.Context, string) (Response, error)
	VerifyWebhook(Webhook) bool
}

type MockProvider struct {
	mu        sync.Mutex
	secret    []byte
	next      *Response
	responses map[string]Response
	now       func() time.Time
}

func NewMockProvider(secret string) *MockProvider {
	return &MockProvider{secret: []byte(secret), responses: map[string]Response{}, now: func() time.Time { return time.Now().UTC() }}
}
func (p *MockProvider) Name() string { return "mock-collection" }
func (p *MockProvider) Capabilities() Capabilities {
	return Capabilities{AuthorizationSession: true, OneTime: true, Recurring: true, Variable: true, Settlement: true, Reversal: true, MultiAccount: false}
}
func (p *MockProvider) SetNextResponse(response Response) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next = &response
}
func (p *MockProvider) Submit(_ context.Context, request Request) (Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next != nil {
		response := *p.next
		p.next = nil
		if response.ProviderCollectionID == "" {
			response.ProviderCollectionID = "mock-collection-" + fmt.Sprint(p.now().UnixNano())
		}
		return response, nil
	}
	return Response{State: ProviderSucceeded, ProviderCollectionID: "mock-collection-" + fmt.Sprint(p.now().UnixNano()), SucceededAmountKobo: request.AmountKobo}, nil
}
func (p *MockProvider) Get(_ context.Context, providerID string) (Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	response, ok := p.responses[providerID]
	if !ok {
		return Response{State: ProviderPending, ProviderCollectionID: providerID}, nil
	}
	return response, nil
}
func (p *MockProvider) Cancel(_ context.Context, providerID string) (Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	response := Response{State: ProviderReversed, ProviderCollectionID: providerID}
	p.responses[providerID] = response
	return response, nil
}
func (p *MockProvider) SetProviderResponse(providerID string, response Response) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.responses[providerID] = response
}
func (p *MockProvider) Sign(event Webhook) string {
	event.Signature = ""
	payload, _ := json.Marshal(event)
	mac := hmac.New(sha256.New, p.secret)
	_, _ = mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}
func (p *MockProvider) VerifyWebhook(event Webhook) bool {
	if len(p.secret) == 0 || event.Signature == "" {
		return false
	}
	expected := p.Sign(event)
	return hmac.Equal([]byte(expected), []byte(event.Signature))
}
