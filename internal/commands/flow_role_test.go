package commands

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"echopoint-cli/internal/api"
)

func moduleFlow(name string) api.Flow {
	flow := sampleFlow(idFor("1"), name, nil)
	flow.Role = api.Function
	return flow
}

func TestFlowRoleShowsTheCurrentRole(t *testing.T) {
	stub := newAPIStub(t)
	stub.on(http.MethodGet, "/flows/"+idFor("1").String(), http.StatusOK, moduleFlow("Login"))

	stdout, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "role", idFor("1").String())

	if err != nil || stdout != "function\n" {
		t.Errorf("stdout = %q, err = %v", stdout, err)
	}
	if puts := stub.requestsTo(http.MethodPut, "/flows/"+idFor("1").String()); len(puts) != 0 {
		t.Errorf("reading the role sent %d updates", len(puts))
	}
}

func TestFlowRoleSetFunctionSendsOnlyTheRole(t *testing.T) {
	flow := idFor("1")
	stub := newAPIStub(t)
	stub.on(http.MethodPut, "/flows/"+flow.String(), http.StatusOK, moduleFlow("Login"))

	stdout, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "role", flow.String(), "--set", "function")

	if err != nil || stdout != "function\n" {
		t.Errorf("stdout = %q, err = %v", stdout, err)
	}
	sent := bodyOf(t, stub.requestsTo(http.MethodPut, "/flows/"+flow.String())[0])
	if len(sent) != 1 || sent["role"] != "function" {
		t.Errorf("sent %v, want only role=function", sent)
	}
}

func TestFlowRoleSetTestSendsOnlyTheRole(t *testing.T) {
	flow := idFor("1")
	stub := newAPIStub(t)
	stub.on(http.MethodPut, "/flows/"+flow.String(), http.StatusOK, sampleFlow(flow, "Login", nil))

	stdout, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "role", flow.String(), "--set", "test")

	if err != nil || stdout != "test\n" {
		t.Errorf("stdout = %q, err = %v", stdout, err)
	}
	sent := bodyOf(t, stub.requestsTo(http.MethodPut, "/flows/"+flow.String())[0])
	if len(sent) != 1 || sent["role"] != "test" {
		t.Errorf("sent %v, want only role=test", sent)
	}
}

func TestFlowRoleSetAutomation(t *testing.T) {
	flow := idFor("1")
	deploy := sampleFlow(flow, "Deploy", nil)
	deploy.Role = api.Automation
	stub := newAPIStub(t)
	stub.on(http.MethodPut, "/flows/"+flow.String(), http.StatusOK, deploy)

	stdout, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "role", flow.String(), "--set", "automation")

	sent := bodyOf(t, stub.requestsTo(http.MethodPut, "/flows/"+flow.String())[0])
	if err != nil || stdout != "automation\n" || len(sent) != 1 || sent["role"] != "automation" {
		t.Errorf("stdout %q, err %v, sent %v", stdout, err, sent)
	}
}

