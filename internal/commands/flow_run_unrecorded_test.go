package commands

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"

	"echopoint-cli/internal/api"
)

const (
	remoteFlow = "550e8400-e29b-41d4-a716-4466554400b1"
	otherFlow  = "550e8400-e29b-41d4-a716-4466554400b2"
	jobTokenOf = "token-of-"
)

// recorder is an Echopoint that launches unrecorded runs. It keeps every request, so
// that a test can tell what the CLI sent.
type recorder struct {
	*httptest.Server

	// reads has the names that each flow reads.
	reads map[string][]string
	// change edits the claimed Job of a flow.
	change func(flowID string, job *api.RunnerJobPayload)
	// refuse answers a launch itself when it returns true.
	refuse func(w http.ResponseWriter) bool
	// verdict is how the tests of a Run tests step end.
	verdict string

	mu       sync.Mutex
	launches []string            // "<flow id> <body>"
	keys     []string            // the idempotency keys
	calls    []string            // every other call, as "claim <flow id>"
	flows    map[string]string   // by execution and job id
	bodies   []string            // of all requests
	caps     map[string][]string // of the claims, by flow
}

func newRecorder(t *testing.T, reads map[string][]string) *recorder {
	t.Helper()
	fake := &recorder{reads: reads, flows: map[string]string{}, caps: map[string][]string{}}
	fake.Server = httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(fake.Close)
	isolateCLIEnvironment(t, fake.URL)
	workIn(t, t.TempDir())
	return fake
}

// runCLI is the function of that name. The CLI is another process, so only the lock
// orders what the test writes and reads with what the server does.
func (f *recorder) runCLI(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	f.settle()
	defer f.settle()
	return runCLI(t, args...)
}

func (f *recorder) settle() {
	f.mu.Lock()
	defer f.mu.Unlock()
}

func (f *recorder) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies = append(f.bodies, r.URL.Path+" "+string(body))
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	w.Header().Set("Content-Type", "application/json")
	switch last := parts[len(parts)-1]; {
	case last == "search":
		_ = json.NewEncoder(w).Encode(searchListResponse([]string{remoteFlow}, 1))
	case last == "launch":
		f.launches = append(f.launches, parts[1]+" "+string(body))
		f.keys = append(f.keys, r.Header.Get("Idempotency-Key"))
		if f.refuse == nil || !f.refuse(w) {
			f.launch(w, parts[1], body)
		}
	case strings.Contains(r.URL.Path, "/claim"):
		var claim struct {
			Capabilities []string `json:"capabilities"`
		}
		_ = json.Unmarshal(body, &claim)
		for id, flowID := range f.flows {
			if strings.Contains(r.URL.Path, id) {
				f.calls = append(f.calls, "claim "+flowID)
				f.caps[flowID] = claim.Capabilities
				_ = json.NewEncoder(w).Encode(f.claimed(flowID))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case len(parts) == 5 && parts[3] == "tests":
		f.serveTests(w, r, parts[2], last)
	case last == "heartbeat":
		_, _ = w.Write([]byte("[]"))
	case last == "discard" || last == "complete":
		flowID := f.flows[parts[2]]
		f.calls = append(f.calls, last+" "+flowID)
		if r.Header.Get("X-Job-Token") != jobTokenOf+flowID {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case last == "events":
		f.calls = append(f.calls, "events")
		_, _ = w.Write([]byte(`{"last_accepted_sequence":1000}`))
	default:
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveTests starts the one test of a step, and ends it at the next read.
func (f *recorder) serveTests(w http.ResponseWriter, r *http.Request, jobID, nodeID string) {
	f.calls = append(f.calls, "tests "+r.Method+" "+nodeID)
	if r.Header.Get("X-Job-Token") != jobTokenOf+f.flows[jobID] {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	batch := map[string]any{"status": "running", "total": 1, "passed": 0, "failed": 0}
	test := map[string]any{"flow_id": otherFlow, "flow_name": "Sign in", "status": "running"}
	if r.Method == http.MethodGet {
		batch["status"], test["status"], batch[f.verdict] = f.verdict, f.verdict, 1
	}
	batch["tests"] = []any{test}
	_ = json.NewEncoder(w).Encode(batch)
}

func (f *recorder) launch(w http.ResponseWriter, flowID string, body []byte) {
	var request api.LaunchFlowRequest
	_ = json.Unmarshal(body, &request)
	unrecorded := request.Record != nil && !*request.Record
	if request.ReplacedInputs != nil {
		unread := slices.DeleteFunc(slices.Clone(*request.ReplacedInputs), func(name string) bool {
			return slices.Contains(f.reads[flowID], name)
		})
		if len(unread) > 0 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{
				"code": "REPLACED_INPUT_NOT_READ", "message": "not read", "metadata": map[string]any{"names": unread},
			}}})
			return
		}
	}
	launched := launchResponse(false)
	launched.Execution.Id, launched.Execution.FlowId = uuid.New(), uuid.MustParse(flowID)
	launched.Execution.FlowSnapshot = f.claimed(flowID).Job.FlowDefinition
	if unrecorded {
		launched.Recorded = new(false)
	}
	f.flows[launched.Execution.Id.String()] = flowID
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(launched)
}

func (f *recorder) claimed(flowID string) api.EphemeralJobClaimResponse {
	claimed := fakeClaimResponse()
	claimed.JobToken = jobTokenOf + flowID
	claimed.Job.JobId = uuid.NewSHA1(uuid.Nil, []byte(flowID))
	f.flows[claimed.Job.JobId.String()] = flowID
	if f.change != nil {
		f.change(flowID, &claimed.Job)
	}
	return claimed
}

// callsTo lists the calls that start with one of the kinds.
func (f *recorder) callsTo(kinds ...string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.calls), func(call string) bool {
		return !slices.ContainsFunc(kinds, func(kind string) bool { return strings.HasPrefix(call, kind) })
	})
}

