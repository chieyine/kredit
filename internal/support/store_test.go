package support

import (
	"context"
	"testing"
)

func TestCaseTimelineIsAppendOnly(t *testing.T) {
	store := NewStore()
	item, err := store.Open("payment", "obligation-1", "operator-1", "org-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.TransitionContext(context.Background(), item.ID, "org-1", "operator-1", InProgress, "review started"); err != nil {
		t.Fatal(err)
	}
	if _, timeline, err := store.Read(context.Background(), item.ID, "org-1"); err != nil || len(timeline) != 2 {
		t.Fatalf("timeline = %+v %v, want 2 events", timeline, err)
	}
	if _, _, err := store.Read(context.Background(), item.ID, "org-2"); err == nil {
		t.Fatal("another organization read this case")
	}
}
