package collections

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"kredit/internal/billing"
	"kredit/internal/businesspolicy"
	"kredit/internal/db"
	"kredit/internal/ledger"
	"kredit/internal/payments"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresEngine struct {
	requireSettlementRoute bool
	noticeMinimum          time.Duration
	pool                   collectionDatabase
	base                   *Engine
}

// transactionalPayments records a payment inside the caller's transaction.
type transactionalPayments interface {
	RecordTx(context.Context, pgx.Tx, payments.RecordInput) (payments.Payment, payments.Allocation, error)
	AfterCommit(string)
}

type collectionDatabase interface {
	Begin(context.Context) (pgx.Tx, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

var _ Service = (*PostgresEngine)(nil)

func NewPostgresEngine(pool *pgxpool.Pool, base *Engine) *PostgresEngine {
	if base == nil {
		base = NewEngine(nil, nil, nil, nil)
	}
	return &PostgresEngine{pool: pool, base: base}
}
func (e *PostgresEngine) RequirePriorNotice(delay time.Duration) { e.noticeMinimum = delay }
func (e *PostgresEngine) ProviderStatus() ProviderStatus         { return e.base.ProviderStatus() }
func (e *PostgresEngine) SelectProvider(request SelectionRequest) (Selection, error) {
	return e.base.SelectProvider(request)
}
func (e *PostgresEngine) ResolveMandateProvider(name string, request SelectionRequest) (Selection, error) {
	return e.base.ResolveMandateProvider(name, request)
}
func (e *PostgresEngine) SetFeatureEnabled(value bool) { e.base.SetFeatureEnabled(value) }
func (e *PostgresEngine) SetMaxRetries(value int)      { e.base.SetMaxRetries(value) }
func (e *PostgresEngine) Eligibility(id string, now time.Time) (Eligibility, error) {
	return e.EligibilityContext(context.Background(), id, now)
}
func (e *PostgresEngine) EligibilityContext(ctx context.Context, id string, now time.Time) (Eligibility, error) {
	local, err := e.load(ctx, id)
	if err != nil {
		return Eligibility{}, err
	}
	return local.EligibilityContext(ctx, id, now)
}

// reserveProvider captures a debit intent without doing network I/O. The
// reservation and reference must commit before Submit can reach a bank.
//
// Every provider the debit could reach is wrapped, not only the configured
// active one. A mandate pins its debit to the provider that holds it, so on a
// deployment with more than one provider an unwrapped provider would let a
// pinned debit reach a bank before its reservation had committed.
type reserveProvider struct {
	Provider
	capture *capturedRequest
}

// capturedRequest is shared by every wrapper, so the caller reads back the one
// request that was made without having to know which provider made it.
type capturedRequest struct{ request *Request }

func (p *reserveProvider) Submit(_ context.Context, request Request) (Response, error) {
	if p.capture != nil {
		p.capture.request = &request
	}
	return Response{State: ProviderPending}, nil
}
func (p *reserveProvider) Capabilities() Capabilities {
	if provider, ok := p.Provider.(CapabilityProvider); ok {
		return provider.Capabilities()
	}
	return Capabilities{}
}

// Unwrap keeps the wrapped provider's approval record and health visible to
// routing while a submission is being prepared.
func (p *reserveProvider) Unwrap() Provider { return p.Provider }
func (p *reserveProvider) Health() HealthStatus {
	if provider, ok := p.Provider.(HealthProvider); ok {
		return provider.Health()
	}
	return HealthStatus{State: CircuitClosed, Healthy: true}
}
func (p *reserveProvider) Sign(event Webhook) string {
	if signer, ok := p.Provider.(WebhookSigner); ok {
		return signer.Sign(event)
	}
	return ""
}
func (e *PostgresEngine) Start(ctx context.Context, id, key string, now time.Time) (Attempt, error) {
	return e.submitPrepared(ctx, id, func(local *Engine) (Attempt, error) { return local.Start(ctx, id, key, now) })
}

func (e *PostgresEngine) StartVoluntary(ctx context.Context, id string, amount ledger.Money, key string, now time.Time) (Attempt, error) {
	return e.submitPrepared(ctx, id, func(local *Engine) (Attempt, error) { return local.StartVoluntary(ctx, id, amount, key, now) })
}
func (e *PostgresEngine) submitPrepared(ctx context.Context, id string, prepare func(*Engine) (Attempt, error)) (Attempt, error) {
	var result Attempt
	var request *Request
	err := e.mutate(ctx, id, func(local *Engine) error {
		capture := local.reserveEveryProvider()
		var err error
		result, err = prepare(local)
		request = capture.request
		if err == nil && request != nil {
			// Reserved, not yet sent: SUBMITTED here would tell the buyer about
			// a debit that may still turn out never to have left.
			local.attempts[result.ID].State, result.State = AttemptPending, AttemptPending
		}
		return err
	})
	if err != nil || request == nil {
		return result, nothingSent(err)
	}
	// No resubmission after a crash here: reconciliation uses the saved request.
	provider, routeErr := e.base.providerFor(result.Provider)
	if routeErr != nil {
		return result, nothingSent(routeErr)
	}
	response, submitErr := provider.Submit(ctx, *request)
	if errors.Is(submitErr, ErrNotSubmitted) {
		// Nothing was sent, so nothing will ever report back. Record that even
		// when the caller has gone, or the reservation blocks this debt forever.
		attemptID := result.ID
		err = saveOutcome(ctx, func(ctx context.Context) error {
			return e.mutate(ctx, id, func(local *Engine) error {
				var operationErr error
				result, operationErr = local.releaseUnsubmitted(attemptID)
				return operationErr
			})
		})
		return result, err
	}
	if submitErr != nil {
		response = Response{State: ProviderTimeout}
	}
	event := Webhook{EventID: "provider-submission:" + result.ID, ExternalReference: result.ExternalReference,
		ProviderCollectionID: response.ProviderCollectionID, State: response.State,
		SucceededAmountKobo: response.SucceededAmountKobo, FailureCode: response.FailureCode,
		Retryable: response.Retryable, SettlementState: response.SettlementState, SettlementReference: response.SettlementReference}
	if signer, ok := provider.(WebhookSigner); ok {
		event.Signature = signer.Sign(event)
	}
	err = saveOutcome(ctx, func(ctx context.Context) error {
		var saveErr error
		result, saveErr = e.ProcessWebhook(ctx, event)
		return saveErr
	})
	return result, err
}

// saveOutcome records an answer already received from a provider. The provider
// has acted, so the answer is saved even if the person who asked has gone, and
// it waits for a mutation in progress instead of being dropped.
func saveOutcome(ctx context.Context, save func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	for {
		err := save(ctx)
		if !errors.Is(err, errCollectionBusy) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(100 * time.Millisecond):
		}
	}
}

var errCollectionBusy = errors.New("collection operation is busy; retry with the same key")

func (e *PostgresEngine) ProcessWebhook(ctx context.Context, event Webhook) (Attempt, error) {
	id, organizationID, err := e.obligationForExternal(ctx, event.ExternalReference)
	if err != nil {
		return Attempt{}, err
	}
	ctx, err = e.scopeTenantContext(ctx, organizationID)
	if err != nil {
		return Attempt{}, err
	}
	var result Attempt
	err = e.mutate(ctx, id, func(local *Engine) error {
		var operationErr error
		result, operationErr = local.ProcessWebhook(ctx, event)
		return operationErr
	})
	return result, err
}
func (e *PostgresEngine) SignalWebhook(ctx context.Context, event Webhook) (Attempt, error) {
	id, organizationID, err := e.obligationForExternal(ctx, event.ExternalReference)
	if err != nil {
		return Attempt{}, err
	}
	ctx, err = e.scopeTenantContext(ctx, organizationID)
	if err != nil {
		return Attempt{}, err
	}
	var result Attempt
	err = e.mutate(ctx, id, func(local *Engine) error {
		var operationErr error
		result, operationErr = local.SignalWebhook(ctx, event)
		return operationErr
	})
	return result, err
}
func (e *PostgresEngine) Reconcile(ctx context.Context, attemptID string) (Attempt, error) {
	return e.resolve(ctx, attemptID, nil)
}
func (e *PostgresEngine) ResolveNotReceived(ctx context.Context, attemptID string) (Attempt, error) {
	return e.resolve(ctx, attemptID, (*Engine).releaseNotReceived)
}

// resolve asks the provider with no transaction, lock or connection held, then
// records its answer. ProcessWebhook compares that answer with the attempt as it
// is by then, so a result that arrived in the meantime is never overwritten.
func (e *PostgresEngine) resolve(ctx context.Context, attemptID string, missing func(*Engine, string, error) (Attempt, error)) (Attempt, error) {
	id, organizationID, err := e.obligationForAttempt(ctx, attemptID)
	if err != nil {
		return Attempt{}, err
	}
	ctx, err = e.scopeTenantContext(ctx, organizationID)
	if err != nil {
		return Attempt{}, err
	}
	saved, err := e.load(ctx, id)
	if err != nil {
		return Attempt{}, err
	}
	event, lookupErr := saved.lookupOutcome(ctx, attemptID)
	if lookupErr != nil && (missing == nil || !errors.Is(lookupErr, ErrCollectionNotFound)) {
		return Attempt{}, lookupErr
	}
	var result Attempt
	err = saveOutcome(ctx, func(ctx context.Context) error {
		return e.mutate(ctx, id, func(local *Engine) error {
			var operationErr error
			if lookupErr != nil {
				result, operationErr = missing(local, attemptID, lookupErr)
			} else {
				result, operationErr = local.ProcessWebhook(ctx, event)
			}
			return operationErr
		})
	})
	return result, err
}
func (e *PostgresEngine) Retry(ctx context.Context, attemptID string, now time.Time) (Attempt, error) {
	id, organizationID, err := e.obligationForAttempt(ctx, attemptID)
	if err != nil {
		return Attempt{}, nothingSent(err)
	}
	ctx, err = e.scopeTenantContext(ctx, organizationID)
	if err != nil {
		return Attempt{}, nothingSent(err)
	}
	return e.submitPrepared(ctx, id, func(local *Engine) (Attempt, error) { return local.Retry(ctx, attemptID, now) })
}
func (e *PostgresEngine) Cancel(ctx context.Context, attemptID string) (Attempt, error) {
	id, organizationID, err := e.obligationForAttempt(ctx, attemptID)
	if err != nil {
		return Attempt{}, nothingSent(err)
	}
	ctx, err = e.scopeTenantContext(ctx, organizationID)
	if err != nil {
		return Attempt{}, nothingSent(err)
	}
	saved, err := e.load(ctx, id)
	if err != nil {
		return Attempt{}, nothingSent(err)
	}
	providerID, err := saved.requestCancellation(ctx, attemptID)
	if err != nil {
		return Attempt{}, err
	}
	var result Attempt
	err = saveOutcome(ctx, func(ctx context.Context) error {
		return e.mutate(ctx, id, func(local *Engine) error {
			var operationErr error
			result, operationErr = local.confirmCancellation(attemptID, providerID)
			return operationErr
		})
	})
	return result, err
}
func (e *PostgresEngine) GetAttempt(attemptID string) (Attempt, bool) {
	return e.GetAttemptContext(context.Background(), attemptID)
}
func (e *PostgresEngine) GetAttemptContext(ctx context.Context, attemptID string) (Attempt, bool) {
	id, organizationID, err := e.obligationForAttempt(ctx, attemptID)
	if err != nil {
		return Attempt{}, false
	}
	ctx, err = e.scopeTenantContext(ctx, organizationID)
	if err != nil {
		return Attempt{}, false
	}
	local, err := e.load(ctx, id)
	if err != nil {
		return Attempt{}, false
	}
	return local.GetAttempt(attemptID)
}
func (e *PostgresEngine) ListAttempts(id string) []Attempt {
	local, err := e.load(context.Background(), id)
	if err != nil {
		return []Attempt{}
	}
	return local.ListAttempts(id)
}

type persistedCollection struct {
	Reservations []CollectionReservation `json:"reservations"`
	Attempts     []Attempt               `json:"attempts"`
	Events       []string                `json:"events"`
}

func (e *PostgresEngine) fresh() *Engine {
	e.base.mu.Lock()
	defer e.base.mu.Unlock()
	retained := map[string]Provider{}
	for name, provider := range e.base.retainedProviders {
		retained[name] = provider
	}
	active := map[string]*registration{}
	for name, entry := range e.base.activeProviders {
		active[name] = entry
	}
	return &Engine{retainedProviders: retained, activeProviders: active, activeSequence: e.base.activeSequence, requireApproval: e.base.requireApproval, provider: e.base.provider, payments: e.base.payments, snapshot: e.base.snapshot, contextSnapshot: e.base.contextSnapshot, due: e.base.due, contextDue: e.base.contextDue, reservations: map[string]*CollectionReservation{}, attempts: map[string]*Attempt{}, byKey: map[string]string{}, byExternal: map[string]string{}, events: map[string]bool{}, now: e.base.now, featureEnabled: e.base.featureEnabled, reservationTTL: e.base.reservationTTL, maxRetries: e.base.maxRetries}
}
func installCollection(local *Engine, state persistedCollection) {
	for _, value := range state.Reservations {
		item := value
		local.reservations[item.ID] = &item
		local.byKey[item.ObligationID+"\x00"+item.IdempotencyKey] = ""
	}
	for _, value := range state.Attempts {
		item := value
		local.attempts[item.ID] = &item
		local.byExternal[item.ExternalReference] = item.ID
		if reservation := local.reservations[item.ReservationID]; reservation != nil {
			local.byKey[reservation.ObligationID+"\x00"+reservation.IdempotencyKey] = item.ID
		}
	}
	for _, id := range state.Events {
		local.events[id] = true
	}
}
func snapshotCollection(local *Engine) persistedCollection {
	local.mu.Lock()
	defer local.mu.Unlock()
	state := persistedCollection{Reservations: []CollectionReservation{}, Attempts: []Attempt{}, Events: []string{}}
	for _, value := range local.reservations {
		state.Reservations = append(state.Reservations, *value)
	}
	for _, value := range local.attempts {
		state.Attempts = append(state.Attempts, *value)
	}
	for id := range local.events {
		state.Events = append(state.Events, id)
	}
	return state
}
func (e *PostgresEngine) mutate(ctx context.Context, id string, operation func(*Engine) error) error {
	if e == nil || e.pool == nil {
		return errors.New("collection database is not configured")
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := db.SetObligationContext(ctx, tx, id); err != nil {
		return err
	}
	policy, err := businesspolicy.ReadTx(ctx, tx)
	if err != nil {
		return err
	}
	// The database requires notice unless this deployment says none applies.
	minimum := e.noticeMinimum
	if minimum > 0 {
		if policy.Initialized {
			minimum = max(minimum, time.Duration(policy.Values.NoticeHours)*time.Hour)
		}
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.collection_notice_min_seconds',$1,true)`, fmt.Sprint(int64(minimum/time.Second))); err != nil {
		return err
	}
	// Serialize mutations of one collection without holding its obligation row
	// while a provider answers. Recording a payment takes that row lock later, in
	// this same transaction.
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1,73421))`, id).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return errCollectionBusy
	}
	var payload []byte
	err = tx.QueryRow(ctx, `SELECT aggregate FROM app.collection_aggregate_snapshots WHERE obligation_id=$1::uuid`, id).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		payload = nil
	} else if err != nil {
		return err
	}
	local := e.fresh()
	recorded := false
	recorder, transactional := e.base.payments.(transactionalPayments)
	if transactional {
		local.recordPayment = func(callCtx context.Context, input payments.RecordInput) error {
			_, _, err := recorder.RecordTx(callCtx, tx, input)
			recorded = recorded || err == nil
			return err
		}
	}
	if e.requireSettlementRoute {
		local.settlementRoute = func(callCtx context.Context, obligation, debiting string, amount ledger.Money) (*SettlementRoute, error) {
			route, err := freezeSettlementRoute(callCtx, tx, obligation)
			if err != nil {
				return nil, err
			}
			route.NetAmountKobo = amount
			if route.BillingMethod == "split_settlement" {
				route.BaseFees, route.FeeAmountKobo, err = billing.FreezeSplitTx(callCtx, tx, obligation, amount)
				if err != nil {
					return nil, err
				}
				route.NetAmountKobo = amount - route.FeeAmountKobo
			}
			route.Method = "reviewed_transfer"
			// Only the provider taking the debit can split it, and only to a
			// destination registered with that same provider. A seller whose
			// bank is registered elsewhere is paid by reviewed transfer.
			if routed := e.base.activeRegistration(debiting); routed != nil && route.Provider == debiting {
				if cp, ok := routed.provider.(CapabilityProvider); ok && cp.Capabilities().ProviderSplit && !cp.Capabilities().PartialRecovery && route.NetAmountKobo > 0 {
					route.Method = "provider_split"
				}
			}
			return route, nil
		}
	}
	if policy.Initialized {
		local.featureEnabled = local.featureEnabled && policy.Values.CollectionsEnabled
		if policy.Values.MaxRetries > 0 {
			local.maxRetries = int(policy.Values.MaxRetries)
		}
	}
	if len(payload) > 0 && string(payload) != "{}" {
		var state persistedCollection
		if err := json.Unmarshal(payload, &state); err != nil {
			return err
		}
		installCollection(local, state)
	}
	if err := operation(local); err != nil {
		return err
	}
	state := snapshotCollection(local)
	encoded, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO app.collection_aggregate_snapshots(obligation_id,aggregate) VALUES($1::uuid,$2::jsonb) ON CONFLICT(obligation_id) DO UPDATE SET aggregate=EXCLUDED.aggregate,version=app.collection_aggregate_snapshots.version+1,updated_at=now()`, id, encoded); err != nil {
		return err
	}
	if err := syncCollectionTx(ctx, tx, state); err != nil {
		return err
	}
	for _, a := range state.Attempts {
		if a.SettlementRoute == nil {
			continue
		}
		route, err := json.Marshal(a.SettlementRoute)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.collection_settlement_routes(attempt_id,obligation_id,supplier_organization_id,route) SELECT $1::uuid,o.id,o.supplier_organization_id,$3::jsonb FROM app.obligations o WHERE o.id=$2::uuid ON CONFLICT(attempt_id) DO NOTHING`, a.ID, a.ObligationID, route); err != nil {
			return err
		}
		var matches bool
		if err = tx.QueryRow(ctx, `SELECT route=$2::jsonb FROM app.collection_settlement_routes WHERE attempt_id=$1::uuid`, a.ID, route).Scan(&matches); err != nil {
			return err
		}
		if !matches {
			return errors.New("the saved settlement destination cannot change")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if recorded {
		recorder.AfterCommit(id)
	}
	return nil
}
func (e *PostgresEngine) load(ctx context.Context, id string) (*Engine, error) {
	if e == nil || e.pool == nil {
		return nil, errors.New("collection database is not configured")
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := db.SetObligationContext(ctx, tx, id); err != nil {
		return nil, err
	}
	var payload []byte
	if err := tx.QueryRow(ctx, `SELECT aggregate FROM app.collection_aggregate_snapshots WHERE obligation_id=$1::uuid`, id).Scan(&payload); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	local := e.fresh()
	policy, err := businesspolicy.ReadTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	if policy.Initialized {
		local.featureEnabled = local.featureEnabled && policy.Values.CollectionsEnabled
		if policy.Values.MaxRetries > 0 {
			local.maxRetries = int(policy.Values.MaxRetries)
		}
	}
	if len(payload) == 0 {
		return local, nil
	}
	var state persistedCollection
	if err := json.Unmarshal(payload, &state); err != nil {
		return nil, err
	}
	installCollection(local, state)
	return local, nil
}
func (e *PostgresEngine) scopeTenantContext(ctx context.Context, organizationID string) (context.Context, error) {
	if existing, ok := db.TenantFromContext(ctx); ok && existing.OrganizationID != "" {
		if existing.OrganizationID != organizationID {
			return nil, errors.New("collection resource is outside the authorized tenant")
		}
		return ctx, nil
	}
	return db.WithTenantContext(ctx, "", organizationID), nil
}
func (e *PostgresEngine) obligationForAttempt(ctx context.Context, id string) (string, string, error) {
	var obligation, organizationID string
	err := e.pool.QueryRow(ctx, `SELECT obligation_id::text,organization_id::text FROM app.collection_identity_by_attempt($1::uuid)`, id).Scan(&obligation, &organizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", errors.New("collection attempt not found")
	}
	return obligation, organizationID, err
}
func (e *PostgresEngine) obligationForExternal(ctx context.Context, reference string) (string, string, error) {
	var obligation, organizationID string
	err := e.pool.QueryRow(ctx, `SELECT obligation_id::text,organization_id::text FROM app.collection_identity_by_external($1)`, reference).Scan(&obligation, &organizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", errors.New("collection attempt not found")
	}
	return obligation, organizationID, err
}
func syncCollectionTx(ctx context.Context, tx pgx.Tx, state persistedCollection) error {
	for _, r := range state.Reservations {
		if _, err := tx.Exec(ctx, `INSERT INTO app.collection_reservations(id,obligation_id,schedule_item_id,outstanding_snapshot_version,reserved_amount_kobo,state,expires_at,idempotency_key,created_at) VALUES($1::uuid,$2::uuid,NULLIF($3,'')::uuid,$4,$5,$6,$7,$8,$9) ON CONFLICT(id) DO UPDATE SET state=EXCLUDED.state`, r.ID, r.ObligationID, r.ScheduleItemID, r.OutstandingVersion, int64(r.ReservedAmountKobo), r.State, r.ExpiresAt, "collection:"+r.ID, r.CreatedAt); err != nil {
			return err
		}
	}
	for _, a := range state.Attempts {
		// Bind a new request to the exact mandate whose capacity was reserved.
		// Existing attempts retain that binding even after mandate renewal.
		var mismatched bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.collection_reservations r JOIN app.payment_mandates m ON m.id=r.mandate_id WHERE r.id=$1::uuid AND (m.provider<>$2 OR m.provider_mandate_id<>$3) AND NOT EXISTS(SELECT 1 FROM app.collection_attempts WHERE id=$4::uuid))`, a.ReservationID, a.Provider, a.MandateReference, a.ID).Scan(&mismatched); err != nil {
			return err
		}
		if mismatched {
			return errors.New("collection mandate changed before reservation; refresh eligibility")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.collection_attempts(id,reservation_id,obligation_id,provider,provider_collection_id,external_reference,requested_amount_kobo,succeeded_amount_kobo,state,attempt_number,retry_classification,failure_code,requested_at,final_at,settlement_state,settlement_reference) VALUES($1::uuid,$2::uuid,$3::uuid,$4,NULLIF($5,''),$6,$7,$8,$9,$10,NULLIF($11,''),NULLIF($12,''),$13,$14,NULLIF($15,''),NULLIF($16,'')) ON CONFLICT(id) DO UPDATE SET provider_collection_id=EXCLUDED.provider_collection_id,succeeded_amount_kobo=EXCLUDED.succeeded_amount_kobo,state=EXCLUDED.state,attempt_number=EXCLUDED.attempt_number,retry_classification=EXCLUDED.retry_classification,failure_code=EXCLUDED.failure_code,final_at=EXCLUDED.final_at,settlement_state=EXCLUDED.settlement_state,settlement_reference=EXCLUDED.settlement_reference`, a.ID, a.ReservationID, a.ObligationID, a.Provider, a.ProviderCollectionID, a.ExternalReference, int64(a.RequestedAmountKobo), int64(a.SucceededAmountKobo), a.State, a.AttemptNumber, a.RetryClassification, a.FailureCode, a.RequestedAt, nullableCollectionTime(a.FinalAt), a.SettlementState, a.SettlementReference); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app.collection_attempts SET next_retry_at=$2 WHERE id=$1::uuid`, a.ID, nullableCollectionTime(a.NextRetryAt)); err != nil {
			return err
		}
		eventType := map[string]string{AttemptPending: "COLLECTION_INITIATED", AttemptSubmitted: "COLLECTION_INITIATED", AttemptUnknown: "COLLECTION_UNCERTAIN", AttemptSucceeded: "COLLECTION_SUCCESSFUL", AttemptPartial: "PARTIAL_COLLECTION", AttemptFailed: "COLLECTION_FAILED", AttemptCancelled: "COLLECTION_CANCELLED"}[a.State]
		key := fmt.Sprintf("attempt:%s:%s:%d", a.ID, eventType, a.SucceededAmountKobo)
		if _, err := tx.Exec(ctx, `INSERT INTO app.collection_events(attempt_id,obligation_id,event_type,amount_kobo,correlation_id,idempotency_key) VALUES($1::uuid,$2::uuid,$3,$4,$5,$6) ON CONFLICT(idempotency_key) DO NOTHING`, a.ID, a.ObligationID, eventType, a.SucceededAmountKobo, a.ExternalReference, key); err != nil {
			return err
		}
		// The buyer hears about a debit once a provider has it. A reservation
		// that was never sent is an internal delay, not their failed payment.
		if a.State == AttemptPending || a.RetryClassification == RetryNotSubmitted {
			if err := indexAttemptTx(ctx, tx, a); err != nil {
				return err
			}
			continue
		}
		if !a.NextRetryAt.IsZero() {
			payload, _ := json.Marshal(map[string]any{"event": "RETRY_SCHEDULED", "attempt_id": a.ID, "next_retry_at": a.NextRetryAt})
			if _, err := tx.Exec(ctx, `INSERT INTO app.outbox_events(aggregate_type,aggregate_id,event_type,payload,idempotency_key) VALUES('collection',$1,'notification.requested',$2::jsonb,$3) ON CONFLICT(idempotency_key) DO NOTHING`, a.ObligationID, payload, "retry-scheduled:"+a.ID); err != nil {
				return err
			}
		}
		noticeAmount := a.SucceededAmountKobo
		if noticeAmount == 0 {
			noticeAmount = a.RequestedAmountKobo
		}
		payload, _ := json.Marshal(map[string]any{"attempt_id": a.ID, "obligation_id": a.ObligationID, "event": eventType, "amount_kobo": noticeAmount, "next_retry_at": a.NextRetryAt})
		if _, err := tx.Exec(ctx, `INSERT INTO app.outbox_events(aggregate_type,aggregate_id,event_type,payload,idempotency_key) VALUES('collection',$1,'notification.requested',$2::jsonb,$3) ON CONFLICT(idempotency_key) DO NOTHING`, a.ObligationID, payload, "notify:"+key); err != nil {
			return err
		}
		if err := indexAttemptTx(ctx, tx, a); err != nil {
			return err
		}
	}
	return nil
}
func indexAttemptTx(ctx context.Context, tx pgx.Tx, a Attempt) error {
	_, err := tx.Exec(ctx, `INSERT INTO app.collection_attempt_index(attempt_id,external_reference,obligation_id) VALUES($1::uuid,$2,$3::uuid) ON CONFLICT(attempt_id) DO NOTHING`, a.ID, a.ExternalReference, a.ObligationID)
	return err
}
func nullableCollectionTime(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value
}

