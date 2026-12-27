package idempotency

import (
	"context"
	"testing"
	"time"
)

func TestMemoryStoreRejectsKeyReuseWithDifferentRequest(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	if _, hit, err := store.Reserve(ctx, "payments", "key-1", "hash-1"); err != nil || hit {
		t.Fatalf("first reserve = hit=%v err=%v", hit, err)
	}
	if _, _, err := store.Reserve(ctx, "payments", "key-1", "hash-2"); err == nil {
		t.Fatal("expected request hash mismatch")
	}
}

func TestMemoryStoreValidatesCompletionAndReplaysExactResponse(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	if err := store.Complete(ctx, "payments", "missing", 200, []byte(`{}`)); err == nil {
		t.Fatal("expected a missing reservation error")
	}
	if _, _, err := store.Reserve(ctx, "payments", "key-1", "hash-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.Complete(ctx, "payments", "key-1", 0, []byte(`{}`)); err == nil {
		t.Fatal("expected an invalid response status error")
	}
	body := []byte(`{"payment_id":"pay-1"}`)
	if err := store.Complete(ctx, "payments", "key-1", 201, body); err != nil {
		t.Fatal(err)
	}
	record, existing, err := store.Reserve(ctx, "payments", "key-1", "hash-1")
	if err != nil || !existing || record.Status != 201 || string(record.ResponseBody) != string(body) || record.CompletedAt.IsZero() {
		t.Fatalf("unexpected replay: existing=%v record=%+v err=%v", existing, record, err)
	}
}

func TestUnfinishedReservationDoesNotExpireIntoAnotherMutation(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()
	_, _, _ = s.Reserve(ctx, "payment", "key", "hash")
	r := s.records["payment\x00key"]
	r.ExpiresAt = time.Now().Add(-time.Hour)
	s.records["payment\x00key"] = r
	if _, existing, err := s.Reserve(ctx, "payment", "key", "hash"); err != nil || !existing {
		t.Fatalf("uncertain request was reopened: %v %v", existing, err)
	}
}

func TestReplayCannotMutateSavedResponse(t *testing.T) {
	s := NewMemoryStore()
	if _, _, err := s.Reserve(t.Context(), "scope", "key", "hash"); err != nil {
		t.Fatal(err)
	}
	if err := s.Complete(t.Context(), "scope", "key", 200, []byte(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	first, _, err := s.Reserve(t.Context(), "scope", "key", "hash")
	if err != nil {
		t.Fatal(err)
	}
	first.ResponseBody[0] = '!'
	second, _, err := s.Reserve(t.Context(), "scope", "key", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if string(second.ResponseBody) != `{"ok":true}` {
		t.Fatal("caller mutated persisted replay")
	}
}

func TestRequestHashNeedsAServerKey(t *testing.T) {
	if hash := HashRequest("POST", "/x", []byte(`{}`), ""); hash != "" {
		t.Fatalf("an unkeyed hash was produced: %s", hash)
	}
	if _, _, err := NewMemoryStore().Reserve(context.Background(), "scope", "key", ""); err == nil {
		t.Fatal("a request without a hash was reserved")
	}
}
