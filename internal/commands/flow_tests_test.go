package commands

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"echopoint-cli/internal/output"
)

func TestFlowExecutionTests(t *testing.T) {
	flow, execution := idFor("1").String(), idFor("2").String()
	test, testRun := idFor("3").String(), idFor("4").String()
	parentFlow, parentRun := idFor("5").String(), idFor("6").String()
	path := "/flows/" + flow + "/executions/" + execution + "/tests"
	stub := newAPIStub(t).on(http.MethodGet, path, http.StatusOK, map[string]any{
		"batches": []any{map[string]any{
			"node_id": "smoke", "status": "failed", "total": 3, "passed": 1, "failed": 1,
			"tests": []any{
				map[string]any{
					"flow_id": test, "flow_name": "Login", "workspace_id": "ws_1",
					"status": "passed", "execution_id": testRun,
				},
				map[string]any{
					"flow_id": test, "flow_name": "Pay", "workspace_id": "ws_1",
					"status": "failed", "execution_id": testRun, "error_message": "got 500\nwant 200",
				},
				map[string]any{"flow_id": test, "flow_name": "Refund", "workspace_id": "ws_1", "status": "not_started"},
			},
		}},
		"started_by": map[string]any{
			"execution_id": parentRun, "flow_id": parentFlow, "workspace_id": "ws_2", "node_id": "nightly",
		},
	})

	table, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "execution", "tests", flow, execution)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Started by: step nightly of execution " + parentRun + " (flow " + parentFlow + ")",
		"Step smoke: failed, 1 of 3 passed, 1 failed",
		"Login", testRun, "got 500 want 200", "not_started",
	} {
		if !strings.Contains(table, want) {
			t.Errorf("table lacks %q:\n%s", want, table)
		}
	}

	state := stub.state(t)
	state.OutputFormat = output.FormatJSON
	printed, _, err := execute(t, newFlowCmd(state), "", "execution", "tests", flow, execution)
	var result struct {
		Batches []struct {
			NodeID string           `json:"node_id"`
			Tests  []map[string]any `json:"tests"`
		} `json:"batches"`
		StartedBy map[string]any `json:"started_by"`
	}
	if err != nil || json.Unmarshal([]byte(printed), &result) != nil {
		t.Fatalf("printed %s, err %v", printed, err)
	}
	if len(result.Batches) != 1 || result.Batches[0].NodeID != "smoke" || len(result.Batches[0].Tests) != 3 ||
		result.StartedBy["node_id"] != "nightly" {
		t.Errorf("printed %s", printed)
	}
}

func TestFlowExecutionTestsOfARunWithoutThem(t *testing.T) {
	flow, execution := idFor("1").String(), idFor("2").String()
	stub := newAPIStub(t).on(http.MethodGet, "/flows/"+flow+"/executions/"+execution+"/tests",
		http.StatusOK, map[string]any{"batches": []any{}})

	stdout, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "execution", "tests", flow, execution)

	if err != nil || stdout != "No Run tests step started in this execution.\n" {
		t.Errorf("stdout %q, err %v", stdout, err)
	}
}

// The step settings go under data, whatever the format of the file is.
func TestFlowPreviewTestsSendsTheStepSettings(t *testing.T) {
	flow, test := idFor("1").String(), idFor("3").String()
	path := "/flows/" + flow + "/preview-tests"
	for name, settings := range map[string]string{
		"json": `{"tags":["checkout"],"min_tests":2}`,
		"yaml": "tags: [checkout]\nmin_tests: 2\n",
	} {
		t.Run(name, func(t *testing.T) {
			stub := newAPIStub(t).on(http.MethodPost, path, http.StatusOK, map[string]any{
				"workspace_id": "ws_1",
				"tests":        []any{map[string]any{"flow_id": test, "flow_name": "Pay"}},
			})

			stdout, _, err := execute(t, newFlowCmd(stub.tableState(t)), settings, "preview-tests", flow, "-f", "-")

			if err != nil || !strings.Contains(stdout, "Matched: 1 in workspace ws_1") ||
				!strings.Contains(stdout, test) || strings.Contains(stdout, "start nothing") {
				t.Errorf("stdout %q, err %v", stdout, err)
			}
			posts := stub.requestsTo(http.MethodPost, path)
			if len(posts) != 1 {
				t.Fatalf("%d previews", len(posts))
			}
			data, _ := bodyOf(t, posts[0])["data"].(map[string]any)
			if len(data) != 2 || data["min_tests"] != float64(2) {
				t.Errorf("sent %s", posts[0].body)
			}
		})
	}
}