func (e *PostgresEngine) ReadAttempts(id string) ([]Attempt, error) {
	return e.ReadAttemptsContext(context.Background(), id)
}
func (e *PostgresEngine) ReadAttemptsContext(ctx context.Context, id string) ([]Attempt, error) {
	local, err := e.load(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return []Attempt{}, nil
	}
	if err != nil {
		return nil, err
	}
	return local.ListAttempts(id), nil
}

// ReadManyAttemptsContext returns the attempts of several obligations by
// obligation in one query.
func (e *PostgresEngine) ReadManyAttemptsContext(ctx context.Context, obligationIDs []string) (map[string][]Attempt, error) {
	if e == nil || e.pool == nil {
		return nil, errors.New("collection database is not configured")
	}
	if identity, _ := db.TenantFromContext(ctx); identity.OrganizationID == "" {
		return nil, errors.New("authorized supplier organization context is required")
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := db.SetTenantContext(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT obligation_id::text,aggregate FROM app.collection_aggregate_snapshots WHERE obligation_id=ANY($1::uuid[])`, obligationIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string][]Attempt{}
	for rows.Next() {
		var id string
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			return nil, err
		}
		var state persistedCollection
		if err := json.Unmarshal(payload, &state); err != nil {
			return nil, err
		}
		found[id] = state.Attempts
	}
	return found, rows.Err()
}
