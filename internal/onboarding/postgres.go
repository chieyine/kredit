package onboarding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"kredit/internal/access"
	"kredit/internal/notifications"
	"strings"
	"time"

	"kredit/internal/identifier"
	"kredit/internal/identity"
	"kredit/internal/legalpublication"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresStore struct {
	legalReader legalpublication.Reader
	pool        *pgxpool.Pool
	now         func() time.Time
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool, now: func() time.Time { return time.Now().UTC() }}
}

const profileSelect = `SELECT organization_id::text, version, authorized_representative_name, authorized_representative_title,
 COALESCE(owner_email_verified_at,'0001-01-01'::timestamptz), COALESCE(owner_phone_verified_at,'0001-01-01'::timestamptz),
 kyb_state, COALESCE(kyb_provider_reference,''), COALESCE(kyb_reason_code,''), COALESCE(kyb_submitted_at,'0001-01-01'::timestamptz), COALESCE(kyb_decided_at,'0001-01-01'::timestamptz), COALESCE(kyb_expires_at,'0001-01-01'::timestamptz),
 settlement_state, COALESCE(settlement_provider,''), COALESCE(settlement_provider_reference,''), COALESCE(settlement_bank_name,''), COALESCE(settlement_account_name,''), COALESCE(settlement_account_last4,''), COALESCE(settlement_reason_code,''), COALESCE(settlement_changed_at,'0001-01-01'::timestamptz),
 billing_state, COALESCE(billing_method,''), COALESCE(billing_provider_reference,''), COALESCE(billing_cycle,''), COALESCE(billing_changed_at,'0001-01-01'::timestamptz),
 COALESCE(default_credit_limit_kobo,0), COALESCE(default_payment_days,0), COALESCE(default_grace_hours,0), COALESCE(default_credit_policy_updated_at,'0001-01-01'::timestamptz),
 COALESCE(terms_version,''), COALESCE(terms_accepted_at,'0001-01-01'::timestamptz), COALESCE(privacy_version,''), COALESCE(privacy_accepted_at,'0001-01-01'::timestamptz),
 COALESCE(owner_mfa_verified_at,'0001-01-01'::timestamptz), readiness_state, readiness_changed_at, created_at, updated_at
 FROM app.supplier_onboarding_profiles WHERE organization_id=$1`

