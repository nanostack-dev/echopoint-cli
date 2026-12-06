package chaos

import (
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"echopoint-cli/internal/output"
)

// Exit codes of `echopoint chaos stripe`.
const (
	ExitPassed  = 0
	ExitFinding = 1
	ExitUsage   = 2

	defaultRepeat = 10
	providerName  = "stripe"
)

// Options configure one run. Zero values take the v1 defaults.
type Options struct {
	ForwardTo  string
	Events     []string
	Seed       int64
	SeedSet    bool
	Repeat     int
	CheckFile  string
	Format     output.Format
	CLIVersion string
	Out, Err   io.Writer

	// Injected for tests.
	Stripe      Stripe
	Resolver    Resolver
	Now         func() time.Time
	QuietWindow time.Duration
	MaxWindow   time.Duration

	// Upload stores the summary after the report; nil means --upload was not given.
	Upload Uploader
}

// Run captures a window of Stripe test events, delivers it to the target with
// faults and reports. It returns the exit code and has printed any message.
func Run(ctx context.Context, o Options) int {
	if err := execute(ctx, &o); err != nil {
		if !errors.Is(err, errFinding) {
			fmt.Fprintln(o.Err, "chaos:", err)
			return ExitUsage
		}
		return ExitFinding
	}
	return ExitPassed
}

var errFinding = errors.New("finding")

func execute(parent context.Context, o *Options) error {
	applyDefaults(o)
	if o.Repeat < 1 {
		return errors.New("--repeat must be at least 1")
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)

	target, err := ParseTarget(ctx, o.ForwardTo, o.Resolver)
	if err != nil {
		return err
	}
	var check *checkFlow
	if o.CheckFile != "" {
		if check, err = loadCheck(o.CheckFile, o.Err); err != nil {
			return err
		}
	}
	if err = o.Stripe.Installed(); err != nil {
		return err
	}
	secret, err := o.Stripe.Secret(ctx)
	if err != nil {
		return err
	}
	seed := o.Seed
	if !o.SeedSet {
		if seed, err = randomSeed(); err != nil {
			return err
		}
	}
	fmt.Fprintf(o.Err, "seed: %d\n", seed)

	events, err := capture(ctx, cancel, o, secret)
	if err != nil {
		return err
	}
	summary, err := deliverAll(ctx, o, target, secret, seed, events, check)
	if err != nil {
		return err
	}
	if err := printReport(o.Out, o.Format, summary); err != nil {
		return err
	}
	if o.Upload != nil {
		id, err := o.Upload(ctx, summary)
		switch {
		case errors.Is(err, ErrNotSignedIn):
			return err
		case err != nil:
			fmt.Fprintf(o.Err, "warning: the run was not uploaded: %v\n", err)
		default:
			fmt.Fprintf(o.Err, "uploaded chaos run %s\n", id)
		}
	}
	if summary.failed() {
		return errFinding
	}
	return nil
}

func applyDefaults(o *Options) {
	if o.Repeat == 0 {
		o.Repeat = defaultRepeat
	}
	if o.Stripe == nil {
		o.Stripe = ExecStripe{}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.QuietWindow == 0 {
		o.QuietWindow = defaultQuietWindow
	}
	if o.MaxWindow == 0 {
		o.MaxWindow = defaultMaxWindow
	}
	if o.Format == "" {
		o.Format = output.FormatTable
	}
}

func randomSeed() (int64, error) {
	var b [8]byte
	if _, err := crand.Read(b[:]); err != nil {
		return 0, err
	}
	// below 2^53 so the seed survives a JSON number in JavaScript
	return int64(binary.BigEndian.Uint64(b[:]) & (1<<53 - 1)), nil
}

// capture starts the receiver and `stripe listen`, then waits for the window.
func capture(ctx context.Context, cancel context.CancelCauseFunc, o *Options, secret string) ([]Event, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen on loopback: %w", err)
	}
	col := newCollector(secret, o.Now, func(cause error) { cancel(cause) })
	srv := serve(ln, col)
	// the receiver stays up through delivery so a live event is still caught
	context.AfterFunc(ctx, func() { _ = srv.Close() })

	proc, err := o.Stripe.Listen(ctx, "http://"+ln.Addr().String(), o.Events)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(ctx, func() { _ = proc.Close() })

	fmt.Fprintln(o.Err, "Listening for Stripe test events. In another terminal, trigger some, for example:")
	fmt.Fprintln(o.Err, "  stripe trigger checkout.session.completed")
	fmt.Fprintln(o.Err, "Warning: any other `stripe listen` forwarding to your app delivers every event twice "+
		"and spoils the schedules; stop it first.")

	events, err := col.window(ctx, o.QuietWindow, o.MaxWindow)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			return nil, cause
		}
		return nil, errors.New("stopped before any event was captured; nothing was delivered")
	}
	return events, nil
}

func deliverAll(
	ctx context.Context, o *Options, target *Target, secret string, seed int64, events []Event, check *checkFlow,
) (Summary, error) {
	started := time.Now()
	d := &deliverer{target: target, client: target.Client(), secret: secret, now: o.Now}
	fmt.Fprintf(o.Err, "captured %d event(s); delivering to the app\n", len(events))

	base, rejected := d.baseline(ctx, events)
	if err := stopped(ctx); err != nil {
		return Summary{}, err
	}
	if rejected != nil {
		return Summary{}, baselineError(*rejected)
	}
	faults := []func() *scheduleRun{
		func() *scheduleRun { return d.duplicate(ctx, events) },
		func() *scheduleRun { return d.reorder(ctx, events, seed) },
		func() *scheduleRun { return d.burst(ctx, events, o.Repeat) },
		func() *scheduleRun { return d.stale(ctx, events) },
	}
	summary := Summary{
		Provider: providerName, Seed: seed, CLIVersion: o.CLIVersion, EventCount: len(events),
		EventTypes: eventTypes(events), Status: statusPassed, Schedules: []ScheduleSummary{},
		Rerun: rerunCommand(*o, seed),
	}
	add := func(run *scheduleRun) {
		finding := run.finding()
		if finding != FindingNone {
			summary.Status = statusFailed
		}
		summary.Schedules = append(summary.Schedules, ScheduleSummary{
			Name: run.name, Steps: run.steps, FailedSteps: run.failed, Finding: finding, latencies: run.latencies,
		})
	}
	add(base)
	for _, fault := range faults {
		run := fault()
		if err := stopped(ctx); err != nil {
			return Summary{}, err
		}
		if check != nil {
			passed, err := check.run(ctx, run.name, run.order)
			if err != nil {
				return Summary{}, err
			}
			run.checkFails = !passed
		}
		add(run)
	}
	summary.DurationMs = time.Since(started).Milliseconds()
	return summary, nil
}

func baselineError(d delivery) error {
	if d.err != nil {
		return fmt.Errorf("the app could not be reached or refused the delivery: %w", unwrapURLError(d.err))
	}
	return errors.New("the app rejected a valid delivery; it may verify with a different secret than stripe listen")
}

// stopped reports why a run was cut short: a live event or an interrupt.
func stopped(ctx context.Context) error {
	cause := context.Cause(ctx)
	switch {
	case cause == nil:
		return nil
	case errors.Is(cause, context.Canceled):
		return errors.New("interrupted")
	}
	return cause
}
