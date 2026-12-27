package auth

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"kredit/internal/platform/txcleanup"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Service is the authentication boundary consumed by the HTTP layer. Both
// the deterministic development store and the PostgreSQL implementation
// satisfy it, allowing persistence to be introduced without changing API
// handlers.
type Service interface {
	RequestOTP(identifier, channel, purpose string) (OTPChallenge, string, error)
	// RequestOTPFrom also limits what one caller (a network address) may send to
	// one contact, so a stranger cannot use up the contact's own allowance.
	RequestOTPFrom(client, identifier, channel, purpose string) (OTPChallenge, string, error)
	// ConfirmOTPForUser checks and consumes a code sent to a contact the named
	// person already has. It never creates a person or a session.
	ConfirmOTPForUser(userID, challengeID, code, channel, identifier, purpose string) error
	VerifyOTP(challengeID, code, deviceLabel string) (User, Session, string, error)
	VerifyOTPForTarget(challengeID, code, deviceLabel, channel, identifier, purpose string) (User, Session, string, error)
	VerifyAndAttachIdentifier(userID, challengeID, code, channel, identifier string) error
	FindOrCreateUser(identifier, channel string) (User, error)
	UserByID(userID string) (User, error)
	SessionFromToken(token string) (Session, User, error)
	RevokeSession(token string) error
	RevokeAllSessions(userID string) error
	BeginTOTPEnrollment(userID string) (MFAMethod, error)
	VerifyTOTP(userID, code string) error
	StepUpSession(token, code string) (Session, string, error)
	IsMFAEnrolled(userID string) bool
}

func (s *PostgresStore) VerifyAndAttachIdentifier(userID, challengeID, code, channel, identifier string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	identifier = NormalizeIdentifier(identifier)
	channel = strings.ToLower(strings.TrimSpace(channel))
	if userID == "" || identifier == "" || (channel != "email" && channel != "phone") {
		return errors.New("valid user and contact are required")
	}
	now := s.now()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, userID); err != nil {
		return fmt.Errorf("set contact verification context: %w", err)
	}
	// Serialise with suspension, and with another contact change by this person.
	var activeUser string
	if err = tx.QueryRow(ctx, `SELECT id::text FROM app.users WHERE id=$1::uuid AND status='active' FOR NO KEY UPDATE`, userID).Scan(&activeUser); errors.Is(err, pgx.ErrNoRows) {
		return errors.New("active account is required to change a contact")
	} else if err != nil {
		return fmt.Errorf("lock account for contact change: %w", err)
	}
	var targetType string
	var targetHash, codeHash []byte
	var attempts int
	var expires time.Time
	var consumed *time.Time
	var attachPurpose string
	if err = tx.QueryRow(ctx, `SELECT target_type,target_hash,code_hmac,attempt_count,expires_at,consumed_at,purpose FROM app.otp_challenges WHERE id=$1 FOR UPDATE`, challengeID).Scan(&targetType, &targetHash, &codeHash, &attempts, &expires, &consumed, &attachPurpose); err != nil {
		return errors.New("otp challenge is invalid or expired")
	}
	if attachPurpose != PurposeContactVerify {
		return errors.New("otp challenge was issued for a different purpose")
	}
	if consumed != nil || !now.Before(expires) || attempts >= 5 || targetType != channel || !equalBytes(targetHash, s.hashTargetBytes(channel, identifier)) {
		return errors.New("otp challenge is invalid or expired")
	}
	if _, err = tx.Exec(ctx, `UPDATE app.otp_challenges SET attempt_count=attempt_count+1 WHERE id=$1`, challengeID); err != nil {
		return err
	}
	if !s.codeMatches(codeHash, challengeID, attachPurpose, targetHash, code) {
		if err = tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit otp attempt: %w", err)
		}
		return errors.New("otp code is invalid")
	}
	column := "normalized_email"
	if channel == "phone" {
		column = "normalized_phone"
	}
	// Row security hides other people's accounts, so only the unique index can
	// say that the contact is taken.
	if _, err = tx.Exec(ctx, `UPDATE app.users SET `+column+`=$2 WHERE id=$1`, userID, identifier); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrContactTaken
		}
		return fmt.Errorf("attach verified contact: %w", err)
	}
	if _, err = tx.Exec(ctx, `UPDATE app.otp_challenges SET consumed_at=$2 WHERE id=$1`, challengeID, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

var ErrSessionUnavailable = errors.New("session storage is unavailable")

var _ Service = (*Store)(nil)

// PostgresStore persists authentication state. OTP targets and TOTP secrets
// are encrypted with a key derived from the deployment token hash key; only
// their HMACs are used for lookup and uniqueness checks.
type PostgresStore struct {
	pool          *pgxpool.Pool
	tokenKey      []byte
	otpKey        []byte
	encryptionKey []byte
	now           func() time.Time
}

var _ Service = (*PostgresStore)(nil)

func (s *PostgresStore) UserByID(userID string) (User, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, errors.New("user not found")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, userID); err != nil {
		return User{}, errors.New("user not found")
	}
	var user User
	var email, phone *string
	err = tx.QueryRow(ctx, `SELECT id::text,normalized_email,normalized_phone,COALESCE(display_name,''),status,created_at,COALESCE(last_authenticated_at,'epoch'::timestamptz) FROM app.users WHERE id=$1::uuid`, userID).Scan(&user.ID, &email, &phone, &user.DisplayName, &user.Status, &user.CreatedAt, &user.LastAuthenticatedAt)
	if err != nil {
		return User{}, errors.New("user not found")
	}
	if email != nil {
		user.Email = *email
	}
	if phone != nil {
		user.Phone = *phone
	}
	if err = tx.Commit(ctx); err != nil {
		return User{}, errors.New("user not found")
	}
	return user, nil
}