func scanProfile(row pgx.Row) (Profile, error) {
	var p Profile
	err := row.Scan(&p.OrganizationID, &p.Version, &p.AuthorizedRepresentativeName, &p.AuthorizedRepresentativeTitle, &p.OwnerEmailVerifiedAt, &p.OwnerPhoneVerifiedAt, &p.KYBState, &p.KYBProviderReference, &p.KYBReasonCode, &p.KYBSubmittedAt, &p.KYBDecidedAt, &p.KYBExpiresAt, &p.SettlementState, &p.SettlementProvider, &p.SettlementProviderReference, &p.SettlementBankName, &p.SettlementAccountName, &p.SettlementAccountLast4, &p.SettlementReasonCode, &p.SettlementChangedAt, &p.BillingState, &p.BillingMethod, &p.BillingProviderReference, &p.BillingCycle, &p.BillingChangedAt, &p.DefaultCreditLimitKobo, &p.DefaultPaymentDays, &p.DefaultGraceHours, &p.DefaultCreditPolicyUpdatedAt, &p.TermsVersion, &p.TermsAcceptedAt, &p.PrivacyVersion, &p.PrivacyAcceptedAt, &p.OwnerMFAVerifiedAt, &p.ReadinessState, &p.ReadinessChangedAt, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

func (s *PostgresStore) begin(org string) (pgx.Tx, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("onboarding database is not configured")
	}
	tx, err := s.pool.Begin(context.Background())
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(context.Background(), `SELECT set_config('app.current_organization_id',$1,true)`, org); err != nil {
		_ = tx.Rollback(context.Background())
		return nil, err
	}
	return tx, nil
}

func (s *PostgresStore) Ensure(org, actor string, email, phone bool) (Profile, error) {
	if s == nil || s.pool == nil {
		return Profile{}, errors.New("onboarding database is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Profile{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_organization_id',$1,true)`, org); err != nil {
		return Profile{}, err
	}
	p, err := EnsureProfileTx(ctx, tx, org, actor, email, phone, s.now())
	if err != nil {
		return Profile{}, err
	}
	return p, tx.Commit(ctx)
}

// EnsureProfileTx creates the initial profile and immutable revision inside the
// caller's organization transaction. The caller must establish tenant context.
func EnsureProfileTx(ctx context.Context, tx pgx.Tx, org, actor string, email, phone bool, now time.Time) (Profile, error) {
	var actorUUID any
	if parsed, parseErr := uuid.Parse(actor); parseErr == nil {
		actorUUID = parsed
	}
	_, err := tx.Exec(ctx, `
		WITH inserted AS (
			INSERT INTO app.supplier_onboarding_profiles (organization_id,owner_email_verified_at,owner_phone_verified_at)
			VALUES ($1,$2,$3) ON CONFLICT (organization_id) DO NOTHING RETURNING *
		)
		INSERT INTO app.supplier_onboarding_revisions
			(id,organization_id,profile_version,change_type,actor_user_id,actor_reference,snapshot)
		SELECT pg_catalog.gen_random_uuid(),organization_id,version,'profile.created',$4,$5,to_jsonb(inserted)
		FROM inserted`, org, timeOrNil(email, now), timeOrNil(phone, now), actorUUID, actor)
	if err != nil {
		return Profile{}, fmt.Errorf("ensure onboarding profile: %w", err)
	}
	p, err := scanProfile(tx.QueryRow(ctx, profileSelect, org))
	if err != nil {
		return Profile{}, err
	}
	return p, nil
}

func timeOrNil(ok bool, t time.Time) any {
	if ok {
		return t
	}
	return nil
}

func (s *PostgresStore) Get(org string) (Profile, Summary, error) {
	if s == nil {
		return Profile{}, Summary{}, errors.New("onboarding unavailable")
	}
	versions, err := legalpublication.Resolve(s.legalReader)
	if err != nil {
		return Profile{}, Summary{}, err
	}
	tx, err := s.begin(org)
	if err != nil {
		return Profile{}, Summary{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	p, err := scanProfile(tx.QueryRow(context.Background(), profileSelect, org))
	if errors.Is(err, pgx.ErrNoRows) {
		return Profile{}, Summary{}, errors.New("onboarding profile not found")
	}
	if err != nil {
		return Profile{}, Summary{}, err
	}
	if err := tx.Commit(context.Background()); err != nil {
		return Profile{}, Summary{}, err
	}
	return p, summarize(p, s.now(), versions), nil
}

type memoryMutation func(*Store) (Profile, Summary, error)

func (s *PostgresStore) apply(org, actor, change string, fn memoryMutation, hooks ...func(pgx.Tx) error) (Profile, Summary, error) {
	versions, err := legalpublication.Resolve(s.legalReader)
	if err != nil {
		return Profile{}, Summary{}, err
	}
	tx, err := s.begin(org)
	if err != nil {
		return Profile{}, Summary{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if change == "billing.approved" || change == "settlement.decision" {
		if err := access.LockPlatformAuthority(context.Background(), tx, actor, access.PermissionPlatformSettings); err != nil {
			return Profile{}, Summary{}, err
		}
	}
	p, err := scanProfile(tx.QueryRow(context.Background(), profileSelect+` FOR UPDATE`, org))
	if errors.Is(err, pgx.ErrNoRows) {
		return Profile{}, Summary{}, errors.New("onboarding profile not found")
	}
	if err != nil {
		return Profile{}, Summary{}, err
	}
	previousVersion := p.Version
	mem := NewStore()
	mem.legalReader = func() (legalpublication.Versions, error) { return versions, nil }
	mem.now = s.now
	mem.profiles[org] = &p
	next, summary, err := fn(mem)
	if err != nil {
		return Profile{}, Summary{}, err
	}
	if next.Version == previousVersion {
		return next, summary, tx.Commit(context.Background())
	}
	snapshot, err := json.Marshal(next)
	if err != nil {
		return Profile{}, Summary{}, err
	}
	var actorUUID any
	if parsed, parseErr := uuid.Parse(actor); parseErr == nil {
		actorUUID = parsed
	}
	_, err = tx.Exec(context.Background(), `UPDATE app.supplier_onboarding_profiles SET version=$2,authorized_representative_name=$3,authorized_representative_title=$4,owner_email_verified_at=$5,owner_phone_verified_at=$6,kyb_state=$7,kyb_provider_reference=NULLIF($8,''),kyb_reason_code=NULLIF($9,''),kyb_submitted_at=$10,kyb_decided_at=$11,kyb_expires_at=$12,settlement_state=$13,settlement_provider=NULLIF($14,''),settlement_provider_reference=NULLIF($15,''),settlement_bank_name=NULLIF($16,''),settlement_account_name=NULLIF($17,''),settlement_account_last4=NULLIF($18,''),settlement_reason_code=NULLIF($19,''),settlement_changed_at=$20,billing_state=$21,billing_method=NULLIF($22,''),billing_provider_reference=NULLIF($23,''),billing_cycle=NULLIF($24,''),billing_changed_at=$25,default_credit_limit_kobo=NULLIF($26,0),default_payment_days=NULLIF($27,0),default_grace_hours=$28,default_credit_policy_updated_at=$29,terms_version=NULLIF($30,''),terms_accepted_at=$31,terms_accepted_by=CASE WHEN $40='consents.accepted' THEN $32::uuid ELSE terms_accepted_by END,privacy_version=NULLIF($33,''),privacy_accepted_at=$34,privacy_accepted_by=CASE WHEN $40='consents.accepted' THEN $32::uuid ELSE privacy_accepted_by END,owner_mfa_verified_at=$35,readiness_state=$36,readiness_changed_at=$37,updated_at=$38 WHERE organization_id=$1 AND version=$39`, org, next.Version, next.AuthorizedRepresentativeName, next.AuthorizedRepresentativeTitle, nilTime(next.OwnerEmailVerifiedAt), nilTime(next.OwnerPhoneVerifiedAt), next.KYBState, next.KYBProviderReference, next.KYBReasonCode, nilTime(next.KYBSubmittedAt), nilTime(next.KYBDecidedAt), nilTime(next.KYBExpiresAt), next.SettlementState, next.SettlementProvider, next.SettlementProviderReference, next.SettlementBankName, next.SettlementAccountName, next.SettlementAccountLast4, next.SettlementReasonCode, nilTime(next.SettlementChangedAt), next.BillingState, next.BillingMethod, next.BillingProviderReference, next.BillingCycle, nilTime(next.BillingChangedAt), next.DefaultCreditLimitKobo, next.DefaultPaymentDays, next.DefaultGraceHours, nilTime(next.DefaultCreditPolicyUpdatedAt), next.TermsVersion, nilTime(next.TermsAcceptedAt), actorUUID, next.PrivacyVersion, nilTime(next.PrivacyAcceptedAt), nilTime(next.OwnerMFAVerifiedAt), next.ReadinessState, next.ReadinessChangedAt, next.UpdatedAt, previousVersion, change)
	if err != nil {
		return Profile{}, Summary{}, fmt.Errorf("save onboarding profile: %w", err)
	}
	_, err = tx.Exec(context.Background(), `INSERT INTO app.supplier_onboarding_revisions(id,organization_id,profile_version,change_type,actor_user_id,actor_reference,snapshot) VALUES($1,$2,$3,$4,$5,$6,$7)`, identifier.New(), org, next.Version, change, actorUUID, actor, snapshot)
	if err != nil {
		return Profile{}, Summary{}, fmt.Errorf("record onboarding revision: %w", err)
	}

	if strings.HasPrefix(change, "settlement.") || strings.HasPrefix(change, "billing.") {
		eventID := "onboarding-sensitive:" + org + ":" + fmt.Sprint(next.Version)
		notice := notifications.Event{ID: eventID, Type: "SupplierSensitiveSettingChanged", OrganizationID: org, Priority: notifications.PriorityCritical, Reference: change, NextAction: "Review the change in business settings.", SecurePath: "/workspace/onboarding"}
		payload, marshalErr := json.Marshal(map[string]any{"notification": notice})
		if marshalErr != nil {
			return Profile{}, Summary{}, marshalErr
		}
		if _, err = tx.Exec(context.Background(), `INSERT INTO app.outbox_events(aggregate_type,aggregate_id,event_type,payload,idempotency_key) VALUES('supplier_onboarding',$1,'notification.requested',$2::jsonb,$3) ON CONFLICT(idempotency_key) DO NOTHING`, org, payload, eventID); err != nil {
			return Profile{}, Summary{}, fmt.Errorf("queue bank or billing change notice: %w", err)
		}
	}
	for _, hook := range hooks {
		if err := hook(tx); err != nil {
			return Profile{}, Summary{}, err
		}
	}
	if err = tx.Commit(context.Background()); err != nil {
		return Profile{}, Summary{}, err
	}
	return next, summary, nil
}
func nilTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

func (s *PostgresStore) UpdateRepresentative(o, a string, i RepresentativeInput) (Profile, Summary, error) {
	return s.apply(o, a, "representative.updated", func(m *Store) (Profile, Summary, error) { return m.UpdateRepresentative(o, a, i) })
}
func (s *PostgresStore) RecordContactVerified(o, a, c string) (Profile, Summary, error) {
	return s.apply(o, a, "contact.verified", func(m *Store) (Profile, Summary, error) { return m.RecordContactVerified(o, a, c) })
}
func (s *PostgresStore) SubmitKYB(o, a, r string, v int64) (Profile, Summary, error) {
	return s.apply(o, a, "kyb.submitted", func(m *Store) (Profile, Summary, error) { return m.SubmitKYB(o, a, r, v) })
}
func (s *PostgresStore) RecordKYBDecision(o, a, st, reason string, e time.Time) (Profile, Summary, error) {
	return s.apply(o, a, "kyb.decision", func(m *Store) (Profile, Summary, error) { return m.RecordKYBDecision(o, a, st, reason, e) })
}
func (s *PostgresStore) RecordKYBDecisionForReference(o, a, ref string, version int64, st, reason string, e time.Time) (Profile, Summary, error) {
	return s.apply(o, a, "kyb.decision", func(m *Store) (Profile, Summary, error) {
		return m.RecordKYBDecisionForReference(o, a, ref, version, st, reason, e)
	})
}
func (s *PostgresStore) UpdateSettlement(o, a string, i SettlementInput) (Profile, Summary, error) {
	return s.apply(o, a, "settlement.updated", func(m *Store) (Profile, Summary, error) { return m.UpdateSettlement(o, a, i) })
}
func (s *PostgresStore) RecordSettlementDecision(o, a, st, reason string) (Profile, Summary, error) {
	return s.apply(o, a, "settlement.decision", func(m *Store) (Profile, Summary, error) { return m.RecordSettlementDecision(o, a, st, reason) })
}
func (s *PostgresStore) UpdateBilling(o, a string, i BillingInput) (Profile, Summary, error) {
	return s.apply(o, a, "billing.updated", func(m *Store) (Profile, Summary, error) { return m.UpdateBilling(o, a, i) })
}
func (s *PostgresStore) UpdateCreditPolicy(o, a string, i CreditPolicyInput) (Profile, Summary, error) {
	return s.apply(o, a, "credit_policy.updated", func(m *Store) (Profile, Summary, error) { return m.UpdateCreditPolicy(o, a, i) })
}
func (s *PostgresStore) AcceptConsents(o, a string, v int64, t, p string) (Profile, Summary, error) {
	return s.apply(o, a, "consents.accepted", func(m *Store) (Profile, Summary, error) { return m.AcceptConsents(o, a, v, t, p) })
}
func (s *PostgresStore) SyncSecurity(o, a string, owner bool) (Profile, Summary, error) {
	current, summary, err := s.Get(o)
	if err != nil {
		return Profile{}, Summary{}, err
	}
	if (!current.OwnerMFAVerifiedAt.IsZero()) == owner {
		return current, summary, nil
	}
	return s.apply(o, a, "security.synced", func(m *Store) (Profile, Summary, error) { return m.SyncSecurity(o, a, owner) })
}
func (s *PostgresStore) Reconcile(now time.Time) []Profile {
	if s == nil || s.pool == nil {
		return nil
	}
	rows, err := s.pool.Query(context.Background(), `SELECT organization_id::text FROM app.reconcile_supplier_onboarding($1)`, now)
	if err != nil {
		return nil
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil
		}
		ids = append(ids, id)
	}
	rows.Close()
	if rows.Err() != nil {
		return nil
	}
	var result []Profile
	for _, id := range ids {
		profile, _, err := s.Get(id)
		if err != nil {
			return nil
		}
		result = append(result, profile)
	}
	return result
}

// SetLegalReader is configured before the store begins serving requests.
func (s *PostgresStore) SetLegalReader(reader legalpublication.Reader) { s.legalReader = reader }

func (s *PostgresStore) RecordSettlementDecisionForReference(o, a, ref string, v int64, st, reason string) (Profile, Summary, error) {
	return s.apply(o, a, "settlement.decision", func(m *Store) (Profile, Summary, error) {
		return m.RecordSettlementDecisionForReference(o, a, ref, v, st, reason)
	})
}

// ApproveSettlement checks the bank evidence and the seller's verification in the
// transaction that records the approval, under the reviewer's locked authority.
func (s *PostgresStore) ApproveSettlement(org, actor, ref string, version int64, evidence SettlementEvidence, reason string) (Profile, Summary, error) {
	return s.apply(org, actor, "settlement.decision", func(m *Store) (Profile, Summary, error) {
		return m.RecordSettlementDecisionForReference(org, actor, ref, version, "verified", reason)
	}, func(tx pgx.Tx) error {
		ctx := context.Background()
		var businessType, kybState, kybReason, representative, provider, accountName, last4 string
		var expires *time.Time
		err := tx.QueryRow(ctx, `SELECT o.business_type,p.kyb_state,COALESCE(p.kyb_reason_code,''),p.kyb_expires_at,COALESCE(p.authorized_representative_name,''),COALESCE(p.settlement_provider,''),COALESCE(p.settlement_account_name,''),COALESCE(p.settlement_account_last4,'') FROM app.supplier_onboarding_profiles p JOIN app.organizations o ON o.id=p.organization_id WHERE p.organization_id=$1::uuid`, org).Scan(&businessType, &kybState, &kybReason, &expires, &representative, &provider, &accountName, &last4)
		if err != nil {
			return err
		}
		if kybState != "approved" || expires != nil && !expires.After(s.now()) {
			return ErrSettlementIdentity
		}
		// An unregistered trader is paid into their own personal account, so the
		// owner's current identity check has to cover its name.
		if businessType == "unregistered_business" && (kybReason != "owner_identity_approved" || expires == nil || !identity.NamesMatch(representative, accountName)) {
			return ErrSettlementIdentity
		}
		var found bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.settlement_registrations WHERE organization_id=$1::uuid AND provider=$2 AND connection_identity=$3 AND state='REGISTERED' AND result->>'provider_reference'=$4 AND result->>'account_name'=$5 AND account_last4=$6)`, org, evidence.Provider, evidence.ConnectionIdentity, ref, accountName, last4).Scan(&found); err != nil {
			return err
		}
		if !found || provider != evidence.Provider {
			return ErrSettlementEvidence
		}
		return nil
	})
}

func (s *PostgresStore) ApproveInvoiceBilling(org, actor, ref string, version int64, instructions string) (Profile, Summary, error) {
	return s.apply(org, actor, "billing.approved", func(m *Store) (Profile, Summary, error) {
		return m.ApproveInvoiceBilling(org, actor, ref, version, instructions)
	}, func(tx pgx.Tx) error {
		var owner bool
		if err := tx.QueryRow(context.Background(), `SELECT app.has_admin_role($1::uuid,ARRAY['platform_owner'])`, actor).Scan(&owner); err != nil {
			return err
		}
		if !owner {
			return fmt.Errorf("super-admin authority required")
		}
		_, err := tx.Exec(context.Background(), `INSERT INTO app.invoice_billing_approvals(organization_id,billing_reference,payment_instructions,approved_by) VALUES($1::uuid,$2,$3,$4::uuid) ON CONFLICT(organization_id) DO UPDATE SET billing_reference=EXCLUDED.billing_reference,payment_instructions=EXCLUDED.payment_instructions,approved_by=EXCLUDED.approved_by,approved_at=now()`, org, ref, strings.TrimSpace(instructions), actor)
		return err
	})
}
