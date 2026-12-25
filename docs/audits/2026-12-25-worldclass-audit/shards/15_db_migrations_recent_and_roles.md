# Audit Shard: `15_db_migrations_recent_and_roles`

- **Wave**: 3
- **Base commit**: `dfc97d6`
- **Files in shard**: 105 (5793 lines)
- **Files inspected**: 105
- **Findings**: 29 (critical: 0, high: 10, medium: 14, low: 5)

## Summary

Completed an exhaustive, file-by-file audit of all 105 files in shard 15_db_migrations_recent_and_roles (migrations 121-221, db/seeds/001_demo.sql, infra/postgres/development-logins.sql, infra/postgres/pg_hba.prod.conf, and infra/postgres/roles.sql) verified directly against earlier migrations, Go callers, and compliance inventories. Note: migration 213_single_owner_business.sql dropped several earlier subsystems (branch scopes, purchasing delegations, credit offer/drawdown approvals, partner terms import batches, runtime_process_status, organization_invitations), so findings focus strictly on active schema objects and contracts. Uncovered 10 high-severity issues (self-verification on native_identity_sessions; forged approvals/debits on fee_authorizations and fee_debits; supplier self-approval/receipts on invoice_billing_approvals and fee_invoice_receipts; platform_role_update missing OLD.role check and global platform_role_read; buyer forgery on verification/mandate intents; missing RLS on message_submissions and message_routes containing encrypted credentials; mandate over-commitment bypasses on credit_requests and trade_lines; consumer sales/events/settings state and cross-tenant guards; DSA agent limit/cooldown bypasses; blanket ALL TABLES grants in roles.sql), 14 medium-severity issues (PUBLIC execute leak in 195, six SECURITY DEFINER authorization gaps, operations_notice_recipients role check, mandate capacity reversal/COMPLETED/NULL handling, correction_requests self-approval, distributor_import_batches immutability, settlement_registrations and bank_debit_enrollments missing guards, fee table cross-tenant FKs/bounds, collection_settlement_routes FOR ALL insert risk, missing FORCE RLS across 28+ tables + over-broad 147 policy, case-sensitive reversal check mismatch, pilot_metric credit-note/cast defects, pg_hba local trust and missing pg_temp last in search_path), and 5 low-severity issues (receipt ref normalization, voiding draft credit notes, idempotency UPDATE trigger gap, missing hot indexes/non-indexable lookup, seed/minor gaps).

## Findings

### 1. [HIGH] Buyers can forge state transitions and resolved_by metadata on verification and mandate authorization intents

- **File**: `db/migrations/125_buyer_verification_intents.sql` (lines `10-25 (also db/migrations/126_mandate_authorization_intents.sql:9-19)`)
- **Category**: `Security & Auth / RLS & Triggers`
- **Evidence**: db/migrations/125_buyer_verification_intents.sql:10-25 allows user_id=app.current_user_id() for ALL ops on app.buyer_verification_intents (kredit_app holds INSERT,UPDATE); guard_buyer_verification_intent() is UPDATE/DELETE only and blocks only STARTED->NEW without admin role, not NEW->CREATED, STARTED->CREATED, or forging provider_reference/resolved_by/resolution_note/resolved_at. db/migrations/126_mandate_authorization_intents.sql:9-19 similarly allows users to UPDATE STARTED rows to CONFIRMED or NOT_CREATED with arbitrary provider_reference and resolved_by fields.
- **Impact**: Under the shared kredit_app role, a user-context write bug allows forging verification or bank mandate authorization resolution records (CONFIRMED/NOT_CREATED/CREATED) and spoofing operator resolved_by attribution, defeating provider reconciliation and retry fencing.
- **Recommendation**: Restrict INSERT initial states (NEW/STARTED) with null provider_reference/resolution columns, require platform admin role (and resolved_by=app.current_user_id()) for STARTED->NEW / NOT_CREATED resolutions, validate legal state transitions in both triggers, and enable FORCE ROW LEVEL SECURITY.

### 2. [HIGH] message_submissions and message_routes have no RLS despite shared kredit_app/kredit_worker grants

- **File**: `db/migrations/131_notification_provider_routes.sql` (lines `2-14 (also db/migrations/130_native_message_submissions.sql:2-15)`)
- **Category**: `Security & Auth / Tenant Isolation / RLS`
- **Evidence**: db/migrations/130_native_message_submissions.sql:2-15 creates app.message_submissions and db/migrations/131_notification_provider_routes.sql:2-14 creates app.message_routes (holding encrypted provider credentials in config_ciphertext). Neither migration enables row-level security, and infra/postgres/roles.sql:225-229 grants SELECT,INSERT,UPDATE on message_submissions and SELECT,INSERT on message_routes to both kredit_app and kredit_worker.
- **Impact**: Any SQL mistake or tenant-scoped bug in kredit_app exposes all notification routing rows, encrypted provider connection ciphertexts, keyed event fingerprints, and provider references across all tenants, and allows tampering with message_submissions states (STARTED/ACCEPTED/REJECTED) to suppress sends or trigger duplicate deliveries.
- **Recommendation**: Enable and FORCE RLS on both tables. Restrict direct reads/writes of message_routes to kredit_worker and narrow SECURITY DEFINER helpers (or authorized notification-send contexts), and restrict message_submissions recovery updates in kredit_app to platform_owner/platform_admin/compliance_reviewer.

### 3. [HIGH] Supplier tenant RLS allows self-approving invoice_billing_approvals and inserting fee_invoice_receipts

- **File**: `db/migrations/135_fee_billing.sql` (lines `43-57, 74-78 (also infra/postgres/roles.sql:232-236)`)
- **Category**: `Security & Auth / Tenant Isolation / RLS`
- **Evidence**: db/migrations/135_fee_billing.sql:54-57 defines FOR ALL policies invoice_tenant, invoice_line_tenant, invoice_receipt_tenant, and invoice_approval_tenant checking only organization_id=app.current_organization_id(). Lines 74-76 and infra/postgres/roles.sql:232-236 grant INSERT on fee_invoices, fee_invoice_lines, fee_invoice_receipts and INSERT,UPDATE on invoice_billing_approvals to kredit_app. None require has_admin_role(app.current_user_id(), ARRAY['platform_owner']).
- **Impact**: Because kredit_app serves both supplier tenants and platform owners, any supplier-scoped write bug can self-approve invoice billing (invoice_billing_approvals), fabricate fee invoices, or record fake bank receipts (fee_invoice_receipts) for its own organization, bypassing super-admin verification and polluting fee reconciliation and DSA payouts.
- **Recommendation**: Split policies into FOR SELECT (tenant OR platform_owner) and FOR INSERT/UPDATE restricted to platform_owner (and kredit_worker only for fee_invoices/fee_invoice_lines issuance). Add recorded_by=app.current_user_id() and approved_by=app.current_user_id() WITH CHECK constraints plus FORCE ROW LEVEL SECURITY.

