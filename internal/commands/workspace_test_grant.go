package commands

import (
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"echopoint-cli/internal/api"
	"echopoint-cli/internal/output"
)

// newWorkspaceTestGrantCmd groups the commands for the workspaces that may run the
// tests of another one.
func newWorkspaceTestGrantCmd(state *AppState) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "test-grant",
		Aliases: []string{"test-grants"},
		Short:   "Manage which other workspaces may run the tests of a workspace",
		Long: `List, add and remove the workspaces that may run the tests of a workspace.

An automation runs tests with a Run tests step. It needs no permission for the
tests of its own workspace. For the tests of another one, that workspace must
name the workspace of the automation here. The tests still run in their own
workspace, with its variables and secrets.

The first argument is always the workspace that owns the tests. These commands
need workspace.settings:update on it.`,
	}
	cmd.AddCommand(
		newWorkspaceTestGrantListCmd(state),
		newWorkspaceTestGrantAddCmd(state),
		newWorkspaceTestGrantRemoveCmd(state),
	)
	return cmd
}

func newWorkspaceTestGrantListCmd(state *AppState) *cobra.Command {
	return &cobra.Command{
		Use:   listInWorkspace,
		Short: "List the workspaces that may run the tests of a workspace",
		Example: `  echopoint workspace test-grant list ws_2abc
  echopoint workspace test-grant list ws_2abc -o json`,
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeWorkspaceArgs(state),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}
			resp, err := state.Client.API().ListWorkspaceTestGrantsWithResponse(cmd.Context(), args[0], nil)
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return formatAPIError(resp.HTTPResponse, resp.Body)
			}
			grants := resp.JSON200.Items
			if printed, err := printStructured(cmd.OutOrStdout(), state.OutputFormat, grants); printed {
				return err
			}
			rows := make([][]string, 0, len(grants))
			for _, grant := range grants {
				rows = append(rows, []string{grant.WorkspaceId, grantedName(grant), formatWhen(grant.CreatedAt)})
			}
			return output.PrintTableTo(cmd.OutOrStdout(), []string{columnID, columnName, "Added"}, rows)
		},
	}
}

func newWorkspaceTestGrantAddCmd(state *AppState) *cobra.Command {
	return &cobra.Command{
		Use:   "add <workspace-id> <granted-workspace-id>",
		Short: "Let another workspace run the tests of a workspace",
		Long: `Let the Run tests steps of <granted-workspace-id> run the tests of
<workspace-id>. Both workspaces are in the same organization. Adding one that is
already there changes nothing.`,
		Example: `  echopoint workspace test-grant add ws_2abc ws_9xyz
  echopoint workspace test-grant add ws_2abc ws_9xyz -o json`,
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: completeWorkspaceArgs(state),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}
			resp, err := state.Client.API().AddWorkspaceTestGrantWithResponse(cmd.Context(), args[0], args[1], nil)
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return formatAPIError(resp.HTTPResponse, resp.Body)
			}
			if printed, err := printStructured(cmd.OutOrStdout(), state.OutputFormat, resp.JSON200); printed {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s may run the tests of %s\n", args[1], args[0])
			return nil
		},
	}
}

func newWorkspaceTestGrantRemoveCmd(state *AppState) *cobra.Command {
	return &cobra.Command{
		Use:   "remove <workspace-id> <granted-workspace-id>",
		Short: "Stop letting another workspace run the tests of a workspace",
		Long: `Stop letting <granted-workspace-id> run the tests of <workspace-id>. Tests that
already run finish, and no other one starts. Removing a workspace that is not
there succeeds.`,
		Example:           `  echopoint workspace test-grant remove ws_2abc ws_9xyz`,
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: completeWorkspaceArgs(state),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}
			resp, err := state.Client.API().RemoveWorkspaceTestGrantWithResponse(cmd.Context(), args[0], args[1], nil)
			if err != nil {
				return err
			}
			if resp.HTTPResponse.StatusCode != http.StatusNoContent {
				return formatAPIError(resp.HTTPResponse, resp.Body)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s may no longer run the tests of %s\n", args[1], args[0])
			return nil
		},
	}
}

func grantedName(grant api.WorkspaceTestGrant) string {
	if grant.Name == nil {
		return ""
	}
	return oneLine(*grant.Name)
}
