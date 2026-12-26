package collections

import (
	"context"
	"errors"
	"sync"
	"time"

	"kredit/internal/platform/logging"
)

const (
	CircuitClosed   = "closed"
	CircuitOpen     = "open"
	CircuitHalfOpen = "half_open"
)

type HealthStatus struct {
	State               string    `json:"state"`
	Healthy             bool      `json:"healthy"`
	ConsecutiveFailures int       `json:"consecutive_failures"`
	LastError           string    `json:"last_error,omitempty"`
	LastFailureAt       time.Time `json:"last_failure_at,omitzero"`
	OpenUntil           time.Time `json:"open_until,omitzero"`
}

type HealthProvider interface{ Health() HealthStatus }

// ResilientProvider protects all provider calls with a small circuit breaker.
// Provider timeouts and transport errors open the circuit; successful calls
// close it again. Business responses such as "failed" are not transport
// failures and remain visible to the collection engine.
type ResilientProvider struct {
	mu            sync.Mutex
	inner         Provider
	failureLimit  int
	cooldown      time.Duration
	failures      int
	lastError     string
	lastFailureAt time.Time
	openUntil     time.Time
	halfOpenProbe bool
	generation    uint64
	now           func() time.Time
}

func NewResilientProvider(inner Provider, failureLimit int, cooldown time.Duration) *ResilientProvider {
	if failureLimit <= 0 {
		failureLimit = 3
	}
	if cooldown <= 0 {
		cooldown = time.Minute
	}
	return &ResilientProvider{inner: inner, failureLimit: failureLimit, cooldown: cooldown, now: func() time.Time { return time.Now().UTC() }}
}

func (p *ResilientProvider) Name() string {
	if p == nil || p.inner == nil {
		return ""
	}
	return p.inner.Name()
}

func (p *ResilientProvider) Capabilities() Capabilities {
	if p == nil || p.inner == nil {
		return Capabilities{}
	}
	if provider, ok := p.inner.(CapabilityProvider); ok {
		return provider.Capabilities()
	}
	return Capabilities{}
}

// Unwrap exposes the wrapped provider so routing can find its approval record.
// Forwarding Enabled instead would be wrong: this wrapper would have to answer
// for a provider that carries no approval at all, and "unapproved" and "no
// approval record exists" are the two cases production most needs to tell
// apart.
func (p *ResilientProvider) Unwrap() Provider {
	if p == nil {
		return nil
	}
	return p.inner
}

func (p *ResilientProvider) Submit(ctx context.Context, request Request) (Response, error) {
	generation, err := p.allow(ctx)
	if err != nil {
		return Response{}, NotSubmitted(err)
	}
	response, err := p.inner.Submit(ctx, request)
	if err != nil {
		if !errors.Is(err, ErrNotSubmitted) && !errors.Is(err, context.Canceled) {
			p.failure(generation, err)
		}
		return Response{}, err
	}
	p.success(generation)
	return response, nil
}

func (p *ResilientProvider) Get(ctx context.Context, providerID string) (Response, error) {
	generation, err := p.allow(ctx)
	if err != nil {
		return Response{}, err
	}
	if p.inner == nil {
		return Response{}, errors.New("collection provider is unavailable")
	}
	response, err := p.inner.Get(ctx, providerID)
	if err != nil {
		p.lookupFailure(generation, err)
		return Response{}, err
	}
	p.success(generation)
	return response, nil
}
func (p *ResilientProvider) Cancel(ctx context.Context, providerID string) (Response, error) {
	// A locally unsupported action must not reserve the only recovery probe.
	// Otherwise cancellation during cooldown recovery wedges every later call.
	provider, ok := p.inner.(CancellationProvider)
	if !ok {
		return Response{}, errors.New("collection provider does not permit cancellation")
	}
	generation, err := p.allow(ctx)
	if err != nil {
		return Response{}, err
	}
	response, err := provider.Cancel(ctx, providerID)
	if err != nil {
		p.failure(generation, err)
		return Response{}, err
	}
	p.success(generation)
	return response, nil
}

func (p *ResilientProvider) VerifyWebhook(event Webhook) bool {
	if p == nil || p.inner == nil {
		return false
	}
	return p.inner.VerifyWebhook(event)
}

func (p *ResilientProvider) Sign(event Webhook) string {
	if p == nil || p.inner == nil {
		return ""
	}
	if signer, ok := p.inner.(WebhookSigner); ok {
		return signer.Sign(event)
	}
	return ""
}

func (p *ResilientProvider) Health() HealthStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	state := CircuitClosed
	if !p.openUntil.IsZero() && now.Before(p.openUntil) {
		state = CircuitOpen
	} else if p.failures >= p.failureLimit {
		state = CircuitHalfOpen
	}
	return HealthStatus{State: state, Healthy: p.inner != nil && state == CircuitClosed, ConsecutiveFailures: p.failures, LastError: p.lastError, LastFailureAt: p.lastFailureAt, OpenUntil: p.openUntil}
}

func (p *ResilientProvider) allow(ctx context.Context) (uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// A request cancelled before dispatch has not tested provider health and
	// must not reserve the only half-open recovery probe.
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if p.inner == nil {
		return 0, errors.New("collection provider is unavailable")
	}
	now := p.now()
	if !p.openUntil.IsZero() && now.Before(p.openUntil) {
		return 0, errors.New("collection provider circuit is open")
	}
	if p.failures >= p.failureLimit {
		if p.halfOpenProbe {
			return 0, errors.New("collection provider circuit probe is in progress")
		}
		p.halfOpenProbe = true
	}
	return p.generation, nil
}

func (p *ResilientProvider) failure(generation uint64, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if generation != p.generation {
		return
	}
	p.failures++
	p.lastError = logging.Redact(err.Error())
	p.lastFailureAt = p.now()
	p.halfOpenProbe = false
	if p.failures >= p.failureLimit {
		p.generation++
		p.openUntil = p.now().Add(p.cooldown)
	}
}

// lookupFailure treats "no such debit" as the working provider's answer. Counting
// it would let one unknown debit stop every other buyer's collection.
func (p *ResilientProvider) lookupFailure(generation uint64, err error) {
	if errors.Is(err, ErrCollectionNotFound) {
		p.success(generation)
		return
	}
	p.failure(generation, err)
}

func (p *ResilientProvider) success(generation uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if generation != p.generation {
		return
	}
	if p.halfOpenProbe {
		p.generation++
	}
	p.failures = 0
	p.lastError = ""
	p.openUntil = time.Time{}
	p.halfOpenProbe = false
}

func (p *ResilientProvider) GetByReference(ctx context.Context, request Request) (Response, error) {
	lookup, supportsReference := p.inner.(ReferenceLookupProvider)
	// Missing local capabilities are not failed network requests. Validate
	// before the breaker so unsupported recovery cannot reopen the circuit.
	if !supportsReference && request.CollectionReference == "" {
		return Response{}, errors.New("provider reference lookup is unavailable")
	}
	generation, err := p.allow(ctx)
	if err != nil {
		return Response{}, err
	}
	var response Response
	if supportsReference {
		response, err = lookup.GetByReference(ctx, request)
	} else {
		response, err = p.inner.Get(ctx, request.CollectionReference)
	}
	if err != nil {
		p.lookupFailure(generation, err)
		return Response{}, err
	}
	p.success(generation)
	return response, nil
}