### 4. [HIGH] Users can self-verify native_identity_sessions via unrestricted INSERT/UPDATE transitions

- **File**: `db/migrations/144_identity_review_history.sql` (lines `9-20 (also db/migrations/137_native_identity.sql:23-32)`)
- **Category**: `Security & Auth / RLS & Triggers`
- **Evidence**: db/migrations/137_native_identity.sql:23-32 creates policy native_identity_access USING/WITH CHECK (user_id=app.current_user_id() OR has_admin_role(...)) for ALL commands, and grants SELECT,INSERT,UPDATE to kredit_app. db/migrations/144_identity_review_history.sql:9-20 replaces app.guard_native_identity() which locks subject columns and transitions out of ('verified','failed'), but never restricts INSERT or UPDATE transitions INTO state='verified' (or forging safe_result, reviewed_by, review_evidence, expires_at) when OLD.state is 'pending', 'in_progress', or 'review'.
- **Impact**: Under the shared kredit_app role, any database query bug or policy reuse in a user-scoped session lets a buyer self-verify identity/CAC evidence (state='verified', safe_result='{"cac_status":"verified"}'), satisfying readiness checks such as app.dsa_facts() (153_dsa_referrals.sql:102) without provider verification or compliance review.
- **Recommendation**: Make guard_native_identity() BEFORE INSERT OR UPDATE, reject client INSERTs with state<>'pending' or non-null reviewed_by/review_evidence/expires_at, and require has_admin_role(..., ARRAY['platform_owner','platform_admin','compliance_reviewer']) for review fields and verified/failed decisions (or route provider/reviewer writes through narrow SECURITY DEFINER RPCs and restrict user UPDATE policies to safe columns/states). Enable FORCE ROW LEVEL SECURITY.

### 5. [HIGH] Tenant RLS and trigger gaps permit forging fee_authorizations approvals and fee_debits outcomes

- **File**: `db/migrations/145_fee_evidence_guards.sql` (lines `3-24 (also db/migrations/141_authorized_fee_billing.sql:19-21,34)`)
- **Category**: `Security & Auth / Financial Integrity / RLS`
- **Evidence**: db/migrations/141_authorized_fee_billing.sql:19-21 defines FOR ALL tenant policies fee_auth_tenant and fee_debit_tenant using only organization_id=app.current_organization_id(), and grants INSERT,UPDATE to kredit_app. db/migrations/145_fee_evidence_guards.sql:3-24 adds BEFORE UPDATE OR DELETE triggers guard_fee_authorization() and guard_fee_debit() (no INSERT trigger). In guard_fee_authorization() line 9, the platform_owner check runs only when NEW.approved_by IS NOT NULL, allowing state='ready' without changing approved_by or clearing approved_by=NULL while updating approved_at. guard_fee_debit() allows transitioning pending -> succeeded/failed without platform_owner or worker restriction. fee_authorizations also lacks CHECK (ends_at > starts_at).
- **Impact**: Any tenant-scoped write bug under kredit_app allows a supplier to forge ready/approved fee authorizations (and bypass super-admin review), insert or flip fee_debits to succeeded/failed, and distort app.dsa_facts() fee-cash attribution and billing state.
- **Recommendation**: Attach BEFORE INSERT OR UPDATE OR DELETE triggers enforcing initial states (customer_pending / pending) and null approval columns on INSERT; remove the NEW.approved_by IS NOT NULL loophole; restrict fee_debits state transitions and inserts to kredit_worker or platform_owner; split RLS policies by command (SELECT vs INSERT vs UPDATE); add CHECK (ends_at > starts_at) and FORCE ROW LEVEL SECURITY.

### 6. [HIGH] Consumer sales, events, and settings lack INSERT/state-transition guards and cross-org registration FK

- **File**: `db/migrations/149_consumer_sales.sql` (lines `24-30, 50-97 (also db/migrations/150_consumer_acceptance_guards.sql:5-16; db/migrations/152_consumer_automatic_activation.sql:11)`)
- **Category**: `Financial & Ledger Correctness / Authz / RLS`
- **Evidence**: db/migrations/149_consumer_sales.sql:50-78 enables FOR ALL UPDATE on consumer_sales for buyers/targets without guarding state, case_state, version, accepted_at clearing, or seller overwrites of buyer_user_id while accepted_at IS NULL. consumer_sale_insert (line 53) omits checks that state='offered' and accepted_at/released_at/received_at/buyer_user_id are null. consumer_events has no CHECK constraint on action values, allows amount_kobo=0 for payment/refund (line 26), and consumer_event_permission() (lines 87-96) ignores unknown actions. db/migrations/152_consumer_automatic_activation.sql:11 adds consumer_settings_self_service FOR ALL without requiring updated_by=app.current_user_id() or that registration_id belongs to organization_id.
- **Impact**: Under the shared kredit_app role, buyers or sellers can corrupt personal-purchase lifecycle states (e.g., jumping state to completed/cancelled, setting case_state='approved', inserting pre-accepted sales, recording zero-kobo payments/refunds, or injecting unvalidated action strings), and sellers can reference another organization's settlement_registrations UUID in consumer_settings or spoof updated_by.
- **Recommendation**: Enforce allowed action enum and amount_kobo > 0 for monetary actions (payment, refund, reduce_price) on consumer_events; add BEFORE INSERT and stricter BEFORE UPDATE state-transition checks on consumer_sales (locking buyer_user_id/accepted_at once set and restricting case_state/state transitions by actor role); add updated_by=app.current_user_id() and same-organization composite FK/check on consumer_settings.registration_id. Enable FORCE RLS on all consumer_* tables.

### 7. [HIGH] DSA agents can bypass initial onboarding_limit on INSERT and bank_updated_at cooldown on UPDATE

- **File**: `db/migrations/153_dsa_referrals.sql` (lines `12-17, 46-57, 172-181`)
- **Category**: `Financial & Ledger Correctness / Privilege Escalation`
- **Evidence**: db/migrations/153_dsa_referrals.sql:46-57 creates dsa_agent_create WITH CHECK (user_id=app.current_user_id()) with no check on initial status='active' or onboarding_limit (CHECK allows up to 100000). guard_dsa_agent() (lines 172-181) runs only BEFORE UPDATE, not BEFORE INSERT, and does not enforce updating bank_updated_at when bank_name/account_name/account_number change.
- **Impact**: Any user creating a DSA agent profile via kredit_app can bypass dsa_program.initial_limit and self-assign onboarding_limit=100000 (multiplying onboarding bonus exposure by 5000x if an app path omits the cap). On UPDATE, changing payout bank details without bumping bank_updated_at would bypass the payout cooldown check in internal/referrals/rewards.go.
- **Recommendation**: Make guard_dsa_agent() BEFORE INSERT OR UPDATE: on INSERT, enforce NEW.status='active' and NEW.onboarding_limit <= (SELECT initial_limit FROM app.dsa_program WHERE id=1) (unless platform_owner); on UPDATE, automatically advance NEW.bank_updated_at = now() whenever bank_name, account_name, or account_number changes (or require it when changed). Enable FORCE RLS on all dsa_* tables.

