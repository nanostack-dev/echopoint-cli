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

	"echopoint-cli/internal/api"
	"echopoint-cli/internal/output"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

const flowPluralAlias = "flows"

func newFlowCmd(state *AppState) *cobra.Command {
	cmd := &cobra.Command{
		Use:     flowCommandName,
		Aliases: []string{flowPluralAlias},
		Short:   "Create, edit and run flows",
		Long: `Create, edit and run flows.

A <flow-id> is the flow's id, which 'echopoint flow list' shows and Tab completes.

Write a flow as *.flow.yaml. flow create -f and flow update -f compile that file
and send the JSON the API stores. flow compile --check lints it; it reads the
API only for a flow that uses an integration. Pass --json only when the file is
already that JSON.

A flow runs on Cloud (EchoPoint runs it), on a Self-hosted runner (a long-lived
runner you operate), or on an Ephemeral runner (a short-lived runner the caller
operates). Two commands start one:
  flow run      this CLI is the Ephemeral runner; it waits and exits with the result
  flow launch   EchoPoint runs it on Cloud or a Self-hosted runner; it returns at once`,
	}

	cmd.AddCommand(
		newFlowListCmd(state),
		newFlowViewCmd(state),
		newFlowCreateCmd(state),
		newFlowCompileCmd(state),
		newFlowUpdateCmd(state),
		newFlowDeleteCmd(state),
		newFlowHistoryCmd(state),
		newFlowRunCmd(state),
		newFlowLaunchCmd(state),
		newFlowExecutionCmd(state),
		newFlowPreviewTestsCmd(state),
		newFlowTagCmd(state),
		newFlowRoleCmd(state),
		newFlowMoveCmd(state),
		newFlowFolderCmd(state),
		newFlowNodeCmd(state),
		newFlowEdgeCmd(state),
		newFlowEnvCmd(state),
		newFlowValidateCmd(state),
	)
	completeFlowPlaceholders(state, cmd)

	return cmd
}

// completeFlowPlaceholders gives every command whose first argument is a <flow-id>
// the completion of flows, so a command added with that placeholder gets it.
func completeFlowPlaceholders(state *AppState, cmd *cobra.Command) {
	for _, child := range cmd.Commands() {
		completeFlowPlaceholders(state, child)
	}
	if cmd.ValidArgsFunction != nil {
		return
	}
	if words := strings.Fields(cmd.Use); len(words) > 1 && words[1] == "<flow-id>" {
		cmd.ValidArgsFunction = completeFlowArgs(state, 1)
	}
}

