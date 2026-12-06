package chaos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"echopoint-cli/internal/output"
)

const (
	statusPassed = "passed"
	statusFailed = "failed"
)

// ScheduleSummary is one fault schedule of a run.
type ScheduleSummary struct {
	Name        string `json:"name"`
	Steps       int    `json:"steps"`
	FailedSteps int    `json:"failed_steps"`
	Finding     string `json:"finding"`

	latencies []time.Duration
}

// Summary is the one result of a run: the JSON printed by -o json and the
// payload a later upload sends. It holds no event body, secret or app response.
type Summary struct {
	Provider   string            `json:"provider"`
	Seed       int64             `json:"seed"`
	CLIVersion string            `json:"cli_version"`
	EventCount int               `json:"event_count"`
	EventTypes []string          `json:"event_types"`
	DurationMs int64             `json:"duration_ms"`
	Status     string            `json:"status"`
	Schedules  []ScheduleSummary `json:"schedules"`
	Rerun      string            `json:"rerun"`
}

func (s Summary) failed() bool { return s.Status == statusFailed }

// ErrNotSignedIn is what an Uploader returns when there is no session; the run
// still reports, then exits 2.
var ErrNotSignedIn = errors.New("sign in with 'echopoint auth login' to upload")

// Uploader stores a finished summary and returns the stored run id. It is nil
// unless --upload was given.
type Uploader func(ctx context.Context, s Summary) (string, error)

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func rerunCommand(o Options, seed int64) string {
	parts := []string{
		"echopoint chaos stripe --forward-to",
		shellQuote(o.ForwardTo),
		"--seed",
		strconv.FormatInt(seed, 10),
	}
	if len(o.Events) > 0 {
		parts = append(parts, "--events", shellQuote(strings.Join(o.Events, ",")))
	}
	if o.CheckFile != "" {
		parts = append(parts, "--check", shellQuote(o.CheckFile))
	}
	if o.Repeat != defaultRepeat {
		parts = append(parts, "--repeat", strconv.Itoa(o.Repeat))
	}
	return strings.Join(parts, " ")
}

func printReport(w io.Writer, format output.Format, s Summary) error {
	switch format {
	case output.FormatJSON:
		return output.PrintJSON(w, s)
	case output.FormatYAML:
		return output.PrintYAML(w, s)
	case output.FormatTable:
	}
	rows := make([][]string, 0, len(s.Schedules))
	for _, sc := range s.Schedules {
		rows = append(rows, []string{
			sc.Name, strconv.Itoa(sc.Steps), strconv.Itoa(sc.FailedSteps), sc.Finding,
			millis(percentile50(sc.latencies)), millis(maxLatency(sc.latencies)),
		})
	}
	if err := output.PrintTableTo(w,
		[]string{"Schedule", "Steps", "Failed", "Finding", "p50", "Max"}, rows); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "\nStatus: %s\nSeed:   %d\nRerun:  %s\n", s.Status, s.Seed, s.Rerun)
	return err
}

func millis(d time.Duration) string {
	return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
}
