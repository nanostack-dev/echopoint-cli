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

type process struct{ cmd *exec.Cmd }

func (p process) Close() error {
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	_ = p.cmd.Wait()
	return nil
}

func (ExecStripe) Listen(ctx context.Context, forwardTo string, events []string) (io.Closer, error) {
	args := []string{"listen", "--forward-to", forwardTo}
	if len(events) > 0 {
		args = append(args, "--events", strings.Join(events, ","))
	}
	cmd := exec.CommandContext(ctx, "stripe", args...)
	// The banner of stripe listen prints the secret: it never reaches a terminal.
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start stripe listen: %w", err)
	}
	return process{cmd: cmd}, nil
}