func newFlowLaunchCmd(state *AppState) *cobra.Command {
	var runnerType string
	var environmentKey string
	var rawInputs []string
	var jsonInputs []string
	var waitSeconds int

	cmd := &cobra.Command{
		Use:   "launch <flow-id>",
		Short: "Ask EchoPoint to run a flow on Cloud or a Self-hosted runner, without waiting",
		Long: `Ask EchoPoint to run a flow, print the execution id, and return without waiting.

The flow runs on Cloud by default, or on a Self-hosted runner with --runner
self_hosted. Pass --wait <seconds> (1-45) to send Prefer: wait=<N> (RFC 7240):
when the run finishes within the window, the API returns 200 OK with the
terminal status and redacted output-node values; otherwise it returns 202
Accepted so you can follow it with 'echopoint flow execution view'.

Pass --input key=value (or --input-json key=<json>) for a function flow's
declared input parameters.

To run the flow from this CLI as an Ephemeral runner and wait for the result,
use 'echopoint flow run'.`,
		Example: `  echopoint flow launch <flow-id>
  echopoint flow launch <flow-id> --runner self_hosted -e prd
  echopoint flow launch <flow-id> --input email=alice@example.com --wait 30 -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}
			if waitSeconds < 0 || waitSeconds > maxLaunchWaitSeconds {
				return fmt.Errorf("--wait must be between 0 and %d seconds", maxLaunchWaitSeconds)
			}

			flowID, err := resolveFlowID(args[0])
			if err != nil {
				return err
			}

			inputs, err := parseLaunchInputs(rawInputs, jsonInputs)
			if err != nil {
				return err
			}
			requestBody, err := launchFlowRequestBody(runnerType, environmentKey, inputs)
			if err != nil {
				return err
			}

			var params *api.LaunchFlowParams
			if waitSeconds > 0 {
				prefer := fmt.Sprintf("wait=%d", waitSeconds)
				params = &api.LaunchFlowParams{Prefer: &prefer}
			}

			resp, err := state.Client.API().LaunchFlowWithBodyWithResponse(
				context.Background(),
				flowID,
				params,
				"application/json",
				strings.NewReader(string(requestBody)),
			)
			if err != nil {
				return err
			}

			switch {
			case resp.JSON200 != nil:
				return printCompletedLaunch(cmd, state, resp.JSON200)
			case resp.JSON202 != nil:
				return printAcceptedLaunch(cmd, state, resp.JSON202)
			default:
				return formatAPIError(resp.HTTPResponse, resp.Body)
			}
		},
	}

	cmd.Flags().StringVar(&runnerType, "runner", defaultRunnerType, "Where EchoPoint runs it: cloud or self_hosted")
	cmd.Flags().StringVarP(&environmentKey, "environment", "e", "",
		"Environment to overlay before flow variables (e.g. dev)")
	cmd.Flags().StringArrayVar(&rawInputs, "input", nil,
		"String input for a function flow in key=value format (repeatable)")
	cmd.Flags().StringArrayVar(&jsonInputs, "input-json", nil,
		"JSON-typed input for a function flow in key=<json> format (repeatable)")
	cmd.Flags().IntVar(&waitSeconds, "wait", 0,
		"Wait up to N seconds (1-45) via RFC 7240 Prefer: wait=N for synchronous completion")
	_ = cmd.RegisterFlagCompletionFunc("runner", staticCompletion(string(api.Cloud), string(api.SelfHosted)))
	registerEnvironmentFlagCompletion(state, cmd)
	return cmd
}

const maxLaunchWaitSeconds = 45

func printAcceptedLaunch(cmd *cobra.Command, state *AppState, accepted *api.LaunchFlowAcceptedResponse) error {
	if printed, err := printStructured(cmd.OutOrStdout(), state.OutputFormat, accepted); printed {
		return err
	}
	printLaunchedExecution(cmd.OutOrStdout(), accepted.Execution)
	return nil
}

func printLaunchedExecution(w io.Writer, execution api.FlowExecution) {
	fmt.Fprintf(w, "Execution ID: %s\n", execution.Id)
	fmt.Fprintf(w, "Status: %s\n", execution.Status)
	if execution.RunnerType != nil {
		fmt.Fprintf(w, "Runner Type: %s\n", *execution.RunnerType)
	}
	printExecutionReason(w, execution)
}

func printCompletedLaunch(cmd *cobra.Command, state *AppState, completed *api.LaunchFlowCompletedResponse) error {
	if printed, err := printStructured(cmd.OutOrStdout(), state.OutputFormat, completed); printed {
		return err
	}
	printLaunchedExecution(cmd.OutOrStdout(), completed.Execution)
	if completed.Outputs != nil && len(*completed.Outputs) > 0 {
		keys := make([]string, 0, len(*completed.Outputs))
		for key := range *completed.Outputs {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		fmt.Fprintln(cmd.OutOrStdout(), "Outputs:")
		for _, key := range keys {
			val := (*completed.Outputs)[key]
			switch typed := val.(type) {
			case string:
				fmt.Fprintf(cmd.OutOrStdout(), "  %s: %s\n", key, typed)
			default:
				encoded, err := json.Marshal(typed)
				if err != nil {
					fmt.Fprintf(cmd.OutOrStdout(), "  %s: %v\n", key, typed)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "  %s: %s\n", key, string(encoded))
				}
			}
		}
	}
	return nil
}

func parseLaunchInputs(rawInputs, jsonInputs []string) (map[string]any, error) {
	if len(rawInputs) == 0 && len(jsonInputs) == 0 {
		return nil, nil
	}
	inputs := make(map[string]any, len(rawInputs)+len(jsonInputs))
	for _, entry := range rawInputs {
		key, value, ok := strings.Cut(entry, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, fmt.Errorf("invalid --input %q: expected key=value", entry)
		}
		inputs[key] = value
	}
	for _, entry := range jsonInputs {
		key, rawVal, ok := strings.Cut(entry, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, fmt.Errorf("invalid --input-json %q: expected key=<json>", entry)
		}
		var decoded any
		if err := json.Unmarshal([]byte(rawVal), &decoded); err != nil {
			return nil, fmt.Errorf("invalid JSON for --input-json %q: %w", key, err)
		}
		inputs[key] = decoded
	}
	return inputs, nil
}

func staticCompletion(values ...string) completionFunc {
	return func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		candidates := make([]completionCandidate, 0, len(values))
		for _, value := range values {
			candidates = append(candidates, completionCandidate{value: value})
		}
		return formatCompletions(candidates, toComplete), cobra.ShellCompDirectiveNoFileComp
	}
}

func newFlowExecutionCmd(state *AppState) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "execution",
		Short: "Inspect the executions of a flow",
	}

	cmd.AddCommand(
		newFlowExecutionViewCmd(state),
		newFlowExecutionListCmd(state),
		newFlowExecutionTestsCmd(state),
	)

	return cmd
}

func newFlowExecutionViewCmd(state *AppState) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "view <flow-id> <execution-id>",
		Aliases: []string{getVerb},
		Short:   "Show one execution of a flow",
		Example: `  echopoint flow execution view <flow-id> <execution-id>
  echopoint flow execution view <flow-id> <execution-id> -o json`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}

			flowID, err := resolveFlowID(args[0])
			if err != nil {
				return err
			}
			executionID, err := parseExecutionID(args[1])
			if err != nil {
				return err
			}

			resp, err := state.Client.API().GetExecutionWithResponse(context.Background(), flowID, executionID, nil)
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return formatAPIError(resp.HTTPResponse, resp.Body)
			}

			if printed, err := printStructured(os.Stdout, state.OutputFormat, resp.JSON200); printed {
				return err
			}
			return printExecutionSummary(*resp.JSON200)
		},
	}

	cmd.ValidArgsFunction = completeExecutionArgs(state)
	return cmd
}

func newFlowExecutionListCmd(state *AppState) *cobra.Command {
	var pages pageFlags

	cmd := &cobra.Command{
		Use:   "list <flow-id>",
		Short: "List the executions of a flow, newest first",
		Long: `List the executions of a flow, newest first.

A page ends with the cursor that continues the listing: -o json carries it as
next_cursor, and the table says how to pass it with --cursor. --all follows it to
the last execution.`,
		Example: `  echopoint flow execution list <flow-id>
  echopoint flow execution list <flow-id> --limit 100
  echopoint flow execution list <flow-id> --cursor <next_cursor> -o json
  echopoint flow execution list <flow-id> --all -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}
			if err := pages.validate(); err != nil {
				return err
			}

			flowID, err := resolveFlowID(args[0])
			if err != nil {
				return err
			}

			page, err := fetchSearch(cmd.Context(), cmd, &pages, searchFlowExecutions(state, flowID))
			if err != nil {
				return err
			}
			return printSearchPage(cmd, state, page, func(w io.Writer) error {
				rows := make([][]string, 0, len(page.Items))
				for _, execution := range page.Items {
					rows = append(rows, []string{
						execution.Id.String(),
						string(execution.Status),
						string(execution.RunnerType),
						formatWhen(execution.StartedAt),
					})
				}
				fmt.Fprintf(w, "Total: %d\n", page.Total)
				return output.PrintTableTo(w, []string{"Execution ID", "Status", "Runner", columnStarted}, rows)
			})
		},
	}

	pages.bind(cmd, defaultListLimit)
	return cmd
}

