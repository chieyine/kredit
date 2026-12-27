package collections

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"kredit/internal/identifier"
	"kredit/internal/ledger"
	"kredit/internal/payments"
)

const (
	AttemptPending        = "PENDING"
	AttemptSubmitted      = "SUBMITTED"
	AttemptUnknown        = "UNKNOWN"
	AttemptSucceeded      = "SUCCEEDED"
	AttemptPartial        = "PARTIAL"
	AttemptFailed         = "FAILED"
	AttemptCancelled      = "CANCELLED"
	ReservationProcessing = "PROCESSING"
	ReservationReleased   = "RELEASED"
	ReservationCompleted  = "COMPLETED"
)

type Eligibility struct {
	Eligible   bool         `json:"eligible"`
	AmountKobo ledger.Money `json:"amount_kobo"`
	Reasons    []string     `json:"reasons"`
}
type ObligationSnapshot struct {
	CollectionPolicy     string
	MandateReference     string
	MandateProvider      string
	ID                   string
	BuyerUserID          string
	Currency             string
	Active               bool
	OutstandingKobo      ledger.Money
	DueAmountKobo        ledger.Money
	MandateActive        bool
	MandateRemainingKobo ledger.Money
	CollectionEnabled    bool
	ComplianceHold       bool
	BuyerPaymentHold     bool
	BuyerPaymentHoldKobo ledger.Money
	ProviderSupported    bool
	DisputedBlockedKobo  ledger.Money
	Version              int64
}
type SnapshotFunc func(string) (ObligationSnapshot, error)
type DueFunc func(string, time.Time) (ledger.Money, error)
type CollectionReservation struct {
	ID                 string       `json:"id"`
	ObligationID       string       `json:"obligation_id"`
	ScheduleItemID     string       `json:"schedule_item_id,omitempty"`
	OutstandingVersion int64        `json:"outstanding_version"`
	ReservedAmountKobo ledger.Money `json:"reserved_amount_kobo"`
	State              string       `json:"state"`
	ExpiresAt          time.Time    `json:"expires_at"`
	IdempotencyKey     string       `json:"idempotency_key"`
	CreatedAt          time.Time    `json:"created_at"`
}
type Attempt struct {
	SettlementRoute      *SettlementRoute `json:"settlement_route,omitempty"`
	MandateReference     string           `json:"mandate_reference,omitempty"`
	NextRetryAt          time.Time        `json:"next_retry_at,omitzero"`
	ID                   string           `json:"id"`
	ReservationID        string           `json:"reservation_id"`
	ObligationID         string           `json:"obligation_id"`
	Provider             string           `json:"provider"`
	ProviderCollectionID string           `json:"provider_collection_id,omitempty"`
	ExternalReference    string           `json:"external_reference"`
	Currency             string           `json:"currency,omitempty"` // empty on attempts saved before it was recorded: NGN
	RequestedAmountKobo  ledger.Money     `json:"requested_amount_kobo"`
	SucceededAmountKobo  ledger.Money     `json:"succeeded_amount_kobo"`
	State                string           `json:"state"`
	AttemptNumber        int              `json:"attempt_number"`
	RetryClassification  string           `json:"retry_classification,omitempty"`
	FailureCode          string           `json:"failure_code,omitempty"`
	RequestedAt          time.Time        `json:"requested_at"`
	FinalAt              time.Time        `json:"final_at,omitzero"`
	SettlementState      string           `json:"settlement_state,omitempty"`
	SettlementReference  string           `json:"settlement_reference,omitempty"`
}

type Engine struct {
	recordPayment     func(context.Context, payments.RecordInput) error
	settlementRoute   settlementRouteLoader
	mu                sync.Mutex
	provider          Provider
	activeProviders   map[string]*registration
	retainedProviders map[string]Provider
	payments          payments.Service
	snapshot          SnapshotFunc
	contextSnapshot   func(context.Context, string) (ObligationSnapshot, error)
	due               DueFunc
	contextDue        func(context.Context, string, time.Time) (ledger.Money, error)
	reservations      map[string]*CollectionReservation
	attempts          map[string]*Attempt
	byKey             map[string]string
	byExternal        map[string]string
	events            map[string]bool
	now               func() time.Time
	featureEnabled    bool
	requireApproval   bool
	reservationTTL    time.Duration
	maxRetries        int
	activeSequence    int
}

type Service interface {
	ProviderStatus() ProviderStatus
	SelectProvider(SelectionRequest) (Selection, error)
	ResolveMandateProvider(string, SelectionRequest) (Selection, error)
	SetFeatureEnabled(bool)
	SetMaxRetries(int)
	Eligibility(string, time.Time) (Eligibility, error)
	Start(context.Context, string, string, time.Time) (Attempt, error)
	SignalWebhook(context.Context, Webhook) (Attempt, error)
	ProcessWebhook(context.Context, Webhook) (Attempt, error)
	Reconcile(context.Context, string) (Attempt, error)
	ResolveNotReceived(context.Context, string) (Attempt, error)
	Retry(context.Context, string, time.Time) (Attempt, error)
	Cancel(context.Context, string) (Attempt, error)
	GetAttempt(string) (Attempt, bool)
	ListAttempts(string) []Attempt
}

var _ Service = (*Engine)(nil)

func NewEngine(provider Provider, paymentStore payments.Service, snapshot SnapshotFunc, due DueFunc) *Engine {
	return &Engine{provider: provider, payments: paymentStore, snapshot: snapshot, due: due, reservations: map[string]*CollectionReservation{}, attempts: map[string]*Attempt{}, byKey: map[string]string{}, byExternal: map[string]string{}, events: map[string]bool{}, now: func() time.Time { return time.Now().UTC() }, featureEnabled: true, reservationTTL: 30 * time.Minute, maxRetries: 3}
}

