package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"echopoint-cli/internal/api"
	"echopoint-cli/internal/output"
)

const (
	stepCommandName = "step"
	stepPluralAlias = "steps"

	stepWritesNone     = "none"
	stepWritesRollback = "rollback"
	stepWritesCommit   = "commit"
)

// stepOutputKeys are the fields of a database step's result worth showing: the
// rows and counts of a postgres step, the reply of a redis step.
var stepOutputKeys = []string{
	"command", "rows", "rows_affected", "rows_truncated", "rolled_back", "reply",
}

// StepRunResult is the stdout JSON of `step run`.
type StepRunResult struct {
	ExecutionID  string             `json:"execution_id"`
	FlowID       string             `json:"flow_id"`
	NodeID       string             `json:"node_id"`
	Status       string             `json:"status"`
	Success      bool               `json:"success"`
	ExitCode     int                `json:"exit_code"`
	DurationMs   int64              `json:"duration_ms"`
	ErrorMessage *string            `json:"error_message"`
	ErrorCode    *string            `json:"error_code,omitempty"`
	Assertions   []AssertionSummary `json:"assertions,omitempty"`
	Output       map[string]any     `json:"output"`
	Outputs      map[string]any     `json:"outputs,omitempty"`
}

func newStepCmd(state *AppState) *cobra.Command {
	cmd := &cobra.Command{
		Use:     stepCommandName,
		Aliases: []string{stepPluralAlias},
		Short:   "Run one step of a saved flow on its own",
	}
	cmd.AddCommand(newStepRunCmd(state))
	return cmd
}

func newStepRunCmd(state *AppState) *cobra.Command {
	var (
		flagEnvironment string
		flagValues      []string
		flagSecrets     []string
		flagWrites      string
		flagPollTimeout time.Duration
		flagVerbose     bool
	)
	cmd := &cobra.Command{
		Use:   "run <flow-id> <node-id>",
		Short: "Run one database step of a saved flow from this CLI and print its result",
		Long: `Run one postgres or redis step of a saved flow with this CLI as the Ephemeral
runner, and print the step's result: its status, error, assertions and output
(rows, rows_affected and rolled_back for postgres, the reply for redis).

The step runs alone, with the flow's environment, variables and database
connection. The database is reached from this machine, so a private database
needs no runner of your own. Give the outputs of the upstream steps it reads
with --value node.output=value (a value is JSON when it parses as JSON, such as
42, true or {"a":1}, and a string otherwise) and secret outputs with
--secret-value, which are always strings and are masked in every result.

--writes guards the database. none refuses a write. rollback runs a postgres
statement in a transaction that is always rolled back, and shows the rows. commit
keeps the writes and cannot be undone, so it asks first: pass --yes to skip the
question. Without --writes the API picks rollback for a postgres step on a
connection that allows writes, and none otherwise.

Exit codes:
  0  the step succeeded
  1  the step failed (an error or a failed assertion)
  2  cancelled, or the confirmation was declined
  3  API / runner / contract error, or a rejected request
  4  timeout`,
		Example: `  echopoint step run <flow-id> create_user
  echopoint step run <flow-id> find_user --env dev --value signup.email=ada@example.com
  echopoint step run <flow-id> charge --value order.total=1200 --writes rollback -o json
  echopoint step run <flow-id> seed --writes commit --yes`,
		Args:          cobra.ExactArgs(2),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			format := state.OutputFormat
			if state.APIKey == "" && state.Token == "" {
				return stepError(cmd.OutOrStdout(), format, args[1], exitError,
					"running a step requires authentication: "+
						"log in (echopoint auth login) or set an API key (--api-key or ECHOPOINT_API_KEY)")
			}
			if state.OrganizationID == "" {
				return stepError(cmd.OutOrStdout(), format, args[1], exitError,
					"running a step requires an organization ID (--org or ECHOPOINT_ORGANIZATION_ID)")
			}
			request, err := buildStepRunRequest(flagEnvironment, flagValues, flagSecrets, flagWrites)
			if err != nil {
				return stepError(cmd.OutOrStdout(), format, args[1], exitError, err.Error())
			}
			flowID, err := resolveFlowID(cmd.Context(), state, args[0])
			if err != nil {
				return stepError(cmd.OutOrStdout(), format, args[1], exitError, err.Error())
			}
			if flagWrites == stepWritesCommit {
				if err := confirmDestructive(cmd, state, "run",
					fmt.Sprintf("step %s of flow %s and keep its writes", args[1], flowID)); err != nil {
					if _, declined := errors.AsType[cancelledError](err); declined {
						return err
					}
					return stepError(cmd.OutOrStdout(), format, args[1], exitError, err.Error())
				}
			}
			if flagPollTimeout <= 0 {
				flagPollTimeout = 30 * time.Minute
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), flagPollTimeout)
			defer cancel()
			zerolog.SetGlobalLevel(runnerLogLevel(flagVerbose, state.Debug))

			result := runStep(ctx, state, flowID, args[1], request, string(format))
			return emitStepResult(cmd.OutOrStdout(), format, result)
		},
	}
	cmd.Flags().StringVarP(&flagEnvironment, "environment", "e", "",
		"Environment to run the step in (e.g. dev); defaults to the flow's target environment")
	cmd.Flags().SetNormalizeFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		if name == "env" {
			name = "environment"
		}
		return pflag.NormalizedName(name)
	})
	cmd.Flags().StringArrayVar(&flagValues, "value", nil,
		"Output of an upstream step the step reads, as node.output=value (repeatable)")
	cmd.Flags().StringArrayVar(&flagSecrets, "secret-value", nil,
		"Secret output of an upstream step, as node.output=value; always a string, masked in results (repeatable)")
	cmd.Flags().StringVar(&flagWrites, "writes", "",
		"Database writes: none, rollback (run, then roll back) or commit (keep). Default: chosen by the API")
	cmd.Flags().DurationVar(&flagPollTimeout, "poll-timeout", 30*time.Minute, "Maximum time for the step run")
	cmd.Flags().BoolVar(&flagVerbose, "verbose", false, "Print the runner's logs as the step runs")
	cmd.ValidArgsFunction = completeFlowArgs(state, 1)
	registerEnvironmentFlagCompletion(state, cmd)
	_ = cmd.RegisterFlagCompletionFunc("writes",
		staticCompletion(stepWritesNone, stepWritesRollback, stepWritesCommit))
	return cmd
}