// searchFlowExecutions reads one page of the executions of a flow, newest first.
func searchFlowExecutions(
	state *AppState, flowID uuid.UUID,
) pageFetcher[api.FlowExecutionActivity] {
	return func(ctx context.Context, pagination *api.PaginationRequest) (searchPage[api.FlowExecutionActivity], error) {
		resp, err := state.Client.API().SearchExecutionsWithResponse(ctx, nil, api.ExecutionSearchRequest{
			Filter:     &api.ExecutionSearchFilter{FlowIds: []uuid.UUID{flowID}},
			Pagination: pagination,
		})
		if err != nil {
			return searchPage[api.FlowExecutionActivity]{}, err
		}
		if resp.JSON200 == nil {
			return searchPage[api.FlowExecutionActivity]{}, formatAPIError(resp.HTTPResponse, resp.Body)
		}
		return newSearchPage(resp.JSON200.Items, resp.JSON200.Total, resp.JSON200.NextCursor), nil
	}
}

func parseExecutionID(arg string) (uuid.UUID, error) {
	id, err := uuid.Parse(arg)
	if err != nil {
		return uuid.Nil, fmt.Errorf("invalid execution id %q: %w", arg, err)
	}
	return id, nil
}

// defaultRunnerType is the runner backend used when none is specified.
const defaultRunnerType = string(api.Cloud)

