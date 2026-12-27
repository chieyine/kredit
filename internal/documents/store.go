package documents

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("document not found")
var ErrScanNotClean = errors.New("document is not available until scanning is clean")

type ScanState string

const (
	ScanPending    ScanState = "PENDING"
	ScanClean      ScanState = "CLEAN"
	ScanRejected   ScanState = "REJECTED"
	ScanQuarantine ScanState = "QUARANTINED"
)

type Document struct {
	ID                string    `json:"id"`
	OrganizationID    string    `json:"organization_id"`
	UploadedBy        string    `json:"uploaded_by"`
	Purpose           string    `json:"purpose"`
	ObjectKey         string    `json:"object_key"`
	FileName          string    `json:"file_name"`
	ContentType       string    `json:"content_type"`
	SizeBytes         int64     `json:"size_bytes"`
	SHA256            string    `json:"sha256"`
	ScanState         ScanState `json:"scan_state"`
	RetentionClass    string    `json:"retention_class"`
	CreatedAt         time.Time `json:"created_at"`
	ScannedAt         time.Time `json:"scanned_at,omitzero"`
	UploadCompletedAt time.Time `json:"upload_completed_at,omitzero"`
	UploadExpiresAt   time.Time `json:"upload_expires_at,omitzero"`
	ScanAttempts      int       `json:"scan_attempts"`
	ScanLeaseUntil    time.Time `json:"scan_lease_until,omitzero"`
}

type ObjectStore interface {
	Put(context.Context, string, io.Reader, int64, string) error
	SignedURL(context.Context, string, time.Duration) (string, error)
}

type unavailableObjectStore struct{ err error }

func NewUnavailableObjectStore(err error) ObjectStore {
	if err == nil {
		err = errors.New("object storage is unavailable")
	}
	return unavailableObjectStore{err: err}
}
func (s unavailableObjectStore) Put(context.Context, string, io.Reader, int64, string) error {
	return s.err
}
func (s unavailableObjectStore) SignedURL(context.Context, string, time.Duration) (string, error) {
	return "", s.err
}

type UploadSigner interface {
	SignedUploadURL(context.Context, string, time.Duration, string, int64) (string, error)
}

// UploadHeaders mirrors the requirements of the configured URL signer.
func (s *Store) UploadHeaders(contentType string) map[string]string {
	if provider, ok := s.objects.(interface {
		UploadHeaders(string) map[string]string
	}); ok {
		return provider.UploadHeaders(contentType)
	}
	return map[string]string{"If-None-Match": "*", "Content-Type": contentType}
}

type ObjectContentReader interface {
	Open(context.Context, string) (io.ReadCloser, error)
}

type ObjectMetadataReader interface {
	Head(context.Context, string) (int64, string, error)
}

type Store struct {
	cleanupMu     sync.Mutex
	cleanupCursor string
	mu            sync.RWMutex
	items         map[string]Document
	objects       ObjectStore
	now           func() time.Time
	pool          *pgxpool.Pool
}

func NewStore(objects ObjectStore) *Store {
	return &Store{items: make(map[string]Document), objects: objects, now: func() time.Time { return time.Now().UTC() }}
}

// NewPostgresStore keeps document metadata durable while the object bytes
// remain in the configured private object store. Scan state and upload
// completion are persisted in the same database used by the API and workers.
func NewPostgresStore(pool *pgxpool.Pool, objects ObjectStore) *Store {
	return &Store{items: make(map[string]Document), objects: objects, pool: pool, now: func() time.Time { return time.Now().UTC() }}
}