type ProviderStatus struct {
	Name           string       `json:"name"`
	FeatureEnabled bool         `json:"feature_enabled"`
	Capabilities   Capabilities `json:"capabilities"`
	Health         HealthStatus `json:"health"`
	// Providers lists every registered provider in selection order, each with
	// the reasons it would be passed over. Name, Capabilities and Health above
	// describe the configured active provider and are unchanged.
	Providers []Candidate `json:"providers,omitempty"`
}

func (e *Engine) ProviderStatus() ProviderStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	status := ProviderStatus{FeatureEnabled: e.featureEnabled}
	if e.provider != nil {
		status.Name = e.provider.Name()
		if cp, ok := e.provider.(CapabilityProvider); ok {
			status.Capabilities = cp.Capabilities()
		}
		if hp, ok := e.provider.(HealthProvider); ok {
			status.Health = hp.Health()
		} else {
			status.Health = HealthStatus{State: CircuitClosed, Healthy: true}
		}
	}
	for _, entry := range e.activeRegistrationsLocked() {
		status.Providers = append(status.Providers, evaluateCandidate(entry.provider, entry.role, entry.rank, e.requireApproval, SelectionRequest{}))
	}
	retained := make([]string, 0, len(e.retainedProviders))
	for name := range e.retainedProviders {
		retained = append(retained, name)
	}
	slices.Sort(retained)
	for _, name := range retained {
		status.Providers = append(status.Providers, evaluateCandidate(e.retainedProviders[name], RoleReconcileOnly, 0, e.requireApproval, SelectionRequest{}))
	}
	return status
}
func (e *Engine) SetFeatureEnabled(enabled bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.featureEnabled = enabled
}
func (e *Engine) SetMaxRetries(max int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if max > 0 {
		e.maxRetries = max
	}
}

// NewContextEngine carries authenticated tenant identity through production reads.
func NewContextEngine(provider Provider, paymentStore payments.Service, snapshot func(context.Context, string) (ObligationSnapshot, error), due func(context.Context, string, time.Time) (ledger.Money, error)) *Engine {
	e := NewEngine(provider, paymentStore, nil, nil)
	e.contextDue = due
	e.contextSnapshot = snapshot
	return e
}

func (e *Engine) readSnapshot(ctx context.Context, id string) (ObligationSnapshot, error) {
	if e.contextSnapshot != nil {
		return e.contextSnapshot(ctx, id)
	}
	if e.snapshot == nil {
		return ObligationSnapshot{}, errors.New("collection dependencies unavailable")
	}
	return e.snapshot(id)
}

func (e *Engine) Eligibility(obligationID string, now time.Time) (Eligibility, error) {
	return e.EligibilityContext(context.Background(), obligationID, now)
}
func (e *Engine) EligibilityContext(ctx context.Context, obligationID string, now time.Time) (Eligibility, error) {
	if e.snapshot == nil && e.contextSnapshot == nil {
		return Eligibility{}, errors.New("collection dependencies unavailable")
	}
	snapshot, err := e.readSnapshot(ctx, obligationID)
	if err != nil {
		return Eligibility{}, err
	}
	return e.eligibilityForSnapshot(ctx, obligationID, now, snapshot)
}

func (e *Engine) eligibilityForSnapshot(ctx context.Context, obligationID string, now time.Time, snapshot ObligationSnapshot) (Eligibility, error) {
	if !e.hasActiveProvider() || (e.due == nil && e.contextDue == nil) {
		return Eligibility{}, errors.New("collection dependencies unavailable")
	}
	dueAt := func(at time.Time) (ledger.Money, error) {
		if e.contextDue != nil {
			return e.contextDue(ctx, obligationID, at)
		}
		return e.due(obligationID, at)
	}
	amount, err := dueAt(now)
	if err != nil {
		return Eligibility{}, err
	}
	exhausted, err := e.seriesExhausted(obligationID, snapshot, amount, dueAt)
	if err != nil {
		return Eligibility{}, err
	}
	reasons := []string{}
	if exhausted {
		reasons = append(reasons, ReasonAttemptsExhausted)
	}
	// The provider is read off the mandate, never chosen. A mandate is an
	// instruction one provider holds against one bank account, so a debit has
	// nothing to route: either that provider can take it or the collection
	// does not happen.
	entry := e.debitRegistration(snapshot)
	capabilities := Capabilities{}
	if entry == nil {
		reasons = append(reasons, "mandate_provider_mismatch")
		// A provider kept for reconciliation is a different problem from one
		// that was never configured, and the operator fixes them differently.
		if e.retainedProviderExists(snapshot.MandateProvider) {
			reasons = append(reasons, ReasonProviderReconcileOnly)
		}
	} else {
		// The same evaluation routing uses, so a provider refused for a new
		// permission is refused here too. Refusing before anything is reserved
		// shows the operator a reason, not a failed attempt against a
		// customer's account. The amount is capped to the provider's bounds
		// below, so it is not part of this question.
		e.mu.Lock()
		requireApproval := e.requireApproval
		e.mu.Unlock()
		request := SelectionRequest{Policy: snapshot.CollectionPolicy, Currency: snapshot.Currency}
		if snapshot.MandateReference != "" {
			request.Required = mandateDebitCapabilities
		}
		candidate := evaluateCandidate(entry.provider, entry.role, entry.rank, requireApproval, request)
		capabilities = candidate.Capabilities
		reasons = append(reasons, candidate.Reasons...)
	}

	if !snapshot.Active {
		reasons = append(reasons, "obligation_inactive")
	}
	if snapshot.OutstandingKobo <= 0 {
		reasons = append(reasons, "no_outstanding_balance")
	}
	if amount <= 0 {
		reasons = append(reasons, "nothing_due")
	}
	if !snapshot.MandateActive {
		reasons = append(reasons, "mandate_inactive")
	}
	if snapshot.MandateRemainingKobo <= 0 {
		reasons = append(reasons, "mandate_ceiling_exhausted")
	}
	if !snapshot.CollectionEnabled {
		reasons = append(reasons, "supplier_collection_disabled")
	}
	if snapshot.ComplianceHold {
		reasons = append(reasons, "compliance_hold")
	}
	if snapshot.BuyerPaymentHold {
		reasons = append(reasons, "buyer_payment_hold")
	}
	if !snapshot.ProviderSupported {
		reasons = append(reasons, "provider_unsupported")
	}
	e.mu.Lock()
	for _, reservation := range e.reservations {
		if reservation.ObligationID == obligationID && (reservation.State == ReservationProcessing || reservation.State == ReservationCompleted) {
			reasons = append(reasons, "active_collection_reservation")
			break
		}
	}
	enabled := e.featureEnabled
	e.mu.Unlock()
	if !enabled {
		reasons = append(reasons, "feature_disabled")
	}
	target := amount
	if target > snapshot.OutstandingKobo {
		target = snapshot.OutstandingKobo
	}
	if target > snapshot.MandateRemainingKobo {
		target = snapshot.MandateRemainingKobo
	}
	if snapshot.DisputedBlockedKobo > 0 {
		target -= snapshot.DisputedBlockedKobo
		if target < 0 {
			target = 0
		}
		if target == 0 {
			reasons = append(reasons, "dispute_blocks_due_amount")
		}
	}
	if snapshot.BuyerPaymentHoldKobo > 0 {
		target -= snapshot.BuyerPaymentHoldKobo
		if target < 0 {
			target = 0
		}
		if target == 0 {
			reasons = append(reasons, "buyer_payment_claim_blocks_due_amount")
		}
	}
	if capabilities.MaximumAmountKobo > 0 && target > capabilities.MaximumAmountKobo {
		target = capabilities.MaximumAmountKobo
	}
	if target > 0 && target < capabilities.MinimumAmountKobo {
		reasons = append(reasons, "amount_below_provider_minimum")
	}
	return Eligibility{Eligible: len(reasons) == 0, AmountKobo: target, Reasons: reasons}, nil
}

