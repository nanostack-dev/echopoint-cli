package commands

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"echopoint-cli/internal/output"
)

const (
	grantsPath = "/workspaces/ws_tests/test-grants"
	grantPath  = grantsPath + "/ws_deploy"
)

func grantStub(t *testing.T) *apiStub {
	t.Helper()
	grant := map[string]any{"workspace_id": "ws_deploy", "name": "CI/CD", "created_at": "2027-01-02T12:00:00Z"}
	return newAPIStub(t).
		on(http.MethodGet, grantsPath, http.StatusOK, map[string]any{"items": []any{grant}}).
		on(http.MethodPut, grantPath, http.StatusOK, grant).
		on(http.MethodDelete, grantPath, http.StatusNoContent, nil)
}

// The first argument is the workspace that owns the tests in all three commands.
func TestWorkspaceTestGrants(t *testing.T) {
	for _, tc := range []struct {
		args         []string
		method, path string
		want         string
	}{
		{[]string{"list", "ws_tests"}, http.MethodGet, grantsPath, "CI/CD"},
		{
			[]string{"add", "ws_tests", "ws_deploy"}, http.MethodPut, grantPath,
			"ws_deploy may run the tests of ws_tests\n",
		},
		{
			[]string{"remove", "ws_tests", "ws_deploy"}, http.MethodDelete, grantPath,
			"ws_deploy may no longer run the tests of ws_tests\n",
		},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			stub := grantStub(t)

			stdout, _, err := execute(
				t, newWorkspaceCmd(stub.tableState(t)), "", append([]string{"test-grant"}, tc.args...)...)

			if err != nil || !strings.Contains(stdout, tc.want) {
				t.Errorf("stdout %q, err %v", stdout, err)
			}
			if sent := stub.requestsTo(tc.method, tc.path); len(sent) != 1 || stub.requestCount() != 1 {
				t.Errorf("requests %+v, want one %s %s", stub.requests, tc.method, tc.path)
			}
		})
	}
}

func TestWorkspaceTestGrantsPrintJSON(t *testing.T) {
	stub := grantStub(t)
	state := stub.state(t)
	state.OutputFormat = output.FormatJSON

	listed, _, err := execute(t, newWorkspaceCmd(state), "", "test-grants", "list", "ws_tests")
	if err != nil {
		t.Fatal(err)
	}
	var grants []map[string]any
	if err = json.Unmarshal([]byte(listed), &grants); err != nil || len(grants) != 1 ||
		grants[0]["workspace_id"] != "ws_deploy" {
		t.Errorf("list printed %s, err %v", listed, err)
	}

	added, _, err := execute(t, newWorkspaceCmd(state), "", "test-grant", "add", "ws_tests", "ws_deploy")
	var grant map[string]any
	if err != nil || json.Unmarshal([]byte(added), &grant) != nil || grant["name"] != "CI/CD" {
		t.Errorf("add printed %s, err %v", added, err)
	}
}

func TestAWorkspaceTestGrantThatIsRefusedFails(t *testing.T) {
	stub := newAPIStub(t)
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		stub.on(method, grantPath, http.StatusForbidden, map[string]any{
			"errors": []map[string]string{{"code": "FORBIDDEN", "message": "insufficient permissions"}},
		})
	}
	for _, verb := range []string{"add", "remove"} {
		stdout, _, err := execute(
			t, newWorkspaceCmd(stub.tableState(t)), "", "test-grant", verb, "ws_tests", "ws_deploy")
		if err == nil || !strings.Contains(err.Error(), "insufficient permissions") || strings.Contains(stdout, "may") {
			t.Errorf("%s: stdout %q, err %v", verb, stdout, err)
		}
	}
}