func (s *Store) Add(ctx context.Context, organizationID, actorID, purpose, fileName, contentType, retentionClass string, size int64, body io.Reader) (Document, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if s == nil {
		return Document{}, errors.New("document store is unavailable")
	}
	purpose, fileName, retentionClass, contentType = strings.TrimSpace(purpose), strings.TrimSpace(fileName), strings.TrimSpace(retentionClass), strings.ToLower(strings.TrimSpace(contentType))
	if err := validateMetadata(organizationID, actorID, purpose, fileName, retentionClass); err != nil {
		return Document{}, err
	}
	if size <= 0 || size > 25<<20 {
		return Document{}, errors.New("document size must be between 1 byte and 25 MiB")
	}
	if !allowedType(contentType) {
		return Document{}, errors.New("unsupported document content type")
	}
	if body == nil || s.objects == nil {
		return Document{}, errors.New("document body and object store are required")
	}
	start := make([]byte, signatureBytes)
	read, err := io.ReadFull(body, start)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return Document{}, fmt.Errorf("read document: %w", err)
	}
	if !matchesType(contentType, start[:read]) {
		return Document{}, ErrContentMismatch
	}
	body = io.MultiReader(bytes.NewReader(start[:read]), body)
	now := s.now()
	keyOwner := organizationID
	if keyOwner == "" {
		keyOwner = "identity/" + actorID
	}
	key := fmt.Sprintf("%s/%s/%s", keyOwner, purpose, newID())
	doc := Document{ID: newID(), OrganizationID: organizationID, UploadedBy: actorID, Purpose: purpose, ObjectKey: key, FileName: fileName, ContentType: contentType, SizeBytes: size, ScanState: ScanPending, RetentionClass: retentionClass, CreatedAt: now, UploadExpiresAt: now.Add(time.Hour)}
	// Save ownership before creating bytes: an interrupted upload remains a
	// recoverable incomplete slot instead of an untracked private object.
	if s.pool != nil {
		if err := s.insertUploadWithQuota(ctx, doc); err != nil {
			return Document{}, err
		}
	} else {
		s.mu.Lock()
		s.items[doc.ID] = doc
		s.mu.Unlock()
	}
	digest := sha256.New()
	reader := &countingReader{Reader: io.TeeReader(io.LimitReader(body, size+1), digest)}
	if err := s.objects.Put(ctx, key, reader, size, contentType); err != nil {
		return Document{}, fmt.Errorf("store document: %w", err)
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return Document{}, fmt.Errorf("read document: %w", err)
	}
	if reader.count != size {
		return Document{}, errors.New("document does not match declared size")
	}
	doc.SHA256 = hex.EncodeToString(digest.Sum(nil))
	doc.UploadCompletedAt = s.now()
	if s.pool != nil {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return Document{}, err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('app.current_organization_id',$2,true)`, actorID, organizationID); err != nil {
			return Document{}, err
		}
		if err = tx.QueryRow(ctx, `UPDATE app.documents SET sha256=$2,upload_completed_at=now() WHERE id=$1 AND upload_completed_at IS NULL AND upload_expires_at>now() RETURNING upload_completed_at`, doc.ID, doc.SHA256).Scan(&doc.UploadCompletedAt); err != nil {
			return Document{}, err
		}
		if err = tx.Commit(ctx); err != nil {
			return Document{}, err
		}
	} else {
		s.mu.Lock()
		s.items[doc.ID] = doc
		s.mu.Unlock()
	}
	return doc, nil
}

// CreateUpload creates the quarantined metadata row before the client uploads
// directly to private object storage. The returned URL is intentionally short
// lived and scoped to this single object key.
func (s *Store) CreateUpload(ctx context.Context, organizationID, actorID, purpose, fileName, contentType, retentionClass string, size int64, ttl time.Duration) (Document, string, error) {
	if s == nil {
		return Document{}, "", errors.New("document store is unavailable")
	}
	purpose, fileName, retentionClass, contentType = strings.TrimSpace(purpose), strings.TrimSpace(fileName), strings.TrimSpace(retentionClass), strings.ToLower(strings.TrimSpace(contentType))
	if err := validateMetadata(organizationID, actorID, purpose, fileName, retentionClass); err != nil {
		return Document{}, "", err
	}
	if size <= 0 || size > 25<<20 {
		return Document{}, "", errors.New("document size must be between 1 byte and 25 MiB")
	}
	if !allowedType(contentType) {
		return Document{}, "", errors.New("unsupported document content type")
	}
	signer, ok := s.objects.(UploadSigner)
	if !ok {
		return Document{}, "", errors.New("object store does not support direct uploads")
	}
	keyOwner := organizationID
	if keyOwner == "" {
		keyOwner = "identity/" + actorID
	}
	key := fmt.Sprintf("%s/%s/%s", keyOwner, purpose, newID())
	url, err := signer.SignedUploadURL(ctx, key, ttl, contentType, size)
	if err != nil {
		return Document{}, "", err
	}
	now := s.now()
	doc := Document{ID: newID(), OrganizationID: organizationID, UploadedBy: actorID, Purpose: purpose, ObjectKey: key, FileName: strings.TrimSpace(fileName), ContentType: contentType, SizeBytes: size, ScanState: ScanPending, RetentionClass: retentionClass, CreatedAt: now, UploadExpiresAt: now.Add(ttl)}
	if s.pool != nil {
		if err := s.insertUploadWithQuota(ctx, doc); err != nil {
			return Document{}, "", err
		}
	} else {
		s.mu.Lock()
		defer s.mu.Unlock()
		userCount, organizationCount := 0, 0
		for _, existing := range s.items {
			if existing.OrganizationID == organizationID && existing.UploadCompletedAt.IsZero() && now.Before(existing.UploadExpiresAt) {
				organizationCount++
				if existing.UploadedBy == actorID {
					userCount++
				}
			}
		}
		if userCount >= 20 || organizationCount >= 100 {
			return Document{}, "", errors.New("too many incomplete upload slots; complete or wait for existing slots to expire")
		}
		s.items[doc.ID] = doc
	}
	return doc, url, nil
}

func (s *Store) CompleteScan(id string, state ScanState) (Document, error) {
	doc, ok := s.Get(id)
	if !ok {
		return Document{}, errors.New("document not found")
	}
	return s.completeScan(context.Background(), doc, state)
}

// Only the state observed before scanning may be completed. Late scan results
// cannot replace a terminal decision or the result of a newer scan attempt.
func (s *Store) completeScan(ctx context.Context, doc Document, state ScanState) (Document, error) {
	if state != ScanClean && state != ScanRejected && state != ScanQuarantine {
		return Document{}, errors.New("invalid scan state")
	}
	if doc.UploadCompletedAt.IsZero() {
		return Document{}, errors.New("document upload is not complete")
	}
	if doc.ScanState != ScanPending && doc.ScanState != ScanQuarantine {
		return Document{}, errors.New("document scan is already complete")
	}
	if s.pool != nil {
		var scannedAt time.Time
		err := s.pool.QueryRow(ctx, `UPDATE app.documents SET scan_state=$2,scanned_at=now(),scan_lease_until=NULL WHERE id=$1::uuid AND upload_completed_at IS NOT NULL AND scan_state=$3 AND scan_attempts=$4 AND scanned_at IS NOT DISTINCT FROM $5::timestamptz RETURNING scanned_at`, doc.ID, string(state), string(doc.ScanState), doc.ScanAttempts, nullableDocumentTime(doc.ScannedAt)).Scan(&scannedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return Document{}, errors.New("document scan changed; stale result rejected")
		}
		if err != nil {
			return Document{}, err
		}
		doc.ScanState, doc.ScannedAt, doc.ScanLeaseUntil = state, scannedAt, time.Time{}
		return doc, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.items[doc.ID]
	if !ok || current.ScanState != doc.ScanState || current.ScanAttempts != doc.ScanAttempts || !current.ScannedAt.Equal(doc.ScannedAt) {
		return Document{}, errors.New("document scan changed; stale result rejected")
	}
	current.ScanState, current.ScannedAt, current.ScanLeaseUntil = state, s.now(), time.Time{}
	s.items[doc.ID] = current
	return current, nil
}

// CompleteUploadForTenant verifies that a direct-to-object-storage upload
// exists and matches the declared size before it can enter the scanner queue,
// under the request-local identity consumed by document RLS policies. It never
// marks a document clean; only a scanner result may do that.
func (s *Store) CompleteUploadForTenant(ctx context.Context, id, actorID, organizationID string) (Document, error) {
	return s.completeUpload(ctx, id, actorID, organizationID)
}

func (s *Store) completeUpload(ctx context.Context, id, actorID, organizationID string) (Document, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	doc, err := s.readContext(ctx, id, actorID, organizationID)
	if err != nil {
		return Document{}, err
	}
	if !doc.UploadCompletedAt.IsZero() {
		return doc, nil
	}
	if !doc.UploadExpiresAt.IsZero() && !s.now().Before(doc.UploadExpiresAt) {
		return Document{}, errors.New("upload slot has expired")
	}
	reader, ok := s.objects.(ObjectMetadataReader)
	if !ok {
		return Document{}, errors.New("object store does not support upload verification")
	}
	size, contentType, err := reader.Head(ctx, doc.ObjectKey)
	if err != nil {
		return Document{}, fmt.Errorf("verify uploaded document: %w", err)
	}
	if size != doc.SizeBytes || !allowedType(contentType) || !strings.EqualFold(strings.TrimSpace(contentType), strings.TrimSpace(doc.ContentType)) {
		return Document{}, errors.New("uploaded document metadata does not match the declared upload")
	}
	contentReader, ok := s.objects.(ObjectContentReader)
	if !ok {
		return Document{}, errors.New("object store does not support content verification")
	}
	body, err := contentReader.Open(ctx, doc.ObjectKey)
	if err != nil {
		return Document{}, fmt.Errorf("read uploaded document: %w", err)
	}
	digest := sha256.New()
	start := &prefixWriter{}
	n, readErr := io.Copy(io.MultiWriter(digest, start), io.LimitReader(body, doc.SizeBytes+1))
	closeErr := body.Close()
	if readErr != nil {
		return Document{}, fmt.Errorf("hash uploaded document: %w", readErr)
	}
	if closeErr != nil {
		return Document{}, fmt.Errorf("close uploaded document: %w", closeErr)
	}
	if n != doc.SizeBytes {
		return Document{}, errors.New("uploaded document content does not match declared size")
	}
	if !matchesType(doc.ContentType, start.data) {
		return Document{}, ErrContentMismatch
	}
	doc.SHA256 = hex.EncodeToString(digest.Sum(nil))
	doc.UploadCompletedAt = s.now()
	if s.pool != nil {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return Document{}, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if actorID != "" || organizationID != "" {
			if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('app.current_organization_id',$2,true)`, actorID, organizationID); err != nil {
				return Document{}, err
			}
		}
		if err = tx.QueryRow(ctx, `UPDATE app.documents SET upload_completed_at=now(),sha256=$2 WHERE id=$1::uuid AND upload_completed_at IS NULL AND upload_expires_at>now() RETURNING upload_completed_at`, id, doc.SHA256).Scan(&doc.UploadCompletedAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				_ = tx.Rollback(ctx)
				current, readErr := s.readContext(ctx, id, actorID, organizationID)
				if readErr != nil {
					return Document{}, readErr
				}
				if !current.UploadCompletedAt.IsZero() && current.SHA256 == doc.SHA256 {
					return current, nil
				}
				return Document{}, errors.New("upload slot is expired or already unavailable")
			}
			return Document{}, err
		}
		if err = tx.Commit(ctx); err != nil {
			return Document{}, err
		}
		return doc, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, exists := s.items[id]
	if !exists {
		return Document{}, errors.New("document not found")
	}
	if !current.UploadCompletedAt.IsZero() {
		return current, nil
	}
	if !s.now().Before(current.UploadExpiresAt) {
		return Document{}, errors.New("upload slot has expired")
	}
	current.UploadCompletedAt = s.now()
	current.SHA256 = doc.SHA256
	s.items[id] = current
	return current, nil
}

