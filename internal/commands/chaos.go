package commands

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"echopoint-cli/internal/api"
	"echopoint-cli/internal/chaos"
)

const (
	chaosRepeatDefault = 10
	chaosProvider      = "stripe"
)

// newStripeCLI is replaced by tests that run the command in process.
var newStripeCLI = func() chaos.Stripe { return chaos.ExecStripe{} }

func newChaosCmd(state *AppState) *cobra.Command {
	cmd := &cobra.Command{
		Use:   chaosCommandName,
		Short: "Stress a local app with duplicated, reordered, concurrent and stale provider deliveries",
		Long: `Chaos tests how your local webhook handler behaves when a provider's delivery
goes wrong. It needs no Echopoint sign-in and sends nothing to Echopoint.`,
	}
	cmd.AddCommand(newChaosStripeCmd(state))
	return cmd
}

func newChaosStripeCmd(state *AppState) *cobra.Command {
	var (
		forwardTo string
		events    []string
		seed      int64
		repeat    int
		check     string
		upload    bool
	)
	cmd := &cobra.Command{
		Use:   chaosProvider,
		Short: "Capture Stripe test events and deliver them to a local app with faults",
		Long: `Capture Stripe test-mode events through the Stripe CLI, then deliver them to your
local webhook endpoint with faults, signing every delivery fresh with the
secret of 'stripe listen'. Everything stays on this machine: the target must
resolve to a loopback address, and nothing is sent to Echopoint.

Steps: the command starts 'stripe listen', waits for events (trigger some with
'stripe trigger checkout.session.completed'), closes the window after 1 s
without an event or 10 s, at most 50 events, then runs these schedules:

  baseline         each event once, in arrival order; a non-2xx stops the run
  duplicate        each event twice, same id and body, fresh timestamps (expects 2xx)
  reorder          the window shuffled with the seed (expects 2xx)
  burst            each event as 5 concurrent copies, --repeat times (expects 2xx)
  stale_signature  signed 10 minutes in the past (expects 4xx)

--check runs a flow file offline on the embedded engine after each fault
schedule, with inputs event_ids, event_types and schedule. The flow must not
use integration nodes, environment or secret variables, or webhook and email
waits.

A live-mode event stops the run: nothing is delivered. Stop any other
'stripe listen' that forwards to your app, or it delivers every event twice.

--upload stores the summary of the run in your workspace (needs a signed-in
session; the local report is printed first, and a failed upload only warns).
The stored summary holds counts, Stripe event types, the seed, schedule names
and findings, never a body, event id, target URL, app response or secret.

Output: -o table (the default) prints the report; -o json prints one JSON
object on stdout. Bodies, secrets and app responses are never printed.

Exit codes:
  0  every schedule passed
  1  a schedule has a finding
  2  usage or environment error`,
		Example: `  echopoint chaos stripe --forward-to http://localhost:3000/webhooks/stripe
  echopoint chaos stripe --forward-to http://localhost:3000/stripe --events checkout.session.completed,invoice.paid
  echopoint chaos stripe --forward-to http://localhost:3000/stripe --seed 7341 --repeat 20 -o json
  echopoint chaos stripe --forward-to http://localhost:3000/stripe --check orders.flow.yaml`,
		Args:          cobra.NoArgs,
		Annotations:   offlineWithStoredCredentials(),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if forwardTo == "" {
				return errors.New("--forward-to is required: the loopback URL of your webhook endpoint")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			code := chaos.Run(ctx, chaos.Options{
				ForwardTo:  forwardTo,
				Events:     events,
				Seed:       seed,
				SeedSet:    cmd.Flags().Changed("seed"),
				Repeat:     repeat,
				CheckFile:  check,
				Format:     state.OutputFormat,
				CLIVersion: buildVersion,
				Out:        cmd.OutOrStdout(),
				Err:        cmd.ErrOrStderr(),
				Stripe:     newStripeCLI(),
				Upload:     uploader(cmd, state, upload),
			})
			if code != 0 {
				return &exitCodeError{code: code}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&forwardTo, "forward-to", "",
		"Loopback URL of your webhook endpoint, such as http://localhost:3000/webhooks/stripe (required)")
	cmd.Flags().StringSliceVar(&events, "events", nil,
		"Only capture these Stripe event types, comma separated (passed to stripe listen)")
	cmd.Flags().Int64Var(&seed, "seed", 0, "Seed of the reorder shuffle; a random one is printed when omitted")
	cmd.Flags().IntVar(&repeat, "repeat", chaosRepeatDefault, "How many times each event is sent as a burst")
	cmd.Flags().StringVar(&check, "check", "",
		"Flow file (*.flow.yaml) to run offline after each fault schedule")
	cmd.Flags().BoolVar(&upload, "upload", false,
		"Store the run summary (counts, event types, seed, findings; never bodies, ids or URLs) in your workspace")
	_ = cmd.MarkFlagFilename("check", "yaml", "yml")
	return cmd
}

// uploader returns the --upload step, or nil without the flag. It sends only
// the fields of CreateChaosRunRequest.
func uploader(cmd *cobra.Command, state *AppState, upload bool) chaos.Uploader {
	if !upload {
		return nil
	}
	return func(_ context.Context, s chaos.Summary) (string, error) {
		if state.Token == "" && state.APIKey == "" {
			return "", chaos.ErrNotSignedIn
		}
		schedules := make([]api.ChaosSchedule, 0, len(s.Schedules))
		for _, sc := range s.Schedules {
			schedules = append(schedules, api.ChaosSchedule{
				Name:        api.ChaosScheduleName(sc.Name),
				Steps:       int32(sc.Steps),
				FailedSteps: int32(sc.FailedSteps),
				Finding:     api.ChaosFinding(sc.Finding),
			})
		}
		resp, err := state.Client.API().CreateChaosRunWithResponse(cmd.Context(), nil, api.CreateChaosRunRequest{
			Provider:   api.ChaosProvider(s.Provider),
			Seed:       s.Seed,
			CliVersion: s.CLIVersion,
			EventCount: int32(s.EventCount),
			EventTypes: s.EventTypes,
			DurationMs: s.DurationMs,
			Status:     api.ChaosRunStatus(s.Status),
			Schedules:  schedules,
		})
		if err != nil {
			return "", err
		}
		if resp.JSON201 == nil {
			return "", formatAPIError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON201.Id.String(), nil
	}
}
