package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"kredit/internal/db"
	"kredit/internal/platform/logging"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Event struct {
	ID             string            `json:"id"`
	At             time.Time         `json:"created_at"`
	ActorUserID    string            `json:"actor_user_id"`
	OrganizationID string            `json:"organization_id"`
	Action         string            `json:"action"`
	ResourceType   string            `json:"resource_type"`
	ResourceID     string            `json:"resource_id"`
	Outcome        string            `json:"outcome"`
	RequestID      string            `json:"request_id"`
	Severity       string            `json:"severity"`
	Metadata       map[string]string `json:"metadata"`
}

type Store struct {
	mu     sync.RWMutex
	events []Event
}

type Service interface {
	// Append saves an event for work that is already done. A failure is logged
	// with everything needed to reconstruct the event, but not returned.
	Append(Event) Event
	// Record is for work that must not go ahead without its audit event.
	Record(context.Context, Event) (Event, error)
	// ReadForOrganization returns at most PageSize events, newest first. Pass the
	// last event's ID as before to read the page that follows it.
	ReadForOrganization(ctx context.Context, organizationID, before string) ([]Event, error)
}

const PageSize = 200

// ErrPageNotFound means the event a page should start after does not exist.
var ErrPageNotFound = errors.New("audit page does not exist")

func NewStore() *Store { return &Store{} }

func (s *Store) Append(event Event) Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	if event.ID == "" {
		event.ID = newID()
	}
	if event.At.IsZero() {
		event.At = time.Now().UTC()
	}
	if event.Outcome == "" {
		event.Outcome = "success"
	}
	if event.Severity == "" {
		event.Severity = "info"
	}
	event.Metadata = cloneMetadata(event.Metadata)
	if len(s.events) >= maxMemoryEvents {
		s.events = append(s.events[:0:0], s.events[len(s.events)-maxMemoryEvents/2:]...)
	}
	s.events = append(s.events, event)
	return cloneEvent(event)
}

// maxMemoryEvents bounds the development store; deployments use PostgreSQL.
const maxMemoryEvents = 20_000

func (s *Store) Record(ctx context.Context, event Event) (Event, error) {
	if err := ctx.Err(); err != nil {
		return event, err
	}
	return s.Append(event), nil
}

func (s *Store) listForOrganization(organizationID string) []Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Event, 0)
	for _, event := range s.events {
		if event.OrganizationID == organizationID {
			result = append(result, cloneEvent(event))
		}
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].At.After(result[j].At) })
	return result
}

func cloneEvent(event Event) Event {
	event.Metadata = cloneMetadata(event.Metadata)
	return event
}

func cloneMetadata(metadata map[string]string) map[string]string {
	if metadata == nil {
		return nil
	}
	copyOf := make(map[string]string, len(metadata))
	for key, value := range metadata {
		key = strings.TrimSpace(key)
		if key == "" || len(key) > 64 || sensitiveMetadataKey(key) {
			continue
		}
		value = logging.Redact(value)
		if len(value) > 512 {
			cut := 512
			for cut > 0 && !utf8.RuneStart(value[cut]) {
				cut--
			}
			value = value[:cut]
		}
		copyOf[key] = value
	}
	return copyOf
}

func sensitiveMetadataKey(key string) bool {
	key = strings.ToLower(key)
	for _, fragment := range []string{"token", "secret", "password", "otp", "pin", "bvn", "nin", "phone", "email", "account", "document", "address", "authorization", "cookie", "apikey", "api_key", "api-key", "private_key", "credential", "bearer", "signature", "passphrase", "recovery_code", "session_key"} {
		if strings.Contains(key, fragment) {
			return true
		}
	}
	for _, word := range strings.FieldsFunc(key, func(r rune) bool { return r == '_' || r == '-' || r == '.' || r == ' ' }) {
		switch word {
		case "pan", "card", "cvv", "cvc", "iban", "ssn", "jwt":
			return true
		}
	}
	return false
}

func newID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		panic("audit: system entropy unavailable: " + err.Error())
	}
	return hex.EncodeToString(value[:])
}

// PostgresStore keeps audit events append-only in the database. The SQL table
// owns the event timestamp and UUID so multiple API instances share one audit
// timeline.
type PostgresStore struct{ pool *pgxpool.Pool }

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

func (s *PostgresStore) Append(event Event) Event {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	saved, err := s.Record(ctx, event)
	if err != nil && ctx.Err() == nil {
		// A dropped connection is the usual cause, and a new one often works. A
		// repeated event after an unconfirmed commit is better than a missing one.
		saved, err = s.Record(ctx, event)
	}
	if err != nil {
		slog.Error("audit event persistence failed", "action", event.Action, "resource_type", event.ResourceType, "resource_id", event.ResourceID, "actor_id", event.ActorUserID, "organization_id", event.OrganizationID, "outcome", event.Outcome, "severity", event.Severity, "request_id", event.RequestID, "metadata", cloneMetadata(event.Metadata), "error", logging.SafeError(err))
	}
	return saved
}