// Both commands that can change a role name the monitors, and send the confirmation
// only when the caller gives it.
func TestARoleThatLeavesMonitorsNeedsAConfirmation(t *testing.T) {
	flow := idFor("1").String()
	file := writeTemp(t, "deploy.json", `{"role":"automation"}`)
	for name, args := range map[string][]string{
		"role":   {"role", flow, "--set", "automation"},
		"update": {"update", flow, "-f", file, "--json"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newAPIStub(t)
			stub.on(http.MethodPut, "/flows/"+flow, http.StatusConflict, map[string]any{"errors": []any{map[string]any{
				"code": "FLOW_LEAVES_MONITORS", "message": "monitors pick this flow",
				"metadata": map[string]any{"monitors": []any{
					map[string]any{"id": "mon-1", "name": "Nightly"}, map[string]any{"id": "mon-2", "name": "Hourly"},
				}},
			}}})

			_, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", args...)

			for _, want := range []string{"mon-1  Nightly", "mon-2  Hourly", "--confirm-leave-monitors"} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("error %v lacks %q", err, want)
				}
			}

			stub.on(http.MethodPut, "/flows/"+flow, http.StatusOK, sampleFlow(idFor("1"), "Deploy", nil))
			_, _, err = execute(t, newFlowCmd(stub.tableState(t)), "", append(args, "--confirm-leave-monitors")...)

			puts := stub.requestsTo(http.MethodPut, "/flows/"+flow)
			if err != nil || len(puts) != 2 {
				t.Fatalf("err %v, %d updates", err, len(puts))
			}
			if _, sent := bodyOf(t, puts[0])["confirm_leave_monitors"]; sent {
				t.Error("the first update confirms what nobody confirmed")
			}
			if bodyOf(t, puts[1])["confirm_leave_monitors"] != true {
				t.Errorf("the second update sent %s", puts[1].body)
			}
		})
	}
}

func TestConfirmLeaveMonitorsNeedsANewRole(t *testing.T) {
	flow := idFor("1").String()
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"role":           {[]string{"role", flow}, "only applies with --set"},
		"update by flag": {[]string{"update", flow, "--name", "x"}, "only applies with a -f file that has a role"},
		"file with no role": {
			[]string{"update", flow, "-f", writeTemp(t, "flow.json", `{"name":"x"}`), "--json"},
			"only applies with a -f file that has a role",
		},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newAPIStub(t)

			_, _, err := execute(
				t, newFlowCmd(stub.tableState(t)), "", append(tc.args, "--confirm-leave-monitors")...)

			if err == nil || !strings.Contains(err.Error(), tc.want) || stub.requestCount() != 0 {
				t.Errorf("err %v, %d requests", err, stub.requestCount())
			}
		})
	}
}

func TestFlowRoleRejectsAnUnknownRoleBeforeAnyRequest(t *testing.T) {
	for _, value := range []string{"library", "Function", "module", "standalone", ""} {
		t.Run(value, func(t *testing.T) {
			stub := newAPIStub(t)

			_, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "role", idFor("1").String(), "--set", value)

			want := `invalid role "` + value + `"; must be "test", "function" or "automation"`
			if err == nil || err.Error() != want || stub.requestCount() != 0 {
				t.Errorf("err = %v, %d requests", err, stub.requestCount())
			}
		})
	}
}

func TestFlowRolePrintsTheIDAndRoleAsJSON(t *testing.T) {
	flow := idFor("1")
	stub := newAPIStub(t)
	stub.on(http.MethodGet, "/flows/"+flow.String(), http.StatusOK, moduleFlow("Login"))
	stub.on(http.MethodPut, "/flows/"+flow.String(), http.StatusOK, sampleFlow(flow, "Login", nil))
	state := stub.state(t)
	state.OutputFormat = "json"

	for _, args := range [][]string{
		{"role", flow.String()},
		{"role", flow.String(), "--set", "test"},
	} {
		stdout, _, err := execute(t, newFlowCmd(state), "", args...)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]string
		if err := json.Unmarshal([]byte(stdout), &got); err != nil || len(got) != 2 || got["id"] != flow.String() {
			t.Fatalf("%v: stdout %q, err %v", args, stdout, err)
		}
		want := "function"
		if len(args) > 2 {
			want = "test"
		}
		if got["role"] != want {
			t.Errorf("%v: role = %q, want %q", args, got["role"], want)
		}
	}
}

func TestFlowRoleRejectsAnArgumentThatIsNotAFlowID(t *testing.T) {
	stub := newAPIStub(t)

	_, _, err := execute(t, newFlowCmd(stub.tableState(t)), "", "role", "login")

	if err == nil || !strings.Contains(err.Error(), "is not a flow id") || stub.requestCount() != 0 {
		t.Errorf("err = %v, %d requests", err, stub.requestCount())
	}
}
