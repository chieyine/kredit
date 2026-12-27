package usercontrol

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"kredit/internal/access"
	"kredit/internal/auth"
	"kredit/internal/db"
	"kredit/internal/platform/paging"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	RecoveryPendingVerification = "PENDING_VERIFICATION"
	RecoveryPendingReview       = "PENDING_REVIEW"
	RecoveryCoolingOff          = "COOLING_OFF"
	RecoveryCompleted           = "COMPLETED"
)

type RecoveryRequest struct {
	// undelivered marks an approval whose private link was never confirmed sent.
	undelivered            bool
	ID                     string            `json:"id"`
	TargetUserID           string            `json:"target_user_id,omitempty"`
	State                  string            `json:"state"`
	RequestedChannel       string            `json:"requested_channel"`
	RiskFacts              map[string]string `json:"risk_facts,omitempty"`
	IndependentFactorCount int               `json:"independent_factor_count"`
	ReviewerUserID         string            `json:"reviewer_user_id,omitempty"`
	ReviewReason           string            `json:"review_reason,omitempty"`
	CoolingOffUntil        time.Time         `json:"cooling_off_until,omitzero"`
	ExpiresAt              time.Time         `json:"expires_at"`
	Version                int64             `json:"version"`
	CreatedAt              time.Time         `json:"created_at"`
}

type PrivacyRequest struct {
	ID               string    `json:"id"`
	RequesterUserID  string    `json:"requester_user_id"`
	OrganizationID   string    `json:"organization_id,omitempty"`
	RequestType      string    `json:"request_type"`
	State            string    `json:"state"`
	IdentityVerified time.Time `json:"identity_verified_at,omitzero"`
	DueAt            time.Time `json:"due_at"`
	Details          string    `json:"details,omitempty"`
	DecisionReason   string    `json:"decision_reason,omitempty"`
	RetentionOutcome string    `json:"retention_outcome,omitempty"`
	LegalHoldApplies bool      `json:"legal_hold_applies"`
	DecidedBy        string    `json:"decided_by,omitempty"`
	SecondApprovedBy string    `json:"second_approved_by,omitempty"`
	Version          int64     `json:"version"`
	CreatedAt        time.Time `json:"created_at"`
	CompletedAt      time.Time `json:"completed_at,omitzero"`
	ExportReference  string    `json:"export_reference,omitempty"`
	ExportExpiresAt  time.Time `json:"export_expires_at,omitzero"`
	CompletionReason string    `json:"completion_reason,omitempty"`
}

type Store struct {
	recoveryDelivery func(context.Context, RecoveryRequest, string) error
	recoveryReset    func(string) error
	mu               sync.Mutex
	pool             controlDatabase
	secret           []byte
	now              func() time.Time
	users            map[string]string
	recoveries       map[string]*RecoveryRequest
	evidence         map[string]map[string]bool
	codes            map[string]map[string]bool
	capabilities     map[string]string
	privacy          map[string]*PrivacyRequest
	restrictions     map[string]bool
	rate             map[string][]time.Time
}

