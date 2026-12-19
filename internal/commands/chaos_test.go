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

	"echopoint-cli/internal/auth"
	"echopoint-cli/internal/chaos"
)

type refusingStripe struct{ called bool }

func (r *refusingStripe) Installed() error { r.called = true; return nil }
func (r *refusingStripe) Secret(context.Context) (string, error) {
	r.called = true
	return "", nil
}
func (r *refusingStripe) Listen(context.Context, string, []string) (io.Closer, error) {
	r.called = true
	return io.NopCloser(strings.NewReader("")), nil
}

func TestChaosStripeIsRegisteredAndDocumented(t *testing.T) {
	stdout, _, code := runCLI(t, "chaos", "stripe", "--help")
	assert.Zero(t, code)
	for _, want := range []string{"--forward-to", "--events", "--seed", "--repeat", "--check", "--upload", "--schedule", "--wait", "Nothing is sent to Echopoint unless you pass --upload", "Exit codes:", "stripe trigger"} {
		assert.Contains(t, stdout, want)
	}
	help, _, _ := runCLI(t, "--help")
	assert.Contains(t, help, "chaos")
}

func TestChaosStripeUsageErrorsExitTwoAndWorkSignedOut(t *testing.T) { // A7b
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ECHOPOINT_API_KEY", "")
	for name, args := range map[string][]string{
		"missing --forward-to": {"chaos", "stripe"},
		"--repeat 0":           {"chaos", "stripe", "--forward-to", "http://127.0.0.1:9/hook", "--repeat", "0"},
		"--wait 0":             {"chaos", "stripe", "--forward-to", "http://127.0.0.1:9/hook", "--wait", "0s"},
		"unknown schedule":     {"chaos", "stripe", "--forward-to", "http://127.0.0.1:9/hook", "--schedule", "all"},
	} {
		t.Run(name, func(t *testing.T) {
			_, stderr, code := runCLI(t, args...)
			assert.Equal(t, 2, code, stderr)
			assert.NotEmpty(t, stderr)
		})
	}
	_, stderr, _ := runCLI(t, "chaos", "stripe")
	assert.Contains(t, stderr, "--forward-to is required")
}

func TestChaosStripeWithoutUploadMakesNoRequestToEchopointOrTheOAuthIssuer(t *testing.T) { // A3
	var (
		mu   sync.Mutex
		hits []string
	)
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"fresh","refresh_token":"r2","expires_in":3600,"organizations":[]}`))
	}))
	defer stub.Close()
	fake := &refusingStripe{}
	original := newStripeCLI
	newStripeCLI = func() chaos.Stripe { return fake }
	defer func() { newStripeCLI = original }()
	run := func() {
		root := NewRootCmd()
		var out, errOut bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&errOut)
		// a remote target fails at once: only the setup before it is of interest
		root.SetArgs(
			[]string{"chaos", "stripe", "--forward-to", "http://203.0.113.10:8080/hook", "--api-url", stub.URL},
		)
		_ = root.Execute()
	}

	// a bearer token without an organization used to trigger GET /me
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ECHOPOINT_API_KEY", "")
	t.Setenv("ECHOPOINT_ORGANIZATION_ID", "")
	t.Setenv("ECHOPOINT_TOKEN", "bearer_test_tok")
	run()
	assert.Empty(t, hits, "token, no --upload")

	// a stored session about to expire used to trigger POST /oauth/token
	t.Setenv("ECHOPOINT_TOKEN", "")
	expired := time.Now().Add(-10 * time.Second).UTC()
	_, err := auth.SaveCredentials("default", auth.Credentials{
		AccessToken: "old", RefreshToken: "rt_1", ExpiresAt: &expired,
		OAuthIssuer: stub.URL, OAuthClientID: "cid", OrganizationID: "org_1",
	})
	require.NoError(t, err)
	run()
	assert.Empty(t, hits, "expiring stored session, no --upload")
}
func TestChaosStripeRefusesARemoteTargetBeforeTouchingStripe(t *testing.T) {
	var hits int
	remote := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer remote.Close()
	fake := &refusingStripe{}
	original := newStripeCLI
	newStripeCLI = func() chaos.Stripe { return fake }
	defer func() { newStripeCLI = original }()

	root := NewRootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"chaos", "stripe", "--forward-to", "http://203.0.113.10:8080/hook", "-o", "json"})
	err := root.Execute()

	require.Error(t, err)
	assert.Equal(t, 2, exitCodeFrom(err))
	assert.False(t, fake.called)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "not a loopback address")
	assert.Zero(t, hits)
	assert.False(t, json.Valid(stdout.Bytes()))
}

func TestChaosStripeMissingStripeCLIExitsTwoWithTheHint(t *testing.T) { // A8 through the binary
	t.Setenv("PATH", t.TempDir())
	_, stderr, code := runCLI(t, "chaos", "stripe", "--forward-to", "http://127.0.0.1:9/hook")
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr, "https://docs.stripe.com/stripe-cli")
}
