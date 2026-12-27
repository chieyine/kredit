package buyers

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

// minimumKeyBytes is the shortest secret the stores accept. There is no
// built-in fallback: a missing secret must stop invitations, not protect them
// with a value anyone can read in this repository.
const minimumKeyBytes = 32

var errBuyerKey = errors.New("customer invitation protection is not configured")

// buyerKeys holds one key per purpose, so an invitation-link fingerprint can
// never double as an encryption key or as a contact fingerprint.
type buyerKeys struct {
	token, target, seal []byte
	// legacy opens records and links written before the keys were separated.
	legacy []byte
}

func newBuyerKeys(secret string) (buyerKeys, error) {
	if len(secret) < minimumKeyBytes {
		return buyerKeys{}, errBuyerKey
	}
	keys := buyerKeys{legacy: []byte(secret)}
	for _, item := range []struct {
		purpose string
		into    *[]byte
	}{{"token", &keys.token}, {"target", &keys.target}, {"seal", &keys.seal}} {
		derived, err := hkdf.Key(sha256.New, []byte(secret), nil, "kredit/buyers/"+item.purpose+"/v2", 32)
		if err != nil {
			return buyerKeys{}, err
		}
		*item.into = derived
	}
	return keys, nil
}

func keyedHash(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return mac.Sum(nil)
}

func (k buyerKeys) hashToken(token string) []byte { return keyedHash(k.token, token) }

// legacyTokenHash finds links sent before the keys were separated. Links last
// seven days, so this stops mattering a week after release.
func (k buyerKeys) legacyTokenHash(token string) []byte { return keyedHash(k.legacy, token) }

func (k buyerKeys) hashTarget(kind, value string) []byte {
	return keyedHash(k.target, kind+":"+normalizeTarget(value))
}

// sealedPlace names exactly where an encrypted value belongs. It is
// authenticated with the value, so moving a value to another row, column or
// business makes it unreadable.
type sealedPlace struct{ table, column, organizationID, rowID string }

func (p sealedPlace) bytes() []byte {
	return []byte("app." + p.table + ":" + p.column + ":" + p.organizationID + ":" + p.rowID)
}

var (
	sealPrefixV1 = []byte("k1:buyers:")
	sealPrefixV2 = []byte("k2:buyers:")
)

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (k buyerKeys) encrypt(place sealedPlace, value []byte) ([]byte, error) {
	if len(k.seal) == 0 {
		return nil, errBuyerKey
	}
	gcm, err := newGCM(k.seal)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(append(bytes.Clone(sealPrefixV2), nonce...), nonce, value, place.bytes()), nil
}

func (k buyerKeys) decrypt(place sealedPlace, value []byte) ([]byte, error) {
	if len(k.seal) == 0 {
		return nil, errBuyerKey
	}
	key, aad, payload := k.seal, place.bytes(), value
	switch {
	case bytes.HasPrefix(value, sealPrefixV2):
		payload = value[len(sealPrefixV2):]
	case bytes.HasPrefix(value, sealPrefixV1):
		derived := sha256.Sum256(append([]byte("kredit/buyers/aes/v1:"), k.legacy...))
		key, aad, payload = derived[:], sealPrefixV1, value[len(sealPrefixV1):]
	default:
		derived := sha256.Sum256(k.legacy)
		key, aad = derived[:], nil
	}
	gcm, err := newGCM(key)
	if err != nil || len(payload) < gcm.NonceSize() {
		return nil, errors.New("invalid ciphertext")
	}
	return gcm.Open(nil, payload[:gcm.NonceSize()], payload[gcm.NonceSize():], aad)
}
