package corrections

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"kredit/internal/access"
	"kredit/internal/db"
	"kredit/internal/identifier"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresStore struct {
	pool *db.ScopedDatabase
	ctx  context.Context
}

var _ Service = (*PostgresStore)(nil)

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: &db.ScopedDatabase{Pool: pool}, ctx: context.Background()}
}

func (s *PostgresStore) Open(organizationID, subjectType, subjectID, sourceEventID, requestedBy, reason string, evidence []string) (Request, error) {
	if organizationID == "" || subjectType == "" || subjectID == "" || requestedBy == "" || strings.TrimSpace(reason) == "" {
		return Request{}, errors.New("organization, subject, requester, and reason are required")
	}
	if evidence == nil {
		evidence = []string{}
	}
	encodedEvidence, err := json.Marshal(evidence)
	if err != nil {
		return Request{}, err
	}
	id := identifier.New()
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	row := s.pool.QueryRow(ctx, `INSERT INTO app.correction_requests(id,organization_id,subject_type,subject_id,source_event_id,requested_by,reason,evidence,state) VALUES($1::uuid,$2::uuid,$3,$4::uuid,NULLIF($5,''),$6::uuid,$7,$8::jsonb,'OPEN') RETURNING id::text,organization_id::text,subject_type,subject_id::text,COALESCE(source_event_id,''),requested_by::text,reason,evidence,state,created_at,updated_at`, id, organizationID, subjectType, subjectID, strings.TrimSpace(sourceEventID), requestedBy, strings.TrimSpace(reason), encodedEvidence)
	return scanRequest(row)
}

func (s *PostgresStore) StartReview(id, reviewerID string) (Request, error) {
	if id == "" || reviewerID == "" {
		return Request{}, errors.New("correction request and reviewer are required")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Request{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := access.LockPlatformAuthority(ctx, tx, reviewerID, access.PermissionReviewCompliance); err != nil {
		return Request{}, err
	}
	row := tx.QueryRow(ctx, `UPDATE app.correction_requests SET state='UNDER_REVIEW',updated_at=now() WHERE id=$1::uuid AND state='OPEN' AND (requested_by<>$2::uuid OR (app.current_governance_mode()='solo_owner' AND app.is_platform_owner($2::uuid))) RETURNING id::text,organization_id::text,subject_type,subject_id::text,COALESCE(source_event_id,''),requested_by::text,reason,evidence,state,created_at,updated_at`, id, reviewerID)
	request, err := scanRequest(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, errors.New("correction request cannot enter review")
	}
	if err != nil {
		return Request{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Request{}, err
	}
	return request, nil
}

func (s *PostgresStore) Decide(id, reviewerID, outcome, reason string) (Request, Decision, error) {
	if id == "" || reviewerID == "" || strings.TrimSpace(reason) == "" {
		return Request{}, Decision{}, errors.New("correction request, reviewer, and reason are required")
	}
	if outcome != StateApproved && outcome != StateRejected {
		return Request{}, Decision{}, errors.New("outcome must be approved or rejected")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Request{}, Decision{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := access.LockPlatformAuthority(ctx, tx, reviewerID, access.PermissionReviewCompliance); err != nil {
		return Request{}, Decision{}, err
	}
	request, err := scanRequest(tx.QueryRow(ctx, `SELECT id::text,organization_id::text,subject_type,subject_id::text,COALESCE(source_event_id,''),requested_by::text,reason,evidence,state,created_at,updated_at FROM app.correction_requests WHERE id=$1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, Decision{}, errors.New("correction request not found")
	}
	if err != nil {
		return Request{}, Decision{}, err
	}
	if request.State != StateOpen && request.State != StateReview {
		return Request{}, Decision{}, errors.New("correction request is already decided")
	}
	if request.RequestedBy == reviewerID {
		var isSoloOwner bool
		if err := tx.QueryRow(ctx, `SELECT (app.current_governance_mode()='solo_owner' AND app.is_platform_owner($1::uuid))`, reviewerID).Scan(&isSoloOwner); err != nil {
			return Request{}, Decision{}, fmt.Errorf("verify solo-owner governance mode: %w", err)
		}
		if !isSoloOwner {
			return Request{}, Decision{}, errors.New("correction requester cannot approve or reject their own request")
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE app.correction_requests SET state=$2,updated_at=now() WHERE id=$1::uuid`, id, outcome); err != nil {
		return Request{}, Decision{}, err
	}
	decision := Decision{ID: identifier.New(), RequestID: id, ReviewerID: reviewerID, Outcome: outcome, Reason: strings.TrimSpace(reason)}
	if outcome == StateApproved {
		decision.CorrectionID = decision.ID
	}
	if err := tx.QueryRow(ctx, `INSERT INTO app.correction_decisions(id,request_id,reviewer_id,outcome,reason,correction_event_id) VALUES($1::uuid,$2::uuid,$3::uuid,$4,$5,NULLIF($6,'')) RETURNING decided_at`, decision.ID, id, reviewerID, outcome, decision.Reason, decision.CorrectionID).Scan(&decision.DecidedAt); err != nil {
		return Request{}, Decision{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Request{}, Decision{}, err
	}
	request.State = outcome
	request.UpdatedAt = decision.DecidedAt
	return request, decision, nil
}

func (s *PostgresStore) Get(id string) (Request, []Decision, error) {
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	request, err := scanRequest(s.pool.QueryRow(ctx, `SELECT id::text,organization_id::text,subject_type,subject_id::text,COALESCE(source_event_id,''),requested_by::text,reason,evidence,state,created_at,updated_at FROM app.correction_requests WHERE id=$1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, nil, errors.New("correction request not found")
	}
	if err != nil {
		return Request{}, nil, err
	}
	decisions, err := s.decisions(id)
	return request, decisions, err
}

func (s *PostgresStore) ListForOrganization(ctx context.Context, organizationID string) ([]Request, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text,organization_id::text,subject_type,subject_id::text,COALESCE(source_event_id,''),requested_by::text,reason,evidence,state,created_at,updated_at FROM app.correction_requests WHERE organization_id=$1::uuid ORDER BY created_at DESC,id DESC`, organizationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Request{}
	for rows.Next() {
		request, scanErr := scanRequest(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, request)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

type correctionScanner interface{ Scan(...any) error }

func scanRequest(row correctionScanner) (Request, error) {
	var request Request
	var evidence []byte
	err := row.Scan(&request.ID, &request.OrganizationID, &request.SubjectType, &request.SubjectID, &request.SourceEventID, &request.RequestedBy, &request.Reason, &evidence, &request.State, &request.CreatedAt, &request.UpdatedAt)
	if err == nil {
		err = json.Unmarshal(evidence, &request.Evidence)
	}
	return request, err
}

func (s *PostgresStore) decisions(id string) ([]Decision, error) {
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT id::text,request_id::text,reviewer_id::text,outcome,reason,COALESCE(correction_event_id,''),decided_at FROM app.correction_decisions WHERE request_id=$1::uuid ORDER BY decided_at`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Decision{}
	for rows.Next() {
		var decision Decision
		if err := rows.Scan(&decision.ID, &decision.RequestID, &decision.ReviewerID, &decision.Outcome, &decision.Reason, &decision.CorrectionID, &decision.DecidedAt); err != nil {
			return nil, err
		}
		out = append(out, decision)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ForContext(ctx context.Context) Service {
	return &PostgresStore{pool: s.pool, ctx: ctx}
}