func (e *Engine) Start(ctx context.Context, obligationID, idempotencyKey string, now time.Time) (Attempt, error) {
	return e.startWithMode(ctx, obligationID, idempotencyKey, now, false, 0)
}

// StartVoluntary initiates a buyer-requested debit from their active bank
// mandate before or on the due date, for either the full balance (amountKobo == 0)
// or a partial payment (>= NGN 5,000 unless clearing a smaller final balance).
func (e *Engine) StartVoluntary(ctx context.Context, obligationID string, amountKobo ledger.Money, idempotencyKey string, now time.Time) (Attempt, error) {
	if amountKobo < 0 {
		return Attempt{}, errors.New("payment amount cannot be negative")
	}
	return e.startWithMode(ctx, obligationID, idempotencyKey, now, true, amountKobo)
}

func (e *Engine) voluntaryEligibilityForSnapshot(obligationID string, snapshot ObligationSnapshot, requested ledger.Money) (Eligibility, error) {
	reasons := []string{}
	entry := e.debitRegistration(snapshot)
	capabilities := Capabilities{}
	if entry == nil {
		reasons = append(reasons, "mandate_provider_mismatch")
		if e.retainedProviderExists(snapshot.MandateProvider) {
			reasons = append(reasons, ReasonProviderReconcileOnly)
		}
	} else {
		e.mu.Lock()
		requireApproval := e.requireApproval
		e.mu.Unlock()
		request := SelectionRequest{Policy: snapshot.CollectionPolicy, Currency: snapshot.Currency}
		if snapshot.MandateReference != "" {
			request.Required = mandateDebitCapabilities
		}
		candidate := evaluateCandidate(entry.provider, entry.role, entry.rank, requireApproval, request)
		capabilities = candidate.Capabilities
		reasons = append(reasons, candidate.Reasons...)
	}
	if !snapshot.Active {
		reasons = append(reasons, "obligation_inactive")
	}
	if snapshot.OutstandingKobo <= 0 {
		reasons = append(reasons, "no_outstanding_balance")
	}
	if !snapshot.MandateActive {
		reasons = append(reasons, "mandate_inactive")
	}
	if snapshot.MandateRemainingKobo <= 0 {
		reasons = append(reasons, "mandate_ceiling_exhausted")
	}
	if !snapshot.CollectionEnabled {
		reasons = append(reasons, "supplier_collection_disabled")
	}
	if snapshot.ComplianceHold {
		reasons = append(reasons, "compliance_hold")
	}
	if snapshot.BuyerPaymentHold {
		reasons = append(reasons, "buyer_payment_hold")
	}
	if !snapshot.ProviderSupported {
		reasons = append(reasons, "provider_unsupported")
	}
	e.mu.Lock()
	for _, reservation := range e.reservations {
		if reservation.ObligationID == obligationID && (reservation.State == ReservationProcessing || reservation.State == ReservationCompleted) {
			reasons = append(reasons, "active_collection_reservation")
			break
		}
	}
	enabled := e.featureEnabled
	e.mu.Unlock()
	if !enabled {
		reasons = append(reasons, "feature_disabled")
	}
	payable := snapshot.OutstandingKobo
	if payable > snapshot.MandateRemainingKobo {
		payable = snapshot.MandateRemainingKobo
	}
	if snapshot.DisputedBlockedKobo > 0 {
		payable -= snapshot.DisputedBlockedKobo
		if payable < 0 {
			payable = 0
		}
		if payable == 0 {
			reasons = append(reasons, "dispute_blocks_due_amount")
		}
	}
	if snapshot.BuyerPaymentHoldKobo > 0 {
		payable -= snapshot.BuyerPaymentHoldKobo
		if payable < 0 {
			payable = 0
		}
		if payable == 0 {
			reasons = append(reasons, "buyer_payment_claim_blocks_due_amount")
		}
	}
	target := payable
	if requested > 0 {
		if requested > payable {
			reasons = append(reasons, "requested_amount_exceeds_payable_balance")
		} else {
			target = requested
		}
	}
	const minPartialKobo ledger.Money = 500_000 // NGN 5,000 minimum partial payment
	if target > 0 && target < payable && target < minPartialKobo {
		reasons = append(reasons, "partial_payment_below_minimum")
	}
	if capabilities.MaximumAmountKobo > 0 && target > capabilities.MaximumAmountKobo {
		target = capabilities.MaximumAmountKobo
	}
	if target > 0 && target < capabilities.MinimumAmountKobo {
		reasons = append(reasons, "amount_below_provider_minimum")
	}
	return Eligibility{Eligible: len(reasons) == 0, AmountKobo: target, Reasons: reasons}, nil
}

