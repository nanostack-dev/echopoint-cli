package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/pkg/dynamicvars"
	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/spf13/cobra"

	"echopoint-cli/internal/localflow"
	"echopoint-cli/internal/output"
)

const (
	// fileCleanupGrace is how long the always steps may take after --poll-timeout.
	fileCleanupGrace = 2 * time.Minute
	// fileResponseBudget bounds the response bodies one run holds at once, as for a
	// claimed Job.
	fileResponseBudget = 128 << 20
	// flowValidationFailed is the engine's code for a flow it did not start.
	flowValidationFailed = "FLOW_VALIDATION_FAILED"
)

// flowFileFlags are the flags of `flow run -f`.
type flowFileFlags struct {
	files       []string
	root        string
	values      []string
	valuesFile  string
	secretsFile string
	secretEnv   []string
	artifacts   string
	video       bool
}

func (f *flowFileFlags) bind(cmd *cobra.Command) {
	addFilesFlag(cmd, &f.files, "Flow file to run on this machine, without an account (repeatable)", "yaml", "yml")
	cmd.Flags().StringVar(&f.root, "root", "",
		"With -f, the folder that holds the functions the file calls (default: the folder of the file)")
	cmd.Flags().StringVar(&f.valuesFile, "values-file", "",
		"With -f, a YAML or JSON map of values; each value keeps its type")
	cmd.Flags().StringArrayVar(&f.values, "value", nil,
		"With -f, a value as name=value, always text (repeatable; wins over --values-file)")
	cmd.Flags().StringVar(&f.secretsFile, "secrets-file", "",
		"With -f, a YAML or JSON map of secret values; every output shows *** in their place")
	cmd.Flags().StringArrayVar(&f.secretEnv, "secret-env", nil,
		"With -f, a secret value from an environment variable, as name=ENV_VAR (repeatable; wins over --secrets-file)")
	cmd.Flags().StringVar(&f.artifacts, "artifacts", "",
		"With -f, the folder for the result, the pictures and the videos of each file")
	cmd.Flags().BoolVar(&f.video, "video", false,
		"With -f and --artifacts, record each browser step. A video shows everything that the page shows, secrets too")
	_ = cmd.MarkFlagDirname("root")
	_ = cmd.MarkFlagDirname("artifacts")
	_ = cmd.MarkFlagFilename("values-file", "yaml", "yml", "json")
	_ = cmd.MarkFlagFilename("secrets-file", "yaml", "yml", "json")
}

// refuseMixedModes keeps the flags of a run of files and of a run of stored flows
// apart. A flag that does nothing would hide a mistake.
func refuseMixedModes(cmd *cobra.Command, args []string) error {
	storedOnly := []string{
		"tag", "match-mode", "ignore-modules", "max-flows", "environment", "idempotency-key",
	}
	fileOnly := []string{"root", "values-file", "value", "secrets-file", "secret-env", "artifacts", "video"}
	if !cmd.Flags().Changed("file") {
		for _, name := range fileOnly {
			if cmd.Flags().Changed(name) {
				return fmt.Errorf("--%s only applies with -f, which runs a flow file", name)
			}
		}
		return nil
	}
	for _, arg := range args {
		if _, err := resolveFlowID(arg); err != nil {
			return fmt.Errorf("%q is not a flag: repeat -f for each file", arg)
		}
		return errors.New("flow ids cannot be combined with -f; use one or the other")
	}
	for _, name := range storedOnly {
		if cmd.Flags().Changed(name) {
			return fmt.Errorf("--%s only applies to stored flows; a run of -f does not use Echopoint", name)
		}
	}
	return nil
}

// fileRun is one `flow run -f`, ready to start.
type fileRun struct {
	flags    flowFileFlags
	tests    []localflow.Test
	folders  []*localflow.Folder
	values   localflow.Values
	browser  localBrowser
	host     *node.BrowserHost
	parallel int
	limit    time.Duration
	deadline time.Time
	verbose  bool
	format   output.Format
}

// runFlowFiles runs flow files with the embedded engine. It never uses the
// Client of the state: the run needs no account and makes no request to the API.
func runFlowFiles(
	format output.Format, flags flowFileFlags, parallel int, limit time.Duration, verbose bool,
) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The first Ctrl-C ends the run in order, a second one at once.
	context.AfterFunc(ctx, stop)

	run := &fileRun{
		flags: flags, parallel: parallel, limit: limit, deadline: time.Now().Add(limit), verbose: verbose,
		format: format, browser: localBrowser{parallel: parallel},
	}
	defer run.close()
	if err := run.prepare(ctx); err != nil {
		code := exitError
		if ctx.Err() != nil {
			code, err = exitCancelled, errors.New("cancelled before a flow started")
		}
		return runStopped(format, code, err.Error())
	}
	results := run.runAll(ctx)
	return emitOutput(format, verbose, results, aggregateExitCode(results), len(results))
}

