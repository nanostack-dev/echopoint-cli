package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"

	"echopoint-cli/internal/output"
)

func TestParseStepValues(t *testing.T) {
	values, err := parseStepValues([]string{
		"signup.email=a@b.test", "order.total=1200", "order.paid=true", `cart.items={"a":[1,2]}`,
		`name.quoted="x y"`, "name.empty=", "eq.expr=a=b", "dotted.path.leaf=1", "n.big=12345678901234567890",
	}, "--value", false)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(values)
	want := `{"cart":{"items":{"a":[1,2]}},"dotted":{"path.leaf":1},"eq":{"expr":"a=b"},` +
		`"n":{"big":12345678901234567890},"name":{"empty":"","quoted":"x y"},` +
		`"order":{"paid":true,"total":1200},"signup":{"email":"a@b.test"}}`
	if string(encoded) != want {
		t.Fatalf("values = %s\nwant     %s", encoded, want)
	}
}

func TestParseStepValuesKeepsInvalidJSONAsTheTypedText(t *testing.T) {
	for _, raw := range []string{`1]`, `{"x":1}}`, `true}`, `1 2`, `{"x":`} {
		values, err := parseStepValues([]string{"a.b=" + raw}, "--value", false)
		if err != nil || values["a"]["b"] != raw {
			t.Errorf("--value a.b=%s gave %#v, %v", raw, values["a"]["b"], err)
		}
	}
}

func TestParseStepValuesKeepsASecretAString(t *testing.T) {
	values, err := parseStepValues([]string{"login.token=12345", "login.flag=true"}, "--secret-value", true)
	if err != nil {
		t.Fatal(err)
	}
	if values["login"]["token"] != "12345" || values["login"]["flag"] != "true" {
		t.Fatalf("secret values must stay strings: %v", values)
	}
}

func TestParseStepValuesRejectsABadPairWithoutLeakingASecret(t *testing.T) {
	for _, pair := range []string{"novalue", "nodot=1", ".out=1", "node.=1"} {
		if _, err := parseStepValues([]string{pair}, "--value", false); err == nil {
			t.Errorf("%q should be refused", pair)
		}
	}
	_, err := parseStepValues([]string{"s3cr3t"}, "--secret-value", true)
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("a secret must not appear in the error: %v", err)
	}
}

func TestBuildStepRunRequest(t *testing.T) {
	request, err := buildStepRunRequest("dev", []string{"a.b=1"}, []string{"c.d=x"}, "rollback")
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(request)
	want := `{"environment_key":"dev","ephemeral_job_version":1,"runner_type":"ephemeral",` +
		`"secret_values":{"c":{"d":"x"}},"values":{"a":{"b":1}},"writes":"rollback"}`
	if string(encoded) != want {
		t.Fatalf("request = %s\nwant      %s", encoded, want)
	}

	bare, _ := buildStepRunRequest("", nil, nil, "")
	encoded, _ = json.Marshal(bare)
	if string(encoded) != `{"ephemeral_job_version":1,"runner_type":"ephemeral"}` {
		t.Fatalf("bare request = %s", encoded)
	}
	if _, err := buildStepRunRequest("", nil, nil, "maybe"); err == nil {
		t.Fatal("an unknown --writes must be refused")
	}
	if _, err := buildStepRunRequest("", []string{"a.b=1"}, []string{"a.b=2"}, ""); err == nil {
		t.Fatal("a key given as value and secret value must be refused")
	}
}

func TestStepRunAPIErrorMessages(t *testing.T) {
	body := func(code, message string, metadata map[string]any) []byte {
		encoded, _ := json.Marshal(map[string]any{"errors": []map[string]any{
			{"code": code, "message": message, "metadata": metadata},
		}})
		return encoded
	}
	tests := []struct {
		status int
		body   []byte
		want   []string
	}{
		{400, body("STEP_RUN_INPUT_MISSING", "Step find reads signup.email.", nil),
			[]string{"signup.email", "--value node.output=value", "STEP_RUN_INPUT_MISSING"}},
		{409, body("DATABASE_WRITES_NOT_ALLOWED", "The connection does not allow writes.", nil),
			[]string{"--writes none", "DATABASE_WRITES_NOT_ALLOWED"}},
		{409, body("RUNNER_UPGRADE_REQUIRED", "Needs postgres_rollback.", nil),
			[]string{"echopoint update", "RUNNER_UPGRADE_REQUIRED"}},
		{429, body("STEP_RUN_RATE_LIMITED", "At most 10.", map[string]any{"retry_after_seconds": 42}),
			[]string{"try again in 42 s", "429"}},
		{404, body("NOT_FOUND", "Flow not found.", nil), []string{"Flow not found.", "404 NOT_FOUND"}},
		{502, []byte("bad gateway"), []string{"status 502", "bad gateway"}},
	}
	for _, tc := range tests {
		got := stepRunAPIError(tc.status, nil, tc.body)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("status %d: %q lacks %q", tc.status, got, want)
			}
		}
	}
	header := http.Header{"Retry-After": {"7"}}
	got := stepRunAPIError(429, &http.Response{Header: header}, body("STEP_RUN_RATE_LIMITED", "At most 10.", nil))
	if !strings.Contains(got, "try again in 7 s") {
		t.Errorf("Retry-After header not used: %q", got)
	}
}