### 8. [HIGH] Mandate commitment guard misses principal increases, reopened requests, and all trade_lines changes

- **File**: `db/migrations/219_payment_evidence_and_commitments.sql` (lines `97-118`)
- **Category**: `Financial & Ledger Correctness / Race Conditions`
- **Evidence**: db/migrations/219_payment_evidence_and_commitments.sql:108-118 attaches guard_mandate_commitment() only as AFTER INSERT OR UPDATE OF mandate_id ON app.credit_requests, and skips checks when TG_OP='UPDATE' AND NEW.mandate_id IS NOT DISTINCT FROM OLD.mandate_id. There is no equivalent trigger on app.trade_lines even though mandate_unused_capacity() (line 103) subtracts active trade line headroom (approved_limit_kobo - current_exposure_kobo).
- **Impact**: A mandate can be over-committed in three ways: (1) increasing principal_kobo on a DRAFT credit_request whose mandate_id is already set; (2) transitioning a CANCELLED/EXPIRED/DECLINED/CLOSED credit_request back to an open state with the same mandate_id; (3) creating or updating app.trade_lines to share a mandate_id or raise approved_limit_kobo. This violates the invariant tested by TestOneBankPermissionCannotBePromisedTwice and permits promising more credit than the bank mandate ceiling.
- **Recommendation**: Fire guard_mandate_commitment() on INSERT OR UPDATE OF mandate_id, principal_kobo, state ON app.credit_requests (checking whenever mandate_id is non-null and NEW.state is open/not terminal, and also locking when transitioning from closed/cancelled to open), and add a matching trigger on app.trade_lines (INSERT OR UPDATE OF mandate_id, approved_limit_kobo, state) under the same FOR UPDATE lock on app.payment_mandates.

### 9. [HIGH] platform_role_update omits OLD.role check, enabling owner/admin demotion and revocation; platform_role_read is global

- **File**: `db/migrations/220_access_and_privacy_boundaries.sql` (lines `18-23`)
- **Category**: `Security & Auth / Privilege Escalation / RLS`
- **Evidence**: db/migrations/220_access_and_privacy_boundaries.sql:18-23 defines platform_role_read FOR SELECT USING (current_user IN ('kredit_app','kredit_worker')) and platform_role_update USING (current_user='kredit_app' AND app.has_admin_role(app.current_user_id(), ARRAY['platform_owner','platform_admin','access_administrator'])) WITH CHECK (... CASE WHEN role='platform_owner' ...). USING does not constrain OLD.role; WITH CHECK checks only NEW.role.
- **Impact**: An access_administrator or platform_admin passes USING on a platform_owner row and passes WITH CHECK if the UPDATE simultaneously changes role to 'support_agent' (and sets revoked_at=now()), demoting or revoking a platform_owner (bypassing 089_owner_lifecycle_guard.sql whenever more than one non-expiring owner exists) or demoting/revoking a platform_admin. Separately, platform_role_read exposes all platform role assignments to any kredit_app/kredit_worker session, even unauthenticated or tenant-scoped queries.
- **Recommendation**: Add a BEFORE UPDATE trigger on app.platform_role_assignments preventing role changes on existing rows and enforcing that revoking/updating a platform_owner row requires platform_owner and revoking/updating platform_admin or access_administrator requires platform_owner or platform_admin. Narrow platform_role_read to user_id=app.current_user_id() OR app.has_admin_role(...) (or current_user='kredit_worker').

### 10. [HIGH] Blanket ALL TABLES grants in roles.sql leak broad write privileges to kredit_app and kredit_worker

- **File**: `infra/postgres/roles.sql` (lines `34-35, 308-319 (cross-ref docs/compliance/runtime-grant-inventory.txt)`)
- **Category**: `Security & Auth / Least Privilege / Grants`
- **Evidence**: infra/postgres/roles.sql:34-35 executes GRANT SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA app TO kredit_app and kredit_worker on every deploy after migrations. docs/compliance/runtime-grant-inventory.txt confirms kredit_worker holds INSERT,UPDATE on consumer_sales, consumer_settings, consumer_restrictions, correction_requests, correction_decisions, privacy_requests, privacy_exports, disputes, operation_actions, support_cases, and kredit_app holds INSERT,UPDATE on views/read tables such as admin_review_queue, financial_discrepancies, and financial_discrepancies_base (plus DELETE on platform_governance and platform_settings). Lines 308-311 also contain contradictory dead GRANT SELECT,INSERT,UPDATE,DELETE statements on order_* immediately wiped by line 316.
- **Impact**: Any new table without explicit REVOKE statements in roles.sql (or any table missing FORCE/restrictive RLS policies) silently gains read/write reach from both kredit_app and kredit_worker on deploy. Broad write grants on views and worker write grants on user/privacy/consumer/dispute tables violate least privilege and widen blast radius of any future query or policy bug.
- **Recommendation**: Replace blanket ALL TABLES grants with explicit per-table grants (or add explicit REVOKEs for consumer_*, correction_*, privacy_*, disputes, views, and DELETE on platform_governance/platform_settings). Remove dead lines 308-311. Tighten the drift guard at lines 19-28 to also check kredit_migrator and kredit_backup for unexpected LOGIN/SUPERUSER/CREATEROLE drift.

### 11. [MEDIUM] settlement_registrations lacks trigger guards on state and verified bank result JSON

- **File**: `db/migrations/133_settlement_registration.sql` (lines `15-21`)
- **Category**: `Security & Auth / Integrity / RLS`
- **Evidence**: db/migrations/133_settlement_registration.sql:15-17 creates FOR ALL policy settlement_registration_tenant for organization_id=app.current_organization_id(), and kredit_app holds INSERT,UPDATE. There is no trigger restricting state transitions or freezing provider, connection_identity, bank_code, account_last4, or result.
- **Impact**: A supplier-context write bug can transition settlement_registrations directly to REGISTERED with fabricated provider_reference result JSON (which internal/collections/settlement_route.go and app.consumer_retailer_ready() trust as verified bank registration evidence).
- **Recommendation**: Add a BEFORE UPDATE OR DELETE trigger freezing id, organization_id, provider, connection_identity, bank_code, account_last4, and disallowing overwrites once state='REGISTERED'; restrict transition to REGISTERED/READY to verified server/admin flows and enable FORCE ROW LEVEL SECURITY.

### 12. [MEDIUM] Missing cross-tenant composite FKs and amount bounds on fee_invoice_lines, fee_debits, and split_fee_allocations

