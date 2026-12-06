package chaos

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"echopoint-cli/internal/output"
)

const testSecret = "whsec_unit_test_secret_0123456789"

// bodyMarker is placed in every event body; it must never be printed.
const bodyMarker = "CUSTOMER_PII_MARKER_8431"

// responseMarker is the value an app's response holds; a failed check must not print it.
const responseMarker = "APP_RESPONSE_VALUE_4242"

func eventBody(id, typ string, livemode any) string {
	live := ""
	switch v := livemode.(type) {
	case nil:
	case string:
		live = `,"livemode":` + v
	default:
		live = fmt.Sprintf(`,"livemode":%v`, v)
	}
	return fmt.Sprintf(`{"id":%q,"object":"event","type":%q%s,"data":{"object":{"email":%q}}}`,
		id, typ, live, bodyMarker)
}

// fakeStripe stands in for the Stripe CLI.
type fakeStripe struct {
	installErr error
	secret     string
	bodies     []string

	mu          sync.Mutex
	secretCalls int
	listenCalls int
	events      []string
	forwardTo   string
}

func (f *fakeStripe) Installed() error { return f.installErr }

func (f *fakeStripe) Secret(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secretCalls++
	return f.secret, nil
}

func (f *fakeStripe) Listen(_ context.Context, forwardTo string, events []string) (io.Closer, error) {
	f.mu.Lock()
	f.listenCalls++
	f.events = events
	f.forwardTo = forwardTo
	f.mu.Unlock()
	go func() {
		for _, body := range f.bodies {
			req, _ := http.NewRequest(http.MethodPost, forwardTo, strings.NewReader(body))
			req.Header.Set(signatureHeader, Sign(f.secret, time.Now().Unix(), []byte(body)))
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
		}
	}()
	return io.NopCloser(strings.NewReader("")), nil
}

// call is one delivery the fixture app received.
type call struct {
	at     time.Time
	header string
	body   []byte
	t      int64
}

// fixtureApp is a webhook endpoint on loopback.
type fixtureApp struct {
	*httptest.Server
	mu           sync.Mutex
	calls        []call
	status       int  // forced status; 0 verifies the signature
	acceptStale  bool // verifies the HMAC but not the timestamp
	secret       string
	handlerAfter func(w http.ResponseWriter, r *http.Request, body []byte)
}

func newFixtureApp(t *testing.T, secret string) *fixtureApp {
	t.Helper()
	app := &fixtureApp{secret: secret}
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook", app.handle)
	// a check endpoint whose answer holds a marker that must never be printed
	mux.HandleFunc("/orders", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"count":"` + responseMarker + `"}`))
	})
	app.Server = httptest.NewServer(mux)
	t.Cleanup(app.Close)
	return app
}

func (a *fixtureApp) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	header := r.Header.Get(signatureHeader)
	var ts int64
	for part := range strings.SplitSeq(header, ",") {
		if v, ok := strings.CutPrefix(part, "t="); ok {
			_, _ = fmt.Sscan(v, &ts)
		}
	}
	a.mu.Lock()
	a.calls = append(a.calls, call{at: time.Now(), header: header, body: body, t: ts})
	status, acceptStale := a.status, a.acceptStale
	a.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	valid := Verify(a.secret, header, body, time.Now())
	if acceptStale {
		valid = Verify(a.secret, header, body, time.Unix(ts, 0))
	}
	if !valid {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if a.handlerAfter != nil {
		a.handlerAfter(w, r, body)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (a *fixtureApp) snapshot() []call {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]call(nil), a.calls...)
}

func (a *fixtureApp) url() string { return a.URL + "/webhook" }

type result struct {
	code   int
	stdout string
	stderr string
}

// loopbackResolver maps every name to loopback.
func loopbackResolver(context.Context, string) ([]net.IP, error) {
	return []net.IP{net.ParseIP("127.0.0.1")}, nil
}

func baseOptions(f *fakeStripe, forwardTo string) Options {
	return Options{
		ForwardTo:   forwardTo,
		Seed:        7341,
		SeedSet:     true,
		Repeat:      2,
		Stripe:      f,
		Format:      output.FormatJSON,
		CLIVersion:  "vtest",
		QuietWindow: 150 * time.Millisecond,
		MaxWindow:   3 * time.Second,
	}
}

func execRun(t *testing.T, o Options) result {
	t.Helper()
	var out, errOut bytes.Buffer
	o.Out, o.Err = &out, &errOut
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	code := Run(ctx, o)
	return result{code: code, stdout: out.String(), stderr: errOut.String()}
}

func decodeSummary(t *testing.T, stdout string) Summary {
	t.Helper()
	var s Summary
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		t.Fatalf("stdout is not the summary JSON: %v\n%s", err, stdout)
	}
	if dec.More() {
		t.Fatalf("stdout has more than one JSON value:\n%s", stdout)
	}
	return s
}

func findingOf(s Summary, name string) string {
	for _, sc := range s.Schedules {
		if sc.Name == name {
			return sc.Finding
		}
	}
	return "missing"
}