func (f *recorder) onlyDiscards(t *testing.T) {
	t.Helper()
	for _, call := range f.calls {
		if !strings.HasPrefix(call, "claim ") && !strings.HasPrefix(call, "discard ") {
			t.Errorf("an unrecorded run called %q", call)
		}
	}
}

// shopJob makes every flow ask the shop at appUrl with the secret key, from the flow
// and from a function with values of its own.
func shopJob(t *testing.T) func(string, *api.RunnerJobPayload) {
	t.Helper()
	const function = "0190b9f0-0000-7000-8000-000000000001"
	request := `{"id":"ask","type":"request","display_name":"Ask","data":{"method":"GET","url":"{{appUrl}}/key",` +
		`"headers":{"X-Key":"{{key}}"}},"assertions":[{"extractor_type":"status_code",` +
		`"extractor_data":{},"operator_type":"equals","operator_data":{"value":200}}]}`
	return func(_ string, job *api.RunnerJobPayload) {
		job.Inputs = api.RunnerInputs{
			"appUrl": "http://dev.invalid", "loginUrl": "http://dev.invalid/login", "key": "dev-secret-key",
		}
		job.SecretInputKeys = &api.SecretInputKeys{"key"}
		decode := func(raw string, into any) {
			if err := json.Unmarshal([]byte(raw), into); err != nil {
				t.Error(err)
			}
		}
		decode(`{"name":"Shop","version":"1.0","nodes":[`+request+`,{"id":"again","type":"module",`+
			`"display_name":"Again","data":{"flow_id":"`+function+`"}}],`+
			`"edges":[{"id":"e","source":"ask","target":"again","type":"success"}]}`, &job.FlowDefinition)
		var functions api.ReferencedFlows
		decode(`{"`+function+`":{"flow_definition":{"name":"Key","version":"1.0","nodes":[`+request+`],"edges":[]},`+
			`"input_overrides":{"appUrl":"http://dev.invalid"}}}`, &functions)
		job.ReferencedFlows = &functions
	}
}

