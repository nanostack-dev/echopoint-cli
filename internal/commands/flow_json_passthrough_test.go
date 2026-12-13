package commands

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"echopoint-cli/internal/api"
	"echopoint-cli/internal/client"
	"echopoint-cli/internal/output"
)

// A --json file reaches the API byte for byte, so runner_labels and any field
// the generated client does not know yet are never dropped.
func TestFlowJSONCreateAndUpdateSendTheFileUnchanged(t *testing.T) {
	flow := idFor("1")
	createBody := `{"name":"Labelled","flow_definition":{"nodes":[],"edges":[]},` +
		`"runner_labels":["dev-network"],"field_from_the_future":{"kept":true}}`
	updateBody := `{"runner_labels":["dev-network"],"field_from_the_future":1}`
	created := writeTemp(t, "create.json", createBody)
	updated := writeTemp(t, "update.json", updateBody)
	stub := newAPIStub(t)
	stub.on(http.MethodPost, "/flows", http.StatusCreated, sampleFlow(flow, "Labelled", nil))
	stub.on(http.MethodPut, "/flows/"+flow.String(), http.StatusOK, sampleFlow(flow, "Labelled", nil))

	if _, _, err := execute(t, newFlowCmd(stub.state(t)), "", "create", "-f", created, "--json"); err != nil {
		t.Fatal(err)
	}
	_, _, err := execute(t, newFlowCmd(stub.state(t)), "", "update", flow.String(), "-f", updated, "--json")
	if err != nil {
		t.Fatal(err)
	}

	if got := string(stub.requestsTo(http.MethodPost, "/flows")[0].body); got != createBody {
		t.Errorf("create sent %s, want the file unchanged", got)
	}
	put := stub.requestsTo(http.MethodPut, "/flows/"+flow.String())[0]
	if got := string(put.body); got != updateBody {
		t.Errorf("update sent %s, want the file unchanged", got)
	}
	if got := put.header.Get("Content-Type"); got != "application/json" {
		t.Errorf("content type %q", got)
	}
	// With no workspace selected the header is absent, not blank (postmortem
	// 2026-10-22, blank workspace header).
	for _, request := range stub.requests {
		if values, has := request.header["X-Workspace-Id"]; has {
			t.Errorf("%s %s sent X-Workspace-Id %q with no workspace selected", request.method, request.path, values)
		}
	}
}

func TestFlowJSONRefusesAFileThatIsNotAnObject(t *testing.T) {
	flow := idFor("1").String()
	for name, content := range map[string]string{
		"array":   `[{"name":"x"}]`,
		"null":    `null`,
		"invalid": `{"name":`,
	} {
		t.Run(name, func(t *testing.T) {
			file := writeTemp(t, "flow.json", content)
			stub := newAPIStub(t)

			_, _, createErr := execute(t, newFlowCmd(stub.state(t)), "", "create", "-f", file, "--json")
			_, _, updateErr := execute(t, newFlowCmd(stub.state(t)), "", "update", flow, "-f", file, "--json")

			for _, err := range []error{createErr, updateErr} {
				if err == nil || !strings.Contains(err.Error(), "is not a JSON object") {
					t.Errorf("err = %v", err)
				}
			}
			if stub.requestCount() != 0 {
				t.Errorf("%d requests, want none", stub.requestCount())
			}
		})
	}
}

// A flow file cannot name runner labels, so its update leaves the field out
// and the API keeps the labels the flow has.
func TestFlowUpdateFromAFlowFileKeepsTheRunnerLabels(t *testing.T) {
	raw, sent := updateFromFlowFile(t, "name: Ping\n")
	if _, has := sent["runner_labels"]; has {
		t.Errorf("a flow file update must leave runner_labels out, sent %s", raw)
	}
}

func labelledFlow() api.Flow {
	flow := sampleFlow(idFor("1"), "Labelled", nil)
	labels := []api.RunnerLabel{"dev-network", "eu"}
	flow.RunnerLabels = &labels
	return flow
}

func TestFlowViewShowsTheRunnerLabels(t *testing.T) {
	flow := labelledFlow()
	stub := newAPIStub(t)
	stub.on(http.MethodGet, "/flows/"+flow.Id.String(), http.StatusOK, flow)

	stdout, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "view", flow.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "Runner labels: dev-network, eu\n") {
		t.Errorf("summary has no runner labels:\n%s", stdout)
	}
}

// -o json prints the API's body itself, so a field the generated client does
// not know yet still shows.
func TestFlowViewJSONPrintsTheAPIBody(t *testing.T) {
	flow := labelledFlow()
	encoded, err := json.Marshal(flow)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatal(err)
	}
	body["field_from_the_future"] = "kept"
	stub := newAPIStub(t)
	stub.on(http.MethodGet, "/flows/"+flow.Id.String(), http.StatusOK, body)
	state := stub.state(t)
	state.OutputFormat = output.FormatJSON

	stdout, _, err := execute(t, newFlowCmd(state), "", "view", flow.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	var printed map[string]any
	if err := json.Unmarshal([]byte(stdout), &printed); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	labels, _ := printed["runner_labels"].([]any)
	if len(labels) != 2 || labels[0] != "dev-network" || printed["field_from_the_future"] != "kept" {
		t.Errorf("printed %s", stdout)
	}
}

// The raw request path carries the selected workspace like the typed one
// (postmortem 2026-10-22, blank workspace header).
func TestFlowJSONCarriesTheSelectedWorkspace(t *testing.T) {
	file := writeTemp(t, "flow.json", `{"name":"x","flow_definition":{"nodes":[],"edges":[]}}`)
	stub := newAPIStub(t)
	stub.on(http.MethodPost, "/flows", http.StatusCreated, sampleFlow(idFor("1"), "x", nil))
	state := stub.state(t)
	cli, err := client.NewWithAPIKey(stub.server.URL, "test-key", "org_test", 5*time.Second,
		client.WithWorkspaceHeader("ws_selected"))
	if err != nil {
		t.Fatal(err)
	}
	state.Client = cli

	if _, _, err := execute(t, newFlowCmd(state), "", "create", "-f", file, "--json"); err != nil {
		t.Fatal(err)
	}
	if got := stub.requestsTo(http.MethodPost, "/flows")[0].header.Get("X-Workspace-Id"); got != "ws_selected" {
		t.Errorf("X-Workspace-Id = %q", got)
	}
}
