package schedules

import (
	"math"
	"testing"
	"time"

	"kredit/internal/ledger"
)

func reversalFixture(t *testing.T) (*Store, []Item) {
	t.Helper()
	store := NewStore()
	start := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	_, items, err := store.Create(CreateInput{ObligationID: "o", PrincipalKobo: 200, ScheduleType: TypeEqual, Count: 2, StartDate: start, Timezone: "UTC", GraceHours: 24, Cadence: CadenceMonthly})
	if err != nil {
		t.Fatal(err)
	}
	return store, items
}

func TestReversedAllocationReturnsToItsCurrentState(t *testing.T) {
	for _, tc := range []struct {
		at   func(Item) time.Time
		want string
	}{
		{func(i Item) time.Time { return i.DueAt.Add(-time.Hour) }, ItemOpen},
		{func(i Item) time.Time { return i.DueAt.Add(time.Hour) }, ItemInGrace},
		{func(i Item) time.Time { return i.CollectionAt.Add(time.Hour) }, ItemOverdue},
	} {
		store, items := reversalFixture(t)
		store.now = func() time.Time { return tc.at(items[0]) }
		if _, err := store.Allocate("o", 100); err != nil {
			t.Fatal(err)
		}
		half := AllocationTarget{ScheduleItemID: items[0].ID, AmountKobo: 50}
		if err := store.ReverseAllocations([]AllocationTarget{half, half}); err != nil {
			t.Fatal(err)
		}
		if got := store.ListForObligation("o")[0]; got.State != tc.want || got.AllocatedKobo != 0 {
			t.Fatalf("got %+v, want state %s", got, tc.want)
		}
	}
}

func TestReversalKeepsCollectedAndCancelledItems(t *testing.T) {
	store, items := reversalFixture(t)
	target := []AllocationTarget{{ScheduleItemID: items[0].ID, AmountKobo: 100}}
	if _, err := store.Allocate("o", 100); err != nil {
		t.Fatal(err)
	}
	if err := store.SetCollectedTargets(target, false); err != nil {
		t.Fatal(err)
	}
	if err := store.ReverseAllocations(target); err == nil {
		t.Fatal("reversed an allocation the bank had collected")
	}
	if err := store.SetCollectedTargets(target, true); err != nil {
		t.Fatal(err)
	}
	store.findItem(items[0].ID).State = ItemCancelled
	if err := store.ReverseAllocations(target); err == nil {
		t.Fatal("reopened a cancelled item")
	}
	store.findItem(items[0].ID).State = ItemPaid
	if err := store.ReverseAllocations(target); err != nil {
		t.Fatal(err)
	}
}

func TestUnscheduledAllocationReverses(t *testing.T) {
	store := NewStore()
	targets, err := store.Allocate("unscheduled", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReverseAllocations(targets); err != nil {
		t.Fatal(err)
	}
}

func TestOverflowingCapacityIsRefused(t *testing.T) {
	store, items := reversalFixture(t)
	for _, item := range items {
		store.findItem(item.ID).PrincipalDueKobo = ledger.Money(math.MaxInt64)
	}
	if _, err := store.Allocate("o", 1); err == nil {
		t.Fatal("overflowing schedule total was accepted")
	}
	if _, err := store.CollectionTarget("o", items[1].CollectionAt); err == nil {
		t.Fatal("overflowing collection total was accepted")
	}
}