func TestBuildStepResultFromJobShowsPostgresRowsAndRollback(t *testing.T) {
	postgres := &node.PostgresExecutionResult{
		RowsAffected: 1, Rows: []any{map[string]any{"id": 1}}, Command: "UPDATE", RolledBack: true,
	}
	postgres.NodeID, postgres.NodeType = "find", "postgres"
	postgres.Outputs = map[string]any{"count": 1}
	result := buildStepResultFromJob("flow", "exec", "find", jobrunner.Result{
		Status: statusCompleted,
		Execution: &spi.FlowExecutionResult{
			ExecutionResults: map[string]spi.AnyResult{"find": postgres}, Success: true,
		},
	})
	if !result.Success || result.ExitCode != exitSuccess {
		t.Fatalf("result = %+v", result)
	}
	want := map[string]any{
		"command": "UPDATE", "rows_affected": float64(1), "rows_truncated": false, "rolled_back": true,
		"rows": []any{map[string]any{"id": float64(1)}},
	}
	if !reflect.DeepEqual(result.Output, want) {
		t.Fatalf("output = %#v\nwant     %#v", result.Output, want)
	}
	if result.Outputs["count"] != float64(1) {
		t.Fatalf("outputs = %v", result.Outputs)
	}
	var out bytes.Buffer
	writeStepSummary(&out, result)
	for _, line := range []string{"Step find: completed", "rolled_back: true", `rows: [{"id":1}]`} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("summary lacks %q:\n%s", line, out.String())
		}
	}
}

func TestBuildStepResultFromJobShowsARedisReplyAndAFailure(t *testing.T) {
	message := "boom"
	redis := &node.RedisExecutionResult{Command: "GET", Reply: "v"}
	redis.NodeID, redis.NodeType, redis.ErrorMsg = "cache", "redis", &message
	result := buildStepResultFromJob("flow", "exec", "cache", jobrunner.Result{
		Status: statusCompleted,
		Execution: &spi.FlowExecutionResult{
			ExecutionResults: map[string]spi.AnyResult{"cache": redis}, Success: false,
		},
	})
	if result.Success || result.ExitCode != exitFlowFailed || result.Output["reply"] != "v" ||
		result.ErrorMessage == nil || *result.ErrorMessage != "boom" {
		t.Fatalf("result = %+v", result)
	}
}

// fakeStepServer serves runFlowStep, then the claim and the Job reports.
type fakeStepServer struct {
	mu      sync.Mutex
	path    string
	body    map[string]any
	claimed int
	server  *httptest.Server
}

func newFakeStepServer(t *testing.T, status int, response any) *fakeStepServer {
	t.Helper()
	fake := &fakeStepServer{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/runs") {
			fake.mu.Lock()
			fake.path = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&fake.body)
			fake.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(response)
			return
		}
		if strings.Contains(r.URL.Path, "/claim") {
			fake.mu.Lock()
			fake.claimed++
			fake.mu.Unlock()
		}
		if !serveFakeJobRequest(w, r) {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func runStepCommand(t *testing.T, state *AppState, args ...string) (string, error) {
	t.Helper()
	cmd := newStepRunCmd(state)
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), err
}

func exitOf(err error) int {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		return coded.ExitCode()
	}
	return -1
}

func TestIntegration_StepRunPostsAnEphemeralStepRunThenClaimsAndReports(t *testing.T) {
	fake := newFakeStepServer(t, http.StatusAccepted, launchResponse(false))
	state := makeState(t, "test-api-key", "", fake.server.URL)
	state.OutputFormat = output.FormatJSON

	stdout, err := runStepCommand(t, state, flowUUID().String(), "wait",
		"--env", "dev", "--value", "signup.email=a@b.test", "--secret-value", "login.token=t0k", "--writes", "rollback")
	if exitOf(err) != exitSuccess {
		t.Fatalf("exit = %d, err = %v, stdout = %s", exitOf(err), err, stdout)
	}
	if want := "/flows/" + flowUUID().String() + "/nodes/wait/runs"; !strings.HasSuffix(fake.path, want) {
		t.Errorf("posted to %s, want suffix %s", fake.path, want)
	}
	if fake.body["runner_type"] != "ephemeral" || fake.body["ephemeral_job_version"] != float64(1) ||
		fake.body["environment_key"] != "dev" || fake.body["writes"] != "rollback" {
		t.Errorf("body = %v", fake.body)
	}
	values, _ := fake.body["values"].(map[string]any)
	secrets, _ := fake.body["secret_values"].(map[string]any)
	if !reflect.DeepEqual(values, map[string]any{"signup": map[string]any{"email": "a@b.test"}}) ||
		!reflect.DeepEqual(secrets, map[string]any{"login": map[string]any{"token": "t0k"}}) {
		t.Errorf("values = %v, secrets = %v", values, secrets)
	}
	if fake.claimed != 1 {
		t.Errorf("the Job was claimed %d times", fake.claimed)
	}
	var result StepRunResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("stdout is not the result: %v\n%s", err, stdout)
	}
	if !result.Success || result.NodeID != "wait" || result.Status != statusCompleted ||
		result.ExecutionID != executionUUID().String() {
		t.Errorf("result = %+v", result)
	}
	if strings.Contains(stdout, "t0k") {
		t.Error("a secret value reached the output")
	}
}