func launchFlowRequestBody(runnerType, environmentKey string, inputs map[string]any) ([]byte, error) {
	normalized := strings.TrimSpace(strings.ToLower(runnerType))
	if normalized == "" {
		normalized = defaultRunnerType
	}
	if normalized != string(api.Cloud) && normalized != string(api.SelfHosted) && normalized != string(api.Ephemeral) {
		return nil, fmt.Errorf("invalid runner type %q", runnerType)
	}

	payload := api.LaunchFlowRequest{RunnerType: new(api.RunnerType(normalized))}
	if normalized == string(api.Ephemeral) {
		payload.AcceptsAutomation = acceptsAutomation(true)
	}
	if env := strings.TrimSpace(environmentKey); env != "" {
		payload.EnvironmentKey = &env
	}
	if len(inputs) > 0 {
		payload.Inputs = &inputs
	}
	return json.Marshal(payload)
}

func runnerTypeDisplay(runnerType *api.RunnerType) string {
	if runnerType == nil {
		return defaultRunnerType
	}
	return string(*runnerType)
}

func printExecutionSummary(execution api.FlowExecution) error {
	fmt.Fprintf(os.Stdout, "Execution ID: %s\n", execution.Id)
	fmt.Fprintf(os.Stdout, "Flow ID: %s\n", execution.FlowId)
	fmt.Fprintf(os.Stdout, "Status: %s\n", execution.Status)
	fmt.Fprintf(os.Stdout, "Runner Type: %s\n", runnerTypeDisplay(execution.RunnerType))
	if execution.EnvironmentKey != nil {
		fmt.Fprintf(os.Stdout, "Environment: %s\n", *execution.EnvironmentKey)
	}
	fmt.Fprintf(os.Stdout, "Started: %s\n", formatWhen(execution.StartedAt))
	if execution.CompletedAt != nil {
		fmt.Fprintf(os.Stdout, "Completed: %s\n", execution.CompletedAt.Format(time.RFC3339))
	}
	printExecutionReason(os.Stdout, execution)
	return nil
}

