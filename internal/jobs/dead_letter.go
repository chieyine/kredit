package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"kredit/internal/platform/logging"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

type DeadLetterHandler struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
}

func NewDeadLetterHandler(pool *pgxpool.Pool, logger *slog.Logger) *DeadLetterHandler {
	return &DeadLetterHandler{pool: pool, logger: logger}
}

func (h *DeadLetterHandler) HandleError(ctx context.Context, job *rivertype.JobRow, err error) *river.ErrorHandlerResult {
	redactedErr := logging.Redact(fmt.Sprint(err))
	if h != nil && h.pool != nil && job != nil && job.Attempt >= job.MaxAttempts {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, insertErr := h.pool.Exec(persistCtx, `INSERT INTO app.job_dead_letters (river_job_id, job_kind, queue, encoded_args, error, attempts) VALUES ($1,$2,$3,$4::jsonb,$5,$6) ON CONFLICT (river_job_id) DO UPDATE SET error = EXCLUDED.error, attempts = EXCLUDED.attempts`, job.ID, job.Kind, job.Queue, string(job.EncodedArgs), redactedErr, job.Attempt)
		if insertErr != nil && h.logger != nil {
			h.logger.Error("failed to persist job dead letter", "job_id", job.ID, "error", logging.Redact(fmt.Sprint(insertErr)))
		}
	}
	if h != nil && h.logger != nil && job != nil {
		h.logger.Error("job failed", "job_id", job.ID, "kind", job.Kind, "queue", job.Queue, "attempt", job.Attempt, "max_attempts", job.MaxAttempts, "error", redactedErr)
	}
	return &river.ErrorHandlerResult{}
}

func (h *DeadLetterHandler) HandlePanic(ctx context.Context, job *rivertype.JobRow, panicVal any, trace string) *river.ErrorHandlerResult {
	return h.HandleError(ctx, job, fmt.Errorf("panic: %v\n%s", panicVal, trace))
}
