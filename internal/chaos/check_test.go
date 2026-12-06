package chaos

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ordersApp is a fixture with a state a check flow can read. Reading
// GET /orders ends an epoch: the next delivery starts from an empty state, so
// every schedule is judged on its own deliveries.
type ordersApp struct {
	*httptest.Server
	mu        sync.Mutex
	orders    []string
	readEpoch bool
}

func newOrdersApp(t *testing.T, racy bool) *ordersApp {
	t.Helper()
	app := &ordersApp{}
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook", func(w http.ResponseWriter, r *http.Request) {
		var raw [4096]byte
		n, _ := r.Body.Read(raw[:])
		body := raw[:n]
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
		app.readEpoch = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"count":%d}`, len(app.orders))
	})
	app.Server = httptest.NewServer(mux)
	t.Cleanup(app.Close)
	return app
}

func (a *ordersApp) startEpoch() {
	if a.readEpoch {
		a.orders, a.readEpoch = nil, false
	}
}

func (a *ordersApp) has(id string) bool {
	return slices.Contains(a.orders, id)
}

// racyInsert checks, then inserts, without holding the lock in between.
func (a *ordersApp) racyInsert(id string) {
	a.mu.Lock()
	a.startEpoch()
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
	a.startEpoch()
	if !a.has(id) {
		a.orders = append(a.orders, id)
	}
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

func TestCheckFlowFindsTheRaceUnderBurst(t *testing.T) { // A6
	app := newOrdersApp(t, true)
	o := baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.URL+"/webhook")
	o.CheckFile = writeFlow(t, ordersFlow(app.URL))
	res := execRun(t, o)

	require.Equal(t, ExitFinding, res.code, res.stderr+res.stdout)
	s := decodeSummary(t, res.stdout)
	assert.Equal(t, FindingCheck, findingOf(s, scheduleBur))
	assert.Equal(t, FindingNone, findingOf(s, scheduleDup))
	assert.Equal(t, FindingNone, findingOf(s, scheduleReo))
	// stale_signature is not asserted: the fixture's epoch reset leaves it empty by design
	assert.Contains(t, s.Rerun, "--check ")
}

func TestCheckFlowPassesAgainstASafeHandlerAndKeepsStdoutPure(t *testing.T) {
	app := newOrdersApp(t, false)
	o := baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.URL+"/webhook")
	o.CheckFile = writeFlow(t, ordersFlow(app.URL))
	res := execRun(t, o)

	require.Equal(t, ExitPassed, res.code, res.stderr)
	decodeSummary(t, res.stdout) // valid JSON and nothing else
	assert.NotContains(t, res.stdout+res.stderr, `"level"`, "no runner log line")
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