// printExecutionReason prints why a run waits or failed, when the API says so.
func printExecutionReason(w io.Writer, execution api.FlowExecution) {
	if reason := waitingReasonText(execution.WaitingReason); reason != "" {
		fmt.Fprintf(w, "Waiting: %s\n", reason)
	}
	if execution.ErrorMessage != nil {
		fmt.Fprintf(w, "Error: %s\n", *execution.ErrorMessage)
	}
}

// defaultRunnerLabel is the label of a runner that declares none, and the one a
// flow without runner labels needs.
const defaultRunnerLabel = "default"

// waitingReasonText names no time limit: the API fails such a run after 15 minutes
// or 12 hours, depending on whether a runner could claim it earlier. A code this CLI
// does not know is shown as it is.
func waitingReasonText(reason *api.ExecutionWaitingReason) string {
	if reason == nil {
		return ""
	}
	if reason.Code != api.ExecutionWaitingReasonCodeNoRunnerOnline {
		return string(reason.Code)
	}
	labels := strings.Join(reason.RunnerLabels, ", ")
	switch {
	case labels == "":
		return "no online self-hosted runner can take this run"
	case labels == defaultRunnerLabel:
		return "no online self-hosted runner has the label this run needs: default (a runner started without labels has it)"
	case len(reason.RunnerLabels) == 1:
		return "no online self-hosted runner has the label this run needs: " + labels
	default:
		return "no online self-hosted runner has all the labels this run needs: " + labels
	}
}

// Column headers shared by more than one table renderer.
const (
	columnID   = "ID"
	columnName = "Name"
	columnKey  = "Key"

	columnStarted = "Started"
)

// flowListColumns are the columns `flow list` renders.
var flowListColumns = []string{"NAME", "ID", "ROLE", "UPDATED"}

func flowListRow(name string, id uuid.UUID, role api.FlowRole, updatedAt time.Time) []string {
	return []string{name, id.String(), string(role), formatWhen(updatedAt)}
}

