package collections

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// ApprovalRecord is the minimum evidence required before a provider adapter
// can be enabled. A provider contract or legal/compliance approval reference
// is intentionally explicit rather than inferred from configuration.
type ApprovalRecord struct {
	ProviderName        string       `json:"provider_name"`
	WrittenReference    string       `json:"written_reference"`
	ApprovedBy          string       `json:"approved_by"`
	ApprovedAt          time.Time    `json:"approved_at"`
	AllowedCapabilities []Capability `json:"allowed_capabilities"`
	PilotLimitKobo      int64        `json:"pilot_limit_kobo"`
}

func (a ApprovalRecord) Valid(providerName string, now time.Time) error {
	if strings.TrimSpace(providerName) == "" || a.ProviderName != providerName {
		return errors.New("approval provider does not match adapter")
	}
	if strings.TrimSpace(a.WrittenReference) == "" || strings.TrimSpace(a.ApprovedBy) == "" || a.ApprovedAt.IsZero() {
		return errors.New("written provider approval is required")
	}
	if a.ApprovedAt.After(now) {
		return errors.New("provider approval cannot be in the future")
	}
	if a.PilotLimitKobo <= 0 {
		return errors.New("a positive pilot limit is required")
	}
	if len(a.AllowedCapabilities) == 0 {
		return errors.New("at least one provider capability must be approved")
	}
	for _, capability := range a.AllowedCapabilities {
		if !capability.known() {
			return errors.New("the approval names an unknown provider capability")
		}
	}
	return nil
}

func (a ApprovalRecord) Allows(capability Capability) bool {
	for _, allowed := range a.AllowedCapabilities {
		if allowed == capability {
			return true
		}
	}
	return false
}

// ApprovedAdapter is the seam for a real provider SDK. It delegates only
// after the feature flag and written approval have both been satisfied.
type ApprovedAdapter struct {
	inner     Provider
	approval  ApprovalRecord
	featureOn bool
	now       func() time.Time
}

func NewApprovedAdapter(inner Provider, approval ApprovalRecord, featureOn bool) *ApprovedAdapter {
	approval.AllowedCapabilities = slices.Clone(approval.AllowedCapabilities)
	return &ApprovedAdapter{inner: inner, approval: approval, featureOn: featureOn, now: func() time.Time { return time.Now().UTC() }}
}

func (a *ApprovedAdapter) Name() string {
	if a.inner == nil {
		return ""
	}
	return a.inner.Name()
}
func (a *ApprovedAdapter) Capabilities() Capabilities {
	if cp, ok := a.inner.(CapabilityProvider); ok {
		return cp.Capabilities()
	}
	return Capabilities{}
}

// Health keeps an open circuit visible when a health-reporting provider is
// wrapped in its approval.
func (a *ApprovedAdapter) Health() HealthStatus {
	if provider, ok := a.inner.(HealthProvider); ok {
		return provider.Health()
	}
	return HealthStatus{State: CircuitClosed, Healthy: a.inner != nil}
}
func (a *ApprovedAdapter) Enabled() bool {
	return a.featureOn && a.inner != nil && a.approval.Valid(a.Name(), a.now()) == nil
}
func (a *ApprovedAdapter) Approval() ApprovalRecord {
	approval := a.approval
	approval.AllowedCapabilities = slices.Clone(approval.AllowedCapabilities)
	return approval
}
func (a *ApprovedAdapter) Submit(ctx context.Context, request Request) (Response, error) {
	if err := a.gate(request); err != nil {
		return Response{}, NotSubmitted(err)
	}
	return a.inner.Submit(ctx, request)
}
func (a *ApprovedAdapter) Get(ctx context.Context, providerID string) (Response, error) {
	if a.inner == nil {
		return Response{}, errors.New("collection provider is unavailable")
	}
	return a.inner.Get(ctx, providerID)
}
func (a *ApprovedAdapter) Cancel(ctx context.Context, providerID string) (Response, error) {
	if !a.Enabled() || !a.approval.Allows(CapabilityReversal) {
		return Response{}, errors.New("collection cancellation is not approved")
	}
	provider, ok := a.inner.(CancellationProvider)
	if !ok {
		return Response{}, errors.New("collection provider does not permit cancellation")
	}
	return provider.Cancel(ctx, providerID)
}
func (a *ApprovedAdapter) VerifyWebhook(event Webhook) bool {
	return a.inner != nil && a.inner.VerifyWebhook(event)
}
func (a *ApprovedAdapter) Sign(event Webhook) string {
	if signer, ok := a.inner.(WebhookSigner); ok {
		return signer.Sign(event)
	}
	return ""
}

// mandateDebitCapabilities are what a debit against a standing bank permission
// uses: it recurs, and each amount is what is owed that day.
var mandateDebitCapabilities = []Capability{CapabilityRecurring, CapabilityVariable}

func (a *ApprovedAdapter) gate(request Request) error {
	amount := int64(request.AmountKobo)
	if amount <= 0 {
		return errors.New("collection amount must be positive")
	}
	if !a.featureOn {
		return errors.New("real collection feature is disabled")
	}
	if a.inner == nil {
		return errors.New("collection provider is unavailable")
	}
	if err := a.approval.Valid(a.Name(), a.now()); err != nil {
		return err
	}
	required := []Capability{CapabilityOneTime}
	if request.MandateReference != "" {
		required = mandateDebitCapabilities
	}
	for _, capability := range required {
		if !a.approval.Allows(capability) {
			return errors.New("the provider approval does not cover " + string(capability))
		}
	}
	if a.approval.PilotLimitKobo > 0 && amount > a.approval.PilotLimitKobo {
		return errors.New("collection amount exceeds approved pilot limit")
	}
	return nil
}

func (p *ApprovedAdapter) GetByReference(ctx context.Context, request Request) (Response, error) {
	if p.inner == nil {
		return Response{}, errors.New("collection provider is unavailable")
	}
	if provider, ok := p.inner.(ReferenceLookupProvider); ok {
		return provider.GetByReference(ctx, request)
	}
	if request.CollectionReference != "" {
		return p.inner.Get(ctx, request.CollectionReference)
	}
	return Response{}, errors.New("provider reference lookup is unavailable")
}
