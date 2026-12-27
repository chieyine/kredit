package collections

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"kredit/internal/ledger"
)

var (
	// ErrNotSubmitted marks a debit that provably never left Kredit. Only code
	// that has not started the charge request may return it: every error after
	// that point is ambiguous, because the bank may already have acted.
	ErrNotSubmitted = errors.New("the debit was not sent to the provider")
	// ErrNothingSent marks an operator's retry or cancellation that was refused
	// before any provider was asked, so repeating it later is safe.
	ErrNothingSent = errors.New("nothing was sent to the bank")
	// ErrRecordMissing is a provider's own statement that it holds no such
	// record, as opposed to a gateway or routing failure.
	ErrRecordMissing = errors.New("provider has no matching record")
	// ErrCollectionNotFound is ErrRecordMissing for the debit itself. It alone
	// never releases a reservation, because a slow provider can answer it for a
	// debit still in flight.
	ErrCollectionNotFound = errors.New("the provider has no record of this debit")
	// ErrPaymentNotConfirmed means a recorded collection no longer matches the
	// provider's own answer: a possible refund, chargeback or correction.
	ErrPaymentNotConfirmed = errors.New("provider lookup does not confirm recorded payment; controlled reconciliation required")
)

const (
	// RetryNotSubmitted attempts never reached a bank. They do not use up a
	// retry, and the buyer is not told that a debit failed.
	RetryNotSubmitted = "not_submitted"

	// ReasonAttemptsExhausted means the last series of attempts ended and no
	// further instalment has fallen due, on the same bank permission.
	ReasonAttemptsExhausted = "collection_attempts_exhausted"

	notSubmittedRetryDelay = 30 * time.Minute
	notSubmittedRetryLimit = 24 * time.Hour
	// NotReceivedAfter is how long an unanswered debit must be old before an
	// operator may act on the provider's statement that it was never received.
	NotReceivedAfter = 24 * time.Hour
)

func nothingSent(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrNothingSent, err)
}

// NotSubmitted wraps a failure that happened before the charge request.
func NotSubmitted(err error) error {
	if err == nil || errors.Is(err, ErrNotSubmitted) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrNotSubmitted, err)
}

// ResponseError describes a refused provider request. It reports a missing
// record only when the provider says so in JSON; an HTML 404 from a proxy or a
// wrong address says nothing about a debit.
func ResponseError(provider string, status int, body io.Reader) error {
	raw, _ := io.ReadAll(io.LimitReader(body, 64<<10))
	refused := fmt.Errorf("%s returned HTTP %d; reconcile before retrying", provider, status)
	var problem map[string]any
	if json.Unmarshal(raw, &problem) != nil {
		return refused
	}
	missing := false
	if status == http.StatusNotFound || status == http.StatusBadRequest {
		for _, field := range []string{"message", "responseMessage", "detail", "error", "code"} {
			text, _ := problem[field].(string)
			text = strings.ToLower(strings.ReplaceAll(text, "_", " "))
			if strings.Contains(text, "mandate") || strings.Contains(text, "customer") || strings.Contains(text, "authorization") ||
				strings.Contains(text, "account") || strings.Contains(text, "endpoint") || strings.Contains(text, "route") ||
				strings.Contains(text, "api key") || strings.Contains(text, "url") {
				continue
			}
			if strings.Contains(text, "no transaction was found") ||
				strings.Contains(text, "transaction reference not found") ||
				strings.Contains(text, "transaction not found") ||
				strings.Contains(text, "debit not found") ||
				strings.Contains(text, "collection not found") ||
				strings.Contains(text, "could not find transaction") ||
				strings.Contains(text, "could not find debit") ||
				strings.Contains(text, "could not find collection") {
				missing = true
			}
		}
	}
	if missing {
		return fmt.Errorf("%w: %w", ErrRecordMissing, refused)
	}
	return refused
}

// CollectionLookupError converts a missing debit record; other errors pass
// through. Never use it for a mandate or authorization lookup.
func CollectionLookupError(err error) error {
	if errors.Is(err, ErrRecordMissing) {
		return fmt.Errorf("%w: %w", ErrCollectionNotFound, err)
	}
	return err
}