func NewPostgresStore(pool *pgxpool.Pool, tokenHashKey string) *PostgresStore {
	return NewPostgresStoreWithKeys(pool, tokenHashKey, tokenHashKey, tokenHashKey)
}

// NewPostgresStoreWithKeys refuses a missing key: saved codes, sessions and
// authenticator secrets must never be protected by a value anyone can read here.
func NewPostgresStoreWithKeys(pool *pgxpool.Pool, tokenHashKey, otpHMACKey, fieldEncryptionKey string) *PostgresStore {
	if tokenHashKey == "" || otpHMACKey == "" || fieldEncryptionKey == "" {
		panic("auth: session, code and field encryption keys are required")
	}
	derived := sha256.Sum256([]byte(fieldEncryptionKey))
	return &PostgresStore{pool: pool, tokenKey: []byte(tokenHashKey), otpKey: []byte(otpHMACKey), encryptionKey: derived[:], now: func() time.Time { return time.Now().UTC() }}
}

func (s *PostgresStore) RequestOTP(identifier, channel, purpose string) (OTPChallenge, string, error) {
	return s.RequestOTPFrom("", identifier, channel, purpose)
}

func (s *PostgresStore) RequestOTPFrom(client, identifier, channel, purpose string) (OTPChallenge, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	identifier = NormalizeIdentifier(identifier)
	channel = strings.ToLower(strings.TrimSpace(channel))
	purpose = strings.ToLower(strings.TrimSpace(purpose))
	if identifier == "" || (channel != "phone" && channel != "email") {
		return OTPChallenge{}, "", errors.New("valid identifier and channel are required")
	}
	if purpose == "" {
		purpose = PurposeLogin
	}
	if !knownPurpose(purpose) {
		return OTPChallenge{}, "", errUnknownPurpose
	}
	now := s.now()
	challengeID := uuid.NewString()
	var clientHash []byte
	if client != "" {
		clientHash = hmacDigest(s.otpKey, []byte("otp-client\x00"+client))
	}
	targetHash := s.hashTargetBytes(channel, identifier)
	code, err := randomOTP()
	if err != nil {
		return OTPChallenge{}, "", err
	}
	targetCiphertext, err := s.encrypt(targetPlace(challengeID), []byte(identifier))
	if err != nil {
		return OTPChallenge{}, "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OTPChallenge{}, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Serialize sends for the same target across API replicas so the cooldown
	// cannot be bypassed by concurrent requests.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(encode($1, 'hex'), 0))`, targetHash); err != nil {
		return OTPChallenge{}, "", fmt.Errorf("lock otp target: %w", err)
	}
	var cooldown bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM app.otp_challenges
			WHERE target_hash = $1 AND expires_at > $2 AND last_sent_at > $3
		)`, targetHash, now, now.Add(-30*time.Second)).Scan(&cooldown); err != nil {
		return OTPChallenge{}, "", fmt.Errorf("check otp cooldown: %w", err)
	}
	if cooldown {
		return OTPChallenge{}, "", errors.New("otp resend cooldown active")
	}
	// A code is only as strong as the number of guesses allowed against one
	// contact. Codes that were used successfully do not count.
	var all, own otpUse
	if err := tx.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(attempt_count),0),
			count(*) FILTER (WHERE client_hash=$3), COALESCE(sum(attempt_count) FILTER (WHERE client_hash=$3),0)
		FROM app.otp_challenges
		WHERE target_hash = $1 AND consumed_at IS NULL AND last_sent_at > $2`, targetHash, now.Add(-otpTargetWindow), clientHash).Scan(&all.sent, &all.wrong, &own.sent, &own.wrong); err != nil {
		return OTPChallenge{}, "", fmt.Errorf("check otp target budget: %w", err)
	}
	if otpLimited(all, own) {
		return OTPChallenge{}, "", ErrOTPTargetLimited
	}
	codeHash := boundCodeHash(s.otpKey, challengeID, purpose, targetHash, code)
	if _, err := tx.Exec(ctx, `
		INSERT INTO app.otp_challenges
			(id, target_type, target_hash, target_ciphertext, purpose, code_hmac, expires_at, last_sent_at, client_hash)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9)`, challengeID, channel, targetHash, targetCiphertext, purpose, codeHash, now.Add(10*time.Minute), now, clientHash); err != nil {
		return OTPChallenge{}, "", fmt.Errorf("create otp challenge: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return OTPChallenge{}, "", fmt.Errorf("commit otp challenge: %w", err)
	}
	return OTPChallenge{ID: challengeID, TargetType: channel, TargetHash: hex.EncodeToString(targetHash), TargetValue: identifier, Purpose: purpose, CodeHash: codeHash, ExpiresAt: now.Add(10 * time.Minute), LastSentAt: now}, code, nil
}

