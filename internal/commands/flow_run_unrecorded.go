package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"

	"echopoint-cli/internal/api"
	"echopoint-cli/internal/localflow"
	"echopoint-cli/internal/output"
)

// localRun is a `flow run` of stored flows that Echopoint does not record, because a
// flag asks for it or because this computer replaces values.
type localRun struct {
	values localflow.Values
	// asked is set when a flag asks for a run without a record. A value of another
	// source does that only for the flows that read it.
	asked bool
	// record and idempotencyKey are set for the flags of that name. Such a run fails
	// for a flow that reads a value of this computer.
	record         bool
	idempotencyKey bool

	// named is set for flows given by id, not found by a tag.
	named bool

	artifacts string
	video     bool
	limit     time.Duration
	// several is set for a run of more than one flow.
	several bool
	folders map[uuid.UUID]*localflow.Folder

	mu   sync.Mutex
	said map[string]bool
}

// newLocalRun returns nil when nothing of this computer changes the run.
func newLocalRun(flags localRunFlags, idempotencyKey bool, limit time.Duration) (*localRun, error) {
	if flags.record && flags.noRecord {
		return nil, errors.New("--record and --no-record exclude each other: keep one")
	}
	if err := flags.checkVideo(); err != nil {
		return nil, err
	}
	values, err := flags.read()
	if err != nil {
		return nil, err
	}
	local := &localRun{
		values: values, asked: flags.noRecord || len(values.FlagNames()) > 0,
		record: flags.record, idempotencyKey: idempotencyKey,
		artifacts: flags.artifacts, video: flags.video, limit: limit,
		folders: map[uuid.UUID]*localflow.Folder{}, said: map[string]bool{},
	}
	if asked := values.AskedNames(); flags.noRecord || len(asked) > 0 {
		return local, local.checkRecord(asked)
	}
	// Whether a value of a variable or of the local file matters depends on the flow.
	switch names := values.Names(); {
	case len(names) == 0 && flags.artifacts != "":
		return nil, errors.New("--artifacts needs -f, --no-record or a replaced value: " +
			"the results of a recorded run are in Echopoint")
	case len(names) == 0:
		return nil, nil
	}
	return local, nil
}

// checkRecord refuses the flags for a stored run when the run is not stored, because
// of the replaced names or of --no-record.
func (l *localRun) checkRecord(replaced []string) error {
	switch {
	case l.record:
		return fmt.Errorf("--record cannot record this run: this computer replaces %s, and a run with a replaced "+
			"value is never stored, because it says nothing about the environment", withSources(l.values, replaced))
	case l.idempotencyKey:
		return errors.New("--idempotency-key finds a stored run again, and this one is not stored: " +
			"leave it out, or run without --no-record and without replaced values")
	default:
		return nil
	}
}

// prepare finds the reasons not to run before the first flow starts.
func (l *localRun) prepare(ctx context.Context, state *AppState, flowIDs []string, environment, format string) error {
	l.several = len(flowIDs) > 1
	targets := make([]localTarget, 0, len(flowIDs))
	for _, id := range flowIDs {
		// The run of this argument reports what is wrong with it.
		if flowID, err := resolveFlowID(id); err == nil {
			targets = append(
				targets,
				localTarget{
					state: state, flowID: flowID, environment: environment, outputFormat: format, named: l.named,
				},
			)
		}
	}
	if err := l.openFolders(targets); err != nil {
		return err
	}
	if !l.several {
		return nil
	}
	return l.checkFlags(ctx, targets, len(targets) < len(flowIDs))
}

func (l *localRun) openFolders(targets []localTarget) error {
	if l.artifacts == "" {
		return nil
	}
	for _, target := range targets {
		if l.folders[target.flowID] != nil {
			return fmt.Errorf("--artifacts has one folder for each flow, and %s is given twice", target.flowID)
		}
		folder, err := localflow.OpenFolder(l.artifacts, target.flowID.String())
		if err != nil {
			return fmt.Errorf("--artifacts: %w", err)
		}
		l.folders[target.flowID] = folder
	}
	return nil
}

