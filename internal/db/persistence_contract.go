package db

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
)

// RequiredPersistenceObjects is the database contract for a deployable API
// and worker. It intentionally names every state-bearing table, rather than
// checking only the ledger and job tables; a migrated-but-partial database
// must never be reported as ready.
var RequiredPersistenceObjects = []string{
	"app.order_line_items", "app.order_shipments", "app.order_shipment_items", "app.order_delivery_receipts",
	"app.bank_debit_enrollments",
	"app.fee_authorizations", "app.fee_debits", "app.fee_bank_receipts",
	"app.dsa_program", "app.dsa_agents", "app.dsa_referrals", "app.dsa_earnings", "app.dsa_payouts", "app.consumer_sales", "app.consumer_events", "app.consumer_settings", "app.consumer_restrictions", "app.split_fee_allocations", "app.native_identity_history",
	"app.buyer_verification_intents", "app.mandate_authorization_intents", "app.mandate_changes",
	"app.collection_settlement_routes", "app.seller_settlement_receipts", "app.native_identity_sessions", "app.fee_invoices", "app.fee_invoice_lines", "app.fee_invoice_receipts", "app.invoice_billing_approvals",
	"app.request_rate_limits",
	"app.platform_settings", "app.platform_settings_history", "app.platform_governance", "app.platform_owner_guard",
	"app.admin_review_queue", "app.admin_change_history", "app.admin_change_requests", "app.admin_change_events", "app.admin_review_assignments", "app.admin_assignment_events",
	"app.business_policy_defaults", "app.business_policy_changes", "app.business_policy_events",
	"app.notification_delivery_receipts", "app.message_submissions", "app.message_routes", "app.runtime_process_instances", "app.settlement_registrations",
	"app.collection_notice_acknowledgements",
	"app.financial_review_cases",
	"app.financial_review_events",
	"app.financial_discrepancies",
	"app.users",
	"app.sessions",
	"app.otp_challenges",
	"app.mfa_methods",
	"app.organizations",
	"app.memberships",
	"app.audit_events",
	"app.persons",
	"app.businesses",
	"app.business_representatives",
	"app.verification_cases",
	"app.identity_consents",
	"app.bank_account_references",
	"app.buyer_invitations",
	"app.trade_relationships",
	"app.credit_requests",
	"app.credit_aggregate_snapshots",
	"app.agreement_versions",
	"app.agreement_acceptances",
	"app.payment_mandates",
	"app.mandates",
	"app.mandate_events",
	"app.goods_releases",
	"app.receipt_confirmations",
	"app.obligations",
	"ledger.accounts",
	"ledger.transactions",
	"ledger.postings",
	"app.payments",
	"app.payment_claims",
	"app.payment_allocations",
	"app.fees",
	"app.settlement_events",
	"app.repayment_schedules",
	"app.schedule_items",
	"app.trade_lines",
	"app.drawdowns",
	"app.drawdown_reservations",
	"app.collection_reservations",
	"app.collection_attempts",
	"app.collection_events",
	"app.provider_customer_bindings",
	"app.collection_aggregate_snapshots",
	"app.collection_attempt_index",
	"app.collection_provider_events",
	"app.disputes",
	"app.dispute_evidence",
	"app.dispute_decisions",
	"app.operation_actions",
	"app.operations_commands",
	"app.order_credit_notes",
	"app.notification_templates",
	"app.notification_preferences",
	"app.notifications",
	"app.messaging_events",
	"app.correction_requests",
	"app.correction_decisions",
	"app.analytics_events",
	"app.provider_approvals",
	"app.provider_events",
	"app.provider_reconciliation_events",
	"app.release_evidence",
	"app.pilot_limit_configs",
	"app.relationship_consents",
	"app.documents",
	"app.support_cases",
	"app.support_case_events",
	"app.idempotency_records",
	"app.outbox_events",
	"app.platform_role_assignments",
	"app.provider_webhook_inbox",
	"app.job_dead_letters",
	"jobs.river_job",
}

