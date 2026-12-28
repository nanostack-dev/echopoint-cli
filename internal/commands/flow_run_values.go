package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"echopoint-cli/internal/localflow"
)

const environmentFlag = "environment"

// localRunFlags are the flags of `flow run` for a run whose values and results are
// on this computer: one of a file, or an unrecorded one of a stored flow.
type localRunFlags struct {
	files       []string
	root        string
	values      []string
	valuesFile  string
	secretsFile string
	secretEnv   []string
	artifacts   string
	video       bool
	record      bool
	noRecord    bool
}

func (f *localRunFlags) bind(cmd *cobra.Command) {
	addFilesFlag(cmd, &f.files, "Flow file to run on this machine, without an account (repeatable)", "yaml", "yml")
	cmd.Flags().StringVar(&f.root, "root", "",
		"With -f, the folder that holds the functions the file calls (default: the folder of the file)")
	cmd.Flags().StringArrayVar(&f.values, "value", nil,
		"Use this value instead of the one of the environment, as name=value, always text (repeatable). "+
			"The run is not recorded")
	cmd.Flags().StringArrayVar(&f.secretEnv, "secret-env", nil,
		"Like --value for a secret, which it reads from an environment variable, as name=ENV_VAR (repeatable)")
	cmd.Flags().StringVar(&f.valuesFile, "values-file", "",
		"Like --value for a YAML or JSON map of values; each value keeps its type")
	cmd.Flags().StringVar(&f.secretsFile, "secrets-file", "",
		"Like --values-file for secrets; every output shows *** in their place")
	cmd.Flags().BoolVar(&f.noRecord, "no-record", false,
		"Run a stored flow without storing the run in EchoPoint. A replaced value implies it")
	cmd.Flags().BoolVar(&f.record, "record", false,
		"Record the run of a stored flow, and stop when a replaced value prevents that")
	cmd.Flags().StringVar(&f.artifacts, "artifacts", "",
		"With -f or an unrecorded run, the folder for the result, the pictures, the downloads and the videos of each flow")
	cmd.Flags().BoolVar(&f.video, "video", false,
		"With --artifacts, record each browser step. A video shows everything that the page shows, secrets too")
	_ = cmd.MarkFlagDirname("root")
	_ = cmd.MarkFlagDirname("artifacts")
	_ = cmd.MarkFlagFilename("values-file", "yaml", "yml", "json")
	_ = cmd.MarkFlagFilename("secrets-file", "yaml", "yml", "json")
}

// refuseMixedModes keeps the flags of a run of files and of a run of stored flows
// apart. A flag that does nothing would hide a mistake.
func refuseMixedModes(cmd *cobra.Command, args []string) error {
	if !cmd.Flags().Changed("file") {
		if cmd.Flags().Changed("root") {
			return fmt.Errorf("--root only applies with -f, which runs a flow file")
		}
		return nil
	}
	for _, arg := range args {
		if _, err := resolveFlowID(arg); err != nil {
			return fmt.Errorf("%q is not a flag: repeat -f for each file", arg)
		}
		return fmt.Errorf("flow ids cannot be combined with -f; use one or the other")
	}
	for _, name := range []string{
		"tag", "match-mode", "ignore-modules", "max-flows", environmentFlag, "idempotency-key", "record", "no-record",
	} {
		if !cmd.Flags().Changed(name) {
			continue
		}
		hint := ""
		if name == environmentFlag {
			hint = ". For the values of an environment run the stored flow: " +
				"echopoint flow run <flow-id> -e dev --no-record"
		}
		return fmt.Errorf(
			"--%s only applies to stored flows; a run of -f does not use Echopoint and is never recorded%s",
			name,
			hint,
		)
	}
	return nil
}

// read finds the values of this computer.
func (f *localRunFlags) read() (localflow.Values, error) {
	// Without a working directory there is no local file to find.
	folder, _ := os.Getwd()
	values, err := localflow.ReadValues(localflow.ValueSources{
		Values: f.values, SecretEnv: f.secretEnv, Environ: os.Environ(),
		ValuesFile: f.valuesFile, SecretsFile: f.secretsFile, Folder: folder, LookupEnv: os.LookupEnv,
	})
	for _, warning := range values.Warnings {
		fmt.Fprintln(os.Stderr, "Warning: "+warning)
	}
	return values, err
}

func (f *localRunFlags) checkVideo() error {
	if f.video && f.artifacts == "" {
		return fmt.Errorf("--video needs --artifacts, the folder for the videos")
	}
	return nil
}

// sayValue tells where the value of a name comes from, and never the value.
func sayValue(out io.Writer, values localflow.Values, name string) {
	fmt.Fprintf(out, "%s: from %s\n", name, values.Source(name))
}

// withSources lists names with where each one comes from.
func withSources(values localflow.Values, names []string) string {
	listed := make([]string, 0, len(names))
	for _, name := range names {
		listed = append(listed, fmt.Sprintf("%q (from %s)", name, values.Source(name)))
	}
	return strings.Join(listed, ", ")
}

// unreadNames is withSources for names that nothing reads, with what to write instead.
func unreadNames(values localflow.Values, names []string) string {
	return withSources(values, names) + localflow.UnreadHint(names)
}

// both lists the names of left that right has too.
func both(left, right []string) []string {
	var found []string
	for _, name := range left {
		if slices.Contains(right, name) {
			found = append(found, name)
		}
	}
	return found
}

// endOnSignal ends the context on Ctrl-C and SIGTERM, so that a run ends in order.
// A second Ctrl-C ends the process at once.
func endOnSignal(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

// stop makes the result one of a run that ended early, and keeps its steps.
func (r *FlowRunResult) stop(code int, message string) {
	r.ExitCode, r.Status, r.ErrorMessage = code, statusForExit(code), &message
}

// stoppedMessage says why a run ended with code. engine is what the engine said.
func stoppedMessage(code int, limit time.Duration, engine *string) string {
	said := ""
	if engine != nil {
		said = *engine
	}
	switch code {
	case exitCancelled:
		return statusCancelled
	case exitTimeout:
		return fmt.Sprintf("--poll-timeout %s is over: %s", limit, said)
	default:
		return said
	}
}