func (l *localRun) close() {
	for _, folder := range l.folders {
		_ = folder.Close()
	}
}

// checkFlags refuses a flag whose name none of several flows reads, before any of
// them runs. Only Echopoint knows what a flow reads, and says it when it launches
// one, so the flows are asked in turn until each name was read. The launch that
// goes through is given up at once.
func (l *localRun) checkFlags(ctx context.Context, targets []localTarget, unsure bool) error {
	open := l.values.FlagNames()
	for _, target := range targets {
		if len(open) == 0 {
			return nil
		}
		target.outputFormat = string(output.FormatJSON) // the progress of a trial says nothing
		execution, err := target.launch(ctx, l.values.Names())
		unread, refused := errors.AsType[*unreadInputsError](err)
		switch {
		case err == nil:
			target.giveUp(ctx, execution)
			return nil
		case refused:
			open = both(open, unread.names)
		case ctx.Err() != nil || errors.Is(err, errCannotRunUnrecorded):
			return err
		default:
			// The run of this flow reports it.
			unsure = true
		}
	}
	if len(open) == 0 || unsure {
		return nil
	}
	return fmt.Errorf("none of the flows, and no function that they call, reads %s", unreadNames(l.values, open))
}

// run runs one flow without a record. It returns false for a flow that is to be
// recorded, because it reads no value of this computer.
func (l *localRun) run(ctx context.Context, target localTarget, browser *localBrowser) (FlowRunResult, bool) {
	flowID := target.flowID.String()
	if ctx.Err() != nil {
		code := exitCodeForError(ctx.Err())
		if code == exitTimeout {
			return errorResult(
				flowID,
				"",
				code,
				fmt.Sprintf("--poll-timeout %s was over before it started", l.limit),
			), true
		}
		return errorResult(flowID, "", code, "cancelled before it started"), true
	}
	values, execution, err := l.launch(ctx, target)
	if err != nil {
		return errorResult(flowID, "", exitCodeForError(err), err.Error()), true
	}
	if execution == nil {
		return FlowRunResult{}, false
	}
	executionID := execution.Id.String()
	failed := func(code int, err error) (FlowRunResult, bool) {
		return errorResult(flowID, executionID, code, err.Error()), true
	}

	capabilities, browsers, err := capabilitiesFor(ctx, browser, *execution)
	if err != nil {
		target.giveUp(ctx, execution)
		return failed(exitCodeForBrowser(ctx), err)
	}
	config := jobrunner.Config{Browsers: browsers}
	folder := l.folders[target.flowID]
	if folder != nil {
		config.Videos, config.Downloads = folder, folder
	}
	job, client, err := target.claim(ctx, execution, capabilities, config)
	if err != nil {
		return failed(exitCodeForError(err), err)
	}
	for _, warning := range localflow.StillRemote(job, values, target.environment) {
		l.sayOnce("Warning: " + warning)
	}
	job.ReplaceInputs(values.Inputs, values.Secrets)
	if l.video {
		if job.FlowDefinition, err = localflow.RecordVideos(job.FlowDefinition); err != nil {
			return failed(exitError, errors.Join(err, client.Discard(ctx, job)))
		}
	}

	ran, runErr := client.Run(ctx, job)
	result := buildRunResultFromJob(flowID, executionID, ran)
	result.unrecorded = true
	switch {
	case result.Success:
	case ctx.Err() != nil:
		code := exitCodeForError(ctx.Err())
		result.stop(code, stoppedMessage(code, l.limit, result.ErrorMessage))
	case runErr != nil:
		result.stop(exitError, fmt.Sprintf("Echopoint ended the run before the flow did: %v", runErr))
	}
	if ran.DiscardError != nil {
		warnNotDeleted(target.flowID, ran.DiscardError)
	}
	if folder != nil {
		saveArtifacts(folder, ran.Execution, &result)
	}
	return result, true
}

