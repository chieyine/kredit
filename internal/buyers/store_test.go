package buyers

import (
	"context"
	"testing"

	"kredit/internal/identity"
)

func TestBuyerInvitationIsSingleUseAndCreatesVerifiedPortal(t *testing.T) {
	store := NewStore(testKey, identity.NewMockProvider())
	result, err := store.CreateInvitation(context.Background(), "sales-user", "supplier-org", CreateInvitationInput{Target: "buyer@example.test", TargetType: "email", LegalName: "Royal Pharmacy Ltd", BusinessType: "limited_company", BusinessAddress: "Lagos", Industry: "pharmacy"})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := store.Preview(result.RawToken)
	if err != nil {
		t.Fatal(err)
	}
	if preview.ProposedLegalName != "Royal Pharmacy Ltd" || preview.Status != "pending" {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	if _, target, err := store.InvitationTarget(result.RawToken); err != nil || target != "buyer@example.test" {
		t.Fatalf("unexpected invitation target: %q, %v", target, err)
	}
	acceptInput := AcceptInput{
		FullName:              "Buyer Representative",
		ConsentsAccepted:      true,
		TermsVersion:          "terms-v1",
		PrivacyVersion:        "privacy-v1",
		IdentityNoticeVersion: IdentityNoticeVersion,
	}
	portal, err := store.Accept(context.Background(), result.RawToken, "buyer-user", acceptInput)
	if err != nil {
		t.Fatal(err)
	}
	portal, err = store.RefreshVerification(context.Background(), "buyer-user")
	if err != nil {
		t.Fatal(err)
	}
	if portal.Person.Status != "verified" || portal.Business.Status != "verified" || portal.Representative.AuthorityStatus != "verified" {
		t.Fatalf("unexpected portal verification state: %+v", portal)
	}
	if len(portal.VerificationCases) != 3 || len(portal.Consents) != 3 {
		t.Fatalf("expected identity cases and consents: cases=%d consents=%d", len(portal.VerificationCases), len(portal.Consents))
	}
	if _, err := store.Accept(context.Background(), result.RawToken, "other-user", AcceptInput{
		FullName:              "Replay",
		ConsentsAccepted:      true,
		TermsVersion:          "terms-v1",
		PrivacyVersion:        "privacy-v1",
		IdentityNoticeVersion: IdentityNoticeVersion,
	}); err == nil {
		t.Fatal("accepted invitation must not be reusable")
	}
}

func TestSecondSupplierInvitationReusesVerifiedIdentity(t *testing.T) {
	s := NewStore(testKey, identity.NewMockProvider())
	var first Portal
	for _, supplier := range []string{"supplier-a", "supplier-b"} {
		invite, err := s.CreateInvitation(context.Background(), "owner", supplier, CreateInvitationInput{Target: "buyer@example.test", TargetType: "email", LegalName: "Buyer Ltd", BusinessType: "limited_company", BusinessAddress: "Lagos", Industry: "retail"})
		if err != nil {
			t.Fatal(err)
		}
		portal, err := s.Accept(context.Background(), invite.RawToken, "buyer", AcceptInput{
			FullName:              "Buyer Name",
			ConsentsAccepted:      true,
			TermsVersion:          "terms-v1",
			PrivacyVersion:        "privacy-v1",
			IdentityNoticeVersion: IdentityNoticeVersion,
		})
		if err != nil {
			t.Fatal(err)
		}
		if first.Person.ID == "" {
			first = portal
		} else if portal.Person.ID != first.Person.ID || portal.Business.ID != first.Business.ID || portal.Representative.ID != first.Representative.ID {
			t.Fatal("second supplier created another identity")
		}
		if _, err = s.Accept(context.Background(), invite.RawToken, "buyer", AcceptInput{
			FullName:              "Buyer Name",
			ConsentsAccepted:      true,
			TermsVersion:          "terms-v1",
			PrivacyVersion:        "privacy-v1",
			IdentityNoticeVersion: IdentityNoticeVersion,
		}); err == nil {
			t.Fatal("invitation replay accepted")
		}
	}
}
