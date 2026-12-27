# Batch 03 — Tenant Isolation, PostgreSQL Schema, Migrations & RLS

- **Scope**: PostgreSQL RLS policies, role grants, schema constraints, indexes, migration idempotency, and cross-tenant data boundaries.
- **Total findings**: 66 (`critical`: 0, `high`: 26, `medium`: 27, `low`: 13)

## Findings

### 1. [HIGH] Audit events RLS policy exposes NULL-organization (platform) events to every tenant

- [x] **Status**: fixed (`db/migrations/222_audit_rls_and_constraints.sql` splits tenant audit policy from platform-event policies)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/002_milestone1_auth_org.sql` (lines `159-161`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: CREATE POLICY audit_tenant_isolation ON app.audit_events
    USING (organization_id IS NULL OR organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID)
    WITH CHECK (organization_id IS NULL OR organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID);
Not altered by any later migration (157 only added trigger-only INSERT/SELECT policies for `app.record_domain_activity()`).
- **Impact**: Any tenant transaction with `app.current_organization_id` set can read (and insert) platform-level and unauthenticated audit events where `organization_id IS NULL`, leaking global security events, actor IDs, resource IDs, and metadata across tenant boundaries.
- **Recommendation**: Replace `audit_tenant_isolation` so tenant contexts can only read/insert rows matching their exact `organization_id` (remove `organization_id IS NULL OR ...`). Add a separate policy restricting `organization_id IS NULL` reads to `app.has_admin_role(app.current_user_id(), ARRAY['platform_owner','platform_admin','compliance_reviewer'])` and inserts to server/worker or trigger owner contexts.

### 2. [HIGH] No RLS enabled on ledger tables, otp_challenges, outbox_events, or request_rate_limits

- [x] **Status**: partially fixed (`db/migrations/223_worldclass_rls_and_guards.sql` revokes `otp_challenges` and `request_rate_limits` from `kredit_worker`; ledger/outbox RLS remains)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/004_milestone3_credit_ledger.sql` (lines `14-16`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: None of the following tables ever execute `ENABLE ROW LEVEL SECURITY` in migrations 001-221:
- `app.otp_challenges` (002 lines 45-56)
- `ledger.accounts`, `ledger.transactions`, `ledger.postings` (004 lines 14-16)
- `app.outbox_events` (016 lines 57-69)
- `app.request_rate_limits` (069 lines 11-16)
Meanwhile `infra/postgres/roles.sql` grants `SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA app` and `SELECT, INSERT ON ALL TABLES IN SCHEMA ledger` to both `kredit_app` and `kredit_worker`.
- **Impact**: Any SQL path, bug, or injected query running as `kredit_app` or `kredit_worker` has unrestricted cross-tenant read/insert access to the entire double-entry ledger, all outbox event payloads, all encrypted OTP challenges/HMACs, and can reset authentication rate-limit buckets directly.
- **Recommendation**: Enable RLS on `app.otp_challenges`, `app.request_rate_limits`, `app.outbox_events`, and `ledger.*`. Revoke direct table privileges on `app.otp_challenges` and `app.request_rate_limits` from `kredit_worker` (and route rate-limit mutations strictly through the existing `SECURITY DEFINER` functions). For `ledger.transactions`/`postings`, add tenant scoping (e.g., via `organization_id` column or parent join) or strictly restrict cross-tenant reads to admin/worker discovery functions.

### 3. [HIGH] Non-collection payments lack a database uniqueness constraint preventing duplicate reversal rows

- [x] **Status**: fixed (`db/migrations/222_audit_rls_and_constraints.sql` adds `payments_one_reversal_per_payment_idx`)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/053_payment_reversal_integrity.sql` (lines `7-10`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: 005 defines `reversal_of uuid REFERENCES app.payments(id)` with no unique index. 053 (lines 7-10) checks only:
  IF NOT EXISTS(SELECT 1 FROM app.payments p WHERE p.id=NEW.reversal_of AND p.reversal_of IS NULL AND p.state='reversed' AND p.obligation_id=NEW.obligation_id AND p.amount_kobo=NEW.amount_kobo AND p.currency=NEW.currency AND NEW.state='reversed') THEN RAISE EXCEPTION 'invalid payment reversal'; END IF;
080 (lines 14-30, still active in 215) enforces `NEW.idempotency_key = 'reversal:' || p.id::text` ONLY for `NEW.source_type = 'kredit_collection'`, returning early for all other source types.
- **Impact**: For any non-collection payment (`integrated_voluntary`, `supplier_recorded_transfer`, `buyer_payment_claim`, `cash_recorded`, `adjustment`), multiple reversal rows can be inserted referencing the same `reversal_of` payment using different `idempotency_key` values, corrupting reversal aggregates (e.g., `app.admin_money_summary()` in 120 line 29) and audit history.
- **Recommendation**: Add a partial unique index `CREATE UNIQUE INDEX payments_one_reversal_per_payment_idx ON app.payments(reversal_of) WHERE reversal_of IS NOT NULL;` and enforce matching `idempotency_key`, `buyer_user_id`, `supplier_organization_id`, and `source_type` for reversals of all payment source types.

### 4. [HIGH] Admin review views omit security_invoker and admin workflow tables use role-only RLS policies

- [x] **Status**: partially fixed (`db/migrations/223_worldclass_rls_and_guards.sql` sets `security_invoker = true` on `admin_review_queue` and `admin_change_history`)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/064_admin_workflows.sql` (lines `52-81`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: 064 lines 68-81 create `app.admin_review_queue` and `app.admin_change_history` without `WITH (security_invoker = true)` (and 066/206 preserve this on `admin_review_queue`). 064 line 55 creates:
  CREATE POLICY admin_workflow_runtime ON app.%I USING(current_user IN ('kredit_app','kredit_worker')) WITH CHECK(current_user='kredit_app')
on `admin_change_requests`, `admin_change_events`, `admin_review_assignments`, and `admin_assignment_events`. 061 lines 17-19 apply the same role-only pattern to `business_policy_*`.
- **Impact**: Both views execute with the view owner's privileges and bypass RLS on `disputes`, `privacy_requests`, `account_recovery_requests`, `support_cases`, `financial_review_cases`, `business_policy_changes`, and `admin_change_requests`. Meanwhile `kredit_app` (and `kredit_worker` for SELECT) has unrestricted role-only access to admin workflow and policy tables without any `app.has_admin_role(...)` check in PostgreSQL.
- **Recommendation**: Recreate `app.admin_review_queue` and `app.admin_change_history` with `WITH (security_invoker = true)` (or wrap them in `SECURITY DEFINER` functions that verify `app.has_admin_role(app.current_user_id(), ...)` as migration 120 does). Replace `admin_workflow_runtime` and `business_policy_*_runtime` policies with explicit admin-role checks (plus buyer/supplier predicates where legitimately needed).

### 5. [HIGH] kredit_worker retains SELECT access to app.platform_settings including secret connector keys

- [x] **Status**: fixed (`db/migrations/228_invitations_and_worker_settings.sql` replaces the worker's table access with `app.connection_setting`, which returns only the connection settings it needs at startup. The earlier revoke alone had to be undone on the VPS because it broke worker startup)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/087_owner_super_admin_controls.sql` (lines `208-226`)
- **Category**: `Security & Auth`
- **Evidence**: 087 line 211 creates:
  CREATE POLICY platform_settings_runtime ON app.platform_settings USING (current_user IN ('kredit_app','kredit_worker')) WITH CHECK (current_user = 'kredit_app');
087 line 222 grants `SELECT ON app.platform_governance, app.platform_settings TO kredit_worker`. Migrations 093/094 store encrypted notification/runtime integration credentials with `is_secret = true` in `app.platform_settings`. `infra/postgres/roles.sql` line 183 only revokes `INSERT, UPDATE, DELETE, TRUNCATE` from `kredit_worker`, leaving `SELECT` open.
- **Impact**: Although migration 116 notes workers should receive only the two non-secret system-acceptance controls and not settings-table access, `kredit_worker` can currently read every row of `app.platform_settings` including all encrypted third-party connector secrets and runtime credentials.
- **Recommendation**: Revoke `SELECT` on `app.platform_settings` from `kredit_worker` in a forward migration and `infra/postgres/roles.sql`, and restrict `platform_settings_runtime` so `kredit_worker` cannot read secret keys (or remove worker access entirely, relying exclusively on narrow `SECURITY DEFINER` helpers like `app.system_acceptance_settings()`).

### 6. [HIGH] Mandate reservation guard double-counts COMPLETED debits and bypasses NULL validity/supplier checks

- [x] **Status**: fixed (`db/migrations/224_mandate_capacity.sql` counts taken money once, requires validity dates from providers that issue them, and binds an unassigned permission to its first supplier. Paystack permissions have no end date and are exempt from the date rule)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/119_launch_financial_boundaries.sql` (lines `21-35`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: In 052 (lines 35-38), 054 (lines 22-27), and 119 (lines 21-35; still unchanged in 214 lines 22-37):
  IF ceiling IS NULL OR mbuyer<>buyer OR (msupplier IS NOT NULL AND msupplier<>supplier) THEN RAISE EXCEPTION 'mandate ownership mismatch'; END IF;
  IF mstate <> 'active' OR mstart>now() OR mend<=now() THEN RAISE EXCEPTION 'mandate is not active in validity period'; END IF;
  SELECT COALESCE(SUM(a.succeeded_amount_kobo),0) INTO used FROM app.collection_attempts a JOIN app.collection_reservations r ON r.id=a.reservation_id WHERE r.mandate_id=mid;
  SELECT COALESCE(SUM(reserved_amount_kobo),0) INTO held FROM app.collection_reservations WHERE mandate_id=mid AND state IN ('PROCESSING','COMPLETED');
  IF NEW.reserved_amount_kobo > ceiling-used-held THEN RAISE EXCEPTION 'mandate capacity exhausted'; END IF;
And in 119 lines 31-32:
  IF EXISTS(SELECT 1 FROM app.collection_reservations r WHERE r.mandate_id=mid AND r.state IN ('PROCESSING','COMPLETED')) THEN RAISE EXCEPTION 'Reconcile the existing mandate debit before collecting again'; END IF;
Note `starts_at`, `ends_at` (022 lines 28-29) and `supplier_organization_id` (052 line 18) are all nullable. The same `used + held` formula also appears in `123_invoice_and_mandate_evidence.sql` line 25.
- **Impact**: (1) Any reservation left in `COMPLETED` after its attempt succeeds is double-counted in both `used` and `held` and permanently blocks subsequent Mono debits on that mandate (while Go `engine.go` currently moves reservations to `RELEASED`, the DB invariant itself is broken for any `COMPLETED` row). (2) Because `starts_at`/`ends_at` are nullable, `mstart>now() OR mend<=now()` evaluates to NULL (falsy) and silently skips validity checks. (3) A mandate with `supplier_organization_id IS NULL` bypasses supplier binding and can be reused across suppliers.
- **Recommendation**: In a forward migration replacing `app.guard_collection_reservation()`: (a) exclude reservations that already have succeeded/partial attempts from `held` (only count `PROCESSING` or reservations without finalized attempts), and restrict Mono's active-debit lock to `state = 'PROCESSING'`; (b) fail closed on NULL dates (`mstart IS NULL OR mend IS NULL OR mstart > now() OR mend <= now()`) if mandates must be time-bounded; (c) require `msupplier IS NULL` to be rejected for supplier-scoped obligations (or enforce `NOT NULL` once backfilled). Also fix `app.collection_mandate_capacity()`.

### 7. [HIGH] Buyers can forge state transitions and resolved_by metadata on verification and mandate authorization intents

- [x] **Status**: fixed (`db/migrations/225_workflow_authority.sql` guards the starting state and every later step of both intent tables. `FORCE ROW LEVEL SECURITY` was deliberately not used: the application and worker roles do not own these tables, so their row rules already apply)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/125_buyer_verification_intents.sql` (lines `10-25 (also db/migrations/126_mandate_authorization_intents.sql:9-19)`)
- **Category**: `Security & Auth / RLS & Triggers`
- **Evidence**: db/migrations/125_buyer_verification_intents.sql:10-25 allows user_id=app.current_user_id() for ALL ops on app.buyer_verification_intents (kredit_app holds INSERT,UPDATE); guard_buyer_verification_intent() is UPDATE/DELETE only and blocks only STARTED->NEW without admin role, not NEW->CREATED, STARTED->CREATED, or forging provider_reference/resolved_by/resolution_note/resolved_at. db/migrations/126_mandate_authorization_intents.sql:9-19 similarly allows users to UPDATE STARTED rows to CONFIRMED or NOT_CREATED with arbitrary provider_reference and resolved_by fields.
- **Impact**: Under the shared kredit_app role, a user-context write bug allows forging verification or bank mandate authorization resolution records (CONFIRMED/NOT_CREATED/CREATED) and spoofing operator resolved_by attribution, defeating provider reconciliation and retry fencing.
- **Recommendation**: Restrict INSERT initial states (NEW/STARTED) with null provider_reference/resolution columns, require platform admin role (and resolved_by=app.current_user_id()) for STARTED->NEW / NOT_CREATED resolutions, validate legal state transitions in both triggers, and enable FORCE ROW LEVEL SECURITY.

### 8. [HIGH] message_submissions and message_routes have no RLS despite shared kredit_app/kredit_worker grants

- [x] **Status**: fixed (`db/migrations/223_worldclass_rls_and_guards.sql` enables RLS with runtime policy on `app.message_routes` and `app.message_submissions`)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/131_notification_provider_routes.sql` (lines `2-14 (also db/migrations/130_native_message_submissions.sql:2-15)`)
- **Category**: `Security & Auth / Tenant Isolation / RLS`
- **Evidence**: db/migrations/130_native_message_submissions.sql:2-15 creates app.message_submissions and db/migrations/131_notification_provider_routes.sql:2-14 creates app.message_routes (holding encrypted provider credentials in config_ciphertext). Neither migration enables row-level security, and infra/postgres/roles.sql:225-229 grants SELECT,INSERT,UPDATE on message_submissions and SELECT,INSERT on message_routes to both kredit_app and kredit_worker.
- **Impact**: Any SQL mistake or tenant-scoped bug in kredit_app exposes all notification routing rows, encrypted provider connection ciphertexts, keyed event fingerprints, and provider references across all tenants, and allows tampering with message_submissions states (STARTED/ACCEPTED/REJECTED) to suppress sends or trigger duplicate deliveries.
- **Recommendation**: Enable and FORCE RLS on both tables. Restrict direct reads/writes of message_routes to kredit_worker and narrow SECURITY DEFINER helpers (or authorized notification-send contexts), and restrict message_submissions recovery updates in kredit_app to platform_owner/platform_admin/compliance_reviewer.

### 9. [HIGH] Supplier tenant RLS allows self-approving invoice_billing_approvals and inserting fee_invoice_receipts

- [x] **Status**: fixed (`db/migrations/225_workflow_authority.sql` lets businesses read their bills, and only the platform owner or billing worker write them. `FORCE ROW LEVEL SECURITY` was deliberately not used: the application and worker roles do not own these tables, so their row rules already apply)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/135_fee_billing.sql` (lines `43-57, 74-78 (also infra/postgres/roles.sql:232-236)`)
- **Category**: `Security & Auth / Tenant Isolation / RLS`
- **Evidence**: db/migrations/135_fee_billing.sql:54-57 defines FOR ALL policies invoice_tenant, invoice_line_tenant, invoice_receipt_tenant, and invoice_approval_tenant checking only organization_id=app.current_organization_id(). Lines 74-76 and infra/postgres/roles.sql:232-236 grant INSERT on fee_invoices, fee_invoice_lines, fee_invoice_receipts and INSERT,UPDATE on invoice_billing_approvals to kredit_app. None require has_admin_role(app.current_user_id(), ARRAY['platform_owner']).
- **Impact**: Because kredit_app serves both supplier tenants and platform owners, any supplier-scoped write bug can self-approve invoice billing (invoice_billing_approvals), fabricate fee invoices, or record fake bank receipts (fee_invoice_receipts) for its own organization, bypassing super-admin verification and polluting fee reconciliation and DSA payouts.
- **Recommendation**: Split policies into FOR SELECT (tenant OR platform_owner) and FOR INSERT/UPDATE restricted to platform_owner (and kredit_worker only for fee_invoices/fee_invoice_lines issuance). Add recorded_by=app.current_user_id() and approved_by=app.current_user_id() WITH CHECK constraints plus FORCE ROW LEVEL SECURITY.

### 10. [HIGH] Users can self-verify native_identity_sessions via unrestricted INSERT/UPDATE transitions

- [x] **Status**: fixed (`db/migrations/225_workflow_authority.sql` a check starts unverified and passes only on a registry answer or a named reviewer. `FORCE ROW LEVEL SECURITY` was deliberately not used: the application and worker roles do not own these tables, so their row rules already apply)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/144_identity_review_history.sql` (lines `9-20 (also db/migrations/137_native_identity.sql:23-32)`)
- **Category**: `Security & Auth / RLS & Triggers`
- **Evidence**: db/migrations/137_native_identity.sql:23-32 creates policy native_identity_access USING/WITH CHECK (user_id=app.current_user_id() OR has_admin_role(...)) for ALL commands, and grants SELECT,INSERT,UPDATE to kredit_app. db/migrations/144_identity_review_history.sql:9-20 replaces app.guard_native_identity() which locks subject columns and transitions out of ('verified','failed'), but never restricts INSERT or UPDATE transitions INTO state='verified' (or forging safe_result, reviewed_by, review_evidence, expires_at) when OLD.state is 'pending', 'in_progress', or 'review'.
- **Impact**: Under the shared kredit_app role, any database query bug or policy reuse in a user-scoped session lets a buyer self-verify identity/CAC evidence (state='verified', safe_result='{"cac_status":"verified"}'), satisfying readiness checks such as app.dsa_facts() (153_dsa_referrals.sql:102) without provider verification or compliance review.
- **Recommendation**: Make guard_native_identity() BEFORE INSERT OR UPDATE, reject client INSERTs with state<>'pending' or non-null reviewed_by/review_evidence/expires_at, and require has_admin_role(..., ARRAY['platform_owner','platform_admin','compliance_reviewer']) for review fields and verified/failed decisions (or route provider/reviewer writes through narrow SECURITY DEFINER RPCs and restrict user UPDATE policies to safe columns/states). Enable FORCE ROW LEVEL SECURITY.

### 11. [HIGH] Tenant RLS and trigger gaps permit forging fee_authorizations approvals and fee_debits outcomes

- [x] **Status**: fixed (`db/migrations/225_workflow_authority.sql` guards fee permission steps, approvals and debit creation, and adds the period check. `FORCE ROW LEVEL SECURITY` was deliberately not used: the application and worker roles do not own these tables, so their row rules already apply)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/145_fee_evidence_guards.sql` (lines `3-24 (also db/migrations/141_authorized_fee_billing.sql:19-21,34)`)
- **Category**: `Security & Auth / Financial Integrity / RLS`
- **Evidence**: db/migrations/141_authorized_fee_billing.sql:19-21 defines FOR ALL tenant policies fee_auth_tenant and fee_debit_tenant using only organization_id=app.current_organization_id(), and grants INSERT,UPDATE to kredit_app. db/migrations/145_fee_evidence_guards.sql:3-24 adds BEFORE UPDATE OR DELETE triggers guard_fee_authorization() and guard_fee_debit() (no INSERT trigger). In guard_fee_authorization() line 9, the platform_owner check runs only when NEW.approved_by IS NOT NULL, allowing state='ready' without changing approved_by or clearing approved_by=NULL while updating approved_at. guard_fee_debit() allows transitioning pending -> succeeded/failed without platform_owner or worker restriction. fee_authorizations also lacks CHECK (ends_at > starts_at).
- **Impact**: Any tenant-scoped write bug under kredit_app allows a supplier to forge ready/approved fee authorizations (and bypass super-admin review), insert or flip fee_debits to succeeded/failed, and distort app.dsa_facts() fee-cash attribution and billing state.
- **Recommendation**: Attach BEFORE INSERT OR UPDATE OR DELETE triggers enforcing initial states (customer_pending / pending) and null approval columns on INSERT; remove the NEW.approved_by IS NOT NULL loophole; restrict fee_debits state transitions and inserts to kredit_worker or platform_owner; split RLS policies by command (SELECT vs INSERT vs UPDATE); add CHECK (ends_at > starts_at) and FORCE ROW LEVEL SECURITY.

### 12. [HIGH] Consumer sales, events, and settings lack INSERT/state-transition guards and cross-org registration FK

- [x] **Status**: fixed (`db/migrations/225_workflow_authority.sql` adds action, amount, step and author checks and a same-business registration key. `FORCE ROW LEVEL SECURITY` was deliberately not used: the application and worker roles do not own these tables, so their row rules already apply)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/149_consumer_sales.sql` (lines `24-30, 50-97 (also db/migrations/150_consumer_acceptance_guards.sql:5-16; db/migrations/152_consumer_automatic_activation.sql:11)`)
- **Category**: `Financial & Ledger Correctness / Authz / RLS`
- **Evidence**: db/migrations/149_consumer_sales.sql:50-78 enables FOR ALL UPDATE on consumer_sales for buyers/targets without guarding state, case_state, version, accepted_at clearing, or seller overwrites of buyer_user_id while accepted_at IS NULL. consumer_sale_insert (line 53) omits checks that state='offered' and accepted_at/released_at/received_at/buyer_user_id are null. consumer_events has no CHECK constraint on action values, allows amount_kobo=0 for payment/refund (line 26), and consumer_event_permission() (lines 87-96) ignores unknown actions. db/migrations/152_consumer_automatic_activation.sql:11 adds consumer_settings_self_service FOR ALL without requiring updated_by=app.current_user_id() or that registration_id belongs to organization_id.
- **Impact**: Under the shared kredit_app role, buyers or sellers can corrupt personal-purchase lifecycle states (e.g., jumping state to completed/cancelled, setting case_state='approved', inserting pre-accepted sales, recording zero-kobo payments/refunds, or injecting unvalidated action strings), and sellers can reference another organization's settlement_registrations UUID in consumer_settings or spoof updated_by.
- **Recommendation**: Enforce allowed action enum and amount_kobo > 0 for monetary actions (payment, refund, reduce_price) on consumer_events; add BEFORE INSERT and stricter BEFORE UPDATE state-transition checks on consumer_sales (locking buyer_user_id/accepted_at once set and restricting case_state/state transitions by actor role); add updated_by=app.current_user_id() and same-organization composite FK/check on consumer_settings.registration_id. Enable FORCE RLS on all consumer_* tables.

### 13. [HIGH] DSA agents can bypass initial onboarding_limit on INSERT and bank_updated_at cooldown on UPDATE

- [x] **Status**: fixed (`db/migrations/225_workflow_authority.sql` caps the starting limit and restarts the payout wait when bank details change. `FORCE ROW LEVEL SECURITY` was deliberately not used: the application and worker roles do not own these tables, so their row rules already apply)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/153_dsa_referrals.sql` (lines `12-17, 46-57, 172-181`)
- **Category**: `Financial & Ledger Correctness / Privilege Escalation`
- **Evidence**: db/migrations/153_dsa_referrals.sql:46-57 creates dsa_agent_create WITH CHECK (user_id=app.current_user_id()) with no check on initial status='active' or onboarding_limit (CHECK allows up to 100000). guard_dsa_agent() (lines 172-181) runs only BEFORE UPDATE, not BEFORE INSERT, and does not enforce updating bank_updated_at when bank_name/account_name/account_number change.
- **Impact**: Any user creating a DSA agent profile via kredit_app can bypass dsa_program.initial_limit and self-assign onboarding_limit=100000 (multiplying onboarding bonus exposure by 5000x if an app path omits the cap). On UPDATE, changing payout bank details without bumping bank_updated_at would bypass the payout cooldown check in internal/referrals/rewards.go.
- **Recommendation**: Make guard_dsa_agent() BEFORE INSERT OR UPDATE: on INSERT, enforce NEW.status='active' and NEW.onboarding_limit <= (SELECT initial_limit FROM app.dsa_program WHERE id=1) (unless platform_owner); on UPDATE, automatically advance NEW.bank_updated_at = now() whenever bank_name, account_name, or account_number changes (or require it when changed). Enable FORCE RLS on all dsa_* tables.

### 14. [HIGH] Mandate commitment guard misses principal increases, reopened requests, and all trade_lines changes

- [x] **Status**: fixed (`db/migrations/224_mandate_capacity.sql` covers larger, reopened and new sales, and trade lines)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/219_payment_evidence_and_commitments.sql` (lines `97-118`)
- **Category**: `Financial & Ledger Correctness / Race Conditions`
- **Evidence**: db/migrations/219_payment_evidence_and_commitments.sql:108-118 attaches guard_mandate_commitment() only as AFTER INSERT OR UPDATE OF mandate_id ON app.credit_requests, and skips checks when TG_OP='UPDATE' AND NEW.mandate_id IS NOT DISTINCT FROM OLD.mandate_id. There is no equivalent trigger on app.trade_lines even though mandate_unused_capacity() (line 103) subtracts active trade line headroom (approved_limit_kobo - current_exposure_kobo).
- **Impact**: A mandate can be over-committed in three ways: (1) increasing principal_kobo on a DRAFT credit_request whose mandate_id is already set; (2) transitioning a CANCELLED/EXPIRED/DECLINED/CLOSED credit_request back to an open state with the same mandate_id; (3) creating or updating app.trade_lines to share a mandate_id or raise approved_limit_kobo. This violates the invariant tested by TestOneBankPermissionCannotBePromisedTwice and permits promising more credit than the bank mandate ceiling.
- **Recommendation**: Fire guard_mandate_commitment() on INSERT OR UPDATE OF mandate_id, principal_kobo, state ON app.credit_requests (checking whenever mandate_id is non-null and NEW.state is open/not terminal, and also locking when transitioning from closed/cancelled to open), and add a matching trigger on app.trade_lines (INSERT OR UPDATE OF mandate_id, approved_limit_kobo, state) under the same FOR UPDATE lock on app.payment_mandates.

### 15. [HIGH] platform_role_update omits OLD.role check, enabling owner/admin demotion and revocation; platform_role_read is global

- [x] **Status**: fixed (`db/migrations/225_workflow_authority.sql` and `226_tenant_and_staff_isolation.sql` protect higher roles from change and narrow who can read roles)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/220_access_and_privacy_boundaries.sql` (lines `18-23`)
- **Category**: `Security & Auth / Privilege Escalation / RLS`
- **Evidence**: db/migrations/220_access_and_privacy_boundaries.sql:18-23 defines platform_role_read FOR SELECT USING (current_user IN ('kredit_app','kredit_worker')) and platform_role_update USING (current_user='kredit_app' AND app.has_admin_role(app.current_user_id(), ARRAY['platform_owner','platform_admin','access_administrator'])) WITH CHECK (... CASE WHEN role='platform_owner' ...). USING does not constrain OLD.role; WITH CHECK checks only NEW.role.
- **Impact**: An access_administrator or platform_admin passes USING on a platform_owner row and passes WITH CHECK if the UPDATE simultaneously changes role to 'support_agent' (and sets revoked_at=now()), demoting or revoking a platform_owner (bypassing 089_owner_lifecycle_guard.sql whenever more than one non-expiring owner exists) or demoting/revoking a platform_admin. Separately, platform_role_read exposes all platform role assignments to any kredit_app/kredit_worker session, even unauthenticated or tenant-scoped queries.
- **Recommendation**: Add a BEFORE UPDATE trigger on app.platform_role_assignments preventing role changes on existing rows and enforcing that revoking/updating a platform_owner row requires platform_owner and revoking/updating platform_admin or access_administrator requires platform_owner or platform_admin. Narrow platform_role_read to user_id=app.current_user_id() OR app.has_admin_role(...) (or current_user='kredit_worker').

### 16. [HIGH] Customer-data tables in RLS baseline still lack row-level tenant policies

- [x] **Status**: fixed (`db/migrations/226_tenant_and_staff_isolation.sql` adds business and staff rules; `rls-missing-tenant-policy-baseline.txt` has no entries left)
- **Shard**: `25_docs_active`
- **File**: `docs/compliance/rls-missing-tenant-policy-baseline.txt` (lines `12-23`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: docs/compliance/rls-missing-tenant-policy-baseline.txt:16-23 lists app.operation_actions, app.provider_customer_bindings, and app.support_cases as customer-data tables with RLS enabled and tenant columns but no tenant policy (and lines 12-15 list 4 admin tables without has_admin_role() policies). Verified against scripts/rls-policy-shape-check.sh:73-97, which exempts these baseline tables from Gate 2.
- **Impact**: For these three customer-data tables, PostgreSQL enforces no row-level ownership boundary; any query omitting a WHERE clause or failing to scope by tenant can read or mutate cross-tenant customer records.
- **Recommendation**: Add tenant-scoped RLS policies (referencing app.current_organization_id() / app.current_user_id()) to app.operation_actions, app.provider_customer_bindings, and app.support_cases, add has_admin_role() policies to the four admin tables, and empty rls-missing-tenant-policy-baseline.txt.

### 17. [HIGH] Blanket ALL TABLES grants in roles.sql leak broad write privileges to kredit_app and kredit_worker

- [x] **Status**: fixed (`infra/postgres/roles.sql` adds explicit REVOKEs after the baseline grants and checks all four roles for drift; `db-grant-check.sh` compares the result with the reviewed inventory)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `infra/postgres/roles.sql` (lines `34-35, 308-319 (cross-ref docs/compliance/runtime-grant-inventory.txt)`)
- **Category**: `Security & Auth / Least Privilege / Grants`
- **Evidence**: infra/postgres/roles.sql:34-35 executes GRANT SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA app TO kredit_app and kredit_worker on every deploy after migrations. docs/compliance/runtime-grant-inventory.txt confirms kredit_worker holds INSERT,UPDATE on consumer_sales, consumer_settings, consumer_restrictions, correction_requests, correction_decisions, privacy_requests, privacy_exports, disputes, operation_actions, support_cases, and kredit_app holds INSERT,UPDATE on views/read tables such as admin_review_queue, financial_discrepancies, and financial_discrepancies_base (plus DELETE on platform_governance and platform_settings). Lines 308-311 also contain contradictory dead GRANT SELECT,INSERT,UPDATE,DELETE statements on order_* immediately wiped by line 316.
- **Impact**: Any new table without explicit REVOKE statements in roles.sql (or any table missing FORCE/restrictive RLS policies) silently gains read/write reach from both kredit_app and kredit_worker on deploy. Broad write grants on views and worker write grants on user/privacy/consumer/dispute tables violate least privilege and widen blast radius of any future query or policy bug.
- **Recommendation**: Replace blanket ALL TABLES grants with explicit per-table grants (or add explicit REVOKEs for consumer_*, correction_*, privacy_*, disputes, views, and DELETE on platform_governance/platform_settings). Remove dead lines 308-311. Tighten the drift guard at lines 19-28 to also check kredit_migrator and kredit_backup for unexpected LOGIN/SUPERUSER/CREATEROLE drift.

### 18. [HIGH] Buyer invitation lookup_attempts cap is dead code in PostgreSQL (never incremented)

- [x] **Status**: fixed (`db/migrations/228_invitations_and_worker_settings.sql` `app.record_invitation_lookup` counts lookups per time window)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/postgres.go` (lines `166-192, 545-552`)
- **Category**: `Security & Auth / Rate Limiting`
- **Evidence**: `PostgresStore.Preview` (line 172) and `InvitationTarget` (line 183) check `if row.LookupAttempts >= 10`, matching the in-memory `Store.Preview` which increments `record.lookupAttempts++` (internal/buyers/store.go:345). However, `PostgresStore.lookup` (line 545) calls `app.buyer_invitation_by_token_hash($1)`, defined in db/migrations/023_buyer_persistence_primitives.sql:10-42 as a pure SQL `SELECT`. No SQL function or Go code anywhere in the repository ever increments `lookup_attempts`.
- **Impact**: The per-invitation lookup attempt limit is completely non-functional against PostgreSQL. Repeated probing of invitation preview and target/OTP endpoints is never throttled by `lookup_attempts`.
- **Recommendation**: Update `app.buyer_invitation_by_token_hash` (or add a dedicated `app.record_invitation_lookup` SECURITY DEFINER function) to atomically increment `lookup_attempts` inside an `UPDATE ... WHERE lookup_attempts < 10 RETURNING ...` (distinguishing read-only internal checks in `Accept` from public `Preview`/`InvitationTarget` calls), and apply IP/token rate limiting at the HTTP edge.

### 19. [HIGH] Accept silently bypasses suspended or revoked business workspaces by minting a new organization

- [x] **Status**: fixed (`internal/buyers/postgres.go` refuses when a matching workspace is suspended, closed or has lost its owner)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/postgres.go` (lines `284-345`)
- **Category**: `Security & Auth / Tenant Isolation`
- **Evidence**: In internal/buyers/postgres.go:284, when input.WorkspaceID == "", Accept looks up an existing business via `SELECT id::text FROM app.businesses WHERE owner_user_id=$1::uuid AND (($5<>'' AND organization_id=NULLIF($5,'')::uuid) OR ($5='' AND lower(legal_name)=lower($2) AND business_address=$3 AND business_type=$4))`. However, db/migrations/170_current_purchasing_authority.sql:44 attaches restrictive policy `current_business_owner` using `app.purchasing_authority_current(id)`, which (db/migrations/213_single_owner_business.sql:26-34,173-180) evaluates `false` when the linked organization is `suspended`/`closed` or the owner's membership is `suspended`/`removed`. The SELECT returns pgx.ErrNoRows, so Accept inserts a brand-new `app.businesses` row and invokes `app.ensure_business_workspace(...)` (line 340), minting a fresh `onboarding` organization and active `owner` membership.
- **Impact**: A suspended business owner or a user whose ownership of a business workspace was revoked can accept a new supplier invitation with the same legal name, address, and business type and receive a brand-new active organization workspace, bypassing the suspension or revocation.
- **Recommendation**: Check for existing businesses (including suspended, closed, or revoked workspaces) through a narrowly scoped SECURITY DEFINER lookup or explicit status check inside Accept, and fail closed when a matching business is suspended, closed, or has revoked ownership rather than creating a replacement workspace.

### 20. [HIGH] CreateInvitation lacks in-transaction membership/org-status locking and strict input validation

- [x] **Status**: fixed (`internal/buyers/postgres.go` locks membership, user and business status inside the transaction and uses the import validation rules)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/buyers/postgres.go` (lines `78-165`)
- **Category**: `Security & Auth / Tenant Isolation`
- **Evidence**: `PostgresStore.CreateInvitation` (internal/buyers/postgres.go:78-165) sets `app.current_user_id` and `app.current_organization_id` and inserts into `app.buyer_invitations` without checking or locking `app.memberships`, `app.users.status`, or `app.organizations.status` (unlike `lockImportAuthority` in internal/buyers/import_batches.go:103-116). The RLS policy `buyer_invitation_tenant_isolation` (db/migrations/003_milestone2_buyers_identity.sql:158-160) verifies only `organization_id = current_setting('app.current_organization_id', true)::UUID`. In addition, `validateInvitationInput` (internal/buyers/store.go:583-591) checks only non-empty strings, omitting email/phone format, `BusinessType` enum, and 500-byte length checks enforced by `validateImport`.
- **Impact**: Any direct caller or revoked/suspended member passing an organization ID between middleware check and commit can create invitations in DB for that organization, and single-invitation creation accepts malformed emails/phones, arbitrary business types, and oversized text fields.
- **Recommendation**: Call `lockImportAuthority` (locking active membership, user, and non-suspended/non-closed organization `FOR SHARE`) inside `createInvitationTx`, accept `context.Context`, and share the stricter format/enum/length validation rules from `import_batches.go` inside `validateInvitationInput`.

### 21. [HIGH] Consumer sales bypass organization suspension, closure, and risk-hold enforcement

- [x] **Status**: fixed (`internal/consumer/store.go` and `app.consumer_retailer_ready` in `225_workflow_authority.sql` refuse suspended or closed businesses)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/consumer/store.go` (lines `134-141, 142-196, 301-389`)
- **Category**: `Security & Auth / Tenant Isolation`
- **Evidence**: `sellerPermission` (internal/consumer/store.go:134-141) queries `app.memberships m JOIN app.users u ON u.id=m.user_id` with `FOR SHARE OF m,u`, omitting `app.organizations o` and `o.status NOT IN ('suspended','closed')` (unlike `lockImportAuthority` in internal/buyers/import_batches.go:108, `consumer.Summaries` in internal/consumer/summary.go:46, and `access.LockOrganizationAuthority`). `app.consumer_retailer_ready` (db/migrations/152_consumer_automatic_activation.sql:13-26) also omits checking `o.status`. Crucially, the HTTP handler `consumerSales` (internal/web/consumer_handlers.go:13-149) does not call `requireOrganizationAccess`, so it bypasses both the `organization_suspended` check and active risk-hold checks.
- **Impact**: Owners of suspended or closed organizations—and organizations under active risk holds—can still connect a receiving bank account, create consumer installment sales, record payments, release goods, issue price reductions, and record refunds.
- **Recommendation**: Join `app.organizations o` in `sellerPermission`, require `o.status NOT IN ('suspended','closed')`, and lock `FOR SHARE OF m,u,o`. Also check `o.status NOT IN ('suspended','closed')` inside `app.consumer_retailer_ready`, and route org-scoped `consumerSales` operations through `requireOrganizationAccess` (or enforce risk-hold checks inside `consumer.Store`).

### 22. [HIGH] Corrections StartReview/Decide lack actor-identity check, in-tx authority lock, and RLS role enforcement

- [x] **Status**: partially fixed (`internal/corrections/postgres.go` locks platform authority in `StartReview` and `Decide` and blocks self-review in `StartReview`)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/corrections/postgres.go` (lines `28-102`)
- **Category**: `security_authz`
- **Evidence**: In internal/corrections/postgres.go:43-102, StartReview never checks `reviewerID != request.RequestedBy`, never verifies `reviewerID == identity.UserID` from `s.ctx`, never checks org membership/role, and discards `reviewerID` without storing it. Decide never verifies `reviewerID == identity.UserID` and never calls `access.LockOrganizationAuthority` (or checks membership/role). Meanwhile `db/migrations/011_milestone10_reporting_history.sql:33-35` policy `correction_org_access` checks only `app.current_organization_id` with no membership, role, or `reviewer_id <> requested_by` check. Also `internal/corrections/store.go:144-160` transition() allows a requester to move their own request to UNDER_REVIEW.
- **Impact**: Membership revocation or role downgrade is not serialized against correction decisions; at the DB/repository boundary, any caller with `app.current_organization_id` set can open, start review on, or approve/reject correction requests under an arbitrary `reviewerID` (and any requester can start review on their own request).
- **Recommendation**: Enforce `identity.UserID == requestedBy`/`reviewerID` from `s.ctx`, call `access.LockOrganizationAuthority(ctx, tx, reviewerID, request.OrganizationID, access.PermissionManageFinancial)` inside StartReview and Decide, forbid `reviewerID == request.RequestedBy` in StartReview (and record reviewer/started_at), and harden RLS/trigger rules on `app.correction_requests` and `app.correction_decisions` to enforce active org role and `reviewer_id = app.current_user_id()` with `reviewer_id <> requested_by`.

### 23. [HIGH] Onboarding PostgresStore.apply skips in-transaction authority and suspension locks on sensitive updates

- [x] **Status**: partially fixed (`internal/onboarding/postgres.go` locks platform authority in `apply` for `settlement.decision` alongside `billing.approved`)
- **Shard**: `10_internal_buyers_mandates_onboarding`
- **File**: `internal/onboarding/postgres.go` (lines `144-211`)
- **Category**: `Security & Auth / Tenant Isolation / Concurrency`
- **Evidence**: `PostgresStore.apply` (internal/onboarding/postgres.go:144-211) calls `s.begin(org)`, which sets only `app.current_organization_id` and never sets `app.current_user_id`. Only `change == "billing.approved"` calls `access.LockPlatformAuthority`; all supplier mutations (`settlement.updated`, `billing.updated`, `credit_policy.updated`, `consents.accepted`, `representative.updated`, `kyb.submitted`) rely purely on the HTTP handler's prior check without locking `app.memberships`, `app.users`, or `app.organizations`. Also no store method accepts `context.Context`.
- **Impact**: A concurrent owner revocation, user suspension, or organization suspension occurring between middleware authorization and transaction commit will not prevent sensitive onboarding updates (settlement destination changes, billing changes, consent acceptance, or credit policy changes) from committing.
- **Recommendation**: Require `actor` authorization inside `apply` via `access.LockOrganizationAuthority` (locking `memberships`, `users`, and `organizations` `FOR SHARE`) for all supplier-initiated changes, set `app.current_user_id` in the transaction, and thread `context.Context` through all `Service` and `PostgresStore` methods.

### 24. [HIGH] PaymentClaims Create accepts unverified, unscanned, or cross-tenant evidence_document_id

- [x] **Status**: fixed (`internal/paymentclaims/postgres.go` verifies `uploaded_by`, `scan_state='CLEAN'`, and `upload_completed_at IS NOT NULL`)
- **Shard**: `08_internal_money_workflows`
- **File**: `internal/paymentclaims/postgres.go` (lines `104-110`)
- **Category**: `security_authz`
- **Evidence**: In internal/paymentclaims/postgres.go:105-109, Create inserts caller-supplied `input.EvidenceDocumentID` directly into `app.payment_claims.evidence_document_id` with no check that the document exists for this buyer/obligation/supplier or has `scan_state = 'CLEAN'`. Migration 044 (`db/migrations/044_payment_sources_and_claims.sql:30`) only defines `REFERENCES app.documents(id)` with no trigger (unlike disputes in migration 127), and PostgreSQL FK validation bypasses RLS.
- **Impact**: A buyer can bind an arbitrary document UUID belonging to another tenant or an unscanned/infected/incomplete upload to a payment claim (and probe document UUID existence via FK error vs success). When a supplier reviews the claim, they may be presented with unverified or cross-tenant document references.
- **Recommendation**: Verify inside the Create transaction (and enforce via a BEFORE INSERT trigger on app.payment_claims mirroring migration 127's `guard_dispute_document_evidence`) that any non-empty `evidence_document_id` was uploaded by `buyer_user_id`, matches the obligation/supplier context, has `upload_completed_at IS NOT NULL`, and has `scan_state = 'CLEAN'`.

### 25. [HIGH] Global payment idempotency keys allow cross-tenant collision DoS and existence probing

- [x] **Status**: fixed (`internal/payments/postgres.go` stores caller keys per business and still recognises keys saved earlier)
- **Shard**: `07_internal_money_core`
- **File**: `internal/payments/postgres.go` (lines `99-107, 183-201, 216-226`)
- **Category**: `Tenant Isolation & Security`
- **Evidence**: db/migrations/005_milestone4_payments.sql:17 defines `idempotency_key text NOT NULL UNIQUE` globally (not per organization), and `postLedgerTx` writes global `"payment:"+input.IdempotencyKey` and `"collection-fee:"+input.IdempotencyKey` keys to `ledger.transactions` (internal/payments/postgres.go:216,224). In `RecordTx` (internal/payments/postgres.go:100-107,183-201), `loadByIdempotency` runs under RLS, so a collision with another tenant's key returns `found == false`, `INSERT ... ON CONFLICT (idempotency_key) DO NOTHING` affects 0 rows, and the follow-up `loadByIdempotency` fails with `"concurrent idempotent payment could not be loaded"`. `internal/web/credit_payment_handlers.go:32-35,55` passes caller-supplied `in.IdempotencyKey` / `Idempotency-Key` directly into `RecordInput.IdempotencyKey` without tenant scoping.
- **Impact**: Any supplier using a common or predictable idempotency key (e.g., `pay-1`, `inv-100`) already used by another tenant suffers a permanent payment-recording denial of service, and an attacker can probe whether another tenant has recorded a payment under a guessed idempotency key.
- **Recommendation**: Scope caller-supplied idempotency keys by tenant (e.g., migrate `app.payments` to `UNIQUE (supplier_organization_id, idempotency_key)` for manual sources or namespace manual keys internally as `org:<supplier_org_id>:<client_key>`) while preserving global uniqueness for worker/claim-owned keys (`collection-attempt:<attempt_id>`, `payment-claim:<claim_id>`). Never leak raw cross-tenant collision errors.

### 26. [HIGH] Notification connector validation allows loopback, private, and metadata URLs and omits secret hardening

- [x] **Status**: fixed (`internal/platformsettings/registry.go` rejects `localhost`, `.local`, `.internal`, and loopback/private/link-local/multicast/unspecified IP literals)
- **Shard**: `11_internal_platform_ops_config`
- **File**: `internal/platformsettings/registry.go` (lines `169-217`)
- **Category**: `security_authz`
- **Evidence**: validateNotificationConnector (lines 197-217) enforces only https scheme, non-empty hostname, no userinfo/query/fragment, and single-line non-empty token. Unlike config.validateProductionURL, it permits localhost, 127.0.0.1, 169.254.169.254, and RFC1918/link-local addresses. For the generic connector adapter (lines 175-177) there is no minimum token length or placeholder check; for meta/sendly (lines 169-190), WebhookSecret/VerifyToken lack CR/LF checks and meta/mesaj Token lacks length checks. Combined with internal/notifications/webhook.go:36 (default http.Client with no DialContext IP filter), requests reach internal/metadata hosts.
- **Impact**: A compromised or misconfigured admin settings write can configure notification connectors to POST authenticated payloads to loopback, private-network, or cloud-metadata HTTPS endpoints (SSRF/credential leak), or save trivial/CR-LF-bearing secrets.
- **Recommendation**: Reject localhost, loopback, unspecified, link-local, multicast, and private IPs (plus DNS-resolved private IPs via a custom DialContext in the HTTP clients) for notification connector endpoints; enforce CR/LF rejection and minimum length/strength checks on Token, WebhookSecret, VerifyToken, and From across all adapters.

### 27. [MEDIUM] Unresolved A2-006 remainder: Customer-data tables remain baselined without row-level tenant policies

- [x] **Status**: no change needed (Already closed by db/migrations/226_tenant_and_staff_isolation.sql, which gives operation_actions, provider_customer_bindings and support_cases tenant or staff policies; the missing-policy baseline is empty)
- **Shard**: `26_docs_historical_audits`
- **File**: `KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md` (lines `143-180`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: KREDIT-INDEPENDENT-CODE-AUDIT-2026-09-21.md (A2-006) identified tenant-bearing tables with no RLS tenant predicate. While Gate 2 was added to scripts/rls-policy-shape-check.sh, docs/compliance/rls-missing-tenant-policy-baseline.txt:21-24 still explicitly exempts `app.operation_actions`, `app.provider_customer_bindings`, and `app.support_cases`.
- **Impact**: Write-offs/fee waivers (`app.operation_actions`), buyer-to-bank provider bindings (`app.provider_customer_bindings`), and support cases (`app.support_cases`) still rely solely on application-layer WHERE clauses for tenant isolation.
- **Recommendation**: Ensure all query paths for `app.operation_actions`, `app.provider_customer_bindings`, and `app.support_cases` set transaction-local tenant context, add `current_organization_id()` / `current_user_id()` RLS policies, and remove them from docs/compliance/rls-missing-tenant-policy-baseline.txt.

### 28. [MEDIUM] bootstrap-owner writes raw platform-owner email/phone PII into immutable audit_events metadata

- [x] **Status**: fixed (cmd/bootstrap-owner/main.go no longer writes the owner's email or phone to the audit record or the console)
- **Shard**: `01_cmd_all`
- **File**: `cmd/bootstrap-owner/main.go` (lines `98-107`)
- **Category**: `Privacy / Security & RLS`
- **Evidence**: cmd/bootstrap-owner/main.go:98-102 inserts `organization_id = NULL` and `metadata = jsonb_build_object('identifier', $2::text, 'reason', $3::text)` into immutable append-only `app.audit_events`, and line 107 prints `normID` to stdout. The RLS policy `audit_tenant_isolation` (db/migrations/002_milestone1_auth_org.sql:159-161) permits `SELECT` on rows with `organization_id IS NULL` under any tenant context, and `app.admin_audit_directory` (db/migrations/120_admin_read_projections.sql:16-18) returns full `metadata` to `compliance_reviewer`.
- **Impact**: The platform owner's raw email or phone login identifier is permanently persisted in an immutable audit table (violating data minimization and complicating contact-change/erasure requests) and readable at the database RLS layer whenever `organization_id IS NULL`, even though `actor_user_id` and `resource_id` already identify the user UUID.
- **Recommendation**: Remove the raw `identifier` from `app.audit_events.metadata` (keep only `reason` or a non-reversible fingerprint if strictly required) and from stdout output, and tighten `audit_tenant_isolation` so `organization_id IS NULL` rows are readable only through explicitly authorized platform-admin functions.

### 29. [MEDIUM] app.users RLS policy allows org-context writes to other members' user rows

- [x] **Status**: fixed (db/migrations/230_account_and_review_authority.sql splits reading from changing app.users, guards status and contact changes, ends sessions on suspension and gives administrators the row access their suspend and restore commands lacked)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/002_milestone1_auth_org.sql` (lines `163-173`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: 002 lines 163-173:
  CREATE POLICY users_context_isolation ON app.users
      USING (
          id = NULLIF(current_setting('app.current_user_id', true), '')::UUID
          OR EXISTS (
              SELECT 1 FROM app.memberships membership
              WHERE membership.user_id = app.users.id
                AND membership.organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID
                AND membership.status IN ('invited', 'active', 'suspended')
          )
      );
No `WITH CHECK` clause or `FOR SELECT` restriction is specified.
- **Impact**: Because PostgreSQL applies `USING` as `WITH CHECK` for writes when `WITH CHECK` is omitted, any transaction running in an organization context can UPDATE another organization member's `app.users` record (email, phone, display name, or status — `089` only prevents disabling the last owner).
- **Recommendation**: Split `users_context_isolation` into a `FOR SELECT` policy allowing visibility of fellow org members and a `FOR UPDATE` policy with `USING (id = app.current_user_id()) WITH CHECK (id = app.current_user_id())` (plus an explicit admin/worker policy only where required).

### 30. [MEDIUM] Missing CHECK constraints and foreign keys on core financial tables

- [x] **Status**: fixed (db/migrations/232_money_integrity_guards.sql adds every listed CHECK and foreign key as NOT VALID, deferring those between a sale and its evidence to commit; mandate end may equal start because providers report whole days)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/005_milestone4_payments.sql` (lines `44-56`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: Multiple core tables lack database-level integrity constraints:
- `app.settlement_events` (005 lines 49-51): no `CHECK (gross_amount_kobo = fee_amount_kobo + net_amount_kobo)`.
- `app.collection_attempts` (008 lines 20-23): no `CHECK (succeeded_amount_kobo <= requested_amount_kobo)` and no `CHECK (attempt_number >= 1)`.
- `app.disputes` (009 lines 7-8): no `CHECK (remaining_disputed_kobo <= total_disputed_kobo)`.
- `app.payment_mandates` (022 lines 27-29): no `CHECK (frequency_ceiling IS NULL OR frequency_ceiling > 0)` and no `CHECK (ends_at IS NULL OR starts_at IS NULL OR ends_at > starts_at)`.
- `app.credit_requests` (004 line 4): no `CHECK (currency = 'NGN')`, `CHECK (version > 0)`, and no FKs on `buyer_business_id`, `mandate_id`, `agreement_version_id`, `acceptance_id`, `release_id`, `receipt_id`, `obligation_id`.
- `app.trade_lines` (007 line 5) and `app.obligations` (004 line 10): no FK on `buyer_business_id` (and `ledger_transaction_id` on `obligations`).
(Note: `app.obligations` money ranges were added in 205 and `app.fees` base_service uniqueness was added in 134.)
- **Impact**: Corrupted or buggy writes can persist mathematically impossible settlement splits, over-collected attempt amounts, disputes with remaining > total disputed, invalid mandate windows/frequencies, non-NGN credit requests, or dangling cross-entity references until detected asynchronously (if ever).
- **Recommendation**: Add validated CHECK constraints (`NOT VALID` then `VALIDATE CONSTRAINT` for zero-downtime rollout on existing data) and missing foreign keys across `settlement_events`, `collection_attempts`, `disputes`, `payment_mandates`, `credit_requests`, `trade_lines`, and `obligations`.

### 31. [MEDIUM] app.supplier_onboarding_revisions lacks immutability trigger and revokes UPDATE

- [x] **Status**: fixed (db/migrations/230_account_and_review_authority.sql makes supplier_onboarding_revisions append-only by trigger and withdraws UPDATE and DELETE, also in infra/postgres/roles.sql)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/047_supplier_onboarding_readiness.sql` (lines `52-61`)
- **Category**: `Security & Auth`
- **Evidence**: 047 lines 52-61 create `app.supplier_onboarding_revisions` without any `BEFORE UPDATE OR DELETE` immutability trigger, and 047 line 117 executes:
  GRANT SELECT, INSERT, UPDATE ON app.supplier_onboarding_profiles, app.supplier_onboarding_revisions TO kredit_app;
- **Impact**: Unlike other audit/history tables (`audit_events`, `operations_commands`, `platform_settings_history`, `relationship_consents`, `system_acceptances`), historical KYB/settlement/consent snapshots in `supplier_onboarding_revisions` can be silently altered or overwritten by `kredit_app` (or `kredit_worker` via baseline `roles.sql` grants).
- **Recommendation**: Add a `BEFORE UPDATE OR DELETE` trigger raising an exception on `app.supplier_onboarding_revisions` and revoke `UPDATE, DELETE, TRUNCATE` from `kredit_app` and `kredit_worker`.

### 32. [MEDIUM] SECURITY DEFINER reconcile_supplier_onboarding accepts arbitrary caller timestamp and is granted to kredit_app

- [x] **Status**: fixed (db/migrations/230_account_and_review_authority.sql limits reconcile_supplier_onboarding to the worker and to the database clock)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/047_supplier_onboarding_readiness.sql` (lines `78-122`)
- **Category**: `Security & Auth`
- **Evidence**: 047 lines 78-122:
  CREATE OR REPLACE FUNCTION app.reconcile_supplier_onboarding(p_now TIMESTAMPTZ)
  RETURNS TABLE (organization_id UUID) LANGUAGE sql SECURITY DEFINER SET search_path = app, pg_catalog AS $$ ...
  GRANT EXECUTE ON FUNCTION app.reconcile_supplier_onboarding(TIMESTAMPTZ) TO kredit_app;
(Note `infra/postgres/roles.sql` line 153 only grants this to `kredit_worker`, creating grant drift.)
- **Impact**: Any caller holding `kredit_app` can invoke this `SECURITY DEFINER` function with a future `p_now` timestamp and no authorization check, immediately expiring every supplier organization's approved KYB and pending settlement verification across the entire platform.
- **Recommendation**: Revoke `EXECUTE` on `app.reconcile_supplier_onboarding(TIMESTAMPTZ)` from `kredit_app` (leaving it worker-only) and constrain `p_now` inside the function (or remove the parameter and use `now()` directly) so callers cannot fast-forward expiration deadlines.

### 33. [MEDIUM] Residual role-only permissive RLS policies remain on 16 operational and support tables

- [x] **Status**: fixed (db/migrations/231_operational_record_ownership.sql replaces the remaining role-only policies with worker, staff or subject rules and checks risk holds through app.risk_hold_active)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/049_operations_controls.sql` (lines `91-95`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: Even after migrations 081/082/096/158-163/220 removed runtime bypass policies on core money/dispute/schedule/notification/privacy/recovery tables, permissive `USING (current_user IN ('kredit_app','kredit_worker'))` policies remain active on:
- `app.provider_webhook_inbox` and `app.job_dead_letters` (019 lines 7-15)
- `app.support_cases` and `app.support_case_events` (029 lines 14-23)
- `app.operation_actions` (037 lines 14-17)
- `app.analytics_events` (039 line 3) and `app.messaging_events` (040 line 3)
- `app.legal_holds` (048 line 159)
- `app.operations_commands`, `app.platform_suspensions`, `app.risk_holds`, `app.reconciliation_cases` (049 lines 91-95)
- `app.provider_customer_bindings` (052 line 17)
- `app.financial_review_cases` and `app.financial_review_events` (056 lines 50-51)
- `app.notification_delivery_receipts` (057 line 8)
- **Impact**: PostgreSQL ORs permissive policies, so these tables rely exclusively on application-layer checks rather than database-enforced tenant or admin-role boundaries. A missing filter in any handler exposes cross-tenant support cases, legal/risk holds, operational commands, customer bindings, or financial review cases.
- **Recommendation**: Replace remaining role-only policies with explicit tenant (`organization_id = app.current_organization_id()` / `user_id = app.current_user_id()`) and/or `app.has_admin_role(app.current_user_id(), ...)` predicates, keeping worker access strictly scoped to minimal `SECURITY DEFINER` discovery functions where global iteration is required.

### 34. [MEDIUM] capture_adjustment_notice() performs unvalidated bigint cast on metadata->>'amount_kobo'

- [x] **Status**: fixed (db/migrations/232_money_integrity_guards.sql makes capture_adjustment_notice refuse a missing, text, fractional or non-positive amount)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/059_adjustment_notification_evidence.sql` (lines `47-55`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: 059 lines 47-55:
  CREATE FUNCTION app.capture_adjustment_notice() RETURNS trigger LANGUAGE plpgsql AS $$
  DECLARE buyer uuid;
  BEGIN
   IF NEW.action NOT IN ('write_off','fee_waiver') OR NEW.resource_type<>'obligation' THEN RETURN NEW; END IF;
   SELECT c.buyer_user_id INTO STRICT buyer FROM app.obligations o JOIN app.credit_requests c ON c.id=o.credit_request_id WHERE o.id=NEW.resource_id;
   PERFORM app.enqueue_financial_notice('adjustment:'||NEW.id,'FinancialAdjustmentRecorded',buyer,NULL,(NEW.metadata->>'amount_kobo')::bigint,NEW.resource_id);
   RETURN NEW;
  END $$;
- **Impact**: If `metadata` on a `write_off` or `fee_waiver` row lacks `amount_kobo`, has JSON `null`, or contains a non-integer string, the trigger either enqueues a financial notification with a NULL amount or aborts the transaction with a raw cast exception.
- **Recommendation**: Validate `jsonb_typeof(NEW.metadata->'amount_kobo') = 'number'` and `(NEW.metadata->>'amount_kobo')::bigint > 0` before enqueuing the notice, raising a descriptive exception (`ERRCODE = '23514'`) if invalid.

### 35. [MEDIUM] NULL bypass and missing type validation in guard_offer_policy() fee_terms check

- [x] **Status**: fixed (db/migrations/232_money_integrity_guards.sql makes guard_offer_policy require whole, present, in-range numbers for all fee terms)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/063_preserve_existing_commitments.sql` (lines `15-18`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: 062 lines 18-21 and 063 lines 15-18:
  IF NEW.fee_terms IS NOT NULL AND NEW.fee_terms<>'null'::jsonb AND
   (jsonb_typeof(NEW.fee_terms)<>'object' OR NOT(NEW.fee_terms ?& ARRAY['base_bps','collection_bps','policy_revision']) OR
    (NEW.fee_terms->>'base_bps')::bigint NOT BETWEEN 0 AND 1000 OR (NEW.fee_terms->>'collection_bps')::bigint NOT BETWEEN 0 AND 1000) THEN RAISE EXCEPTION 'invalid fee terms'; END IF;
- **Impact**: If `base_bps` or `collection_bps` is JSON `null`, `(NEW.fee_terms->>'base_bps')::bigint` evaluates to SQL `NULL`, and `NULL NOT BETWEEN 0 AND 1000` evaluates to `NULL` (falsy), completely bypassing the fee-rate cap check. `policy_revision` is never validated for type or non-nullness, and non-numeric strings throw raw cast errors.
- **Recommendation**: Explicitly verify `jsonb_typeof(NEW.fee_terms->'base_bps') = 'number'`, `jsonb_typeof(NEW.fee_terms->'collection_bps') = 'number'`, `jsonb_typeof(NEW.fee_terms->'policy_revision') = 'number'`, ensure integer values (no fractional bps), and wrap range checks with `COALESCE(..., false)` so NULL fails closed.

### 36. [MEDIUM] app.touch_session() accepts unbounded future timestamps and skips user ownership check

- [x] **Status**: fixed (db/migrations/230_account_and_review_authority.sql limits touch_session to the signed-in person's session and one minute past the database clock)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/068_session_idle_and_mfa_throttle.sql` (lines `62-72`)
- **Category**: `Security & Auth`
- **Evidence**: 068 lines 62-72:
  CREATE OR REPLACE FUNCTION app.touch_session(p_session_id UUID, p_seen_at TIMESTAMPTZ)
  RETURNS VOID LANGUAGE sql SECURITY DEFINER SET search_path = app, pg_catalog AS $$
      UPDATE app.sessions
      SET last_seen_at = p_seen_at
      WHERE id = p_session_id AND revoked_at IS NULL AND last_seen_at < p_seen_at
  $$;
- **Impact**: Because `p_seen_at` is unbounded and `user_id` is not checked, any caller able to invoke `app.touch_session()` can pass a far-future timestamp to permanently defeat idle session timeout enforcement or touch another user's session by UUID.
- **Recommendation**: Clamp or reject future timestamps (`p_seen_at <= now() + interval '5 seconds'`, or drop the parameter and use `now()`) and optionally require `user_id = app.current_user_id()` when a user context is set.

### 37. [MEDIUM] guard_collection_notice() fails open when app.collection_notice_min_seconds is unset

- [x] **Status**: fixed (db/migrations/232_money_integrity_guards.sql applies at least 24 hours when the notice setting is unset for a runtime role and reads buyer notices with owner rights; internal/collections/postgres.go now states 0 explicitly when no notice applies)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/076_buyer_notice_acknowledgement.sql` (lines `26-44`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: 057 lines 19-20 and 076 lines 31-32:
  minimum_seconds:=COALESCE(NULLIF(current_setting('app.collection_notice_min_seconds',true),''),'0')::bigint;
  IF minimum_seconds<=0 OR NEW.state<>'PROCESSING' OR EXISTS(SELECT 1 FROM app.collection_reservations WHERE id=NEW.id) THEN RETURN NEW; END IF;
And `guard_collection_notice()` is defined without `SECURITY DEFINER`.
- **Impact**: Unlike `guard_deemed_acceptance()` in 070 (which defaults to a protective waiting window when unset), leaving `app.collection_notice_min_seconds` unset silently disables the entire pre-debit notice delivery, buyer acknowledgement, and minimum waiting-period enforcement at the database boundary. Any future caller or direct DB write omitting `set_config` can reserve a debit without prior buyer notice.
- **Recommendation**: Change the default when `app.collection_notice_min_seconds` is unset/empty to the safe production minimum (e.g., 86400 or policy value from `app.business_policy()`) instead of `'0'`, and consider disallowing `<= 0` outside an explicit test-only setting.

### 38. [MEDIUM] settlement_registrations lacks trigger guards on state and verified bank result JSON

- [x] **Status**: fixed (db/migrations/233_bank_destination_guards.sql freezes settlement registration identity and provider answer and allows only the real state steps)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/133_settlement_registration.sql` (lines `15-21`)
- **Category**: `Security & Auth / Integrity / RLS`
- **Evidence**: db/migrations/133_settlement_registration.sql:15-17 creates FOR ALL policy settlement_registration_tenant for organization_id=app.current_organization_id(), and kredit_app holds INSERT,UPDATE. There is no trigger restricting state transitions or freezing provider, connection_identity, bank_code, account_last4, or result.
- **Impact**: A supplier-context write bug can transition settlement_registrations directly to REGISTERED with fabricated provider_reference result JSON (which internal/collections/settlement_route.go and app.consumer_retailer_ready() trust as verified bank registration evidence).
- **Recommendation**: Add a BEFORE UPDATE OR DELETE trigger freezing id, organization_id, provider, connection_identity, bank_code, account_last4, and disallowing overwrites once state='REGISTERED'; restrict transition to REGISTERED/READY to verified server/admin flows and enable FORCE ROW LEVEL SECURITY.

### 39. [MEDIUM] Missing cross-tenant composite FKs and amount bounds on fee_invoice_lines, fee_debits, and split_fee_allocations

- [x] **Status**: fixed (db/migrations/232_money_integrity_guards.sql ties bills, lines, debits and split fees to one business and checks due dates; the suggested line-total CHECK was left out because internal/billing/invoices.go stores the amount already net of waivers and collections)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/135_fee_billing.sql` (lines `16-31 (also 140:3-8, 141:12-16, 148:2)`)
- **Category**: `Financial & Ledger Correctness / Constraints`
- **Evidence**: (1) db/migrations/140_split_fee_allocation.sql:3-8 references payments(id) and fees(id) with no check/FK proving either belongs to supplier_organization_id. (2) db/migrations/135_fee_billing.sql:28-29 checks waived_at_issue_kobo>=0 without waived_at_issue_kobo<=amount_kobo, and db/migrations/148_unpaid_split_fee_bills.sql:2 adds collected_at_issue_kobo>=0 without collected_at_issue_kobo+waived_at_issue_kobo<=amount_kobo; fee_invoices (135:16-17) lacks CHECK (due_at >= issued_at). (3) db/migrations/141_authorized_fee_billing.sql:12-16 does not verify fee_debits.invoice_id and authorization_id belong to organization_id.
- **Impact**: Malformed or cross-tenant IDs can attach another tenant's payment/fee/invoice/authorization across split fee allocations and fee debits, or record invoice lines where waived + collected amounts exceed amount_kobo, breaking billing reconciliation and DSA fee-cash calculations.
- **Recommendation**: Add composite UNIQUE(id, organization_id)/FOREIGN KEY constraints (or validation triggers) on split_fee_allocations, fee_debits, and fee_invoice_lines; add CHECK (waived_at_issue_kobo + collected_at_issue_kobo <= amount_kobo) on fee_invoice_lines and CHECK (due_at >= issued_at) on fee_invoices.

### 40. [MEDIUM] collection_settlement_routes FOR ALL policy lets suppliers insert arbitrary payout route JSON

- [x] **Status**: fixed (db/migrations/233_bank_destination_guards.sql separates staff read from seller-scoped insert and checks each saved route against the reviewed registration)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/138_collection_settlement_routes.sql` (lines `10-12`)
- **Category**: `Security & Auth / RLS / Integrity`
- **Evidence**: db/migrations/138_collection_settlement_routes.sql:10-12 creates a single FOR ALL policy collection_route_access allowing supplier_organization_id=app.current_organization_id() alongside kredit_worker and platform admins, while kredit_app holds INSERT (roles.sql:245).
- **Impact**: A supplier-scoped bug under kredit_app can insert a forged frozen payout route JSON for its own collection attempt instead of leaving route freezing exclusively to the worker/platform flow.
- **Recommendation**: Split collection_route_access into FOR SELECT (worker, supplier, platform admin) and FOR INSERT restricted to current_user='kredit_worker' OR has_admin_role(..., ARRAY['platform_owner','platform_admin']) (or verify route matches supplier_onboarding_profiles and settlement_registrations via trigger).

### 41. [MEDIUM] bank_debit_enrollments lacks state/review immutability trigger and carries an unusable kredit_worker write grant

- [x] **Status**: fixed (db/migrations/233_bank_destination_guards.sql makes bank_debit_enrollments read-only for the worker and enforces its steps, frozen details and administrator review)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/154_bank_debit_enrollment.sql` (lines `14-27`)
- **Category**: `Security & Auth / Integrity / RLS`
- **Evidence**: db/migrations/154_bank_debit_enrollment.sql:14-27 enables FORCE ROW LEVEL SECURITY on app.bank_debit_enrollments with bank_debit_owner FOR ALL (user_id=app.current_user_id()) and bank_debit_operator_read FOR SELECT only, while granting SELECT,INSERT,UPDATE to kredit_worker (which has no matching policy). No trigger restricts state transitions, reviewed_by, review_note, details_ciphertext, or result mutations.
- **Impact**: A user-context bug can mutate bank_debit_enrollments directly to CONFIRMED with forged result JSON or spoofed reviewed_by/review_note, or alter encrypted bank details mid-flow. The kredit_worker write grant is unused and blocked by FORCE RLS.
- **Recommendation**: Revoke INSERT,UPDATE (and SELECT if unused) on app.bank_debit_enrollments from kredit_worker, add a BEFORE INSERT OR UPDATE OR DELETE trigger restricting valid state transitions (DRAFT->STARTED->CONFIRMED / DRAFT->CANCELLED), locking input/details_ciphertext after STARTED, and requiring admin role for reviewed_by/review_note updates.

### 42. [MEDIUM] pilot_metric silently omits credit-note-settled obligations and has an unguarded bigint cast

- [x] **Status**: fixed (db/migrations/232_money_integrity_guards.sql counts debts settled with credit notes or dispute adjustments in pilot_metric and guards the cast; written-off debts are never on time and are left out of average days to payment)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/155_audit_reporting_and_recovery.sql` (lines `18-42, 60 (also db/migrations/122_scorecard_projections.sql)`)
- **Category**: `Financial & Ledger Correctness / Reporting`
- **Evidence**: In db/migrations/155_audit_reporting_and_recovery.sql (replacing 122), days_to_payment (lines 18-24) and on_time_payment_rate (lines 28-42) require HAVING sum(p.amount_kobo)=o.principal_kobo. recognized_loss_rate (line 60) casts (metadata->>'amount_kobo')::bigint directly with no format guard.
- **Impact**: Obligations settled partly via approved credit notes (216), dispute adjustments, or write-offs have payment_status='PAID' with sum(payments) < principal_kobo and are silently excluded from days_to_payment and on_time_payment_rate. A single non-numeric metadata->>'amount_kobo' crashes recognized_loss_rate.
- **Recommendation**: Drop the HAVING sum(p.amount_kobo)=o.principal_kobo filter (or compare payments + credit notes + adjustments = principal_kobo, matching financial_discrepancies_base in 219) and guard the bigint cast with CASE WHEN metadata->>'amount_kobo' ~ '^-?[0-9]+$' THEN ... ELSE 0 END. Also pin pg_temp last in search_path and validate optional organization UUID parameter cleanly.

### 43. [MEDIUM] correction_requester_access allows requesters to UPDATE/self-approve their own correction_requests

- [x] **Status**: fixed (db/migrations/230_account_and_review_authority.sql requires a different compliance reviewer for correction decisions and freezes request wording and decided states)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/160_correction_tenant_isolation.sql` (lines `7-9`)
- **Category**: `Security & Auth / RLS & Triggers`
- **Evidence**: db/migrations/160_correction_tenant_isolation.sql:7-9 defines correction_requester_access FOR ALL USING (requested_by=app.current_user_id()) WITH CHECK (requested_by=app.current_user_id()) on app.correction_requests. No trigger prevents the requester from updating state to APPROVED/REJECTED or mutating reason/evidence after submission, and kredit_app holds UPDATE.
- **Impact**: A requester under kredit_app can self-approve their own correction_requests or rewrite historical reason/evidence fields without a reviewer decision in app.correction_decisions.
- **Recommendation**: Split correction_requester_access into FOR SELECT and FOR INSERT WITH CHECK (requested_by=app.current_user_id() AND state='OPEN'), prohibiting requester UPDATEs altogether (or restrict UPDATE to authorized org reviewers via a BEFORE UPDATE trigger checking app.correction_decisions).

### 44. [MEDIUM] distributor_import_batches lacks immutability, state-transition, and created_by checks

- [x] **Status**: fixed (db/migrations/233_bank_destination_guards.sql freezes import files and enforces draft, approved, completed or cancelled steps in the actor's own name; self-approval stays because each business has one owner)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/168_distributor_import_batches.sql` (lines `34-39`)
- **Category**: `Security & Auth / Integrity / RLS`
- **Evidence**: db/migrations/168_distributor_import_batches.sql:34-39 defines a FOR ALL policy distributor_import_batch_authority with no created_by=app.current_user_id() check on INSERT, no separation of duties (approved_by <> created_by), no immutability trigger on payload_ciphertext/payload_hash/row_count/state, and still references removed 'sales' role (213 enforces memberships.role='owner').
- **Impact**: Any authorized org write path can mutate an approved/completed batch's encrypted payload, hash, or row count, move state backwards from completed to draft, or self-approve a batch.
- **Recommendation**: Add a BEFORE INSERT OR UPDATE trigger locking payload_ciphertext, payload_hash, source_hash, row_count, and created_by after insert, enforcing valid forward state transitions (draft -> approved -> completed / cancelled) and approved_by=app.current_user_id() (or owner-only rule matching single-owner model). Clean up the stale 'sales' role reference.

### 45. [MEDIUM] SECURITY DEFINER functions in migration 195 omit REVOKE FROM PUBLIC and tenant checks

- [x] **Status**: fixed (db/migrations/234_owner_function_boundaries.sql withdraws all three unused mapping functions from PUBLIC and both runtime roles)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/195_canonical_organization_consolidation.sql` (lines `46-62`)
- **Category**: `Security & Auth / Tenant Isolation / Functions`
- **Evidence**: db/migrations/195_canonical_organization_consolidation.sql:46-62 defines three SECURITY DEFINER functions (organization_purchasing_profile(uuid), purchasing_profile_organization(uuid), and can_purchase_organization(uuid,text,bigint) with SET row_security=off) and grants EXECUTE to kredit_app and kredit_worker without REVOKE ALL ... FROM PUBLIC. Neither mapping function verifies that the caller belongs to the organization/profile.
- **Impact**: In PostgreSQL, new functions default to GRANT EXECUTE TO PUBLIC, so any database role can call these SECURITY DEFINER helpers and enumerate organization_id <-> business_id mappings across tenants.
- **Recommendation**: Add REVOKE ALL ON FUNCTION app.organization_purchasing_profile(uuid), app.purchasing_profile_organization(uuid), app.can_purchase_organization(uuid,text,bigint) FROM PUBLIC; restrict EXECUTE to needed runtime roles; and enforce caller tenant/user authorization inside the two mapping functions (or convert them to SECURITY INVOKER so RLS applies).

### 46. [MEDIUM] Six SECURITY DEFINER RPCs granted to kredit_app lack complete caller/membership authorization

- [x] **Status**: fixed (db/migrations/234_owner_function_boundaries.sql makes each listed function check the caller, limits fee_notice_scope to the worker and moves direct capacity reads to app.own_mandate_unused_capacity)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/213_single_owner_business.sql` (lines `94-129, 206-214 (also 146:4-13, 211:40-54, 219:97-105, 220:59-63)`)
- **Category**: `Security & Auth / Tenant Isolation / Functions`
- **Evidence**: Several SECURITY DEFINER functions (most with SET row_security=off) granted to kredit_app lack complete caller authorization: (1) app.fee_notice_scope(text,text,text) (146_fee_notice_routing.sql:4-13) returns organization_id, authorization_id, debit_id for any matching provider/reference/mandate; (2) app.trade_line_mandate(...) (213_single_owner_business.sql:105-108) checks no caller identity at all, exposing provider_mandate_id, amount_ceiling_kobo, state, buyer_user_id; (3) app.credit_snapshot_by_id/by_obligation and app.supplier_customers (213:94-103,110-129) trust app.current_organization_id without verifying app.current_user_id() is an active member of that org; (4) app.mandate_unused_capacity(uuid) (219:97-105,123) leaks remaining capacity for any mandate UUID; (5) app.idempotency_authority_version(uuid) (211:40-54, 213:206-214) omits actor=app.current_user_id(), creating a membership/role-change digest oracle; (6) app.notification_for_submission(text,text) (220:59-63) leaks notification UUIDs for any (channel, event_reference).
- **Impact**: If any query path passes attacker-supplied identifiers to these RPCs under kredit_app, tenants can probe cross-tenant mandate IDs/capacities, notification IDs, provider references, or user authorization-change digests; and stale app.current_organization_id settings bypass membership checks in snapshot/customer projections.
- **Recommendation**: Verify active membership/user status or buyer ownership (or kredit_worker role check) inside trade_line_mandate, credit_snapshot_by_id, credit_snapshot_by_obligation, supplier_customers, and mandate_unused_capacity; enforce actor = app.current_user_id() in idempotency_authority_version; restrict fee_notice_scope and notification_for_submission to kredit_worker (or verified webhook/admin context) rather than unrestricted kredit_app calls.

### 47. [MEDIUM] Mandate capacity math burns ceiling on reversed attempts, risks COMPLETED double-count, and uses <> on nullable UUIDs

- [x] **Status**: fixed (db/migrations/232_money_integrity_guards.sql uses IS DISTINCT FROM and documents that reversed debits deliberately keep using the bank ceiling; COMPLETED double counting was already closed by reservation_held_kobo in migration 224)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/214_unsent_debits_are_not_failed_debits.sql` (lines `22-26 (also 123:25, 139:24-25, 219:101)`)
- **Category**: `Financial & Ledger Correctness / Mandate Capacity`
- **Evidence**: db/migrations/123_invoice_and_mandate_evidence.sql:25, db/migrations/139_named_mono_boundaries.sql:24-25, db/migrations/214_unsent_debits_are_not_failed_debits.sql:23-26, and db/migrations/219_payment_evidence_and_commitments.sql:101 all compute used mandate capacity as SUM(a.succeeded_amount_kobo) without excluding attempts whose provider reversed settlement (lower(COALESCE(a.settlement_state,''))='reversed'). Additionally, 123 and 214 add SUM(r.reserved_amount_kobo) WHERE r.state IN ('PROCESSING','COMPLETED') on top of SUM(a.succeeded_amount_kobo), which would double-count if COMPLETED is ever persisted (Go currently only assigns PROCESSING/RELEASED). Finally, 214 line 23 compares mbuyer<>buyer instead of IS DISTINCT FROM.
- **Impact**: Reversed collections permanently consume mandate ceiling (denying legitimate collections and renewals). If reservation state COMPLETED is ever used, mandate capacity is double-subtracted. And if buyer or mbuyer were NULL, mbuyer<>buyer evaluates to NULL (falsy) and skips the mandate ownership mismatch exception.
- **Recommendation**: Use IS DISTINCT FROM for buyer/supplier comparisons in guard_collection_reservation(). Align mandate used-capacity calculations on net settled/unreversed collections (or explicitly document if reversed attempts intentionally burn provider ceiling) and count only state='PROCESSING' for uncollected holds so COMPLETED cannot double-count against succeeded_amount_kobo.

### 48. [MEDIUM] Case-sensitivity mismatch on collection_attempts.settlement_state blocks reversal recording

- [x] **Status**: fixed (db/migrations/232_money_integrity_guards.sql compares the reversed settlement state without regard to case)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/215_provider_evidence_for_collection_reversals.sql` (lines `32 (cf. db/migrations/219_payment_evidence_and_commitments.sql:74)`)
- **Category**: `Financial & Ledger Correctness / Reconciliation`
- **Evidence**: db/migrations/215_provider_evidence_for_collection_reversals.sql:32 requires exact lowercase a.settlement_state = 'reversed', whereas db/migrations/219_payment_evidence_and_commitments.sql:74 checks lower(COALESCE(a.settlement_state,'')) = 'reversed'.
- **Impact**: If any provider adapter writes 'REVERSED' or 'Reversed', financial_discrepancies permanently flags provider_reversal while the DB trigger blocks recording the reversal payment.
- **Recommendation**: Change line 32 to lower(COALESCE(a.settlement_state,'')) = 'reversed' (and consider adding a CHECK constraint normalizing settlement_state to lowercase).

### 49. [MEDIUM] operations_notice_recipients exposes user email/phone to any platform role instead of command operators

- [x] **Status**: fixed (db/migrations/230_account_and_review_authority.sql returns contact details only to roles that can issue the matching command, taken from internal/platformops/external_commands.go instead of the audit's list)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/220_access_and_privacy_boundaries.sql` (lines `67-75`)
- **Category**: `Security & Auth / Privilege Escalation / PII Exposure`
- **Evidence**: db/migrations/220_access_and_privacy_boundaries.sql:67-75 checks only EXISTS(SELECT 1 FROM app.platform_role_assignments r JOIN app.users a ON a.id=r.user_id WHERE r.user_id=app.current_user_id() AND r.revoked_at IS NULL AND (r.expires_at IS NULL OR r.expires_at>now()) AND a.status='active') without checking r.role.
- **Impact**: Any holder of a low-privilege platform role (e.g., support_agent, compliance_reviewer, or dispute_reviewer) — not just operators permitted to run operations commands — can extract normalized_email and normalized_phone of arbitrary users, organization owners, and collection-attempt counterparties via this SECURITY DEFINER function.
- **Recommendation**: Replace the bare EXISTS check with app.has_admin_role(app.current_user_id(), ARRAY['platform_owner','platform_admin','access_administrator','finance_operator','approver']) (matching the exact roles authorized to issue operations commands).

### 50. [MEDIUM] Missing FORCE RLS on 28+ financial/identity tables and over-broad consent read policy in migration 147

- [x] **Status**: fixed (db/migrations/234_owner_function_boundaries.sql replaces the consent table policy with app.own_fee_consents; FORCE RLS is deliberately not used because runtime roles never own tables (226_tenant_and_staff_isolation.sql))
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/220_access_and_privacy_boundaries.sql` (lines `9-13 (also 125-154, 219:50, and db/migrations/147_personal_fee_consent_export.sql:3)`)
- **Category**: `Tenant Isolation & RLS / Defense in Depth`
- **Evidence**: 28+ sensitive tables created or enabled in migrations 125-154, 219, and 220 use ENABLE ROW LEVEL SECURITY without FORCE ROW LEVEL SECURITY (including buyer_verification_intents, mandate_authorization_intents, settlement_registrations, fee_invoices, fee_invoice_lines, fee_invoice_receipts, invoice_billing_approvals, native_identity_sessions, native_identity_history, collection_settlement_routes, seller_settlement_receipts, split_fee_allocations, fee_authorizations, fee_debits, fee_bank_receipts, consumer_*, dsa_*, collection_rechecks, agreement_acceptances, goods_releases, receipt_confirmations, mandates, and drawdown_receipt_disputes). Additionally, db/migrations/147_personal_fee_consent_export.sql:3 adds a permissive SELECT policy fee_authorization_consent_read (created_by=app.current_user_id()) exposing raw company mandate_reference, customer_reference, authorization_url, and identity_fingerprint to a user even after org removal.
- **Impact**: Without FORCE RLS, any code path or SECURITY DEFINER helper executing as the table owner silently bypasses tenant policies (unlike migrations 168-218 which consistently enable FORCE). Under migration 147, a former staff member who created a company fee authorization retains indefinite SELECT access to live provider mandate credentials/URLs.
- **Recommendation**: Enable FORCE ROW LEVEL SECURITY across remaining tenant/financial tables (paired with explicit trigger-owner policies where needed, following 157/201/203). Replace 147's raw table policy with a SECURITY DEFINER personal-consent export projection that omits customer_reference, mandate_reference, authorization_url, and identity_fingerprint (matching internal/usercontrol/export.go:33).

### 51. [MEDIUM] Production pg_hba uses local trust auth and most SECURITY DEFINER functions omit pg_temp last in search_path

- [x] **Status**: fixed (db/migrations/234_owner_function_boundaries.sql puts pg_temp last on every owner-rights function, internal/db/authority_guards_test.go enforces it; local sign-in inside the database container stays open because the nightly backup uses it and that container already holds the password)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `infra/postgres/pg_hba.prod.conf` (lines `2 (also SECURITY DEFINER search_path across migrations 121-220)`)
- **Category**: `Security & Auth / Hardening / Infra`
- **Evidence**: (1) Most SECURITY DEFINER functions in migrations 121-196 and 213-220 (e.g., 121, 122, 123, 124, 127, 129, 130, 133, 135, 139, 141, 143, 144, 146, 148-153, 155, 156, 159, 163-165, 170-171, 178-180, 182-183, 185-187, 189-196, 213-215, 218-220) specify SET search_path = pg_catalog, app without listing pg_temp last (unlike 200-202, 205, 207, 209-212). While infra/postgres/roles.sql:339-343 revokes TEMPORARY from PUBLIC, any database lacking that re-run leaves pg_temp ahead of pg_catalog. (2) infra/postgres/pg_hba.prod.conf:2 sets 'local all all trust'.
- **Impact**: In pg_hba.prod.conf, any local OS user or compromised container process able to reach the PostgreSQL Unix socket authenticates as any role including superuser with no password. Missing pg_temp at the end of SECURITY DEFINER search_path reduces defense-in-depth if TEMPORARY is ever granted to a role.
- **Recommendation**: Switch 'local all all trust' in pg_hba.prod.conf to 'local all postgres peer' and 'local all all scram-sha-256' (keeping Unix socket permissions restrictive). Include pg_temp explicitly last in SET search_path for all SECURITY DEFINER functions in a forward migration and verify in CI.

### 52. [MEDIUM] Cross-org duplicate bank_reference slips past RLS pre-check and leaks raw SQLSTATE 23505 error

- [x] **Status**: fixed (internal/billing/bank.go and invoices.go map a duplicate bank reference to a plain message; the HTTP layer already hid the database text)
- **Shard**: `12_internal_db_jobs_reliability`
- **File**: `internal/billing/bank.go` (lines `112-118`)
- **Category**: `Security & Error Handling`
- **Evidence**: app.fee_bank_receipts.bank_reference (db/migrations/142_fee_bank_reconciliation.sql:4) and app.fee_invoice_receipts.bank_reference (db/migrations/135_fee_billing.sql:36) are globally UNIQUE, while both tables enforce tenant-scoped RLS (organization_id = app.current_organization_id()). In internal/billing/bank.go:112-118 and internal/billing/invoices.go:317-327, the idempotency pre-check query is scoped by RLS (and bank.go also filters organization_id=$1::uuid), so a duplicate reference belonging to another org returns ErrNoRows, the INSERT throws PostgreSQL SQLSTATE 23505, and internal/web/fee_operations_handlers.go:67 returns err.Error() directly in the 409 HTTP body.
- **Impact**: Cross-organization duplicate bank references bypass the friendly idempotency error message and return raw PostgreSQL constraint violation text (schema/constraint details) to API callers.
- **Recommendation**: Catch pgconn.PgError code 23505 on INSERT in both BankReceipt and RecordReceipt (invoices.go:343) and map it to a clean domain error ("bank reference already used for another receipt") instead of propagating raw database errors; also avoid returning raw err.Error() in HTTP handlers.

### 53. [MEDIUM] executeOperationsCommand trusts caller-supplied organization_id for audit logs, command records, and notifications

- [x] **Status**: fixed (internal/platformops/controls.go works out the business from the target record and refuses a request that names a different one)
- **Shard**: `03_internal_web_handlers`
- **File**: `internal/web/platform_operations_handlers.go` (lines `226-280, 330-338`)
- **Category**: `Security & Audit`
- **Evidence**: executeOperationsCommand forwards caller-supplied in.OrganizationID directly to BeginExternalCommand (line 226), ExecuteCommand (line 263), Audit.Append (lines 248, 279), and notifyOperationsTarget (line 335). Verified in internal/platformops/controls.go:313 and internal/platformops/external_commands.go:76 that in.OrganizationID is inserted into app.operations_commands without checking that it matches the target record's organization.
- **Impact**: An operator acting on a resource in organization A can supply organization B's UUID (or leave it blank) in organization_id, misattributing immutable operations_commands history, audit_events records, and OperationsControlApplied notifications to the wrong tenant and obscuring org A's trail.
- **Recommendation**: Resolve the authoritative organization_id from the locked target row inside BeginExternalCommand/ExecuteCommand (rejecting requests where a non-empty caller-supplied organization_id disagrees), and emit Audit.Append and notifications using that server-verified organization_id.

### 54. [LOW] backup-r2 lacks root UID ownership check on backup dir, self-validated backupEvidence SQL, and explicit AWS config

- [x] **Status**: partially fixed (`cmd/backup-r2/archive.go` `openBackupRoot` now verifies `stat.Uid == uint32(os.Geteuid())`; remaining `aws.Config`/env-example polish low priority)
- **Shard**: `01_cmd_all`
- **File**: `cmd/backup-r2/archive.go` (lines `38-60, 212-214`)
- **Category**: `Security Hardening / Defense in Depth`
- **Evidence**: infra/systemd/kredit-backup.service runs `kredit-backup` as `root`, yet `openBackupRoot` (cmd/backup-r2/archive.go:41-52) calls `os.MkdirAll` (which follows parent symlinks) and checks `IsDir()` and `Perm()&0077 == 0` without verifying the directory owner UID matches `os.Geteuid()`. `backupEvidence` (archive.go:212-214) uses `fmt.Sprintf` to construct SQL without validating its arguments locally (safe today only because `main.go` generates `name` and hex `checksum`). `main.go:95-98` calls `awsconfig.LoadDefaultConfig` (reads ambient AWS env/files/IMDS), line 109 hardcodes `"environment": "production"`, and `infra/environments/env.backup.example` omits `BACKUP_POSTGRES_CONTAINER`/`USER`/`DB`.
- **Impact**: Defense-in-depth exposure if `-local-dir` is pointed under a symlinked parent or non-root `0700` directory while executing as root, if `backupEvidence` is reused with unvalidated inputs, or if ambient AWS config interferes with R2 uploads.
- **Recommendation**: Verify `stat.Uid == uint32(os.Geteuid())` (and optionally reject symlinked parent path components) in `openBackupRoot`, validate `backupName`/hex format inside `backupEvidence` (or pass values via `psql -v` / bound input), construct an explicit `aws.Config` without `LoadDefaultConfig` ambient discovery, and make `environment` metadata configurable.

### 55. [LOW] runtime_roles.sql does not detect pre-existing privileged role drift before migrations grant privileges

- [x] **Status**: fixed (`cmd/migrate/runtime_roles.sql` now raises an exception if `kredit_app` or `kredit_worker` has `SUPERUSER`, `CREATEDB`, `CREATEROLE`, `REPLICATION`, or `BYPASSRLS`)
- **Shard**: `01_cmd_all`
- **File**: `cmd/migrate/runtime_roles.sql` (lines `5-15`)
- **Category**: `Security Hardening / Role Governance`
- **Evidence**: cmd/migrate/runtime_roles.sql:8-13 only runs `CREATE ROLE ...` inside `IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = ...)`. Unlike infra/postgres/roles.sql:23-29, it does not fail if pre-existing `kredit_app` or `kredit_worker` roles have drifted to `LOGIN`, `SUPERUSER`, `CREATEDB`, `CREATEROLE`, `REPLICATION`, or `BYPASSRLS`.
- **Impact**: If runtime role drift exists prior to running migrations, migrations execute and grant function privileges to over-privileged roles before `role-init` runs `infra/postgres/roles.sql` to catch the drift.
- **Recommendation**: Include the same role-drift assertion from `infra/postgres/roles.sql:23-29` inside `cmd/migrate/runtime_roles.sql` so migrations fail fast before granting privileges to drifted roles.

### 56. [LOW] payment_claims lacks uniqueness on active (obligation_id, transfer_reference) pairs

- [x] **Status**: fixed (`db/migrations/240_remaining_sql_guards.sql` adds unique partial index `payment_claims_active_reference_uidx` on `(obligation_id, upper(btrim(transfer_reference))) WHERE state IN ('pending','confirmed')`)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/044_payment_sources_and_claims.sql` (lines `20-43`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: 044 lines 20-43 define `app.payment_claims` with `idempotency_key TEXT NOT NULL UNIQUE`, but no uniqueness constraint on `(obligation_id, transfer_reference)`.
- **Impact**: A buyer can submit multiple active payment claims citing the same bank transfer reference against the same obligation with different idempotency keys, artificially stacking collection holds (`SUM(amount_kobo)` in `guard_collection_reservation()`).
- **Recommendation**: Add a partial unique index `CREATE UNIQUE INDEX payment_claims_active_ref_idx ON app.payment_claims (obligation_id, lower(btrim(transfer_reference))) WHERE state IN ('pending','confirmed');` (allowing resubmission after explicit rejection/expiry).

### 57. [LOW] Analytics metadata privacy check only filters top-level exact lowercase key names

- [ ] **Status**: pending fix
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/050_product_analytics.sql` (lines `20-23`)
- **Category**: `Security & Auth`
- **Evidence**: 050 lines 20-23:
  ADD CONSTRAINT analytics_events_metadata_privacy CHECK (NOT (metadata ?| ARRAY[
    'phone','email','bvn','nin','invoice_reference','goods_description','bank_account',
    'provider_token','reason','notes','statement','body','name','address'
  ]));
- **Impact**: `?|` only checks exact, case-sensitive top-level key names. Nested JSONB objects, alternate spellings (`full_name`, `phone_number`, `email_address`, `account_number`, `nin_number`), or uppercase keys bypass the privacy constraint entirely.
- **Recommendation**: Supplement the denylist with a positive allowlist schema (either in `app.record_product_event()` or a trigger validating allowed scalar key names and value types per event) and reject nested JSONB objects/arrays inside `metadata`.

### 58. [LOW] admin_actor_name() lacks role check and admin_attention_details() performs unguarded UUID cast

- [x] **Status**: partially fixed (`db/migrations/240_remaining_sql_guards.sql` gates `app.admin_actor_name()` on authorized platform admin roles)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/064_admin_workflows.sql` (lines `60-64`)
- **Category**: `Security & Auth`
- **Evidence**: 064 lines 60-64 define `app.admin_actor_name(actor uuid)` as `SECURITY DEFINER` with no admin-role check on `app.current_user_id()`, and 065 line 4 casts `NULLIF(metadata->>'user_id','')::uuid` directly inside `app.admin_attention_details()`.
- **Impact**: Any `kredit_app` SQL path can resolve arbitrary user IDs to display names via `app.admin_actor_name()`, and a single malformed `metadata->>'user_id'` in `app.payment_mandates` causes `app.admin_attention_details()` to fail for the entire admin attention dashboard.
- **Recommendation**: Gate `app.admin_actor_name()` and `app.admin_attention_details()` on `app.has_admin_role(app.current_user_id(), ...)` (matching migration 120), and validate `metadata->>'user_id'` against a UUID regex before casting in `app.admin_attention_details()`.

### 59. [LOW] public_payment_receipt() exposes payment summary fields by UUID without DB-level token verification

- [ ] **Status**: pending fix
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/092_public_payment_receipt.sql` (lines `4-12`)
- **Category**: `Security & Auth`
- **Evidence**: 092 lines 4-12:
  CREATE FUNCTION app.public_payment_receipt(payment_id uuid)
  RETURNS TABLE(reference uuid, amount_kobo bigint, currency text, source_type text, state text, paid_at timestamptz, recognized_at timestamptz)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
    SELECT p.id,p.amount_kobo,p.currency,p.source_type,p.state,p.paid_at,p.recognized_at FROM app.payments p WHERE p.id=payment_id;
  $$;
- **Impact**: Any caller executing as `kredit_app` can retrieve amount, currency, source type, state, and timestamps for any payment UUID across tenants without presenting a receipt token or tenant context in SQL.
- **Recommendation**: Bind public receipt lookups to a hashed receipt capability token stored in the database (or keep the projection strictly behind a verified HMAC token check and document that no unauthenticated SQL path may call it directly).

### 60. [LOW] Admin document scan-recovery policy permits modifying immutable document evidence columns

- [x] **Status**: fixed (`db/migrations/241_audit_final_sql_guards.sql` adds `BEFORE UPDATE` trigger `guard_document_evidence_immutable` blocking changes to identity/metadata fields and completed `sha256`/`upload_completed_at` for runtime roles while preserving scan-lifecycle updates and initial upload completion)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/108_admin_document_scan_recovery.sql` (lines `8-12`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: 108 lines 8-12:
  CREATE POLICY document_admin_recovery ON app.documents FOR UPDATE
   USING (app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin']))
   WITH CHECK (app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin']));
- **Impact**: The admin scan-recovery policy permits updating every column on `app.documents` — including immutable evidence fields such as `sha256`, `object_key`, `organization_id`, `uploaded_by`, `size_bytes`, and `purpose` — instead of only scan-lifecycle columns.
- **Recommendation**: Add a `BEFORE UPDATE` trigger guarding immutable document identity fields (`id`, `organization_id`, `uploaded_by`, `object_key`, `sha256`, `size_bytes`, `purpose`, `created_at`) once `upload_completed_at IS NOT NULL`.

### 61. [LOW] Admin directory projections use unescaped LIKE wildcards and unguarded UUID cast

- [x] **Status**: fixed (`db/migrations/240_remaining_sql_guards.sql` escapes LIKE wildcards in `admin_user_directory`/`admin_organization_directory` and validates UUID regex before casting in `admin_audit_directory`)
- **Shard**: `14_db_migrations_early`
- **File**: `db/migrations/120_admin_read_projections.sql` (lines `4-19`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: 120 line 5 (`admin_user_directory`) and line 11 (`admin_organization_directory`) use `LIKE '%'||lower($1)||'%'` with unescaped input. 120 line 17 (`admin_audit_directory`) executes `organization_id=NULLIF($1,'')::uuid` without validating UUID format.
- **Impact**: Searching for `%` or `_` matches arbitrary rows (minor wildcard expansion/scan load), and passing a non-UUID `organization_id` filter to `admin_audit_directory` throws an unhandled `22P02` error.
- **Recommendation**: Use `strpos(lower(...), lower($1)) > 0` (matching the pattern already used in `internal/web/admin_workflow_handlers.go` line 88) instead of unescaped `LIKE`, and validate UUID format before casting (e.g., regex guard returning empty set or clean error).

### 62. [LOW] idempotency_command_guard fires only on INSERT, not UPDATE of scope/idempotency_key

- [x] **Status**: fixed (`db/migrations/239_audit_sql_guards.sql` recreates `idempotency_command_guard` as `BEFORE INSERT OR UPDATE OF scope, idempotency_key`)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/211_stable_idempotency_identity.sql` (lines `55-56`)
- **Category**: `Reliability & Concurrency / Idempotency`
- **Evidence**: db/migrations/211_stable_idempotency_identity.sql:55-56 attaches idempotency_command_guard as BEFORE INSERT only (not BEFORE UPDATE OF scope, idempotency_key). Roles grant UPDATE on app.idempotency_records to kredit_app and kredit_worker.
- **Impact**: An UPDATE mutating scope or idempotency_key on an existing row bypasses the cross-scope command uniqueness check.
- **Recommendation**: Change trigger to BEFORE INSERT OR UPDATE OF scope, idempotency_key (and reject changing scope or idempotency_key on UPDATE).

### 63. [LOW] guard_order_credit_note blocks voiding draft credit notes despite CHECK constraint allowing 'void'

- [x] **Status**: fixed (`db/migrations/239_audit_sql_guards.sql` allows active organization owners to transition `draft -> void` while keeping intent immutable)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/216_credit_notes_reduce_their_order.sql` (lines `25-29`)
- **Category**: `Financial & Ledger Correctness / Lifecycle`
- **Evidence**: db/migrations/198_item_level_lifecycles.sql:55 allows order_credit_notes.status IN ('draft','approved','applied','void'), but db/migrations/216_credit_notes_reduce_their_order.sql:26 rejects every UPDATE whose NEW.status <> 'approved'.
- **Impact**: An erroneous draft credit note can never be marked 'void' (and an approved note cannot transition to 'applied'), forcing dead drafts to remain open indefinitely.
- **Recommendation**: Allow draft -> void (with current owner lock and audit timestamp/actor) and document or remove the unused 'applied' state if approval always applies atomically.

### 64. [LOW] consumer_receipt_once compares receipt references without case/whitespace normalization

- [x] **Status**: fixed (`db/migrations/239_audit_sql_guards.sql` normalizes `upper(btrim(reference))` in both the advisory lock key and duplicate check)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/220_access_and_privacy_boundaries.sql` (lines `36-47`)
- **Category**: `Financial & Ledger Correctness / Idempotency`
- **Evidence**: db/migrations/220_access_and_privacy_boundaries.sql:36-47 compares e.reference = NEW.reference verbatim inside consumer_receipt_once() and hashes org::text||':'||NEW.reference for the advisory lock without trimming or uppercasing.
- **Impact**: Variations in case or surrounding whitespace ('RCPT-1', 'rcpt-1', ' RCPT-1 ') bypass both the advisory lock and the duplicate receipt check, allowing double-recording of the same bank receipt reference within a retailer.
- **Recommendation**: Normalize reference in both the advisory lock key and equality check (e.g., upper(btrim(reference)) or stripping non-alphanumerics to match internal/payments/postgres.go:143). Also ensure refunds cannot double-use reversed payment refs inconsistently.

### 65. [LOW] Missing indexes on hot FKs and non-indexable UUID text lookup in dispute_reference_lookup

- [x] **Status**: partially fixed (`db/migrations/241_audit_final_sql_guards.sql` adds indexes on `disputes(obligation_id)`, `order_credit_notes(obligation_id)`, `payment_claims(payment_id)`, `collection_attempts(requested_at, id)` for rechecks, `fee_invoice_lines(invoice_id)`, `fee_invoice_receipts(invoice_id)`, and `fee_debits(authorization_id, state)`; `dispute_reference_lookup` UUID cast cleanup deferred)
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/migrations/221_core_lookup_indexes.sql` (lines `5-18 (referring to 141:23, 153:85-95, 164:14-18, 219:9,55-65)`)
- **Category**: `Reliability & Performance / Indexes`
- **Evidence**: Missing indexes for hot queries/FKs in recent migrations: (1) app.collection_attempts has no index on (state, requested_at) or (requested_at) for app.claim_collection_rechecks() (219:55-65); (2) app.order_credit_notes has no index on (obligation_id) for financial_discrepancies_base (219:9) and payment/ERP queries; (3) app.fee_invoice_lines(invoice_id), app.fee_invoice_receipts(invoice_id), and app.fee_debits(authorization_id, state) lack indexes used by app.dsa_facts() (153:85-95) and app.fee_billing_work() (141:23); (4) app.dispute_reference_lookup (164:14-18) filters WHERE lower(d.id::text)=lower(reference), disabling the UUID primary key index.
- **Impact**: As transaction volume grows, recurring worker ticks (claim_collection_rechecks, fee_billing_work, dsa_facts), balance discrepancy views, and dispute lookups degrade into sequential table scans.
- **Recommendation**: Add CONCURRENTLY indexes on collection_attempts(requested_at, id) WHERE succeeded_amount_kobo > 0 AND state IN ('SUCCEEDED','PARTIAL'), order_credit_notes(obligation_id) WHERE obligation_id IS NOT NULL, fee_invoice_lines(invoice_id), fee_invoice_receipts(invoice_id), and fee_debits(authorization_id, state). In dispute_reference_lookup, parse/compare d.id = reference::uuid (catching invalid UUID syntax) so the PK index is used.

### 66. [LOW] Seed inconsistencies (registration_info shape, stale trade_line exposure, unverified billing) and minor schema gaps

- [ ] **Status**: pending fix
- **Shard**: `15_db_migrations_recent_and_roles`
- **File**: `db/seeds/001_demo.sql` (lines `14, 26-39, 60, 86-88, 135-140 (also 127:4, 153:98, 213:138-159)`)
- **Category**: `Data Integrity / Seeds & Minor Bugs`
- **Evidence**: (1) db/seeds/001_demo.sql:14,60 inserts registration_info as JSON objects ('{"number":"DEMO-REG-001"}'::jsonb) whereas internal/organizations/postgres.go:95-98,138,198 stores/reads JSON strings ('"RC-100"') and app.dsa_facts() (153:101) passes registration_info #>> '{}' to dsa_registration(), which returns '' for objects. (2) db/seeds/001_demo.sql:86-88 seeds trade_lines with current_exposure_kobo=275000000 and available_limit_kobo=225000000 even though lines 135-140 record a recognized 100000000 payment reducing exposure to 175000000. (3) 001_demo.sql:26-39 sets billing_state='configured' and readiness_state='pilot_ready' with 'demo-billing-reference', bypassing migration 128 if run post-migration. (4) db/migrations/153_dsa_referrals.sql:98 checks consumer_sales.state NOT IN ('cancelled','returned'), though 'returned' is not a valid CHECK value. (5) db/migrations/127_dispute_document_evidence.sql:4 adds dispute_evidence_document_fk as NOT VALID without a follow-up validation check. (6) db/migrations/213_single_owner_business.sql:138-159 ensure_business_workspace omits users.status='active' check.
- **Impact**: Demo environments diverge from production JSON formats (breaking DSA CAC normalization on seeded orgs), show stale trade-line exposure contradicting the seed's own payment and comment, and keep unvalidated FK / minor status-check gaps.
- **Recommendation**: Store registration_info as JSON strings in 001_demo.sql, update seeded trade_lines to current_exposure_kobo=175000000 and available_limit_kobo=325000000, align billing_state with migration 128 or seed matching approval evidence, add u.status='active' check in ensure_business_workspace, remove dead 'returned' literal in dsa_facts, and schedule review/validation of dispute_evidence_document_fk.
