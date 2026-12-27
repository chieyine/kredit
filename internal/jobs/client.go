package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"kredit/internal/billing"
	"kredit/internal/db"
	"kredit/internal/ledger"
	"kredit/internal/observability"
	"kredit/internal/platform/logging"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
	"go.opentelemetry.io/otel/attribute"
)

const (
	QueueProvider       = "provider-webhooks"
	QueueCollections    = "collections"
	QueueReconciliation = "reconciliation"
	QueueNotifications  = "notifications"
	QueueDocuments      = "documents"
	QueueMaintenance    = "maintenance"
	KindMaintenance     = "kredit.maintenance"
	KindReconciliation  = "kredit.reconciliation"
	KindProviderWebhook = "kredit.provider_webhook"
	KindCollection      = "kredit.collection"
	KindNotification    = "kredit.notification"
	KindDocument        = "kredit.document"
	KindVoiceNote       = "kredit.voice_note"

	OpExpireReservations          = "expire_drawdown_reservations"
	OpReconcileSupplierOnboarding = "reconcile_supplier_onboarding"
	OpEvaluateSchedules           = "evaluate_repayment_schedules"
	OpReconcileLedger             = "reconcile_ledger"
	OpProcessWebhook              = "process_webhook"
	OpReconcileProvider           = "reconcile_provider"
	OpDeliver                     = "deliver"
	OpScan                        = "scan"
)

type MaintenanceArgs struct {
	Operation      string `json:"operation"`
	OrganizationID string `json:"organization_id,omitempty"`
	ResourceID     string `json:"resource_id,omitempty"`
}

func (MaintenanceArgs) Kind() string { return KindMaintenance }
func (MaintenanceArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueMaintenance, MaxAttempts: 5, UniqueOpts: unfinishedOnly()}
}

type ReconciliationArgs struct {
	Operation  string `json:"operation"`
	ResourceID string `json:"resource_id,omitempty"`
}

func (ReconciliationArgs) Kind() string { return KindReconciliation }
func (ReconciliationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueReconciliation, MaxAttempts: 12, UniqueOpts: unfinishedOnly()}
}

type ProviderWebhookArgs struct {
	Provider       string `json:"provider"`
	EventID        string `json:"event_id"`
	EventType      string `json:"event_type"`
	Payload        []byte `json:"payload"`
	SignatureValid bool   `json:"signature_valid"`
}

func (ProviderWebhookArgs) Kind() string { return KindProviderWebhook }
func (ProviderWebhookArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueProvider, MaxAttempts: 10, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

// unfinishedOnly suppresses a duplicate of waiting or running work. River's
// default also counts completed jobs, which strands anything that legitimately
// needs a second pass (a message held for quiet hours, a document to rescan)
// until the finished job is cleaned up about a day later.
func unfinishedOnly() river.UniqueOpts {
	return river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled}}
}

type CollectionArgs struct {
	Operation      string `json:"operation"`
	ResourceID     string `json:"resource_id"`
	OrganizationID string `json:"organization_id,omitempty"`
}

func (CollectionArgs) Kind() string { return KindCollection }
func (CollectionArgs) InsertOpts() river.InsertOpts {
	// A completed lookup must not suppress the next periodic reconciliation.
	return river.InsertOpts{Queue: QueueCollections, MaxAttempts: 10, UniqueOpts: unfinishedOnly()}
}

type NotificationArgs struct {
	Operation      string `json:"operation"`
	NotificationID string `json:"notification_id"`
	Channel        string `json:"channel,omitempty"`
}

func (NotificationArgs) Kind() string { return KindNotification }
func (NotificationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueNotifications, MaxAttempts: 8, UniqueOpts: unfinishedOnly()}
}

type DocumentArgs struct {
	Operation  string `json:"operation"`
	DocumentID string `json:"document_id"`
}

func (DocumentArgs) Kind() string { return KindDocument }
func (DocumentArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueDocuments, MaxAttempts: 5, UniqueOpts: unfinishedOnly()}
}

// VoiceNoteArgs names an incoming voice note. It never holds the recording, its
// text or a readable phone number.
type VoiceNoteArgs struct {
	MessageID string `json:"message_id" river:"unique"`
	MediaID   string `json:"media_id"`
	PhoneID   string `json:"phone_id"`
	Sender    []byte `json:"sealed_sender"`
}