// RequiredPersistenceFunctions are versioned SQL capabilities used by the
// PostgreSQL adapters. A complete table set without these functions would still
// fail at runtime.
var RequiredPersistenceFunctions = []string{
	"app.lock_buyer_payment_claim(uuid)", "app.guard_payment_claim_decision()",
	"app.matching_outbox_event(text,text,text,text,jsonb)",
	"app.order_supplier_authorized(uuid,text[])", "app.order_evidence_visible(uuid)",
	"app.apply_order_shipment_item()", "app.complete_order_receipt()",
	"app.guard_order_credit_note()",
	"app.ensure_business_workspace(uuid)",
	"app.isolation_operations_counts()", "app.dispute_reference_lookup(text)", "app.notification_recovery_subject(uuid)",
	"app.recovery_subject(uuid)",
	"app.notification_due_work(integer)",
	"app.notification_work_subject(uuid)",
	"app.notification_receipt_work(text,integer)",
	"app.notification_receipt_subject(text,text,text)",
	"app.notification_meta_candidates(text)",
	"app.dsa_code(text)", "app.dsa_claim(uuid,text)", "app.dsa_facts(uuid,timestamp with time zone,timestamp with time zone)", "app.dsa_agent_active(uuid)", "app.dsa_registration(text,text)", "app.guard_dsa_agent()", "app.guard_dsa_referral()",
	"app.consumer_retailer_ready(uuid)", "app.consumer_reminder_work(uuid,integer)", "app.consumer_contact_matches(text,text)", "app.consumer_seller_role(uuid,text[])", "app.consumer_acceptance_guard()", "app.consumer_event_permission()",
	"app.fee_billing_work()", "app.fee_notice_scope(text,text,text)", "app.guard_fee_authorization()", "app.guard_fee_debit()", "app.guard_native_identity()",
	"app.settlement_registration_review()", "app.invoice_billing_work()", "app.invoice_billing_review()",
	"app.provider_work()",
	"app.recovery_account(text,text)", "app.collection_mandate_capacity(uuid)", "app.drawdown_expiry_tenants(text,integer)",
	"app.financial_change_identity(text,boolean)", "app.lock_transfer_recipient(uuid)", "app.financial_review_differences(boolean)",
	"app.admin_user_directory(text,integer,uuid)", "app.admin_organization_directory(text,integer,uuid)", "app.admin_audit_directory(text,integer,uuid)", "app.admin_team_directory(uuid)", "app.admin_money_summary(uuid)", "app.admin_money_activity(integer,uuid)",
	"app.recovery_queue_metrics()", "app.backup_metrics()",
	"app.pilot_metric(timestamptz,timestamptz,text,text)", "app.pilot_reconciliation(timestamptz,timestamptz,text)",
	"app.public_payment_receipt(uuid)", "app.current_governance_mode()", "app.enforce_owner_lifecycle()", "app.reject_settings_history_mutation()",
	"app.touch_session(uuid,timestamptz)", "app.sync_drawdown_exposure()", "app.record_rate_limit_attempt(bytea,interval)", "app.prune_rate_limits(interval)",
	"app.has_admin_role(uuid,text[])", "app.admin_actor_name(uuid)", "app.admin_policy_impact(jsonb)", "app.admin_attention(uuid,text[])", "app.admin_attention_details()", "app.is_active_policy_admin(uuid)", "app.business_policy()", "app.guard_offer_policy()", "app.guard_exposure_policy()",
	"app.guard_collection_notice()",
	"app.guard_deemed_acceptance_delivery_issue()",
	"app.capture_financial_notice()",
	"app.guard_collection_reservation()", "app.guard_unfinished_mandate_change()", "app.claim_mandate_changes(integer)",
	"app.guard_manual_payment_reservations()",
	"app.find_or_create_user(text,text,timestamptz)",
	"app.session_by_token_hash(bytea)",
	"app.organization_count()",
	"app.buyer_invitation_by_token_hash(bytea)",
	"app.business_count()",
	"app.supplier_customers(uuid)",
	"app.credit_snapshot_by_id(text)",
	"app.credit_snapshot_by_obligation(text)",
	"app.payment_mandate_by_provider(text,text)",
	"app.trade_line_mandate(uuid,uuid,uuid,uuid)",
	"app.delete_expired_idempotency_record(text,text)",
	"app.idempotency_command_scope(text)",
	"app.idempotency_authority_version(uuid)",
	"app.public_payment_intent(uuid)",
}

var RequiredPersistenceColumns = []string{
	"app.fee_invoice_lines.collected_at_issue_kobo", "app.fees.collected_kobo", "app.fee_debits.review_required",
	"app.fees.waived_kobo", "app.fee_invoice_receipts.direction", "app.notifications.created_at",
	"app.credit_requests.invoice_document_id", "app.notifications.provider_checked_at",
	"app.agreement_versions.canonical_bytes",
	"app.notifications.send_started_at",
	"app.notifications.organization_audience",
	"app.provider_webhook_inbox.lease_expires_at",
	"app.mfa_methods.failed_attempts", "app.mfa_methods.locked_until", "app.notifications.priority", "app.notifications.supplier_organization_id", "app.sessions.last_seen_at",
	"app.credit_requests.fee_terms", "app.drawdowns.fee_terms",
	"app.operations_commands.request_hash",
	"app.payment_mandates.metadata",
	"app.payment_mandates.supplier_organization_id",
	"app.collection_reservations.mandate_id",
	"app.collection_attempts.next_retry_at",
	"app.otp_challenges.target_ciphertext", "app.otp_challenges.client_hash",
	"app.buyer_invitations.target_ciphertext",
	"app.payment_mandates.primary_account_token_ciphertext",
}