// launch leaves out the values that the flow does not read, with a warning for each.
// It returns no execution when the flow is to be recorded.
func (l *localRun) launch(
	ctx context.Context, target localTarget,
) (localflow.Values, *api.FlowExecution, error) {
	values := l.values
	for l.asked || len(values.Inputs) > 0 {
		execution, err := target.launch(ctx, values.Names())
		unread, refused := errors.AsType[*unreadInputsError](err)
		if !refused {
			if err != nil {
				return values, nil, err
			}
			if err = errors.Join(l.checkRecord(values.Names()), values.CheckSecrets()); err != nil {
				target.giveUp(ctx, execution)
				return values, nil, err
			}
			l.announce(target.flowID, values)
			return values, execution, nil
		}
		names := both(values.Names(), unread.names)
		if len(names) == 0 {
			return values, nil, err
		}
		if flags := both(names, values.FlagNames()); len(flags) > 0 && !l.several {
			return values, nil, fmt.Errorf("neither the flow nor a function that it calls reads %s",
				unreadNames(values, flags))
		}
		fmt.Fprintf(os.Stderr, "Warning: flow %s does not read %s\n", target.flowID, unreadNames(values, names))
		values = values.Without(names)
	}
	if l.artifacts != "" {
		return values, nil, errors.New("the flow reads no value that this computer replaces, so the run would be " +
			"recorded, and --artifacts is not for a recorded run: add --no-record")
	}
	fmt.Fprintf(os.Stderr, "Warning: this computer replaces no value of flow %s, so the run is recorded as usual\n",
		target.flowID)
	return values, nil, nil
}

// announce says what this computer replaces, before the flow runs.
func (l *localRun) announce(flowID uuid.UUID, values localflow.Values) {
	names := values.Names()
	for _, name := range names {
		l.sayOnce(name + ": from " + values.Source(name))
	}
	if !l.asked {
		l.sayOnce(fmt.Sprintf("Flow %s is not recorded, because this computer replaces %s",
			flowID, strings.Join(names, ", ")))
	}
}

// sayOnce prints a line that several flows can have in common.
func (l *localRun) sayOnce(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.said[line] {
		l.said[line] = true
		fmt.Fprintln(os.Stderr, line)
	}
}

// writeNotStored ends a run that Echopoint keeps nothing of.
func writeNotStored(out io.Writer, results []FlowRunResult) {
	const notStored = "Ran on this computer. Not stored in Echopoint."
	if !slices.ContainsFunc(results, func(r FlowRunResult) bool { return !r.unrecorded }) {
		fmt.Fprintln(out, notStored)
		return
	}
	for _, r := range results {
		if r.unrecorded {
			fmt.Fprintf(out, "Flow %s: %s\n", r.label(), notStored)
		}
	}
}

func warnNotDeleted(flowID uuid.UUID, err error) {
	fmt.Fprintf(os.Stderr, "Warning: Echopoint still holds the live run of flow %s, without a result, and deletes it "+
		"by itself soon: %v\n", flowID, err)
}

// localTarget is a stored flow that an unrecorded run launches.
type localTarget struct {
	state        *AppState
	flowID       uuid.UUID
	environment  string
	outputFormat string
	named        bool
}

// errCannotRunUnrecorded is for an Echopoint that would store the run.
var errCannotRunUnrecorded = errors.New("this Echopoint cannot run a flow without storing the run, so nothing ran")

// unreadInputsError has the names that a launch refused, because neither the flow nor
// a function reads them.
type unreadInputsError struct {
	names   []string
	message string
}

func (e *unreadInputsError) Error() string { return e.message }

