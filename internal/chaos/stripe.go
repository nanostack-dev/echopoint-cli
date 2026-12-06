package chaos

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"
)

// InstallHint is printed when the Stripe CLI is not on PATH.
const InstallHint = "the Stripe CLI is not installed or not on PATH; install it from https://docs.stripe.com/stripe-cli"

var secretPattern = regexp.MustCompile(`whsec_[A-Za-z0-9]+`)

// Stripe is the part of the Stripe CLI chaos uses. Tests replace it.
type Stripe interface {
	// Installed reports whether the Stripe CLI can be run.
	Installed() error
	// Secret returns the webhook signing secret `stripe listen` signs with.
	Secret(ctx context.Context) (string, error)
	// Listen starts `stripe listen` forwarding to forwardTo, limited to events
	// when given. Closing the result stops it.
	Listen(ctx context.Context, forwardTo string, events []string) (io.Closer, error)
}

// ExecStripe runs the stripe binary found on PATH.
type ExecStripe struct{}

func (ExecStripe) Installed() error {
	if _, err := exec.LookPath("stripe"); err != nil {
		return errors.New(InstallHint)
	}
	return nil
}

func (ExecStripe) Secret(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "stripe", "listen", "--print-secret")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return "", errors.New("stripe listen --print-secret failed; run 'stripe login' first")
	}
	secret := secretPattern.FindString(out.String())
	if secret == "" {
		return "", errors.New("stripe listen --print-secret printed no whsec_ secret")
	}
	return secret, nil
}

// Watched is implemented by the result of Listen when it can tell that the
// process ended on its own, and what it printed last.
type Watched interface {
	// Exited receives once, with the wait error, when the process ends.
	Exited() <-chan error
	// Tail is the end of what the process printed, bounded in size. It may
	// hold a signing secret: print it only through Redact.
	Tail() string
}

// Redact hides every webhook signing secret in text.
func Redact(text string) string { return redactPattern.ReplaceAllString(text, "whsec_[redacted]") }

var redactPattern = regexp.MustCompile(`whsec_\w+`)

const maxTailBytes = 4 << 10

// tailBuffer keeps the last maxTailBytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > maxTailBytes {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-maxTailBytes:]...)
		// start on a line, so a secret is never cut in half and escapes Redact
		if i := bytes.IndexByte(t.buf, '\n'); i >= 0 {
			t.buf = t.buf[i+1:]
		}
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

type process struct {
	cmd    *exec.Cmd
	tail   *tailBuffer
	exited chan error // buffered, receives the wait error once
	done   chan struct{}
}

func (p *process) Exited() <-chan error { return p.exited }
func (p *process) Tail() string         { return p.tail.String() }

func (p *process) Close() error {
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	<-p.done
	return nil
}

func (ExecStripe) Listen(ctx context.Context, forwardTo string, events []string) (io.Closer, error) {
	args := []string{"listen", "--forward-to", forwardTo}
	if len(events) > 0 {
		args = append(args, "--events", strings.Join(events, ","))
	}
	cmd := exec.CommandContext(ctx, "stripe", args...)
	// The banner of stripe listen prints the secret: the output is kept in a
	// bounded buffer for a failure message, which redacts it.
	tail := &tailBuffer{}
	cmd.Stdout, cmd.Stderr = tail, tail
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start stripe listen: %w", err)
	}
	p := &process{cmd: cmd, tail: tail, exited: make(chan error, 1), done: make(chan struct{})}
	go func() {
		p.exited <- cmd.Wait()
		close(p.done)
	}()
	return p, nil
}
