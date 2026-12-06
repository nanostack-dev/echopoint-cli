package chaos

import (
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