func (s *PostgresStore) VerifyOTP(challengeID, code, deviceLabel string) (User, Session, string, error) {
	return s.verifyOTP(challengeID, code, deviceLabel, "", "", PurposeLogin)
}

func (s *PostgresStore) VerifyOTPForTarget(challengeID, code, deviceLabel, channel, identifier, purpose string) (User, Session, string, error) {
	if channel == "" || identifier == "" {
		return User{}, Session{}, "", errors.New("otp target is required")
	}
	return s.verifyOTP(challengeID, code, deviceLabel, channel, identifier, purpose)
}

func (s *PostgresStore) verifyOTP(challengeID, code, deviceLabel, expectedChannel, expectedIdentifier, expectedPurpose string) (User, Session, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	now := s.now()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, Session{}, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var targetType, challengePurpose string
	var targetHash, targetCiphertext, codeHash []byte
	var attempts int
	var expiresAt time.Time
	var consumedAt *time.Time
	if err := tx.QueryRow(ctx, `
		SELECT target_type, target_hash, target_ciphertext, code_hmac, attempt_count, expires_at, consumed_at, purpose
		FROM app.otp_challenges WHERE id = $1 FOR UPDATE`, challengeID).Scan(&targetType, &targetHash, &targetCiphertext, &codeHash, &attempts, &expiresAt, &consumedAt, &challengePurpose); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, Session{}, "", errors.New("otp challenge is invalid or expired")
		}
		return User{}, Session{}, "", fmt.Errorf("load otp challenge: %w", err)
	}
	if consumedAt != nil || !now.Before(expiresAt) {
		return User{}, Session{}, "", errors.New("otp challenge is invalid or expired")
	}
	if expectedChannel != "" && !equalBytes(targetHash, s.hashTargetBytes(expectedChannel, expectedIdentifier)) {
		return User{}, Session{}, "", errors.New("otp challenge target mismatch")
	}
	if expectedPurpose != "" && challengePurpose != expectedPurpose {
		return User{}, Session{}, "", errors.New("otp challenge was issued for a different purpose")
	}
	if attempts >= 5 {
		return User{}, Session{}, "", errors.New("otp challenge is locked")
	}
	if _, err := tx.Exec(ctx, `UPDATE app.otp_challenges SET attempt_count = attempt_count + 1 WHERE id = $1`, challengeID); err != nil {
		return User{}, Session{}, "", fmt.Errorf("record otp attempt: %w", err)
	}
	if !s.codeMatches(codeHash, challengeID, challengePurpose, targetHash, code) {
		if err := tx.Commit(ctx); err != nil {
			return User{}, Session{}, "", fmt.Errorf("commit otp attempt: %w", err)
		}
		return User{}, Session{}, "", errors.New("otp code is invalid")
	}
	identifierBytes, err := s.decrypt(targetPlace(challengeID), targetCiphertext)
	if err != nil {
		return User{}, Session{}, "", errors.New("otp challenge target is unavailable")
	}
	identifier := string(identifierBytes)
	user, err := s.findOrCreateUserTx(ctx, tx, identifier, targetType, now)
	if err != nil {
		return User{}, Session{}, "", err
	}
	if user.Status != "active" {
		return User{}, Session{}, "", errors.New("user is inactive")
	}
	if _, err := tx.Exec(ctx, `UPDATE app.otp_challenges SET consumed_at = $2 WHERE id = $1`, challengeID, now); err != nil {
		return User{}, Session{}, "", fmt.Errorf("consume otp challenge: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, user.ID); err != nil {
		return User{}, Session{}, "", fmt.Errorf("set auth context: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE app.users SET last_authenticated_at = $2 WHERE id = $1`, user.ID, now); err != nil {
		return User{}, Session{}, "", fmt.Errorf("update authenticated user: %w", err)
	}
	token, err := randomToken()
	if err != nil {
		return User{}, Session{}, "", err
	}
	var session Session
	if err := tx.QueryRow(ctx, `
		INSERT INTO app.sessions (user_id, token_hash, device_label, authentication_level, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id::text, created_at, expires_at`, user.ID, s.hashTokenBytes(token), strings.TrimSpace(deviceLabel), AAL1, now, now.Add(30*24*time.Hour)).Scan(&session.ID, &session.CreatedAt, &session.ExpiresAt); err != nil {
		return User{}, Session{}, "", fmt.Errorf("create session: %w", err)
	}
	session.UserID, session.AuthenticationLevel, session.DeviceLabel = user.ID, AAL1, strings.TrimSpace(deviceLabel)
	if err := tx.Commit(ctx); err != nil {
		return User{}, Session{}, "", fmt.Errorf("commit otp verification: %w", err)
	}
	return user, session, token, nil
}

func (s *PostgresStore) ConfirmOTPForUser(userID, challengeID, code, channel, identifier, purpose string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	identifier = NormalizeIdentifier(identifier)
	channel = strings.ToLower(strings.TrimSpace(channel))
	if userID == "" || identifier == "" || purpose == "" || (channel != "phone" && channel != "email") {
		return errInvalidChallenge
	}
	now := s.now()
	tx, err := s.beginUserTx(ctx, userID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var savedPurpose string
	var targetHash, codeHash []byte
	var attempts int
	var expires time.Time
	var consumed *time.Time
	if err = tx.QueryRow(ctx, `SELECT target_hash,code_hmac,attempt_count,expires_at,consumed_at,purpose FROM app.otp_challenges WHERE id=$1 FOR UPDATE`, challengeID).Scan(&targetHash, &codeHash, &attempts, &expires, &consumed, &savedPurpose); errors.Is(err, pgx.ErrNoRows) {
		return errInvalidChallenge
	} else if err != nil {
		return fmt.Errorf("load otp challenge: %w", err)
	}
	if consumed != nil || !now.Before(expires) || attempts >= 5 || savedPurpose != purpose || !equalBytes(targetHash, s.hashTargetBytes(channel, identifier)) {
		return errInvalidChallenge
	}
	matched := s.codeMatches(codeHash, challengeID, savedPurpose, targetHash, code)
	var usedAt *time.Time
	if matched {
		usedAt = &now
	}
	if _, err = tx.Exec(ctx, `UPDATE app.otp_challenges SET attempt_count=attempt_count+1,consumed_at=$2 WHERE id=$1`, challengeID, usedAt); err != nil {
		return fmt.Errorf("record otp attempt: %w", err)
	}
	var belongs bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.users WHERE id=$1::uuid AND status='active' AND CASE WHEN $2='email' THEN normalized_email ELSE normalized_phone END=$3)`, userID, channel, identifier).Scan(&belongs); err != nil {
		return fmt.Errorf("check verified contact: %w", err)
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit otp attempt: %w", err)
	}
	if !matched || !belongs {
		return errors.New("otp code is invalid")
	}
	return nil
}

func (s *PostgresStore) FindOrCreateUser(identifier, channel string) (User, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	identifier = NormalizeIdentifier(identifier)
	channel = strings.ToLower(strings.TrimSpace(channel))
	if identifier == "" || (channel != "phone" && channel != "email") {
		return User{}, errors.New("valid identifier and channel are required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	user, err := s.findOrCreateUserTx(ctx, tx, identifier, channel, s.now())
	if err != nil {
		return User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, fmt.Errorf("commit user: %w", err)
	}
	return user, nil
}

func (s *PostgresStore) findOrCreateUserTx(ctx context.Context, tx pgx.Tx, identifier, channel string, now time.Time) (User, error) {
	var user User
	var email, phone, displayName, status string
	if err := tx.QueryRow(ctx, `SELECT id::text, COALESCE(normalized_email,''), COALESCE(normalized_phone,''), COALESCE(display_name,''), status, created_at, COALESCE(last_authenticated_at, 'epoch') FROM app.find_or_create_user($1, $2, $3)`, channel, identifier, now).Scan(&user.ID, &email, &phone, &displayName, &status, &user.CreatedAt, &user.LastAuthenticatedAt); err != nil {
		return User{}, fmt.Errorf("find or create user: %w", err)
	}
	user.Email, user.Phone, user.DisplayName, user.Status = email, phone, displayName, status
	if user.LastAuthenticatedAt.Equal(time.Unix(0, 0).UTC()) {
		user.LastAuthenticatedAt = time.Time{}
	}
	return user, nil
}

func (s *PostgresStore) SessionFromToken(token string) (session Session, user User, retErr error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var email, phone, displayName, status string
	var revokedAt *time.Time
	if err := s.pool.QueryRow(ctx, `
		SELECT session_id::text, user_id::text, authentication_level, COALESCE(device_label,''), session_created_at, session_expires_at, session_last_seen_at, session_revoked_at,
		       COALESCE(email,''), COALESCE(phone,''), COALESCE(display_name,''), user_status, user_created_at, COALESCE(last_authenticated_at, 'epoch')
		FROM app.session_by_token_hash($1)`, s.hashTokenBytes(token)).Scan(&session.ID, &session.UserID, &session.AuthenticationLevel, &session.DeviceLabel, &session.CreatedAt, &session.ExpiresAt, &session.LastSeenAt, &revokedAt, &email, &phone, &displayName, &status, &user.CreatedAt, &user.LastAuthenticatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Session{}, User{}, errors.New("session is invalid or expired")
		}
		return Session{}, User{}, fmt.Errorf("%w: %v", ErrSessionUnavailable, err)
	}
	now := s.now()
	if revokedAt != nil || !now.Before(session.ExpiresAt) || status != "active" {
		return Session{}, User{}, errors.New("session is invalid or expired")
	}
	// Both deadlines apply: the absolute lifetime above and the idle deadline
	// here, as README section 21.2 requires.
	lastSeen := session.LastSeenAt
	if lastSeen.IsZero() {
		lastSeen = session.CreatedAt
	}
	if now.Sub(lastSeen) >= sessionIdleTimeout {
		return Session{}, User{}, errors.New("session is invalid or expired")
	}
	user.ID, user.Email, user.Phone, user.DisplayName, user.Status = session.UserID, email, phone, displayName, status
	tx, err := s.beginUserTx(ctx, user.ID)
	if err != nil {
		return Session{}, User{}, fmt.Errorf("%w: %v", ErrSessionUnavailable, err)
	}
	defer txcleanup.Finish(ctx, tx, &retErr)
	var verifiedAt *time.Time
	if err := tx.QueryRow(ctx, `SELECT mfa_verified_at FROM app.sessions WHERE id = $1`, session.ID).Scan(&verifiedAt); err != nil {
		return Session{}, User{}, fmt.Errorf("%w: %v", ErrSessionUnavailable, err)
	}
	if verifiedAt != nil {
		session.MFAVerifiedAt = verifiedAt.UTC()
	}
	// Do not report an idle-deadline refresh until its transaction commits.
	refresh := now.Sub(lastSeen) >= sessionIdleRefresh
	if refresh {
		if _, err := tx.Exec(ctx, `SELECT app.touch_session($1, $2)`, session.ID, now); err != nil {
			return Session{}, User{}, fmt.Errorf("%w: %v", ErrSessionUnavailable, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Session{}, User{}, fmt.Errorf("%w: %v", ErrSessionUnavailable, err)
	}
	if refresh {
		session.LastSeenAt = now
	}
	if user.LastAuthenticatedAt.Equal(time.Unix(0, 0).UTC()) {
		user.LastAuthenticatedAt = time.Time{}
	}
	return session, user, nil
}

func (s *PostgresStore) RevokeSession(token string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, user, err := s.SessionFromToken(token)
	if err != nil {
		return err
	}
	tx, err := s.beginUserTx(ctx, user.ID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE app.sessions SET revoked_at = $2 WHERE id = $1`, session.ID, s.now()); err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit session revocation: %w", err)
	}
	return nil
}