// buildStepRunRequest builds the runFlowStep body: an ephemeral run, so the
// server skips its runner-presence check and this CLI claims the job.
func buildStepRunRequest(environment string, values, secrets []string, writes string) (api.StepRunRequest, error) {
	runnerType := api.Ephemeral
	jobVersion := api.StepRunRequestEphemeralJobVersionN1
	request := api.StepRunRequest{RunnerType: &runnerType, EphemeralJobVersion: &jobVersion}
	if environment != "" {
		request.EnvironmentKey = &environment
	}
	switch writes {
	case "":
	case stepWritesNone, stepWritesRollback, stepWritesCommit:
		mode := api.StepRunRequestWrites(writes)
		request.Writes = &mode
	default:
		return request, fmt.Errorf("invalid --writes %q; use %s, %s or %s",
			writes, stepWritesNone, stepWritesRollback, stepWritesCommit)
	}
	plain, err := parseStepValues(values, "--value", false)
	if err != nil {
		return request, err
	}
	hidden, err := parseStepValues(secrets, "--secret-value", true)
	if err != nil {
		return request, err
	}
	if clash := stepValueConflict(plain, hidden); clash != "" {
		return request, fmt.Errorf("%s is given both as --value and as --secret-value", clash)
	}
	if len(plain) > 0 {
		anyValues := map[string]map[string]any(plain)
		request.Values = &anyValues
	}
	if len(hidden) > 0 {
		converted := stringValues(hidden)
		request.SecretValues = &converted
	}
	return request, nil
}

