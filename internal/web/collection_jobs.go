package web

import (
	"context"
	"errors"
	"fmt"
	"kredit/internal/consumer"
	"kredit/internal/mandates"
	"kredit/internal/referrals"
	"strings"
	"time"

	"kredit/internal/businesspolicy"
	"kredit/internal/collections"
	"kredit/internal/config"
	"kredit/internal/db"
	"kredit/internal/jobs"

	"github.com/jackc/pgx/v5"
)

// EnqueueCollectionWork discovers work independently of frontend activity.
// Reconciliation always runs, even when new collection/retry flags are off.
func (r *Runtime) EnqueueCollectionWork(ctx context.Context, cfg config.Config) error {
	if r.Database == nil || r.WebhookJobs == nil {
		return nil
	}
	// Existing bank requests must be reconciled even when unrelated maintenance
	// or policy reads fail. Discover these jobs before any new-work prerequisite.
	if err := r.enqueueTenantCollectionPages(ctx, `SELECT resource_id,organization_id::text FROM app.collection_attempt_work_page($1,100)`, jobs.OpReconcileProvider); err != nil {
		return err
	}
	// The remaining steps are independent. One failing must not stop the others,
	// and only the policy and the pre-debit notices may hold back new debits.
	var failed []error
	step := func(name string, err error) bool {
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", name, err))
		}
		return err == nil
	}
	step("customer reminders", (&consumer.Store{Pool: r.Database.Raw()}).EnqueueReminders(ctx))
	step("referrals", (&referrals.Store{Pool: r.Database.Raw()}).Refresh(ctx))
	if r.FeeBilling != nil {
		step("fee billing", r.enqueueFeeBilling(ctx))
	}
	if r.PlatformOps != nil {
		step("financial reviews", r.PlatformOps.RefreshFinancialReviews(ctx))
	}
	if _, ok := r.Mandates.(mandates.ChangeStore); ok {
		step("bank permission changes", r.enqueueMandateChanges(ctx))
	}
	step("collection rechecks", r.enqueueCollectionRechecks(ctx))
	policy := businesspolicy.Defaults(cfg)
	policyKnown := true
	if r.BusinessPolicies != nil {
		snapshot, err := r.BusinessPolicies.Read(ctx)
		if policyKnown = step("business policy", err); policyKnown {
			policy = snapshot.Values
		}
	}
	noticesReady := true
	if cfg.RealCollections || cfg.MonoSweepEnabled {
		_, err := r.Database.Raw().Exec(ctx, `SELECT app.enqueue_pre_debit_notices()`)
		noticesReady = step("pre-debit notices", err)
	}
	_, err := r.Database.Raw().Exec(ctx, `SELECT app.enqueue_due_payment_notices($1)`, int(policy.UpcomingNoticeDays))
	step("payment notices", err)
	if r.Mandates != nil {
		_, err = r.Database.Raw().Exec(ctx, `INSERT INTO app.outbox_events(aggregate_type,aggregate_id,event_type,payload,idempotency_key) SELECT 'payment_mandate',id::text,'notification.requested',jsonb_build_object('event','MANDATE_EXPIRING','ends_at',ends_at),'mandate-expiring:'||id::text||':'||ends_at::text FROM app.payment_mandates WHERE state='active' AND ends_at>now() AND ends_at<=now()+make_interval(days=>$1) ON CONFLICT(idempotency_key) DO NOTHING`, int(policy.MandateNoticeDays))
		step("mandate notices", err)
		step("mandate checks", r.enqueueCollectionPages(ctx, `SELECT id::text,provider||':'||provider_mandate_id FROM app.payment_mandates WHERE state IN ('pending','active') AND (provider_updated_at IS NULL OR provider_updated_at<now()-interval '5 minutes') AND id::text>$1 ORDER BY id::text LIMIT 100`, "reconcile_mandate"))
	}
	if policyKnown && noticesReady && policy.CollectionsEnabled && policy.AutomaticCollection {
		step("due collections", r.enqueueTenantCollectionPages(ctx, `SELECT resource_id,organization_id::text FROM app.collection_due_work_page($1,100)`, "collect_due"))
	}
	return errors.Join(failed...)
}

func (r *Runtime) enqueueFeeBilling(ctx context.Context) error {
	rows, err := r.Database.Raw().Query(ctx, `SELECT organization_id::text FROM app.fee_billing_work()`)
	if err != nil {
		return err
	}
	orgs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, org := range orgs {
		if err = r.WebhookJobs.EnqueueCollection(ctx, jobs.CollectionArgs{Operation: "fee_billing", ResourceID: org, OrganizationID: org}); err != nil {
			return err
		}
	}
	return nil
}

const opRecheckCollection = "recheck_collection"

