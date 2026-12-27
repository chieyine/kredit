package auth

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"testing"
)

func TestPostgresStoreEncryptsRecoverableTargets(t *testing.T) {
	store := NewPostgresStore(nil, "test-key")
	plaintext := []byte("owner@example.test")
	ciphertext, err := store.encrypt("row-1", plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(ciphertext, plaintext) {
		t.Fatal("ciphertext must not contain the plaintext target")
	}
	decoded, err := store.decrypt("row-1", ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decoded, plaintext) {
		t.Fatalf("decrypted target mismatch: got %q", decoded)
	}
	if _, err := store.decrypt("row-1", ciphertext[:len(ciphertext)-1]); err == nil {
		t.Fatal("truncated ciphertext should fail authentication")
	}
}

func TestPostgresStoreImplementsService(t *testing.T) {
	var _ Service = NewPostgresStore(nil, "test-key")
}

func TestSealedValuesOpenOnlyInTheirOwnRow(t *testing.T) {
	store := NewPostgresStore(nil, "test-key")
	sealed, err := store.encrypt(mfaPlace("person-a"), []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.decrypt(mfaPlace("person-b"), sealed); err == nil {
		t.Fatal("a secret copied to another person's row opened")
	}
	// Secrets saved before values were bound to a row must stay readable.
	block, _ := aes.NewCipher(store.encryptionKey)
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	old := append(append([]byte(nil), authCipherPrefix...), gcm.Seal(nonce, nonce, []byte("secret"), authCipherPrefix)...)
	oldest := gcm.Seal(nonce, nonce, []byte("secret"), nil)
	for _, saved := range [][]byte{old, oldest} {
		if got, err := store.decrypt(mfaPlace("person-a"), saved); err != nil || string(got) != "secret" {
			t.Fatalf("earlier saved secret is unreadable: %q %v", got, err)
		}
	}
}

func TestPostgresStoreRefusesMissingKeys(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a store without a field encryption key was created")
		}
	}()
	NewPostgresStoreWithKeys(nil, "a", "b", "")
}