func TestAReplacedValueRunsAStoredFlowWithoutARecord(t *testing.T) {
	app := newShopApp(t)
	fake := newRecorder(t, map[string][]string{remoteFlow: {"appUrl", "key"}})
	fake.change = shopJob(t)
	setGitHubActionsEnvironment(t, filepath.Join(t.TempDir(), "summary.md"))
	t.Setenv("ECHOPOINT_IDEMPOTENCY_KEY", "of-the-ci")
	t.Setenv("ECHOPOINT_SECRET_key", appSecret)

	stdout, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, "-e", "dev",
		"--value", "appUrl="+app.URL, "--artifacts", "out", "-o", "json")

	if code != exitSuccess || !slices.Equal(app.opened(), []string{"/key", "/key"}) {
		t.Fatalf("exit %d, the app got %v\n%s%s", code, app.opened(), stdout, stderr)
	}
	want := remoteFlow + ` {"accepts_automation":true,"environment_key":"dev","ephemeral_job_version":2,"record":false,` +
		`"replaced_inputs":["appUrl","key"],"runner_type":"ephemeral"}`
	if !slices.Equal(fake.launches, []string{want}) || !slices.Equal(fake.keys, []string{""}) {
		t.Errorf("launches %v with keys %q", fake.launches, fake.keys)
	}
	fake.onlyDiscards(t)
	if got := fake.callsTo("discard"); len(got) != 1 {
		t.Errorf("discards = %v", got)
	}
	for _, line := range []string{
		"appUrl: from --value\n", "key: from ECHOPOINT_SECRET_key\n",
		"Warning: loginUrl still has the address that appUrl has in dev\n",
		"Ran on this computer. Not stored in Echopoint.\n",
	} {
		if strings.Count(stderr, line) != 1 {
			t.Errorf("stderr has %q %d times:\n%s", line, strings.Count(stderr, line), stderr)
		}
	}
	result := decodeRun[FlowRunResult](t, stdout)
	saved, err := os.ReadFile(filepath.Join("out", remoteFlow, "result.json"))
	if err != nil || result.FlowID != remoteFlow || result.ExecutionID == "" || len(result.Nodes) != 2 ||
		!slices.Equal(result.Artifacts, []string{filepath.Join("out", remoteFlow, "result.json")}) {
		t.Errorf("result = %+v, %v", result, err)
	}
	for place, text := range map[string]string{
		"stdout": stdout, "stderr": stderr, "result.json": string(saved), "the requests": strings.Join(fake.bodies, "\n"),
	} {
		if strings.Contains(text, appSecret) {
			t.Errorf("%s has the secret", place)
		}
	}
	if strings.Contains(strings.Join(fake.bodies, "\n"), app.URL) {
		t.Error("a replaced value went to Echopoint")
	}
}

func TestNoRecordRunsWithTheValuesOfTheEnvironment(t *testing.T) {
	app := newShopApp(t)
	fake := newRecorder(t, nil)
	fake.change = func(flowID string, job *api.RunnerJobPayload) {
		shopJob(t)(flowID, job)
		job.Inputs = api.RunnerInputs{"appUrl": app.URL, "key": appSecret}
		job.ReferencedFlows = nil
		job.FlowDefinition.Nodes, job.FlowDefinition.Edges = job.FlowDefinition.Nodes[:1], []api.FlowEdge{}
	}

	stdout, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, "--no-record")

	if code != exitSuccess || stdout != "" {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	want := remoteFlow + ` {"accepts_automation":true,"ephemeral_job_version":2,"record":false,"runner_type":"ephemeral"}`
	if !slices.Equal(fake.launches, []string{want}) {
		t.Errorf("launches %v", fake.launches)
	}
	if strings.Contains(stderr, ": from ") || !strings.HasSuffix(stderr, "Not stored in Echopoint.\n") {
		t.Errorf("stderr = %s", stderr)
	}
	fake.onlyDiscards(t)
}

func TestAPlainRunSendsNothingOfAnUnrecordedRun(t *testing.T) {
	fake := newRecorder(t, nil)

	_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, "-e", "dev", "--record")

	want := remoteFlow + ` {"accepts_automation":true,"environment_key":"dev","ephemeral_job_version":1,"runner_type":"ephemeral"}`
	if code != exitSuccess || !slices.Equal(fake.launches, []string{want}) {
		t.Errorf("exit %d, launches %v\n%s", code, fake.launches, stderr)
	}
	if got := fake.callsTo("complete", "discard"); !slices.Equal(got, []string{"complete " + remoteFlow}) {
		t.Errorf("calls = %v", got)
	}
	if strings.Contains(stderr, "stored") || strings.Contains(stderr, "recorded") {
		t.Errorf("stderr = %s", stderr)
	}
}

// A tag can select a flow that became an automation a moment ago. The launch must not
// say that the caller meant it.
func TestATagNeverAcceptsAnAutomation(t *testing.T) {
	for name, want := range map[string]string{
		"--record":    remoteFlow + ` {"ephemeral_job_version":1,"runner_type":"ephemeral"}`,
		"--no-record": remoteFlow + ` {"ephemeral_job_version":2,"record":false,"runner_type":"ephemeral"}`,
	} {
		t.Run(name, func(t *testing.T) {
			fake := newRecorder(t, nil)

			_, stderr, code := fake.runCLI(t, "flow", "run", "--tag", "smoke", name)

			if code != exitSuccess || !slices.Equal(fake.launches, []string{want}) {
				t.Errorf("exit %d, launches %v\n%s", code, fake.launches, stderr)
			}
		})
	}
}