// enqueueCollectionRechecks asks providers again, once a day, about debits that
// succeeded in the last 120 days. A bank can return money long after success,
// and not every provider announces it.
func (r *Runtime) enqueueCollectionRechecks(ctx context.Context) error {
	for {
		rows, err := r.Database.Raw().Query(ctx, `SELECT attempt_id,organization_id FROM app.claim_collection_rechecks(200)`)
		if err != nil {
			return err
		}
		type item struct{ ID, Organization string }
		items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[item])
		if err != nil {
			return err
		}
		var errs []error
		for _, v := range items {
			if err = r.WebhookJobs.EnqueueCollection(ctx, jobs.CollectionArgs{Operation: opRecheckCollection, ResourceID: v.ID, OrganizationID: v.Organization}); err != nil {
				errs = append(errs, fmt.Errorf("enqueue collection recheck %s: %w", v.ID, err))
			}
		}
		if len(errs) > 0 {
			return errors.Join(errs...)
		}
		if len(items) < 200 {
			return nil
		}
	}
}

// recheckCollection confirms a recorded collection. A reported reversal is
// saved by Reconcile; any other disagreement is put in front of a reviewer.
// Neither changes the balance.
func (r *Runtime) recheckCollection(ctx context.Context, id string) error {
	_, err := r.Collections.Reconcile(ctx, id)
	if errors.Is(err, collections.ErrPaymentNotConfirmed) || errors.Is(err, collections.ErrCollectionNotFound) {
		return r.flagCollectionDispute(ctx, id, "The provider no longer confirms this debit")
	}
	return err
}

func (r *Runtime) flagCollectionDispute(ctx context.Context, id, reason string) error {
	_, err := r.Database.Raw().Exec(ctx, `SELECT app.flag_collection_dispute($1::uuid,$2)`, id, reason)
	return err
}

// providerMoneyReturn reports whether an event concerns money going back to the
// customer. It matches words, because providers name these events differently.
func providerMoneyReturn(eventType string) bool {
	name := strings.ToLower(eventType)
	for _, word := range []string{"refund", "dispute", "chargeback", "reversal", "reversed"} {
		if strings.Contains(name, word) {
			return true
		}
	}
	return false
}

// reviewMoneyReturn records a signed refund or dispute event for review, then
// asks the provider. The event alone never changes a balance.
func (r *Runtime) reviewMoneyReturn(ctx context.Context, attempt collections.Attempt, eventType string) error {
	if err := r.flagCollectionDispute(ctx, attempt.ID, "Provider event "+eventType); err != nil {
		return err
	}
	return r.recheckCollection(ctx, attempt.ID)
}

// Page through the entire eligible set so unresolved early rows cannot starve
// later invoices. Release the read connection before enqueueing each batch.
func (r *Runtime) enqueueCollectionPages(ctx context.Context, query, operation string) error {
	cursor := ""
	for {
		rows, err := r.Database.Raw().Query(ctx, query, cursor)
		if err != nil {
			return err
		}
		type item struct{ id, resource string }
		batch := []item{}
		for rows.Next() {
			var v item
			if err = rows.Scan(&v.id, &v.resource); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, v)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, v := range batch {
			if err = r.WebhookJobs.EnqueueCollection(ctx, jobs.CollectionArgs{Operation: operation, ResourceID: v.resource}); err != nil {
				return err
			}
			cursor = v.id
		}
		if len(batch) < 100 {
			return nil
		}
	}
}

func (r *Runtime) enqueueTenantCollectionPages(ctx context.Context, query, operation string) error {
	cursor := ""
	for {
		rows, err := r.Database.Raw().Query(ctx, query, cursor)
		if err != nil {
			return err
		}
		type item struct{ id, organizationID string }
		batch := []item{}
		for rows.Next() {
			var v item
			if err = rows.Scan(&v.id, &v.organizationID); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, v)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, v := range batch {
			if err = r.WebhookJobs.EnqueueCollection(ctx, jobs.CollectionArgs{Operation: operation, ResourceID: v.id, OrganizationID: v.organizationID}); err != nil {
				return err
			}
			cursor = v.id
		}
		if len(batch) < 100 {
			return nil
		}
	}
}

