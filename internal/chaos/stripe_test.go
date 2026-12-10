package chaos

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// installFakeStripe puts a `stripe` shell script first on PATH. It records its
// arguments and prints the secret in its banner, as the real CLI does.
func installFakeStripe(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in")
	}
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := `#!/bin/sh
echo "$@" >> "` + argsFile + `"
if [ "$2" = "--print-secret" ]; then
  echo "whsec_0123abcd"
  exit 0
fi
echo "Ready! Your webhook signing secret is whsec_0123abcd (^C to quit)"
echo "banner on stderr whsec_0123abcd" >&2
exec sleep 30
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "stripe"), []byte(script), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsFile
}

func TestExecStripeReadsTheSecretAndPassesEvents(t *testing.T) { // A13 with the real wrapper
	argsFile := installFakeStripe(t)
	s := ExecStripe{}
	require.NoError(t, s.Installed())
	secret, err := s.Secret(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "whsec_0123abcd", secret)

	proc, err := s.Listen(t.Context(), "http://127.0.0.1:9999", []string{"a.b", "c.d"})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		args, _ := os.ReadFile(argsFile)
		return strings.Contains(string(args), "--forward-to")
	}, 5*time.Second, 20*time.Millisecond)
	start := time.Now()
	require.NoError(t, proc.Close())
	assert.Less(t, time.Since(start), 5*time.Second, "the child is killed, not waited for")

	args, err := os.ReadFile(argsFile)
	require.NoError(t, err)
	assert.Contains(t, string(args), "listen --print-secret")
	assert.Contains(t, string(args), "listen --forward-to http://127.0.0.1:9999 --events a.b,c.d")
}

func TestExecStripeMissingGivesTheHint(t *testing.T) { // A8
	t.Setenv("PATH", t.TempDir())
	err := ExecStripe{}.Installed()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "https://docs.stripe.com/stripe-cli")
}

// writeStripeScript puts a `stripe` script first on PATH: --print-secret prints
// a secret, anything else runs listen.
func writeStripeScript(t *testing.T, listen string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nfor a in \"$@\"; do if [ \"$a\" = \"--print-secret\" ]; then echo whsec_abc123; exit 0; fi; done\n" + listen
	require.NoError(t, os.WriteFile(filepath.Join(dir, "stripe"), []byte(script), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestDeadStripeListenFailsFastWithARedactedTail(t *testing.T) { // F3, A5
	writeStripeScript(t, "echo 'Ready! Your webhook signing secret is whsec_abc123' >&2\n"+
		"echo 'FATAL: your API key has expired' >&2\nexit 1\n")
	app := newFixtureApp(t, "whsec_abc123")
	o := baseOptions(nil, app.url())
	o.Stripe = ExecStripe{}
	o.Wait = 20 * time.Second
	start := time.Now()
	res := execRun(t, o)

	assert.Less(t, time.Since(start), 10*time.Second, "returns when stripe listen exits, not at the deadline")
	assert.Equal(t, ExitUsage, res.code)
	assert.Contains(t, res.stderr, "stripe listen stopped")
	assert.Contains(t, res.stderr, "FATAL: your API key has expired")
	assert.NotContains(t, res.stderr, "whsec_abc123")
	assert.Contains(t, res.stderr, "whsec_[redacted]")
	assert.Empty(t, res.stdout)
	assert.Empty(t, app.snapshot())
}

// misSignedStripe delivers an event signed with another secret than the one it printed.
type misSignedStripe struct{ fakeStripe }

func (m *misSignedStripe) Listen(_ context.Context, forwardTo string, _ []string) (io.Closer, error) {
	go func() {
		body := eventBody("evt_1", "a.b", false)
		req, _ := http.NewRequest(http.MethodPost, forwardTo, strings.NewReader(body))
		req.Header.Set(signatureHeader, Sign("whsec_session", time.Now().Unix(), []byte(body)))
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	return io.NopCloser(strings.NewReader("")), nil
}

func TestMisSignedListenSaysSoAndEndsAtTheWaitTimeout(t *testing.T) { // F3
	app := newFixtureApp(t, testSecret)
	o := baseOptions(nil, app.url())
	o.Stripe = &misSignedStripe{fakeStripe{secret: testSecret}}
	o.Wait = 500 * time.Millisecond
	start := time.Now()
	res := execRun(t, o)

	assert.Less(t, time.Since(start), 10*time.Second)
	assert.Equal(t, ExitUsage, res.code)
	assert.Equal(t, 1, strings.Count(res.stderr, "signed with a different secret"), res.stderr)
	assert.Contains(t, res.stderr, "no Stripe event arrived within 500ms")
	assert.Empty(t, res.stdout)
	assert.Empty(t, app.snapshot())
}

func TestWaitEndsASilentListen(t *testing.T) {
	app := newFixtureApp(t, testSecret)
	o := baseOptions(newFake(), app.url())
	o.Wait = 300 * time.Millisecond
	res := execRun(t, o)
	assert.Equal(t, ExitUsage, res.code)
	assert.Contains(t, res.stderr, "no Stripe event arrived within 300ms")
}

func TestRedactHidesEverySecret(t *testing.T) {
	assert.Equal(t, "a whsec_[redacted] b whsec_[redacted]", Redact("a whsec_abc123 b whsec_X_y9"))
}