func (VoiceNoteArgs) Kind() string { return KindVoiceNote }
func (VoiceNoteArgs) InsertOpts() river.InsertOpts {
	// A finished job also counts, so a repeated webhook is answered once.
	return river.InsertOpts{Queue: QueueNotifications, MaxAttempts: 4, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

type OperationHandler func(context.Context, string, string) error
type CollectionHandler func(context.Context, CollectionArgs) error

// VoiceNoteHandler is also told whether this is the last attempt.
type VoiceNoteHandler func(context.Context, VoiceNoteArgs, bool) error

type Handlers struct {
	CleanupDocuments func(context.Context) error
	MaturedCredit    func(context.Context) error
	ProviderWebhook  func(context.Context, ProviderWebhookArgs) error
	Collection       CollectionHandler
	Notification     OperationHandler
	Document         OperationHandler
	VoiceNote        VoiceNoteHandler
	Tracer           *observability.Tracer
	Metrics          *observability.Store
}

type TelemetryMiddleware struct {
	Tracer  *observability.Tracer
	Metrics *observability.Store
}

func (m *TelemetryMiddleware) Work(ctx context.Context, job *rivertype.JobRow, doInner func(context.Context) error) error {
	tracer := m.Tracer
	if tracer == nil {
		tracer = observability.NewNoopTracer()
	}
	attributes := []attribute.KeyValue{}
	if job != nil {
		attributes = append(attributes, attribute.String("river.queue", job.Queue), attribute.String("river.kind", job.Kind))
	}
	ctx, span := tracer.Start(ctx, "river.job", attributes...)
	started := time.Now()
	err := doInner(ctx)
	if m.Metrics != nil {
		m.Metrics.Inc("river_jobs_total")
		if err != nil {
			m.Metrics.Inc("river_jobs_failed")
		}
		m.Metrics.ObserveDuration("river_job_duration", time.Since(started))
	}
	outcome := "success"
	if err != nil {
		outcome = "error"
	}
	span.SetAttributes(attribute.String("river.outcome", outcome))
	span.End()
	return err
}

func (*TelemetryMiddleware) IsMiddleware() bool { return true }

type MaintenanceWorker struct {
	river.WorkerDefaults[MaintenanceArgs]
	Pool             *pgxpool.Pool
	Logger           *slog.Logger
	MaturedCredit    func(context.Context) error
	CleanupDocuments func(context.Context) error
}

// sharedRateLimitWindow must match internal/web.sensitiveRateLimitWindow. The
// prune keeps four windows of history so a bucket is never dropped while it is
// still counting.
const sharedRateLimitWindow = 10 * time.Minute

func (w *MaintenanceWorker) Work(ctx context.Context, job *river.Job[MaintenanceArgs]) error {
	if w.Pool == nil {
		return errors.New("maintenance worker database is not configured")
	}
	// The steps of one operation are independent: run them all, then report
	// every failure so the job is retried.
	var failed []error
	switch job.Args.Operation {
	case OpExpireReservations:
		if w.CleanupDocuments != nil {
			if err := w.CleanupDocuments(ctx); err != nil {
				// An object-storage outage must not hold back buyers' credit limits.
				failed = append(failed, fmt.Errorf("clean expired upload objects: %w", err))
			}
		}
		if err := ExpireDrawdownReservations(ctx, w.Pool); err != nil {
			failed = append(failed, err)
		}
		// The shared authentication rate-limit buckets are keyed by client and
		// route, so the table would otherwise grow with every distinct caller.
		// Pruning here keeps it bounded without a separate scheduled job.
		if _, err := w.Pool.Exec(ctx, `SELECT app.prune_rate_limits($1)`, sharedRateLimitWindow); err != nil {
			failed = append(failed, fmt.Errorf("prune shared rate limits: %w", err))
		}
		if _, err := w.Pool.Exec(ctx, `SELECT app.purge_expired_private_data()`); err != nil {
			failed = append(failed, fmt.Errorf("erase expired private data: %w", err))
		}
	case OpEvaluateSchedules:
		if w.MaturedCredit != nil {
			if err := w.MaturedCredit(ctx); err != nil {
				failed = append(failed, fmt.Errorf("activate eligible sales: %w", err))
			}
		}
		// Only rows whose state really changes are written: this runs every
		// minute over every open instalment.
		_, err := w.Pool.Exec(ctx, `
			UPDATE app.schedule_items
			SET state = CASE
				WHEN now() < due_at THEN 'OPEN'
				WHEN now() < collection_at THEN 'IN_GRACE'
				ELSE 'OVERDUE'
			END
			WHERE state NOT IN ('PAID','CANCELLED','PARTIALLY_PAID')
			  AND allocated_kobo = 0
			  AND state <> CASE
				WHEN now() < due_at THEN 'OPEN'
				WHEN now() < collection_at THEN 'IN_GRACE'
				ELSE 'OVERDUE'
			END`)
		if err != nil {
			failed = append(failed, fmt.Errorf("evaluate repayment schedules: %w", err))
		}
	case OpReconcileSupplierOnboarding:
		if err := billing.NewStore(w.Pool).IssueDue(ctx, time.Now().UTC()); err != nil {
			failed = append(failed, fmt.Errorf("issue platform fee invoices: %w", err))
		}
		if _, err := w.Pool.Exec(ctx, `SELECT app.reconcile_supplier_onboarding(now())`); err != nil {
			failed = append(failed, fmt.Errorf("reconcile supplier onboarding: %w", err))
		}
	default:
		return fmt.Errorf("unsupported maintenance operation %q", job.Args.Operation)
	}
	if err := errors.Join(failed...); err != nil {
		return err
	}
	if w.Logger != nil {
		w.Logger.Info("maintenance job completed", "operation", job.Args.Operation)
	}
	return nil
}

// ExpireDrawdownReservations releases capacity, updates the drawdown, and
// records its event atomically. Confirmed reservations also expire until goods
// are released; released reservations are intentionally preserved.
func ExpireDrawdownReservations(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("maintenance worker database is not configured")
	}
	cursor := ""
	var failed []error
	for {
		rows, err := pool.Query(ctx, `SELECT organization_id FROM app.drawdown_expiry_tenants($1,100)`, cursor)
		if err != nil {
			return errors.Join(append(failed, err)...)
		}
		var organizations []string
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return errors.Join(append(failed, err)...)
			}
			organizations = append(organizations, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return errors.Join(append(failed, err)...)
		}
		if len(organizations) == 0 {
			return errors.Join(failed...)
		}
		for _, organization := range organizations {
			tenantCtx := db.WithTenantContext(ctx, "", organization)
			// One business with a bad record must not hold back the others.
			if err := expireTenantDrawdownReservations(tenantCtx, pool); err != nil {
				failed = append(failed, fmt.Errorf("business %s: %w", organization, err))
			}
			if ctx.Err() != nil {
				return errors.Join(failed...)
			}
			cursor = organization
		}
	}
}
func expireTenantDrawdownReservations(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = db.SetTenantContext(ctx, tx); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		WITH expired AS (
			UPDATE app.drawdown_reservations r
			SET state = 'EXPIRED'
			WHERE r.state IN ('PENDING','CONFIRMED')
			  AND r.expires_at <= now()
			  AND EXISTS (
				SELECT 1 FROM app.drawdowns d
				WHERE d.id = r.drawdown_id
				  AND d.state IN ('PENDING_BUYER_CONFIRMATION','BUYER_CONFIRMED')
			  )
			RETURNING r.drawdown_id, r.trade_line_id, r.amount_kobo
		), expired_drawdowns AS (
			UPDATE app.drawdowns d
			SET state = 'EXPIRED'
			FROM expired e
			WHERE d.id = e.drawdown_id
			RETURNING d.id, d.trade_line_id, d.principal_kobo
		), totals AS (
			SELECT trade_line_id, sum(amount_kobo)::bigint AS amount_kobo
			FROM expired
			GROUP BY trade_line_id
		), updated_lines AS (
			UPDATE app.trade_lines l
			SET reserved_pending_kobo = greatest(0, l.reserved_pending_kobo - t.amount_kobo),
				available_limit_kobo = greatest(0, l.approved_limit_kobo - l.current_exposure_kobo - greatest(0, l.reserved_pending_kobo - t.amount_kobo)),
				updated_at = now(),
				version = l.version + 1
			FROM totals t
			WHERE l.id = t.trade_line_id
			RETURNING l.id
		)
		INSERT INTO app.outbox_events(aggregate_type, aggregate_id, event_type, payload, idempotency_key)
		SELECT 'trade_line_drawdown', e.drawdown_id::text, 'TradeLineDrawdownExpired',
			jsonb_build_object('trade_line_id', e.trade_line_id, 'drawdown_id', e.drawdown_id, 'state', 'EXPIRED', 'principal_kobo', e.amount_kobo),
			'trade-line-drawdown:' || e.drawdown_id::text || ':TradeLineDrawdownExpired'
		FROM expired e
		ON CONFLICT (idempotency_key) DO NOTHING`)
	if err != nil {
		return fmt.Errorf("expire drawdown reservations atomically: %w", err)
	}
	return tx.Commit(ctx)
}

type ReconciliationWorker struct {
	river.WorkerDefaults[ReconciliationArgs]
	Pool   *pgxpool.Pool
	Logger *slog.Logger
}

func (w *ReconciliationWorker) Work(ctx context.Context, job *river.Job[ReconciliationArgs]) error {
	if w.Pool == nil {
		return errors.New("reconciliation worker database is not configured")
	}
	if job.Args.Operation != OpReconcileLedger {
		return fmt.Errorf("unsupported reconciliation operation %q", job.Args.Operation)
	}
	return reconcileLedger(ctx, w.Pool, w.Logger)
}

// NextRetry repeats a failed check at the scheduled pace. While one waits, new
// requests join it, so a long backoff would leave the ledger unchecked.
func (*ReconciliationWorker) NextRetry(*river.Job[ReconciliationArgs]) time.Time {
	return time.Now().Add(5 * time.Minute)
}

func reconcileLedger(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	report, err := ledger.Reconcile(ctx, pool)
	if err != nil {
		return err
	}
	if !report.Balanced() {
		return fmt.Errorf("ledger imbalance or missing postings in %d transactions, debits=%s credits=%s, first: %s",
			report.UnbalancedCount, report.DebitKobo, report.CreditKobo, strings.Join(report.UnbalancedIDs[:min(10, len(report.UnbalancedIDs))], ","))
	}
	if logger != nil {
		logger.Info("financial reconciliation passed")
	}
	return nil
}

type ProviderWebhookWorker struct {
	river.WorkerDefaults[ProviderWebhookArgs]
	Pool    *pgxpool.Pool
	Handler func(context.Context, ProviderWebhookArgs) error
}

func (w *ProviderWebhookWorker) Work(ctx context.Context, job *river.Job[ProviderWebhookArgs]) error {
	if w.Pool == nil || w.Handler == nil {
		return errors.New("provider webhook database and handler are required")
	}
	if job.Args.Provider == "" || job.Args.EventID == "" || job.Args.EventType == "" || len(job.Args.Payload) == 0 {
		return errors.New("provider, event, type, and payload are required")
	}
	if !job.Args.SignatureValid {
		return river.JobCancel(errors.New("provider webhook signature is invalid"))
	}
	if !json.Valid(job.Args.Payload) {
		return river.JobCancel(errors.New("provider webhook payload is not valid JSON"))
	}
	tx, err := w.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `INSERT INTO app.provider_webhook_inbox(provider,event_id,event_type,payload,signature_valid,provider_sequence)
 VALUES($1,$2,$3,$4::jsonb,true,CASE WHEN ($4::jsonb->>'sequence') ~ '^[0-9]{1,19}$' THEN CASE WHEN ($4::jsonb->>'sequence')::numeric<=9223372036854775807 THEN ($4::jsonb->>'sequence')::bigint END END)
 ON CONFLICT(provider,event_id) DO NOTHING`, job.Args.Provider, job.Args.EventID, job.Args.EventType, string(job.Args.Payload)); err != nil {
		return err
	}
	var state string
	var matches, claimed bool
	if err = tx.QueryRow(ctx, `SELECT state,payload=$3::jsonb AND event_type=$4 AND signature_valid,COALESCE(lease_expires_at>now(),false)
 FROM app.provider_webhook_inbox WHERE provider=$1 AND event_id=$2 FOR UPDATE`, job.Args.Provider, job.Args.EventID, string(job.Args.Payload), job.Args.EventType).Scan(&state, &matches, &claimed); err != nil {
		return err
	}
	if !matches {
		return river.JobCancel(errors.New("provider event identity was reused with different evidence"))
	}
	if state == "processed" {
		if _, err = tx.Exec(ctx, `UPDATE app.provider_webhook_inbox SET duplicate_count=duplicate_count+1 WHERE provider=$1 AND event_id=$2`, job.Args.Provider, job.Args.EventID); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if state == "processing" && claimed {
		return river.JobSnooze(30 * time.Second)
	}
	var attempt int
	if err = tx.QueryRow(ctx, `UPDATE app.provider_webhook_inbox SET state='processing',attempts=attempts+1,lease_expires_at=now()+interval '5 minutes' WHERE provider=$1 AND event_id=$2 RETURNING attempts`, job.Args.Provider, job.Args.EventID).Scan(&attempt); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	// Finish well inside the claim lease. A stale worker cannot overwrite the
	// outcome of a newer attempt after recovery.
	workCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	handlerErr := w.Handler(workCtx, job.Args)
	cancel()
	finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer finishCancel()
	if handlerErr != nil {
		_, saveErr := w.Pool.Exec(finishCtx, `UPDATE app.provider_webhook_inbox SET state='failed',last_error=$3,lease_expires_at=NULL WHERE provider=$1 AND event_id=$2 AND state='processing' AND attempts=$4`, job.Args.Provider, job.Args.EventID, logging.Redact(handlerErr.Error()), attempt)
		return errors.Join(handlerErr, saveErr)
	}
	result, err := w.Pool.Exec(finishCtx, `UPDATE app.provider_webhook_inbox SET state='processed',processed_at=now(),last_error=NULL,lease_expires_at=NULL WHERE provider=$1 AND event_id=$2 AND state='processing' AND attempts=$3`, job.Args.Provider, job.Args.EventID, attempt)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return errors.New("provider webhook processing claim was lost")
	}
	return nil
}

type CollectionWorker struct {
	river.WorkerDefaults[CollectionArgs]
	Handler CollectionHandler
}

func (w *CollectionWorker) Work(ctx context.Context, job *river.Job[CollectionArgs]) error {
	if w.Handler == nil {
		return errors.New("collection operation handler is not configured")
	}
	return w.Handler(ctx, job.Args)
}

type NotificationWorker struct {
	river.WorkerDefaults[NotificationArgs]
	Handler OperationHandler
}

func (w *NotificationWorker) Work(ctx context.Context, job *river.Job[NotificationArgs]) error {
	if w.Handler == nil {
		return errors.New("notification operation handler is not configured")
	}
	return w.Handler(ctx, job.Args.Operation, job.Args.NotificationID)
}

type DocumentWorker struct {
	river.WorkerDefaults[DocumentArgs]
	Handler OperationHandler
}

func (w *DocumentWorker) Work(ctx context.Context, job *river.Job[DocumentArgs]) error {
	if w.Handler == nil {
		return errors.New("document operation handler is not configured")
	}
	return w.Handler(ctx, job.Args.Operation, job.Args.DocumentID)
}

type VoiceNoteWorker struct {
	river.WorkerDefaults[VoiceNoteArgs]
	Handler VoiceNoteHandler
}

func (w *VoiceNoteWorker) Work(ctx context.Context, job *river.Job[VoiceNoteArgs]) error {
	if w.Handler == nil {
		return errors.New("voice note handler is not configured")
	}
	return w.Handler(ctx, job.Args, job.Attempt >= job.MaxAttempts)
}

const (
	// jobTimeout covers a webhook's two minute budget and stays inside its five
	// minute inbox lease.
	jobTimeout = 3 * time.Minute
	// queueWorkers is the full-size total of the queues below, excluding the
	// default queue's single worker.
	queueWorkers = 42
	// reservedConns stay free for River's own polling and leadership, the outbox
	// loop, the default queue and the transactions some jobs open beside another.
	reservedConns = 5
)

// workerShares scales every queue to the connections the process really has.
// Forty-three workers on a pool of twenty wait on each other until jobs fail.
func workerShares(maxConns int) func(int) int {
	budget := min(queueWorkers, max(6, maxConns-reservedConns))
	return func(full int) int { return max(1, full*budget/queueWorkers) }
}

type Client struct{ inner *river.Client[pgx.Tx] }

func NewClientWithHandlers(pool *pgxpool.Pool, logger *slog.Logger, handlers Handlers) (*Client, error) {
	if pool == nil {
		return nil, errors.New("river database pool is required")
	}
	workers := river.NewWorkers()
	river.AddWorker(workers, &MaintenanceWorker{Pool: pool, Logger: logger, MaturedCredit: handlers.MaturedCredit, CleanupDocuments: handlers.CleanupDocuments})
	river.AddWorker(workers, &ReconciliationWorker{Pool: pool, Logger: logger})
	// Optional workers are registered only when their durable handler is
	// supplied. This prevents a production process from claiming jobs it cannot
	// safely complete and then converting them into retry/dead-letter churn.
	if handlers.ProviderWebhook != nil {
		river.AddWorker(workers, &ProviderWebhookWorker{Pool: pool, Handler: handlers.ProviderWebhook})
	}
	if handlers.Collection != nil {
		river.AddWorker(workers, &CollectionWorker{Handler: handlers.Collection})
	}
	if handlers.Notification != nil {
		river.AddWorker(workers, &NotificationWorker{Handler: handlers.Notification})
	}
	if handlers.Document != nil {
		river.AddWorker(workers, &DocumentWorker{Handler: handlers.Document})
	}
	if handlers.VoiceNote != nil {
		river.AddWorker(workers, &VoiceNoteWorker{Handler: handlers.VoiceNote})
	}
	share := workerShares(int(pool.Config().MaxConns))
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues: map[string]river.QueueConfig{
			river.QueueDefault:  {MaxWorkers: 1},
			QueueProvider:       {MaxWorkers: share(8)},
			QueueCollections:    {MaxWorkers: share(12)},
			QueueReconciliation: {MaxWorkers: share(4)},
			QueueNotifications:  {MaxWorkers: share(12)},
			QueueDocuments:      {MaxWorkers: share(4)},
			QueueMaintenance:    {MaxWorkers: share(2)},
		},
		JobTimeout:   jobTimeout,
		Workers:      workers,
		Schema:       "jobs",
		Middleware:   []rivertype.Middleware{&TelemetryMiddleware{Tracer: handlers.Tracer, Metrics: handlers.Metrics}},
		ErrorHandler: NewDeadLetterHandler(pool, logger),
	})
	if err != nil {
		return nil, fmt.Errorf("create river client: %w", err)
	}
	return &Client{inner: client}, nil
}

func (c *Client) Start(ctx context.Context) error {
	if c == nil || c.inner == nil {
		return errors.New("river client is not configured")
	}
	return c.inner.Start(ctx)
}

func (c *Client) Stop(ctx context.Context) error {
	if c == nil || c.inner == nil {
		return nil
	}
	return c.inner.Stop(ctx)
}

func (c *Client) StopAndCancel(ctx context.Context) error {
	if c == nil || c.inner == nil {
		return nil
	}
	return c.inner.StopAndCancel(ctx)
}

func (c *Client) EnqueueMaintenance(ctx context.Context, args MaintenanceArgs) error {
	return c.insert(ctx, args, nil)
}
func (c *Client) EnqueueReconciliation(ctx context.Context, args ReconciliationArgs) error {
	return c.insert(ctx, args, nil)
}
func (c *Client) EnqueueProviderWebhook(ctx context.Context, args ProviderWebhookArgs) error {
	return c.insert(ctx, args, nil)
}
func (c *Client) EnqueueCollection(ctx context.Context, args CollectionArgs) error {
	return c.insert(ctx, args, nil)
}
func (c *Client) EnqueueNotification(ctx context.Context, args NotificationArgs) error {
	return c.insert(ctx, args, nil)
}
func (c *Client) EnqueueDocument(ctx context.Context, args DocumentArgs) error {
	return c.insert(ctx, args, nil)
}
func (c *Client) EnqueueVoiceNote(ctx context.Context, args VoiceNoteArgs) error {
	return c.insert(ctx, args, nil)
}

func (c *Client) insert(ctx context.Context, args river.JobArgs, opts *river.InsertOpts) error {
	if c == nil || c.inner == nil {
		return errors.New("river client is not configured")
	}
	_, err := c.inner.Insert(ctx, args, opts)
	return err
}

// NewEnqueueClient never runs workers in the API process.
func NewEnqueueClient(pool *pgxpool.Pool) (*Client, error) {
	inner, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: "jobs"})
	if err != nil {
		return nil, err
	}
	return &Client{inner: inner}, nil
}