func (r *Runtime) HandleCollectionJob(ctx context.Context, cfg config.Config, args jobs.CollectionArgs) error {
	if args.Operation == "fee_billing" {
		if r.FeeBilling == nil {
			return errors.New("fee billing is unavailable")
		}
		return r.FeeBilling.Run(ctx, args.OrganizationID)
	}
	operation, id := args.Operation, args.ResourceID
	if (operation == jobs.OpReconcileProvider || operation == opRecheckCollection || operation == "collect_due") && args.OrganizationID == "" {
		return errors.New("collection tenant context is required")
	}
	if args.OrganizationID != "" {
		ctx = db.WithTenantContext(ctx, "", args.OrganizationID)
	}
	if operation == "reconcile_mandate" {
		if r.Mandates == nil {
			return errors.New("mandate service is not configured")
		}
		provider, reference, hasProvider := strings.Cut(id, ":")
		if !hasProvider {
			provider = "mono-sweep"
			reference = id
		}
		mandate, err := r.Mandates.GetMandate(mandates.WithProvider(ctx, provider), reference)
		if err != nil {
			return err
		}
		return r.applyVerifiedMandate(ctx, mandate, "mandate-reconciliation:"+id)
	}
	if operation == opFinishMandateChange {
		return r.finishQueuedMandateChange(ctx, id)
	}
	if operation == opRecheckCollection {
		return r.recheckCollection(ctx, id)
	}
	if operation == jobs.OpReconcileProvider {
		_, err := r.Collections.Reconcile(ctx, id)
		return err
	}
	if operation != "collect_due" {
		return errors.New("unsupported collection operation")
	}
	policy := businesspolicy.Defaults(cfg)
	if r.BusinessPolicies != nil {
		snapshot, err := r.BusinessPolicies.Read(ctx)
		if err != nil {
			return err
		}
		policy = snapshot.Values
	}
	if !policy.CollectionsEnabled || !policy.AutomaticCollection {
		return nil
	}
	var eligibility collections.Eligibility
	var err error
	if scoped, ok := r.Collections.(interface {
		EligibilityContext(context.Context, string, time.Time) (collections.Eligibility, error)
	}); ok {
		eligibility, err = scoped.EligibilityContext(ctx, id, time.Now().UTC())
	} else {
		eligibility, err = r.Collections.Eligibility(id, time.Now().UTC())
	}
	if err != nil {
		return err
	}
	if !eligibility.Eligible {
		return nil
	}
	attempts, err := r.readCollectionsAttemptsContext(ctx, id)
	if err != nil {
		return err
	}
	next := nextAutomaticCollection(attempts, policy.AutomaticRetry, int(policy.MaxRetries), time.Now().UTC())
	if next.stop {
		return nil
	}
	if next.retry != "" && !next.needsNewDebt {
		_, err = r.Collections.Retry(ctx, next.retry, time.Now().UTC())
		return err
	}
	var itemID string
	var newDebt bool
	tx, err := r.Database.Raw().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = db.SetObligationContext(ctx, tx, id); err != nil {
		return err
	}
	if err = tx.QueryRow(ctx, `SELECT (array_agg(i.id::text ORDER BY i.sequence))[1],max(i.collection_at)>$2 FROM app.schedule_items i JOIN app.repayment_schedules s ON s.id=i.schedule_id WHERE s.obligation_id=$1::uuid AND i.state NOT IN ('PAID','CANCELLED') AND i.collection_at<=now() AND i.principal_due_kobo>i.allocated_kobo HAVING count(*)>0`, id, next.after).Scan(&itemID, &newDebt); err != nil {
		return err
	}
	// Release the discovery connection before collection acquires its own
	// transaction; a one-connection pool must not deadlock here.
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	if next.needsNewDebt && !newDebt {
		return nil
	}
	if next.retry != "" {
		_, err = r.Collections.Retry(ctx, next.retry, time.Now().UTC())
		return err
	}
	key := "due-schedule:" + itemID
	if next.previous != "" {
		// One debit per finished attempt: a repeated job finds this key again,
		// while money still owed after that attempt gets a debit of its own.
		key += ":after:" + next.previous
	}
	_, err = r.Collections.Start(ctx, id, key, time.Now().UTC())
	return err
}

type automaticCollection struct {
	stop         bool
	retry        string    // retry this attempt instead of starting a series
	previous     string    // finished attempt the new series follows
	after        time.Time // when that attempt was requested
	needsNewDebt bool      // act only if money fell due after it
}

// nextAutomaticCollection decides what the scheduler may do for debt that is
// already eligible. Eligibility has refused an ended series with nothing new
// due, so an ended series here may be followed by another.
func nextAutomaticCollection(attempts []collections.Attempt, automaticRetry bool, maxRetries int, now time.Time) automaticCollection {
	if maxRetries <= 0 {
		maxRetries = 3
	}
	latest := -1
	for i := range attempts {
		// The bank gave this money back. Debiting it again is a person's
		// decision, made from the sale; never the scheduler's.
		if attempts[i].SettlementState == collections.ProviderReversed {
			return automaticCollection{stop: true}
		}
		if latest < 0 || attempts[i].RequestedAfter(attempts[latest]) {
			latest = i
		}
	}
	if latest < 0 {
		return automaticCollection{}
	}
	a := attempts[latest]
	next := automaticCollection{previous: a.ID, after: a.RequestedAt}
	switch a.State {
	case collections.AttemptSucceeded:
		return next
	case collections.AttemptCancelled:
		// Someone stopped this debit. Later instalments are still collected.
		next.needsNewDebt = true
		return next
	case collections.AttemptFailed, collections.AttemptPartial:
		if a.SeriesEnded(maxRetries) {
			return next
		}
		if a.NextRetryAt.IsZero() || now.Before(a.NextRetryAt) {
			return automaticCollection{stop: true}
		}
		next.retry = a.ID
		next.needsNewDebt = !automaticRetry && a.RetryClassification != collections.RetryNotSubmitted
		return next
	default:
		return automaticCollection{stop: true}
	}
}
