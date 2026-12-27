package buyers

import (
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"kredit/internal/identity"
)

const testKey = "buyers-test-secret-0123456789abcdef"

func TestSealedValuesCannotBeMoved(t *testing.T) {
	keys, err := newBuyerKeys(testKey)
	if err != nil {
		t.Fatal(err)
	}
	home := sealedPlace{"buyer_invitations", "target_ciphertext", "org-1", "row-1"}
	sealed, err := keys.encrypt(home, []byte("buyer@example.test"))
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := keys.decrypt(home, sealed); err != nil || string(plain) != "buyer@example.test" {
		t.Fatalf("own place: %q %v", plain, err)
	}
	for _, other := range []sealedPlace{
		{"buyer_invitations", "target_ciphertext", "org-1", "row-2"},
		{"buyer_invitations", "target_ciphertext", "org-2", "row-1"},
		{"buyer_invitations", "token_ciphertext", "org-1", "row-1"},
		{"distributor_import_batches", "target_ciphertext", "org-1", "row-1"},
	} {
		if _, err := keys.decrypt(other, sealed); err == nil {
			t.Fatalf("value opened in the wrong place: %+v", other)
		}
	}
}

func TestEarlierFormatsStillOpen(t *testing.T) {
	keys, _ := newBuyerKeys(testKey)
	v1 := sha256.Sum256([]byte("kredit/buyers/aes/v1:" + testKey))
	bare := sha256.Sum256([]byte(testKey))
	for name, item := range map[string]struct {
		key         []byte
		prefix, aad []byte
	}{"k1": {v1[:], sealPrefixV1, sealPrefixV1}, "bare": {bare[:], nil, nil}} {
		gcm, err := newGCM(item.key)
		if err != nil {
			t.Fatal(err)
		}
		nonce := make([]byte, gcm.NonceSize())
		stored := gcm.Seal(append(append([]byte(nil), item.prefix...), nonce...), nonce, []byte("old"), item.aad)
		if plain, err := keys.decrypt(sealedPlace{}, stored); err != nil || string(plain) != "old" {
			t.Fatalf("%s: %q %v", name, plain, err)
		}
	}
}

func TestKeysAreSeparatedAndRequired(t *testing.T) {
	keys, _ := newBuyerKeys(testKey)
	if string(keys.token) == string(keys.target) || string(keys.token) == string(keys.seal) || string(keys.target) == string(keys.seal) {
		t.Fatal("purposes share a key")
	}
	valid := CreateInvitationInput{Target: "buyer@example.test", TargetType: "email", LegalName: "Buyer Ltd", BusinessType: "limited_company", BusinessAddress: "Lagos", Industry: "retail"}
	for _, secret := range []string{"", "short"} {
		if _, err := newBuyerKeys(secret); !errors.Is(err, errBuyerKey) {
			t.Fatalf("%q accepted: %v", secret, err)
		}
		if _, err := NewStore(secret, identity.NewMockProvider()).CreateInvitation(t.Context(), "u", "o", valid); !errors.Is(err, errBuyerKey) {
			t.Fatalf("memory store ran without a secret: %v", err)
		}
		if _, err := NewPostgresStore(nil, secret, identity.NewMockProvider()).CreateInvitation(t.Context(), "u", "o", valid); !errors.Is(err, errBuyerKey) {
			t.Fatalf("durable store ran without a secret: %v", err)
		}
	}
}

func TestInvitationDetailsAreChecked(t *testing.T) {
	valid := CreateInvitationInput{Target: "buyer@example.test", TargetType: "email", LegalName: "Buyer Ltd", BusinessType: "limited_company", BusinessAddress: "Lagos", Industry: "retail"}
	if err := validateInvitationInput(valid); err != nil {
		t.Fatal(err)
	}
	long := make([]byte, 501)
	for i := range long {
		long[i] = 'a'
	}
	for name, change := range map[string]func(*CreateInvitationInput){
		"email":   func(i *CreateInvitationInput) { i.Target = "not-an-email" },
		"phone":   func(i *CreateInvitationInput) { i.TargetType, i.Target = "phone", "12345" },
		"type":    func(i *CreateInvitationInput) { i.BusinessType = "anything" },
		"length":  func(i *CreateInvitationInput) { i.LegalName = string(long) },
		"control": func(i *CreateInvitationInput) { i.TradingName = "a\x00b" },
	} {
		input := valid
		change(&input)
		if err := validateInvitationInput(input); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	phone := valid
	phone.TargetType, phone.Target = "phone", "+234 803 123 4567"
	if err := validateInvitationInput(phone); err != nil {
		t.Fatalf("spaced phone number refused: %v", err)
	}
}

func TestInvitationLookupsAreLimitedPerWindow(t *testing.T) {
	store := NewStore(testKey, identity.NewMockProvider())
	now := time.Now()
	store.now = func() time.Time { return now }
	result, err := store.CreateInvitation(t.Context(), "u", "o", CreateInvitationInput{Target: "buyer@example.test", TargetType: "email", LegalName: "Buyer Ltd", BusinessType: "limited_company", BusinessAddress: "Lagos", Industry: "retail"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range invitationLookupLimit {
		if i%2 == 0 {
			_, err = store.Preview(result.RawToken)
		} else {
			_, _, err = store.InvitationTarget(result.RawToken)
		}
		if err != nil {
			t.Fatalf("lookup %d: %v", i, err)
		}
	}
	if _, err = store.Preview(result.RawToken); !errors.Is(err, ErrLookupLimit) {
		t.Fatalf("preview over the limit: %v", err)
	}
	if _, _, err = store.InvitationTarget(result.RawToken); !errors.Is(err, ErrLookupLimit) {
		t.Fatalf("target over the limit: %v", err)
	}
	now = now.Add(invitationLookupWindow + time.Second)
	if _, err = store.Preview(result.RawToken); err != nil {
		t.Fatalf("a customer stayed locked out after the window: %v", err)
	}
}