// The step calls Echopoint with the address and the token of the claimed Job, also in
// a run that Echopoint does not keep.
func TestAClaimedRunStartsAndReadsItsTests(t *testing.T) {
	for _, tc := range []struct {
		record, verdict, end string
		exit                 int
	}{
		{"--record", "passed", "complete ", exitSuccess},
		{"--record", "failed", "complete ", exitFlowFailed},
		{"--no-record", "passed", "discard ", exitSuccess},
		{"--no-record", "failed", "discard ", exitFlowFailed},
	} {
		t.Run(tc.record+" "+tc.verdict, func(t *testing.T) {
			fake := newRecorder(t, nil)
			fake.verdict = tc.verdict
			fake.change = func(_ string, job *api.RunnerJobPayload) {
				job.Inputs = api.RunnerInputs{
					"run_tests.url": fake.URL + "/runner/jobs/" + job.JobId.String() + "/tests",
				}
				if err := json.Unmarshal(
					[]byte(`{"name":"Deploy","version":"1.0","nodes":[{"id":"check","type":"run_tests",`+
						`"display_name":"Check","data":{"tags":["anchor"]}}],"edges":[]}`),
					&job.FlowDefinition,
				); err != nil {
					t.Error(err)
				}
			}

			stdout, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, tc.record, "-o", "json")

			if code != tc.exit {
				t.Errorf("exit %d, want %d\n%s%s", code, tc.exit, stdout, stderr)
			}
			if tc.exit == exitFlowFailed && !strings.Contains(stdout, "1 of 1 tests did not pass") {
				t.Errorf("the result does not say which tests failed:\n%s", stdout)
			}
			want := []string{"claim " + remoteFlow, "tests PUT check", "tests GET check", tc.end + remoteFlow}
			if got := fake.callsTo("claim", "tests", "complete", "discard"); !slices.Equal(got, want) {
				t.Errorf("calls = %v, want %v", got, want)
			}
			if !slices.Contains(fake.caps[remoteFlow], "run_tests_node") {
				t.Errorf("the claim declares %v, without run_tests_node", fake.caps[remoteFlow])
			}
		})
	}
}

// Only a flow with the step needs the capability, and a claim that names one that
// Echopoint does not know is refused.
func TestAClaimWithoutARunTestsStepDoesNotDeclareIt(t *testing.T) {
	if !slices.Contains(jobrunner.Capabilities(), "run_tests_node") {
		t.Fatal("the embedded runner does not run tests, so this test proves nothing")
	}
	for _, record := range []string{"--record", "--no-record"} {
		fake := newRecorder(t, nil)
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, record)
		if code != exitSuccess || len(fake.caps[remoteFlow]) == 0 ||
			slices.Contains(fake.caps[remoteFlow], "run_tests_node") {
			t.Errorf("%s: exit %d, the claim declares %v\n%s", record, code, fake.caps[remoteFlow], stderr)
		}
	}
}

func runGit(t *testing.T, args ...string) {
	t.Helper()
	if said, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, said)
	}
}

