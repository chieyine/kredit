package web

import (
	"testing"
	"time"

	"kredit/internal/collections"
)

func TestNextAutomaticCollection(t *testing.T) {
	now := time.Now().UTC()
	at := func(id, state string, ago time.Duration, change func(*collections.Attempt)) collections.Attempt {
		a := collections.Attempt{ID: id, State: state, AttemptNumber: 1, RequestedAt: now.Add(-ago)}
		if change != nil {
			change(&a)
		}
		return a
	}
	ready := func(a *collections.Attempt) {
		a.RetryClassification, a.NextRetryAt = "retryable", now.Add(-time.Minute)
	}
	unsent := func(a *collections.Attempt) {
		a.RetryClassification, a.NextRetryAt, a.AttemptNumber = collections.RetryNotSubmitted, now.Add(-time.Minute), 9
	}
	for name, c := range map[string]struct {
		attempts  []collections.Attempt
		automatic bool
		want      automaticCollection
	}{
		"nothing yet":              {nil, true, automaticCollection{}},
		"remainder after success":  {[]collections.Attempt{at("a", "SUCCEEDED", time.Hour, nil)}, true, automaticCollection{previous: "a", after: now.Add(-time.Hour)}},
		"bank reversed any":        {[]collections.Attempt{at("b", "SUCCEEDED", time.Hour, nil), at("a", "SUCCEEDED", 2*time.Hour, func(a *collections.Attempt) { a.SettlementState = collections.ProviderReversed })}, true, automaticCollection{stop: true}},
		"cancelled":                {[]collections.Attempt{at("a", "CANCELLED", time.Hour, nil)}, true, automaticCollection{previous: "a", after: now.Add(-time.Hour), needsNewDebt: true}},
		"final, new debt eligible": {[]collections.Attempt{at("a", "FAILED", time.Hour, func(a *collections.Attempt) { a.RetryClassification = "final" })}, true, automaticCollection{previous: "a", after: now.Add(-time.Hour)}},
		"retry ready":              {[]collections.Attempt{at("a", "FAILED", time.Hour, ready)}, true, automaticCollection{retry: "a", previous: "a", after: now.Add(-time.Hour)}},
		"retry off":                {[]collections.Attempt{at("a", "FAILED", time.Hour, ready)}, false, automaticCollection{retry: "a", previous: "a", after: now.Add(-time.Hour), needsNewDebt: true}},
		"unsent, retry off":        {[]collections.Attempt{at("a", "FAILED", time.Hour, unsent)}, false, automaticCollection{retry: "a", previous: "a", after: now.Add(-time.Hour)}},
		"still unknown":            {[]collections.Attempt{at("a", "UNKNOWN", time.Hour, nil)}, true, automaticCollection{stop: true}},
	} {
		if got := nextAutomaticCollection(c.attempts, c.automatic, 3, now); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}