func (s *Store) Get(id string) (Document, bool) {
	return s.getContext(context.Background(), id, "", "")
}

func (s *Store) getContext(ctx context.Context, id, actorID, organizationID string) (Document, bool) {
	doc, err := s.readContext(ctx, id, actorID, organizationID)
	return doc, err == nil
}
func (s *Store) ReadForTenant(ctx context.Context, id, actorID, organizationID string) (Document, error) {
	return s.readContext(ctx, id, actorID, organizationID)
}

func (s *Store) readContext(ctx context.Context, id, actorID, organizationID string) (Document, error) {
	if s == nil {
		return Document{}, errors.New("document store is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	if s.pool != nil {
		var doc Document
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return Document{}, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if actorID != "" || organizationID != "" {
			if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('app.current_organization_id',$2,true)`, actorID, organizationID); err != nil {
				return Document{}, err
			}
		}
		var scanned, completed, expires, lease *time.Time
		err = tx.QueryRow(ctx, `SELECT id::text, COALESCE(organization_id::text,''), uploaded_by::text, purpose, object_key, file_name, content_type, size_bytes, sha256, scan_state, retention_class, created_at, scanned_at,upload_completed_at,upload_expires_at,scan_attempts,scan_lease_until FROM app.documents WHERE id = $1::uuid`, id).
			Scan(&doc.ID, &doc.OrganizationID, &doc.UploadedBy, &doc.Purpose, &doc.ObjectKey, &doc.FileName, &doc.ContentType, &doc.SizeBytes, &doc.SHA256, &doc.ScanState, &doc.RetentionClass, &doc.CreatedAt, &scanned, &completed, &expires, &doc.ScanAttempts, &lease)
		if scanned != nil {
			doc.ScannedAt = *scanned
		}
		if completed != nil {
			doc.UploadCompletedAt = *completed
		}
		if expires != nil {
			doc.UploadExpiresAt = *expires
		}
		if lease != nil {
			doc.ScanLeaseUntil = *lease
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return Document{}, ErrNotFound
		}
		if err != nil {
			return Document{}, fmt.Errorf("read document: %w", err)
		}
		if organizationID != "" && doc.OrganizationID != organizationID {
			return Document{}, ErrNotFound
		}
		if err = tx.Commit(ctx); err != nil {
			return Document{}, err
		}
		return doc, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	doc, ok := s.items[id]
	if !ok || (organizationID != "" && doc.OrganizationID != organizationID) || (organizationID == "" && actorID != "" && doc.UploadedBy != actorID) {
		return Document{}, ErrNotFound
	}
	return doc, nil
}

func (s *Store) SignedDownload(ctx context.Context, id string, ttl time.Duration) (string, error) {
	return s.signedDownload(ctx, id, "", "", ttl)
}

func (s *Store) SignedDownloadForTenant(ctx context.Context, id, actorID, organizationID string, ttl time.Duration) (string, error) {
	return s.signedDownload(ctx, id, actorID, organizationID, ttl)
}

func (s *Store) signedDownload(ctx context.Context, id, actorID, organizationID string, ttl time.Duration) (string, error) {
	doc, err := s.readContext(ctx, id, actorID, organizationID)
	if err != nil {
		return "", err
	}
	if doc.ScanState != ScanClean {
		return "", ErrScanNotClean
	}
	return s.objects.SignedURL(ctx, doc.ObjectKey, ttl)
}

func (s *Store) insertUploadWithQuota(ctx context.Context, doc Document) error {
	if s.pool == nil {
		return errors.New("document database is not configured")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('app.current_organization_id',$2,true),pg_advisory_xact_lock(hashtextextended('document-upload-org:'||CASE WHEN $2='' THEN $1 ELSE $2 END,0))`, doc.UploadedBy, doc.OrganizationID); err != nil {
		return err
	}
	var userCount, organizationCount int
	if err = tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE uploaded_by=$2::uuid),count(*) FROM app.documents WHERE (organization_id=NULLIF($1,'')::uuid OR ($1='' AND organization_id IS NULL AND uploaded_by=$2::uuid)) AND upload_completed_at IS NULL AND upload_expires_at>now()`, doc.OrganizationID, doc.UploadedBy).Scan(&userCount, &organizationCount); err != nil {
		return err
	}
	if userCount >= 20 || organizationCount >= 100 {
		return errors.New("too many incomplete upload slots; complete or wait for existing slots to expire")
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app.documents (id, organization_id, uploaded_by, purpose, object_key, file_name, content_type, size_bytes, sha256, scan_state, retention_class, created_at,upload_completed_at,upload_expires_at) VALUES ($1::uuid, NULLIF($2,'')::uuid, $3::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12,$13,$14)`, doc.ID, doc.OrganizationID, doc.UploadedBy, doc.Purpose, doc.ObjectKey, doc.FileName, doc.ContentType, doc.SizeBytes, doc.SHA256, string(doc.ScanState), doc.RetentionClass, doc.CreatedAt, nullableDocumentTime(doc.UploadCompletedAt), nullableDocumentTime(doc.UploadExpiresAt)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func nullableDocumentTime(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value
}

func allowedType(contentType string) bool {
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "application/pdf", "image/jpeg", "image/png":
		return true
	default:
		return false
	}
}

// ErrContentMismatch means the file is not the PDF or image it claims to be.
var ErrContentMismatch = errors.New("this file is not a valid PDF, JPEG or PNG")

const signatureBytes = 8

func matchesType(contentType string, start []byte) bool {
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "application/pdf":
		return bytes.HasPrefix(start, []byte("%PDF-"))
	case "image/jpeg":
		return bytes.HasPrefix(start, []byte{0xff, 0xd8, 0xff})
	case "image/png":
		return bytes.HasPrefix(start, []byte("\x89PNG\r\n\x1a\n"))
	}
	return false
}