func runStep(
	ctx context.Context, state *AppState, flowID uuid.UUID, nodeID string,
	request api.StepRunRequest, outputFormat string,
) StepRunResult {
	failure := func(executionID string, code int, message string) StepRunResult {
		return stepFailure(flowID.String(), executionID, nodeID, code, message)
	}
	progressf(outputFormat, "Running step %s of flow %s (ephemeral)...\n", nodeID, flowID)
	params := &api.RunFlowStepParams{XOrganizationID: state.OrganizationID}
	response, err := state.Client.API().RunFlowStepWithResponse(ctx, flowID, nodeID, params, request)
	if err != nil {
		return failure("", exitCodeForError(err), fmt.Sprintf("run step: %v", err))
	}
	if response.JSON202 == nil {
		return failure("", exitError, stepRunAPIError(response.StatusCode(), response.HTTPResponse, response.Body))
	}
	execution := response.JSON202.Execution
	executionID := execution.Id
	if isTerminalStatus(string(execution.Status)) {
		replay := buildRunResultFromExecution(flowID.String(), executionID.String(), execution)
		result := failure(executionID.String(), replay.ExitCode, "")
		result.Status, result.Success, result.ErrorMessage = replay.Status, replay.Success, replay.ErrorMessage
		result.ExitCode, result.DurationMs = replay.ExitCode, replay.DurationMs
		return result
	}

	bootID := uuid.Must(uuid.NewV7())
	job, token, err := claimEphemeralJob(ctx, state, executionID, bootID, outputFormat)
	if err != nil {
		return failure(executionID.String(), exitCodeForError(err), err.Error())
	}
	runnerClient, err := jobrunner.NewClient(jobrunner.Config{
		BaseURL: state.Client.BaseURL(), JobToken: token, RunnerID: cliRunnerID, BootID: bootID,
		Timeout: state.Config.API.Timeout,
	})
	if err != nil {
		return failure(executionID.String(), exitError, err.Error())
	}
	runnerResult, err := runnerClient.Run(ctx, job)
	if ctx.Err() != nil {
		return failure(executionID.String(), exitCodeForError(ctx.Err()), ctx.Err().Error())
	}
	if err != nil {
		return failure(executionID.String(), exitCodeForError(err), err.Error())
	}
	return buildStepResultFromJob(flowID.String(), executionID.String(), nodeID, runnerResult)
}

func stepFailure(flowID, executionID, nodeID string, code int, message string) StepRunResult {
	result := StepRunResult{
		ExecutionID: executionID, FlowID: flowID, NodeID: nodeID,
		Status: statusForExit(code), ExitCode: code, Output: map[string]any{},
	}
	if message != "" {
		result.ErrorMessage = &message
	}
	return result
}

// buildStepResultFromJob projects the one node a step run executes. The runner
// result is marshalled first, because its marshaler masks secret outputs.
func buildStepResultFromJob(flowID, executionID, nodeID string, runnerResult jobrunner.Result) StepRunResult {
	flow := buildRunResultFromJob(flowID, executionID, runnerResult)
	result := StepRunResult{
		ExecutionID: executionID, FlowID: flowID, NodeID: nodeID, Status: flow.Status,
		Success: flow.Success, ExitCode: flow.ExitCode, DurationMs: flow.DurationMs,
		ErrorMessage: flow.ErrorMessage, Output: map[string]any{},
	}
	if runnerResult.Execution == nil {
		return result
	}
	encoded, err := json.Marshal(runnerResult.Execution)
	if err != nil {
		return result
	}
	var payload struct {
		Results map[string]map[string]any `json:"execution_results"`
	}
	if json.Unmarshal(encoded, &payload) != nil {
		return result
	}
	node, found := payload.Results[nodeID]
	if !found && len(payload.Results) == 1 {
		for _, only := range payload.Results {
			node = only
		}
	}
	if node == nil {
		return result
	}
	if message, ok := node["error_message"].(string); ok && result.ErrorMessage == nil {
		result.ErrorMessage = &message
	}
	if code, ok := node["error_code"].(string); ok {
		result.ErrorCode = &code
	}
	result.Assertions = decodeNodeAssertions(node["assertion_results"])
	for _, key := range stepOutputKeys {
		if value, ok := node[key]; ok {
			result.Output[key] = value
		}
	}
	if outputs, ok := node["outputs"].(map[string]any); ok && len(outputs) > 0 {
		result.Outputs = outputs
	}
	return result
}