- **File**: `db/migrations/135_fee_billing.sql` (lines `16-31 (also 140:3-8, 141:12-16, 148:2)`)
- **Category**: `Financial & Ledger Correctness / Constraints`
- **Evidence**: (1) db/migrations/140_split_fee_allocation.sql:3-8 references payments(id) and fees(id) with no check/FK proving either belongs to supplier_organization_id. (2) db/migrations/135_fee_billing.sql:28-29 checks waived_at_issue_kobo>=0 without waived_at_issue_kobo<=amount_kobo, and db/migrations/148_unpaid_split_fee_bills.sql:2 adds collected_at_issue_kobo>=0 without collected_at_issue_kobo+waived_at_issue_kobo<=amount_kobo; fee_invoices (135:16-17) lacks CHECK (due_at >= issued_at). (3) db/migrations/141_authorized_fee_billing.sql:12-16 does not verify fee_debits.invoice_id and authorization_id belong to organization_id.
- **Impact**: Malformed or cross-tenant IDs can attach another tenant's payment/fee/invoice/authorization across split fee allocations and fee debits, or record invoice lines where waived + collected amounts exceed amount_kobo, breaking billing reconciliation and DSA fee-cash calculations.
- **Recommendation**: Add composite UNIQUE(id, organization_id)/FOREIGN KEY constraints (or validation triggers) on split_fee_allocations, fee_debits, and fee_invoice_lines; add CHECK (waived_at_issue_kobo + collected_at_issue_kobo <= amount_kobo) on fee_invoice_lines and CHECK (due_at >= issued_at) on fee_invoices.

### 13. [MEDIUM] collection_settlement_routes FOR ALL policy lets suppliers insert arbitrary payout route JSON

- **File**: `db/migrations/138_collection_settlement_routes.sql` (lines `10-12`)
- **Category**: `Security & Auth / RLS / Integrity`
- **Evidence**: db/migrations/138_collection_settlement_routes.sql:10-12 creates a single FOR ALL policy collection_route_access allowing supplier_organization_id=app.current_organization_id() alongside kredit_worker and platform admins, while kredit_app holds INSERT (roles.sql:245).
- **Impact**: A supplier-scoped bug under kredit_app can insert a forged frozen payout route JSON for its own collection attempt instead of leaving route freezing exclusively to the worker/platform flow.
- **Recommendation**: Split collection_route_access into FOR SELECT (worker, supplier, platform admin) and FOR INSERT restricted to current_user='kredit_worker' OR has_admin_role(..., ARRAY['platform_owner','platform_admin']) (or verify route matches supplier_onboarding_profiles and settlement_registrations via trigger).

### 14. [MEDIUM] bank_debit_enrollments lacks state/review immutability trigger and carries an unusable kredit_worker write grant

- **File**: `db/migrations/154_bank_debit_enrollment.sql` (lines `14-27`)
- **Category**: `Security & Auth / Integrity / RLS`
- **Evidence**: db/migrations/154_bank_debit_enrollment.sql:14-27 enables FORCE ROW LEVEL SECURITY on app.bank_debit_enrollments with bank_debit_owner FOR ALL (user_id=app.current_user_id()) and bank_debit_operator_read FOR SELECT only, while granting SELECT,INSERT,UPDATE to kredit_worker (which has no matching policy). No trigger restricts state transitions, reviewed_by, review_note, details_ciphertext, or result mutations.
- **Impact**: A user-context bug can mutate bank_debit_enrollments directly to CONFIRMED with forged result JSON or spoofed reviewed_by/review_note, or alter encrypted bank details mid-flow. The kredit_worker write grant is unused and blocked by FORCE RLS.
- **Recommendation**: Revoke INSERT,UPDATE (and SELECT if unused) on app.bank_debit_enrollments from kredit_worker, add a BEFORE INSERT OR UPDATE OR DELETE trigger restricting valid state transitions (DRAFT->STARTED->CONFIRMED / DRAFT->CANCELLED), locking input/details_ciphertext after STARTED, and requiring admin role for reviewed_by/review_note updates.

### 15. [MEDIUM] pilot_metric silently omits credit-note-settled obligations and has an unguarded bigint cast

- **File**: `db/migrations/155_audit_reporting_and_recovery.sql` (lines `18-42, 60 (also db/migrations/122_scorecard_projections.sql)`)
- **Category**: `Financial & Ledger Correctness / Reporting`
- **Evidence**: In db/migrations/155_audit_reporting_and_recovery.sql (replacing 122), days_to_payment (lines 18-24) and on_time_payment_rate (lines 28-42) require HAVING sum(p.amount_kobo)=o.principal_kobo. recognized_loss_rate (line 60) casts (metadata->>'amount_kobo')::bigint directly with no format guard.
- **Impact**: Obligations settled partly via approved credit notes (216), dispute adjustments, or write-offs have payment_status='PAID' with sum(payments) < principal_kobo and are silently excluded from days_to_payment and on_time_payment_rate. A single non-numeric metadata->>'amount_kobo' crashes recognized_loss_rate.
- **Recommendation**: Drop the HAVING sum(p.amount_kobo)=o.principal_kobo filter (or compare payments + credit notes + adjustments = principal_kobo, matching financial_discrepancies_base in 219) and guard the bigint cast with CASE WHEN metadata->>'amount_kobo' ~ '^-?[0-9]+$' THEN ... ELSE 0 END. Also pin pg_temp last in search_path and validate optional organization UUID parameter cleanly.

### 16. [MEDIUM] correction_requester_access allows requesters to UPDATE/self-approve their own correction_requests

- **File**: `db/migrations/160_correction_tenant_isolation.sql` (lines `7-9`)
- **Category**: `Security & Auth / RLS & Triggers`
- **Evidence**: db/migrations/160_correction_tenant_isolation.sql:7-9 defines correction_requester_access FOR ALL USING (requested_by=app.current_user_id()) WITH CHECK (requested_by=app.current_user_id()) on app.correction_requests. No trigger prevents the requester from updating state to APPROVED/REJECTED or mutating reason/evidence after submission, and kredit_app holds UPDATE.
- **Impact**: A requester under kredit_app can self-approve their own correction_requests or rewrite historical reason/evidence fields without a reviewer decision in app.correction_decisions.
- **Recommendation**: Split correction_requester_access into FOR SELECT and FOR INSERT WITH CHECK (requested_by=app.current_user_id() AND state='OPEN'), prohibiting requester UPDATEs altogether (or restrict UPDATE to authorized org reviewers via a BEFORE UPDATE trigger checking app.correction_decisions).

### 17. [MEDIUM] distributor_import_batches lacks immutability, state-transition, and created_by checks

