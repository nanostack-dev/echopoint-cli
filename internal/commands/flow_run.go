package commands

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"

	"echopoint-cli/internal/api"
	"echopoint-cli/internal/localflow"
	"echopoint-cli/internal/output"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
)

// Exit codes for `echopoint flow run`.
const (
	exitSuccess    = 0
	exitFlowFailed = 1
	exitCancelled  = 2
	exitError      = 3
	exitTimeout    = 4
)

const cliRunnerID = "echopoint-cli"

var errParallelTooLow = errors.New("--parallel must be >= 1")

const (
	statusCompleted        = "completed"
	statusFailed           = "failed"
	statusCancelled        = "cancelled"
	statusError            = "error"
	githubActionsTrueValue = "true"
)

// maxTagResolvedFlows is the default cap on how many flows a single --tag selection may
// launch, guarding against an over-broad tag filter accidentally launching a huge batch from
// CI. --max-flows raises it for a suite known to be larger, up to maxTagScannedFlows.
const maxTagResolvedFlows = 50

// Flow search returns at most tagSearchPageSize items per page. With --ignore-modules the CLI
// walks next_cursor through every match to drop function flows client-side, and refuses to scan more than
// maxTagScannedFlows matches so an over-broad tag cannot turn into an unbounded crawl.
const (
	tagSearchPageSize   = 100
	maxTagScannedFlows  = 1000
	ignoreModulesNotice = "Skipped %d function flow(s) matched by the tags.\n"
)

// statusForExit maps a CLI exit code to the stable status string surfaced in JSON output and
// to the GitHub Action. Flow failures are "failed"; launch/runner/publish/timeout problems are
// "error" so callers can distinguish a failing flow from broken infrastructure.
func statusForExit(code int) string {
	switch code {
	case exitSuccess:
		return statusCompleted
	case exitFlowFailed:
		return statusFailed
	case exitCancelled:
		return statusCancelled
	default: // exitError, exitTimeout
		return statusError
	}
}

// FlowRunResult holds the per-flow result for JSON output.
type FlowRunResult struct {
	ExecutionID  string        `json:"execution_id"`
	FlowID       string        `json:"flow_id"`
	FlowURL      string        `json:"flow_url,omitempty"`
	Status       string        `json:"status"`
	Success      bool          `json:"success"`
	ExitCode     int           `json:"exit_code"`
	DurationMs   int64         `json:"duration_ms"`
	ErrorMessage *string       `json:"error_message"`
	Nodes        []FlowRunNode `json:"nodes"`

	// A run of a flow file has these too.
	File      string   `json:"file,omitempty"`
	Name      string   `json:"name,omitempty"`
	Artifacts []string `json:"artifacts,omitempty"`

	// folder is where the artifacts are.
	folder string
	// notes are lines of the summary, such as a picture that was left out.
	notes []string
	// unrecorded is for a stored flow that ran and that EchoPoint keeps nothing of.
	unrecorded bool
}

// label is how the summaries name the flow.
func (r FlowRunResult) label() string {
	if r.File != "" {
		return r.File
	}
	return r.FlowID
}

// FlowRunNode holds a node summary for JSON output.
type FlowRunNode struct {
	NodeID      string             `json:"node_id"`
	DisplayName string             `json:"display_name"`
	NodeType    string             `json:"node_type"`
	Status      string             `json:"status"`
	DurationMs  *int               `json:"duration_ms"`
	ErrorMsg    *string            `json:"error_message"`
	Assertions  []AssertionSummary `json:"assertions,omitempty"`
	PageErrors  []PageErrorSummary `json:"page_errors,omitempty"`
}