// MissingPersistenceObjects returns the names from the contract that are not
// present in PostgreSQL. The result is sorted and contains no tenant or row
// data, making it safe to include in startup diagnostics.
func (p *Pool) MissingPersistenceObjects(ctx context.Context) ([]string, error) {
	if p == nil || p.inner == nil {
		return nil, errors.New("postgres pool is not configured")
	}
	required := append([]string(nil), RequiredPersistenceObjects...)
	rows, err := p.inner.Query(ctx, `
		SELECT required.object_name
		FROM unnest($1::text[]) AS required(object_name)
		WHERE to_regclass(required.object_name) IS NULL
		ORDER BY required.object_name`, required)
	if err != nil {
		return nil, fmt.Errorf("check postgres persistence contract: %w", err)
	}
	defer rows.Close()
	var missing []string
	for rows.Next() {
		var objectName string
		if err := rows.Scan(&objectName); err != nil {
			return nil, fmt.Errorf("scan postgres persistence contract: %w", err)
		}
		missing = append(missing, objectName)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read postgres persistence contract: %w", err)
	}
	sort.Strings(missing)
	return missing, nil
}

// CheckPersistenceContract enforces the complete state-table contract. This
// check complements CheckSchema: a healthy connection and a few anchor tables
// are not sufficient for a multi-tenant financial deployment.
func (p *Pool) CheckPersistenceContract(ctx context.Context) error {
	missing, err := p.MissingPersistenceObjects(ctx)
	if err != nil {
		return err
	}
	missingFunctions, err := p.missingPersistenceFunctions(ctx)
	if err != nil {
		return err
	}
	missingColumns, err := p.missingPersistenceColumns(ctx)
	if err != nil {
		return err
	}
	missing = append(missing, missingFunctions...)
	missing = append(missing, missingColumns...)
	sort.Strings(missing)
	if len(missing) > 0 {
		return fmt.Errorf("database persistence contract is incomplete (missing: %v)", missing)
	}
	var version int64
	if err := p.inner.QueryRow(ctx, `SELECT COALESCE(MAX(version_id),0) FROM (SELECT DISTINCT ON(version_id) version_id,is_applied FROM public.goose_db_version ORDER BY version_id,id DESC) v WHERE is_applied`).Scan(&version); err != nil {
		return fmt.Errorf("check required migration version: %w", err)
	}
	// Keep this in step with the highest migration in db/migrations. A floor
	// that lags lets a partially migrated database pass startup and serve
	// traffic: at 167 it was 32 versions behind, which included the branch
	// row-level security added in 189.
	const requiredMigration = 239
	if version < requiredMigration {
		return fmt.Errorf("database migrations are incomplete: version %d, require at least %d", version, requiredMigration)
	}
	// An older program must not write to a schema it does not know, for example
	// when a reboot restarts the previous release after a failed upgrade.
	if version > requiredMigration {
		return fmt.Errorf("database schema version %d is newer than this release supports (%d); deploy the matching release", version, requiredMigration)
	}
	return nil
}

func (p *Pool) missingPersistenceFunctions(ctx context.Context) ([]string, error) {
	rows, err := p.inner.Query(ctx, `
		SELECT required.function_name
		FROM unnest($1::text[]) AS required(function_name)
		WHERE to_regprocedure(required.function_name) IS NULL
		ORDER BY required.function_name`, RequiredPersistenceFunctions)
	if err != nil {
		return nil, fmt.Errorf("check postgres persistence functions: %w", err)
	}
	defer rows.Close()
	return scanMissingNames(rows, "persistence function")
}

func (p *Pool) missingPersistenceColumns(ctx context.Context) ([]string, error) {
	rows, err := p.inner.Query(ctx, `
		SELECT required.column_name
		FROM unnest($1::text[]) AS required(column_name)
		WHERE NOT EXISTS (
			SELECT 1
			FROM information_schema.columns c
			WHERE c.table_schema = split_part(required.column_name, '.', 1)
			  AND c.table_name = split_part(required.column_name, '.', 2)
			  AND c.column_name = split_part(required.column_name, '.', 3)
		)
		ORDER BY required.column_name`, RequiredPersistenceColumns)
	if err != nil {
		return nil, fmt.Errorf("check postgres persistence columns: %w", err)
	}
	defer rows.Close()
	return scanMissingNames(rows, "persistence column")
}

func scanMissingNames(rows pgx.Rows, label string) ([]string, error) {
	var missing []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan %s: %w", label, err)
		}
		missing = append(missing, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", label, err)
	}
	sort.Strings(missing)
	return missing, nil
}
