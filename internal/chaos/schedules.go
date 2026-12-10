package chaos

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	burstCopies  = 5
	staleAge     = 10 * time.Minute
	scheduleBase = "baseline"
	scheduleDup  = "duplicate"
	scheduleReo  = "reorder"
	scheduleBur  = "burst"
	scheduleStal = "stale_signature"
)

// Findings of a schedule.
const (
	FindingNone       = "none"
	FindingStatus     = "status_failed"
	FindingStale      = "accepts_stale_signature"
	FindingCheck      = "check_failed"
	maxDrainedBytes   = 64 << 10
	statusClassOK     = 2
	statusClassClient = 4
)

// delivery is the outcome of one signed POST. The response body is never kept.
type delivery struct {
	status  int
	err     error
	latency time.Duration
}

func (d delivery) ok() bool        { return d.err == nil && d.status/100 == statusClassOK }
func (d delivery) client4xx() bool { return d.err == nil && d.status/100 == statusClassClient }

type deliverer struct {
	target *Target
	client *http.Client
	secret string
	now    func() time.Time
}

func (d *deliverer) send(ctx context.Context, ev Event, t int64) delivery {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.target.URL, bytes.NewReader(ev.Body))
	if err != nil {
		return delivery{err: err}
	}
	return d.do(req, ev, t)
}

func (d *deliverer) do(req *http.Request, ev Event, t int64) delivery {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(signatureHeader, Sign(d.secret, t, ev.Body))
	start := time.Now()
	resp, err := d.client.Do(req)
	if err != nil {
		return delivery{err: err, latency: time.Since(start)}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainedBytes))
	_ = resp.Body.Close()
	return delivery{status: resp.StatusCode, latency: time.Since(start)}
}

// scheduleRun is what one schedule did. Order is the event order delivered.
type scheduleRun struct {
	name       string
	order      []Event
	steps      int
	failed     int
	staleAcc   bool
	latencies  []time.Duration
	checkFails bool
	// rejected is set when the first delivery of the run got no 2xx and the run
	// stopped there: the app does not accept valid deliveries at all.
	rejected *delivery
}

func (s *scheduleRun) record(d delivery, wantClient bool) {
	s.steps++
	s.latencies = append(s.latencies, d.latency)
	switch {
	case wantClient && d.client4xx():
	case !wantClient && d.ok():
	default:
		s.failed++
		if wantClient && d.ok() {
			s.staleAcc = true
		}
	}
}

func (s *scheduleRun) finding() string {
	switch {
	case s.staleAcc:
		return FindingStale
	case s.failed > 0:
		return FindingStatus
	case s.checkFails:
		return FindingCheck
	}
	return FindingNone
}

// baseline sends each event once, in arrival order, and stops at the first
// delivery the app did not accept.
func (d *deliverer) baseline(ctx context.Context, events []Event) *scheduleRun {
	run := &scheduleRun{name: scheduleBase, order: events}
	for _, ev := range events {
		got := d.send(ctx, ev, d.now().Unix())
		run.record(got, false)
		if !got.ok() {
			run.rejected = &got
			return run
		}
	}
	return run
}

func (d *deliverer) duplicate(ctx context.Context, events []Event) *scheduleRun {
	run := &scheduleRun{name: scheduleDup, order: events}
	for _, ev := range events {
		first := d.now().Unix()
		run.record(d.send(ctx, ev, first), false)
		second := max(d.now().Unix(), first+1)
		run.record(d.send(ctx, ev, second), false)
	}
	return run
}

func (d *deliverer) reorder(ctx context.Context, events []Event, seed int64) *scheduleRun {
	order := reorderSequence(events, seed)
	run := &scheduleRun{name: scheduleReo, order: order}
	for _, ev := range order {
		run.record(d.send(ctx, ev, d.now().Unix()), false)
	}
	return run
}

// reorderSequence sorts the window by event type (stable), so the same seed
// gives the same type sequence whatever order the events arrived in, then
// shuffles it.
func reorderSequence(events []Event, seed int64) []Event {
	sorted := slices.Clone(events)
	slices.SortStableFunc(sorted, func(a, b Event) int { return strings.Compare(a.Type, b.Type) })
	return shuffled(sorted, seed)
}

func shuffled(events []Event, seed int64) []Event {
	order := append([]Event(nil), events...)
	rng := rand.New(rand.NewSource(seed)) //nolint:gosec // a seeded shuffle must be reproducible
	rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	return order
}

func (d *deliverer) burst(ctx context.Context, events []Event, repeat int) *scheduleRun {
	run := &scheduleRun{name: scheduleBur, order: events}
	for i, ev := range events {
		for j := range repeat {
			wave := d.burstOnce(ctx, ev)
			for _, got := range wave {
				run.record(got, false)
			}
			if i == 0 && j == 0 && ctx.Err() == nil {
				if first := firstRejection(wave); first != nil {
					run.rejected = first
					return run
				}
			}
		}
	}
	return run
}

// firstRejection is the delivery to blame when no copy of a wave got a 2xx:
// one that got an answer, else the first. It is nil when any copy was accepted.
func firstRejection(wave []delivery) *delivery {
	for _, got := range wave {
		if got.ok() {
			return nil
		}
	}
	for _, got := range wave {
		if got.err == nil {
			return &got
		}
	}
	return &wave[0]
}

// burstOnce builds and signs every copy first, then releases them together.
func (d *deliverer) burstOnce(ctx context.Context, ev Event) []delivery {
	t := d.now().Unix()
	reqs := make([]*http.Request, 0, burstCopies)
	for range burstCopies {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.target.URL, bytes.NewReader(ev.Body))
		if err != nil {
			return []delivery{{err: err}}
		}
		reqs = append(reqs, req)
	}
	results := make([]delivery, len(reqs))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, req := range reqs {
		wg.Go(func() {
			<-start
			results[i] = d.do(req, ev, t)
		})
	}
	close(start)
	wg.Wait()
	return results
}

func (d *deliverer) stale(ctx context.Context, events []Event) *scheduleRun {
	run := &scheduleRun{name: scheduleStal, order: events}
	for _, ev := range events {
		run.record(d.send(ctx, ev, d.now().Add(-staleAge).Unix()), true)
	}
	return run
}

func percentile50(latencies []time.Duration) time.Duration {
	if len(latencies) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), latencies...)
	slices.Sort(sorted)
	return sorted[len(sorted)/2]
}

func maxLatency(latencies []time.Duration) time.Duration {
	var m time.Duration
	for _, l := range latencies {
		m = max(m, l)
	}
	return m
}