- **File**: `db/migrations/168_distributor_import_batches.sql` (lines `34-39`)
- **Category**: `Security & Auth / Integrity / RLS`
- **Evidence**: db/migrations/168_distributor_import_batches.sql:34-39 defines a FOR ALL policy distributor_import_batch_authority with no created_by=app.current_user_id() check on INSERT, no separation of duties (approved_by <> created_by), no immutability trigger on payload_ciphertext/payload_hash/row_count/state, and still references removed 'sales' role (213 enforces memberships.role='owner').
- **Impact**: Any authorized org write path can mutate an approved/completed batch's encrypted payload, hash, or row count, move state backwards from completed to draft, or self-approve a batch.
- **Recommendation**: Add a BEFORE INSERT OR UPDATE trigger locking payload_ciphertext, payload_hash, source_hash, row_count, and created_by after insert, enforcing valid forward state transitions (draft -> approved -> completed / cancelled) and approved_by=app.current_user_id() (or owner-only rule matching single-owner model). Clean up the stale 'sales' role reference.

### 18. [MEDIUM] SECURITY DEFINER functions in migration 195 omit REVOKE FROM PUBLIC and tenant checks

- **File**: `db/migrations/195_canonical_organization_consolidation.sql` (lines `46-62`)
- **Category**: `Security & Auth / Tenant Isolation / Functions`
- **Evidence**: db/migrations/195_canonical_organization_consolidation.sql:46-62 defines three SECURITY DEFINER functions (organization_purchasing_profile(uuid), purchasing_profile_organization(uuid), and can_purchase_organization(uuid,text,bigint) with SET row_security=off) and grants EXECUTE to kredit_app and kredit_worker without REVOKE ALL ... FROM PUBLIC. Neither mapping function verifies that the caller belongs to the organization/profile.
- **Impact**: In PostgreSQL, new functions default to GRANT EXECUTE TO PUBLIC, so any database role can call these SECURITY DEFINER helpers and enumerate organization_id <-> business_id mappings across tenants.
- **Recommendation**: Add REVOKE ALL ON FUNCTION app.organization_purchasing_profile(uuid), app.purchasing_profile_organization(uuid), app.can_purchase_organization(uuid,text,bigint) FROM PUBLIC; restrict EXECUTE to needed runtime roles; and enforce caller tenant/user authorization inside the two mapping functions (or convert them to SECURITY INVOKER so RLS applies).

### 19. [MEDIUM] Six SECURITY DEFINER RPCs granted to kredit_app lack complete caller/membership authorization

- **File**: `db/migrations/213_single_owner_business.sql` (lines `94-129, 206-214 (also 146:4-13, 211:40-54, 219:97-105, 220:59-63)`)
- **Category**: `Security & Auth / Tenant Isolation / Functions`
- **Evidence**: Several SECURITY DEFINER functions (most with SET row_security=off) granted to kredit_app lack complete caller authorization: (1) app.fee_notice_scope(text,text,text) (146_fee_notice_routing.sql:4-13) returns organization_id, authorization_id, debit_id for any matching provider/reference/mandate; (2) app.trade_line_mandate(...) (213_single_owner_business.sql:105-108) checks no caller identity at all, exposing provider_mandate_id, amount_ceiling_kobo, state, buyer_user_id; (3) app.credit_snapshot_by_id/by_obligation and app.supplier_customers (213:94-103,110-129) trust app.current_organization_id without verifying app.current_user_id() is an active member of that org; (4) app.mandate_unused_capacity(uuid) (219:97-105,123) leaks remaining capacity for any mandate UUID; (5) app.idempotency_authority_version(uuid) (211:40-54, 213:206-214) omits actor=app.current_user_id(), creating a membership/role-change digest oracle; (6) app.notification_for_submission(text,text) (220:59-63) leaks notification UUIDs for any (channel, event_reference).
- **Impact**: If any query path passes attacker-supplied identifiers to these RPCs under kredit_app, tenants can probe cross-tenant mandate IDs/capacities, notification IDs, provider references, or user authorization-change digests; and stale app.current_organization_id settings bypass membership checks in snapshot/customer projections.
- **Recommendation**: Verify active membership/user status or buyer ownership (or kredit_worker role check) inside trade_line_mandate, credit_snapshot_by_id, credit_snapshot_by_obligation, supplier_customers, and mandate_unused_capacity; enforce actor = app.current_user_id() in idempotency_authority_version; restrict fee_notice_scope and notification_for_submission to kredit_worker (or verified webhook/admin context) rather than unrestricted kredit_app calls.

### 20. [MEDIUM] Mandate capacity math burns ceiling on reversed attempts, risks COMPLETED double-count, and uses <> on nullable UUIDs

- **File**: `db/migrations/214_unsent_debits_are_not_failed_debits.sql` (lines `22-26 (also 123:25, 139:24-25, 219:101)`)
- **Category**: `Financial & Ledger Correctness / Mandate Capacity`
- **Evidence**: db/migrations/123_invoice_and_mandate_evidence.sql:25, db/migrations/139_named_mono_boundaries.sql:24-25, db/migrations/214_unsent_debits_are_not_failed_debits.sql:23-26, and db/migrations/219_payment_evidence_and_commitments.sql:101 all compute used mandate capacity as SUM(a.succeeded_amount_kobo) without excluding attempts whose provider reversed settlement (lower(COALESCE(a.settlement_state,''))='reversed'). Additionally, 123 and 214 add SUM(r.reserved_amount_kobo) WHERE r.state IN ('PROCESSING','COMPLETED') on top of SUM(a.succeeded_amount_kobo), which would double-count if COMPLETED is ever persisted (Go currently only assigns PROCESSING/RELEASED). Finally, 214 line 23 compares mbuyer<>buyer instead of IS DISTINCT FROM.
- **Impact**: Reversed collections permanently consume mandate ceiling (denying legitimate collections and renewals). If reservation state COMPLETED is ever used, mandate capacity is double-subtracted. And if buyer or mbuyer were NULL, mbuyer<>buyer evaluates to NULL (falsy) and skips the mandate ownership mismatch exception.
- **Recommendation**: Use IS DISTINCT FROM for buyer/supplier comparisons in guard_collection_reservation(). Align mandate used-capacity calculations on net settled/unreversed collections (or explicitly document if reversed attempts intentionally burn provider ceiling) and count only state='PROCESSING' for uncollected holds so COMPLETED cannot double-count against succeeded_amount_kobo.

### 21. [MEDIUM] Case-sensitivity mismatch on collection_attempts.settlement_state blocks reversal recording

- **File**: `db/migrations/215_provider_evidence_for_collection_reversals.sql` (lines `32 (cf. db/migrations/219_payment_evidence_and_commitments.sql:74)`)
- **Category**: `Financial & Ledger Correctness / Reconciliation`
- **Evidence**: db/migrations/215_provider_evidence_for_collection_reversals.sql:32 requires exact lowercase a.settlement_state = 'reversed', whereas db/migrations/219_payment_evidence_and_commitments.sql:74 checks lower(COALESCE(a.settlement_state,'')) = 'reversed'.
- **Impact**: If any provider adapter writes 'REVERSED' or 'Reversed', financial_discrepancies permanently flags provider_reversal while the DB trigger blocks recording the reversal payment.
- **Recommendation**: Change line 32 to lower(COALESCE(a.settlement_state,'')) = 'reversed' (and consider adding a CHECK constraint normalizing settlement_state to lowercase).