func (s *PostgresStore) RevokeAllSessions(userID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tx, err := s.beginUserTx(ctx, userID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `UPDATE app.sessions SET revoked_at=$2 WHERE user_id=$1 AND revoked_at IS NULL`, userID, s.now()); err != nil {
		return fmt.Errorf("revoke sessions: %w", err)
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) BeginTOTPEnrollment(userID string) (MFAMethod, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if strings.TrimSpace(userID) == "" {
		return MFAMethod{}, errors.New("verified MFA already exists or enrollment is unavailable")
	}
	secretBytes := make([]byte, 20)
	if _, err := rand.Read(secretBytes); err != nil {
		return MFAMethod{}, err
	}
	secret := base32NoPadding(secretBytes)
	ciphertext, err := s.encrypt(mfaPlace(userID), []byte(secret))
	if err != nil {
		return MFAMethod{}, err
	}
	tx, err := s.beginUserTx(ctx, userID)
	if err != nil {
		return MFAMethod{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var activeUser string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM app.users WHERE id=$1::uuid AND status='active' FOR SHARE`, userID).Scan(&activeUser); err != nil {
		return MFAMethod{}, errors.New("active account is required for MFA enrollment")
	}
	var method MFAMethod
	if err := tx.QueryRow(ctx, `
		INSERT INTO app.mfa_methods (user_id, method_type, secret_ciphertext)
		VALUES ($1, 'totp', $2)
        ON CONFLICT (user_id,method_type) WHERE revoked_at IS NULL
        DO UPDATE SET secret_ciphertext=EXCLUDED.secret_ciphertext,failed_attempts=0,locked_until=NULL
        WHERE app.mfa_methods.verified_at IS NULL
		RETURNING id::text, user_id::text, method_type`, userID, ciphertext).Scan(&method.ID, &method.UserID, &method.Type); err != nil {
		return MFAMethod{}, errors.New("verified MFA already exists or enrollment is unavailable")
	}
	if err := tx.Commit(ctx); err != nil {
		return MFAMethod{}, fmt.Errorf("commit mfa enrollment: %w", err)
	}
	method.Secret = secret
	return method, nil
}

// VerifyTOTP throttles per account. The row is locked for the whole check so
// concurrent guesses cannot each read the same attempt count and slip past the
// limit together.
func (s *PostgresStore) VerifyTOTP(userID, code string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var methodID string
	var ciphertext []byte
	var revokedAt, lockedUntil *time.Time
	var failedAttempts int
	var lastUsedCounter *int64
	tx, err := s.beginUserTx(ctx, userID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var activeUser string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM app.users WHERE id=$1::uuid AND status='active' FOR SHARE`, userID).Scan(&activeUser); err != nil {
		return errors.New("active account is required for MFA enrollment")
	}
	if err := tx.QueryRow(ctx, `SELECT id::text, secret_ciphertext, revoked_at, failed_attempts, locked_until, last_used_counter FROM app.mfa_methods WHERE user_id = $1 AND method_type = 'totp' ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, userID).Scan(&methodID, &ciphertext, &revokedAt, &failedAttempts, &lockedUntil, &lastUsedCounter); err != nil || revokedAt != nil {
		return errors.New("mfa method is not enrolled")
	}
	now := s.now()
	if lockedUntil != nil && now.Before(*lockedUntil) {
		return ErrMFALocked
	}
	secret, decryptErr := s.decrypt(mfaPlace(userID), ciphertext)
	counter, matched := matchingTOTPCounter(string(secret), strings.TrimSpace(code), now)
	if decryptErr != nil || !matched || (lastUsedCounter != nil && counter <= *lastUsedCounter) {
		locked := failedAttempts+1 >= mfaMaxFailedAttempts
		nextAttempts := failedAttempts + 1
		var nextLock any
		if locked {
			nextAttempts = 0
			nextLock = now.Add(mfaLockDuration)
		}
		if _, execErr := tx.Exec(ctx, `UPDATE app.mfa_methods SET failed_attempts = $2, locked_until = $3 WHERE id = $1::uuid`, methodID, nextAttempts, nextLock); execErr != nil {
			return fmt.Errorf("record mfa attempt: %w", execErr)
		}
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return fmt.Errorf("commit mfa attempt: %w", commitErr)
		}
		if locked {
			return ErrMFALocked
		}
		return errors.New("mfa code is invalid")
	}
	if _, err := tx.Exec(ctx, `UPDATE app.mfa_methods SET verified_at = $2, last_used_at = $2, last_used_counter = $3, failed_attempts = 0, locked_until = NULL WHERE user_id = $1 AND method_type = 'totp' AND revoked_at IS NULL`, userID, now, counter); err != nil {
		return fmt.Errorf("verify mfa method: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit mfa verification: %w", err)
	}
	return nil
}

func (s *PostgresStore) StepUpSession(token, code string) (Session, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Session{}, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var session Session
	var userID string
	if err = tx.QueryRow(ctx, `SELECT session_id::text,user_id::text,authentication_level,COALESCE(device_label,''),session_created_at,session_expires_at,session_last_seen_at FROM app.session_by_token_hash($1) WHERE user_status='active'`, s.hashTokenBytes(token)).Scan(&session.ID, &userID, &session.AuthenticationLevel, &session.DeviceLabel, &session.CreatedAt, &session.ExpiresAt, &session.LastSeenAt); err != nil {
		return Session{}, "", errors.New("session not found")
	}
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, userID); err != nil {
		return Session{}, "", err
	}
	var activeUser string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM app.users WHERE id=$1::uuid AND status='active' FOR SHARE`, userID).Scan(&activeUser); err != nil {
		return Session{}, "", errors.New("session not found")
	}
	now := s.now()
	// Every path that takes both locks takes the verification method before the
	// session: account recovery does the same, so the two cannot deadlock.
	var methodID string
	var ciphertext []byte
	var methodRevokedAt, lockedUntil *time.Time
	var lastUsedCounter *int64
	var failedAttempts int
	if err = tx.QueryRow(ctx, `SELECT id::text,secret_ciphertext,revoked_at,failed_attempts,locked_until,last_used_counter FROM app.mfa_methods WHERE user_id=$1::uuid AND method_type='totp' ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, userID).Scan(&methodID, &ciphertext, &methodRevokedAt, &failedAttempts, &lockedUntil, &lastUsedCounter); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Session{}, "", err
	}
	enrolled := err == nil && methodRevokedAt == nil
	var revokedAt *time.Time
	if err = tx.QueryRow(ctx, `SELECT revoked_at FROM app.sessions WHERE id=$1::uuid AND token_hash=$2 FOR UPDATE`, session.ID, s.hashTokenBytes(token)).Scan(&revokedAt); err != nil || revokedAt != nil || !now.Before(session.ExpiresAt) || now.Sub(session.LastSeenAt) >= sessionIdleTimeout {
		return Session{}, "", errors.New("session not found")
	}
	if !enrolled {
		return Session{}, "", errors.New("mfa method is not enrolled")
	}
	if lockedUntil != nil && now.Before(*lockedUntil) {
		return Session{}, "", ErrMFALocked
	}
	secret, decryptErr := s.decrypt(mfaPlace(userID), ciphertext)
	counter, matched := matchingTOTPCounter(string(secret), strings.TrimSpace(code), now)
	if decryptErr != nil || !matched || (lastUsedCounter != nil && counter <= *lastUsedCounter) {
		locked := failedAttempts+1 >= mfaMaxFailedAttempts
		nextAttempts := failedAttempts + 1
		var nextLock any
		if locked {
			nextAttempts, nextLock = 0, now.Add(mfaLockDuration)
		}
		if _, updateErr := tx.Exec(ctx, `UPDATE app.mfa_methods SET failed_attempts=$2,locked_until=$3 WHERE id=$1::uuid`, methodID, nextAttempts, nextLock); updateErr != nil {
			return Session{}, "", updateErr
		}
		if err = tx.Commit(ctx); err != nil {
			return Session{}, "", err
		}
		if locked {
			return Session{}, "", ErrMFALocked
		}
		return Session{}, "", errors.New("mfa code is invalid or was already used")
	}
	newToken, err := randomToken()
	if err != nil {
		return Session{}, "", err
	}
	newSession := Session{ID: newID(), UserID: userID, AuthenticationLevel: AAL2, MFAVerifiedAt: now, DeviceLabel: session.DeviceLabel, CreatedAt: now, ExpiresAt: session.ExpiresAt, LastSeenAt: now}
	if _, err = tx.Exec(ctx, `UPDATE app.mfa_methods SET verified_at=$2,last_used_at=$2,last_used_counter=$3,failed_attempts=0,locked_until=NULL WHERE id=$1::uuid`, methodID, now, counter); err != nil {
		return Session{}, "", err
	}
	if _, err = tx.Exec(ctx, `UPDATE app.sessions SET revoked_at=$2 WHERE id=$1::uuid`, session.ID, now); err != nil {
		return Session{}, "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app.sessions(id,user_id,token_hash,device_label,authentication_level,mfa_verified_at,created_at,expires_at,last_seen_at) VALUES($1::uuid,$2::uuid,$3,$4,$5,$6,$6,$7,$6)`, newSession.ID, userID, s.hashTokenBytes(newToken), newSession.DeviceLabel, AAL2, now, newSession.ExpiresAt); err != nil {
		return Session{}, "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return Session{}, "", err
	}
	return newSession, newToken, nil
}

func (s *PostgresStore) IsMFAEnrolled(userID string) bool {
	enrolled, err := s.IsMFAEnrolledErr(userID)
	return err == nil && enrolled
}

func (s *PostgresStore) IsMFAEnrolledErr(userID string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tx, err := s.beginUserTx(ctx, userID)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var enrolled bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app.mfa_methods WHERE user_id = $1 AND method_type = 'totp' AND verified_at IS NOT NULL AND revoked_at IS NULL)`, userID).Scan(&enrolled); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return enrolled, nil
}

func (s *PostgresStore) beginUserTx(ctx context.Context, userID string) (pgx.Tx, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("set auth context: %w", err)
	}
	return tx, nil
}

// codeMatches accepts codes saved by the previous release for the few minutes
// they stay valid; those digests are 32 bytes and carry no version byte.
func (s *PostgresStore) codeMatches(saved []byte, challengeID, purpose string, targetHash []byte, code string) bool {
	code = strings.TrimSpace(code)
	if len(saved) == sha256.Size {
		return hmacEqual(saved, hmacDigest(s.otpKey, []byte(code)))
	}
	return hmacEqual(saved, boundCodeHash(s.otpKey, challengeID, purpose, targetHash, code))
}
func (s *PostgresStore) hashTargetBytes(channel, identifier string) []byte {
	return hmacDigest(s.otpKey, []byte(targetKey(channel, identifier)))
}
func (s *PostgresStore) hashTokenBytes(token string) []byte {
	return hmacDigest(s.tokenKey, []byte(token))
}

func hmacDigest(key, value []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(value)
	return mac.Sum(nil)
}

func hmacEqual(left, right []byte) bool  { return hmac.Equal(left, right) }
func equalBytes(left, right []byte) bool { return hmac.Equal(left, right) }

// Values are sealed to the row that holds them, so one copied into another
// person's row does not open. The k1 and unprefixed forms are older saved data.
var (
	authCipherPrefix = []byte("k1:auth:")
	boundCipher      = []byte("k2:auth:")
)

func targetPlace(challengeID string) string {
	return "otp_challenges.target_ciphertext:" + strings.ToLower(challengeID)
}
func mfaPlace(userID string) string {
	return "mfa_methods.secret_ciphertext:" + strings.ToLower(userID)
}

func (s *PostgresStore) encrypt(place string, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(s.encryptionKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nonce, nonce, plaintext, append(append([]byte(nil), boundCipher...), place...))
	return append(append([]byte(nil), boundCipher...), sealed...), nil
}

func (s *PostgresStore) decrypt(place string, ciphertext []byte) ([]byte, error) {
	var aad []byte
	data := ciphertext
	if bytes.HasPrefix(ciphertext, boundCipher) {
		aad = append(append([]byte(nil), boundCipher...), place...)
		data = ciphertext[len(boundCipher):]
	} else if bytes.HasPrefix(ciphertext, authCipherPrefix) {
		aad = authCipherPrefix
		data = ciphertext[len(authCipherPrefix):]
	}
	block, err := aes.NewCipher(s.encryptionKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(data) < gcm.NonceSize() {
		return nil, errors.New("invalid ciphertext")
	}
	nonce, payload := data[:gcm.NonceSize()], data[gcm.NonceSize():]
	return gcm.Open(nil, nonce, payload, aad)
}

// base32NoPadding is kept local so the adapter never exposes raw key material
// in SQL or logs; the returned value is only sent to the enrollment client.
func base32NoPadding(value []byte) string {
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(value)
}
