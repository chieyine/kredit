package onboarding

import (
	"errors"
	"strings"
	"testing"
	"time"

	"kredit/internal/legalpublication"
)

func TestReadinessIsDerivedAndProviderExpiryRevokesIt(t *testing.T) {
	s := NewStore()
	now := time.Date(2026, 8, 29, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	p, err := s.Ensure("org-1", "owner-1", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, summary, _ := s.Get("org-1"); summary.Ready || len(summary.Missing) != 8 {
		t.Fatalf("unexpected initial readiness: %#v", summary)
	}
	p, _, err = s.RecordContactVerified("org-1", "owner-1", "phone")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = s.UpdateRepresentative("org-1", "owner-1", RepresentativeInput{ExpectedVersion: p.Version, Name: "Ada Okafor", Title: "Director"})
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = s.SubmitKYB("org-1", "owner-1", "kyb-ref", p.Version)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = s.RecordKYBDecisionForReference("org-1", "provider", "kyb-ref", p.Version, "approved", "", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = s.UpdateSettlement("org-1", "owner-1", SettlementInput{ExpectedVersion: p.Version, Provider: "provider", ProviderReference: "destination-ref", BankName: "Bank", AccountName: "ABC Ltd", AccountLast4: "1234"})
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = s.RecordSettlementDecisionForReference("org-1", "provider", "destination-ref", p.Version, "verified", "")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = s.UpdateBilling("org-1", "owner-1", BillingInput{ExpectedVersion: p.Version, Method: "split_settlement", ProviderReference: "billing-ref", Cycle: "per_settlement"})
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = s.UpdateCreditPolicy("org-1", "owner-1", CreditPolicyInput{ExpectedVersion: p.Version, CreditLimitKobo: 500_000_000, PaymentDays: 30, GraceHours: 48})
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = s.AcceptConsents("org-1", "owner-1", p.Version, CurrentTermsVersion, CurrentPrivacyVersion)
	if err != nil {
		t.Fatal(err)
	}
	p, summary, err := s.SyncSecurity("org-1", "owner-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Ready || p.BillingState != "pending_verification" || len(summary.Missing) != 1 || summary.Missing[0].Code != "billing_configured" {
		t.Fatal("an unverified billing preference must not make a business ready")
	}
	// Supply verified billing as fixture evidence to exercise the separate
	// expiry transition. Saving preferences above must never create this state.
	s.profiles["org-1"].BillingState = "configured"
	if _, summary, err = s.Get("org-1"); err != nil || !summary.Ready {
		t.Fatal("complete evidence should satisfy readiness")
	}

	now = now.Add(2 * time.Hour)
	changed, err := s.Reconcile(now)
	if err != nil || len(changed) != 1 || changed[0].KYBState != "expired" || changed[0].ReadinessState != "expired" {
		t.Fatalf("expected durable expiry transition, got %#v", changed)
	}
}

func TestProviderStatesVersionConflictsAndRestrictedSettlementInput(t *testing.T) {
	s := NewStore()
	p, _ := s.Ensure("org", "owner", true, true)
	if _, _, err := s.UpdateRepresentative("org", "owner", RepresentativeInput{ExpectedVersion: p.Version + 1, Name: "Ada", Title: "Owner"}); err == nil || !strings.Contains(err.Error(), "version conflict") {
		t.Fatalf("expected optimistic conflict, got %v", err)
	}
	if _, _, err := s.UpdateSettlement("org", "owner", SettlementInput{ExpectedVersion: p.Version, Provider: "bank", ProviderReference: "ref", AccountLast4: "1234567890"}); err == nil {
		t.Fatal("full account number must not be accepted")
	}
	p, _, _ = s.SubmitKYB("org", "owner", "provider-ref", p.Version)
	p, summary, err := s.RecordKYBDecisionForReference("org", "provider", "provider-ref", p.Version, "rejected", "registration_mismatch", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if p.KYBState != "rejected" || summary.State != "rejected" || p.KYBReasonCode != "registration_mismatch" {
		t.Fatalf("rejection evidence missing: %#v %#v", p, summary)
	}
	p, _, err = s.SubmitKYB("org", "owner", "provider-ref-2", p.Version)
	if err != nil {
		t.Fatal(err)
	}
	if p.KYBState != "submitted" || p.KYBReasonCode != "" {
		t.Fatalf("resubmission did not reset review state: %#v", p)
	}
}

func TestKYBDecisionIsBoundToProviderReferenceAndVersion(t *testing.T) {
	s := NewStore()
	p, _ := s.Ensure("org", "owner", true, true)
	p, _, _ = s.SubmitKYB("org", "owner", "provider-ref-1", p.Version)
	staleVersion := p.Version
	p, _, _ = s.SubmitKYB("org", "owner", "provider-ref-2", p.Version)
	if _, _, err := s.RecordKYBDecisionForReference("org", "provider", "provider-ref-1", staleVersion, "approved", "", time.Now().UTC().Add(time.Hour)); err == nil {
		t.Fatal("stale provider result approved a replacement verification")
	}
	if _, _, err := s.RecordKYBDecisionForReference("org", "provider", "provider-ref-1", p.Version, "approved", "", time.Now().UTC().Add(time.Hour)); err == nil {
		t.Fatal("mismatched provider reference was accepted")
	}
	if _, _, err := s.RecordKYBDecisionForReference("org", "provider", "provider-ref-2", p.Version, "approved", "", time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatalf("current provider result rejected: %v", err)
	}
}

func TestFinanceMFAChangesPreserveOwnerVerification(t *testing.T) {
	s := NewStore()
	p, err := s.Ensure("org", "owner", true, false)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = s.SyncSecurity("org", "owner", true)
	if err != nil {
		t.Fatal(err)
	}
	original := p.OwnerMFAVerifiedAt
	for range 3 {
		p, _, err = s.SyncSecurity("org", "owner", true)
		if err != nil || p.OwnerMFAVerifiedAt.IsZero() || !p.OwnerMFAVerifiedAt.Equal(original) {
			t.Fatalf("owner MFA lost: %+v %v", p, err)
		}
	}
	p, _, err = s.SyncSecurity("org", "owner", false)
	if err != nil || !p.OwnerMFAVerifiedAt.IsZero() {
		t.Fatal("owner revocation was ignored")
	}
}

func TestLegalPublicationRequiresNewConsentWithoutRewritingEvidence(t *testing.T) {
	s := NewStore()
	p, err := s.Ensure("legal-org", "owner", true, true)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err = s.AcceptConsents(p.OrganizationID, "owner", p.Version, CurrentTermsVersion, CurrentPrivacyVersion)
	if err != nil {
		t.Fatal(err)
	}
	current := legalpublication.Versions{Terms: "legal-terms-v2", Privacy: CurrentPrivacyVersion}
	s.SetLegalReader(func() (legalpublication.Versions, error) { return current, nil })
	got, summary, err := s.Get(p.OrganizationID)
	if err != nil {
		t.Fatal(err)
	}
	if got.TermsVersion != CurrentTermsVersion || summary.CurrentTermsVersion != current.Terms {
		t.Fatal("publication rewrote consent evidence or hid the new version")
	}
	if _, _, err = s.AcceptConsents(p.OrganizationID, "owner", p.Version, CurrentTermsVersion, CurrentPrivacyVersion); err == nil {
		t.Fatal("outdated consent accepted")
	}
	if _, _, err = s.AcceptConsents(p.OrganizationID, "owner", p.Version, current.Terms, current.Privacy); err != nil {
		t.Fatal(err)
	}
	s.SetLegalReader(func() (legalpublication.Versions, error) {
		return legalpublication.Versions{}, errors.New("unavailable")
	})
	if _, _, err := s.Get(p.OrganizationID); err == nil {
		t.Fatal("unavailable publication silently fell back")
	}
}

func TestDecisionsNeedATargetAndAnEndDate(t *testing.T) {
	s := NewStore()
	now := time.Date(2026, 8, 29, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	p, _ := s.Ensure("org", "owner", true, true)
	p, _, _ = s.SubmitKYB("org", "owner", "kyb-ref", p.Version)
	for name, attempt := range map[string]struct {
		reference string
		version   int64
		expires   time.Time
	}{"no reference": {"", p.Version, now.Add(time.Hour)}, "no version": {"kyb-ref", 0, now.Add(time.Hour)}, "no end date": {"kyb-ref", p.Version, time.Time{}}, "past end date": {"kyb-ref", p.Version, now}} {
		if _, _, err := s.RecordKYBDecisionForReference("org", "provider", attempt.reference, attempt.version, "approved", "", attempt.expires); err == nil {
			t.Fatalf("%s: approval was accepted", name)
		}
	}
	p, _, err := s.RecordKYBDecisionForReference("org", "provider", "kyb-ref", p.Version, "rejected", "mismatch", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.UpdateSettlement("org", "owner", SettlementInput{ExpectedVersion: p.Version, Provider: "bank", ProviderReference: "ref", AccountLast4: "1234"}); err != nil {
		t.Fatal(err)
	}
	changed, err := s.Reconcile(now.Add(73 * time.Hour))
	if err != nil || len(changed) != 1 || changed[0].SettlementState != "expired" || changed[0].ReadinessState != "rejected" {
		t.Fatalf("stale bank check: %#v %v", changed, err)
	}
}