// prefixWriter keeps the first bytes of a stream and discards the rest.
type prefixWriter struct{ data []byte }

func (w *prefixWriter) Write(p []byte) (int, error) {
	if missing := signatureBytes - len(w.data); missing > 0 {
		w.data = append(w.data, p[:min(missing, len(p))]...)
	}
	return len(p), nil
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("00000000-0000-4000-8000-%012d", time.Now().UnixNano()%1_000_000_000_000)
	}
	// UUID-shaped identifiers keep the development and PostgreSQL repositories
	// interchangeable while retaining cryptographic randomness.
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type MemoryObjectStore struct {
	mu      sync.RWMutex
	objects map[string]memoryObject
}

type memoryObject struct {
	data        []byte
	contentType string
}

func NewMemoryObjectStore() *MemoryObjectStore {
	return &MemoryObjectStore{objects: make(map[string]memoryObject)}
}

func (s *MemoryObjectStore) Put(_ context.Context, key string, body io.Reader, size int64, contentType string) error {
	data, err := io.ReadAll(io.LimitReader(body, size+1))
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return errors.New("document does not match declared size")
	}
	s.mu.Lock()
	s.objects[key] = memoryObject{data: append([]byte(nil), data...), contentType: contentType}
	s.mu.Unlock()
	return nil
}

