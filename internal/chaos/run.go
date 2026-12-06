package chaos

import (
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"echopoint-cli/internal/output"
)

// Exit codes of `echopoint chaos stripe`.
const (
	ExitPassed  = 0
	ExitFinding = 1
	ExitUsage   = 2

	defaultRepeat = 10
	defaultWait   = 2 * time.Minute
	providerName  = "stripe"
)

// Values of --schedule.
const (
	ScheduleDefault  = "default"
	ScheduleBaseline = "baseline"
	ScheduleReorder  = "reorder"
)

// Options configure one run. Zero values take the v1 defaults.
type Options struct {
	ForwardTo  string
	Events     []string
	Seed       int64
	SeedSet    bool
	Repeat     int
	RepeatSet  bool // an explicit --repeat 0 is an error, not the default
	Schedule   string
	Wait       time.Duration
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

func validate(o *Options) error {
	if o.ForwardTo == "" {
		return errors.New("--forward-to is required: the loopback URL of your webhook endpoint")
	}
	switch o.Schedule {
	case "", ScheduleDefault, ScheduleBaseline, ScheduleReorder:
	default:
		return fmt.Errorf("--schedule must be %s, %s or %s, not %q",
			ScheduleDefault, ScheduleBaseline, ScheduleReorder, o.Schedule)
	}
	if (o.RepeatSet || o.Repeat != 0) && o.Repeat < 1 {
		return errors.New("--repeat must be at least 1")
	}
	if o.Wait < 0 {
		return errors.New("--wait must be positive")
	}
	return nil
}

func execute(parent context.Context, o *Options) error {
	if err := validate(o); err != nil {
		return err
	}
	applyDefaults(o)
	o.Err = &lockedWriter{w: o.Err} // the receiver and the run both write to it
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
	// The API requires a seed, and only the reorder schedule uses it.
	seed := o.Seed
	if !o.SeedSet {
		if seed, err = randomSeed(); err != nil {
			return err
		}
	}
	if o.Schedule == ScheduleReorder {
		fmt.Fprintf(o.Err, "seed: %d\n", seed)
	}

	events, err := capture(ctx, cancel, o, secret)
	if err != nil {
		return err
	}
	if o.Schedule == ScheduleReorder && len(events) < 2 {
		return fmt.Errorf("--schedule reorder needs at least two events in the window and it had %d; "+
			"trigger one that sends several, for example 'stripe trigger customer.subscription.created', "+
			"or trigger two events; nothing was delivered", len(events))
	}
	summary, err := deliverAll(ctx, o, target, secret, seed, events, check)
	if err != nil {
		return err
	}
	if err := printReport(o.Out, o.Format, summary); err != nil {
		return err
	}
	if o.Upload != nil {
		// an upload never changes the exit code of the run
		id, err := o.Upload(ctx, summary)
		if err != nil {
			fmt.Fprintf(o.Err, "warning: the run was not uploaded: %v\n", err)
		} else {
			fmt.Fprintf(o.Err, "uploaded chaos run %s\n", id)
		}
	}
	if summary.failed() {
		return errFinding
	}
	return nil
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func applyDefaults(o *Options) {
	if o.Repeat == 0 {
		o.Repeat = defaultRepeat
	}
	if o.Wait == 0 {
		o.Wait = defaultWait
	}
	if o.Schedule == "" {
		o.Schedule = ScheduleDefault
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
	col.onRejected = func() {
		fmt.Fprintln(o.Err, "an event arrived signed with a different secret than "+
			"'stripe listen --print-secret' reported; it is ignored. Check that no other 'stripe listen' "+
			"forwards here and that the Stripe CLI is logged in to the account you mean")
	}
	srv := serve(ln, col)
	// the receiver stays up through delivery so a live event is still caught
	context.AfterFunc(ctx, func() { _ = srv.Close() })

	proc, err := o.Stripe.Listen(ctx, "http://"+ln.Addr().String(), o.Events)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(ctx, func() { _ = proc.Close() })
	captured := make(chan struct{})
	defer close(captured)
	if w, ok := proc.(Watched); ok {
		go watchListen(ctx, cancel, w, captured)
	}

	fmt.Fprintln(o.Err, "Listening for Stripe test events. In another terminal, trigger some, for example:")
	fmt.Fprintln(o.Err, "  stripe trigger checkout.session.completed")
	fmt.Fprintln(o.Err, "Warning: any other `stripe listen` forwarding to your app delivers every event twice "+
		"and spoils the schedules; stop it first.")

	events, err := col.window(ctx, o.Wait, o.QuietWindow, o.MaxWindow)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			return nil, cause
		}
		if errors.Is(err, errNoEvent) {
			return nil, fmt.Errorf("no Stripe event arrived within %s; trigger one with "+
				"'stripe trigger <event>' or raise --wait; nothing was delivered", o.Wait)
		}
		return nil, errors.New("stopped before any event was captured; nothing was delivered")
	}
	return events, nil
}

// watchListen ends the run when `stripe listen` dies before the window closed.
func watchListen(ctx context.Context, cancel context.CancelCauseFunc, w Watched, captured <-chan struct{}) {
	select {
	case <-ctx.Done():
	case <-captured:
	case err := <-w.Exited():
		if ctx.Err() != nil {
			return
		}
		msg := "stripe listen stopped before the events were captured"
		if err != nil {
			msg += " (" + err.Error() + ")"
		}
		if tail := strings.TrimSpace(Redact(w.Tail())); tail != "" {
			msg += "; its output ended with:\n" + tail
		}
		cancel(errors.New(msg))
	}
}

func deliverAll(
	ctx context.Context, o *Options, target *Target, secret string, seed int64, events []Event, check *checkFlow,
) (Summary, error) {
	started := time.Now()
	d := &deliverer{target: target, client: target.Client(), secret: secret, now: o.Now}
	fmt.Fprintf(o.Err, "captured %d event(s); delivering to the app\n", len(events))

	summary := Summary{
		Provider: providerName, Seed: seed, CLIVersion: o.CLIVersion, EventCount: len(events),
		EventTypes: eventTypes(events), Status: statusPassed, Schedules: []ScheduleSummary{},
		Rerun: rerunCommand(*o, seed),
	}
	var plan []func() *scheduleRun
	switch o.Schedule {
	case ScheduleBaseline:
		plan = []func() *scheduleRun{func() *scheduleRun { return d.baseline(ctx, events) }}
	case ScheduleReorder:
		// reorder is the first delivery of the window: after any other schedule
		// every event is already known to the app and the order no longer matters
		plan = []func() *scheduleRun{func() *scheduleRun { return d.reorder(ctx, events, seed) }}
	default:
		plan = []func() *scheduleRun{
			func() *scheduleRun { return d.burst(ctx, events, o.Repeat) },
			func() *scheduleRun { return d.duplicate(ctx, events) },
			func() *scheduleRun { return d.stale(ctx, events) },
		}
	}

	checkFailed := false
	for _, step := range plan {
		run := step()
		if err := stopped(ctx); err != nil {
			return Summary{}, err
		}
		if run.rejected != nil {
			return Summary{}, rejectionError(*run.rejected)
		}
		// stale_signature is judged on its status: the app should have refused it
		if check != nil && !checkFailed && run.name != scheduleStal {
			passed, detail, err := check.run(ctx, run.name, run.order)
			if stoppedErr := stopped(ctx); stoppedErr != nil {
				return Summary{}, stoppedErr
			}
			if err != nil {
				return Summary{}, err
			}
			if !passed {
				checkFailed = true
				run.checkFails = true
				fmt.Fprintf(o.Err, "check failed after %s: %s\n", run.name, detail)
			}
		}
		finding := run.finding()
		if finding != FindingNone {
			summary.Status = statusFailed
		}
		summary.Schedules = append(summary.Schedules, ScheduleSummary{
			Name: run.name, Steps: run.steps, FailedSteps: run.failed, Finding: finding, latencies: run.latencies,
		})
	}
	summary.DurationMs = time.Since(started).Milliseconds()
	return summary, nil
}

// rejectionError explains a first delivery the app did not accept.
func rejectionError(d delivery) error {
	if d.err != nil {
		return fmt.Errorf("the app could not be reached or refused the delivery: %w", unwrapURLError(d.err))
	}
	msg := fmt.Sprintf("the app answered HTTP %d to the first delivery of a valid event; nothing was tested", d.status)
	if d.status == http.StatusBadRequest || d.status == http.StatusUnauthorized || d.status == http.StatusForbidden {
		msg += "; it may verify with a different secret than stripe listen"
	}
	return errors.New(msg)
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