// Decline reads the reason a provider gives for a failed debit. Only a reason
// known to pass with time may be retried; anything unrecognised is final.
func Decline(reasons ...string) (code string, retryable bool) {
	for _, reason := range reasons {
		value := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(reason, "_", " ")))
		switch value {
		case "51", "61", "65", "91", "92":
			return value, true
		}
		if strings.Contains(value, "insufficient fund") || strings.Contains(value, "insufficient balance") || strings.Contains(value, "not sufficient funds") || strings.Contains(value, "no sufficient funds") {
			return "insufficient_funds", true
		}
	}
	return "provider_declined", false
}

// Caller holds e.mu.
func (e *Engine) latestAttemptLocked(obligationID string) *Attempt {
	var latest *Attempt
	for _, attempt := range e.attempts {
		if attempt.ObligationID == obligationID && (latest == nil || attempt.RequestedAfter(*latest)) {
			latest = attempt
		}
	}
	return latest
}

// RequestedAfter orders attempts by when they were requested. Clocks repeat, so
// a tie is settled by the attempt's own record and never by map order: a later
// number, then one still unanswered, then the later answer, then the ID.
func (a Attempt) RequestedAfter(b Attempt) bool {
	switch {
	case !a.RequestedAt.Equal(b.RequestedAt):
		return a.RequestedAt.After(b.RequestedAt)
	case a.AttemptNumber != b.AttemptNumber:
		return a.AttemptNumber > b.AttemptNumber
	case a.FinalAt.IsZero() != b.FinalAt.IsZero():
		return a.FinalAt.IsZero()
	case !a.FinalAt.Equal(b.FinalAt):
		return a.FinalAt.After(b.FinalAt)
	}
	return a.ID > b.ID
}

// SeriesEnded reports that an attempt can no longer be retried. The debt it
// was for is then collected only by a new series; see eligibilityForSnapshot.
func (a Attempt) SeriesEnded(maxRetries int) bool {
	if a.State != AttemptFailed && a.State != AttemptPartial || a.RetryClassification == RetryNotSubmitted {
		return false
	}
	return a.RetryClassification == "final" || (maxRetries > 0 && a.AttemptNumber >= maxRetries)
}

// seriesExhausted reports whether the last series ended with nothing to justify
// another. More money falling due, or a different bank permission, starts a new
// one: a failed January debit must not stop February's from being collected.
func (e *Engine) seriesExhausted(obligationID string, snapshot ObligationSnapshot, due ledger.Money, dueAt func(time.Time) (ledger.Money, error)) (bool, error) {
	e.mu.Lock()
	latest := e.latestAttemptLocked(obligationID)
	if latest == nil || !latest.SeriesEnded(e.maxRetries) {
		e.mu.Unlock()
		return false, nil
	}
	last := cloneAttempt(*latest)
	e.mu.Unlock()
	if last.MandateReference != "" && snapshot.MandateReference != "" && last.MandateReference != snapshot.MandateReference {
		return false, nil
	}
	// Both amounts use today's allocations, so the difference is exactly the
	// unpaid money that became collectable after the last attempt.
	before, err := dueAt(last.RequestedAt)
	return due <= before, err
}

// releaseUnsubmitted ends an attempt that never reached a bank, so the same
// money can be collected later under a new provider reference.
func (e *Engine) releaseUnsubmitted(attemptID string) (Attempt, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	attempt := e.attempts[attemptID]
	if attempt == nil {
		return Attempt{}, errors.New("collection attempt not found")
	}
	if attempt.State == AttemptFailed && attempt.RetryClassification == RetryNotSubmitted {
		return cloneAttempt(*attempt), nil
	}
	if (attempt.State != AttemptPending && attempt.State != AttemptSubmitted && attempt.State != AttemptUnknown) || attempt.SucceededAmountKobo != 0 || attempt.SettlementState != "" {
		return Attempt{}, errors.New("the collection already has a provider result")
	}
	delay := notSubmittedRetryDelay
	for _, other := range e.attempts {
		if other.ObligationID == attempt.ObligationID && other.RetryClassification == RetryNotSubmitted && e.now().Sub(other.RequestedAt) < 7*24*time.Hour {
			delay = min(delay*2, notSubmittedRetryLimit)
		}
	}
	attempt.State = AttemptFailed
	attempt.FailureCode = RetryNotSubmitted
	attempt.RetryClassification = RetryNotSubmitted
	attempt.FinalAt = e.now()
	attempt.NextRetryAt = e.now().Add(delay)
	if reservation := e.reservations[attempt.ReservationID]; reservation != nil {
		reservation.State = ReservationReleased
	}
	return cloneAttempt(*attempt), nil
}
