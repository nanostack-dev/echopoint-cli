package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"echopoint-cli/internal/api"
)

const (
	confirmLeaveMonitorsFlag = "confirm-leave-monitors"
	flowLeavesMonitorsCode   = "FLOW_LEAVES_MONITORS"
)

// addConfirmLeaveMonitorsFlag is for the commands that can change a flow's role.
func addConfirmLeaveMonitorsFlag(cmd *cobra.Command, confirmed *bool) {
	cmd.Flags().BoolVar(confirmed, confirmLeaveMonitorsFlag, false,
		"Change the role of a test also when monitors run it; they stop running it")
}

// formatFlowUpdateError is formatAPIError for a saved flow. When the new role takes the
// flow out of monitors, it names them and the flag that accepts it.
func formatFlowUpdateError(resp *http.Response, body []byte) error {
	var envelope struct {
		Errors []struct {
			Code     string `json:"code"`
			Metadata struct {
				Monitors []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"monitors"`
			} `json:"metadata"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return formatAPIError(resp, body)
	}
	for _, refusal := range envelope.Errors {
		if refusal.Code != flowLeavesMonitorsCode {
			continue
		}
		names := make([]string, 0, len(refusal.Metadata.Monitors))
		for _, monitor := range refusal.Metadata.Monitors {
			names = append(names, fmt.Sprintf("\n  %s  %s", monitor.ID, oneLine(monitor.Name)))
		}
		return fmt.Errorf("the role is not changed: monitors run only tests, and these run this flow:%s\n"+
			"Add --%s to change the role and have them stop running it", strings.Join(names, ""), confirmLeaveMonitorsFlag)
	}
	return formatAPIError(resp, body)
}

// confirmLeaveMonitors is what an update sends: nothing unless the caller confirmed.
func confirmLeaveMonitors(request *api.UpdateFlowRequest, confirmed bool) {
	if confirmed {
		request.ConfirmLeaveMonitors = &confirmed
	}
}