// PageErrorSummary mirrors an error of a page that failed a browser step with
// fail_on_page_errors. Step counts from 0, as in result.json and in the API.
type PageErrorSummary struct {
	Step    int    `json:"step"`
	Page    string `json:"page,omitempty"`
	Message string `json:"message"`
	Times   int    `json:"times"`
	URL     string `json:"url,omitempty"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Stack   string `json:"stack,omitempty"`
}

// AssertionSummary mirrors a runner AssertionResult so `flow run` can show what
// each assertion compared (expected vs actual), not just whether the node failed.
type AssertionSummary struct {
	Index     int    `json:"index"`
	Extractor string `json:"extractor"`
	Operator  string `json:"operator"`
	Expected  any    `json:"expected"`
	Actual    any    `json:"actual"`
	Passed    bool   `json:"passed"`
	Error     string `json:"error,omitempty"`
}

// MultiFlowRunOutput is the multi-flow stdout JSON shape; a single flow prints
// its FlowRunResult.
type MultiFlowRunOutput struct {
	Status     string          `json:"status"`
	Success    bool            `json:"success"`
	ExitCode   int             `json:"exit_code"`
	DurationMs int64           `json:"duration_ms"`
	Results    []FlowRunResult `json:"results"`
}

func newFlowRunCmd(state *AppState) *cobra.Command {
	var (
		flagEnvironment    string
		flagIdempotencyKey string
		flagPollTimeout    time.Duration
		flagParallel       int
		flagVerbose        bool
		flagTags           []string
		flagMatchMode      string
		flagIgnoreModules  bool
		flagMaxFlows       int
		localFlags         localRunFlags
	)

	cmd := &cobra.Command{
		Use:   "run [<flow-id>...] [--tag <tag>...] [-f <file>...]",
		Short: "Run flows from this CLI as an Ephemeral runner, and wait for the result",
		Long: `Run one or more flows with this CLI as the Ephemeral runner, and wait for them.

The CLI launches each flow on the server with runner_type=ephemeral, claims its
one-shot Job, and runs it with live progress and completion reporting. The
command ends with the result, as an exit code (below) and with -o json.

To ask EchoPoint to run a flow on Cloud or a Self-hosted runner and return
without waiting, use 'echopoint flow launch'.

With --no-record the same run leaves nothing in EchoPoint: it uses the values of
the environment, secrets, database connections and integrations included, webhook
and email steps work, and the result stays on this computer. Database steps write
for real. A replaced value implies --no-record. The first of these wins:

  1  --value name=value, --secret-env name=ENV_VAR
  2  the variables ECHOPOINT_VALUE_<name> and ECHOPOINT_SECRET_<name>
  3  --values-file, --secrets-file
  4  the map values: in .echopoint/local.yaml, in this folder or above it up to
     the root of the git repository; plain values only. Git must not track it
  5  the environment (-e)

A replaced value also replaces the one that a function has of its own. A name that
the flow does not read is an error for 1 and a warning for the others. With several
flows, a flag that no flow reads is found before one runs.

With -f the CLI runs a flow file from disk instead, with the same engine and with
Chromium of this machine for browser steps. It needs no account, makes no request
to EchoPoint and stores nothing there. Repeat -f for more files. All files are
checked before the first one starts.

  Functions  a module step runs the file below --root with that path or id
  Values     1 to 4 above; every output shows *** for a secret
  Artifacts  --artifacts DIR keeps DIR/<file>/result.json and the pictures and
             the downloads of browser steps; --video adds a video of each browser step. A video
             shows everything that the page shows, secrets too
  Refused    webhook_wait, email_wait, integration, postgres, redis and bash
             steps, which need a stored run in EchoPoint

A browser step, of a stored flow too, uses Chromium of this machine. When there is
none, the error has the command that installs it.

Authentication: a logged-in session (echopoint auth login) or an organization
API key (--api-key / ECHOPOINT_API_KEY). An organization ID is always required
(--org / ECHOPOINT_ORGANIZATION_ID, or the profile default). -f needs neither.

Output: -o table (the default) prints a summary on stderr; -o json prints one
JSON object on stdout, and -o yaml the same object as YAML.

Exit codes:
  0  all flows succeeded
  1  one or more flows failed (node assertions or runner failure)
  2  cancelled
  3  API / runner / contract error, or a file, value or browser that cannot run
  4  timeout`,
		Example: `  echopoint flow run <flow-id>
  echopoint flow run <flow-id> <flow-id> --parallel 2 -e dev
  echopoint flow run --tag smoke --match-mode all -o json
  echopoint flow run --tag smoke --ignore-modules
  echopoint flow run <flow-id> -e dev --no-record
  echopoint flow run <flow-id> -e dev --value appUrl=http://localhost:3000 --artifacts out
  echopoint flow run -f e2e/open-shop.flow.yaml --value appUrl=http://localhost:3000
  echopoint flow run -f e2e/a.flow.yaml -f e2e/b.flow.yaml --root e2e --parallel 2 \
    --values-file values.yaml --secret-env password=SHOP_PASSWORD --artifacts out --video`,
		Args:          cobra.ArbitraryArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		Annotations:   offlineWithFile(),
		RunE: func(cmd *cobra.Command, args []string) error {
			format := state.OutputFormat

			if flagPollTimeout == 0 {
				flagPollTimeout = 30 * time.Minute
			}
			if err := errors.Join(checkFiles(localFlags.files), refuseMixedModes(cmd, args)); err != nil {
				return runError(format, err.Error())
			}
			if cmd.Flags().Changed("file") {
				zerolog.SetGlobalLevel(runnerLogLevel(flagVerbose, state.Debug))
				return runFlowFiles(format, localFlags, flagParallel, flagPollTimeout, flagVerbose)
			}

			// Launch and one-time claim use flows:execute. Reporting uses the
			// one-Job token returned by the claim.
			if state.APIKey == "" && state.Token == "" {
				return runError(
					format,
					"ephemeral execution requires authentication: log in (echopoint auth login) or set an API key (--api-key or ECHOPOINT_API_KEY)",
				)
			}
			if state.OrganizationID == "" {
				return runError(format,
					"ephemeral execution requires an organization ID (--org or ECHOPOINT_ORGANIZATION_ID)")
			}

			if flagParallel < 1 {
				return runError(format, errParallelTooLow.Error())
			}
			if flagMaxFlows < 1 || flagMaxFlows > maxTagScannedFlows {
				return runError(format,
					fmt.Sprintf("--max-flows must be between 1 and %d", maxTagScannedFlows))
			}
			if cmd.Flags().Changed("max-flows") && len(flagTags) == 0 {
				return runError(format,
					"--max-flows only applies with --tag; flows given by ID always run")
			}

			// --tag selects flows by tag and is mutually exclusive with positional flow IDs.
			// Require exactly one selection mode.
			if len(flagTags) > 0 && len(args) > 0 {
				return runError(format,
					"--tag cannot be combined with positional flow IDs; use one or the other")
			}
			if len(flagTags) == 0 && len(args) == 0 {
				return runError(format,
					"provide at least one flow ID, or use --tag to select flows by tag")
			}
			if flagIgnoreModules && len(flagTags) == 0 {
				return runError(format,
					"--ignore-modules only applies with --tag; flows given by ID always run")
			}
			if flagMatchMode != string(api.TagMatchModeAny) && flagMatchMode != string(api.TagMatchModeAll) {
				return runError(
					format,
					fmt.Sprintf(
						"invalid --match-mode %q; must be %q or %q",
						flagMatchMode,
						api.TagMatchModeAny,
						api.TagMatchModeAll,
					),
				)
			}

			local, err := newLocalRun(localFlags, cmd.Flags().Changed("idempotency-key"), flagPollTimeout)
			if err != nil {
				return runError(format, err.Error())
			}

			ctx, cancel := context.WithTimeout(context.Background(), flagPollTimeout)
			defer cancel()

			flowIDs := args
			if len(flagTags) > 0 {
				resolved, resolveErr := resolveTagSelection(
					ctx, state, cmd.ErrOrStderr(), flagTags, flagMatchMode, flagIgnoreModules, flagMaxFlows,
				)
				if resolveErr != nil {
					return runError(format, resolveErr.Error())
				}
				flowIDs = resolved
			}

			baseKey := resolveIdempotencyKey(flagIdempotencyKey, flowIDs)

			zerolog.SetGlobalLevel(runnerLogLevel(flagVerbose, state.Debug))
			if local != nil {
				var stop context.CancelFunc
				ctx, stop = endOnSignal(ctx)
				defer stop()
				defer local.close()
				if err = local.prepare(ctx, state, flowIDs, flagEnvironment, string(format)); err != nil {
					return runStopped(format, exitCodeForError(err), err.Error())
				}
			}
			results, exitCode := executeFlows(
				ctx, state, flowIDs, baseKey,
				flagEnvironment, flagParallel, string(format), local,
			)

			return emitOutput(format, flagVerbose, results, exitCode, len(flowIDs))
		},
	}

	cmd.Flags().BoolVar(&flagVerbose, "verbose", false,
		"Print each node's status (name, status, duration) and the runner's logs as the flow runs")
	cmd.Flags().
		StringVarP(&flagEnvironment, environmentFlag, "e", "", "Environment to overlay on flow inputs (e.g. dev)")
	cmd.Flags().StringVar(&flagIdempotencyKey, "idempotency-key", "",
		"Stable key for idempotent CI retries (auto-derived from GitHub env when GITHUB_ACTIONS=true)")
	cmd.Flags().DurationVar(&flagPollTimeout, "poll-timeout", 30*time.Minute,
		"Maximum total time for the whole run (all flows)")
	cmd.Flags().IntVar(&flagParallel, "parallel", 1, "Maximum number of flows to run concurrently (>= 1)")
	cmd.Flags().StringArrayVar(&flagTags, "tag", nil,
		"Select flows by tag instead of by ID (repeatable). Mutually exclusive with positional flow IDs.")
	cmd.Flags().StringVar(&flagMatchMode, "match-mode", string(api.TagMatchModeAny),
		`Tag match mode when using --tag: "any" (default, OR) or "all" (AND)`)
	cmd.Flags().BoolVar(&flagIgnoreModules, "ignore-modules", false,
		"With --tag, skip function flows (reusable building blocks other flows call) among the matches. "+
			"Mutually exclusive with positional flow IDs.")
	cmd.Flags().IntVar(&flagMaxFlows, "max-flows", maxTagResolvedFlows,
		fmt.Sprintf("With --tag, refuse to launch when the tags match more than this many flows (1-%d)",
			maxTagScannedFlows))
	localFlags.bind(cmd)
	cmd.ValidArgsFunction = completeFlowArgs(state, -1)
	registerEnvironmentFlagCompletion(state, cmd)
	_ = cmd.RegisterFlagCompletionFunc(
		"match-mode",
		staticCompletion(string(api.TagMatchModeAny), string(api.TagMatchModeAll)),
	)

	return cmd
}

// resolveFlowIDsByTags resolves flows matching the given tags into flow IDs via
// POST /flows/search, enforcing the CLI safety cap. The resolved IDs feed the same
// execution path used for positional flow IDs.
func resolveFlowIDsByTags(
	ctx context.Context,
	state *AppState,
	tags []string,
	matchMode string,
	maxFlows int,
) ([]string, error) {
	limit := int32(min(maxFlows, tagSearchPageSize))
	mode := api.TagMatchMode(matchMode)
	params := &api.SearchFlowsParams{XOrganizationID: state.OrganizationID}
	fetch := func(ctx context.Context, pagination *api.PaginationRequest) (searchPage[api.FlowSearchItem], error) {
		body := api.FlowSearchRequest{Tags: &tags, TagMatchMode: &mode, Pagination: pagination}
		resp, err := state.Client.API().SearchFlowsWithResponse(ctx, params, body)
		if err != nil {
			return searchPage[api.FlowSearchItem]{}, fmt.Errorf("search flows by tag: %w", err)
		}
		if resp.JSON200 == nil {
			return searchPage[api.FlowSearchItem]{}, fmt.Errorf(
				"search flows by tag: unexpected status %d: %s", resp.StatusCode(), string(resp.Body),
			)
		}
		page := newSearchPage(resp.JSON200.Items, resp.JSON200.Total, resp.JSON200.NextCursor)
		// The total is independent of the cursor, so the first page decides.
		if page.Total > int64(maxFlows) {
			return page, fmt.Errorf(
				"tag search matched %d flows, exceeding the CLI safety cap of %d; "+
					"narrow the tags (or use --match-mode all), or raise --max-flows, before launching",
				page.Total, maxFlows,
			)
		}
		return page, nil
	}

	result, _, err := walkSearch(ctx, &api.PaginationRequest{Limit: &limit}, 0, fetch)
	if err != nil {
		return nil, err
	}
	if len(result.Items) == 0 {
		return nil, fmt.Errorf("no flows matched the given tags")
	}

	ids := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		ids = append(ids, item.Id.String())
	}
	return ids, nil
}

// resolveTagSelection resolves --tag into flow IDs, dropping module flows when ignoreModules
// is set and reporting how many were skipped on notices (stderr).
func resolveTagSelection(
	ctx context.Context,
	state *AppState,
	notices io.Writer,
	tags []string,
	matchMode string,
	ignoreModules bool,
	maxFlows int,
) ([]string, error) {
	if !ignoreModules {
		return resolveFlowIDsByTags(ctx, state, tags, matchMode, maxFlows)
	}
	ids, skipped, err := resolveStandaloneFlowIDsByTags(ctx, state, tags, matchMode, maxFlows)
	if err != nil {
		return nil, err
	}
	if skipped > 0 {
		fmt.Fprintf(notices, ignoreModulesNotice, skipped)
	}
	return ids, nil
}

// resolveStandaloneFlowIDsByTags is resolveFlowIDsByTags for --ignore-modules. The search
// endpoint does not filter by role, so it walks next_cursor through every match, drops module
// flows client-side and applies the safety cap to the flows that remain. It returns the number
// of module flows skipped.
func resolveStandaloneFlowIDsByTags(
	ctx context.Context,
	state *AppState,
	tags []string,
	matchMode string,
	maxFlows int,
) ([]string, int, error) {
	mode := api.TagMatchMode(matchMode)
	searchPageOfFlows := searchFlows(state, api.FlowSearchRequest{Tags: &tags, TagMatchMode: &mode})
	limit := int32(tagSearchPageSize)

	// The total is independent of the cursor, so the first page decides whether the walk is
	// worth starting.
	scanBounded := func(ctx context.Context, pagination *api.PaginationRequest) (searchPage[api.FlowSearchItem], error) {
		page, err := searchPageOfFlows(ctx, pagination)
		if err != nil {
			return page, fmt.Errorf("search flows by tag: %w", err)
		}
		if page.Total > int64(maxTagScannedFlows) {
			return page, fmt.Errorf(
				"tag search matched %d flows, too many to filter out modules (limit %d); "+
					"narrow the tags (or use --match-mode all) before launching",
				page.Total, maxTagScannedFlows,
			)
		}
		return page, nil
	}
	matches, _, err := walkSearch(ctx, &api.PaginationRequest{Limit: &limit}, 0, scanBounded)
	if err != nil {
		return nil, 0, err
	}

	var (
		ids     []string
		skipped int
	)
	for _, item := range matches.Items {
		if item.Role == api.Function {
			skipped++
			continue
		}
		ids = append(ids, item.Id.String())
	}
	if len(ids) > maxFlows {
		return nil, 0, fmt.Errorf(
			"tag search matched more than %d test flows, exceeding the CLI safety cap of %d; "+
				"narrow the tags (or use --match-mode all), or raise --max-flows, before launching",
			maxFlows, maxFlows,
		)
	}
	if len(ids) == 0 {
		if skipped > 0 {
			return nil, 0, fmt.Errorf("no flows matched the given tags (%d function flows skipped)", skipped)
		}
		return nil, 0, fmt.Errorf("no flows matched the given tags")
	}
	return ids, skipped, nil
}

func resolveIdempotencyKey(flagValue string, flowIDs []string) string {
	if flagValue != "" {
		return flagValue
	}
	if os.Getenv("ECHOPOINT_IDEMPOTENCY_KEY") != "" {
		return os.Getenv("ECHOPOINT_IDEMPOTENCY_KEY")
	}
	if os.Getenv("GITHUB_ACTIONS") == githubActionsTrueValue {
		base := deriveGitHubIdempotencyKey()
		// executeFlows launches a single flow with the base key itself. An explicit key
		// is the caller's to choose, but a derived one is shared by every flow a step
		// runs, so it is made flow-specific here: otherwise a second single-flow run of
		// another flow reuses it and the server answers 409 IDEMPOTENCY_KEY_CONFLICT.
		if base != "" && len(flowIDs) == 1 {
			return derivePerFlowKey(base, flowIDs[0])
		}
		return base
	}
	return ""
}

// deriveGitHubIdempotencyKey identifies one step of one job attempt. GITHUB_ACTION is
// the step id (`__run`, `__run_2` for unnamed run steps), so two steps that run flows
// launch separately, while a retry inside the same step replays its launch.
func deriveGitHubIdempotencyKey() string {
	parts := []string{
		os.Getenv("GITHUB_REPOSITORY"),
		os.Getenv("GITHUB_WORKFLOW"),
		os.Getenv("GITHUB_JOB"),
		os.Getenv("GITHUB_RUN_ID"),
		os.Getenv("GITHUB_RUN_ATTEMPT"),
		os.Getenv("GITHUB_ACTION"),
	}
	base := strings.Join(parts, "/")
	if strings.Trim(base, "/") == "" {
		return ""
	}
	h := sha256.Sum256([]byte(base))
	return fmt.Sprintf("gh-%x", h[:8])
}

func derivePerFlowKey(baseKey, flowID string) string {
	if baseKey == "" {
		return ""
	}
	h := sha256.Sum256([]byte(baseKey + ":" + flowID))
	return fmt.Sprintf("%s-%x", baseKey, h[:8])
}

func buildGitHubTriggerMetadata() api.GitTriggerMetadata {
	source := "github_actions"
	meta := api.GitTriggerMetadata{Source: &source}
	if v := os.Getenv("GITHUB_REPOSITORY"); v != "" {
		meta.Repository = &v
	}
	if v := os.Getenv("GITHUB_WORKFLOW"); v != "" {
		meta.Workflow = &v
	}
	if v := os.Getenv("GITHUB_JOB"); v != "" {
		meta.Job = &v
	}
	if v := os.Getenv("GITHUB_RUN_ID"); v != "" {
		meta.RunId = &v
	}
	if v := os.Getenv("GITHUB_RUN_ATTEMPT"); v != "" {
		meta.RunAttempt = &v
	}
	if v := os.Getenv("GITHUB_SHA"); v != "" {
		meta.Sha = &v
	}
	if v := os.Getenv("GITHUB_REF"); v != "" {
		meta.Ref = &v
	}
	if v := os.Getenv("GITHUB_ACTOR"); v != "" {
		meta.Actor = &v
	}
	return meta
}

func executeFlows(
	ctx context.Context,
	state *AppState,
	flowIDs []string,
	baseKey string,
	environment string,
	parallel int,
	outputFormat string,
	local *localRun,
) ([]FlowRunResult, int) {
	browser := &localBrowser{parallel: parallel}
	results := make([]FlowRunResult, len(flowIDs))
	for i := range results {
		results[i] = FlowRunResult{FlowID: flowIDs[i]}
	}

	if parallel == 1 || len(flowIDs) == 1 {
		for i, flowID := range flowIDs {
			key := derivePerFlowKey(baseKey, flowID)
			if len(flowIDs) == 1 && baseKey != "" {
				key = baseKey
			}
			results[i] = runSingleFlow(ctx, state, browser, flowID, key, environment, outputFormat, local)
		}
	} else {
		sem := make(chan struct{}, parallel)
		var mu sync.Mutex
		var wg sync.WaitGroup

		for i, flowID := range flowIDs {
			wg.Add(1)
			go func(idx int, fid string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				key := derivePerFlowKey(baseKey, fid)
				result := runSingleFlow(ctx, state, browser, fid, key, environment, outputFormat, local)
				mu.Lock()
				results[idx] = result
				mu.Unlock()
			}(i, flowID)
		}
		wg.Wait()
	}

	// Stamp the web URL for each flow so JSON consumers (and the GitHub summary)
	// can link straight to the flow in the app instead of showing a bare id.
	for i := range results {
		results[i].FlowURL = flowWebURL(state.Config.FrontendURL, results[i].FlowID)
	}

	return results, aggregateExitCode(results)
}

// flowWebURL builds the app link for a flow, e.g.
// https://app.echopoint.dev/flows/<id>. Returns "" when either part is missing.
func flowWebURL(frontendURL, flowID string) string {
	frontendURL = strings.TrimRight(strings.TrimSpace(frontendURL), "/")
	if frontendURL == "" || flowID == "" {
		return ""
	}
	return frontendURL + "/flows/" + flowID
}

func runSingleFlow(
	ctx context.Context,
	state *AppState,
	browser *localBrowser,
	flowID string,
	idempotencyKey string,
	environment string,
	outputFormat string,
	local *localRun,
) FlowRunResult {
	flowUUID, err := resolveFlowID(flowID)
	if err != nil {
		return errorResult(flowID, "", exitError, invalidFlowIDMessage(flowID, err))
	}
	if local != nil {
		target := localTarget{state: state, flowID: flowUUID, environment: environment, outputFormat: outputFormat}
		if result, done := local.run(ctx, target, browser); done {
			result.FlowID = flowID
			return result
		}
	}

	execution, launchErr := launchEphemeral(
		ctx, state, flowUUID, idempotencyKey, environment, outputFormat,
	)
	if launchErr != nil {
		return errorResult(flowID, "", exitCodeForError(launchErr), launchErr.Error())
	}

	// Idempotent terminal replay: the server returns the existing execution when a duplicate
	// launch is detected and the execution has already reached a terminal state. The runner must
	// not run in this case, so the existing status is the result.
	executionID := execution.Id
	if isTerminalStatus(string(execution.Status)) {
		return buildRunResultFromExecution(execution.FlowId.String(), executionID.String(), execution)
	}

	// Echopoint fails a Job for good when a claim lacks a capability it needs, so the
	// browser starts before the claim. Without one the Job stays unclaimed, and a retry with
	// the same idempotency key can still run it.
	capabilities, browsers, err := capabilitiesFor(ctx, browser, execution)
	if err != nil {
		return errorResult(flowID, executionID.String(), exitCodeForBrowser(ctx), err.Error())
	}

	bootID := uuid.Must(uuid.NewV7())
	job, token, claimErr := claimEphemeralJob(ctx, state, executionID, bootID, capabilities, outputFormat)
	if claimErr != nil {
		return errorResult(flowID, executionID.String(), exitCodeForError(claimErr), claimErr.Error())
	}

	runnerClient, clientErr := jobrunner.NewClient(jobrunner.Config{
		BaseURL:  state.Client.BaseURL(),
		JobToken: token,
		RunnerID: cliRunnerID,
		BootID:   bootID,
		Timeout:  state.Config.API.Timeout,
		Browsers: browsers,
	})
	if clientErr != nil {
		return errorResult(flowID, executionID.String(), exitError, clientErr.Error())
	}
	runnerResult, runErr := runnerClient.Run(ctx, job)
	if ctx.Err() != nil {
		return errorResult(flowID, executionID.String(), exitCodeForError(ctx.Err()), ctx.Err().Error())
	}
	if runErr != nil {
		return errorResult(flowID, executionID.String(), exitCodeForError(runErr), runErr.Error())
	}
	return buildRunResultFromJob(flowID, executionID.String(), runnerResult)
}

// invalidFlowIDMessage is what a run reports for an argument that is not a flow
// id: the words it has always used, with what the parser said.
func invalidFlowIDMessage(arg string, err error) string {
	if cause := errors.Unwrap(err); cause != nil {
		return fmt.Sprintf("invalid flow id %q: %v", arg, cause)
	}
	return err.Error()
}

// exitCodeForError classifies an operational error into a stable CI exit code:
// a deadline (--poll-timeout / runtime timeout) is 4, an explicit cancellation is 2,
// and everything else is an API/runner/contract error (3).
func exitCodeForError(err error) int {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return exitTimeout
	case errors.Is(err, context.Canceled):
		return exitCancelled
	default:
		return exitError
	}
}

func launchEphemeral(
	ctx context.Context,
	state *AppState,
	flowUUID uuid.UUID,
	idempotencyKey string,
	environment string,
	outputFormat string,
) (api.FlowExecution, error) {
	runnerTypEphemeral := api.Ephemeral
	jobVersion := api.LaunchFlowRequestEphemeralJobVersion(1)
	req := api.LaunchFlowRequest{
		RunnerType:          &runnerTypEphemeral,
		EphemeralJobVersion: &jobVersion,
	}
	if environment != "" {
		req.EnvironmentKey = new(environment)
	}

	if os.Getenv("GITHUB_ACTIONS") == githubActionsTrueValue {
		triggerGit := api.TriggerTypeGit
		req.TriggerType = &triggerGit
		var tm api.TriggerMetadata
		if err := tm.FromGitTriggerMetadata(buildGitHubTriggerMetadata()); err != nil {
			return api.FlowExecution{}, fmt.Errorf("build trigger metadata: %w", err)
		}
		req.TriggerMetadata = &tm
	}

	var params *api.LaunchFlowParams
	if idempotencyKey != "" {
		params = &api.LaunchFlowParams{IdempotencyKey: &idempotencyKey}
	}

	progressf(outputFormat, "Launching flow %s (ephemeral)...\n", flowUUID)

	resp, err := state.Client.API().LaunchFlowWithResponse(ctx, flowUUID, params, req)
	if err != nil {
		return api.FlowExecution{}, fmt.Errorf("launch flow: %w", err)
	}
	if resp.JSON202 == nil {
		return api.FlowExecution{}, fmt.Errorf(
			"launch flow: unexpected status %d: %s", resp.StatusCode(), string(resp.Body),
		)
	}

	return resp.JSON202.Execution, nil
}

// hasBrowserStep looks at the launched flow and at the functions it calls.
func hasBrowserStep(execution api.FlowExecution) bool {
	definitions := make([]json.RawMessage, 0, len(execution.ReferencedFlows)+1)
	add := func(definition api.FlowDefinition) {
		if encoded, err := json.Marshal(definition); err == nil {
			definitions = append(definitions, encoded)
		}
	}
	add(execution.FlowSnapshot)
	for _, function := range execution.ReferencedFlows {
		add(function.FlowDefinition)
	}
	return localflow.HasBrowserStep(definitions...)
}

// capabilitiesFor starts the browser of this machine when the flow has a browser
// step, and lists what a claim of the flow can declare then.
func capabilitiesFor(
	ctx context.Context, browser *localBrowser, execution api.FlowExecution,
) ([]api.RunnerCapability, *node.BrowserHost, error) {
	if !hasBrowserStep(execution) {
		return runnerCapabilities(), nil, nil
	}
	browsers, err := browser.start(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("the flow has a browser step, and %w", err)
	}
	return append(runnerCapabilities(), browserClaimCapabilities()...), browsers, nil
}

func browserClaimCapabilities() []api.RunnerCapability {
	return []api.RunnerCapability{
		api.RunnerCapabilityBrowserNode, api.RunnerCapabilityBrowserPageSettings,
		api.RunnerCapabilityBrowserVideo, api.RunnerCapabilityBrowserPageErrors, api.RunnerCapabilityBrowserSession,
	}
}

// exitCodeForBrowser tells a browser that cannot start from a run that ended while
// it started.
func exitCodeForBrowser(ctx context.Context) int {
	if ctx.Err() != nil {
		return exitCodeForError(ctx.Err())
	}
	return exitError
}

func isTerminalStatus(status string) bool {
	return status == statusCompleted || status == statusFailed || status == statusCancelled
}

// claimEphemeralJob is claimJob for a run that stays in Echopoint, where a person
// can look for it.
func claimEphemeralJob(
	ctx context.Context,
	state *AppState,
	executionID uuid.UUID,
	bootID uuid.UUID,
	capabilities []api.RunnerCapability,
	outputFormat string,
) (jobrunner.Job, string, error) {
	job, token, err := claimJob(ctx, state, executionID, bootID, capabilities, outputFormat)
	if err != nil {
		err = fmt.Errorf("%w; inspect execution %s before retrying", err, executionID)
	}
	return job, token, err
}

// claimJob fetches the Job payload and token once. A lost claim response is
// deliberately not retried: the Job may already be running or claimed.
func claimJob(
	ctx context.Context,
	state *AppState,
	executionID uuid.UUID,
	bootID uuid.UUID,
	capabilities []api.RunnerCapability,
	outputFormat string,
) (jobrunner.Job, string, error) {
	progressf(outputFormat, "Claiming Job for execution %s...\n", executionID)
	params := &api.ClaimEphemeralJobParams{XOrganizationID: state.OrganizationID}
	response, err := state.Client.API().ClaimEphemeralJobWithResponse(
		ctx, executionID, params,
		api.EphemeralJobClaimRequest{RunnerId: cliRunnerID, BootId: bootID, Capabilities: &capabilities},
	)
	if err != nil {
		return jobrunner.Job{}, "", fmt.Errorf("claim ephemeral Job: %w", err)
	}
	if response.JSON200 == nil {
		return jobrunner.Job{}, "", fmt.Errorf(
			"claim ephemeral Job: status %d: %s", response.StatusCode(), string(response.Body),
		)
	}
	// The generated API and embedded runner share the same JSON Job contract.
	encoded, err := json.Marshal(response.JSON200.Job)
	if err != nil {
		return jobrunner.Job{}, "", fmt.Errorf("encode claimed Job: %w", err)
	}
	var job jobrunner.Job
	if err := json.Unmarshal(encoded, &job); err != nil {
		return jobrunner.Job{}, "", fmt.Errorf("decode claimed Job: %w", err)
	}
	return job, response.JSON200.JobToken, nil
}

// runnerCapabilities declares what the embedded runner supports, so Echopoint
// can refuse a Job this build cannot run safely, such as a flow with a secret
// output on a runner that would report it in clear. The browser capabilities are
// not here: capabilitiesFor adds them once a browser has started.
func runnerCapabilities() []api.RunnerCapability {
	declared := jobrunner.Capabilities()
	capabilities := make([]api.RunnerCapability, 0, len(declared))
	for _, capability := range declared {
		capabilities = append(capabilities, api.RunnerCapability(capability))
	}
	return capabilities
}

func buildRunResultFromJob(flowID, executionID string, runnerResult jobrunner.Result) FlowRunResult {
	success := runnerResult.Status == statusCompleted &&
		runnerResult.Execution != nil && runnerResult.Execution.Success
	code := exitFlowFailed
	status := statusFailed
	if success {
		code = exitSuccess
		status = statusCompleted
	}
	report := FlowRunResult{
		ExecutionID:  executionID,
		FlowID:       flowID,
		Status:       status,
		Success:      success,
		ExitCode:     code,
		ErrorMessage: runnerResult.ErrorMessage,
		Nodes:        []FlowRunNode{},
	}
	if runnerResult.Execution == nil {
		return report
	}
	report.DurationMs = runnerResult.Execution.DurationMS
	if report.ErrorMessage == nil {
		report.ErrorMessage = runnerResult.Execution.ErrorMsg
	}
	encoded, err := json.Marshal(runnerResult.Execution)
	if err != nil {
		return report
	}
	var payload map[string]any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		return report
	}
	report.Nodes = buildJobNodeReport(payload)
	return report
}

// buildJobNodeReport projects the redacted generic envelope once. Presence of
// skip/error fields keeps legacy status semantics even for non-string values.
func buildJobNodeReport(result map[string]any) []FlowRunNode {
	raw, ok := result["execution_results"].(map[string]any)
	if !ok {
		return []FlowRunNode{}
	}
	nodes := make([]FlowRunNode, 0, len(raw))
	for nodeID, value := range raw {
		node, ok := value.(map[string]any)
		if !ok {
			continue
		}
		status := statusCompleted
		if node["skip_reason"] != nil {
			status = "skipped"
		} else if node["error_message"] != nil {
			status = statusFailed
		}
		var errorMessage *string
		if message, ok := node["error_message"].(string); ok {
			errorMessage = &message
		}
		name, _ := node["display_name"].(string)
		nodeType, _ := node["node_type"].(string)
		var durationMs *int
		if value, ok := node["duration_ms"].(float64); ok {
			duration := int(value)
			durationMs = &duration
		}
		nodes = append(nodes, FlowRunNode{
			NodeID: nodeID, DisplayName: name, NodeType: nodeType,
			Status: status, DurationMs: durationMs, ErrorMsg: errorMessage,
			Assertions: decodeNodeList[AssertionSummary](node["assertion_results"]),
			PageErrors: decodeNodeList[PageErrorSummary](node["page_errors"]),
		})
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].NodeID < nodes[j].NodeID })
	return nodes
}

func buildRunResultFromExecution(flowID, executionID string, execution api.FlowExecution) FlowRunResult {
	statusStr := string(execution.Status)
	success := execution.Status == statusCompleted
	exitCode := exitSuccess
	if !success {
		exitCode = exitFlowFailed
	}
	if execution.Status == "cancelled" {
		exitCode = exitCancelled
	}

	var durationMs int64
	if execution.CompletedAt != nil {
		durationMs = execution.CompletedAt.Sub(execution.StartedAt).Milliseconds()
	}

	return FlowRunResult{
		ExecutionID:  executionID,
		FlowID:       flowID,
		Status:       statusStr,
		Success:      success,
		ExitCode:     exitCode,
		DurationMs:   durationMs,
		ErrorMessage: execution.ErrorMessage,
		Nodes:        nil,
	}
}

// decodeNodeList reads a list of a node result. It tolerates absent or malformed
// legacy data: an invalid list is omitted as a whole.
func decodeNodeList[T any](value any) []T {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var summaries []T
	if json.Unmarshal(encoded, &summaries) != nil || len(summaries) == 0 {
		return nil
	}
	return summaries
}

func aggregateExitCode(results []FlowRunResult) int {
	code := exitSuccess
	for _, r := range results {
		if r.ExitCode > code {
			code = r.ExitCode
		}
	}
	return code
}

func errorResult(flowID, executionID string, exitCode int, msg string) FlowRunResult {
	return FlowRunResult{
		ExecutionID:  executionID,
		FlowID:       flowID,
		Status:       statusForExit(exitCode),
		Success:      false,
		ExitCode:     exitCode,
		ErrorMessage: new(msg),
		Nodes:        nil,
	}
}

func emitOutput(
	format output.Format, verbose bool,
	results []FlowRunResult, exitCode int, numFlows int,
) error {
	writeSummary(results, exitCode, verbose)
	writeNotStored(os.Stderr, results)

	if summaryPath := os.Getenv("GITHUB_STEP_SUMMARY"); summaryPath != "" {
		_ = writeGitHubStepSummary(summaryPath, results)
	}

	if _, err := printStructured(os.Stdout, format, buildJSONOutput(results, exitCode, numFlows)); err != nil {
		return err
	}

	return &exitCodeError{code: exitCode}
}

func buildJSONOutput(results []FlowRunResult, exitCode int, numFlows int) any {
	if numFlows == 1 {
		return results[0]
	}

	var durationMs int64
	success := true
	for _, r := range results {
		durationMs += r.DurationMs
		if !r.Success {
			success = false
		}
	}
	return MultiFlowRunOutput{
		Status:     statusForExit(exitCode),
		Success:    success,
		ExitCode:   exitCode,
		DurationMs: durationMs,
		Results:    results,
	}
}

// runError reports a run that could not start: on stderr, and as a result object
// for the structured formats.
func runError(format output.Format, msg string) error {
	return runStopped(format, exitError, msg)
}

func runStopped(format output.Format, code int, msg string) error {
	fmt.Fprintf(os.Stderr, "error: %s\n", msg)

	_, _ = printStructured(os.Stdout, format, FlowRunResult{
		Status:       statusForExit(code),
		ExitCode:     code,
		ErrorMessage: new(msg),
	})

	return &exitCodeError{code: code}
}

// exitCodeError is an error that carries an exit code so main can call os.Exit.
type exitCodeError struct {
	code int
}

func (e *exitCodeError) Error() string {
	if e.code == exitSuccess {
		return ""
	}
	return fmt.Sprintf("exit code %d", e.code)
}

func (e *exitCodeError) ExitCode() int {
	return e.code
}

// writeAssertions prints each recorded assertion under its node in verbose mode,
// showing what was compared so a pass or failure is self-explanatory.
func writeAssertions(assertions []AssertionSummary) {
	for _, a := range assertions {
		icon := "✓"
		if !a.Passed {
			icon = "✗"
		}
		fmt.Fprintf(
			os.Stderr, "      %s %s %s expected=%v actual=%v",
			icon, a.Extractor, a.Operator, a.Expected, a.Actual,
		)
		if a.Error != "" {
			fmt.Fprintf(os.Stderr, " — %s", a.Error)
		}
		fmt.Fprintln(os.Stderr)
	}
}

const (
	shownPageErrors = 3
	shownCallers    = 5
)

// writePageErrors prints below a failed node where the errors of its page came from.
// Of a stack it prints only the callers: the page writes the rest of it, and a line
// that starts with :: is a command for GitHub.
func writePageErrors(w io.Writer, pageErrors []PageErrorSummary) {
	left := len(pageErrors) > shownPageErrors
	for _, e := range pageErrors[:min(len(pageErrors), shownPageErrors)] {
		fmt.Fprintf(w, "    Page error in step %d", e.Step+1)
		if e.Page != "" {
			fmt.Fprintf(w, ", on page %s", e.Page)
		}
		if e.Times > 1 {
			fmt.Fprintf(w, ", %d times", e.Times)
		}
		fmt.Fprintf(w, ": %s\n", e.Message)

		var callers []string
		for line := range strings.FieldsFuncSeq(e.Stack, isLineBreak) {
			if caller := strings.TrimSpace(line); strings.HasPrefix(caller, "at ") {
				callers = append(callers, caller)
			}
		}
		if len(callers) == 0 && e.URL != "" {
			callers = []string{fmt.Sprintf("at %s:%d:%d", e.URL, e.Line, e.Column)}
		}
		left = left || len(callers) > shownCallers
		for _, caller := range callers[:min(len(callers), shownCallers)] {
			fmt.Fprintf(w, "      %s\n", caller)
		}
	}
	if left {
		fmt.Fprintln(w, "    The rest is in page_errors of -o json")
	}
}

func isLineBreak(r rune) bool { return r == '\n' || r == '\r' }

// annotationText keeps all lines of a text in one workflow command of GitHub, which
// ends at a line break. Those at the end of the text stay as they are.
func annotationText(text string) string {
	lines := strings.TrimRight(text, "\r\n")
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(lines) + text[len(lines):]
}

func writeSummary(results []FlowRunResult, exitCode int, verbose bool) {
	isGitHub := os.Getenv("GITHUB_ACTIONS") == githubActionsTrueValue

	if isGitHub {
		fmt.Fprintf(os.Stderr, "::group::Echopoint Flow Results\n")
	}

	for _, r := range results {
		icon := "✓"
		if !r.Success {
			icon = "✗"
		}
		fmt.Fprintf(os.Stderr, "%s Flow %s: %s", icon, r.label(), r.Status)
		if r.DurationMs > 0 {
			fmt.Fprintf(os.Stderr, " (%dms)", r.DurationMs)
		}
		fmt.Fprintln(os.Stderr)

		if r.ErrorMessage != nil && *r.ErrorMessage != "" {
			if isGitHub {
				fmt.Fprintf(os.Stderr, "::error::Flow %s failed: %s\n", r.label(), annotationText(*r.ErrorMessage))
			} else {
				fmt.Fprintf(os.Stderr, "  Error: %s\n", *r.ErrorMessage)
			}
		}

		for _, n := range r.Nodes {
			switch {
			case verbose:
				icon := "✓"
				if n.Status == statusFailed {
					icon = "✗"
				}
				fmt.Fprintf(os.Stderr, "  %s %s (%s) %s", icon, n.DisplayName, n.NodeID, n.Status)
				if n.DurationMs != nil {
					fmt.Fprintf(os.Stderr, " (%dms)", *n.DurationMs)
				}
				if n.Status == statusFailed && n.ErrorMsg != nil {
					fmt.Fprintf(os.Stderr, " — %s", *n.ErrorMsg)
				}
				fmt.Fprintln(os.Stderr)
				writeAssertions(n.Assertions)
				writePageErrors(os.Stderr, n.PageErrors)
			case n.Status == statusFailed:
				nodeMsg := ""
				if n.ErrorMsg != nil {
					nodeMsg = ": " + *n.ErrorMsg
				}
				fmt.Fprintf(os.Stderr, "  Node %s (%s) failed%s\n", n.DisplayName, n.NodeID, nodeMsg)
				writePageErrors(os.Stderr, n.PageErrors)
			}
		}
		if r.folder != "" {
			fmt.Fprintf(os.Stderr, "  Files of this run: %s\n", r.folder)
		}
		for _, path := range r.Artifacts {
			fmt.Fprintf(os.Stderr, "  Saved %s\n", path)
		}
		for _, note := range r.notes {
			fmt.Fprintf(os.Stderr, "  Left out: %s\n", note)
		}
	}

	if isGitHub {
		fmt.Fprintf(os.Stderr, "::endgroup::\n")
	}
}

// markdownCell keeps text on one line and inside its table cell.
func markdownCell(text string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(text), " "), "|", `\|`)
}

func writeGitHubStepSummary(path string, results []FlowRunResult) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	fmt.Fprintln(f, "## Echopoint Flow Results")
	fmt.Fprintln(f)
	ofFiles := len(results) > 0 && results[0].File != ""
	if ofFiles {
		fmt.Fprintln(f, "| Flow | Status | Duration | Error |")
	} else {
		fmt.Fprintln(f, "| Flow ID | Status | Duration | Error |")
	}
	fmt.Fprintln(f, "|---------|--------|----------|-------|")

	for _, r := range results {
		errStr := ""
		if r.ErrorMessage != nil {
			errStr = markdownCell(*r.ErrorMessage)
		}
		flowCell := fmt.Sprintf("`%s`", r.label())
		if r.Name != "" {
			flowCell = markdownCell(r.Name) + "<br>" + flowCell
		}
		if r.FlowURL != "" {
			flowCell = fmt.Sprintf("[`%s`](%s)", r.FlowID, r.FlowURL)
		}
		fmt.Fprintf(f, "| %s | %s | %dms | %s |\n", flowCell, r.Status, r.DurationMs, errStr)
	}
	if ofFiles {
		writeFileDetails(f, results)
	}

	return nil
}

// writeFileDetails names the failed steps of each file and the files it saved.
func writeFileDetails(w io.Writer, results []FlowRunResult) {
	for _, r := range results {
		var lines []string
		for _, n := range r.Nodes {
			if n.Status == statusFailed {
				line := fmt.Sprintf("Step `%s` (%s) failed", n.NodeID, markdownCell(n.DisplayName))
				if n.ErrorMsg != nil {
					line += ": " + markdownCell(*n.ErrorMsg)
				}
				lines = append(lines, line)
			}
		}
		for _, path := range r.Artifacts {
			lines = append(lines, fmt.Sprintf("Saved `%s`", path))
		}
		for _, note := range r.notes {
			lines = append(lines, "Left out: "+markdownCell(note))
		}
		if len(lines) > 0 {
			fmt.Fprintf(w, "\n`%s`\n\n- %s\n", r.label(), strings.Join(lines, "\n- "))
		}
	}
}

func progressf(outputFormat, format string, args ...any) {
	if output.ParseFormat(outputFormat) == output.FormatTable {
		fmt.Fprintf(os.Stderr, format, args...)
	}
}

// The embedded runner logs through zerolog's global logger, every debug line
// included unless the level is raised.
func runnerLogLevel(verbose, debug bool) zerolog.Level {
	if verbose || debug {
		return zerolog.DebugLevel
	}
	return zerolog.WarnLevel
}
