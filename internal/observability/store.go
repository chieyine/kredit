package observability

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type Snapshot struct {
	GeneratedAt time.Time           `json:"generated_at"`
	Counters    map[string]uint64   `json:"counters"`
	Durations   map[string]Duration `json:"durations"`
}

type Duration struct {
	Count           uint64  `json:"count"`
	SumMilliseconds float64 `json:"sum_milliseconds"`
	MaxMilliseconds float64 `json:"max_milliseconds"`
	// P95Milliseconds covers the last five minutes; zero without any sample.
	P95Milliseconds float64 `json:"p95_milliseconds"`
	recent          bool
}

type sample struct {
	at           time.Time
	milliseconds float64
}

// latencyWindow keeps a percentile about now. Without it a short spike stays in
// the summary until enough new requests arrive, for hours on a quiet service.
const latencyWindow = 5 * time.Minute

type Store struct {
	mu             sync.RWMutex
	counters       map[string]uint64
	durations      map[string][]sample
	durationTotals map[string]Duration
	now            func() time.Time
}

func NewStore() *Store {
	return &Store{counters: map[string]uint64{}, durations: map[string][]sample{}, durationTotals: map[string]Duration{}, now: func() time.Time { return time.Now().UTC() }}
}
func (s *Store) Inc(name string) {
	name = metricName(name)
	if name == "" {
		return
	}
	s.mu.Lock()
	s.counters[name]++
	s.mu.Unlock()
}

// ObserveDuration stores a bounded sample for a named operation. Names are
// caller-controlled only through internal code and are normalised to prevent
// unbounded metric cardinality.
func (s *Store) ObserveDuration(name string, duration time.Duration) {
	name = metricName(name)
	if name == "" {
		return
	}
	milliseconds := float64(duration) / float64(time.Millisecond)
	if milliseconds < 0 {
		milliseconds = 0
	}
	s.mu.Lock()
	total := s.durationTotals[name]
	total.Count++
	total.SumMilliseconds += milliseconds
	if milliseconds > total.MaxMilliseconds {
		total.MaxMilliseconds = milliseconds
	}
	s.durationTotals[name] = total
	samples := s.durations[name]
	if len(samples) >= 2048 {
		copy(samples[:1024], samples[len(samples)-1024:])
		samples = samples[:1024]
	}
	s.durations[name] = append(samples, sample{at: s.now(), milliseconds: milliseconds})
	s.mu.Unlock()
}

func metricName(name string) string {
	name = strings.TrimSpace(name)
	if len(name) > 80 {
		return ""
	}
	for index, character := range name {
		if index == 0 && ((character < 'a' || character > 'z') && (character < 'A' || character > 'Z')) {
			return ""
		}
		if (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') && character != '_' && character != '.' {
			return ""
		}
	}
	// Prometheus has no dots in names. One spelling here keeps two callers from
	// producing the same exported name twice, which makes a scrape fail.
	return strings.ReplaceAll(name, ".", "_")
}

func (s *Store) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := s.now()
	values := make(map[string]uint64, len(s.counters))
	for key, value := range s.counters {
		values[key] = value
	}
	durations := make(map[string]Duration, len(s.durations))
	for key, samples := range s.durations {
		total := s.durationTotals[key]
		var recent []float64
		for _, sample := range samples {
			if now.Sub(sample.at) <= latencyWindow {
				recent = append(recent, sample.milliseconds)
			}
		}
		if len(recent) > 0 {
			sort.Float64s(recent)
			total.P95Milliseconds = recent[int(float64(len(recent)-1)*0.95)]
			total.recent = true
		}
		durations[key] = total
	}
	return Snapshot{GeneratedAt: now, Counters: values, Durations: durations}
}

// Prometheus returns a stable, privacy-safe text exposition for internal
// scraping. It intentionally exports aggregate names only, never request
// paths, users, organizations or identifiers.
func (s *Store) Prometheus() string {
	snapshot := s.Snapshot()
	var builder strings.Builder
	keys := make([]string, 0, len(snapshot.Counters))
	for key := range snapshot.Counters {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		name := "kredit_" + key
		builder.WriteString("# TYPE " + name + " counter\n")
		fmt.Fprintf(&builder, "%s %d\n", name, snapshot.Counters[key])
	}
	durationKeys := make([]string, 0, len(snapshot.Durations))
	for key := range snapshot.Durations {
		durationKeys = append(durationKeys, key)
	}
	sort.Strings(durationKeys)
	for _, key := range durationKeys {
		name := "kredit_" + key
		value := snapshot.Durations[key]
		builder.WriteString("# TYPE " + name + "_milliseconds summary\n")
		fmt.Fprintf(&builder, "%s_milliseconds_count %d\n", name, value.Count)
		fmt.Fprintf(&builder, "%s_milliseconds_sum %g\n", name, value.SumMilliseconds)
		// No recent sample means no percentile, not a fast or an old one.
		if value.recent {
			fmt.Fprintf(&builder, "%s_milliseconds{quantile=\"0.95\"} %g\n", name, value.P95Milliseconds)
		}
	}
	return builder.String()
}
