# Audit Shard: `14_db_migrations_early`

- **Wave**: 3
- **Base commit**: `dfc97d6`
- **Files in shard**: 120 (7332 lines)
- **Files inspected**: 120
- **Findings**: 21 (critical: 0, high: 6, medium: 9, low: 6)

## Summary

Audited all 120 SQL migration files (`001_initial.sql` through `120_admin_read_projections.sql`) and cross-checked every candidate finding against migrations `121`-`221`, `infra/postgres/roles.sql`, and active Go callers at commit `dfc97d6` to eliminate already-remediated issues (such as `app.obligations` checks fixed in 205, `app.fees` base_service uniqueness fixed in 134, core RLS gaps fixed in 081/082/096/158-163/220, `audit_events` trigger policy fixed in 157, and lookup indexes added in 221). Found 21 genuine, still-open issues (6 high, 9 medium, 6 low) spanning mandate ceiling/validity/supplier guards, missing RLS on ledger/OTP/outbox/rate-limit tables, `audit_events` NULL-org leakage, non-invoker admin views, worker secret read access in `platform_settings`, duplicate non-collection payment reversals, residual role-only permissive RLS policies, unguarded SECURITY DEFINER functions, missing CHECK/FK constraints, and `supplier_onboarding_revisions` mutability.

## Findings

### 1. [HIGH] Audit events RLS policy exposes NULL-organization (platform) events to every tenant