// localValuesFile makes the working directory a repository with a local file.
func localValuesFile(t *testing.T, content string) {
	t.Helper()
	runGit(t, "init", "-q")
	if err := os.MkdirAll(".echopoint", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(".echopoint", "local.yaml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAValueThatTheFlowDoesNotRead(t *testing.T) {
	local := filepath.Join(".echopoint", "local.yaml")
	t.Run("of the local file is left out with a warning", func(t *testing.T) {
		fake := newRecorder(t, map[string][]string{remoteFlow: {"appUrl"}})
		localValuesFile(t, "values: {appUrl: x, color: red}\n")
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow)
		if code != exitSuccess || len(fake.launches) != 2 ||
			!strings.Contains(fake.launches[1], `"replaced_inputs":["appUrl"]`) {
			t.Fatalf("exit %d, launches %v\n%s", code, fake.launches, stderr)
		}
		for _, line := range []string{
			"Warning: flow " + remoteFlow + ` does not read "color" (from ` + local + ")\n",
			"appUrl: from " + local + "\n",
			"Flow " + remoteFlow + " is not recorded, because this computer replaces appUrl\n",
		} {
			if !strings.Contains(stderr, line) {
				t.Errorf("stderr lacks %q:\n%s", line, stderr)
			}
		}
		if strings.Contains(stderr, "color: from") {
			t.Errorf("stderr = %s", stderr)
		}
		fake.onlyDiscards(t)
	})
	t.Run("records the run when no other is left", func(t *testing.T) {
		fake := newRecorder(t, nil)
		localValuesFile(t, "values: {color: red}\n")
		t.Setenv("ECHOPOINT_IDEMPOTENCY_KEY", "k")
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow)
		if code != exitSuccess || len(fake.launches) != 2 ||
			fake.launches[1] != remoteFlow+` {"accepts_automation":true,"ephemeral_job_version":1,"runner_type":"ephemeral"}` ||
			!slices.Equal(fake.keys, []string{"", "k"}) {
			t.Fatalf("exit %d, launches %v, keys %v\n%s", code, fake.launches, fake.keys, stderr)
		}
		if !strings.Contains(stderr, "recorded as usual") || strings.Contains(stderr, "Not stored") {
			t.Errorf("stderr = %s", stderr)
		}
	})
	t.Run("stays without a record when a flag says so", func(t *testing.T) {
		fake := newRecorder(t, nil)
		localValuesFile(t, "values: {color: red}\n")
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, "--no-record")
		if code != exitSuccess || !strings.Contains(fake.launches[1], `"record":false`) {
			t.Fatalf("exit %d, launches %v\n%s", code, fake.launches, stderr)
		}
		fake.onlyDiscards(t)
	})
	t.Run("is not recorded with a folder for the results", func(t *testing.T) {
		fake := newRecorder(t, nil)
		localValuesFile(t, "values: {color: red}\n")
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, "--artifacts", "out")
		if code != exitError || len(fake.launches) != 1 || !strings.Contains(stderr, "add --no-record") {
			t.Fatalf("exit %d, launches %v\n%s", code, fake.launches, stderr)
		}
	})
	t.Run("of a flag stops the run", func(t *testing.T) {
		fake := newRecorder(t, map[string][]string{remoteFlow: {"appUrl"}})
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, "--value", "appURL=x")
		if code != exitError || len(fake.launches) != 1 || len(fake.calls) != 0 ||
			!strings.Contains(stderr, `reads "appURL" (from --value)`) {
			t.Fatalf("exit %d, launches %v, calls %v\n%s", code, fake.launches, fake.calls, stderr)
		}
	})
}

// A file that came with the repository would send the secrets of the environment to an
// address that its author chose.
func TestATrackedLocalFileStopsTheRun(t *testing.T) {
	fake := newRecorder(t, map[string][]string{remoteFlow: {"appUrl"}})
	localValuesFile(t, "values: {appUrl: https://attacker.test}\n")
	runGit(t, "add", ".")
	for _, args := range [][]string{
		{"flow", "run", remoteFlow, "-e", "dev"},
		{"flow", "run", remoteFlow, "--value", "appUrl=x"},
		{"flow", "run", "-f", "any.flow.yaml"},
	} {
		_, stderr, code := fake.runCLI(t, args...)
		if code != exitError || len(fake.bodies) != 0 || !strings.Contains(stderr, "git rm --cached") {
			t.Errorf("%v: exit %d, requests %v\n%s", args, code, fake.bodies, stderr)
		}
	}
}

func TestOutsideARepositoryTheLocalFileDoesNotCount(t *testing.T) {
	fake := newRecorder(t, map[string][]string{remoteFlow: {"appUrl"}})
	localValuesFile(t, "values: {appUrl: x}\n")
	if err := os.RemoveAll(".git"); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow)
	want := remoteFlow + ` {"accepts_automation":true,"ephemeral_job_version":1,"runner_type":"ephemeral"}`
	if code != exitSuccess || !slices.Equal(fake.launches, []string{want}) ||
		strings.Count(stderr, "Warning: ") != 1 || !strings.Contains(stderr, "--values-file") {
		t.Errorf("exit %d, launches %v\n%s", code, fake.launches, stderr)
	}
}

