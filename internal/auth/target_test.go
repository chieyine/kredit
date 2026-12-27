package auth

import (
	"errors"
	"testing"
	"time"
)

func TestOTPVerificationCanBeBoundToInvitationTarget(t *testing.T) {
	store := NewStore("test-key")
	challenge, code, err := store.RequestOTP("buyer@example.test", "email", "buyer_invitation")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.VerifyOTPForTarget(challenge.ID, code, "device", "email", "other@example.test", "buyer_invitation"); err == nil {
		t.Fatal("mismatched OTP target should be rejected")
	}
	if _, _, _, err := store.VerifyOTPForTarget(challenge.ID, code, "device", "email", "buyer@example.test", "buyer_invitation"); err != nil {
		t.Fatal(err)
	}
}

func TestOneCallerCannotLockAnotherPersonOut(t *testing.T) {
	store := NewStore("test-key")
	now := time.Now().UTC()
	store.now = func() time.Time { return now }
	request := func(client string) error {
		now = now.Add(31 * time.Second)
		_, _, err := store.RequestOTPFrom(client, "victim@example.test", "email", PurposeLogin)
		return err
	}
	for i := 0; i < maxUnusedCodesPerClient; i++ {
		if err := request("attacker"); err != nil {
			t.Fatal(err)
		}
	}
	if err := request("attacker"); !errors.Is(err, ErrOTPTargetLimited) {
		t.Fatalf("one caller kept sending codes: %v", err)
	}
	if err := request("victim"); err != nil {
		t.Fatalf("the contact's owner was locked out: %v", err)
	}
	if _, _, err := store.RequestOTP("victim@example.test", "email", "anything"); err == nil {
		t.Fatal("an unknown purpose was accepted")
	}
}