// prepare finds every reason not to run before the first file starts.
func (r *fileRun) prepare(ctx context.Context) error {
	if r.parallel < 1 {
		return errParallelTooLow
	}
	if r.flags.video && r.flags.artifacts == "" {
		return errors.New("--video needs --artifacts, the folder for the videos")
	}
	var err error
	if r.values, err = localflow.ReadValues(localflow.ValueSources{
		Values: r.flags.values, ValuesFile: r.flags.valuesFile,
		SecretsFile: r.flags.secretsFile, SecretEnv: r.flags.secretEnv, LookupEnv: os.LookupEnv,
	}); err != nil {
		return err
	}
	if err = r.load(); err != nil {
		return err
	}
	if err = r.startBrowser(ctx); err != nil {
		return err
	}
	return r.openFolders()
}

// load compiles and checks all files, and reports what is wrong with any of them
// at once.
func (r *fileRun) load() error {
	libraries := map[string]*localflow.Library{}
	seen := map[string]bool{}
	var problems []error
	for _, file := range r.flags.files {
		absolute, err := filepath.Abs(file)
		if err != nil {
			return err
		}
		if seen[absolute] {
			problems = append(problems, fmt.Errorf("%s is given twice", file))
			continue
		}
		seen[absolute] = true
		test, err := r.loadOne(libraries, file)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		for _, warning := range test.Warnings {
			if !seen[warning] {
				seen[warning] = true
				fmt.Fprintln(os.Stderr, warning)
			}
		}
		r.tests = append(r.tests, test)
	}
	return errors.Join(problems...)
}

func (r *fileRun) loadOne(libraries map[string]*localflow.Library, file string) (localflow.Test, error) {
	// The message about a path that is wrong names the file, not its folder.
	if _, err := os.Stat(file); err != nil {
		return localflow.Test{}, err
	}
	root := r.flags.root
	if root == "" {
		root = filepath.Dir(file)
	}
	library := libraries[root]
	if library == nil {
		opened, err := localflow.OpenLibrary(root)
		if err != nil {
			return localflow.Test{}, err
		}
		library, libraries[root] = opened, opened
	}
	test, err := library.Load(file)
	if err != nil {
		return test, err
	}
	if err = test.CheckValues(r.values.Names()); err != nil {
		return test, err
	}
	if r.flags.video {
		err = test.RecordVideos()
	}
	return test, err
}

func (r *fileRun) startBrowser(ctx context.Context) error {
	for _, test := range r.tests {
		if !test.UsesBrowser {
			continue
		}
		host, err := r.browser.start(ctx)
		if err != nil {
			return fmt.Errorf("%s has a browser step, and %w", test.File, err)
		}
		r.host = host
		if r.verbose {
			fmt.Fprintf(os.Stderr, "Browser: Chromium %s\n", host.Version())
		}
		return nil
	}
	return nil
}

func (r *fileRun) openFolders() error {
	if r.flags.artifacts == "" {
		return nil
	}
	owner := map[string]string{}
	for _, test := range r.tests {
		// Not every disk tells upper and lower case apart.
		key := strings.ToLower(test.Path)
		if other, taken := owner[key]; taken {
			return fmt.Errorf("%s and %s would share the folder %s: pass --root, a folder that holds both",
				other, test.File, filepath.Join(r.flags.artifacts, filepath.FromSlash(test.Path)))
		}
		owner[key] = test.File
	}
	for _, test := range r.tests {
		folder, err := localflow.OpenFolder(r.flags.artifacts, test.Path)
		if err != nil {
			return fmt.Errorf("--artifacts: %w", err)
		}
		r.folders = append(r.folders, folder)
	}
	return nil
}

func (r *fileRun) close() {
	for _, folder := range r.folders {
		_ = folder.Close()
	}
}

func (r *fileRun) runAll(ctx context.Context) []FlowRunResult {
	results := make([]FlowRunResult, len(r.tests))
	slots := make(chan struct{}, r.parallel)
	var running sync.WaitGroup
	for i := range r.tests {
		slots <- struct{}{} // so that the files start in their order
		running.Go(func() {
			defer func() { <-slots }()
			results[i] = r.runOne(ctx, i)
		})
	}
	running.Wait()
	return results
}