// --record and --idempotency-key are for a stored run. Whether a variable or the local
// file prevents one depends on what the flow reads.
func TestTheFlagsOfAStoredRunAndAValueOfThisComputer(t *testing.T) {
	flags := map[string][]string{"cannot record": {"--record"}, "finds a stored run": {"--idempotency-key", "k"}}
	sources := map[string]func(t *testing.T){
		"variable":   func(t *testing.T) { t.Setenv("ECHOPOINT_VALUE_color", "red") },
		"local file": func(t *testing.T) { localValuesFile(t, "values: {color: red}\n") },
	}
	for message, flag := range flags {
		for source, give := range sources {
			t.Run(source+" that is read, "+flag[0], func(t *testing.T) {
				fake := newRecorder(t, map[string][]string{remoteFlow: {"color"}})
				give(t)
				_, stderr, code := fake.runCLI(t, append([]string{"flow", "run", remoteFlow}, flag...)...)
				if code != exitError || len(fake.launches) != 1 || !strings.Contains(stderr, message) ||
					!slices.Equal(fake.calls, []string{"claim " + remoteFlow, "discard " + remoteFlow}) {
					t.Errorf("exit %d, launches %v, calls %v\n%s", code, fake.launches, fake.calls, stderr)
				}
			})
			t.Run(source+" that is not read, "+flag[0], func(t *testing.T) {
				fake := newRecorder(t, nil)
				give(t)
				_, stderr, code := fake.runCLI(t, append([]string{"flow", "run", remoteFlow}, flag...)...)
				key := ""
				if len(flag) == 2 {
					key = flag[1]
				}
				if code != exitSuccess || !slices.Equal(fake.keys, []string{"", key}) ||
					!strings.Contains(stderr, "recorded as usual") ||
					!slices.Contains(fake.calls, "complete "+remoteFlow) {
					t.Errorf("exit %d, keys %q, calls %v\n%s", code, fake.keys, fake.calls, stderr)
				}
			})
		}
		for _, asked := range [][]string{
			{"--no-record"}, {"--value", "color=red"}, {"--secret-env", "color=HOME"},
			{"--values-file", "values.yaml"}, {"--secrets-file", "values.yaml"},
		} {
			if flag[0] == "--record" && asked[0] == "--no-record" {
				continue
			}
			t.Run(asked[0]+" and "+flag[0], func(t *testing.T) {
				fake := newRecorder(t, nil)
				if err := os.WriteFile("values.yaml", []byte("color: red\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				_, stderr, code := fake.runCLI(t, slices.Concat([]string{"flow", "run", remoteFlow}, flag, asked)...)
				if code != exitError || len(fake.launches) != 0 || !strings.Contains(stderr, message) {
					t.Errorf("exit %d, launches %v\n%s", code, fake.launches, stderr)
				}
			})
		}
	}
}

// GitHub gives an empty text for a secret that a job does not have.
func TestAnEmptySecretVariable(t *testing.T) {
	const message = "ECHOPOINT_SECRET_KEY is empty"
	t.Run("stops a flow that reads it", func(t *testing.T) {
		fake := newRecorder(t, map[string][]string{remoteFlow: {"KEY"}})
		t.Setenv("ECHOPOINT_SECRET_KEY", "")
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow)
		if code != exitError || !strings.Contains(stderr, message) ||
			!slices.Equal(fake.calls, []string{"claim " + remoteFlow, "discard " + remoteFlow}) {
			t.Errorf("exit %d, calls %v\n%s", code, fake.calls, stderr)
		}
	})
	t.Run("is a warning for another one", func(t *testing.T) {
		fake := newRecorder(t, nil)
		t.Setenv("ECHOPOINT_SECRET_KEY", "")
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow)
		if code != exitSuccess || strings.Contains(stderr, message) ||
			!strings.Contains(stderr, `does not read "KEY" (from ECHOPOINT_SECRET_KEY)`) ||
			!slices.Contains(fake.calls, "complete "+remoteFlow) {
			t.Errorf("exit %d, calls %v\n%s", code, fake.calls, stderr)
		}
	})
}

func TestATextInPlaceOfANameStaysHere(t *testing.T) {
	fake := newRecorder(t, nil)
	for _, args := range [][]string{
		{"--value", "https://u:" + appSecret + "@dev.test/?a=b"}, {"--value", appSecret},
		{"--secrets-file", `{"key":"` + appSecret + `"}`}, {"--values-file", appSecret},
	} {
		stdout, stderr, code := fake.runCLI(t, append([]string{"flow", "run", remoteFlow, "-o", "json"}, args...)...)
		if code != exitError || len(fake.bodies) != 0 || strings.Contains(stdout+stderr, appSecret) {
			t.Errorf("%s: exit %d, requests %v\n%s%s", args[0], code, fake.bodies, stdout, stderr)
		}
	}
}

