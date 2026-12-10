package chaos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/pkg/ephemeral"
	flowpkg "github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/rs/zerolog"
)

const (
	maxCheckHTTPCalls = 50
	inputEventIDs     = "event_ids"
	inputEventTypes   = "event_types"
	inputSchedule     = "schedule"
	statusCompleted   = "completed"
)

var (
	checkInputs   = []string{inputEventIDs, inputEventTypes, inputSchedule}
	referencePatt = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)
	// kinds that need the control plane: they cannot run offline.
	controlPlaneKinds = []string{"webhook_wait", "email_wait", "module"}
	controlPlaneRoots = []string{"env", "environment", "secret", "secrets", "vars"}
)

// checkFlow is a flow file compiled once, before anything starts.
type checkFlow struct {
	definition json.RawMessage
}

// loadCheck compiles file with the flow compiler and refuses flows that need
// the control plane. Problems are reported on warn.
func loadCheck(file string, warn io.Writer) (*checkFlow, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	out, err := flowdsl.CompileFile(abs, "")
	if err != nil {
		return nil, fmt.Errorf("--check %s: %w", file, err)
	}
	for _, diag := range out.Diagnostics {
		fmt.Fprintln(warn, diag.String())
	}
	if len(out.Errors()) > 0 {
		return nil, fmt.Errorf("--check %s does not compile", file)
	}
	key, err := flowdsl.ModulePath(filepath.Dir(abs), abs)
	if err != nil {
		return nil, err
	}
	for _, compiled := range out.Flows {
		if compiled.Path != key {
			continue
		}
		raw, marshalErr := json.Marshal(compiled.Request.FlowDefinition)
		if marshalErr != nil {
			return nil, marshalErr
		}
		if err := refuseControlPlane(raw); err != nil {
			return nil, fmt.Errorf("--check %s: %w", file, err)
		}
		if _, err := flowpkg.ParseFromJSONWithOptions(raw, flowpkg.ParseOptions{
			AllowedInitialInputKeys: checkInputs,
		}); err != nil {
			return nil, fmt.Errorf("--check %s cannot run offline: %w", file, err)
		}
		return &checkFlow{definition: raw}, nil
	}
	return nil, fmt.Errorf("--check %s: the compiler produced no flow", file)
}

func refuseControlPlane(raw []byte) error {
	var def struct {
		Nodes []map[string]any `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &def); err != nil {
		return err
	}
	if err := refuseNodes(def.Nodes); err != nil {
		return err
	}
	allowed := slices.Clone(checkInputs)
	allowed = append(allowed, "item", "index")
	collectLoopVars(def.Nodes, &allowed)
	for _, match := range referencePatt.FindAllStringSubmatch(string(raw), -1) {
		ref := match[1]
		if strings.HasPrefix(ref, "$") {
			continue // a dynamic variable such as $uuid resolves offline
		}
		root, _, dotted := strings.Cut(ref, ".")
		if slices.Contains(controlPlaneRoots, root) {
			return fmt.Errorf("it reads %q, an environment or secret variable; that needs Echopoint, "+
				"and chaos checks run offline with only %s", ref, strings.Join(checkInputs, ", "))
		}
		if !dotted && !slices.Contains(allowed, ref) {
			return fmt.Errorf("it reads the variable %q; chaos checks run offline with only %s",
				ref, strings.Join(checkInputs, ", "))
		}
	}
	return nil
}

func refuseNodes(nodes []map[string]any) error {
	for _, node := range nodes {
		kind, _ := node["type"].(string)
		data, _ := node["data"].(map[string]any)
		switch {
		case slices.Contains(controlPlaneKinds, kind):
			return fmt.Errorf("it has a %s node, which needs Echopoint; chaos checks run offline", kind)
		case data != nil && data["integration"] != nil:
			return errors.New("it has an integration node, which needs Echopoint; chaos checks run offline")
		}
		if body, ok := data["body"].(map[string]any); ok {
			inner, _ := json.Marshal(body["nodes"])
			var children []map[string]any
			if json.Unmarshal(inner, &children) == nil {
				if err := refuseNodes(children); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func collectLoopVars(nodes []map[string]any, allowed *[]string) {
	for _, node := range nodes {
		data, _ := node["data"].(map[string]any)
		for _, key := range []string{"item_var", "index_var"} {
			if name, ok := data[key].(string); ok && name != "" {
				*allowed = append(*allowed, name)
			}
		}
		if body, ok := data["body"].(map[string]any); ok {
			inner, _ := json.Marshal(body["nodes"])
			var children []map[string]any
			if json.Unmarshal(inner, &children) == nil {
				collectLoopVars(children, allowed)
			}
		}
	}
}

// run executes the flow offline. passed is false when an assertion failed;
// err means the engine could not run the flow at all.
func (c *checkFlow) run(ctx context.Context, schedule string, events []Event) (bool, string, error) {
	ids := make([]any, 0, len(events))
	types := make([]any, 0, len(events))
	for _, e := range events {
		ids = append(ids, e.ID)
		types = append(types, e.Type)
	}
	level := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.Disabled)
	defer zerolog.SetGlobalLevel(level)

	result := ephemeral.Run(&ephemeral.Package{
		ExecutionID:              uuid.NewString(),
		FlowID:                   uuid.NewString(),
		FlowDefinition:           c.definition,
		Inputs:                   map[string]any{inputEventIDs: ids, inputEventTypes: types, inputSchedule: schedule},
		MaxHTTPCallsPerExecution: maxCheckHTTPCalls,
	}, runner.WithContext(ctx))
	if result.Status == statusCompleted {
		return true, "", nil
	}
	if result.Result == nil {
		// no execution record: the engine refused the flow before running it
		return false, "", errors.New("the check flow could not run on the embedded engine")
	}
	return false, failureDetail(result), nil
}

var failedAssertion = regexp.MustCompile(`^assertion \d+ failed: .* expected=`)

// failureDetail names the failing node and its assertion up to `expected=`.
// The engine's message goes on with `actual=<value of the app's response>`,
// which is never printed: nor is any message of another shape.
func failureDetail(result ephemeral.Result) string {
	node, message := "", ""
	if result.Result != nil {
		results, _ := (*result.Result)["execution_results"].(map[string]any)
		ids := make([]string, 0, len(results))
		for id := range results {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			entry, _ := results[id].(map[string]any)
			if msg, _ := entry["error_message"].(string); msg != "" {
				node, message = id, msg
				break
			}
		}
	}
	if message == "" && result.ErrorMessage != nil {
		message = *result.ErrorMessage
	}
	if !failedAssertion.MatchString(message) {
		return withNode(node, "the check failed (details withheld: they may hold the app's response)")
	}
	cut, _, _ := strings.Cut(message, " actual=")
	return withNode(node, cut)
}

func withNode(node, text string) string {
	if node == "" {
		return text
	}
	return fmt.Sprintf("node %q: %s", node, text)
}