func TestIntegration_StepRunTableOutputHasTheStatus(t *testing.T) {
	fake := newFakeStepServer(t, http.StatusAccepted, launchResponse(false))
	state := makeState(t, "test-api-key", "", fake.server.URL)
	stdout, err := runStepCommand(t, state, flowUUID().String(), "wait")
	if exitOf(err) != exitSuccess || !strings.Contains(stdout, "Step wait: completed") {
		t.Fatalf("exit = %d, stdout = %q, err = %v", exitOf(err), stdout, err)
	}
	if _, present := fake.body["writes"]; present {
		t.Error("without --writes the API picks the mode: none must be sent")
	}
}

func TestIntegration_StepRunMapsRefusalsToErrorExitAndNeverClaims(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		meta   map[string]any
		want   string
	}{
		{http.StatusConflict, "DATABASE_WRITES_NOT_ALLOWED", nil, "--writes none"},
		{http.StatusTooManyRequests, "STEP_RUN_RATE_LIMITED", map[string]any{"retry_after_seconds": 30}, "try again in 30 s"},
		{http.StatusBadRequest, "STEP_RUN_INPUT_MISSING", nil, "--value node.output=value"},
	} {
		fake := newFakeStepServer(t, tc.status, map[string]any{"errors": []map[string]any{
			{"code": tc.code, "message": "refused", "metadata": tc.meta},
		}})
		state := makeState(t, "test-api-key", "", fake.server.URL)
		state.OutputFormat = output.FormatJSON
		stdout, err := runStepCommand(t, state, flowUUID().String(), "wait")
		if exitOf(err) != exitError || fake.claimed != 0 {
			t.Errorf("%s: exit = %d, claimed = %d", tc.code, exitOf(err), fake.claimed)
		}
		var result StepRunResult
		_ = json.Unmarshal([]byte(stdout), &result)
		if result.ErrorMessage == nil || !strings.Contains(*result.ErrorMessage, tc.want) {
			t.Errorf("%s: result = %+v (stdout %s)", tc.code, result, stdout)
		}
	}
}

func TestIntegration_StepRunCommitAsksBeforeKeepingWrites(t *testing.T) {
	fake := newFakeStepServer(t, http.StatusAccepted, launchResponse(false))
	state := makeState(t, "test-api-key", "", fake.server.URL)
	state.IsTerminal = func() bool { return false }
	_, err := runStepCommand(t, state, flowUUID().String(), "wait", "--writes", "commit")
	if exitOf(err) != exitError || fake.path != "" {
		t.Fatalf("a non-interactive commit must refuse before any request: exit = %d, path = %q",
			exitOf(err), fake.path)
	}

	state.AssumeYes = true
	_, err = runStepCommand(t, state, flowUUID().String(), "wait", "--writes", "commit")
	if exitOf(err) != exitSuccess {
		t.Fatalf("--yes must run it: %v", err)
	}
	if fake.body["writes"] != "commit" {
		t.Errorf("body = %v", fake.body)
	}

	state.AssumeYes = false
	state.IsTerminal = func() bool { return true }
	cmd := newStepRunCmd(state)
	cmd.SetIn(strings.NewReader("n\n"))
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	fake.path = ""
	cmd.SetArgs([]string{flowUUID().String(), "wait", "--writes", "commit"})
	if err = cmd.Execute(); exitOf(err) != exitCancelled || fake.path != "" {
		t.Fatalf("declining must cancel before any request: exit = %d, path = %q", exitOf(err), fake.path)
	}
}

func TestStepRunRejectsABadArgumentBeforeAnyRequest(t *testing.T) {
	fake := newFakeStepServer(t, http.StatusAccepted, launchResponse(false))
	state := makeState(t, "test-api-key", "", fake.server.URL)
	for _, args := range [][]string{
		{"not-a-uuid", "wait"},
		{flowUUID().String(), "wait", "--value", "novalue"},
		{flowUUID().String(), "wait", "--writes", "maybe"},
	} {
		if _, err := runStepCommand(t, state, args...); exitOf(err) != exitError {
			t.Errorf("%v: exit = %d", args, exitOf(err))
		}
	}
	if fake.path != "" {
		t.Errorf("a request was sent: %s", fake.path)
	}
	if _, err := runStepCommand(t, state, flowUUID().String()); err == nil {
		t.Error("the node id is required")
	}
}

func TestStepRunEnvIsAnAliasOfEnvironment(t *testing.T) {
	cmd := newStepRunCmd(makeState(t, "k", "", "http://localhost"))
	if err := cmd.ParseFlags([]string{"--env", "dev"}); err != nil {
		t.Fatal(err)
	}
	if value, _ := cmd.Flags().GetString("environment"); value != "dev" {
		t.Fatalf("environment = %q", value)
	}
}