### 22. [MEDIUM] operations_notice_recipients exposes user email/phone to any platform role instead of command operators

- **File**: `db/migrations/220_access_and_privacy_boundaries.sql` (lines `67-75`)
- **Category**: `Security & Auth / Privilege Escalation / PII Exposure`
- **Evidence**: db/migrations/220_access_and_privacy_boundaries.sql:67-75 checks only EXISTS(SELECT 1 FROM app.platform_role_assignments r JOIN app.users a ON a.id=r.user_id WHERE r.user_id=app.current_user_id() AND r.revoked_at IS NULL AND (r.expires_at IS NULL OR r.expires_at>now()) AND a.status='active') without checking r.role.
- **Impact**: Any holder of a low-privilege platform role (e.g., support_agent, compliance_reviewer, or dispute_reviewer) — not just operators permitted to run operations commands — can extract normalized_email and normalized_phone of arbitrary users, organization owners, and collection-attempt counterparties via this SECURITY DEFINER function.
- **Recommendation**: Replace the bare EXISTS check with app.has_admin_role(app.current_user_id(), ARRAY['platform_owner','platform_admin','access_administrator','finance_operator','approver']) (matching the exact roles authorized to issue operations commands).

### 23. [MEDIUM] Missing FORCE RLS on 28+ financial/identity tables and over-broad consent read policy in migration 147

- **File**: `db/migrations/220_access_and_privacy_boundaries.sql` (lines `9-13 (also 125-154, 219:50, and db/migrations/147_personal_fee_consent_export.sql:3)`)
- **Category**: `Tenant Isolation & RLS / Defense in Depth`
- **Evidence**: 28+ sensitive tables created or enabled in migrations 125-154, 219, and 220 use ENABLE ROW LEVEL SECURITY without FORCE ROW LEVEL SECURITY (including buyer_verification_intents, mandate_authorization_intents, settlement_registrations, fee_invoices, fee_invoice_lines, fee_invoice_receipts, invoice_billing_approvals, native_identity_sessions, native_identity_history, collection_settlement_routes, seller_settlement_receipts, split_fee_allocations, fee_authorizations, fee_debits, fee_bank_receipts, consumer_*, dsa_*, collection_rechecks, agreement_acceptances, goods_releases, receipt_confirmations, mandates, and drawdown_receipt_disputes). Additionally, db/migrations/147_personal_fee_consent_export.sql:3 adds a permissive SELECT policy fee_authorization_consent_read (created_by=app.current_user_id()) exposing raw company mandate_reference, customer_reference, authorization_url, and identity_fingerprint to a user even after org removal.
- **Impact**: Without FORCE RLS, any code path or SECURITY DEFINER helper executing as the table owner silently bypasses tenant policies (unlike migrations 168-218 which consistently enable FORCE). Under migration 147, a former staff member who created a company fee authorization retains indefinite SELECT access to live provider mandate credentials/URLs.
- **Recommendation**: Enable FORCE ROW LEVEL SECURITY across remaining tenant/financial tables (paired with explicit trigger-owner policies where needed, following 157/201/203). Replace 147's raw table policy with a SECURITY DEFINER personal-consent export projection that omits customer_reference, mandate_reference, authorization_url, and identity_fingerprint (matching internal/usercontrol/export.go:33).

### 24. [MEDIUM] Production pg_hba uses local trust auth and most SECURITY DEFINER functions omit pg_temp last in search_path

- **File**: `infra/postgres/pg_hba.prod.conf` (lines `2 (also SECURITY DEFINER search_path across migrations 121-220)`)
- **Category**: `Security & Auth / Hardening / Infra`
- **Evidence**: (1) Most SECURITY DEFINER functions in migrations 121-196 and 213-220 (e.g., 121, 122, 123, 124, 127, 129, 130, 133, 135, 139, 141, 143, 144, 146, 148-153, 155, 156, 159, 163-165, 170-171, 178-180, 182-183, 185-187, 189-196, 213-215, 218-220) specify SET search_path = pg_catalog, app without listing pg_temp last (unlike 200-202, 205, 207, 209-212). While infra/postgres/roles.sql:339-343 revokes TEMPORARY from PUBLIC, any database lacking that re-run leaves pg_temp ahead of pg_catalog. (2) infra/postgres/pg_hba.prod.conf:2 sets 'local all all trust'.
- **Impact**: In pg_hba.prod.conf, any local OS user or compromised container process able to reach the PostgreSQL Unix socket authenticates as any role including superuser with no password. Missing pg_temp at the end of SECURITY DEFINER search_path reduces defense-in-depth if TEMPORARY is ever granted to a role.
- **Recommendation**: Switch 'local all all trust' in pg_hba.prod.conf to 'local all postgres peer' and 'local all all scram-sha-256' (keeping Unix socket permissions restrictive). Include pg_temp explicitly last in SET search_path for all SECURITY DEFINER functions in a forward migration and verify in CI.

### 25. [LOW] idempotency_command_guard fires only on INSERT, not UPDATE of scope/idempotency_key

- **File**: `db/migrations/211_stable_idempotency_identity.sql` (lines `55-56`)
- **Category**: `Reliability & Concurrency / Idempotency`
- **Evidence**: db/migrations/211_stable_idempotency_identity.sql:55-56 attaches idempotency_command_guard as BEFORE INSERT only (not BEFORE UPDATE OF scope, idempotency_key). Roles grant UPDATE on app.idempotency_records to kredit_app and kredit_worker.
- **Impact**: An UPDATE mutating scope or idempotency_key on an existing row bypasses the cross-scope command uniqueness check.
- **Recommendation**: Change trigger to BEFORE INSERT OR UPDATE OF scope, idempotency_key (and reject changing scope or idempotency_key on UPDATE).

### 26. [LOW] guard_order_credit_note blocks voiding draft credit notes despite CHECK constraint allowing 'void'

- **File**: `db/migrations/216_credit_notes_reduce_their_order.sql` (lines `25-29`)
- **Category**: `Financial & Ledger Correctness / Lifecycle`
- **Evidence**: db/migrations/198_item_level_lifecycles.sql:55 allows order_credit_notes.status IN ('draft','approved','applied','void'), but db/migrations/216_credit_notes_reduce_their_order.sql:26 rejects every UPDATE whose NEW.status <> 'approved'.
- **Impact**: An erroneous draft credit note can never be marked 'void' (and an approved note cannot transition to 'applied'), forcing dead drafts to remain open indefinitely.
- **Recommendation**: Allow draft -> void (with current owner lock and audit timestamp/actor) and document or remove the unused 'applied' state if approval always applies atomically.

