package commands

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const noRunnerOnlineMessage = "No self-hosted runner labelled gpu is online"

// selfHostedExecution is an execution as the API sends it: a map, so a test can
// send a field or a code the generated client does not know, or leave one out.
func selfHostedExecution(t *testing.T, fields map[string]any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(launchResponse(false).Execution)
	if err != nil {
		t.Fatal(err)
	}
	var execution map[string]any
	if err := json.Unmarshal(encoded, &execution); err != nil {
		t.Fatal(err)
	}
	execution["runner_type"] = "self_hosted"
	maps.Copy(execution, fields)
	return execution
}

func waitingFor(code string, labels ...string) map[string]any {
	return map[string]any{"waiting_reason": map[string]any{"code": code, "runner_labels": labels}}
}

// executionCommands are the commands that print one execution, each with the
// response that carries it.
var executionCommands = []struct {
	name   string
	args   []string
	method string
	path   string
	status int
	body   func(execution map[string]any) any
}{
	{
		name:   "launch accepted",
		args:   []string{"flows", "launch", flowUUID().String(), "--runner", "self_hosted"},
		method: http.MethodPost, path: "/flows/" + flowUUID().String() + "/launch", status: http.StatusAccepted,
		body: func(execution map[string]any) any { return map[string]any{"execution": execution} },
	},
	{
		name:   "launch completed",
		args:   []string{"flows", "launch", flowUUID().String(), "--runner", "self_hosted", "--wait", "5"},
		method: http.MethodPost, path: "/flows/" + flowUUID().String() + "/launch", status: http.StatusOK,
		body: func(execution map[string]any) any { return map[string]any{"execution": execution} },
	},
	{
		name:   "execution view",
		args:   []string{"flows", "execution", "view", flowUUID().String(), executionUUID().String()},
		method: http.MethodGet, status: http.StatusOK,
		path: "/flows/" + flowUUID().String() + "/executions/" + executionUUID().String(),
		body: func(execution map[string]any) any { return execution },
	},
}

func reasonLines(stdout string) []string {
	lines := []string{}
	for line := range strings.SplitSeq(stdout, "\n") {
		if strings.HasPrefix(line, "Waiting:") || strings.HasPrefix(line, "Error:") {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestAnExecutionSaysWhyItWaitsOrFailed(t *testing.T) {
	cases := []struct {
		name   string
		fields map[string]any
		want   []string
	}{
		{"absent", nil, []string{}},
		{
			"one label", waitingFor("NO_RUNNER_ONLINE", "gpu"),
			[]string{"Waiting: no online self-hosted runner has the label this run needs: gpu"},
		},
		{
			"several labels", waitingFor("NO_RUNNER_ONLINE", "dev-network", "gpu"),
			[]string{"Waiting: no online self-hosted runner has all the labels this run needs: dev-network, gpu"},
		},
		{
			"default", waitingFor("NO_RUNNER_ONLINE", "default"),
			[]string{"Waiting: no online self-hosted runner has the label this run needs: default " +
				"(a runner started without labels has it)"},
		},
		{"unknown code", waitingFor("RUNNERS_PAUSED", "gpu"), []string{"Waiting: RUNNERS_PAUSED"}},
		{
			"failed run",
			map[string]any{
				"status": "failed", "error_code": "NO_RUNNER_ONLINE", "error_message": noRunnerOnlineMessage,
			},
			[]string{"Error: " + noRunnerOnlineMessage},
		},
	}
	for _, command := range executionCommands {
		for _, tc := range cases {
			t.Run(command.name+"/"+tc.name, func(t *testing.T) {
				stub := newAPIStub(t)
				stub.on(command.method, command.path, command.status, command.body(selfHostedExecution(t, tc.fields)))
				isolateCLIEnvironment(t, stub.server.URL)

				stdout, stderr, code := runCLI(t, command.args...)

				if code != exitSuccess {
					t.Fatalf("exit code %d, stderr %q", code, stderr)
				}
				if got := reasonLines(stdout); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("printed %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// TestAnExecutionInJSONIsTheAPIResponse pins what the deploy gates of Echopoint and
// Anchor read: the response, nothing added, and exit code 0 whatever the run's state.
func TestAnExecutionInJSONIsTheAPIResponse(t *testing.T) {
	cases := map[string]map[string]any{
		"absent":       nil,
		"waiting":      waitingFor("NO_RUNNER_ONLINE", "gpu"),
		"unknown code": waitingFor("RUNNERS_PAUSED", "gpu"),
		"failed run": {
			"status": "failed", "error_code": "NO_RUNNER_ONLINE", "error_message": noRunnerOnlineMessage,
		},
	}
	for _, command := range executionCommands {
		for name, fields := range cases {
			t.Run(command.name+"/"+name, func(t *testing.T) {
				body := command.body(selfHostedExecution(t, fields))
				stub := newAPIStub(t)
				stub.on(command.method, command.path, command.status, body)
				isolateCLIEnvironment(t, stub.server.URL)

				stdout, stderr, code := runCLI(t, append(command.args, "-o", "json")...)

				if code != exitSuccess || stderr != "" {
					t.Fatalf("exit code %d, stderr %q", code, stderr)
				}
				want, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(decodedJSON(t, stdout), decodedJSON(t, string(want))) {
					t.Errorf("printed %s\nwant %s", stdout, want)
				}
			})
		}
	}
}

func decodedJSON(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, text)
	}
	return value
}
