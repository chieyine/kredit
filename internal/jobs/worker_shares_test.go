package jobs

import (
	"testing"
	"time"
)

func TestWorkersFitTheConnectionPool(t *testing.T) {
	if jobTimeout <= 2*time.Minute || jobTimeout >= 5*time.Minute {
		t.Fatalf("job timeout %s must sit between the webhook budget and its inbox lease", jobTimeout)
	}
	for _, conns := range []int{20, 30, 100} {
		share, total := workerShares(conns), 1
		for _, full := range []int{8, 12, 4, 12, 4, 2} {
			n := share(full)
			if n < 1 || n > full {
				t.Fatalf("pool %d gave %d of %d workers", conns, n, full)
			}
			total += n
		}
		if total >= conns {
			t.Fatalf("%d workers on a pool of %d", total, conns)
		}
	}
}