// stepRunAPIError turns a refused runFlowStep into one clear sentence, with the
// next move where the code has one.
func stepRunAPIError(status int, response *http.Response, body []byte) string {
	var envelope api.ApiErrorResponse
	_ = json.Unmarshal(body, &envelope)
	if len(envelope.Errors) == 0 {
		return strings.TrimSpace(fmt.Sprintf("run step: status %d: %s", status, string(body)))
	}
	apiError := envelope.Errors[0]
	message := apiError.Message
	switch apiError.Code {
	case "STEP_RUN_INPUT_MISSING":
		message += " Give each with --value node.output=value (or --secret-value)."
	case "STEP_RUN_INPUT_CONFLICT":
		message += " Remove that key from --value and --secret-value: the flow's variable supplies it."
	case "DATABASE_WRITES_NOT_ALLOWED":
		message += " Run with --writes none instead."
	case "RUNNER_UPGRADE_REQUIRED":
		message += " Update the CLI (echopoint update)."
	case "STEP_RUN_RATE_LIMITED":
		if seconds, ok := retryAfterSeconds(apiError, response); ok {
			message = fmt.Sprintf("Too many step runs: try again in %d s.", seconds)
		}
	}
	return fmt.Sprintf("%s (%d %s)", strings.TrimSpace(message), status, apiError.Code)
}

func retryAfterSeconds(apiError api.ApiError, response *http.Response) (int, bool) {
	if apiError.Metadata != nil {
		if seconds, ok := (*apiError.Metadata)["retry_after_seconds"].(float64); ok {
			return int(seconds), true
		}
	}
	if response != nil {
		var seconds int
		if _, err := fmt.Sscanf(response.Header.Get("Retry-After"), "%d", &seconds); err == nil {
			return seconds, true
		}
	}
	return 0, false
}

// stepError reports a failure before any run started, as the result object
// and the exit code of a failed run.
func stepError(out io.Writer, format output.Format, nodeID string, code int, message string) error {
	return emitStepResult(out, format, stepFailure("", "", nodeID, code, message))
}

func emitStepResult(out io.Writer, format output.Format, result StepRunResult) error {
	switch format {
	case output.FormatJSON:
		if err := output.PrintJSON(out, result); err != nil {
			return err
		}
	case output.FormatYAML:
		if err := output.PrintYAML(out, result); err != nil {
			return err
		}
	case output.FormatTable:
		writeStepSummary(out, result)
	}
	if format != output.FormatTable && result.ErrorMessage != nil {
		fmt.Fprintf(os.Stderr, "error: %s\n", *result.ErrorMessage)
	}
	return &exitCodeError{code: result.ExitCode}
}

func writeStepSummary(out io.Writer, result StepRunResult) {
	if result.ExitCode == exitError || result.ExitCode == exitTimeout || result.ExitCode == exitCancelled {
		if result.ErrorMessage != nil {
			fmt.Fprintf(os.Stderr, "error: %s\n", *result.ErrorMessage)
		}
		return
	}
	fmt.Fprintf(out, "Step %s: %s (%d ms)\n", result.NodeID, result.Status, result.DurationMs)
	if result.ErrorMessage != nil {
		fmt.Fprintf(out, "Error: %s\n", *result.ErrorMessage)
	}
	for _, a := range result.Assertions {
		mark := "ok"
		if !a.Passed {
			mark = "failed"
		}
		fmt.Fprintf(out, "Assertion %s %s %s: expected=%v actual=%v",
			mark, a.Extractor, a.Operator, a.Expected, a.Actual)
		if a.Error != "" {
			fmt.Fprintf(out, " (%s)", a.Error)
		}
		fmt.Fprintln(out)
	}
	keys := make([]string, 0, len(result.Output))
	for key := range result.Output {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(out, "%s: %s\n", key, compactJSON(result.Output[key]))
	}
	for _, key := range sortedAnyKeys(result.Outputs) {
		fmt.Fprintf(out, "output %s: %s\n", key, compactJSON(result.Outputs[key]))
	}
}

func sortedAnyKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func compactJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}