func newFlowListCmd(state *AppState) *cobra.Command {
	var pages pageFlags
	var folderRef, role string
	var uncategorized bool

	cmd := &cobra.Command{
		Use:   listVerb,
		Short: "List flows",
		Long: `List flows, newest first.

The ID column is what a <flow-id> argument takes.

With --folder or --uncategorized the listing is scoped to one branch of the flow
folder tree; --folder includes the folder's descendants. --role keeps the tests, the
functions or the automations.

A page ends with the cursor that continues the listing: -o json carries it as
next_cursor, and the table says how to pass it with --cursor. --all follows it to
the last flow. --offset still skips results by count, but a cursor is the way to
continue a listing: it stays correct while flows are created.`,
		Example: `  echopoint flow list
  echopoint flow list --folder "Anchor/Identity" -o json
  echopoint flow list --uncategorized
  echopoint flow list --role automation
  echopoint flow list --limit 50 --cursor <next_cursor> -o json
  echopoint flow list --all -o json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}
			if err := pages.validate(); err != nil {
				return err
			}
			if folderRef != "" && uncategorized {
				return fmt.Errorf("--folder cannot be combined with --uncategorized")
			}

			request := api.FlowSearchRequest{}
			if cmd.Flags().Changed("role") {
				parsed, err := parseFlowRole(role)
				if err != nil {
					return err
				}
				request.Role = &parsed
			}
			if uncategorized {
				request.Uncategorized = &uncategorized
			} else if folderRef != "" {
				idx, err := loadFolderIndex(cmd.Context(), state)
				if err != nil {
					return err
				}
				folderID, err := idx.resolve(folderRef)
				if err != nil {
					return err
				}
				request.FolderId = &folderID
			}

			page, err := fetchSearch(cmd.Context(), cmd, &pages, searchFlows(state, request))
			if err != nil {
				return err
			}
			return printSearchPage(cmd, state, page, func(w io.Writer) error {
				rows := make([][]string, 0, len(page.Items))
				for _, flow := range page.Items {
					rows = append(rows, flowListRow(flow.Name, flow.Id, flow.Role, flow.UpdatedAt))
				}
				fmt.Fprintf(w, "Total: %d\n", page.Total)
				return output.PrintTableTo(w, flowListColumns, rows)
			})
		},
	}

	pages.bind(cmd, defaultListLimit)
	cmd.Flags().StringVar(&folderRef, "folder", "", "Only list flows in this folder and its descendants (id or path)")
	cmd.Flags().BoolVar(&uncategorized, "uncategorized", false, "Only list flows that are in no folder")
	cmd.Flags().StringVar(&role, "role", "", "Only list flows with this role: test, function or automation")
	_ = cmd.RegisterFlagCompletionFunc("role", completeFlowRole())
	cmd.ValidArgsFunction = cobra.NoFileCompletions
	registerFolderFlagCompletion(state, cmd, "folder")

	return cmd
}

// searchFlows reads one page of the flows the request selects; the request's own
// pagination is replaced by the page asked for.
func searchFlows(state *AppState, request api.FlowSearchRequest) pageFetcher[api.FlowSearchItem] {
	return func(ctx context.Context, pagination *api.PaginationRequest) (searchPage[api.FlowSearchItem], error) {
		request.Pagination = pagination
		resp, err := state.Client.API().SearchFlowsWithResponse(ctx, nil, request)
		if err != nil {
			return searchPage[api.FlowSearchItem]{}, err
		}
		if resp.JSON200 == nil {
			return searchPage[api.FlowSearchItem]{}, formatAPIError(resp.HTTPResponse, resp.Body)
		}
		return newSearchPage(resp.JSON200.Items, resp.JSON200.Total, resp.JSON200.NextCursor), nil
	}
}

func newFlowViewCmd(state *AppState) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "view <flow-id>",
		Aliases: []string{getVerb, showVerb},
		Short:   "Show a flow: a summary, or with -o json or yaml the whole flow",
		Long: `Show a flow: its name, id, role,
version, dates, and how many nodes and edges it has. With -o json or -o yaml it
shows the whole flow, definition included.`,
		Example: `  echopoint flow view <flow-id>
  echopoint flow view <flow-id> -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}

			id, err := resolveFlowID(args[0])
			if err != nil {
				return err
			}

			resp, err := state.Client.API().GetFlowWithResponse(cmd.Context(), id, nil)
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return formatAPIError(resp.HTTPResponse, resp.Body)
			}

			if printed, err := printStructured(cmd.OutOrStdout(), state.OutputFormat, resp.JSON200); printed {
				return err
			}
			printFlowSummary(cmd.OutOrStdout(), *resp.JSON200)
			return nil
		},
	}

	return cmd
}

func printFlowSummary(w io.Writer, flow api.Flow) {
	fmt.Fprintf(w, "\nName: %s\n", flow.Name)
	fmt.Fprintf(w, "ID: %s\n", flow.Id)
	if flow.Description != nil {
		fmt.Fprintf(w, "Description: %s\n", *flow.Description)
	}
	fmt.Fprintf(w, "Role: %s\n", flow.Role)
	fmt.Fprintf(w, "Version: %s\n", flow.Version)
	fmt.Fprintf(w, "Created: %s\n", flow.CreatedAt)
	fmt.Fprintf(w, "Updated: %s\n", flow.UpdatedAt)

	fmt.Fprintf(w, "\nStructure:\n")
	fmt.Fprintf(w, "  Nodes: %d\n", len(flow.FlowDefinition.Nodes))
	fmt.Fprintf(w, "  Edges: %d\n", len(flow.FlowDefinition.Edges))
	fmt.Fprintln(w)
}