func (e *Engine) startWithMode(ctx context.Context, obligationID, idempotencyKey string, now time.Time, voluntary bool, requestedAmount ledger.Money) (Attempt, error) {
	if strings.TrimSpace(idempotencyKey) == "" {
		return Attempt{}, errors.New("idempotency key is required")
	}
	e.mu.Lock()
	if existing := e.byKey[fmt.Sprintf("%d:%s:%s", len(obligationID), obligationID, idempotencyKey)]; existing != "" {
		out := cloneAttempt(*e.attempts[existing])
		e.mu.Unlock()
		if out.ObligationID != obligationID {
			return Attempt{}, errors.New("idempotency key was reused for a different collection")
		}
		return out, nil
	}
	e.mu.Unlock()
	if e.snapshot == nil && e.contextSnapshot == nil {
		return Attempt{}, errors.New("collection dependencies unavailable")
	}
	snapshot, err := e.readSnapshot(ctx, obligationID)
	if err != nil {
		return Attempt{}, err
	}
	var eligibility Eligibility
	if voluntary {
		eligibility, err = e.voluntaryEligibilityForSnapshot(obligationID, snapshot, requestedAmount)
	} else {
		eligibility, err = e.eligibilityForSnapshot(ctx, obligationID, now, snapshot)
	}
	if err != nil {
		return Attempt{}, err
	}
	if !eligibility.Eligible {
		return Attempt{}, fmt.Errorf("collection ineligible: %s", strings.Join(eligibility.Reasons, ","))
	}
	// Resolved once, here, and used for the submission, the attempt record and
	// the webhook signature. It is never re-resolved and there is no second
	// candidate: once Submit has been called the buyer's money may already
	// have moved, and offering the same debit to another provider is how a
	// platform debits a customer twice.
	submitter := e.debitRegistration(snapshot)
	if submitter == nil {
		return Attempt{}, errors.New("the mandate's collection provider must be configured before collection")
	}
	e.mu.Lock()
	if existing := e.byKey[fmt.Sprintf("%d:%s:%s", len(obligationID), obligationID, idempotencyKey)]; existing != "" {
		out := cloneAttempt(*e.attempts[existing])
		e.mu.Unlock()
		if out.ObligationID != obligationID {
			return Attempt{}, errors.New("idempotency key was reused for a different collection")
		}
		return out, nil
	}
	if !e.featureEnabled {
		e.mu.Unlock()
		return Attempt{}, errors.New("collection feature is disabled")
	}
	for _, reservation := range e.reservations {
		if reservation.ObligationID == obligationID && (reservation.State == ReservationProcessing || reservation.State == ReservationCompleted) {
			e.mu.Unlock()
			return Attempt{}, errors.New("collection reservation already active")
		}
	}
	latest := e.latestAttemptLocked(obligationID)
	// An ended series is superseded, not retried; eligibility above has already
	// required new debt or a new bank permission for it.
	ended := latest != nil && latest.SeriesEnded(e.maxRetries)
	if latest != nil && (latest.State == AttemptFailed || latest.State == AttemptPartial) {
		retrying := idempotencyKey == "retry:"+latest.ID
		if ended == retrying || (!latest.NextRetryAt.IsZero() && !ended && now.Before(latest.NextRetryAt)) {
			e.mu.Unlock()
			return Attempt{}, errors.New("collection requires an eligible controlled retry")
		}
	}
	attemptID := identifier.FromKey("collection-attempt:"+obligationID, idempotencyKey)
	reservation := &CollectionReservation{ID: identifier.FromKey("collection-reservation:"+obligationID, idempotencyKey), ObligationID: obligationID, OutstandingVersion: snapshot.Version, ReservedAmountKobo: eligibility.AmountKobo, State: ReservationProcessing, ExpiresAt: e.now().Add(e.reservationTTL), IdempotencyKey: idempotencyKey, CreatedAt: e.now()}
	number := 1
	if latest != nil && idempotencyKey == "retry:"+latest.ID {
		number = latest.AttemptNumber
		if latest.RetryClassification != RetryNotSubmitted {
			number++
		}
	} else if latest != nil && !ended && latest.RetryClassification == RetryNotSubmitted {
		// Prevent a fresh idempotency key after an unsubmitted attempt from
		// resetting AttemptNumber back to 1 and bypassing maxRetries.
		number = latest.AttemptNumber
	}
	var route *SettlementRoute
	if e.settlementRoute != nil {
		route, err = e.settlementRoute(ctx, obligationID, submitter.provider.Name(), eligibility.AmountKobo)
		if err != nil {
			e.mu.Unlock()
			return Attempt{}, err
		}
	}
	attempt := &Attempt{SettlementRoute: route, MandateReference: snapshot.MandateReference, ID: attemptID, ReservationID: reservation.ID, ObligationID: obligationID, Provider: submitter.provider.Name(), ExternalReference: "kredit-" + attemptID, Currency: snapshot.Currency, RequestedAmountKobo: eligibility.AmountKobo, State: AttemptPending, AttemptNumber: number, RequestedAt: e.now()}
	e.reservations[reservation.ID] = reservation
	e.attempts[attempt.ID] = attempt
	e.byKey[fmt.Sprintf("%d:%s:%s", len(obligationID), obligationID, idempotencyKey)] = attempt.ID
	e.byExternal[attempt.ExternalReference] = attempt.ID
	e.mu.Unlock()
	response, submitErr := submitter.provider.Submit(ctx, Request{SettlementRoute: attempt.SettlementRoute, MandateReference: attempt.MandateReference, ExternalReference: attempt.ExternalReference, ObligationID: obligationID, BuyerUserID: snapshot.BuyerUserID, AmountKobo: attempt.RequestedAmountKobo, Currency: snapshot.Currency})
	if errors.Is(submitErr, ErrNotSubmitted) {
		return e.releaseUnsubmitted(attempt.ID)
	}
	if submitErr != nil {
		response = Response{State: ProviderTimeout}
	}
	event := Webhook{EventID: "provider-event-" + attempt.ID, ExternalReference: attempt.ExternalReference, State: response.State, ProviderCollectionID: response.ProviderCollectionID, SucceededAmountKobo: response.SucceededAmountKobo, FailureCode: response.FailureCode, Retryable: response.Retryable, SettlementState: response.SettlementState, SettlementReference: response.SettlementReference}
	if signer, ok := submitter.provider.(WebhookSigner); ok {
		event.Signature = signer.Sign(event)
	}
	if _, err = e.ProcessWebhook(ctx, event); err != nil {
		return Attempt{}, err
	}
	e.mu.Lock()
	out := cloneAttempt(*attempt)
	e.mu.Unlock()
	return out, nil
}