### 27. [LOW] consumer_receipt_once compares receipt references without case/whitespace normalization

- **File**: `db/migrations/220_access_and_privacy_boundaries.sql` (lines `36-47`)
- **Category**: `Financial & Ledger Correctness / Idempotency`
- **Evidence**: db/migrations/220_access_and_privacy_boundaries.sql:36-47 compares e.reference = NEW.reference verbatim inside consumer_receipt_once() and hashes org::text||':'||NEW.reference for the advisory lock without trimming or uppercasing.
- **Impact**: Variations in case or surrounding whitespace ('RCPT-1', 'rcpt-1', ' RCPT-1 ') bypass both the advisory lock and the duplicate receipt check, allowing double-recording of the same bank receipt reference within a retailer.
- **Recommendation**: Normalize reference in both the advisory lock key and equality check (e.g., upper(btrim(reference)) or stripping non-alphanumerics to match internal/payments/postgres.go:143). Also ensure refunds cannot double-use reversed payment refs inconsistently.

### 28. [LOW] Missing indexes on hot FKs and non-indexable UUID text lookup in dispute_reference_lookup

- **File**: `db/migrations/221_core_lookup_indexes.sql` (lines `5-18 (referring to 141:23, 153:85-95, 164:14-18, 219:9,55-65)`)
- **Category**: `Reliability & Performance / Indexes`
- **Evidence**: Missing indexes for hot queries/FKs in recent migrations: (1) app.collection_attempts has no index on (state, requested_at) or (requested_at) for app.claim_collection_rechecks() (219:55-65); (2) app.order_credit_notes has no index on (obligation_id) for financial_discrepancies_base (219:9) and payment/ERP queries; (3) app.fee_invoice_lines(invoice_id), app.fee_invoice_receipts(invoice_id), and app.fee_debits(authorization_id, state) lack indexes used by app.dsa_facts() (153:85-95) and app.fee_billing_work() (141:23); (4) app.dispute_reference_lookup (164:14-18) filters WHERE lower(d.id::text)=lower(reference), disabling the UUID primary key index.
- **Impact**: As transaction volume grows, recurring worker ticks (claim_collection_rechecks, fee_billing_work, dsa_facts), balance discrepancy views, and dispute lookups degrade into sequential table scans.
- **Recommendation**: Add CONCURRENTLY indexes on collection_attempts(requested_at, id) WHERE succeeded_amount_kobo > 0 AND state IN ('SUCCEEDED','PARTIAL'), order_credit_notes(obligation_id) WHERE obligation_id IS NOT NULL, fee_invoice_lines(invoice_id), fee_invoice_receipts(invoice_id), and fee_debits(authorization_id, state). In dispute_reference_lookup, parse/compare d.id = reference::uuid (catching invalid UUID syntax) so the PK index is used.

### 29. [LOW] Seed inconsistencies (registration_info shape, stale trade_line exposure, unverified billing) and minor schema gaps

- **File**: `db/seeds/001_demo.sql` (lines `14, 26-39, 60, 86-88, 135-140 (also 127:4, 153:98, 213:138-159)`)
- **Category**: `Data Integrity / Seeds & Minor Bugs`
- **Evidence**: (1) db/seeds/001_demo.sql:14,60 inserts registration_info as JSON objects ('{"number":"DEMO-REG-001"}'::jsonb) whereas internal/organizations/postgres.go:95-98,138,198 stores/reads JSON strings ('"RC-100"') and app.dsa_facts() (153:101) passes registration_info #>> '{}' to dsa_registration(), which returns '' for objects. (2) db/seeds/001_demo.sql:86-88 seeds trade_lines with current_exposure_kobo=275000000 and available_limit_kobo=225000000 even though lines 135-140 record a recognized 100000000 payment reducing exposure to 175000000. (3) 001_demo.sql:26-39 sets billing_state='configured' and readiness_state='pilot_ready' with 'demo-billing-reference', bypassing migration 128 if run post-migration. (4) db/migrations/153_dsa_referrals.sql:98 checks consumer_sales.state NOT IN ('cancelled','returned'), though 'returned' is not a valid CHECK value. (5) db/migrations/127_dispute_document_evidence.sql:4 adds dispute_evidence_document_fk as NOT VALID without a follow-up validation check. (6) db/migrations/213_single_owner_business.sql:138-159 ensure_business_workspace omits users.status='active' check.
- **Impact**: Demo environments diverge from production JSON formats (breaking DSA CAC normalization on seeded orgs), show stale trade-line exposure contradicting the seed's own payment and comment, and keep unvalidated FK / minor status-check gaps.
- **Recommendation**: Store registration_info as JSON strings in 001_demo.sql, update seeded trade_lines to current_exposure_kobo=175000000 and available_limit_kobo=325000000, align billing_state with migration 128 or seed matching approval evidence, add u.status='active' check in ensure_business_workspace, remove dead 'returned' literal in dsa_facts, and schedule review/validation of dispute_evidence_document_fk.

## World-Class Recommendations

- Eliminate blanket GRANT SELECT, INSERT, UPDATE ON ALL TABLES in infra/postgres/roles.sql and move to explicit, per-table, per-column least-privilege grants generated or verified alongside runtime-grant-inventory.txt, plus add a CI gate failing on any non-internal table in schema app missing ENABLE + FORCE ROW LEVEL SECURITY (with an explicit allowlist matching rls-missing-tenant-policy-baseline.txt).
- Add a catalog-level PostgreSQL CI test suite (extending internal/db/boundaries_test.go) that asserts: (a) every SECURITY DEFINER function has pg_temp explicitly last in proconfig search_path, has PUBLIC execute revoked, and passes negative cross-tenant/non-admin invocation tests; (b) no FOR ALL RLS policy exists on state-machine or append-only tables without a companion BEFORE INSERT OR UPDATE OR DELETE guard trigger; and (c) every tenant/role mutation policy tests OLD.role/OLD.state immutability against lower-privilege roles.
- Adopt composite (id, organization_id) foreign keys as a schema-wide convention for every child table referencing tenant-owned financial records (split_fee_allocations, fee_debits, fee_invoice_lines, consumer_settings.registration_id, etc.) so cross-tenant pointer bugs are structurally impossible regardless of application SQL or RLS bypasses.
- Convert all sensitive identity, bank-authorization, fee-billing, and settlement state transitions to explicit server-verified command patterns (dedicated state-machine triggers validating OLD->NEW transition matrices + actor role + INSERT initial state), eliminating the ability for shared-role kredit_app tenant sessions to forge terminal verified/approved/succeeded/confirmed states.
- Unify financial invariant queries (mandate capacity, reversal settlement_state normalization, and pilot_metric settled-obligation accounting) onto shared canonical SQL views/helper functions with property tests covering credit notes, partial payments, and provider reversals, and add a CI check verifying db/seeds/001_demo.sql conforms to current Go JSON shapes and ledger/trade-line balance invariants.
- Harden infra/postgres/pg_hba.prod.conf (replace local trust with peer/scram-sha-256) and extend roles.sql drift verification to cover kredit_migrator and kredit_backup alongside kredit_app and kredit_worker, ensuring automated backups and schema migrations enforce strict role separation.

