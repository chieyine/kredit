package notifications

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"kredit/internal/db"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrSubmissionDiffers means this event was already answered with other text.
var ErrSubmissionDiffers = errors.New("saved message differs from this request; provider review is required")

var ErrSubmissionUnknown = errors.New("message submission is unconfirmed; review the original provider request before retrying")

type submissionProvider interface {
	Provider
	SubmissionIdentity() string
}

func submissionKey(key []byte, channel, event string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(channel + ":" + event))
	return hex.EncodeToString(mac.Sum(nil))
}

// Submitted reports whether a message for this event was already handed to the
// provider, whatever the outcome.
func (p *ConfiguredProvider) Submitted(ctx context.Context, event string) (bool, error) {
	if p.pool == nil {
		return false, nil
	}
	var found bool
	err := p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.message_submissions WHERE event_key=$1)`, submissionKey(p.submissionKey, p.channel, event)).Scan(&found)
	return found, err
}

// Meta and Mesaj do not document a send idempotency key. An uncertain POST is
// never repeated automatically. This also survives a worker losing its lease.
func sendWithSubmission(ctx context.Context, pool *pgxpool.Pool, key []byte, provider Provider, m Message) (string, error) {
	native, ok := provider.(submissionProvider)
	if !ok {
		return provider.Send(ctx, m)
	}
	if pool == nil || len(key) < 32 {
		return "", errors.New("durable message tracking is required")
	}
	hash := func(value []byte) string {
		mac := hmac.New(sha256.New, key)
		mac.Write(value)
		return hex.EncodeToString(mac.Sum(nil))
	}
	event := hash([]byte(m.Channel + ":" + m.EventID))
	payload, _ := json.Marshal(struct {
		Identity string
		Message  Message
	}{native.SubmissionIdentity(), m})
	fingerprint := hash(payload)
	// The notice is matched on its recipient's behalf. Links sent to an address
	// have no account and no saved notice.
	recipient := ""
	if _, err := uuid.Parse(m.RecipientID); err == nil {
		recipient = m.RecipientID
	}
	scoped := &db.ScopedDatabase{Pool: pool}
	result, err := scoped.Exec(db.WithTenantContext(ctx, recipient, ""), `INSERT INTO app.message_submissions(event_key,channel,payload_hash,state,notification_id) VALUES($1,$2,$3,'STARTED',app.notification_for_submission($2,$4)) ON CONFLICT(event_key) DO NOTHING`, event, m.Channel, fingerprint, m.EventID)
	if err != nil {
		return "", err
	}
	if result.RowsAffected() == 0 {
		var state, original, reference string
		if err = pool.QueryRow(ctx, `SELECT state,payload_hash,COALESCE(provider_reference,'') FROM app.message_submissions WHERE event_key=$1`, event).Scan(&state, &original, &reference); err != nil {
			return "", err
		}
		if original != fingerprint {
			return "", ErrSubmissionDiffers
		}
		if state == "ACCEPTED" && reference != "" {
			return reference, nil
		}
		if state == "REJECTED" {
			return "", permanentDeliveryError{422}
		}
		return "", ErrSubmissionUnknown
	}
	reference, sendErr := provider.Send(ctx, m)
	if sendErr != nil {
		if permanentDeliveryFailure(sendErr) {
			_, err = pool.Exec(ctx, `UPDATE app.message_submissions SET state='REJECTED',updated_at=now() WHERE event_key=$1 AND state='STARTED'`, event)
			if err != nil {
				return "", err
			}
			return "", sendErr
		}
		return "", ErrSubmissionUnknown
	}
	if result, err = pool.Exec(ctx, `UPDATE app.message_submissions SET state='ACCEPTED',provider_reference=$2,updated_at=now() WHERE event_key=$1 AND state='STARTED'`, event, reference); err != nil {
		return "", ErrSubmissionUnknown
	}
	if result.RowsAffected() != 1 {
		return "", ErrSubmissionUnknown
	}
	return reference, nil
}

// Unknown submission is held for review, not classified as a provider rejection.
func stopAutomaticDeliveryRetry(err error) bool {
	return permanentDeliveryFailure(err) || errors.Is(err, ErrSubmissionUnknown)
}
