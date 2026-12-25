package commands

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"echopoint-cli/internal/api"
)

// addToNode runs a "flow node" command on a flow whose only node "n" is of the
// kind, and returns the node it saved, or nil when it saved nothing.
func addToNode(t *testing.T, kind string, args ...string) (map[string]any, error) {
	t.Helper()
	data := map[string]string{
		"request": `{"method":"GET","url":"https://api.example.com"}`, "delay": `{"duration":5}`,
		"webhook_wait": `{}`, "email_wait": `{}`,
	}[kind]
	flow := sampleFlow(idFor("1"), "Checkout", nil)
	var node api.FlowNode
	if err := json.Unmarshal(
		[]byte(`{"id":"n","display_name":"N","type":"`+kind+`","data":`+data+`}`),
		&node,
	); err != nil {
		t.Fatal(err)
	}
	flow.FlowDefinition.Nodes = []api.FlowNode{node}
	path := "/flows/" + flow.Id.String()
	stub := newAPIStub(t).on(http.MethodGet, path, http.StatusOK, flow).on(http.MethodPut, path, http.StatusOK, flow)

	args = append([]string{"node", args[0], "add", flow.Id.String(), "n"}, args[1:]...)
	_, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", args...)

	updates := stub.requestsTo(http.MethodPut, path)
	if len(updates) == 0 {
		return nil, err
	}
	saved := bodyOf(t, updates[0])["flow_definition"].(map[string]any)["nodes"].([]any)[0].(map[string]any)
	return saved, err
}

func TestNodeOutputAddSavesTheExtractorOnEachKindThatHasOutputs(t *testing.T) {
	header := []string{"output", "--name", "x", "--extractor", "header", "--header-name", "X-Id", "--secret"}
	path := []string{"output", "--name", "x", "--extractor", "json_path", "--path", "$.id"}
	html := []string{"output", "--name", "x", "--extractor", "html", "--selector", "a", "--attribute", "href"}
	regex := []string{"output", "--name", "x", "--extractor", "regex", "--pattern", `\d+`}
	for _, tc := range []struct {
		kind string
		args []string
		want string
	}{
		{"request", header, `[{"extractor":{"header_name":"X-Id","type":"header"},"name":"x","secret":true}]`},
		{"delay", path, `[{"extractor":{"path":"$.id","type":"json_path"},"name":"x"}]`},
		{"email_wait", path, `[{"extractor":{"path":"$.id","type":"json_path"},"name":"x"}]`},
		{"email_wait", html, `[{"extractor":{"attribute":"href","selector":"a","type":"html"},"name":"x"}]`},
		{"request", regex, `[{"extractor":{"pattern":"\\d+","type":"regex"},"name":"x"}]`},
	} {
		node, err := addToNode(t, tc.kind, tc.args...)
		if got, _ := json.Marshal(node["outputs"]); err != nil || string(got) != tc.want {
			t.Errorf("%s %v: outputs %s, err %v, want %s", tc.kind, tc.args, got, err, tc.want)
		}
	}

	for kind, want := range map[string]string{
		"delay": "the html extractor reads a request response or an email: n", "webhook_wait": "the html extractor reads",
	} {
		if node, err := addToNode(t, kind, html...); node != nil || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s takes an html output: err %v", kind, err)
		}
	}
	if node, err := addToNode(t, "webhook_wait", path...); node != nil || err == nil ||
		!strings.Contains(err.Error(), "node not found: n") {
		t.Errorf("a webhook wait takes an output: err %v", err)
	}
}

func TestNodeAssertionAddSavesTheCheckOnEachKindThatHasAssertions(t *testing.T) {
	args := []string{"assertion", "--extractor", "json_path", "--path", "$.id", "--operator", "equals", "--value", "7"}
	want := `[{"extractor_data":{"path":"$.id"},"extractor_type":"json_path","operator_data":{"value":"7"},"operator_type":"equals"}]`
	for _, kind := range []string{"request", "webhook_wait", "email_wait"} {
		node, err := addToNode(t, kind, args...)
		if got, _ := json.Marshal(node["assertions"]); err != nil || string(got) != want {
			t.Errorf("%s: assertions %s, err %v", kind, got, err)
		}
	}

	if node, err := addToNode(t, "delay", args...); node != nil || err == nil ||
		!strings.Contains(err.Error(), "request, webhook wait or email wait node not found: n") {
		t.Errorf("a delay takes an assertion: err %v", err)
	}
	query := []string{"assertion", "--extractor", "query_param", "--param-name", "q", "--operator", "not_empty"}
	if node, err := addToNode(t, "request", query...); node != nil || err == nil ||
		!strings.Contains(err.Error(), "webhook wait nodes only") {
		t.Errorf("a request takes a query_param assertion: err %v", err)
	}
}