## Files Assigned

- `db/migrations/121_drawdown_expiry_discovery.sql`
- `db/migrations/122_scorecard_projections.sql`
- `db/migrations/123_invoice_and_mandate_evidence.sql`
- `db/migrations/124_recovery_account_lookup.sql`
- `db/migrations/125_buyer_verification_intents.sql`
- `db/migrations/126_mandate_authorization_intents.sql`
- `db/migrations/127_dispute_document_evidence.sql`
- `db/migrations/128_billing_verification_required.sql`
- `db/migrations/129_provider_operations_projection.sql`
- `db/migrations/130_native_message_submissions.sql`
- `db/migrations/131_notification_provider_routes.sql`
- `db/migrations/132_runtime_process_status.sql`
- `db/migrations/133_settlement_registration.sql`
- `db/migrations/134_base_fee_accrual.sql`
- `db/migrations/135_fee_billing.sql`
- `db/migrations/136_fee_invoice_refunds.sql`
- `db/migrations/137_native_identity.sql`
- `db/migrations/138_collection_settlement_routes.sql`
- `db/migrations/139_named_mono_boundaries.sql`
- `db/migrations/140_split_fee_allocation.sql`
- `db/migrations/141_authorized_fee_billing.sql`
- `db/migrations/142_fee_bank_reconciliation.sql`
- `db/migrations/143_fee_setup_review.sql`
- `db/migrations/144_identity_review_history.sql`
- `db/migrations/145_fee_evidence_guards.sql`
- `db/migrations/146_fee_notice_routing.sql`
- `db/migrations/147_personal_fee_consent_export.sql`
- `db/migrations/148_unpaid_split_fee_bills.sql`
- `db/migrations/149_consumer_sales.sql`
- `db/migrations/150_consumer_acceptance_guards.sql`
- `db/migrations/151_consumer_retailer_readiness.sql`
- `db/migrations/152_consumer_automatic_activation.sql`
- `db/migrations/153_dsa_referrals.sql`
- `db/migrations/154_bank_debit_enrollment.sql`
- `db/migrations/155_audit_reporting_and_recovery.sql`
- `db/migrations/156_recovery_queue_monitoring.sql`
- `db/migrations/157_audit_trigger_owner.sql`
- `db/migrations/158_privacy_tenant_isolation.sql`
- `db/migrations/159_recovery_tenant_isolation.sql`
- `db/migrations/160_correction_tenant_isolation.sql`
- `db/migrations/161_dispute_tenant_isolation.sql`
- `db/migrations/162_schedule_tenant_isolation.sql`
- `db/migrations/163_notification_tenant_isolation.sql`
- `db/migrations/164_isolation_operations_projections.sql`
- `db/migrations/165_business_workspace_identity.sql`
- `db/migrations/166_distributor_import_replay.sql`
- `db/migrations/167_invitation_business_binding.sql`
- `db/migrations/168_distributor_import_batches.sql`
- `db/migrations/169_distributor_import_row_integrity.sql`
- `db/migrations/170_current_purchasing_authority.sql`
- `db/migrations/171_lock_purchasing_authority.sql`
- `db/migrations/172_business_credit_approvals.sql`
- `db/migrations/173_credit_control_history.sql`
- `db/migrations/174_credit_approval_evidence.sql`
- `db/migrations/175_credit_reviewer_limits.sql`
- `db/migrations/176_business_network_operations.sql`
- `db/migrations/177_network_current_authority.sql`
- `db/migrations/178_canonical_business_identity.sql`
- `db/migrations/179_canonical_identity_binding.sql`
- `db/migrations/180_purchasing_delegation.sql`
- `db/migrations/181_staff_verification_scope.sql`
- `db/migrations/182_delegated_authority_revocation.sql`
- `db/migrations/183_staff_purchase_history.sql`
- `db/migrations/184_delegation_metadata_authority.sql`
- `db/migrations/185_purchasing_membership_binding.sql`
- `db/migrations/186_purchasing_owner_role_boundary.sql`
- `db/migrations/187_purchasing_owner_grant_validation.sql`
- `db/migrations/188_business_purchasing_indexes.sql`
- `db/migrations/189_supplier_branch_boundaries.sql`
- `db/migrations/190_branch_write_authority.sql`
- `db/migrations/191_branch_scope_compatibility.sql`
- `db/migrations/192_branch_scope_replay.sql`
- `db/migrations/193_branch_related_money.sql`
- `db/migrations/194_branch_snapshot_authority.sql`
- `db/migrations/195_canonical_organization_consolidation.sql`
- `db/migrations/196_delegated_drawdown_purchasing.sql`
- `db/migrations/197_branch_drawdown_approvals.sql`
- `db/migrations/198_item_level_lifecycles.sql`
- `db/migrations/199_opening_balance_import_batches.sql`
- `db/migrations/200_payment_status_and_idempotency_recovery.sql`
- `db/migrations/201_audit_order_import_integrity.sql`
- `db/migrations/202_identity_document_orphan_recovery.sql`
- `db/migrations/203_buyer_payment_claim_lock.sql`
- `db/migrations/204_runtime_process_instances.sql`
- `db/migrations/205_credit_approval_error_codes_and_money_checks.sql`
- `db/migrations/206_plain_admin_review_titles.sql`
- `db/migrations/207_preserve_uncertain_idempotency.sql`
- `db/migrations/208_notification_organization_audience.sql`
- `db/migrations/209_drawdown_approval_intent.sql`
- `db/migrations/210_delegated_payment_claim_lock.sql`
- `db/migrations/211_stable_idempotency_identity.sql`
- `db/migrations/212_public_payment_intent.sql`
- `db/migrations/213_single_owner_business.sql`
- `db/migrations/214_unsent_debits_are_not_failed_debits.sql`
- `db/migrations/215_provider_evidence_for_collection_reversals.sql`
- `db/migrations/216_credit_notes_reduce_their_order.sql`
- `db/migrations/217_settle_duplicate_financial_notices.sql`
- `db/migrations/218_backup_evidence.sql`
- `db/migrations/219_payment_evidence_and_commitments.sql`
- `db/migrations/220_access_and_privacy_boundaries.sql`
- `db/migrations/221_core_lookup_indexes.sql`
- `db/seeds/001_demo.sql`
- `infra/postgres/development-logins.sql`
- `infra/postgres/pg_hba.prod.conf`
- `infra/postgres/roles.sql`
