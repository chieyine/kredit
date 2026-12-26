package bankdebit

import (
	"encoding/json"
	"testing"
)

func TestExactNairaKobo(t *testing.T) {
	for _, kobo := range []int64{1, 99, 100, 12345, 9007199254740991} {
		n := Naira(kobo)
		got, e := Kobo(n)
		if e != nil || got != kobo {
			t.Fatalf("%d became %s: %d %v", kobo, n, got, e)
		}
	}
	for _, tc := range []struct {
		in   json.Number
		want int64
	}{
		{"0", 0},
		{"10.5", 1050},
		{"92233720368547758.07", 9223372036854775807},
	} {
		got, e := Kobo(tc.in)
		if e != nil || got != tc.want {
			t.Fatalf("%s became %d %v (want %d)", tc.in, got, e, tc.want)
		}
	}
	for _, n := range []json.Number{"0.001", "-1", "92233720368547759", "92233720368547758.08", "1e999999999", "1/2", "+1.00", "1.", ".50", "", "bad"} {
		if _, e := Kobo(n); e == nil {
			t.Fatalf("accepted %s", n)
		}
	}
}