- **File**: `db/migrations/002_milestone1_auth_org.sql` (lines `159-161`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: CREATE POLICY audit_tenant_isolation ON app.audit_events
    USING (organization_id IS NULL OR organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID)
    WITH CHECK (organization_id IS NULL OR organization_id = NULLIF(current_setting('app.current_organization_id', true), '')::UUID);
Not altered by any later migration (157 only added trigger-only INSERT/SELECT policies for `app.record_domain_activity()`).
- **Impact**: Any tenant transaction with `app.current_organization_id` set can read (and insert) platform-level and unauthenticated audit events where `organization_id IS NULL`, leaking global security events, actor IDs, resource IDs, and metadata across tenant boundaries.
- **Recommendation**: Replace `audit_tenant_isolation` so tenant contexts can only read/insert rows matching their exact `organization_id` (remove `organization_id IS NULL OR ...`). Add a separate policy restricting `organization_id IS NULL` reads to `app.has_admin_role(app.current_user_id(), ARRAY['platform_owner','platform_admin','compliance_reviewer'])` and inserts to server/worker or trigger owner contexts.

### 2. [HIGH] No RLS enabled on ledger tables, otp_challenges, outbox_events, or request_rate_limits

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

- **File**: `db/migrations/053_payment_reversal_integrity.sql` (lines `7-10`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: 005 defines `reversal_of uuid REFERENCES app.payments(id)` with no unique index. 053 (lines 7-10) checks only:
  IF NOT EXISTS(SELECT 1 FROM app.payments p WHERE p.id=NEW.reversal_of AND p.reversal_of IS NULL AND p.state='reversed' AND p.obligation_id=NEW.obligation_id AND p.amount_kobo=NEW.amount_kobo AND p.currency=NEW.currency AND NEW.state='reversed') THEN RAISE EXCEPTION 'invalid payment reversal'; END IF;
080 (lines 14-30, still active in 215) enforces `NEW.idempotency_key = 'reversal:' || p.id::text` ONLY for `NEW.source_type = 'kredit_collection'`, returning early for all other source types.
- **Impact**: For any non-collection payment (`integrated_voluntary`, `supplier_recorded_transfer`, `buyer_payment_claim`, `cash_recorded`, `adjustment`), multiple reversal rows can be inserted referencing the same `reversal_of` payment using different `idempotency_key` values, corrupting reversal aggregates (e.g., `app.admin_money_summary()` in 120 line 29) and audit history.
- **Recommendation**: Add a partial unique index `CREATE UNIQUE INDEX payments_one_reversal_per_payment_idx ON app.payments(reversal_of) WHERE reversal_of IS NOT NULL;` and enforce matching `idempotency_key`, `buyer_user_id`, `supplier_organization_id`, and `source_type` for reversals of all payment source types.

### 4. [HIGH] Admin review views omit security_invoker and admin workflow tables use role-only RLS policies

- **File**: `db/migrations/064_admin_workflows.sql` (lines `52-81`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: 064 lines 68-81 create `app.admin_review_queue` and `app.admin_change_history` without `WITH (security_invoker = true)` (and 066/206 preserve this on `admin_review_queue`). 064 line 55 creates:
  CREATE POLICY admin_workflow_runtime ON app.%I USING(current_user IN ('kredit_app','kredit_worker')) WITH CHECK(current_user='kredit_app')
on `admin_change_requests`, `admin_change_events`, `admin_review_assignments`, and `admin_assignment_events`. 061 lines 17-19 apply the same role-only pattern to `business_policy_*`.
- **Impact**: Both views execute with the view owner's privileges and bypass RLS on `disputes`, `privacy_requests`, `account_recovery_requests`, `support_cases`, `financial_review_cases`, `business_policy_changes`, and `admin_change_requests`. Meanwhile `kredit_app` (and `kredit_worker` for SELECT) has unrestricted role-only access to admin workflow and policy tables without any `app.has_admin_role(...)` check in PostgreSQL.
- **Recommendation**: Recreate `app.admin_review_queue` and `app.admin_change_history` with `WITH (security_invoker = true)` (or wrap them in `SECURITY DEFINER` functions that verify `app.has_admin_role(app.current_user_id(), ...)` as migration 120 does). Replace `admin_workflow_runtime` and `business_policy_*_runtime` policies with explicit admin-role checks (plus buyer/supplier predicates where legitimately needed).

### 5. [HIGH] kredit_worker retains SELECT access to app.platform_settings including secret connector keys

- **File**: `db/migrations/087_owner_super_admin_controls.sql` (lines `208-226`)
- **Category**: `Security & Auth`
- **Evidence**: 087 line 211 creates:
  CREATE POLICY platform_settings_runtime ON app.platform_settings USING (current_user IN ('kredit_app','kredit_worker')) WITH CHECK (current_user = 'kredit_app');
087 line 222 grants `SELECT ON app.platform_governance, app.platform_settings TO kredit_worker`. Migrations 093/094 store encrypted notification/runtime integration credentials with `is_secret = true` in `app.platform_settings`. `infra/postgres/roles.sql` line 183 only revokes `INSERT, UPDATE, DELETE, TRUNCATE` from `kredit_worker`, leaving `SELECT` open.
- **Impact**: Although migration 116 notes workers should receive only the two non-secret system-acceptance controls and not settings-table access, `kredit_worker` can currently read every row of `app.platform_settings` including all encrypted third-party connector secrets and runtime credentials.
- **Recommendation**: Revoke `SELECT` on `app.platform_settings` from `kredit_worker` in a forward migration and `infra/postgres/roles.sql`, and restrict `platform_settings_runtime` so `kredit_worker` cannot read secret keys (or remove worker access entirely, relying exclusively on narrow `SECURITY DEFINER` helpers like `app.system_acceptance_settings()`).

### 6. [HIGH] Mandate reservation guard double-counts COMPLETED debits and bypasses NULL validity/supplier checks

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

### 7. [MEDIUM] app.users RLS policy allows org-context writes to other members' user rows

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

### 8. [MEDIUM] Missing CHECK constraints and foreign keys on core financial tables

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

### 9. [MEDIUM] app.supplier_onboarding_revisions lacks immutability trigger and revokes UPDATE

- **File**: `db/migrations/047_supplier_onboarding_readiness.sql` (lines `52-61`)
- **Category**: `Security & Auth`
- **Evidence**: 047 lines 52-61 create `app.supplier_onboarding_revisions` without any `BEFORE UPDATE OR DELETE` immutability trigger, and 047 line 117 executes:
  GRANT SELECT, INSERT, UPDATE ON app.supplier_onboarding_profiles, app.supplier_onboarding_revisions TO kredit_app;
- **Impact**: Unlike other audit/history tables (`audit_events`, `operations_commands`, `platform_settings_history`, `relationship_consents`, `system_acceptances`), historical KYB/settlement/consent snapshots in `supplier_onboarding_revisions` can be silently altered or overwritten by `kredit_app` (or `kredit_worker` via baseline `roles.sql` grants).
- **Recommendation**: Add a `BEFORE UPDATE OR DELETE` trigger raising an exception on `app.supplier_onboarding_revisions` and revoke `UPDATE, DELETE, TRUNCATE` from `kredit_app` and `kredit_worker`.

### 10. [MEDIUM] SECURITY DEFINER reconcile_supplier_onboarding accepts arbitrary caller timestamp and is granted to kredit_app

- **File**: `db/migrations/047_supplier_onboarding_readiness.sql` (lines `78-122`)
- **Category**: `Security & Auth`
- **Evidence**: 047 lines 78-122:
  CREATE OR REPLACE FUNCTION app.reconcile_supplier_onboarding(p_now TIMESTAMPTZ)
  RETURNS TABLE (organization_id UUID) LANGUAGE sql SECURITY DEFINER SET search_path = app, pg_catalog AS $$ ...
  GRANT EXECUTE ON FUNCTION app.reconcile_supplier_onboarding(TIMESTAMPTZ) TO kredit_app;
(Note `infra/postgres/roles.sql` line 153 only grants this to `kredit_worker`, creating grant drift.)
- **Impact**: Any caller holding `kredit_app` can invoke this `SECURITY DEFINER` function with a future `p_now` timestamp and no authorization check, immediately expiring every supplier organization's approved KYB and pending settlement verification across the entire platform.
- **Recommendation**: Revoke `EXECUTE` on `app.reconcile_supplier_onboarding(TIMESTAMPTZ)` from `kredit_app` (leaving it worker-only) and constrain `p_now` inside the function (or remove the parameter and use `now()` directly) so callers cannot fast-forward expiration deadlines.

### 11. [MEDIUM] Residual role-only permissive RLS policies remain on 16 operational and support tables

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

### 12. [MEDIUM] capture_adjustment_notice() performs unvalidated bigint cast on metadata->>'amount_kobo'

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

### 13. [MEDIUM] NULL bypass and missing type validation in guard_offer_policy() fee_terms check

- **File**: `db/migrations/063_preserve_existing_commitments.sql` (lines `15-18`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: 062 lines 18-21 and 063 lines 15-18:
  IF NEW.fee_terms IS NOT NULL AND NEW.fee_terms<>'null'::jsonb AND
   (jsonb_typeof(NEW.fee_terms)<>'object' OR NOT(NEW.fee_terms ?& ARRAY['base_bps','collection_bps','policy_revision']) OR
    (NEW.fee_terms->>'base_bps')::bigint NOT BETWEEN 0 AND 1000 OR (NEW.fee_terms->>'collection_bps')::bigint NOT BETWEEN 0 AND 1000) THEN RAISE EXCEPTION 'invalid fee terms'; END IF;
- **Impact**: If `base_bps` or `collection_bps` is JSON `null`, `(NEW.fee_terms->>'base_bps')::bigint` evaluates to SQL `NULL`, and `NULL NOT BETWEEN 0 AND 1000` evaluates to `NULL` (falsy), completely bypassing the fee-rate cap check. `policy_revision` is never validated for type or non-nullness, and non-numeric strings throw raw cast errors.
- **Recommendation**: Explicitly verify `jsonb_typeof(NEW.fee_terms->'base_bps') = 'number'`, `jsonb_typeof(NEW.fee_terms->'collection_bps') = 'number'`, `jsonb_typeof(NEW.fee_terms->'policy_revision') = 'number'`, ensure integer values (no fractional bps), and wrap range checks with `COALESCE(..., false)` so NULL fails closed.

### 14. [MEDIUM] app.touch_session() accepts unbounded future timestamps and skips user ownership check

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

### 15. [MEDIUM] guard_collection_notice() fails open when app.collection_notice_min_seconds is unset

- **File**: `db/migrations/076_buyer_notice_acknowledgement.sql` (lines `26-44`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: 057 lines 19-20 and 076 lines 31-32:
  minimum_seconds:=COALESCE(NULLIF(current_setting('app.collection_notice_min_seconds',true),''),'0')::bigint;
  IF minimum_seconds<=0 OR NEW.state<>'PROCESSING' OR EXISTS(SELECT 1 FROM app.collection_reservations WHERE id=NEW.id) THEN RETURN NEW; END IF;
And `guard_collection_notice()` is defined without `SECURITY DEFINER`.
- **Impact**: Unlike `guard_deemed_acceptance()` in 070 (which defaults to a protective waiting window when unset), leaving `app.collection_notice_min_seconds` unset silently disables the entire pre-debit notice delivery, buyer acknowledgement, and minimum waiting-period enforcement at the database boundary. Any future caller or direct DB write omitting `set_config` can reserve a debit without prior buyer notice.
- **Recommendation**: Change the default when `app.collection_notice_min_seconds` is unset/empty to the safe production minimum (e.g., 86400 or policy value from `app.business_policy()`) instead of `'0'`, and consider disallowing `<= 0` outside an explicit test-only setting.

### 16. [LOW] payment_claims lacks uniqueness on active (obligation_id, transfer_reference) pairs

- **File**: `db/migrations/044_payment_sources_and_claims.sql` (lines `20-43`)
- **Category**: `Financial & Ledger Correctness`
- **Evidence**: 044 lines 20-43 define `app.payment_claims` with `idempotency_key TEXT NOT NULL UNIQUE`, but no uniqueness constraint on `(obligation_id, transfer_reference)`.
- **Impact**: A buyer can submit multiple active payment claims citing the same bank transfer reference against the same obligation with different idempotency keys, artificially stacking collection holds (`SUM(amount_kobo)` in `guard_collection_reservation()`).
- **Recommendation**: Add a partial unique index `CREATE UNIQUE INDEX payment_claims_active_ref_idx ON app.payment_claims (obligation_id, lower(btrim(transfer_reference))) WHERE state IN ('pending','confirmed');` (allowing resubmission after explicit rejection/expiry).

### 17. [LOW] Analytics metadata privacy check only filters top-level exact lowercase key names

- **File**: `db/migrations/050_product_analytics.sql` (lines `20-23`)
- **Category**: `Security & Auth`
- **Evidence**: 050 lines 20-23:
  ADD CONSTRAINT analytics_events_metadata_privacy CHECK (NOT (metadata ?| ARRAY[
    'phone','email','bvn','nin','invoice_reference','goods_description','bank_account',
    'provider_token','reason','notes','statement','body','name','address'
  ]));
- **Impact**: `?|` only checks exact, case-sensitive top-level key names. Nested JSONB objects, alternate spellings (`full_name`, `phone_number`, `email_address`, `account_number`, `nin_number`), or uppercase keys bypass the privacy constraint entirely.
- **Recommendation**: Supplement the denylist with a positive allowlist schema (either in `app.record_product_event()` or a trigger validating allowed scalar key names and value types per event) and reject nested JSONB objects/arrays inside `metadata`.

### 18. [LOW] admin_actor_name() lacks role check and admin_attention_details() performs unguarded UUID cast

- **File**: `db/migrations/064_admin_workflows.sql` (lines `60-64`)
- **Category**: `Security & Auth`
- **Evidence**: 064 lines 60-64 define `app.admin_actor_name(actor uuid)` as `SECURITY DEFINER` with no admin-role check on `app.current_user_id()`, and 065 line 4 casts `NULLIF(metadata->>'user_id','')::uuid` directly inside `app.admin_attention_details()`.
- **Impact**: Any `kredit_app` SQL path can resolve arbitrary user IDs to display names via `app.admin_actor_name()`, and a single malformed `metadata->>'user_id'` in `app.payment_mandates` causes `app.admin_attention_details()` to fail for the entire admin attention dashboard.
- **Recommendation**: Gate `app.admin_actor_name()` and `app.admin_attention_details()` on `app.has_admin_role(app.current_user_id(), ...)` (matching migration 120), and validate `metadata->>'user_id'` against a UUID regex before casting in `app.admin_attention_details()`.

### 19. [LOW] public_payment_receipt() exposes payment summary fields by UUID without DB-level token verification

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

### 20. [LOW] Admin document scan-recovery policy permits modifying immutable document evidence columns

- **File**: `db/migrations/108_admin_document_scan_recovery.sql` (lines `8-12`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: 108 lines 8-12:
  CREATE POLICY document_admin_recovery ON app.documents FOR UPDATE
   USING (app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin']))
   WITH CHECK (app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin']));
- **Impact**: The admin scan-recovery policy permits updating every column on `app.documents` — including immutable evidence fields such as `sha256`, `object_key`, `organization_id`, `uploaded_by`, `size_bytes`, and `purpose` — instead of only scan-lifecycle columns.
- **Recommendation**: Add a `BEFORE UPDATE` trigger guarding immutable document identity fields (`id`, `organization_id`, `uploaded_by`, `object_key`, `sha256`, `size_bytes`, `purpose`, `created_at`) once `upload_completed_at IS NOT NULL`.

### 21. [LOW] Admin directory projections use unescaped LIKE wildcards and unguarded UUID cast

- **File**: `db/migrations/120_admin_read_projections.sql` (lines `4-19`)
- **Category**: `Reliability & Concurrency`
- **Evidence**: 120 line 5 (`admin_user_directory`) and line 11 (`admin_organization_directory`) use `LIKE '%'||lower($1)||'%'` with unescaped input. 120 line 17 (`admin_audit_directory`) executes `organization_id=NULLIF($1,'')::uuid` without validating UUID format.
- **Impact**: Searching for `%` or `_` matches arbitrary rows (minor wildcard expansion/scan load), and passing a non-UUID `organization_id` filter to `admin_audit_directory` throws an unhandled `22P02` error.
- **Recommendation**: Use `strpos(lower(...), lower($1)) > 0` (matching the pattern already used in `internal/web/admin_workflow_handlers.go` line 88) instead of unescaped `LIKE`, and validate UUID format before casting (e.g., regex guard returning empty set or clean error).

## World-Class Recommendations

- Maintain a CI-enforced PostgreSQL catalog invariant test after running all migrations + `roles.sql` that asserts: (1) every table in `app`/`ledger` has `relrowsecurity = true` (explicitly allowlisting rare global tables), (2) zero permissive policies match only `current_user IN ('kredit_app','kredit_worker')` without a tenant or `app.has_admin_role(...)` predicate, (3) every view in `app` uses `security_invoker = true`, and (4) every `SECURITY DEFINER` function explicitly sets `search_path = pg_catalog, app, pg_temp` and revokes `EXECUTE` from `PUBLIC`.
- Eliminate grant drift between migrations and `infra/postgres/roles.sql`: stop scattering `GRANT` statements across individual migrations (or treat `roles.sql` as the single authoritative contract verified against `pg_proc`/`information_schema.role_table_grants` in CI) so revocations like `kredit_app` on `reconcile_supplier_onboarding` and `kredit_worker` on `platform_settings` cannot regress on fresh installs.
- Add an automated migration squashing/baseline strategy and a pre-release schema-state snapshot test (e.g., checking final trigger definitions and `pg_constraint` definitions on fresh DB vs upgraded DB) — across 221 migrations, functions like `guard_collection_reservation()` and `guard_collected_payment_provenance()` are redefined 4-5 times, making subtle regressions (like double-counting `COMPLETED` reservations or NULL date bypasses) easy to carry forward unnoticed.
- Add database-level property/fuzz tests for critical money invariants (`guard_collection_reservation`, `guard_manual_payment_reservations`, `guard_offer_policy`, `guard_collection_notice`) covering NULL JSON fields, NULL timestamps, duplicate reversals on every payment `source_type`, `COMPLETED` reservation transitions, and unset GUC parameters (`app.collection_notice_min_seconds`).

## Files Assigned

- `db/migrations/001_initial.sql`
- `db/migrations/002_milestone1_auth_org.sql`
- `db/migrations/003_milestone2_buyers_identity.sql`
- `db/migrations/004_milestone3_credit_ledger.sql`
- `db/migrations/005_milestone4_payments.sql`
- `db/migrations/006_milestone5_schedules.sql`
- `db/migrations/007_milestone6_trade_lines.sql`
- `db/migrations/008_milestone7_collections.sql`
- `db/migrations/009_milestone8_disputes_operations.sql`
- `db/migrations/010_milestone9_notifications_whatsapp.sql`
- `db/migrations/011_milestone10_reporting_history.sql`
- `db/migrations/012_milestone11_provider_adapter.sql`
- `db/migrations/013_milestone12_release_readiness.sql`
- `db/migrations/014_river_jobs_schema.sql`
- `db/migrations/015_missing_domain_tables.sql`
- `db/migrations/016_financial_core_hardening.sql`
- `db/migrations/017_worker_operations.sql`
- `db/migrations/018_security_hardening.sql`
- `db/migrations/019_runtime_role_policies.sql`
- `db/migrations/020_auth_persistence_primitives.sql`
- `db/migrations/021_organization_persistence_primitives.sql`
- `db/migrations/022_network_and_mandates.sql`
- `db/migrations/023_buyer_persistence_primitives.sql`
- `db/migrations/024_credit_aggregate_snapshots.sql`
- `db/migrations/025_mandate_lookup_function.sql`
- `db/migrations/026_mandate_lookup_owner.sql`
- `db/migrations/027_credit_snapshot_tenant_functions.sql`
- `db/migrations/028_outbox_processing_lease.sql`
- `db/migrations/029_runtime_domain_repository_policies.sql`
- `db/migrations/030_schedule_repository_runtime_policy.sql`
- `db/migrations/031_atomic_payment_repository.sql`
- `db/migrations/032_supplier_customer_directory.sql`
- `db/migrations/033_fix_ledger_balance_trigger.sql`
- `db/migrations/034_trade_line_runtime_policy.sql`
- `db/migrations/035_collection_aggregate_repository.sql`
- `db/migrations/036_corrections_runtime_policy.sql`
- `db/migrations/037_dispute_operation_runtime_policy.sql`
- `db/migrations/038_notification_delivery_repository.sql`
- `db/migrations/039_analytics_runtime_policy.sql`
- `db/migrations/040_messaging_runtime_policy.sql`
- `db/migrations/041_notification_delivery_recovery.sql`
- `db/migrations/042_platform_operations_roles.sql`
- `db/migrations/043_fix_auth_user_upsert_ambiguity.sql`
- `db/migrations/044_payment_sources_and_claims.sql`
- `db/migrations/045_trade_line_mandate_integrity.sql`
- `db/migrations/046_trade_line_drawdown_lifecycle.sql`
- `db/migrations/047_supplier_onboarding_readiness.sql`
- `db/migrations/048_user_control_and_privacy.sql`
- `db/migrations/049_operations_controls.sql`
- `db/migrations/050_product_analytics.sql`
- `db/migrations/051_analytics_contract_completion.sql`
- `db/migrations/052_sweep_collection_safety.sql`
- `db/migrations/053_payment_reversal_integrity.sql`
- `db/migrations/054_collection_eligibility_lock.sql`
- `db/migrations/055_durable_financial_notices.sql`
- `db/migrations/056_financial_reconciliation.sql`
- `db/migrations/057_collection_notice_delivery.sql`
- `db/migrations/058_operations_intent_integrity.sql`
- `db/migrations/059_adjustment_notification_evidence.sql`
- `db/migrations/060_provider_reversal_review.sql`
- `db/migrations/061_business_policies.sql`
- `db/migrations/062_policy_enforcement_and_fee_terms.sql`
- `db/migrations/063_preserve_existing_commitments.sql`
- `db/migrations/064_admin_workflows.sql`
- `db/migrations/065_admin_attention_details.sql`
- `db/migrations/066_admin_support_review_queue.sql`
- `db/migrations/067_canonical_phone_identifiers.sql`
- `db/migrations/068_session_idle_and_mfa_throttle.sql`
- `db/migrations/069_shared_authentication_rate_limits.sql`
- `db/migrations/070_deemed_acceptance_evidence.sql`
- `db/migrations/071_audit_financial_integrity.sql`
- `db/migrations/072_repair_audit_legacy_state.sql`
- `db/migrations/073_audit_security_invariants.sql`
- `db/migrations/074_mfa_replay_and_rotation.sql`
- `db/migrations/075_document_upload_lifecycle.sql`
- `db/migrations/076_buyer_notice_acknowledgement.sql`
- `db/migrations/077_document_tenant_rls.sql`
- `db/migrations/078_runtime_role_idempotency.sql`
- `db/migrations/079_notice_acknowledgement_permissions.sql`
- `db/migrations/080_collected_payment_reversal_provenance.sql`
- `db/migrations/081_phase2_tenant_isolation.sql`
- `db/migrations/082_phase2_collection_tenant_isolation.sql`
- `db/migrations/083_phase2_buyer_evidence_guard.sql`
- `db/migrations/084_phase2_collection_worker_boundaries.sql`
- `db/migrations/085_phase2_provider_collection_identity.sql`
- `db/migrations/086_phase5_financial_monitoring.sql`
- `db/migrations/087_owner_super_admin_controls.sql`
- `db/migrations/088_settings_history_immutable.sql`
- `db/migrations/089_owner_lifecycle_guard.sql`
- `db/migrations/090_governance_fail_closed.sql`
- `db/migrations/091_retire_unread_platform_settings.sql`
- `db/migrations/092_public_payment_receipt.sql`
- `db/migrations/093_admin_notification_connectors.sql`
- `db/migrations/094_admin_runtime_connections.sql`
- `db/migrations/095_delivery_issue_blocks_deemed_acceptance.sql`
- `db/migrations/096_close_legacy_tenant_bypasses.sql`
- `db/migrations/097_collection_notice_versions.sql`
- `db/migrations/098_provider_webhook_claims.sql`
- `db/migrations/099_notification_send_identity.sql`
- `db/migrations/100_preserve_agreement_bytes.sql`
- `db/migrations/101_owner_website_content.sql`
- `db/migrations/102_relationship_consent_evidence.sql`
- `db/migrations/103_solo_owner_privacy_completion.sql`
- `db/migrations/104_versioned_legal_publications.sql`
- `db/migrations/105_buyer_supplier_directory.sql`
- `db/migrations/106_consent_relationship_scope.sql`
- `db/migrations/107_notification_intent_fingerprint.sql`
- `db/migrations/108_admin_document_scan_recovery.sql`
- `db/migrations/109_guide_and_contact_publication.sql`
- `db/migrations/110_notification_recipient_scope.sql`
- `db/migrations/111_team_invitation_lifecycle.sql`
- `db/migrations/112_system_acceptance_evidence.sql`
- `db/migrations/113_document_orphan_recovery.sql`
- `db/migrations/114_system_acceptance_admin_controls.sql`
- `db/migrations/115_atomic_domain_activity.sql`
- `db/migrations/116_system_acceptance_settings_access.sql`
- `db/migrations/117_customer_registration_recovery.sql`
- `db/migrations/118_notification_delivery_lookup.sql`
- `db/migrations/119_launch_financial_boundaries.sql`
- `db/migrations/120_admin_read_projections.sql`
