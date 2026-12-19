package commands

import (
	"fmt"

	"echopoint-cli/internal/api"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// edgeTypeSuccess is the default/primary edge type (alongside "failure").
const edgeTypeSuccess = "success"

// newFlowEdgeCmd creates the edge subcommand for flows
func newFlowEdgeCmd(state *AppState) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "edge",
		Short: "Manage flow edges",
	}

	cmd.AddCommand(
		newFlowEdgeAddCmd(state),
		newFlowEdgeRemoveCmd(state),
	)

	return cmd
}

// newFlowEdgeAddCmd adds an edge between nodes
func newFlowEdgeAddCmd(state *AppState) *cobra.Command {
	var fromNode, toNode, edgeType string

	cmd := &cobra.Command{
		Use:   "add <flow-id>",
		Short: "Add an edge between nodes",
		Args:  cobra.ExactArgs(1),
		Long: `Add a connection (edge) between two nodes.

A failure edge's target must run after a failure: create it with
'flow node add --run-when always', or set run_when: always in a flow file.
Otherwise the API answers 400 FAILURE_EDGE_TARGET_NEVER_RUNS, because an
on_success step is skipped when its source fails.`,
		Example: `  # Add a success edge
  echopoint flow edge add <flow-id> --from <node1-id> --to <node2-id> --type success

  # Add a failure edge to a cleanup step that runs after a failure
  echopoint flow node add <flow-id> --id cleanup --run-when always ...
  echopoint flow edge add <flow-id> --from <node1-id> --to cleanup --type failure`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}

			flowID, err := resolveFlowID(cmd.Context(), state, args[0])
			if err != nil {
				return err
			}

			// Validate edge type
			validTypes := []string{edgeTypeSuccess, "failure"}
			if !containsString(validTypes, edgeType) {
				return fmt.Errorf("invalid edge type: %s (must be 'success' or 'failure')", edgeType)
			}

			definition, err := fetchFlowDefinition(cmd.Context(), state, flowID)
			if err != nil {
				return err
			}

			sourceExists, err := nodeIDExists(definition.Nodes, fromNode)
			if err != nil {
				return err
			}
			targetExists, err := nodeIDExists(definition.Nodes, toNode)
			if err != nil {
				return err
			}

			if !sourceExists {
				return fmt.Errorf("source node not found: %s", fromNode)
			}
			if !targetExists {
				return fmt.Errorf("target node not found: %s", toNode)
			}

			// Check if edge already exists
			for _, edge := range definition.Edges {
				if edge.Source == fromNode && edge.Target == toNode {
					return fmt.Errorf("edge already exists from %s to %s", fromNode, toNode)
				}
			}

			// Generate edge ID (UUIDv7)
			edgeUUID, err := uuid.NewV7()
			if err != nil {
				return fmt.Errorf("failed to generate edge ID: %w", err)
			}
			edgeID := edgeUUID.String()

			// Create new edge
			newEdge := api.FlowEdge{
				Id:     edgeID,
				Source: fromNode,
				Target: toNode,
				Type:   api.FlowEdgeType(edgeType),
			}

			// Add edge to definition
			definition.Edges = append(definition.Edges, newEdge)

			if err := saveFlowDefinition(cmd.Context(), state, flowID, definition); err != nil {
				return err
			}

			fmt.Printf("✓ Edge added: %s\n", edgeID)
			fmt.Printf("  From: %s\n", fromNode)
			fmt.Printf("  To: %s\n", toNode)
			fmt.Printf("  Type: %s\n", edgeType)

			return nil
		},
	}

	cmd.Flags().StringVar(
		&fromNode, "from", "", "Source node ID")
	cmd.Flags().StringVar(
		&toNode, "to", "", "Target node ID")
	cmd.Flags().StringVar(
		&edgeType, "type", edgeTypeSuccess, "Edge type (success or failure)")

	_ = cmd.MarkFlagRequired("from")
	_ = cmd.MarkFlagRequired("to")

	return cmd
}

// newFlowEdgeRemoveCmd removes an edge from a flow
func newFlowEdgeRemoveCmd(state *AppState) *cobra.Command {
	return &cobra.Command{
		Use:     "remove <flow-id> <edge-id>",
		Short:   "Remove an edge from the flow",
		Example: `  echopoint flow edge remove <flow-id> <edge-id>`,
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireToken(state); err != nil {
				return err
			}

			flowID, err := resolveFlowID(cmd.Context(), state, args[0])
			if err != nil {
				return err
			}

			edgeID := args[1]

			definition, err := fetchFlowDefinition(cmd.Context(), state, flowID)
			if err != nil {
				return err
			}

			// Find and remove edge
			found := false
			newEdges := make([]api.FlowEdge, 0, len(definition.Edges))
			for _, edge := range definition.Edges {
				if edge.Id != edgeID {
					newEdges = append(newEdges, edge)
				} else {
					found = true
				}
			}

			if !found {
				return fmt.Errorf("edge not found: %s", edgeID)
			}

			definition.Edges = newEdges

			if err := saveFlowDefinition(cmd.Context(), state, flowID, definition); err != nil {
				return err
			}

			fmt.Printf("✓ Edge removed: %s\n", edgeID)

			return nil
		},
	}
}
