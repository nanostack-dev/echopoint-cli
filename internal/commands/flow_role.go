package commands

import (
	"errors"
	"fmt"

	"echopoint-cli/internal/api"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// flowRoleResult is what `flow role` prints, in every output format.
type flowRoleResult struct {
	ID   uuid.UUID    `json:"id"`
	Role api.FlowRole `json:"role"`
}

func newFlowRoleCmd(state *AppState) *cobra.Command {
	var set string
	var leaveMonitors bool

	cmd := &cobra.Command{
		Use:   "role <flow-id>",
		Short: "Show a flow's role, or set it with --set",
		Long: `Show a flow's role, or change it with --set.

A flow is a test, a function or an automation:

  test        checks something, and is the default. Only tests are picked by a tag:
              by a monitor, by 'flow run --tag' and by a Run tests step
  function    a reusable flow with inputs and outputs. Only functions are called by
              the module steps of other flows
  automation  does something when an event starts it or when a person runs it, such as a
              deploy. Only automations have event steps and Run tests steps

Every flow can be run by its id.

--set changes only the role; every other field of the flow stays. A test that
monitors run keeps its role, and the error names the monitors, unless you add
--confirm-leave-monitors: they stop running it then.`,
		Example: `  echopoint flow role <flow-id>
  echopoint flow role <flow-id> -o json
  echopoint flow role <flow-id> --set function
  echopoint flow role <flow-id> --set test
  echopoint flow role <flow-id> --set automation --confirm-leave-monitors`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}

			var role api.FlowRole
			setting := cmd.Flags().Changed("set")
			if setting {
				parsed, err := parseFlowRole(set)
				if err != nil {
					return err
				}
				role = parsed
			} else if leaveMonitors {
				return errors.New("--" + confirmLeaveMonitorsFlag + " only applies with --set")
			}

			id, err := resolveFlowID(args[0])
			if err != nil {
				return err
			}

			var current api.FlowRole
			if setting {
				current, err = setFlowRole(cmd, state, id, role, leaveMonitors)
			} else {
				current, err = getFlowRole(cmd, state, id)
			}
			if err != nil {
				return err
			}

			result := flowRoleResult{ID: id, Role: current}
			if printed, err := printStructured(cmd.OutOrStdout(), state.OutputFormat, result); printed {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), current)
			return nil
		},
	}

	cmd.Flags().StringVar(&set, "set", "", "New role: test, function or automation")
	addConfirmLeaveMonitorsFlag(cmd, &leaveMonitors)
	_ = cmd.RegisterFlagCompletionFunc("set", completeFlowRole())
	return quietOnError(cmd)
}

func completeFlowRole() completionFunc {
	return staticCompletion(string(api.Test), string(api.Function), string(api.Automation))
}

func parseFlowRole(value string) (api.FlowRole, error) {
	role := api.FlowRole(value)
	if !role.Valid() {
		return "", fmt.Errorf("invalid role %q; must be %q, %q or %q",
			value, api.Test, api.Function, api.Automation)
	}
	return role, nil
}

func setFlowRole(
	cmd *cobra.Command, state *AppState, id uuid.UUID, role api.FlowRole, leaveMonitors bool,
) (api.FlowRole, error) {
	request := api.UpdateFlowRequest{Role: &role}
	confirmLeaveMonitors(&request, leaveMonitors)
	resp, err := state.Client.API().UpdateFlowWithResponse(cmd.Context(), id, nil, request)
	if err != nil {
		return "", err
	}
	if resp.JSON200 == nil {
		return "", formatFlowUpdateError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Role, nil
}

func getFlowRole(cmd *cobra.Command, state *AppState, id uuid.UUID) (api.FlowRole, error) {
	resp, err := state.Client.API().GetFlowWithResponse(cmd.Context(), id, nil)
	if err != nil {
		return "", err
	}
	if resp.JSON200 == nil {
		return "", formatAPIError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.Role, nil
}