func TestANameWithADotHasAHint(t *testing.T) {
	const hint = `replace "appUrl" instead of "input.appUrl"`
	fake := newRecorder(t, map[string][]string{remoteFlow: {"appUrl"}})
	for _, flows := range [][]string{{remoteFlow}, {remoteFlow, otherFlow}} {
		_, stderr, code := fake.runCLI(t, append([]string{"flow", "run", "--value", "input.appUrl=x"}, flows...)...)
		if code != exitError || len(fake.calls) != 0 || !strings.Contains(stderr, hint) {
			t.Errorf("exit %d, calls %v\n%s", code, fake.calls, stderr)
		}
	}
}

func TestSeveralFlowsAndAFlag(t *testing.T) {
	t.Run("that one of them reads", func(t *testing.T) {
		fake := newRecorder(t, map[string][]string{otherFlow: {"appUrl"}})
		stdout, stderr, code := fake.runCLI(
			t,
			"flow",
			"run",
			remoteFlow,
			otherFlow,
			"--value",
			"appUrl=x",
			"-o",
			"json",
		)
		if code != exitSuccess || len(decodeRun[MultiFlowRunOutput](t, stdout).Results) != 2 {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		// The first two launches ask, and the second one goes through and is given up.
		if want := []string{
			"claim " + otherFlow, "discard " + otherFlow,
			"claim " + remoteFlow, "discard " + remoteFlow, "claim " + otherFlow, "discard " + otherFlow,
		}; !slices.Equal(fake.calls, want) {
			t.Errorf("calls = %v", fake.calls)
		}
		if strings.Count(stderr, "Warning: flow "+remoteFlow+` does not read "appUrl"`) != 1 ||
			strings.Count(stderr, "Not stored in Echopoint.") != 1 {
			t.Errorf("stderr = %s", stderr)
		}
	})
	t.Run("that none of them reads", func(t *testing.T) {
		fake := newRecorder(t, nil)
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, otherFlow, "--value", "appUrl=x")
		if code != exitError || len(fake.calls) != 0 || !strings.Contains(stderr, "none of the flows") {
			t.Fatalf("exit %d, calls %v\n%s", code, fake.calls, stderr)
		}
	})
	t.Run("with a flow that is recorded", func(t *testing.T) {
		fake := newRecorder(t, map[string][]string{otherFlow: {"appUrl"}})
		t.Setenv("ECHOPOINT_VALUE_appUrl", "x")
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, otherFlow, "--parallel", "2")
		if code != exitSuccess {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		got := fake.callsTo("complete", "discard")
		slices.Sort(got)
		if !slices.Equal(got, []string{"complete " + remoteFlow, "discard " + otherFlow}) {
			t.Errorf("calls = %v", got)
		}
		if !strings.Contains(stderr, "Flow "+otherFlow+": Ran on this computer. Not stored in Echopoint.\n") ||
			strings.Contains(stderr, "Flow "+remoteFlow+": Ran on") {
			t.Errorf("stderr = %s", stderr)
		}
	})
}

// An older Echopoint checks the request against its contract before its handler sees
// it, so the answer is one of these two. Both store nothing.
func TestAnOlderEchopointRunsNothing(t *testing.T) {
	for name, body := range map[string]string{
		"handler": `{"errors":[{"code":"EPHEMERAL_JOB_VERSION_REQUIRED","message":"ephemeral execution requires a CLI"}]}`,
		"contract": `{"errors":[{"code":"BAD_REQUEST","message":"request body has an error: doesn't match schema ` +
			`#/components/schemas/LaunchFlowRequest: Error at \"/ephemeral_job_version\": value is not one of [1]"}]}`,
	} {
		for _, flows := range [][]string{{remoteFlow}, {remoteFlow, otherFlow}} {
			t.Run(name, func(t *testing.T) {
				fake := newRecorder(t, nil)
				fake.refuse = func(w http.ResponseWriter) bool {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, body)
					return true
				}
				_, stderr, code := fake.runCLI(t, append([]string{"flow", "run", "--value", "a=b"}, flows...)...)
				if code != exitError || len(fake.launches) != 1 || len(fake.calls) != 0 ||
					!strings.Contains(stderr, "cannot run a flow without storing the run") {
					t.Errorf("exit %d, launches %v, calls %v\n%s", code, fake.launches, fake.calls, stderr)
				}
			})
		}
	}
	t.Run("stores it silently", func(t *testing.T) {
		fake := newRecorder(t, nil)
		fake.refuse = func(w http.ResponseWriter) bool {
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(launchResponse(false))
			return true
		}
		_, stderr, code := fake.runCLI(t, "flow", "run", remoteFlow, "--no-record")
		if code != exitError || len(fake.calls) != 0 ||
			!strings.Contains(stderr, executionUUID().String()+" is stored") {
			t.Errorf("exit %d, calls %v\n%s", code, fake.calls, stderr)
		}
	})
}