func newFlowCreateCmd(state *AppState) *cobra.Command {
	var file, name, root string
	var asJSON bool

	cmd := &cobra.Command{
		Use:   "create (--name <name> | -f <file>)",
		Short: "Create a flow: an empty one with --name, or one from a flow file with -f",
		Long: `Create a flow. Pass exactly one of:
  --name <name>   an empty flow, to build with 'echopoint flow node add'
  -f <file>       a flow file (*.flow.yaml). The CLI compiles it, runs the linter,
                  and sends the JSON the API stores. --root resolves module: references.
                  --json means the file is already a CreateFlowRequest and is sent unchanged.`,
		Example: `  echopoint flow create --name "Checkout"
  echopoint flow create -f flows/anchor/login.flow.yaml --root flows
  echopoint flow create -f flow.json --json`,
		Args: fileFlagArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}

			req, err := buildCreateFlowRequest(cmd, name, file, root, asJSON, catalogFiller(cmd, state))
			if err != nil {
				return err
			}

			resp, err := state.Client.API().CreateFlowWithResponse(cmd.Context(), nil, req)
			if err != nil {
				return fmt.Errorf("request failed: %w", err)
			}

			if state.Debug {
				fmt.Fprintf(os.Stderr, "[DEBUG] Response Status: %d\n", resp.StatusCode())
				fmt.Fprintf(os.Stderr, "[DEBUG] Response Body: %s\n", string(resp.Body))
			}

			if resp.JSON201 == nil {
				return formatAPIError(resp.HTTPResponse, resp.Body)
			}
			return printSavedFlow(cmd, state, resp.JSON201)
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Name of the empty flow to create")
	addFileFlag(
		cmd,
		&file,
		"Flow file (*.flow.yaml). With --json, a CreateFlowRequest JSON file",
		"yaml",
		"yml",
		"json",
	)
	cmd.Flags().StringVar(&root, "root", "", "Library root used to resolve module: references")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Read -f as CreateFlowRequest JSON and send it unchanged")
	cmd.ValidArgsFunction = cobra.NoFileCompletions
	return quietOnError(cmd)
}

func printSavedFlow(cmd *cobra.Command, state *AppState, flow *api.Flow) error {
	if printed, err := printStructured(cmd.OutOrStdout(), state.OutputFormat, flow); printed {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "ID: %s\n", flow.Id)
	fmt.Fprintf(cmd.OutOrStdout(), "Name: %s\n", flow.Name)
	return nil
}

func buildCreateFlowRequest(
	cmd *cobra.Command,
	name, file, root string,
	asJSON bool,
	fill fillIntegrations,
) (api.CreateFlowRequest, error) {
	named, fromFile := cmd.Flags().Changed("name"), cmd.Flags().Changed("file")
	switch {
	case named && fromFile:
		return api.CreateFlowRequest{}, errors.New("pass either --name or -f, not both")
	case !named && !fromFile:
		return api.CreateFlowRequest{}, errors.New("pass --name for an empty flow, or -f for a flow file")
	case fromFile:
		return createRequestFromFile(cmd, file, root, asJSON, fill)
	}
	if asJSON || cmd.Flags().Changed("root") {
		return api.CreateFlowRequest{}, errors.New("pass --json and --root with -f")
	}
	if strings.TrimSpace(name) == "" {
		return api.CreateFlowRequest{}, errors.New("--name must not be empty")
	}
	return api.CreateFlowRequest{
		Name: name,
		FlowDefinition: api.FlowDefinition{
			Nodes: []api.FlowNode{},
			Edges: []api.FlowEdge{},
		},
	}, nil
}