func (r *fileRun) runOne(ctx context.Context, index int) FlowRunResult {
	test := &r.tests[index]
	named := func(result FlowRunResult) FlowRunResult {
		result.File, result.Name = test.File, test.Name
		return result
	}
	left := time.Until(r.deadline)
	switch {
	case ctx.Err() != nil:
		return named(errorResult(test.ID, "", exitCancelled, "cancelled before it started"))
	case left <= 0:
		return named(errorResult(test.ID, "", exitTimeout,
			fmt.Sprintf("--poll-timeout %s was over before it started", r.limit)))
	}
	executionID := uuid.Must(uuid.NewV7()).String()
	definition, err := test.Flow(r.values.Names())
	if err != nil {
		return named(errorResult(test.ID, executionID, exitError, err.Error()))
	}
	progressf(string(r.format), "Running %s...\n", test.File)

	failures := &failuresInTime{deadline: r.deadline}
	options := []runner.Option{
		runner.WithObserver(failures),
		runner.WithReferencedFlows(test.Functions),
		runner.WithDynamicVars(dynamicvars.New(executionID)),
		runner.WithSecretInputKeys(r.values.Secrets),
		runner.WithContext(ctx),
		runner.WithTimeLimit(left, fileCleanupGrace),
		runner.WithResponseBudget(node.NewResponseBudget(fileResponseBudget)),
		runner.WithBrowsers(r.host),
	}
	if r.folders != nil {
		options = append(options, runner.WithBrowserVideos(r.folders[index]))
	}
	execution, runErr := runner.Run(*definition, maps.Clone(r.values.Inputs), options...)
	result := buildRunResultFromJob(test.ID, executionID, jobResult(execution, runErr))
	if code := r.exitCode(ctx, result, execution, failures); code != result.ExitCode {
		result.ExitCode, result.Status = code, statusForExit(code)
		result.ErrorMessage = new(r.stoppedMessage(code, result.ErrorMessage))
	}
	if r.folders != nil {
		saveArtifacts(r.folders[index], execution, &result)
	}
	return named(result)
}

// jobResult gives a run without a Job the shape of one, so that both report alike.
func jobResult(execution *spi.FlowExecutionResult, runErr error) jobrunner.Result {
	if runErr == nil {
		return jobrunner.Result{Status: statusCompleted, Execution: execution}
	}
	message := runErr.Error()
	if execution != nil && execution.ErrorMsg != nil && *execution.ErrorMsg != "" {
		message = *execution.ErrorMsg
	}
	return jobrunner.Result{Status: statusFailed, Execution: execution, ErrorMessage: &message}
}

func (r *fileRun) exitCode(
	ctx context.Context, result FlowRunResult, execution *spi.FlowExecutionResult, failures *failuresInTime,
) int {
	switch {
	case result.Success:
		return exitSuccess
	case ctx.Err() != nil:
		return exitCancelled
	case !time.Now().Before(r.deadline) && !failures.any():
		return exitTimeout
	case execution == nil || (execution.ErrorCode != nil && *execution.ErrorCode == flowValidationFailed):
		return exitError
	default:
		return exitFlowFailed
	}
}

func (r *fileRun) stoppedMessage(code int, engine *string) string {
	said := ""
	if engine != nil {
		said = *engine
	}
	switch code {
	case exitCancelled:
		return statusCancelled
	case exitTimeout:
		return fmt.Sprintf("--poll-timeout %s is over: %s", r.limit, said)
	default:
		return said
	}
}

// saveArtifacts writes the masked result and its pictures. A disk that is full
// does not change what the test found.
func saveArtifacts(folder *localflow.Folder, execution *spi.FlowExecutionResult, result *FlowRunResult) {
	payload, err := resultPayload(execution, result.ErrorMessage)
	if err == nil {
		result.notes = localflow.LeftOut(payload)
		err = folder.SaveResult(payload)
	}
	if err != nil {
		result.notes = append(result.notes, "an artifact was not saved: "+err.Error())
	}
	result.Artifacts = folder.Paths()
}

// resultPayload is the result of the engine as JSON. Marshalling it is what masks
// the secrets.
func resultPayload(execution *spi.FlowExecutionResult, message *string) (map[string]any, error) {
	if execution == nil {
		return map[string]any{"success": false, "error_message": message, "execution_results": map[string]any{}}, nil
	}
	encoded, err := json.Marshal(execution)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var payload map[string]any
	return payload, decoder.Decode(&payload)
}

// failuresInTime remembers whether a step failed before the time was over. A step
// that the limit cut ends after it.
type failuresInTime struct {
	engine.NoopObserver

	deadline time.Time
	mu       sync.Mutex
	failed   bool
}

func (f *failuresInTime) NodeFinished(event engine.NodeFinishedEvent) {
	if event.Result == nil || event.Result.GetError() == nil || !time.Now().Before(f.deadline) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed = true
}

func (f *failuresInTime) any() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed
}
