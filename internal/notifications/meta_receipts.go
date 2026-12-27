package notifications

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"kredit/internal/db"
	"strconv"
	"time"
)

var ErrDeliveryLookupUnsupported = errors.New("delivery is confirmed through authenticated provider callbacks")

func (p *MetaProvider) DeliveryStatus(context.Context, string) (DeliveryStatus, error) {
	return DeliveryStatus{}, ErrDeliveryLookupUnsupported
}

// RecordMetaStatus checks the app secret and phone-number identity saved with
// the original send. A replacement connection cannot confirm an older message.
func (s *Store) RecordMetaStatus(ctx context.Context, phoneID, id, recipient, status, stamp, signature string, body []byte) error {
	if s.pool == nil {
		return errors.New("delivery persistence is unavailable")
	}
	if status != "delivered" && status != "read" && status != "failed" && status != "sent" && status != "deleted" {
		return ErrInvalidDeliveryReceipt
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || seconds <= 0 {
		return ErrInvalidDeliveryReceipt
	}
	at := time.Unix(seconds, 0)
	if at.After(time.Now().Add(time.Minute)) {
		return ErrInvalidDeliveryReceipt
	}
	s.mu.Lock()
	configured, ok := s.providers[ChannelWhatsApp].(*ConfiguredProvider)
	s.mu.Unlock()
	if !ok {
		return errors.New("original WhatsApp connection is unavailable")
	}
	rows, err := s.pool.Query(ctx, `SELECT id::text,event_reference,destination_ciphertext,recipient_id::text FROM app.notification_meta_candidates($1)`, id)
	if err != nil {
		return err
	}
	type candidate struct {
		id, event, recipient string
		destination          []byte
	}
	items := []candidate{}
	for rows.Next() {
		var item candidate
		if err = rows.Scan(&item.id, &item.event, &item.destination, &item.recipient); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	matches := []candidate{}
	for _, item := range items {
		config, e := configured.messageRoute(ctx, item.event, nil)
		if e != nil {
			return e
		}
		if config.Adapter != "meta" {
			continue
		}
		provider, e := NewMetaProvider(*config)
		if e != nil {
			return e
		}
		destination, e := s.decryptDestination(item.destination)
		if e != nil {
			return e
		}
		if provider.PhoneID() == phoneID && VerifyMetaSignature(config.WebhookSecret, signature, body) && sameDeliveryDestination(ChannelWhatsApp, recipient, string(destination)) {
			matches = append(matches, item)
		}
	}
	if len(matches) == 0 {
		return ErrDeliveryReceiptPending
	}
	if len(matches) != 1 {
		return ErrDeliveryReceiptConflict
	}
	item := matches[0]
	ctx = db.WithTenantContext(ctx, item.recipient, "")
	if status == "sent" || status == "deleted" {
		return nil
	}
	if status == "failed" {
		_, err = s.pool.Exec(ctx, `UPDATE app.notifications SET state='failed',failed_at=now(),failure_reason='Meta reported delivery failure',delivery_attempts=GREATEST(delivery_attempts,8),next_attempt_at=NULL,updated_at=now() WHERE id=$1::uuid AND state='sent'`, item.id)
		return err
	}
	digest := sha256.Sum256([]byte(item.event + ":" + id + ":" + status + ":" + stamp))
	return s.RecordDeliveryReceipt(ctx, ChannelWhatsApp, DeliveryReceipt{EventID: "meta:" + hex.EncodeToString(digest[:]), NotificationEventID: item.event, MessageID: id, DeliveredAt: at})
}

const replyEventPrefix = "whatsapp-reply:"

// WhatsAppReplySubmitted reports whether an incoming message was already
// answered, so that a repeated delivery does no work twice.
func (s *Store) WhatsAppReplySubmitted(ctx context.Context, event string) (bool, error) {
	s.mu.Lock()
	provider := s.providers[ChannelWhatsApp]
	s.mu.Unlock()
	if tracked, ok := provider.(interface {
		Submitted(context.Context, string) (bool, error)
	}); ok {
		return tracked.Submitted(ctx, replyEventPrefix+event)
	}
	return false, nil
}

// ReplyFinished reports an outcome that a repeated delivery cannot improve.
func ReplyFinished(err error) bool {
	return errors.Is(err, ErrSubmissionUnknown) || errors.Is(err, ErrSubmissionDiffers) || permanentDeliveryFailure(err)
}

func (s *Store) SendWhatsAppReply(ctx context.Context, event, to, body string) error {
	s.mu.Lock()
	provider := s.providers[ChannelWhatsApp]
	s.mu.Unlock()
	if provider == nil {
		return errors.New("WhatsApp connection is unavailable")
	}
	_, err := provider.Send(ctx, Message{EventID: replyEventPrefix + event, RecipientID: to, Channel: ChannelWhatsApp, Template: "WhatsAppCommandResponse", TemplateVersion: "v1", Body: body, Destination: to})
	return err
}

// SealDestination protects a contact detail that must wait in a queued job.
func (s *Store) SealDestination(value string) ([]byte, error) {
	if value == "" {
		return nil, errors.New("destination is required")
	}
	return s.encryptDestination([]byte(value))
}

// OpenDestination reads a value written by SealDestination.
func (s *Store) OpenDestination(value []byte) (string, error) {
	plain, err := s.decryptDestination(value)
	return string(plain), err
}
