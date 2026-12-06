package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	for _, want := range []string{"--forward-to", "--events", "--seed", "--repeat", "--check", "Exit codes:", "stripe trigger"} {
		assert.Contains(t, stdout, want)
	}
	assert.NotContains(t, stdout, "--upload")
	help, _, _ := runCLI(t, "--help")
	assert.Contains(t, help, "chaos")
}

func TestChaosStripeRequiresForwardToAndWorksSignedOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ECHOPOINT_API_KEY", "")
	_, stderr, code := runCLI(t, "chaos", "stripe")
	assert.Equal(t, 1, code, "a missing flag is a cobra error")
	assert.Contains(t, stderr, "--forward-to is required")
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
