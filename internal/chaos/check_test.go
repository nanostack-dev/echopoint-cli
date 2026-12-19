package chaos

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ordersApp is a fixture with a persistent state a check flow can read, like
// a database: nothing resets between schedules. racy checks, then inserts,
// without holding the lock in between.
type ordersApp struct {
	*httptest.Server
	mu     sync.Mutex
	orders []string
	reads  int
}

func newOrdersApp(t *testing.T, racy bool) *ordersApp {
	t.Helper()
	app := &ordersApp{}
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !Verify(testSecret, r.Header.Get(signatureHeader), body, time.Now()) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var ev struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(body, &ev)
		if racy {
			app.racyInsert(ev.ID)
		} else {
			app.safeInsert(ev.ID)
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/orders", func(w http.ResponseWriter, _ *http.Request) {
		app.mu.Lock()
		defer app.mu.Unlock()
		app.reads++
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"count":%d}`, len(app.orders))
	})
	app.Server = httptest.NewServer(mux)
	t.Cleanup(app.Close)
	return app
}

func (a *ordersApp) has(id string) bool {
	return slices.Contains(a.orders, id)
}

func (a *ordersApp) racyInsert(id string) {
	a.mu.Lock()
	exists := a.has(id)
	a.mu.Unlock()
	if exists {
		return
	}
	time.Sleep(30 * time.Millisecond)
	a.mu.Lock()
	a.orders = append(a.orders, id)
	a.mu.Unlock()
}

func (a *ordersApp) safeInsert(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.has(id) {
		a.orders = append(a.orders, id)
	}
}

func (a *ordersApp) readCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reads
}

func writeFlow(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "orders.flow.yaml")
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	return file
}

func ordersFlow(base string) string {
	return fmt.Sprintf(`name: one order per event
role: test
nodes:
  orders:
    request:
      method: GET
      url: %s/orders
      headers:
        X-Schedule: "{{schedule}}"
    expect:
      - "status: 200"
      - "$.count equals 1"
`, base)
}

func TestCheckFlowFindsTheRaceUnderBurst(t *testing.T) { // F1, A1: the persistent state of a real database
	app := newOrdersApp(t, true)
	o := baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.URL+"/webhook")
	o.CheckFile = writeFlow(t, ordersFlow(app.URL))
	res := execRun(t, o)

	require.Equal(t, ExitFinding, res.code, res.stderr+res.stdout)
	s := decodeSummary(t, res.stdout)
	require.Len(t, s.Schedules, 3)
	assert.Equal(t, scheduleBur, s.Schedules[0].Name, "burst is the first delivery")
	assert.Equal(t, FindingCheck, findingOf(s, scheduleBur))
	assert.Equal(t, FindingNone, findingOf(s, scheduleDup), "no check after the first failure")
	assert.Equal(t, FindingNone, findingOf(s, scheduleStal), "stale_signature is not checked")
	assert.Equal(t, 1, app.readCount(), "the check ran once: after burst, then never again")
	assert.Contains(t, s.Rerun, "--check ")
	assert.NotContains(t, s.Rerun, "--seed")
}

func TestFailedCheckNamesTheNodeAndTheAssertionButNotTheActualValue(t *testing.T) { // R4
	app := newOrdersApp(t, false)
	o := baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.URL+"/webhook")
	o.CheckFile = writeFlow(t, strings.Replace(ordersFlow(app.URL), "$.count equals 1", "$.count equals 99", 1))
	res := execRun(t, o)

	require.Equal(t, ExitFinding, res.code, res.stderr)
	assert.Contains(t, res.stderr, `node "orders"`)
	assert.Contains(t, res.stderr, "assertion 2 failed: json_path $.count equals expected=99")
	assert.NotContains(t, res.stdout+res.stderr, "actual=")
}

func TestScheduleBaselineRunsTheCheckOnAPlainDelivery(t *testing.T) { // F2
	app := newOrdersApp(t, false)
	f := newFake(eventBody("evt_1", "a.b", false))
	o := baseOptions(f, app.URL+"/webhook")
	o.Schedule = ScheduleBaseline
	o.CheckFile = writeFlow(t, strings.Replace(ordersFlow(app.URL), "$.count equals 1", "$.count equals 99", 1))
	res := execRun(t, o)

	require.Equal(t, ExitFinding, res.code, res.stderr)
	s := decodeSummary(t, res.stdout)
	require.Len(t, s.Schedules, 1)
	assert.Equal(t, scheduleBase, s.Schedules[0].Name)
	assert.Equal(t, FindingCheck, s.Schedules[0].Finding)
	assert.Contains(t, s.Rerun, "--schedule baseline")
	assert.NotContains(t, s.Rerun, "--seed")
}

func TestCheckFlowPassesAgainstASafeHandlerAndKeepsStdoutPure(t *testing.T) {
	app := newOrdersApp(t, false)
	o := baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.URL+"/webhook")
	o.CheckFile = writeFlow(t, ordersFlow(app.URL))
	res := execRun(t, o)

	require.Equal(t, ExitPassed, res.code, res.stderr)
	decodeSummary(t, res.stdout) // valid JSON and nothing else
	assert.NotContains(t, res.stdout+res.stderr, `"level"`, "no runner log line")
	assert.Equal(t, 2, app.readCount(), "checked after burst and duplicate, not after stale_signature")
}

func TestDynamicVariablesAreAllowedInACheck(t *testing.T) { // M11
	flow := `name: x
role: test
nodes:
  orders:
    request:
      method: GET
      url: "http://127.0.0.1:4242/orders?req={{$uuid}}"
    expect:
      - "status: 200"
`
	_, err := loadCheck(writeFlow(t, flow), io.Discard)
	assert.NoError(t, err)
}

func TestLiveEventDuringACheckExitsTwo(t *testing.T) { // A5b
	liveTrigger := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !Verify(testSecret, r.Header.Get(signatureHeader), body, time.Now()) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/orders", func(w http.ResponseWriter, r *http.Request) {
		select {
		case liveTrigger <- struct{}{}:
		default:
		}
		<-r.Context().Done() // held until the run is cancelled
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	st := &lateLiveStripe{
		secret:  testSecret,
		first:   eventBody("evt_1", "invoice.paid", false),
		late:    eventBody("evt_live", "invoice.paid", true),
		trigger: liveTrigger,
	}
	o := baseOptions(newFake(), srv.URL+"/webhook")
	o.Stripe = st
	o.Repeat = 1
	o.CheckFile = writeFlow(t, ordersFlow(srv.URL))
	res := execRun(t, o)

	assert.Equal(t, ExitUsage, res.code, res.stderr)
	assert.Contains(t, res.stderr, "live-mode")
	assert.Empty(t, res.stdout)
}

type lateLiveStripe struct {
	secret  string
	first   string
	late    string
	trigger <-chan struct{}
}

func (s *lateLiveStripe) Installed() error                       { return nil }
func (s *lateLiveStripe) Secret(context.Context) (string, error) { return s.secret, nil }
func (s *lateLiveStripe) Listen(_ context.Context, to string, _ []string) (io.Closer, error) {
	post := func(body string) {
		req, _ := http.NewRequest(http.MethodPost, to, strings.NewReader(body))
		req.Header.Set(signatureHeader, Sign(s.secret, time.Now().Unix(), []byte(body)))
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}
	go func() {
		post(s.first)
		<-s.trigger
		post(s.late)
	}()
	return io.NopCloser(strings.NewReader("")), nil
}

func TestCheckFlowsThatNeedTheControlPlaneAreRefused(t *testing.T) {
	cases := map[string]string{
		"webhook wait": `name: x
role: test
nodes:
  wait:
    webhook_wait:
      timeout_ms: 1000
`,
		"environment variable": `name: x
role: test
nodes:
  call:
    request:
      method: GET
      url: "{{baseUrl}}/orders"
    expect: "status: 200"
`,
		"env prefix": `name: x
role: test
nodes:
  call:
    request:
      method: GET
      url: "http://127.0.0.1:1/{{env.token}}"
    expect: "status: 200"
`,
		"integration": `name: x
role: test
nodes:
  call:
    integration:
      id: 3f1f4c2e-0000-4000-8000-000000000000
      operation: customer.create
`,
	}
	for name, flow := range cases {
		t.Run(name, func(t *testing.T) {
			app := newFixtureApp(t, testSecret)
			f := newFake(eventBody("evt_1", "a.b", false))
			o := baseOptions(f, app.url())
			o.CheckFile = writeFlow(t, flow)
			res := execRun(t, o)
			assert.Equal(t, ExitUsage, res.code, res.stderr)
			assert.Empty(t, res.stdout)
			assert.Zero(t, f.secretCalls, "refused before stripe starts")
			assert.Empty(t, app.snapshot())
		})
	}
}

func TestMissingCheckFileIsAUsageError(t *testing.T) {
	app := newFixtureApp(t, testSecret)
	o := baseOptions(newFake(), app.url())
	o.CheckFile = filepath.Join(t.TempDir(), "missing.flow.yaml")
	assert.Equal(t, ExitUsage, execRun(t, o).code)
}