// SignalWebhook authenticates and records a public callback without trusting
// callback-supplied money or terminal state. Reconcile performs the independent
// provider lookup that is allowed to change financial state.
func (e *Engine) SignalWebhook(_ context.Context, event Webhook) (Attempt, error) {
	if event.EventID == "" || event.ExternalReference == "" {
		return Attempt{}, errors.New("invalid collection webhook signature")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	attempt := e.attempts[e.byExternal[event.ExternalReference]]
	if attempt == nil {
		return Attempt{}, errors.New("collection attempt not found")
	}
	provider := e.providerForLocked(attempt.Provider)
	if provider == nil || !provider.VerifyWebhook(event) {
		return Attempt{}, errors.New("original provider webhook authentication failed")
	}
	signalKey := "signal:" + attempt.ID + ":" + event.EventID
	if e.events[signalKey] {
		return cloneAttempt(*attempt), nil
	}
	if attempt.ProviderCollectionID != "" && event.ProviderCollectionID != "" && attempt.ProviderCollectionID != event.ProviderCollectionID {
		return Attempt{}, errors.New("provider collection identity changed; reconciliation required")
	}
	if attempt.State == AttemptPending {
		attempt.State = AttemptSubmitted
	}
	e.events[signalKey] = true
	return cloneAttempt(*attempt), nil
}

func (e *Engine) ProcessWebhook(ctx context.Context, event Webhook) (Attempt, error) {
	if event.EventID == "" || event.ExternalReference == "" {
		return Attempt{}, errors.New("invalid collection webhook signature")
	}
	e.mu.Lock()
	original := e.attempts[e.byExternal[event.ExternalReference]]
	if original == nil {
		e.mu.Unlock()
		return Attempt{}, errors.New("collection attempt not found")
	}
	source := e.providerForLocked(original.Provider)
	if source == nil || !source.VerifyWebhook(event) {
		e.mu.Unlock()
		return Attempt{}, errors.New("original provider webhook authentication failed")
	}
	eventKey := "webhook:" + original.ID + ":" + event.EventID
	if e.events[eventKey] {
		id := e.byExternal[event.ExternalReference]
		attempt := e.attempts[id]
		if attempt == nil {
			e.mu.Unlock()
			return Attempt{}, errors.New("collection attempt not found")
		}
		out := cloneAttempt(*attempt)
		e.mu.Unlock()
		return out, nil
	}
	attemptID := e.byExternal[event.ExternalReference]
	attempt := e.attempts[attemptID]
	if attempt == nil {
		e.mu.Unlock()
		return Attempt{}, errors.New("collection attempt not found")
	}
	if event.State == ProviderFailed && event.SucceededAmountKobo != 0 {
		e.mu.Unlock()
		return Attempt{}, errors.New("failed outcome contains recovered money; reconciliation required")
	}
	if attempt.ProviderCollectionID != "" && event.ProviderCollectionID != "" && attempt.ProviderCollectionID != event.ProviderCollectionID {
		e.mu.Unlock()
		return Attempt{}, errors.New("provider collection identity changed; reconciliation required")
	}
	if attempt.SettlementState == ProviderReversed && event.State != ProviderReversed {
		event.SettlementState = ""
		event.SettlementReference = ""
		if event.State == ProviderSettled || event.State == ProviderSettlementPending {
			e.events[eventKey] = true
			out := cloneAttempt(*attempt)
			e.mu.Unlock()
			return out, nil
		}
	}
	if attempt.SettlementState == ProviderSettled && (event.State == ProviderSettlementPending || event.SettlementState == ProviderSettlementPending) {
		event.SettlementState = ""
		event.SettlementReference = ""
		if event.State == ProviderSettlementPending {
			e.events[eventKey] = true
			out := cloneAttempt(*attempt)
			e.mu.Unlock()
			return out, nil
		}
	}
	unresolved := attempt.State == AttemptPending || attempt.State == AttemptSubmitted || attempt.State == AttemptUnknown
	if unresolved && event.SucceededAmountKobo > 0 && (event.State == ProviderSettled || event.State == ProviderSettlementPending) {
		// Money that is settling was collected. Record the payment first; the
		// settlement state travels with it.
		event.SettlementState = event.State
		event.State = ProviderSucceeded
		if event.SucceededAmountKobo < attempt.RequestedAmountKobo {
			event.State = ProviderPartial
		}
	}
	if attempt.State == AttemptCancelled {
		if event.SucceededAmountKobo != 0 || event.State == ProviderSucceeded || event.State == ProviderPartial || event.State == ProviderSettled || event.State == ProviderSettlementPending {
			e.mu.Unlock()
			return Attempt{}, errors.New("provider outcome conflicts with confirmed cancellation; controlled reconciliation required")
		}
		if event.State == ProviderReversed {
			attempt.SettlementState = event.State
			if event.SettlementReference != "" {
				attempt.SettlementReference = event.SettlementReference
			}
		}
		e.events[eventKey] = true
		out := cloneAttempt(*attempt)
		e.mu.Unlock()
		return out, nil
	}
	if attempt.State == AttemptSucceeded || attempt.State == AttemptPartial || attempt.State == AttemptFailed {
		if (event.State == ProviderSucceeded || event.State == ProviderPartial) && event.SucceededAmountKobo != attempt.SucceededAmountKobo || event.State == ProviderFailed && attempt.SucceededAmountKobo > 0 {
			e.mu.Unlock()
			return Attempt{}, errors.New("provider outcome conflicts with recorded financial result; controlled reconciliation required")
		}
		if (event.State == ProviderSettled || event.State == ProviderSettlementPending) && event.SucceededAmountKobo > 0 && event.SucceededAmountKobo != attempt.SucceededAmountKobo {
			e.mu.Unlock()
			return Attempt{}, errors.New("provider settlement amount conflicts with recorded financial result; controlled reconciliation required")
		}
		if event.State == ProviderSettled || event.State == ProviderSettlementPending || event.State == ProviderReversed {
			attempt.SettlementState = event.State
			if event.SettlementReference != "" {
				attempt.SettlementReference = event.SettlementReference
			}
			e.events[eventKey] = true
			out := cloneAttempt(*attempt)
			e.mu.Unlock()
			return out, nil
		}
		if event.SettlementState != "" {
			attempt.SettlementState = event.SettlementState
			if event.SettlementReference != "" {
				attempt.SettlementReference = event.SettlementReference
			}
		}
		e.events[eventKey] = true
		out := cloneAttempt(*attempt)
		e.mu.Unlock()
		return out, nil
	}
	if event.State == ProviderSettled || event.State == ProviderSettlementPending || event.State == ProviderReversed {
		attempt.SettlementState = event.State
		if event.SettlementReference != "" {
			attempt.SettlementReference = event.SettlementReference
		}
		e.events[eventKey] = true
		out := cloneAttempt(*attempt)
		e.mu.Unlock()
		return out, nil
	}
	if event.State == ProviderPending || event.State == ProviderTimeout {
		if event.ProviderCollectionID != "" {
			attempt.ProviderCollectionID = event.ProviderCollectionID
		}
		if event.State == ProviderTimeout {
			attempt.State = AttemptUnknown
		} else {
			attempt.State = AttemptSubmitted
		}
		e.events[eventKey] = true
		out := cloneAttempt(*attempt)
		e.mu.Unlock()
		return out, nil
	}
	if event.State != ProviderSucceeded && event.State != ProviderPartial && event.State != ProviderFailed {
		e.mu.Unlock()
		return Attempt{}, errors.New("unrecognized provider outcome; reconciliation required")
	}
	if event.SucceededAmountKobo < 0 || event.SucceededAmountKobo > attempt.RequestedAmountKobo {
		e.mu.Unlock()
		return Attempt{}, errors.New("provider amount outside reserved amount")
	}
	if event.State == ProviderSucceeded || event.State == ProviderPartial {
		if event.SucceededAmountKobo == 0 {
			e.mu.Unlock()
			return Attempt{}, errors.New("successful collection amount must be positive")
		}
		if e.payments == nil {
			e.mu.Unlock()
			return Attempt{}, errors.New("payment store unavailable")
		}
		// PostgresEngine supplies recordPayment, which records the payment in the
		// same transaction as this attempt: both commit or neither does.
		record := e.recordPayment
		if record == nil {
			record = func(ctx context.Context, input payments.RecordInput) error {
				_, _, err := e.payments.RecordContext(ctx, input)
				return err
			}
		}
		err := record(ctx, payments.RecordInput{ObligationID: attempt.ObligationID, SourceType: payments.SourceCollected, AmountKobo: event.SucceededAmountKobo, Provider: attempt.Provider, ProviderReference: event.ProviderCollectionID, PaidAt: time.Time{}, RecordedBy: payments.CollectionRecorder, IdempotencyKey: payments.CollectionKeyPrefix + attempt.ID})
		if err != nil {
			e.mu.Unlock()
			return Attempt{}, err
		}
		attempt.SucceededAmountKobo = event.SucceededAmountKobo
		attempt.ProviderCollectionID = event.ProviderCollectionID
		if event.SettlementState != "" {
			attempt.SettlementState = event.SettlementState
		}
		if event.SettlementReference != "" {
			attempt.SettlementReference = event.SettlementReference
		}
		attempt.FinalAt = e.now()
		if event.SucceededAmountKobo < attempt.RequestedAmountKobo {
			attempt.State = AttemptPartial
			attempt.RetryClassification = "partial"
			attempt.NextRetryAt = e.now().Add(24 * time.Hour)
		} else {
			attempt.State = AttemptSucceeded
		}
		if reservation := e.reservations[attempt.ReservationID]; reservation != nil {
			reservation.State = ReservationReleased
		}
		e.events[eventKey] = true
		out := cloneAttempt(*attempt)
		e.mu.Unlock()
		return out, nil
	}
	attempt.State = AttemptFailed
	if event.ProviderCollectionID != "" {
		attempt.ProviderCollectionID = event.ProviderCollectionID
	}
	attempt.FailureCode = event.FailureCode
	attempt.RetryClassification = retryClass(event.Retryable, event.FailureCode)
	attempt.FinalAt = e.now()
	if event.Retryable {
		attempt.NextRetryAt = e.now().Add(24 * time.Hour)
	}
	if reservation := e.reservations[attempt.ReservationID]; reservation != nil {
		reservation.State = ReservationReleased
	}
	e.events[eventKey] = true
	out := cloneAttempt(*attempt)
	e.mu.Unlock()
	return out, nil
}

// ResolveNotReceived releases an unanswered debit after the provider confirms,
// long after it was sent, that no such debit exists. It repeats the lookup
// itself so that an operator can never release a debit the provider does hold;
// any other answer is recorded as the result instead.
func (e *Engine) ResolveNotReceived(ctx context.Context, attemptID string) (Attempt, error) {
	attempt, err := e.Reconcile(ctx, attemptID)
	if !errors.Is(err, ErrCollectionNotFound) {
		return attempt, err
	}
	return e.releaseNotReceived(attemptID, err)
}

// releaseNotReceived acts on the provider's statement, missing, that it holds no
// such debit.
func (e *Engine) releaseNotReceived(attemptID string, missing error) (Attempt, error) {
	e.mu.Lock()
	saved := e.attempts[attemptID]
	recent := saved != nil && e.now().Sub(saved.RequestedAt) < NotReceivedAfter
	e.mu.Unlock()
	if recent {
		return Attempt{}, missing
	}
	return e.releaseUnsubmitted(attemptID)
}

func (e *Engine) Reconcile(ctx context.Context, attemptID string) (Attempt, error) {
	event, err := e.lookupOutcome(ctx, attemptID)
	if err != nil {
		return Attempt{}, err
	}
	return e.ProcessWebhook(ctx, event)
}

// lookupOutcome asks the original provider for a debit's result and changes
// nothing, so a durable engine can call it with no transaction open.
func (e *Engine) lookupOutcome(ctx context.Context, attemptID string) (Webhook, error) {
	e.mu.Lock()
	attempt := e.attempts[attemptID]
	if attempt == nil {
		e.mu.Unlock()
		return Webhook{}, errors.New("collection attempt not found")
	}
	saved := cloneAttempt(*attempt)
	e.mu.Unlock()
	provider, err := e.providerFor(saved.Provider)
	if err != nil {
		return Webhook{}, err
	}
	currency := saved.Currency
	if currency == "" {
		currency = "NGN"
	}
	var response Response
	if lookup, ok := provider.(ReferenceLookupProvider); ok && saved.MandateReference != "" {
		response, err = lookup.GetByReference(ctx, Request{SettlementRoute: saved.SettlementRoute, CollectionReference: saved.ProviderCollectionID, MandateReference: saved.MandateReference, ExternalReference: saved.ExternalReference, ObligationID: saved.ObligationID, AmountKobo: saved.RequestedAmountKobo, Currency: currency})
	} else if saved.ProviderCollectionID != "" {
		response, err = provider.Get(ctx, saved.ProviderCollectionID)
	} else {
		return Webhook{}, errors.New("provider collection identity not available; reconciliation required")
	}
	if err != nil {
		return Webhook{}, err
	}
	if saved.ProviderCollectionID != "" && response.ProviderCollectionID != saved.ProviderCollectionID {
		return Webhook{}, errors.New("provider lookup returned a different collection identity")
	}
	if response.ProviderCollectionID == "" {
		return Webhook{}, errors.New("provider lookup did not return a collection identity")
	}
	if saved.SucceededAmountKobo > 0 && !confirmsRecorded(response, saved.SucceededAmountKobo) {
		return Webhook{}, ErrPaymentNotConfirmed
	}
	encoded, _ := json.Marshal(response)
	digest := sha256.Sum256(encoded)
	event := Webhook{EventID: fmt.Sprintf("reconcile-%s-%x", attemptID, digest), ExternalReference: saved.ExternalReference, State: response.State, ProviderCollectionID: response.ProviderCollectionID, SucceededAmountKobo: response.SucceededAmountKobo, FailureCode: response.FailureCode, Retryable: response.Retryable, SettlementState: response.SettlementState, SettlementReference: response.SettlementReference}
	if signer, ok := provider.(WebhookSigner); ok {
		event.Signature = signer.Sign(event)
	}
	return event, nil
}

// confirmsRecorded reports whether a lookup agrees with money already recorded.
// A settlement answer may omit the amount, but may not name a different one.
func confirmsRecorded(response Response, recorded ledger.Money) bool {
	switch response.State {
	case ProviderReversed:
		return true
	case ProviderSettled, ProviderSettlementPending:
		return response.SucceededAmountKobo == 0 || response.SucceededAmountKobo == recorded
	case ProviderSucceeded, ProviderPartial:
		return response.SucceededAmountKobo == recorded
	}
	return false
}
func (e *Engine) Retry(ctx context.Context, attemptID string, now time.Time) (Attempt, error) {
	e.mu.Lock()
	attempt := e.attempts[attemptID]
	if attempt == nil {
		e.mu.Unlock()
		return Attempt{}, errors.New("collection attempt not found")
	}
	if attempt.State != AttemptFailed && attempt.State != AttemptPartial {
		e.mu.Unlock()
		return Attempt{}, errors.New("attempt is not retryable")
	}
	if e.maxRetries > 0 && attempt.AttemptNumber >= e.maxRetries && attempt.RetryClassification != RetryNotSubmitted {
		e.mu.Unlock()
		return Attempt{}, errors.New("collection retry limit reached")
	}
	if attempt.RetryClassification == "final" {
		e.mu.Unlock()
		return Attempt{}, errors.New("attempt has final failure")
	}
	if !attempt.NextRetryAt.IsZero() && now.Before(attempt.NextRetryAt) {
		e.mu.Unlock()
		return Attempt{}, errors.New("retry is not yet eligible")
	}
	obligationID := attempt.ObligationID
	e.mu.Unlock()
	return e.Start(ctx, obligationID, "retry:"+attemptID, now)
}
func (e *Engine) Cancel(ctx context.Context, attemptID string) (Attempt, error) {
	providerID, err := e.requestCancellation(ctx, attemptID)
	if err != nil {
		return Attempt{}, err
	}
	return e.confirmCancellation(attemptID, providerID)
}

// requestCancellation asks the provider to stop a debit and changes nothing, so
// a durable engine can call it with no transaction open. It returns the
// identity of the debit the provider confirmed as stopped.
func (e *Engine) requestCancellation(ctx context.Context, attemptID string) (string, error) {
	e.mu.Lock()
	attempt := e.attempts[attemptID]
	if attempt == nil {
		e.mu.Unlock()
		return "", nothingSent(errors.New("collection attempt not found"))
	}
	if attempt.State != AttemptPending && attempt.State != AttemptSubmitted && attempt.State != AttemptUnknown {
		e.mu.Unlock()
		return "", nothingSent(errors.New("attempt cannot be cancelled in its current state"))
	}
	providerID := attempt.ProviderCollectionID
	source := e.providerForLocked(attempt.Provider)
	provider, ok := source.(CancellationProvider)
	capabilities := Capabilities{}
	if cp, supported := source.(CapabilityProvider); supported {
		capabilities = cp.Capabilities()
	}
	if !ok || !capabilities.Reversal {
		e.mu.Unlock()
		return "", nothingSent(errors.New("collection provider does not permit cancellation"))
	}
	e.mu.Unlock()
	if providerID == "" {
		return "", nothingSent(errors.New("provider collection id not available"))
	}
	response, err := provider.Cancel(ctx, providerID)
	if err != nil {
		return "", err
	}
	if response.State != ProviderReversed {
		return "", errors.New("provider did not confirm cancellation")
	}
	if response.ProviderCollectionID != providerID {
		return "", errors.New("provider cancellation returned a different collection identity")
	}
	return providerID, nil
}

// confirmCancellation records a cancellation the provider has confirmed. The
// attempt is checked again: its result may have arrived in the meantime.
func (e *Engine) confirmCancellation(attemptID, providerID string) (Attempt, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	attempt := e.attempts[attemptID]
	if attempt == nil {
		return Attempt{}, errors.New("collection attempt not found")
	}
	if attempt.State == AttemptCancelled && attempt.ProviderCollectionID == providerID {
		return cloneAttempt(*attempt), nil
	}
	if attempt.ProviderCollectionID != providerID || (attempt.State != AttemptPending && attempt.State != AttemptSubmitted && attempt.State != AttemptUnknown) {
		return Attempt{}, errors.New("collection result changed during cancellation; reconciliation required")
	}
	attempt.State, attempt.FinalAt = AttemptCancelled, e.now()
	if reservation := e.reservations[attempt.ReservationID]; reservation != nil {
		reservation.State = ReservationReleased
	}
	return cloneAttempt(*attempt), nil
}
func (e *Engine) GetAttempt(id string) (Attempt, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	attempt, ok := e.attempts[id]
	if !ok {
		return Attempt{}, false
	}
	return cloneAttempt(*attempt), true
}
func (e *Engine) ListAttempts(obligationID string) []Attempt {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []Attempt{}
	for _, attempt := range e.attempts {
		if attempt.ObligationID == obligationID {
			out = append(out, cloneAttempt(*attempt))
		}
	}
	return out
}
func retryClass(retryable bool, _ string) string {
	if retryable {
		return "retryable"
	}
	return "final"
}
func cloneAttempt(v Attempt) Attempt {
	if v.SettlementRoute != nil {
		route := *v.SettlementRoute
		if route.BaseFees != nil {
			route.BaseFees = slices.Clone(route.BaseFees)
		}
		v.SettlementRoute = &route
	}
	return v
}

// OptimizeCollectionWindow returns the earliest safe banking window for an automated
// debit in Nigeria (Africa/Lagos timezone, UTC+1). It avoids weekend interbank
// downtime by rolling Saturday and Sunday dates to Monday morning at 05:00 WAT,
// which triggers collections before merchants transfer daily POS/store float.
func OptimizeCollectionWindow(t time.Time) time.Time {
	const targetHour = 5
	lagos := time.FixedZone("WAT", 3600)

	date := rollToBankingDay(t.In(lagos))
	result := time.Date(date.Year(), date.Month(), date.Day(), targetHour, 0, 0, 0, lagos)
	for result.Before(t) {
		result = rollToBankingDay(result.AddDate(0, 0, 1))
		result = time.Date(result.Year(), result.Month(), result.Day(), targetHour, 0, 0, 0, lagos)
	}
	return result.UTC()
}

// rollToBankingDay moves a weekend date forward to the following Monday.
// Nigerian interbank direct debit does not settle at the weekend.
func rollToBankingDay(value time.Time) time.Time {
	switch value.Weekday() {
	case time.Saturday:
		return value.AddDate(0, 0, 2)
	case time.Sunday:
		return value.AddDate(0, 0, 1)
	default:
		return value
	}
}
