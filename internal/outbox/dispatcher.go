package outbox

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// Publisher hands a committed domain event to a durable downstream transport.
// It must use Event.IdempotencyKey when the transport supports deduplication.
type Publisher interface {
	Publish(context.Context, Event) error
}

type PublishFunc func(context.Context, Event) error

func (f PublishFunc) Publish(ctx context.Context, event Event) error {
	return f(ctx, event)
}

// Dispatcher drains transactionally-created outbox rows. A row is marked
// published only after the downstream durable transport accepts it; failures
// receive bounded exponential backoff with jitter and expired claims are
// recovered by Store.Claim.
type Dispatcher struct {
	store     *Store
	publisher Publisher
	now       func() time.Time
}

func NewDispatcher(store *Store, publisher Publisher) *Dispatcher {
	return &Dispatcher{store: store, publisher: publisher, now: func() time.Time { return time.Now().UTC() }}
}

const (
	// One slow event must not use up the time of the whole batch.
	publishTimeout = 5 * time.Second
	// An event that failed this often waits a day between attempts.
	extendedDelayAttempts = 10
	extendedDelay         = 24 * time.Hour
)

// finishContext records an outcome that already happened, even when the batch
// has run out of time.
func finishContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

func (d *Dispatcher) DispatchOnce(ctx context.Context, limit int) (int, error) {
	if d == nil || d.store == nil || d.publisher == nil {
		return 0, errors.New("outbox store and publisher are required")
	}
	events, err := d.store.Claim(ctx, limit)
	if err != nil {
		return 0, err
	}
	published := 0
	var dispatchErr error
	for index, event := range events {
		if ctx.Err() != nil {
			// Out of time or stopping. Return what was never attempted now,
			// instead of holding it until the processing lease expires.
			releaseCtx, cancel := finishContext(ctx)
			releaseErr := d.store.Release(releaseCtx, events[index:])
			cancel()
			return published, errors.Join(dispatchErr, ctx.Err(), releaseErr)
		}
		publishCtx, cancelPublish := context.WithTimeout(ctx, publishTimeout)
		err := d.publisher.Publish(publishCtx, event)
		cancelPublish()
		ctx, cancel := finishContext(ctx)
		if err != nil {
			if event.Attempts >= extendedDelayAttempts {
				markErr := d.store.MarkFailed(ctx, event, fmt.Sprintf("extended retry delay after repeated failures: %v", err), d.now().Add(extendedDelay))
				cancel()
				dispatchErr = errors.Join(dispatchErr, fmt.Errorf("outbox event %s entered extended retry delay: %w", event.ID, err), markErr)
				continue
			}
			delay := retryDelay(event.Attempts)
			markErr := d.store.MarkFailed(ctx, event, err.Error(), d.now().Add(delay))
			cancel()
			dispatchErr = errors.Join(dispatchErr, fmt.Errorf("publish outbox event %s: %w", event.ID, err), markErr)
			continue
		}
		err = d.store.MarkPublished(ctx, event)
		cancel()
		if err != nil {
			dispatchErr = errors.Join(dispatchErr, fmt.Errorf("mark outbox event %s published: %w", event.ID, err))
			continue
		}
		published++
	}
	return published, dispatchErr
}

func retryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 8 {
		attempt = 8
	}
	base := time.Duration(1<<(attempt-1)) * 5 * time.Second
	var jitterBytes [2]byte
	_, _ = rand.Read(jitterBytes[:])
	fraction := float64(binary.BigEndian.Uint16(jitterBytes[:])) / 65535.0
	jitter := time.Duration(float64(base) * 0.25 * fraction)
	return base + jitter
}
