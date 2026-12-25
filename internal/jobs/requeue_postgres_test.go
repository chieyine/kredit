package jobs

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// A message held for quiet hours finishes its first job without sending. The
// next pass must be able to queue it again instead of being called a duplicate.
func TestFinishedNotificationAndDocumentJobsCanBeQueuedAgain(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" {
		t.Skip("integration database required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: "jobs"})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("requeue-%d", time.Now().UnixNano())
	for _, args := range []river.JobArgs{NotificationArgs{Operation: "send", NotificationID: id}, DocumentArgs{Operation: "scan", DocumentID: id}} {
		first, err := client.Insert(ctx, args, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = pool.Exec(ctx, `DELETE FROM jobs.river_job WHERE args::text LIKE '%'||$1||'%'`, id) }()
		if again, err := client.Insert(ctx, args, nil); err != nil || !again.UniqueSkippedAsDuplicate {
			t.Fatalf("%s: waiting job was queued twice: %v", args.Kind(), err)
		}
		if _, err = pool.Exec(ctx, `UPDATE jobs.river_job SET state='completed',finalized_at=now() WHERE id=$1`, first.Job.ID); err != nil {
			t.Fatal(err)
		}
		if again, err := client.Insert(ctx, args, nil); err != nil || again.UniqueSkippedAsDuplicate {
			t.Fatalf("%s: finished job blocks the next pass: %v", args.Kind(), err)
		}
	}
}
