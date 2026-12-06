package chaos

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"
)

// The window constants are fixed in v1; tests shorten them through Options.
const (
	defaultQuietWindow = time.Second
	defaultMaxWindow   = 10 * time.Second
	maxWindowEvents    = 50
	maxEventBytes      = 1 << 20
	readHeaderTimeout  = 5 * time.Second
)

var errLiveEvent = errors.New(
	"a live-mode event arrived (livemode true, absent or unreadable); chaos works with test-mode events only, nothing was delivered",
)

// Event is one captured Stripe event; Body keeps the raw bytes as received.
type Event struct {
	ID   string
	Type string
	Body []byte
}

// collector receives what `stripe listen` forwards.
type collector struct {
	secret  string
	now     func() time.Time
	onFatal func(error)
	// onRejected runs once, on the first delivery whose signature does not
	// match the secret. Set it before the collector serves.
	onRejected func()
	rejected   sync.Once

	mu      sync.Mutex
	events  []Event
	closed  bool
	arrived chan struct{}
}

func newCollector(secret string, now func() time.Time, onFatal func(error)) *collector {
	return &collector{secret: secret, now: now, onFatal: onFatal, arrived: make(chan struct{}, 1)}
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxEventBytes))
	if err != nil || !Verify(c.secret, r.Header.Get(signatureHeader), body, c.now()) {
		w.WriteHeader(http.StatusBadRequest)
		if c.onRejected != nil {
			c.rejected.Do(c.onRejected)
		}
		return
	}
	var parsed struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Livemode *bool  `json:"livemode"`
	}
	if json.Unmarshal(body, &parsed) != nil || parsed.Livemode == nil || *parsed.Livemode {
		w.WriteHeader(http.StatusBadRequest)
		c.onFatal(errLiveEvent)
		return
	}
	w.WriteHeader(http.StatusOK)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || len(c.events) >= maxWindowEvents {
		return
	}
	c.events = append(c.events, Event{ID: parsed.ID, Type: parsed.Type, Body: body})
	select {
	case c.arrived <- struct{}{}:
	default:
	}
}

func (c *collector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.events)
}

var errNoEvent = errors.New("no event arrived in time")

// window waits up to firstWait for the first event, then closes after quiet of
// silence, max since the first event, or maxWindowEvents events.
func (c *collector) window(ctx context.Context, firstWait, quiet, maxOpen time.Duration) ([]Event, error) {
	firstTimer := time.NewTimer(firstWait)
	defer firstTimer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-firstTimer.C:
		return nil, errNoEvent
	case <-c.arrived:
	}
	maxTimer := time.NewTimer(maxOpen)
	defer maxTimer.Stop()
	quietTimer := time.NewTimer(quiet)
	defer quietTimer.Stop()
wait:
	for c.count() < maxWindowEvents {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.arrived:
			quietTimer.Reset(quiet)
		case <-quietTimer.C:
			break wait
		case <-maxTimer.C:
			break wait
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return append([]Event(nil), c.events...), nil
}

func serve(ln net.Listener, handler http.Handler) *http.Server {
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout}
	go func() { _ = srv.Serve(ln) }()
	return srv
}

func eventTypes(events []Event) []string {
	seen := map[string]bool{}
	types := []string{}
	for _, e := range events {
		if e.Type != "" && !seen[e.Type] {
			seen[e.Type] = true
			types = append(types, e.Type)
		}
	}
	sort.Strings(types)
	return types
}