// launch asks for an unrecorded run in which the caller replaces the named inputs. It
// sends no value, no idempotency key and no trigger of a CI.
func (t localTarget) launch(ctx context.Context, replaced []string) (*api.FlowExecution, error) {
	version := api.LaunchFlowRequestEphemeralJobVersionN2
	request := api.LaunchFlowRequest{
		RunnerType: new(api.Ephemeral), EphemeralJobVersion: &version, Record: new(false),
		AcceptsAutomation: acceptsAutomation(t.named),
	}
	if len(replaced) > 0 {
		request.ReplacedInputs = &replaced
	}
	if t.environment != "" {
		request.EnvironmentKey = new(t.environment)
	}
	progressf(t.outputFormat, "Launching flow %s (not recorded)...\n", t.flowID)
	response, err := t.state.Client.API().LaunchFlowWithResponse(ctx, t.flowID, nil, request)
	if err != nil {
		return nil, fmt.Errorf("launch flow: %w", err)
	}
	if response.JSON202 == nil {
		return nil, launchRefusal(response.StatusCode(), response.Body)
	}
	execution := &response.JSON202.Execution
	if recorded := response.JSON202.Recorded; recorded == nil || *recorded {
		return nil, fmt.Errorf("%w; the launch %s is stored and fails there, because nobody runs it",
			errCannotRunUnrecorded, execution.Id)
	}
	return execution, nil
}

func launchRefusal(status int, body []byte) error {
	var envelope api.ApiErrorResponse
	_ = json.Unmarshal(body, &envelope)
	for _, refusal := range envelope.Errors {
		switch {
		case refusal.Code == "REPLACED_INPUT_NOT_READ":
			return &unreadInputsError{names: namesOf(refusal), message: refusal.Message}
		case refusal.Code == "REPLACED_INPUT_RESERVED":
			return fmt.Errorf("Echopoint fills these values itself, so nothing can replace them: %s",
				strings.Join(namesOf(refusal), ", "))
		// An older Echopoint knows version 1 only. Its handler has a code for that, but the check of the request
		// against the contract comes first and names the field.
		case refusal.Code == "EPHEMERAL_JOB_VERSION_REQUIRED",
			status == http.StatusBadRequest && strings.Contains(refusal.Message, "/ephemeral_job_version"):
			return errCannotRunUnrecorded
		}
	}
	return fmt.Errorf("launch flow: unexpected status %d: %s", status, string(body))
}

func namesOf(refusal api.ApiError) []string {
	if refusal.Metadata == nil {
		return nil
	}
	listed, _ := (*refusal.Metadata)["names"].([]any)
	names := make([]string, 0, len(listed))
	for _, item := range listed {
		if name, isText := item.(string); isText {
			names = append(names, name)
		}
	}
	return names
}

// claim takes the Job with its real values, and gives the client that runs it.
func (t localTarget) claim(
	ctx context.Context, execution *api.FlowExecution, capabilities []api.RunnerCapability, config jobrunner.Config,
) (jobrunner.Job, *jobrunner.Client, error) {
	bootID := uuid.Must(uuid.NewV7())
	job, token, err := claimJob(ctx, t.state, execution.Id, bootID, capabilities, t.outputFormat)
	if err != nil {
		return job, nil, err
	}
	config.BaseURL, config.JobToken = t.state.Client.BaseURL(), token
	config.RunnerID, config.BootID = cliRunnerID, bootID
	config.Timeout, config.Unrecorded = t.state.Config.API.Timeout, true
	client, err := jobrunner.NewClient(config)
	return job, client, err
}

// giveUp ends a launch whose flow does not run. The claim is for the token that this
// needs. Echopoint deletes one that nobody claims by itself.
func (t localTarget) giveUp(ctx context.Context, execution *api.FlowExecution) {
	capabilities := append(claimCapabilities(launchedDefinitions(*execution)), browserClaimCapabilities()...)
	job, client, err := t.claim(ctx, execution, capabilities, jobrunner.Config{})
	if err == nil {
		err = client.Discard(ctx, job)
	}
	if err != nil {
		warnNotDeleted(t.flowID, err)
	}
}