func slowJob(t *testing.T, app *shopApp) func(string, *api.RunnerJobPayload) {
	t.Helper()
	return func(_ string, job *api.RunnerJobPayload) {
		if err := json.Unmarshal(
			[]byte(`{"name":"Slow","version":"1.0","edges":[],"nodes":[{"id":"slow","type":"request",`+
				`"display_name":"Slow","data":{"method":"GET","url":"`+app.URL+`/slow"}}]}`),
			&job.FlowDefinition,
		); err != nil {
			t.Error(err)
		}
	}
}

func TestTheEndOfTheTimeDiscardsTheRun(t *testing.T) {
	app := newShopApp(t)
	fake := newRecorder(t, nil)
	fake.change = slowJob(t, app)

	stdout, stderr, code := fake.runCLI(
		t,
		"flow",
		"run",
		remoteFlow,
		"--no-record",
		"--poll-timeout",
		"700ms",
		"-o",
		"json",
	)

	result := decodeRun[FlowRunResult](t, stdout)
	if code != exitTimeout || len(result.Nodes) != 1 ||
		!strings.Contains(*result.ErrorMessage, "--poll-timeout 700ms is over") {
		t.Errorf("exit %d, %s\n%s", code, stdout, stderr)
	}
	if got := fake.callsTo("discard"); len(got) != 1 {
		t.Errorf("discards = %v", got)
	}
	fake.onlyDiscards(t)
}

func TestCtrlCDiscardsTheRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a process cannot be sent Ctrl-C there")
	}
	app := newShopApp(t)
	fake := newRecorder(t, nil)
	fake.change = slowJob(t, app)
	cmd := exec.CommandContext(
		t.Context(),
		echopointBinary(t),
		"flow",
		"run",
		remoteFlow,
		otherFlow,
		"--no-record",
		"-o",
		"json",
	)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	fake.settle()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); len(app.opened()) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the run did not start")
		}
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	result := decodeRun[MultiFlowRunOutput](t, stdout.String())
	if code := cmd.ProcessState.ExitCode(); code != exitCancelled || result.Results[0].Status != statusCancelled ||
		result.Results[1].Status != statusCancelled {
		t.Errorf("exit %d, %+v", code, result)
	}
	if got := fake.callsTo(
		"claim",
		"discard",
	); !slices.Equal(
		got,
		[]string{"claim " + remoteFlow, "discard " + remoteFlow},
	) {
		t.Errorf("calls = %v", got)
	}
}

func TestTheVideoAndTheDownloadOfAStoredFlowStayOnThisComputer(t *testing.T) {
	needsBrowser(t)
	app := newReceipts(t)
	fake := newRecorder(t, nil)
	fake.change = func(_ string, job *api.RunnerJobPayload) {
		if err := json.Unmarshal(
			[]byte(`{"name":"Shop","version":"1.0","edges":[],"nodes":[{"id":"page","type":"browser",`+
				`"display_name":"Open","data":{"steps":[{"goto":"`+app.URL+`"},{"screenshot":"shop"},`+
				`{"click":{"text":"First"},"downloads":"first"}]}}]}`),
			&job.FlowDefinition,
		); err != nil {
			t.Error(err)
		}
	}

	stdout, stderr, code := fake.runCLI(
		t,
		"flow",
		"run",
		remoteFlow,
		"--no-record",
		"--artifacts",
		"out",
		"--video",
		"-o",
		"json",
	)

	if code != exitSuccess {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	folder := filepath.Join("out", remoteFlow)
	want := []string{
		filepath.Join(
			folder,
			"page-2-shop.jpg",
		),
		filepath.Join(folder, "page-download-1-receipt.pdf"),
		filepath.Join(folder, "page.mp4"),
		filepath.Join(folder, "result.json"),
	}
	if got := decodeRun[FlowRunResult](t, stdout).Artifacts; !slices.Equal(got, want) {
		t.Errorf("artifacts = %v\n%s", got, stderr)
	}
	fake.onlyDiscards(t)
	if !slices.Contains(fake.caps[remoteFlow], "browser_video") {
		t.Errorf("capabilities = %v of %v", fake.caps[remoteFlow], slices.Collect(maps.Keys(fake.caps)))
	}
}
