package paging

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCursorKeepsItsPositionAndRejectsAnythingElse(t *testing.T) {
	want := Cursor{First: true, At: time.Date(2026, 12, 27, 3, 4, 5, 678901000, time.UTC), ID: uuid.NewString()}
	got, err := Parse(want.String())
	if err != nil || *got != want {
		t.Fatalf("got %+v, %v", got, err)
	}
	if first, err := Parse(""); err != nil || first != nil {
		t.Fatalf("no mark must be the first page: %v, %v", first, err)
	}
	for _, value := range []string{uuid.NewString(), "1.x." + want.ID, "2.1." + want.ID, "1.-5." + want.ID, "1.99999999999999999999." + want.ID, "1.9223372036854775807." + want.ID, "1.1.x", want.String() + ".1"} {
		if _, err := Parse(value); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
}