func TestFlowPreviewTestsSaysWhyNothingWouldStart(t *testing.T) {
	flow := idFor("1").String()
	stub := newAPIStub(t).on(http.MethodPost, "/flows/"+flow+"/preview-tests", http.StatusOK, map[string]any{
		"workspace_id": "ws_1", "tests": []any{},
		"refusal": map[string]any{"code": "TESTS_NOT_FOUND", "message": "no test has these tags"},
	})
	args := []string{"preview-tests", flow, "-f", "-"}

	table, _, err := execute(t, newFlowCmd(stub.tableState(t)), `{"tags":["x"]}`, args...)
	if err != nil || !strings.Contains(table, "start nothing: no test has these tags (TESTS_NOT_FOUND)") {
		t.Errorf("table %q, err %v", table, err)
	}

	state := stub.state(t)
	state.OutputFormat = output.FormatJSON
	printed, _, err := execute(t, newFlowCmd(state), `{"tags":["x"]}`, args...)
	var result struct {
		Refusal map[string]string `json:"refusal"`
	}
	if err != nil || json.Unmarshal([]byte(printed), &result) != nil || result.Refusal["code"] != "TESTS_NOT_FOUND" {
		t.Errorf("printed %s, err %v", printed, err)
	}
}

func TestFlowPreviewTestsRefusesBadInputWithoutARequest(t *testing.T) {
	flow := idFor("1").String()
	for name, tc := range map[string]struct {
		args  []string
		stdin string
		want  string
	}{
		"unknown field":   {[]string{flow, "-f", "-"}, `{"tag":["x"]}`, `unknown field "tag"`},
		"wrong type":      {[]string{flow, "-f", "-"}, `{"tags":"x"}`, "invalid RunTestsNodeData"},
		"not an object":   {[]string{flow, "-f", "-"}, `[]`, "step settings must be an object"},
		"missing -f":      {[]string{flow}, "", `required flag(s) "file" not set`},
		"positional file": {[]string{flow, "step.yaml"}, "", "pass the file with -f"},
		"bad id":          {[]string{"deploy", "-f", "-"}, `{}`, "is not a flow id"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newAPIStub(t)

			_, _, err := execute(
				t, newFlowCmd(stub.tableState(t)), tc.stdin, append([]string{"preview-tests"}, tc.args...)...)

			if err == nil || !strings.Contains(err.Error(), tc.want) || stub.requestCount() != 0 {
				t.Errorf("err = %v, want %q, %d requests", err, tc.want, stub.requestCount())
			}
		})
	}
}

func TestTheTestsOfAFlowReportAPIErrors(t *testing.T) {
	flow, execution := idFor("1").String(), idFor("2").String()
	refused := map[string]any{"errors": []map[string]string{{"code": "NOT_FOUND", "message": "no such flow"}}}
	stub := newAPIStub(t).
		on(http.MethodGet, "/flows/"+flow+"/executions/"+execution+"/tests", http.StatusNotFound, refused).
		on(http.MethodPost, "/flows/"+flow+"/preview-tests", http.StatusNotFound, refused)
	for _, args := range [][]string{{"execution", "tests", flow, execution}, {"preview-tests", flow, "-f", "-"}} {
		stdout, _, err := execute(t, newFlowCmd(stub.tableState(t)), `{}`, args...)
		if err == nil || !strings.Contains(err.Error(), "no such flow") || stdout != "" {
			t.Errorf("%v: stdout %q, err %v", args, stdout, err)
		}
	}
}