func newFlowUpdateCmd(state *AppState) *cobra.Command {
	var file, name, description, root string
	var asJSON, leaveMonitors bool

	cmd := &cobra.Command{
		Use:   "update <flow-id> [-f <file>]",
		Short: "Update a flow from a flow file, or change its name and description with flags",
		Long: `Update a flow. Pass exactly one of:
  -f <file>                    a flow file (*.flow.yaml). The CLI compiles it and sends the JSON.
                               A folder in the file is ignored: flow update does not move the flow.
                               --json means the file is already an UpdateFlowRequest.
  --name and --description     the fields to change; the others stay

A file whose role makes a test something else is refused while monitors run the
test, and the error names them. Add --confirm-leave-monitors to save it: the
monitors stop running the flow.`,
		Example: `  echopoint flow update <flow-id> -f flows/anchor/login.flow.yaml --root flows
  echopoint flow update <flow-id> -f flow.json --json
  echopoint flow update <flow-id> --name "Checkout smoke test"
  echopoint flow update <flow-id> --description "Runs after every deploy"`,
		Args: fileFlagArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}

			id, err := resolveFlowID(args[0])
			if err != nil {
				return err
			}

			req, err := buildUpdateFlowRequest(cmd, file, name, description, root, asJSON, catalogFiller(cmd, state))
			if err != nil {
				return err
			}

			if leaveMonitors && req.Role == nil {
				return errors.New("--" + confirmLeaveMonitorsFlag + " only applies with a -f file that has a role")
			}
			confirmLeaveMonitors(&req, leaveMonitors)
			resp, err := state.Client.API().UpdateFlowWithResponse(cmd.Context(), id, nil, req)
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return formatFlowUpdateError(resp.HTTPResponse, resp.Body)
			}
			return printSavedFlow(cmd, state, resp.JSON200)
		},
	}

	addFileFlag(
		cmd,
		&file,
		"Flow file (*.flow.yaml). With --json, an UpdateFlowRequest JSON file",
		"yaml",
		"yml",
		"json",
	)
	cmd.Flags().StringVar(&name, "name", "", "New name of the flow")
	cmd.Flags().StringVar(&description, "description", "", "New description of the flow")
	cmd.Flags().StringVar(&root, "root", "", "Library root used to resolve module: references")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Read -f as UpdateFlowRequest JSON and send it unchanged")
	addConfirmLeaveMonitorsFlag(cmd, &leaveMonitors)
	return quietOnError(cmd)
}

func buildUpdateFlowRequest(
	cmd *cobra.Command,
	file, name, description, root string,
	asJSON bool,
	fill fillIntegrations,
) (api.UpdateFlowRequest, error) {
	flags := cmd.Flags()
	fromFile := flags.Changed("file")
	flagged := flags.Changed("name") || flags.Changed("description")
	var req api.UpdateFlowRequest
	switch {
	case fromFile && flagged:
		return req, errors.New("pass either -f or --name and --description, not both")
	case !fromFile && !flagged:
		return req, errors.New("pass -f, or at least one of --name and --description")
	case fromFile:
		return updateRequestFromFile(cmd, file, root, asJSON, fill)
	}
	if asJSON || flags.Changed("root") {
		return req, errors.New("pass --json and --root with -f")
	}
	if flags.Changed("name") {
		if strings.TrimSpace(name) == "" {
			return req, errors.New("--name must not be empty")
		}
		req.Name = &name
	}
	if flags.Changed("description") {
		req.Description = &description
	}
	return req, nil
}

func newFlowDeleteCmd(state *AppState) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete <flow-id>",
		Short: "Delete a flow",
		Example: `  echopoint flow delete <flow-id>
  echopoint flow delete <flow-id> --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}

			id, err := resolveFlowID(args[0])
			if err != nil {
				return err
			}
			if err := confirmDestructive(cmd, state, "delete", "flow "+id.String()); err != nil {
				return err
			}

			resp, err := state.Client.API().DeleteFlowWithResponse(cmd.Context(), id, nil)
			if err != nil {
				return err
			}
			if resp.HTTPResponse.StatusCode != http.StatusNoContent {
				return formatAPIError(resp.HTTPResponse, resp.Body)
			}

			fmt.Fprintln(os.Stdout, "Flow deleted.")
			return nil
		},
	}

	return quietOnError(cmd)
}
