package bankdebit

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

// Naira emits an exact JSON decimal; binary floats never enter the money path.
func Naira(kobo int64) json.Number {
	sign := ""
	if kobo < 0 {
		sign = "-"
		kobo = -kobo
	}
	return json.Number(fmt.Sprintf("%s%d.%02d", sign, uint64(kobo)/100, uint64(kobo)%100))
}

// Kobo parses a strict non-negative JSON decimal with at most two fractional digits
// directly into int64 kobo, rejecting scientific notation, fractions, and overflow.
func Kobo(value json.Number) (int64, error) {
	s := strings.TrimSpace(string(value))
	if s == "" {
		return 0, errors.New("invalid provider amount")
	}
	whole, frac, hasDot := strings.Cut(s, ".")
	if whole == "" || (hasDot && (frac == "" || len(frac) > 2)) {
		return 0, errors.New("invalid provider amount")
	}
	for i := 0; i < len(whole); i++ {
		if whole[i] < '0' || whole[i] > '9' {
			return 0, errors.New("invalid provider amount")
		}
	}
	for i := 0; i < len(frac); i++ {
		if frac[i] < '0' || frac[i] > '9' {
			return 0, errors.New("invalid provider amount")
		}
	}
	var n int64
	for i := 0; i < len(whole); i++ {
		d := int64(whole[i] - '0')
		if n > (math.MaxInt64-d)/10 {
			return 0, errors.New("provider amount cannot be represented in kobo")
		}
		n = n*10 + d
	}
	if n > math.MaxInt64/100 {
		return 0, errors.New("provider amount cannot be represented in kobo")
	}
	n *= 100
	var f int64
	if len(frac) == 1 {
		f = int64(frac[0]-'0') * 10
	} else if len(frac) == 2 {
		f = int64(frac[0]-'0')*10 + int64(frac[1]-'0')
	}
	if n > math.MaxInt64-f {
		return 0, errors.New("provider amount cannot be represented in kobo")
	}
	return n + f, nil
}
