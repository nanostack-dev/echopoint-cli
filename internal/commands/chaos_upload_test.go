package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"echopoint-cli/internal/chaos"
)

const (
	uploadSecret = "whsec_upload_test_secret"
	uploadMarker = "CUSTOMER_PII_MARKER_UPLOAD"
	uploadEvtID  = "evt_upload_unique_id"
)

type postingStripe struct{}

func (postingStripe) Installed() error                       { return nil }
func (postingStripe) Secret(context.Context) (string, error) { return uploadSecret, nil }
func (postingStripe) Listen(_ context.Context, to string, _ []string) (io.Closer, error) {
	go func() {
		body := `{"id":"` + uploadEvtID + `","type":"invoice.paid","livemode":false,"email":"` + uploadMarker + `"}`
		req, _ := http.NewRequest(http.MethodPost, to, strings.NewReader(body))
		req.Header.Set("Stripe-Signature", chaos.Sign(uploadSecret, time.Now().Unix(), []byte(body)))
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	return io.NopCloser(strings.NewReader("")), nil
}

type chaosAPI struct {
	*httptest.Server
	mu     sync.Mutex
	bodies [][]byte
	paths  []string
}

func newChaosAPI(t *testing.T, status int) *chaosAPI {
	t.Helper()
	a := &chaosAPI{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		a.mu.Lock()
		a.bodies = append(a.bodies, body)
		a.paths = append(a.paths, r.URL.Path)
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusCreated {
			_, _ = w.Write([]byte(`{"id":"6f1d1c1e-8a6e-4c43-9a3e-0d3f1f6a0a11","created_at":"2026-12-06T00:00:00Z",` +
				`"created_by":"u","provider":"stripe","seed":1,"cli_version":"v","event_count":1,"event_types":[],` +
				`"duration_ms":1,"status":"passed","schedules":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"errors":[{"code":"X","message":"boom"}]}`))
	}))
	t.Cleanup(a.Close)
	return a
}

func runChaosUpload(t *testing.T, apiURL string, extra ...string) (string, string, error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ECHOPOINT_API_KEY", "")
	t.Setenv("ECHOPOINT_TOKEN", "")
	app := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }),
	)
	defer app.Close()
	original := newStripeCLI
	newStripeCLI = func() chaos.Stripe { return postingStripe{} }
	defer func() { newStripeCLI = original }()

	root := NewRootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	args := []string{"chaos", "stripe", "--forward-to", app.URL + "/hook/secret-path", "--repeat", "1", "--upload",
		"--seed", "9007199254740993", "-o", "json", "--api-url", apiURL}
	root.SetArgs(append(args, extra...))
	err := root.Execute()
	return stdout.String(), stderr.String(), err
}

func TestChaosUploadSendsOnlyTheSummary(t *testing.T) { // A14
	api := newChaosAPI(t, http.StatusCreated)
	stdout, stderr, err := runChaosUpload(
		t,
		api.URL,
		"--api-key",
		"ek_test",
		"--org",
		"6f1d1c1e-8a6e-4c43-9a3e-0d3f1f6a0a22",
	)
	// the fixture app accepts everything, so the stale schedule is a finding: exit 1 is the run's own code
	require.Equal(t, 1, exitCodeFrom(err), stderr)
	require.Len(t, api.bodies, 1)
	assert.Equal(t, "/chaos-runs", api.paths[0])

	var sent map[string]any
	require.NoError(t, json.Unmarshal(api.bodies[0], &sent))
	keys := make([]string, 0, len(sent))
	for k := range sent {
		keys = append(keys, k)
	}
	assert.ElementsMatch(
		t,
		[]string{
			"provider",
			"seed",
			"cli_version",
			"event_count",
			"event_types",
			"duration_ms",
			"status",
			"schedules",
		},
		keys,
	)
	raw := string(api.bodies[0])
	for _, forbidden := range []string{uploadEvtID, uploadMarker, uploadSecret, "127.0.0.1", "secret-path", "rerun", "whsec_"} {
		assert.NotContains(t, raw, forbidden)
	}
	assert.Contains(t, raw, `"seed":9007199254740993`)
	assert.True(t, json.Valid([]byte(stdout)))
	assert.Contains(t, stderr, "uploaded chaos run 6f1d1c1e-8a6e-4c43-9a3e-0d3f1f6a0a11")
}

func TestChaosUploadWithoutASessionExitsTwoBeforeStripeStarts(t *testing.T) { // F5
	api := newChaosAPI(t, http.StatusCreated)
	fake := &refusingStripe{}
	original := newStripeCLI
	newStripeCLI = func() chaos.Stripe { return fake }
	defer func() { newStripeCLI = original }()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ECHOPOINT_API_KEY", "")
	t.Setenv("ECHOPOINT_TOKEN", "")

	root := NewRootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(
		[]string{"chaos", "stripe", "--forward-to", "http://127.0.0.1:9/hook", "--upload", "--api-url", api.URL},
	)
	err := root.Execute()

	assert.Equal(t, 2, exitCodeFrom(err))
	assert.False(t, fake.called, "nothing started")
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "echopoint auth login")
	assert.Empty(t, api.bodies)
}

func TestChaosUploadFailureWarnsAndKeepsTheRunExitCode(t *testing.T) {
	api := newChaosAPI(t, http.StatusInternalServerError)
	stdout, stderr, err := runChaosUpload(
		t,
		api.URL,
		"--api-key",
		"ek_test",
		"--org",
		"6f1d1c1e-8a6e-4c43-9a3e-0d3f1f6a0a22",
	)
	assert.Equal(t, 1, exitCodeFrom(err), "the run's own exit code: "+stderr)
	assert.True(t, json.Valid([]byte(stdout)))
	assert.Contains(t, stderr, "warning: the run was not uploaded")
}