// Record returns persistence failures and installs the event's authorized scope.
// Domain transactions still own their atomic decision/event records.
func (s *PostgresStore) Record(ctx context.Context, event Event) (Event, error) {
	event.Metadata = cloneMetadata(event.Metadata)
	event.Outcome = defaultString(event.Outcome, "success")
	event.Severity = defaultString(event.Severity, "info")
	if s == nil || s.pool == nil {
		return event, errors.New("audit database is not configured")
	}
	metadata, err := json.Marshal(event.Metadata)
	if err != nil {
		return event, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return event, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_organization_id',$1,true),set_config('app.current_user_id',$2,true)`, event.OrganizationID, event.ActorUserID); err != nil {
		return event, err
	}
	var id string
	var occurredAt time.Time
	err = tx.QueryRow(ctx, `INSERT INTO app.audit_events (actor_user_id,organization_id,action,resource_type,resource_id,outcome,severity,request_id,metadata) VALUES(NULLIF($1,'')::uuid,NULLIF($2,'')::uuid,$3,$4,NULLIF($5,''),$6,$7,NULLIF($8,''),$9::jsonb) RETURNING id::text,occurred_at`, event.ActorUserID, event.OrganizationID, event.Action, event.ResourceType, event.ResourceID, event.Outcome, event.Severity, event.RequestID, metadata).Scan(&id, &occurredAt)
	if err != nil {
		return event, err
	}
	if err = tx.Commit(ctx); err != nil {
		return event, err
	}
	event.ID, event.At = id, occurredAt
	return event, nil
}

type attachedKey struct{}

// Attach hands an event to the store that commits the change it describes. That
// store saves both together with RecordAttached, so neither exists alone.
func Attach(ctx context.Context, event Event) context.Context {
	return context.WithValue(ctx, attachedKey{}, event)
}

// RecordAttached saves the attached event, if any, in the caller's transaction.
// details are facts known only to the store, such as the new version.
func RecordAttached(ctx context.Context, tx pgx.Tx, details map[string]string) error {
	event, ok := ctx.Value(attachedKey{}).(Event)
	if !ok {
		return nil
	}
	metadata := maps.Clone(event.Metadata)
	if metadata == nil {
		metadata = map[string]string{}
	}
	maps.Copy(metadata, details)
	event.Metadata = metadata
	return RecordTx(ctx, tx, event)
}

// RecordTx saves an event in the caller's transaction, under the caller's
// database identity. A failure must stop that transaction.
func RecordTx(ctx context.Context, tx pgx.Tx, event Event) error {
	metadata, err := json.Marshal(cloneMetadata(event.Metadata))
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app.audit_events (actor_user_id,organization_id,action,resource_type,resource_id,outcome,severity,request_id,metadata) VALUES(NULLIF($1,'')::uuid,NULLIF($2,'')::uuid,$3,$4,NULLIF($5,''),$6,$7,NULLIF($8,''),$9::jsonb)`, event.ActorUserID, event.OrganizationID, event.Action, event.ResourceType, event.ResourceID, defaultString(event.Outcome, "success"), defaultString(event.Severity, "info"), event.RequestID, metadata); err != nil {
		return fmt.Errorf("save audit event: %w", err)
	}
	return nil
}

func (s *Store) ReadForOrganization(ctx context.Context, org, before string) ([]Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	events := s.listForOrganization(org)
	if before != "" {
		at := slices.IndexFunc(events, func(event Event) bool { return event.ID == before })
		if at < 0 {
			return nil, ErrPageNotFound
		}
		events = events[at+1:]
	}
	return events[:min(len(events), PageSize)], nil
}
func (s *PostgresStore) ReadForOrganization(ctx context.Context, org, before string) ([]Event, error) {
	if s == nil || s.pool == nil || org == "" {
		return nil, errors.New("audit scope or database is unavailable")
	}
	identity, _ := db.TenantFromContext(ctx)
	if identity.UserID == "" {
		return nil, errors.New("audit reader is not identified")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The branch boundary policy on app.audit_events resolves the reader, not
	// just the organisation. Setting the organisation alone leaves
	// app.current_user_id() NULL, and every row is filtered out as soon as the
	// business puts a single member on branch scoping.
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_organization_id',$1,true),set_config('app.current_user_id',$2,true)`, org, identity.UserID); err != nil {
		return nil, err
	}
	query, args := "", []any{org, PageSize}
	if before != "" {
		if uuid.Validate(before) != nil {
			return nil, ErrPageNotFound
		}
		var at time.Time
		err = tx.QueryRow(ctx, `SELECT occurred_at FROM app.audit_events WHERE id=$1::uuid AND organization_id=$2::uuid`, before, org).Scan(&at)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrPageNotFound
		}
		if err != nil {
			return nil, err
		}
		query, args = ` AND (occurred_at,id)<($3,$4::uuid)`, append(args, at, before)
	}
	rows, err := tx.Query(ctx, `SELECT id::text,occurred_at,COALESCE(actor_user_id::text,''),COALESCE(organization_id::text,''),action,COALESCE(resource_type,''),COALESCE(resource_id,''),outcome,COALESCE(request_id,''),severity,metadata FROM app.audit_events WHERE organization_id=$1::uuid`+query+` ORDER BY occurred_at DESC,id DESC LIMIT $2`, args...)
	if err != nil {
		return nil, err
	}
	result := []Event{}
	for rows.Next() {
		var event Event
		var metadata []byte
		if err = rows.Scan(&event.ID, &event.At, &event.ActorUserID, &event.OrganizationID, &event.Action, &event.ResourceType, &event.ResourceID, &event.Outcome, &event.RequestID, &event.Severity, &metadata); err != nil {
			rows.Close()
			return nil, err
		}
		if event.Metadata, err = DecodeMetadata(metadata); err != nil {
			rows.Close()
			return nil, err
		}
		result = append(result, event)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

func defaultString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// DecodeMetadata tolerates native JSON scalars written by database auditing.
// Historical immutable events need not be rewritten to make their history readable.
func DecodeMetadata(raw []byte) (map[string]string, error) {
	values := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	result := map[string]string{}
	for key, value := range values {
		var text string
		if json.Unmarshal(value, &text) != nil {
			text = string(value)
		}
		result[key] = text
	}
	return cloneMetadata(result), nil
}
