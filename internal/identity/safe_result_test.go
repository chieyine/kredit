package identity

import (
	"errors"
	"fmt"
	"testing"
)

func TestVerificationFactsDiscardRawIdentityAndInvalidStatus(t *testing.T) {
	result := SafeVerificationResult(map[string]string{
		"bvn": "12345678901", "account_number": "0123456789", "nin": "12345678901",
		"bvn_status": "verified", "nin_status": "pending", "cac_status": "verified",
		"directors_status": "review", "shareholders_status": "verified", "bank_account_status": "verified",
		"credit_history_status": "12345678901", "verified_name": "12345678901", "verified_role": "Director",
	})
	if len(result) != 7 || result["bvn_status"] != "verified" || result["nin_status"] != "pending" {
		t.Fatalf("unexpected safe facts: %#v", result)
	}
	for _, key := range []string{"bvn", "account_number", "nin", "credit_history_status", "verified_name"} {
		if _, ok := result[key]; ok {
			t.Fatalf("unsafe field retained: %s", key)
		}
	}
}

func TestOnlyADefiniteProviderAnswerReopensACheck(t *testing.T) {
	for status, want := range map[int]bool{400: true, 404: true, 422: true, 401: false, 409: false, 429: false, 500: false, 504: false} {
		if refused(fmt.Errorf("lookup: %w", providerStatus(status))) != want {
			t.Errorf("status %d", status)
		}
	}
	if refused(errors.New("connection reset")) {
		t.Error("a lost connection was treated as an answer")
	}
}
