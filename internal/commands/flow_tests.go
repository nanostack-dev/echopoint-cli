package commands

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"echopoint-cli/internal/api"
	"echopoint-cli/internal/output"
)

// newFlowExecutionTestsCmd lists the tests that the Run tests steps of a run started.
func newFlowExecutionTestsCmd(state *AppState) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tests <flow-id> <execution-id>",
		Short: "List the tests that the Run tests steps of an execution started",
		Long: `List the tests that the Run tests steps of an execution started, with the status
and the execution of each one. For a test that such a step started, it also names
the execution that started it.`,
		Example: `  echopoint flow execution tests <flow-id> <execution-id>
  echopoint flow execution tests <flow-id> <execution-id> -o json`,
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: completeExecutionArgs(state),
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

			resp, err := state.Client.API().ListExecutionTestsWithResponse(cmd.Context(), flowID, executionID, nil)
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return formatAPIError(resp.HTTPResponse, resp.Body)
			}
			if printed, err := printStructured(cmd.OutOrStdout(), state.OutputFormat, resp.JSON200); printed {
				return err
			}
			return printExecutionTests(cmd.OutOrStdout(), *resp.JSON200)
		},
	}
	return quietOnError(cmd)
}

func printExecutionTests(w io.Writer, tests api.ExecutionTests) error {
	if parent := tests.StartedBy; parent != nil {
		fmt.Fprintf(w, "Started by: step %s of execution %s (flow %s)\n",
			parent.NodeId, parent.ExecutionId, parent.FlowId)
	}
	if len(tests.Batches) == 0 {
		fmt.Fprintln(w, "No Run tests step started in this execution.")
		return nil
	}

	var rows [][]string
	for _, batch := range tests.Batches {
		fmt.Fprintf(w, "Step %s: %s, %d of %d passed, %d failed\n",
			batch.NodeId, batch.Status, batch.Passed, batch.Total, batch.Failed)
		for _, test := range batch.Tests {
			execution, reason := noValue, noValue
			if test.ExecutionId != nil {
				execution = test.ExecutionId.String()
			}
			if test.ErrorMessage != nil {
				reason = oneLine(*test.ErrorMessage)
			}
			rows = append(rows, []string{
				batch.NodeId, oneLine(test.FlowName), string(test.Status), execution, reason,
			})
		}
	}
	return output.PrintTableTo(w, []string{"Step", "Test", "Status", "Execution ID", "Error"}, rows)
}

// newFlowPreviewTestsCmd answers which tests a Run tests step would run, before it runs.
func newFlowPreviewTestsCmd(state *AppState) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "preview-tests <flow-id> -f <file>",
		Short: "List the tests a Run tests step would run right now (-f -: stdin)",
		Long: `List the tests a Run tests step of a flow would run right now. Nothing starts.

The file holds the settings of the step in JSON or YAML: what a flow has under
data of its run_tests node, such as tags, flow_ids, workspace_id and min_tests.
The step does not have to be saved in the flow.

When the step would start nothing, the answer says why. The command still exits 0
then; -o json carries the reason as refusal.`,
		Example: `  echopoint flow preview-tests <flow-id> -f step.yaml
  echo '{"tags":["checkout"]}' | echopoint flow preview-tests <flow-id> -f - -o json`,
		Args: fileFlagArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			flowID, err := resolveFlowID(args[0])
			if err != nil {
				return err
			}
			settings, err := readRequestObject(cmd, file, "step settings")
			if err != nil {
				return err
			}
			data, err := decodeRequest[api.RunTestsNodeData](settings, "RunTestsNodeData")
			if err != nil {
				return err
			}
			if err = requireToken(state); err != nil {
				return err
			}

			resp, err := state.Client.API().PreviewTestsWithResponse(
				cmd.Context(), flowID, nil, api.PreviewTestsRequest{Data: data})
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return formatAPIError(resp.HTTPResponse, resp.Body)
			}
			if printed, err := printStructured(cmd.OutOrStdout(), state.OutputFormat, resp.JSON200); printed {
				return err
			}
			return printTestsPreview(cmd.OutOrStdout(), *resp.JSON200)
		},
	}
	addFileFlag(cmd, &file, "Settings of the step as JSON or YAML; - reads stdin", "json", "yaml", "yml")
	_ = cmd.MarkFlagRequired("file")
	return quietOnError(cmd)
}

func printTestsPreview(w io.Writer, preview api.TestsPreview) error {
	if refusal := preview.Refusal; refusal != nil {
		fmt.Fprintf(w, "The step would start nothing: %s (%s)\n", oneLine(refusal.Message), refusal.Code)
	}
	fmt.Fprintf(w, "Matched: %d in workspace %s\n", len(preview.Tests), preview.WorkspaceId)
	if len(preview.Tests) == 0 {
		return nil
	}
	rows := make([][]string, 0, len(preview.Tests))
	for _, test := range preview.Tests {
		rows = append(rows, []string{test.FlowId.String(), oneLine(test.FlowName)})
	}
	return output.PrintTableTo(w, []string{columnID, columnName}, rows)
}
