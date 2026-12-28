package commands

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"echopoint-cli/internal/api"
)

// flowWithNode stubs one flow that holds node, and returns its path.
func flowWithNode(t *testing.T, node string) (*apiStub, string) {
	t.Helper()
	flow := sampleFlow(idFor("1"), "Checkout", nil)
	var stored api.FlowNode
	if err := json.Unmarshal([]byte(node), &stored); err != nil {
		t.Fatal(err)
	}
	flow.FlowDefinition.Nodes = []api.FlowNode{stored}
	path := "/flows/" + flow.Id.String()
	stub := newAPIStub(t).
		on(http.MethodGet, path, http.StatusOK, flow).
		on(http.MethodPut, path, http.StatusOK, flow)
	return stub, path
}

// savedNode is the first node of the only flow update the stub received.
func savedNode(t *testing.T, stub *apiStub, path string) map[string]any {
	t.Helper()
	updates := stub.requestsTo(http.MethodPut, path)
	if len(updates) != 1 {
		t.Fatalf("%d flow updates, want 1", len(updates))
	}
	definition, _ := bodyOf(t, updates[0])["flow_definition"].(map[string]any)
	nodes, _ := definition["nodes"].([]any)
	if len(nodes) == 0 {
		t.Fatalf("no node saved: %s", updates[0].body)
	}
	node, _ := nodes[0].(map[string]any)
	return node
}

const (
	storedOutputs = `"outputs":[{"name":"code","extractor":{"type":"body"}},{"name":"kept","extractor":{"type":"body"}}]`
	storedChecks  = `"assertions":[
		{"extractor_type":"body","extractor_data":{},"operator_type":"contains","operator_data":{"value":"first"}},
		{"extractor_type":"body","extractor_data":{},"operator_type":"contains","operator_data":{"value":"kept"}}]`
	requestData = `"data":{"method":"GET","url":"https://api.example.com"}`
)

func TestNodeOutputRemoveWorksOnEveryKindThatTakesOutputs(t *testing.T) {
	for kind, data := range map[string]string{
		"request": requestData, "delay": `"data":{"duration":5}`, "email_wait": `"data":{}`,
	} {
		t.Run(kind, func(t *testing.T) {
			stub, path := flowWithNode(t, `{"id":"n","display_name":"N","type":"`+kind+`",`+data+`,`+storedOutputs+`}`)
			id := idFor("1").String()

			_, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "node", "output", "remove", id, "n", "code")
			if err != nil {
				t.Fatal(err)
			}

			outputs, _ := savedNode(t, stub, path)["outputs"].([]any)
			if len(outputs) != 1 || outputs[0].(map[string]any)["name"] != "kept" {
				t.Errorf("outputs = %v", outputs)
			}
		})
	}
}

func TestNodeOutputRemoveRefusesAnUnknownOutput(t *testing.T) {
	stub, path := flowWithNode(t, `{"id":"n","display_name":"N","type":"email_wait","data":{},`+storedOutputs+`}`)

	_, _, err := execute(t, newFlowCmd(stub.tableState(t)), "",
		"node", "output", "remove", idFor("1").String(), "n", "missing")

	if err == nil || !strings.Contains(err.Error(), "output not found: missing") ||
		len(stub.requestsTo(http.MethodPut, path)) != 0 {
		t.Errorf("err = %v", err)
	}
}

func TestNodeAssertionRemoveWorksOnEveryKindThatTakesAssertions(t *testing.T) {
	for kind, data := range map[string]string{
		"request": requestData, "webhook_wait": `"data":{}`, "email_wait": `"data":{}`,
	} {
		t.Run(kind, func(t *testing.T) {
			stub, path := flowWithNode(t, `{"id":"n","display_name":"N","type":"`+kind+`",`+data+`,`+storedChecks+`}`)
			id := idFor("1").String()

			_, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "node", "assertion", "remove", id, "n", "0")
			if err != nil {
				t.Fatal(err)
			}

			encoded, _ := json.Marshal(savedNode(t, stub, path)["assertions"])
			if strings.Contains(string(encoded), "first") || !strings.Contains(string(encoded), "kept") {
				t.Errorf("assertions = %s", encoded)
			}
		})
	}
}

func TestNodeAndEdgeFlagsRefuseAValueInAnotherCase(t *testing.T) {
	id := idFor("1").String()
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"output extractor": {
			[]string{"node", "output", "add", id, "n", "--name", "x", "--extractor", "Header"},
			"invalid extractor type: Header",
		},
		"assertion extractor": {
			[]string{"node", "assertion", "add", id, "n", "--extractor", "Header", "--operator", "equals"},
			"invalid extractor type: Header",
		},
		"assertion operator": {
			[]string{"node", "assertion", "add", id, "n", "--extractor", "body", "--operator", "EQUALS"},
			"invalid operator type: EQUALS",
		},
		"edge type": {
			[]string{"edge", "add", id, "--from", "n", "--to", "n", "--type", "Success"},
			"invalid edge type: Success",
		},
	} {
		t.Run(name, func(t *testing.T) {
			stub, _ := flowWithNode(t, `{"id":"n","display_name":"N","type":"request",`+requestData+`}`)

			_, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", tc.args...)

			if err == nil || !strings.Contains(err.Error(), tc.want) || stub.requestCount() != 0 {
				t.Errorf("err = %v, %d requests", err, stub.requestCount())
			}
		})
	}
}

func TestNodeAddRefusesHeadersThatAreNotAJSONObject(t *testing.T) {
	stub, path := flowWithNode(t, `{"id":"n","display_name":"N","type":"request",`+requestData+`}`)

	_, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "node", "add", idFor("1").String(),
		"--type", "request", "--name", "Call", "--method", "GET", "--url", "https://api.example.com",
		"--headers", "Authorization: Bearer x")

	if err == nil || !strings.Contains(err.Error(), "--headers") || len(stub.requestsTo(http.MethodPut, path)) != 0 {
		t.Errorf("err = %v, %d updates", err, len(stub.requestsTo(http.MethodPut, path)))
	}
}

// The node goes through the generated type, which drops a field it does not know.
// A step that loses follow_redirects stops following without a word.
func TestNodeUpdateKeepsFollowRedirects(t *testing.T) {
	for name, want := range map[string]any{"true": true, "false": false, "absent": nil} {
		t.Run(name, func(t *testing.T) {
			field := ""
			if want != nil {
				field = `,"follow_redirects":` + name
			}
			stub, path := flowWithNode(t, `{"id":"n","display_name":"N","type":"request",
				"data":{"method":"GET","url":"https://api.example.com"`+field+`}}`)

			_, stderr, err := execute(t, newFlowCmd(stub.tableState(t)), "",
				"node", "update", idFor("1").String(), "n", "--url", "https://api.example.com/v2")
			if err != nil {
				t.Fatalf("err %v stderr %s", err, stderr)
			}
			data, _ := savedNode(t, stub, path)["data"].(map[string]any)
			if data["url"] != "https://api.example.com/v2" || data["follow_redirects"] != want {
				t.Errorf("saved %v, want follow_redirects %v", data, want)
			}
		})
	}
}