type controlDatabase interface {
	Begin(context.Context) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func NewStore(secret string) *Store {
	return &Store{secret: []byte(secret), now: func() time.Time { return time.Now().UTC() }, users: map[string]string{}, recoveries: map[string]*RecoveryRequest{}, evidence: map[string]map[string]bool{}, codes: map[string]map[string]bool{}, capabilities: map[string]string{}, privacy: map[string]*PrivacyRequest{}, restrictions: map[string]bool{}, rate: map[string][]time.Time{}}
}

func NewPostgresStore(pool *pgxpool.Pool, secret string) *Store {
	s := NewStore(secret)
	s.pool = &db.ScopedDatabase{Pool: pool}
	return s
}

func (s *Store) BindUser(userID, email, phone string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for identifier, owner := range s.users {
		if owner == userID {
			delete(s.users, identifier)
		}
	}
	if email != "" {
		s.users[normalize(email)] = userID
	}
	if phone != "" {
		s.users[normalize(phone)] = userID
	}
}

func (s *Store) GenerateRecoveryCodes(ctx context.Context, userID string) ([]string, error) {
	ctx = db.WithTenantContext(ctx, userID, "")
	if userID == "" {
		return nil, errors.New("user is required")
	}
	codes := make([]string, 10)
	for i := range codes {
		code, err := randomReadableCode()
		if err != nil {
			return nil, fmt.Errorf("generate recovery code: %w", err)
		}
		codes[i] = code
	}
	if s.pool != nil {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err = tx.Exec(ctx, `SELECT id FROM app.users WHERE id=$1::uuid FOR UPDATE`, userID); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.account_recovery_codes SET state='REVOKED' WHERE user_id=$1::uuid AND state='ACTIVE'`, userID); err != nil {
			return nil, err
		}
		for _, code := range codes {
			h := s.digest(code)
			if _, err = tx.Exec(ctx, `INSERT INTO app.account_recovery_codes(user_id,code_hash,code_hint,expires_at) VALUES($1::uuid,$2,$3,$4)`, userID, h, code[len(code)-4:], s.now().Add(365*24*time.Hour)); err != nil {
				return nil, err
			}
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, err
		}
		return codes, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	active := map[string]bool{}
	for _, code := range codes {
		active[hex.EncodeToString(s.digest(code))] = true
	}
	s.codes[userID] = active
	return codes, nil
}

// RequestRecovery deliberately returns an empty ID for an unknown identifier.
// HTTP callers always send the same response, preventing account enumeration.
func (s *Store) RequestRecovery(ctx context.Context, identifier, channel, fingerprint string) (string, error) {
	identifier, channel = auth.NormalizeIdentifier(identifier), strings.ToLower(strings.TrimSpace(channel))
	if identifier == "" || (channel != "email" && channel != "phone") {
		return "", errors.New("recovery request is invalid")
	}
	if s.pool != nil {
		var attempts int
		if err := s.pool.QueryRow(ctx, `INSERT INTO app.account_recovery_rate_limits(fingerprint_hash) VALUES($1) ON CONFLICT(fingerprint_hash) DO UPDATE SET attempt_count=CASE WHEN app.account_recovery_rate_limits.window_started_at<now()-interval '1 hour' THEN 1 ELSE app.account_recovery_rate_limits.attempt_count+1 END,window_started_at=CASE WHEN app.account_recovery_rate_limits.window_started_at<now()-interval '1 hour' THEN now() ELSE app.account_recovery_rate_limits.window_started_at END RETURNING attempt_count`, s.digest(fingerprint)).Scan(&attempts); err != nil {
			return "", err
		}
		if attempts > 5 {
			return "", nil
		}
		var userID string
		if err := s.pool.QueryRow(ctx, `SELECT user_id::text FROM app.recovery_account($1,$2)`, identifier, channel).Scan(&userID); errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		} else if err != nil {
			return "", err
		}
		ctx = db.WithTenantContext(ctx, userID, "")
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return "", err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err = tx.Exec(ctx, `WITH expired AS (
			UPDATE app.account_recovery_requests SET state='EXPIRED',version=version+1,updated_at=now()
			WHERE target_user_id=$1::uuid AND state IN ('PENDING_VERIFICATION','PENDING_REVIEW','COOLING_OFF','APPROVED') AND expires_at<=now() RETURNING id)
			INSERT INTO app.account_recovery_events(request_id,event_type,actor_reference) SELECT id,'account.recovery_expired','system:expiry' FROM expired`, userID); err != nil {
			return "", err
		}
		var id string
		err = tx.QueryRow(ctx, `INSERT INTO app.account_recovery_requests(target_user_id,requested_channel,request_fingerprint,risk_facts) VALUES($1::uuid,$2,$3,$4) ON CONFLICT(target_user_id) WHERE state IN ('PENDING_VERIFICATION','PENDING_REVIEW','COOLING_OFF','APPROVED') DO NOTHING RETURNING id::text`, userID, channel, s.digest(fingerprint), jsonBytes(map[string]string{"request_channel": channel})).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			// Repeat the private instructions when the first delivery was lost, or
			// send them to the person's other verified contact. recovery_account has
			// already matched this contact to the account.
			err = tx.QueryRow(ctx, `SELECT id::text FROM app.account_recovery_requests WHERE target_user_id=$1::uuid AND state='PENDING_VERIFICATION' AND expires_at>now()`, userID).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", nil
			}
			if err != nil {
				return "", err
			}
			return id, tx.Commit(ctx)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO app.account_recovery_events(request_id,event_type,actor_reference) VALUES($1::uuid,'account.recovery_requested','public:self-service')`, id)
		}
		if err != nil {
			return "", err
		}
		return id, tx.Commit(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := hex.EncodeToString(s.digest(fingerprint))
	cutoff := s.now().Add(-time.Hour)
	for saved, times := range s.rate {
		if len(times) == 0 || !times[len(times)-1].After(cutoff) {
			delete(s.rate, saved)
		}
	}
	kept := s.rate[key][:0]
	for _, at := range s.rate[key] {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	kept = append(kept, s.now())
	s.rate[key] = kept
	if len(kept) > 5 {
		return "", nil
	}
	userID := s.users[identifier]
	if userID == "" {
		return "", nil
	}
	for _, r := range s.recoveries {
		if r.TargetUserID == userID && (r.State == RecoveryPendingVerification || r.State == RecoveryPendingReview || r.State == RecoveryCoolingOff) {
			if !s.now().Before(r.ExpiresAt) {
				r.State = "EXPIRED"
				r.Version++
				continue
			}
			if r.State == RecoveryPendingVerification {
				return r.ID, nil
			}
			return "", nil
		}
	}
	id, err := randomID()
	if err != nil {
		return "", fmt.Errorf("generate recovery id: %w", err)
	}
	now := s.now()
	s.recoveries[id] = &RecoveryRequest{ID: id, TargetUserID: userID, State: RecoveryPendingVerification, RequestedChannel: channel, RiskFacts: map[string]string{"request_channel": channel}, ExpiresAt: now.Add(7 * 24 * time.Hour), Version: 1, CreatedAt: now}
	s.evidence[id] = map[string]bool{}
	return id, nil
}

func (s *Store) AddRecoveryEvidence(ctx context.Context, requestID, factor, proof string) (RecoveryRequest, error) {
	valid := map[string]bool{"recovery_code": true, "verified_email": true, "verified_phone": true, "existing_mfa": true, "business_evidence": true, "manual_identity": true}
	if !valid[factor] || proof == "" {
		return RecoveryRequest{}, errors.New("recovery verification is incomplete")
	}
	if s.pool != nil {
		return s.addRecoveryEvidencePG(ctx, requestID, factor, proof)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.recoveries[requestID]
	if r == nil || r.State != RecoveryPendingVerification || !s.now().Before(r.ExpiresAt) {
		return RecoveryRequest{}, errors.New("recovery request is invalid")
	}
	if s.evidence[requestID][factor] {
		return RecoveryRequest{}, errors.New("recovery evidence was already used")
	}
	if factor == "recovery_code" {
		h := hex.EncodeToString(s.digest(proof))
		if !s.codes[r.TargetUserID][h] {
			return RecoveryRequest{}, errors.New("recovery code is invalid")
		}
		delete(s.codes[r.TargetUserID], h)
	}
	s.evidence[requestID][factor] = true
	r.IndependentFactorCount = len(s.evidence[requestID])
	r.Version++
	if r.IndependentFactorCount >= 2 && !onlyPhone(s.evidence[requestID]) {
		r.State = RecoveryPendingReview
	}
	return cloneRecovery(*r), nil
}

func (s *Store) addRecoveryEvidencePG(ctx context.Context, requestID, factor, proof string) (RecoveryRequest, error) {
	ctx, scopeErr := s.recoveryContext(ctx, requestID)
	if scopeErr != nil {
		return RecoveryRequest{}, scopeErr
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RecoveryRequest{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	r, err := loadRecovery(ctx, tx, requestID, true)
	if err != nil || r.State != RecoveryPendingVerification || !s.now().Before(r.ExpiresAt) {
		return RecoveryRequest{}, errors.New("recovery request is invalid")
	}
	if factor == "recovery_code" {
		var codeID string
		err = tx.QueryRow(ctx, `SELECT id::text FROM app.account_recovery_codes WHERE user_id=$1::uuid AND code_hash=$2 AND state='ACTIVE' AND expires_at>now() FOR UPDATE`, r.TargetUserID, s.digest(proof)).Scan(&codeID)
		if err != nil {
			return RecoveryRequest{}, errors.New("recovery code is invalid")
		}
		if _, err = tx.Exec(ctx, `UPDATE app.account_recovery_codes SET state='USED',used_at=now() WHERE id=$1::uuid`, codeID); err != nil {
			return RecoveryRequest{}, err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.account_recovery_evidence(request_id,factor_type,evidence_hash) VALUES($1::uuid,$2,$3)`, requestID, factor, s.digest(proof))
	if err != nil {
		return RecoveryRequest{}, errors.New("recovery evidence was already used")
	}
	var count int
	var nonPhone bool
	if err = tx.QueryRow(ctx, `SELECT count(*),bool_or(factor_type<>'verified_phone') FROM app.account_recovery_evidence WHERE request_id=$1::uuid`, requestID).Scan(&count, &nonPhone); err != nil {
		return RecoveryRequest{}, err
	}
	state := RecoveryPendingVerification
	if count >= 2 && nonPhone {
		state = RecoveryPendingReview
	}
	if err = tx.QueryRow(ctx, `UPDATE app.account_recovery_requests SET independent_factor_count=$2,state=$3,attempt_count=attempt_count+1,version=version+1,updated_at=now() WHERE id=$1::uuid RETURNING version`, requestID, count, state).Scan(&r.Version); err != nil {
		return RecoveryRequest{}, err
	}
	r.IndependentFactorCount = count
	r.State = state
	if _, err = tx.Exec(ctx, `INSERT INTO app.account_recovery_events(request_id,event_type,actor_reference,metadata) VALUES($1::uuid,'account.recovery_verified','public:self-service',jsonb_build_object('factor_type',$2::text))`, requestID, factor); err != nil {
		return RecoveryRequest{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return RecoveryRequest{}, err
	}
	return r, nil
}

func (s *Store) ReviewRecovery(ctx context.Context, requestID, reviewerID, decision, reason string, expectedVersion int64) (RecoveryRequest, string, error) {
	if strings.TrimSpace(reviewerID) == "" || len(strings.TrimSpace(reason)) < 8 || len(reason) > 2000 || (decision != "approve" && decision != "reject") {
		return RecoveryRequest{}, "", errors.New("recovery decision is invalid")
	}
	if s.pool == nil {
		return s.reviewRecoveryMemory(ctx, requestID, reviewerID, decision, reason, expectedVersion)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RecoveryRequest{}, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = access.LockPlatformAuthority(ctx, tx, reviewerID, access.PermissionRecoverAccounts); err != nil {
		return RecoveryRequest{}, "", err
	}

	r, err := loadRecovery(ctx, tx, requestID, true)
	if err != nil || r.State != RecoveryPendingReview && !r.undelivered || r.Version != expectedVersion || r.TargetUserID == reviewerID || !s.now().Before(r.ExpiresAt) {
		return RecoveryRequest{}, "", errors.New("recovery conflict")
	}
	state := "REJECTED"
	var delivery any
	var until *time.Time
	token := ""
	if decision == "approve" {
		if !s.now().Add(24 * time.Hour).Before(r.ExpiresAt) {
			return RecoveryRequest{}, "", errors.New("recovery expires before cooling off completes; reject it and request a new recovery")
		}
		state = RecoveryCoolingOff
		t := s.now().Add(24 * time.Hour)
		until = &t
		token, err = randomToken()
		if err != nil {
			return RecoveryRequest{}, "", fmt.Errorf("generate recovery token: %w", err)
		}
		delivery = "sending"
	}
	_, err = tx.Exec(ctx, `UPDATE app.account_recovery_requests SET state=$2,reviewer_user_id=$3::uuid,review_reason=$4,reviewed_at=now(),cooling_off_until=$5,completion_token_hash=$6,delivery_state=$7,version=version+1,updated_at=now() WHERE id=$1::uuid`, requestID, state, reviewerID, reason, until, nullableDigest(s, token), delivery)
	if err != nil {
		return RecoveryRequest{}, "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app.account_recovery_events(request_id,event_type,actor_user_id,actor_reference,metadata) VALUES($1::uuid,'account.recovery_reviewed',$2::uuid,'platform:reviewer',jsonb_build_object('decision',$3::text,'reason',$4::text))`, requestID, reviewerID, decision, reason); err != nil {
		return RecoveryRequest{}, "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return RecoveryRequest{}, "", err
	}
	r.State = state
	r.ReviewerUserID = reviewerID
	r.ReviewReason = reason
	r.Version++
	if until != nil {
		r.CoolingOffUntil = *until
	}
	if token != "" {
		if err := s.deliverRecovery(ctx, r, reviewerID, token); err != nil {
			return RecoveryRequest{}, "", err
		}
	}
	return r, token, nil
}

// deliverRecovery sends the private link after its approval is saved, holding no
// lock or connection while the message provider answers. A failed send returns
// the request to the reviewers and cancels the link; a crash leaves it marked
// as still sending, which brings it back to them a few minutes later.
func (s *Store) deliverRecovery(ctx context.Context, r RecoveryRequest, reviewerID, token string) error {
	sendErr := s.SendRecoveryInstructions(ctx, r, token)
	saveCtx, cancel := context.WithTimeout(db.WithTenantContext(context.WithoutCancel(ctx), reviewerID, ""), 10*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(saveCtx)
	if err != nil {
		return errors.Join(sendErr, err)
	}
	defer func() { _ = tx.Rollback(saveCtx) }()
	if err := access.LockPlatformAuthority(saveCtx, tx, reviewerID, access.PermissionRecoverAccounts); err != nil {
		return errors.Join(sendErr, err)
	}
	query := `UPDATE app.account_recovery_requests SET delivery_state='sent',updated_at=now() WHERE id=$1::uuid AND version=$2 AND state='COOLING_OFF'`
	if sendErr != nil {
		query = `UPDATE app.account_recovery_requests SET state='PENDING_REVIEW',cooling_off_until=NULL,completion_token_hash=NULL,delivery_state=NULL,version=version+1,updated_at=now() WHERE id=$1::uuid AND version=$2 AND state='COOLING_OFF'`
	}
	if _, err := tx.Exec(saveCtx, query, r.ID, r.Version); err != nil {
		return errors.Join(sendErr, err)
	}
	if sendErr != nil {
		if _, err := tx.Exec(saveCtx, `INSERT INTO app.account_recovery_events(request_id,event_type,actor_user_id,actor_reference) VALUES($1::uuid,'account.recovery_delivery_failed',$2::uuid,'platform:reviewer')`, r.ID, reviewerID); err != nil {
			return errors.Join(sendErr, err)
		}
	}
	return errors.Join(sendErr, tx.Commit(saveCtx))
}

func (s *Store) reviewRecoveryMemory(ctx context.Context, id, reviewer, decision, reason string, version int64) (RecoveryRequest, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.recoveries[id]
	if r == nil || r.State != RecoveryPendingReview || r.Version != version || r.TargetUserID == reviewer || !s.now().Before(r.ExpiresAt) {
		return RecoveryRequest{}, "", errors.New("recovery conflict")
	}
	token := ""
	if decision == "approve" {
		if !s.now().Add(24 * time.Hour).Before(r.ExpiresAt) {
			return RecoveryRequest{}, "", errors.New("recovery expires before cooling off completes; reject it and request a new recovery")
		}
		var err error
		token, err = randomToken()
		if err != nil {
			return RecoveryRequest{}, "", fmt.Errorf("generate recovery token: %w", err)
		}
		if err := s.SendRecoveryInstructions(ctx, *r, token); err != nil {
			return RecoveryRequest{}, "", err
		}
	}
	r.ReviewerUserID = reviewer
	r.ReviewReason = reason
	r.Version++
	if decision == "approve" {
		r.State = RecoveryCoolingOff
		r.CoolingOffUntil = s.now().Add(24 * time.Hour)
		s.capabilities[id] = hex.EncodeToString(s.digest(token))
	} else {
		r.State = "REJECTED"
	}
	return cloneRecovery(*r), token, nil
}

func (s *Store) CompleteRecovery(ctx context.Context, requestID, token string) (string, error) {
	if s.pool != nil {
		ctx, scopeErr := s.recoveryContext(ctx, requestID)
		if scopeErr != nil {
			return "", scopeErr
		}
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return "", err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var userID string
		err = tx.QueryRow(ctx, `SELECT target_user_id::text FROM app.account_recovery_requests WHERE id=$1::uuid AND state='COOLING_OFF' AND cooling_off_until<=now() AND expires_at>now() AND completion_token_hash=$2`, requestID, s.digest(token)).Scan(&userID)
		if err != nil {
			return "", errors.New("recovery request is invalid or cooling off")
		}
		if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, userID); err != nil {
			return "", err
		}
		// Lock in the order sign-in step-up uses: person, verification method,
		// then sessions. The request is consumed last and checked again there.
		for _, lock := range []string{
			`SELECT id FROM app.users WHERE id=$1::uuid FOR SHARE`,
			`SELECT id FROM app.mfa_methods WHERE user_id=$1::uuid ORDER BY id FOR UPDATE`,
			`SELECT id FROM app.sessions WHERE user_id=$1::uuid AND revoked_at IS NULL ORDER BY id FOR UPDATE`,
		} {
			if _, err = tx.Exec(ctx, lock, userID); err != nil {
				return "", err
			}
		}
		consumed, err := tx.Exec(ctx, `UPDATE app.account_recovery_requests SET state='COMPLETED',completed_at=now(),version=version+1,updated_at=now() WHERE id=$1::uuid AND state='COOLING_OFF' AND cooling_off_until<=now() AND expires_at>now() AND completion_token_hash=$2`, requestID, s.digest(token))
		if err != nil {
			return "", err
		}
		if consumed.RowsAffected() != 1 {
			return "", errors.New("recovery request is invalid or cooling off")
		}
		// Revoke sessions and the lost MFA method in the same transaction as
		// consuming the completion token. The next login must enroll a new factor.
		if _, err = tx.Exec(ctx, `UPDATE app.mfa_methods SET revoked_at=now() WHERE user_id=$1::uuid AND revoked_at IS NULL`, userID); err != nil {
			return "", err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.sessions SET revoked_at=now() WHERE user_id=$1::uuid AND revoked_at IS NULL`, userID); err != nil {
			return "", err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.account_recovery_codes SET state='REVOKED' WHERE user_id=$1::uuid AND state='ACTIVE'`, userID); err != nil {
			return "", err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.account_recovery_events(request_id,event_type,actor_reference) VALUES($1::uuid,'account.recovery_completed','public:self-service')`, requestID); err != nil {
			return "", err
		}
		if err = tx.Commit(ctx); err != nil {
			return "", err
		}
		return userID, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.recoveries[requestID]
	if r == nil || r.State != RecoveryCoolingOff || s.now().Before(r.CoolingOffUntil) || !s.now().Before(r.ExpiresAt) || s.capabilities[requestID] != hex.EncodeToString(s.digest(token)) {
		return "", errors.New("recovery request is invalid or cooling off")
	}
	if s.recoveryReset != nil {
		if err := s.recoveryReset(r.TargetUserID); err != nil {
			return "", err
		}
	}
	r.State = RecoveryCompleted
	r.Version++
	delete(s.codes, r.TargetUserID)
	return r.TargetUserID, nil
}

func (s *Store) CancelRecovery(ctx context.Context, requestID, userID string) error {
	ctx = db.WithTenantContext(ctx, userID, "")
	if s.pool != nil {
		tag, err := s.pool.Exec(ctx, `UPDATE app.account_recovery_requests SET state='CANCELLED',cancelled_at=now(),version=version+1,updated_at=now() WHERE id=$1::uuid AND target_user_id=$2::uuid AND state IN ('PENDING_VERIFICATION','PENDING_REVIEW','COOLING_OFF')`, requestID, userID)
		if err != nil || tag.RowsAffected() != 1 {
			return errors.New("recovery request is invalid")
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.recoveries[requestID]
	if r == nil || r.TargetUserID != userID || (r.State != RecoveryPendingVerification && r.State != RecoveryPendingReview && r.State != RecoveryCoolingOff) {
		return errors.New("recovery request is invalid")
	}
	r.State = "CANCELLED"
	r.Version++
	return nil
}

// ListRecoveries reads one page, open work first. The second result marks where
// it ended; it is empty on the last page.
func (s *Store) ListRecoveries(ctx context.Context, state, before string) ([]RecoveryRequest, string, error) {
	after, err := paging.Parse(before)
	if err != nil {
		return nil, "", err
	}
	if s.pool == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		out := []RecoveryRequest{}
		for _, r := range s.recoveries {
			if state == "" || r.State == state {
				out = append(out, cloneRecovery(*r))
			}
		}
		return out, "", nil
	}
	query, args := "", []any{state, paging.Size}
	if after != nil {
		query, args = ` AND ((state IN ('COMPLETED','REJECTED','CANCELLED','EXPIRED')),created_at,id)>(NOT $3::boolean,$4::timestamptz,$5::uuid)`, append(args, after.First, after.At, after.ID)
	}
	rows, err := s.pool.Query(ctx, `SELECT id::text,target_user_id::text,state,requested_channel,risk_facts,independent_factor_count,COALESCE(reviewer_user_id::text,''),COALESCE(review_reason,''),cooling_off_until,expires_at,version,created_at FROM app.account_recovery_requests WHERE ($1='' OR state=$1 OR ($1='PENDING_REVIEW' AND (state='COOLING_OFF' AND delivery_state='sending' AND reviewed_at<now()-interval '5 minutes')))`+query+` ORDER BY (state IN ('COMPLETED','REJECTED','CANCELLED','EXPIRED')),created_at,id LIMIT $2`, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []RecoveryRequest{}
	for rows.Next() {
		var r RecoveryRequest
		var risk []byte
		var cool *time.Time
		if err = rows.Scan(&r.ID, &r.TargetUserID, &r.State, &r.RequestedChannel, &risk, &r.IndependentFactorCount, &r.ReviewerUserID, &r.ReviewReason, &cool, &r.ExpiresAt, &r.Version, &r.CreatedAt); err != nil {
			return nil, "", err
		}
		if err := json.Unmarshal(risk, &r.RiskFacts); err != nil {
			return nil, "", err
		}
		if cool != nil {
			r.CoolingOffUntil = *cool
		}
		out = append(out, r)
	}
	next := ""
	if len(out) == paging.Size {
		last := out[len(out)-1]
		finished := last.State == "COMPLETED" || last.State == "REJECTED" || last.State == "CANCELLED" || last.State == "EXPIRED"
		next = paging.Cursor{First: !finished, At: last.CreatedAt, ID: last.ID}.String()
	}
	return out, next, rows.Err()
}

func (s *Store) Recovery(ctx context.Context, id string) (RecoveryRequest, error) {
	if s.pool != nil {
		ctx, scopeErr := s.recoveryContext(ctx, id)
		if scopeErr != nil {
			return RecoveryRequest{}, scopeErr
		}
		return loadRecovery(ctx, s.pool, id, false)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.recoveries[id]
	if r == nil {
		return RecoveryRequest{}, errors.New("recovery request is invalid")
	}
	return cloneRecovery(*r), nil
}

func (s *Store) SensitiveActionsBlocked(ctx context.Context, userID string) bool {
	ctx = db.WithTenantContext(ctx, userID, "")
	if s.pool != nil {
		var blocked bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.account_recovery_requests WHERE target_user_id=$1::uuid AND state='COOLING_OFF' AND cooling_off_until>now())`, userID).Scan(&blocked); err != nil {
			return true
		}
		return blocked
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.recoveries {
		if r.TargetUserID == userID && r.State == RecoveryCoolingOff && s.now().Before(r.CoolingOffUntil) {
			return true
		}
	}
	return false
}

var ErrPrivacyRequestInvalid = errors.New("privacy request is invalid")
var ErrPrivacyOrganizationForbidden = errors.New("organization is not available for this request")

func (s *Store) CreatePrivacyRequest(ctx context.Context, userID, orgID, kind, details string) (PrivacyRequest, error) {
	kind = strings.ToUpper(strings.TrimSpace(kind))
	if strings.TrimSpace(userID) == "" || !validPrivacyType(kind) || len(details) > 2000 {
		return PrivacyRequest{}, ErrPrivacyRequestInvalid
	}
	now := s.now()
	if s.pool != nil {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return PrivacyRequest{}, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('app.current_organization_id',$2,true)`, userID, orgID); err != nil {
			return PrivacyRequest{}, err
		}

		if orgID != "" {
			var membershipID string
			err = tx.QueryRow(ctx, `SELECT id::text FROM app.memberships WHERE organization_id=$1::uuid AND user_id=$2::uuid AND status='active' FOR SHARE`, orgID, userID).Scan(&membershipID)
			if errors.Is(err, pgx.ErrNoRows) {
				return PrivacyRequest{}, ErrPrivacyOrganizationForbidden
			}
			if err != nil {
				return PrivacyRequest{}, err
			}
		}
		var r PrivacyRequest
		err = tx.QueryRow(ctx, `INSERT INTO app.privacy_requests(requester_user_id,organization_id,request_type,state,identity_verified_at,details) VALUES($1::uuid,NULLIF($2,'')::uuid,$3,'IN_REVIEW',now(),$4) RETURNING id::text,requester_user_id::text,COALESCE(organization_id::text,''),request_type,state,identity_verified_at,due_at,details,version,created_at`, userID, orgID, kind, details).Scan(&r.ID, &r.RequesterUserID, &r.OrganizationID, &r.RequestType, &r.State, &r.IdentityVerified, &r.DueAt, &r.Details, &r.Version, &r.CreatedAt)
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO app.privacy_request_events(request_id,event_type,actor_user_id,actor_reference) VALUES($1::uuid,'privacy.request_received',$2::uuid,'user:self-service')`, r.ID, userID)
		}
		if err != nil {
			return PrivacyRequest{}, err
		}
		return r, tx.Commit(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := randomID()
	if err != nil {
		return PrivacyRequest{}, fmt.Errorf("generate privacy request id: %w", err)
	}
	r := &PrivacyRequest{ID: id, RequesterUserID: userID, OrganizationID: orgID, RequestType: kind, State: "IN_REVIEW", IdentityVerified: now, DueAt: now.Add(30 * 24 * time.Hour), Details: details, Version: 1, CreatedAt: now}
	s.privacy[id] = r
	return *r, nil
}

// ListPrivacyForUser reads one page of a person's own requests, newest first.
func (s *Store) ListPrivacyForUser(ctx context.Context, userID, before string) ([]PrivacyRequest, string, error) {
	return s.listPrivacy(db.WithTenantContext(ctx, userID, ""), `requester_user_id=$2::uuid`, userID, before)
}

// ListPrivacyReview reads one page of open requests, nearest deadline first.
func (s *Store) ListPrivacyReview(ctx context.Context, before string) ([]PrivacyRequest, string, error) {
	return s.listPrivacy(ctx, `state IN ('IN_REVIEW','CLARIFICATION_REQUIRED','APPROVED','PARTIALLY_APPROVED','IN_PROGRESS')`, "", before)
}
func (s *Store) listPrivacy(ctx context.Context, where, arg, before string) ([]PrivacyRequest, string, error) {
	after, err := paging.Parse(before)
	if err != nil {
		return nil, "", err
	}
	if s.pool == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		out := []PrivacyRequest{}
		for _, r := range s.privacy {
			if arg == "" && r.State != "IN_REVIEW" && r.State != "CLARIFICATION_REQUIRED" && r.State != "APPROVED" && r.State != "PARTIALLY_APPROVED" && r.State != "IN_PROGRESS" {
				continue
			}
			if arg == "" || r.RequesterUserID == arg {
				out = append(out, *r)
			}
		}
		return out, "", nil
	}
	// Reviewers must reach the requests nearest their legal deadline first.
	args, order, follows := []any{paging.Size}, `p.due_at,p.id`, `(p.due_at,p.id)>`
	if arg != "" {
		args, order, follows = append(args, arg), `p.created_at DESC,p.id DESC`, `(p.created_at,p.id)<`
	}
	if after != nil {
		where += fmt.Sprintf(` AND %s($%d::timestamptz,$%d::uuid)`, follows, len(args)+1, len(args)+2)
		args = append(args, after.At, after.ID)
	}
	q := `SELECT p.id::text,p.requester_user_id::text,COALESCE(p.organization_id::text,''),p.request_type,p.state,p.identity_verified_at,p.due_at,p.details,COALESCE(p.decision_reason,''),COALESCE(p.retention_outcome,''),p.legal_hold_applies,COALESCE(p.decided_by::text,''),COALESCE(p.second_approved_by::text,''),p.version,p.created_at,p.completed_at,COALESCE(p.completion_reason,''),COALESCE(e.object_reference,''),e.expires_at FROM app.privacy_requests p LEFT JOIN app.privacy_exports e ON e.request_id=p.id WHERE ` + where + ` ORDER BY ` + order + ` LIMIT $1`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []PrivacyRequest{}
	for rows.Next() {
		var r PrivacyRequest
		var ident, completed, exportExpiry *time.Time
		if err = rows.Scan(&r.ID, &r.RequesterUserID, &r.OrganizationID, &r.RequestType, &r.State, &ident, &r.DueAt, &r.Details, &r.DecisionReason, &r.RetentionOutcome, &r.LegalHoldApplies, &r.DecidedBy, &r.SecondApprovedBy, &r.Version, &r.CreatedAt, &completed, &r.CompletionReason, &r.ExportReference, &exportExpiry); err != nil {
			return nil, "", err
		}
		if ident != nil {
			r.IdentityVerified = *ident
		}
		if completed != nil {
			r.CompletedAt = *completed
		}
		if exportExpiry != nil {
			r.ExportExpiresAt = *exportExpiry
		}
		out = append(out, r)
	}
	next := ""
	if len(out) == paging.Size {
		last := out[len(out)-1]
		at := last.DueAt
		if arg != "" {
			at = last.CreatedAt
		}
		next = paging.Cursor{At: at, ID: last.ID}.String()
	}
	return out, next, rows.Err()
}

func (s *Store) DecidePrivacy(ctx context.Context, id, reviewer, decision, reason string, version int64) (PrivacyRequest, error) {
	decision = strings.ToUpper(strings.TrimSpace(decision))
	if strings.TrimSpace(reviewer) == "" || len(strings.TrimSpace(reason)) < 8 || len(reason) > 2000 {
		return PrivacyRequest{}, errors.New("privacy decision is invalid")
	}
	if s.pool == nil {
		return s.decidePrivacyMemory(id, reviewer, decision, reason, version)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PrivacyRequest{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = access.LockPlatformAuthority(ctx, tx, reviewer, access.PermissionReviewPrivacy); err != nil {
		return PrivacyRequest{}, err
	}
	var r PrivacyRequest
	var hold bool
	err = tx.QueryRow(ctx, `SELECT requester_user_id::text,request_type,state,version,EXISTS(SELECT 1 FROM app.legal_holds h WHERE h.user_id=p.requester_user_id AND h.active) FROM app.privacy_requests p WHERE id=$1::uuid FOR UPDATE`, id).Scan(&r.RequesterUserID, &r.RequestType, &r.State, &r.Version, &hold)
	if err != nil || r.Version != version || reviewer == r.RequesterUserID || (r.State != "IN_REVIEW" && r.State != "CLARIFICATION_REQUIRED") {
		return PrivacyRequest{}, errors.New("privacy request conflict")
	}
	state := decision
	retention := ""
	if decision == "APPROVED" && (r.RequestType == "DELETION" || r.RequestType == "RESTRICTION") && hold {
		state = "PARTIALLY_APPROVED"
		retention = "financial and legally held records retained; other processing restricted"
	}
	if state != "APPROVED" && state != "PARTIALLY_APPROVED" && state != "REJECTED" && state != "CLARIFICATION_REQUIRED" {
		return PrivacyRequest{}, errors.New("privacy decision is invalid")
	}
	err = tx.QueryRow(ctx, `UPDATE app.privacy_requests SET state=$2,decision_reason=$3,retention_outcome=NULLIF($4,''),legal_hold_applies=$5,decided_by=$6::uuid,decided_at=now(),version=version+1,updated_at=now() WHERE id=$1::uuid RETURNING version,due_at,created_at`, id, state, reason, retention, hold, reviewer).Scan(&r.Version, &r.DueAt, &r.CreatedAt)
	if err != nil {
		return PrivacyRequest{}, err
	}
	if state == "APPROVED" || state == "PARTIALLY_APPROVED" {
		if restrictsOptionalProcessing(r.RequestType) {
			if _, err = tx.Exec(ctx, `INSERT INTO app.processing_restrictions(user_id,privacy_request_id,scope,reason) VALUES($1::uuid,$2::uuid,'non-essential-processing',$3)`, r.RequesterUserID, id, reason); err != nil {
				return PrivacyRequest{}, err
			}
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app.privacy_request_events(request_id,event_type,actor_user_id,actor_reference,metadata) VALUES($1::uuid,'privacy.request_decided',$2::uuid,'platform:reviewer',jsonb_build_object('decision',$3::text,'reason',$4::text))`, id, reviewer, state, reason); err != nil {
		return PrivacyRequest{}, err
	}
	if err != nil {
		return PrivacyRequest{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return PrivacyRequest{}, err
	}
	r.ID = id
	r.State = state
	r.DecisionReason = reason
	r.RetentionOutcome = retention
	r.LegalHoldApplies = hold
	r.DecidedBy = reviewer
	return r, nil
}

func (s *Store) decidePrivacyMemory(id, reviewer, decision, reason string, version int64) (PrivacyRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.privacy[id]
	if r == nil || r.Version != version || reviewer == r.RequesterUserID || (r.State != "IN_REVIEW" && r.State != "CLARIFICATION_REQUIRED") {
		return PrivacyRequest{}, errors.New("privacy request conflict")
	}
	if decision != "APPROVED" && decision != "REJECTED" && decision != "CLARIFICATION_REQUIRED" {
		return PrivacyRequest{}, errors.New("privacy decision is invalid")
	}
	r.State = decision
	r.DecisionReason = reason
	r.DecidedBy = reviewer
	r.Version++
	if decision == "APPROVED" && restrictsOptionalProcessing(r.RequestType) {
		s.restrictions[r.RequesterUserID] = true
	}
	return *r, nil
}

func (s *Store) CompletePrivacy(ctx context.Context, id, reviewer, secondApprover string, version int64) (PrivacyRequest, error) {
	return s.CompletePrivacyWithReason(ctx, id, reviewer, secondApprover, version, "")
}

func (s *Store) CompletePrivacyWithReason(ctx context.Context, id, reviewer, secondApprover string, version int64, reason string) (PrivacyRequest, error) {
	if strings.TrimSpace(reviewer) == "" || strings.TrimSpace(secondApprover) == "" {
		return PrivacyRequest{}, errors.New("dual control is required")
	}
	soloOwner := reviewer == secondApprover
	reason = strings.TrimSpace(reason)
	if len(reason) > 2000 || (soloOwner && len(reason) < 8) {
		return PrivacyRequest{}, errors.New("solo-owner completion needs a reason of 8 to 2000 characters")
	}
	if s.pool == nil {
		if soloOwner {
			return PrivacyRequest{}, errors.New("owner governance must be verified in the database")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		r := s.privacy[id]
		if r == nil || r.Version != version || r.DecidedBy != reviewer || secondApprover == r.RequesterUserID || (r.State != "APPROVED" && r.State != "PARTIALLY_APPROVED") {
			return PrivacyRequest{}, errors.New("privacy request conflict")
		}
		if r.RequestType == "ACCESS" || r.RequestType == "PORTABILITY" {
			return PrivacyRequest{}, errors.New("protected exports require the persistent database")
		}
		if (r.RequestType == "CORRECTION" || r.RequestType == "DELETION") && (len(reason) < 8 || len(reason) > 2000) {
			return PrivacyRequest{}, errors.New("record the completed work and retained information before finishing this request")
		}
		r.CompletionReason = reason
		r.SecondApprovedBy = secondApprover
		r.State = "COMPLETED"
		r.CompletedAt = s.now()
		r.Version++
		return *r, nil
	}
	var tx pgx.Tx
	var err error
	if starter, ok := s.pool.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	}); ok {
		tx, err = starter.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	} else {
		tx, err = s.pool.Begin(ctx)
	}
	if err != nil {
		return PrivacyRequest{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = access.LockPlatformAuthority(ctx, tx, secondApprover, access.PermissionReviewPrivacy); err != nil {
		return PrivacyRequest{}, err
	}
	mode := "delegated_team"
	if soloOwner {
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(746219830045::bigint)`); err != nil {
			return PrivacyRequest{}, err
		}
		var eligible bool
		if err = tx.QueryRow(ctx, `SELECT app.current_governance_mode()='solo_owner' AND app.is_platform_owner($1::uuid)`, secondApprover).Scan(&eligible); err != nil {
			return PrivacyRequest{}, err
		}
		if !eligible {
			return PrivacyRequest{}, errors.New("a different reviewer must complete this request under current governance")
		}
		mode = "solo_owner"
	}
	var r PrivacyRequest
	err = tx.QueryRow(ctx, `UPDATE app.privacy_requests SET state='COMPLETED',second_approved_by=$2::uuid,completion_mode=$5,completion_reason=$6,completed_at=now(),version=version+1,updated_at=now() WHERE id=$1::uuid AND version=$3 AND decided_by=$4::uuid AND (decided_by<>$2::uuid OR $5='solo_owner') AND requester_user_id<>$2::uuid AND state IN ('APPROVED','PARTIALLY_APPROVED') RETURNING requester_user_id::text,request_type,version,completed_at,due_at,created_at,details,COALESCE(organization_id::text,''),COALESCE(decision_reason,''),COALESCE(retention_outcome,''),legal_hold_applies,decided_by::text`, id, secondApprover, version, reviewer, mode, reason).Scan(&r.RequesterUserID, &r.RequestType, &r.Version, &r.CompletedAt, &r.DueAt, &r.CreatedAt, &r.Details, &r.OrganizationID, &r.DecisionReason, &r.RetentionOutcome, &r.LegalHoldApplies, &r.DecidedBy)
	if err != nil {
		return PrivacyRequest{}, errors.New("privacy request conflict")
	}
	if (r.RequestType == "CORRECTION" || r.RequestType == "DELETION") && (len(reason) < 8 || len(reason) > 2000) {
		return PrivacyRequest{}, errors.New("record the completed work and retained information before finishing this request")
	}
	r.CompletionReason = reason
	if restrictsOptionalProcessing(r.RequestType) {
		var restricted bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.processing_restrictions WHERE privacy_request_id=$1::uuid AND user_id=$2::uuid AND active)`, id, r.RequesterUserID).Scan(&restricted); err != nil {
			return PrivacyRequest{}, err
		}
		if !restricted {
			return PrivacyRequest{}, errors.New("apply the approved processing restriction before completing this request")
		}
	}
	if r.RequestType == "ACCESS" || r.RequestType == "PORTABILITY" {
		// The approved request supplies the subject. Apply their read scope only
		// after reviewer/version/governance checks, so restricted runtime roles
		// can assemble that person's export without broadening user-table RLS.
		if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('app.current_organization_id','',true)`, r.RequesterUserID); err != nil {
			return PrivacyRequest{}, err
		}
		payload, exportErr := privacyExportPayload(ctx, tx, id, r.RequesterUserID)
		if exportErr != nil {
			return PrivacyRequest{}, exportErr
		}
		// What follows is the reviewer's own act, not the subject's.
		if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, secondApprover); err != nil {
			return PrivacyRequest{}, err
		}
		sum := sha256.Sum256(payload)
		r.ExportReference = "privacy-export/" + id
		r.ExportExpiresAt = s.now().Add(7 * 24 * time.Hour)
		_, err = tx.Exec(ctx, `INSERT INTO app.privacy_exports(request_id,object_reference,content_sha256,payload,expires_at) VALUES($1::uuid,$2,$3,$4::jsonb,$5)`, id, r.ExportReference, hex.EncodeToString(sum[:]), payload, r.ExportExpiresAt)
		if err != nil {
			return PrivacyRequest{}, err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app.privacy_request_events(request_id,event_type,actor_user_id,actor_reference,metadata) VALUES($1::uuid,'privacy.request_completed',$2::uuid,$3,jsonb_build_object('completion_mode',$4::text,'reason',$5::text))`, id, secondApprover, "platform:"+mode, mode, reason); err != nil {
		return PrivacyRequest{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return PrivacyRequest{}, err
	}
	r.ID = id
	r.State = "COMPLETED"
	r.SecondApprovedBy = secondApprover
	return r, nil
}

func (s *Store) PrivacyExport(ctx context.Context, requestID, userID string) (json.RawMessage, error) {
	ctx = db.WithTenantContext(ctx, userID, "")
	if s.pool == nil {
		return nil, errors.New("privacy export is unavailable in the development memory store")
	}
	var payload []byte
	err := s.pool.QueryRow(ctx, `UPDATE app.privacy_exports e SET downloaded_at=COALESCE(downloaded_at,now()) FROM app.privacy_requests r WHERE e.request_id=r.id AND e.request_id=$1::uuid AND r.requester_user_id=$2::uuid AND r.state='COMPLETED' AND e.expires_at>now() RETURNING e.payload`, requestID, userID).Scan(&payload)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func validPrivacyType(v string) bool {
	switch v {
	case "ACCESS", "CORRECTION", "DELETION", "RESTRICTION", "OBJECTION", "CONSENT_WITHDRAWAL", "PORTABILITY":
		return true
	}
	return false
}
func onlyPhone(m map[string]bool) bool { return len(m) == 1 && m["verified_phone"] }
func normalize(v string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(v)), ""))
}
func (s *Store) digest(v string) []byte {
	m := hmac.New(sha256.New, s.secret)
	_, _ = m.Write([]byte(v))
	return m.Sum(nil)
}
func nullableDigest(s *Store, v string) any {
	if v == "" {
		return nil
	}
	return s.digest(v)
}
func jsonBytes(v any) []byte { b, _ := json.Marshal(v); return b }
func randomID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
func randomReadableCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	h := strings.ToUpper(hex.EncodeToString(b))
	return h[:4] + "-" + h[4:8] + "-" + h[8:12], nil
}

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func loadRecovery(ctx context.Context, q rowQuerier, id string, lock bool) (RecoveryRequest, error) {
	suffix := ""
	if lock {
		suffix = " FOR UPDATE"
	}
	var r RecoveryRequest
	var risk []byte
	var cool *time.Time
	err := q.QueryRow(ctx, `SELECT id::text,target_user_id::text,state,requested_channel,risk_facts,independent_factor_count,COALESCE(reviewer_user_id::text,''),COALESCE(review_reason,''),cooling_off_until,expires_at,version,created_at,COALESCE((state='COOLING_OFF' AND delivery_state='sending' AND reviewed_at<now()-interval '5 minutes'),false) FROM app.account_recovery_requests WHERE id=$1::uuid`+suffix, id).Scan(&r.ID, &r.TargetUserID, &r.State, &r.RequestedChannel, &risk, &r.IndependentFactorCount, &r.ReviewerUserID, &r.ReviewReason, &cool, &r.ExpiresAt, &r.Version, &r.CreatedAt, &r.undelivered)
	if err != nil {
		return RecoveryRequest{}, err
	}
	if err := json.Unmarshal(risk, &r.RiskFacts); err != nil {
		return RecoveryRequest{}, err
	}
	if cool != nil {
		r.CoolingOffUntil = *cool
	}
	return r, err
}

// SetRecoveryDelivery is configured once during runtime construction. An approval
// stands only once delivery succeeds; the raw token is never persisted.
func (s *Store) SetRecoveryDelivery(deliver func(context.Context, RecoveryRequest, string) error) {
	s.recoveryDelivery = deliver
}
func (s *Store) SetRecoveryReset(reset func(string) error) { s.recoveryReset = reset }
func (s *Store) SendRecoveryInstructions(ctx context.Context, r RecoveryRequest, token string) error {
	if s.recoveryDelivery == nil {
		if s.pool != nil {
			return errors.New("recovery delivery is not configured")
		}
		return nil
	}
	return s.recoveryDelivery(ctx, r, token)
}

func cloneRecovery(request RecoveryRequest) RecoveryRequest {
	request.RiskFacts = maps.Clone(request.RiskFacts)
	return request
}

func restrictsOptionalProcessing(requestType string) bool {
	return requestType == "RESTRICTION" || requestType == "DELETION" || requestType == "OBJECTION" || requestType == "CONSENT_WITHDRAWAL"
}

// AllowsOptionalProcessing is checked at scheduling and immediately before
// routine delivery. Essential account and financial evidence is retained.
func (s *Store) AllowsOptionalProcessing(ctx context.Context, userID string) (bool, error) {
	ctx = db.WithTenantContext(ctx, userID, "")
	if strings.TrimSpace(userID) == "" {
		return false, errors.New("processing subject is required")
	}
	if s.pool == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.restrictions[userID], nil
	}
	var restricted bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.processing_restrictions WHERE user_id=$1::uuid AND active AND scope='non-essential-processing')`, userID).Scan(&restricted)
	if err != nil {
		return false, err
	}
	return !restricted, nil
}

// Recovery links are high-entropy private capabilities, delivered only to the
// saved account contact. This projection returns identity only; evidence and
// completion-token checks remain inside the subject-scoped transactions.
func (s *Store) recoveryContext(ctx context.Context, id string) (context.Context, error) {
	var userID string
	if err := s.pool.QueryRow(ctx, `SELECT app.recovery_subject($1::uuid)::text`, id).Scan(&userID); err != nil {
		return ctx, errors.New("recovery request is invalid")
	}
	return db.WithTenantContext(ctx, userID, ""), nil
}