func (s *MemoryObjectStore) SignedURL(_ context.Context, key string, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		return "", errors.New("positive URL TTL is required")
	}
	s.mu.RLock()
	_, ok := s.objects[key]
	s.mu.RUnlock()
	if !ok {
		return "", errors.New("object not found")
	}
	return fmt.Sprintf("memory://%s?expires_in=%d", key, int(ttl.Seconds())), nil
}

func (s *MemoryObjectStore) SignedUploadURL(_ context.Context, key string, ttl time.Duration, _ string, _ int64) (string, error) {
	if ttl <= 0 {
		return "", errors.New("positive URL TTL is required")
	}
	return fmt.Sprintf("memory-upload://%s?expires_in=%d", key, int(ttl.Seconds())), nil
}

func (s *MemoryObjectStore) Head(_ context.Context, key string) (int64, string, error) {
	s.mu.RLock()
	data, ok := s.objects[key]
	s.mu.RUnlock()
	if !ok {
		return 0, "", errors.New("object not found")
	}
	return int64(len(data.data)), data.contentType, nil
}

type countingReader struct {
	io.Reader
	count int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.count += int64(n)
	return n, err
}

func validateMetadata(organizationID, actorID, purpose, fileName, retentionClass string) error {
	slug := func(value string, limit int) bool {
		if value == "" || len(value) > limit {
			return false
		}
		for _, r := range value {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
				continue
			}
			return false
		}
		return true
	}
	validOrg := slug(organizationID, 128) || (organizationID == "" && strings.HasPrefix(purpose, "identity_"))
	if !validOrg || !slug(actorID, 128) || !slug(purpose, 64) || !slug(retentionClass, 64) {
		return errors.New("organization, actor, purpose and retention class must be valid bounded identifiers")
	}
	if fileName == "" || !utf8.ValidString(fileName) || utf8.RuneCountInString(fileName) > 255 || strings.ContainsAny(fileName, "/\\") {
		return errors.New("enter a file name of at most 255 characters without path separators")
	}
	for _, r := range fileName {
		if unicode.IsControl(r) {
			return errors.New("file name cannot contain control characters")
		}
	}
	return nil
}

func (s *MemoryObjectStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	data, ok := s.objects[key]
	if !ok {
		return nil, errors.New("object not found")
	}
	return io.NopCloser(bytes.NewReader(append([]byte(nil), data.data...))), nil
}
