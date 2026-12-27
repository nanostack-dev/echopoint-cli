package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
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

	"echopoint-cli/internal/auth"
)

const (
	fileFlowID     = "44444444-4444-4444-8444-444444444444"
	fileFunctionID = "11111111-1111-4111-8111-111111111111"
	appSecret      = "sesame-open-1234"
)

// shopApp is the app that the flow files of these tests open. It records each path.
type shopApp struct {
	*httptest.Server

	mu    sync.Mutex
	paths []string
}

func newShopApp(t *testing.T) *shopApp {
	t.Helper()
	app := &shopApp{}
	app.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		app.paths = append(app.paths, r.URL.Path)
		app.mu.Unlock()
		switch r.URL.Path {
		case "/key":
			if r.Header.Get("X-Key") != appSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			// The answer repeats the key, as a careless API does.
			_, _ = fmt.Fprintf(w, `{"key":%q,"count":%q}`, r.Header.Get("X-Key"), r.URL.Query().Get("count"))
		case "/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(30 * time.Second):
			}
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<title>Shop</title><h1>Shop</h1><p>Key %s</p><label>Name <input></label>`, appSecret)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":"ready"}`))
		}
	}))
	t.Cleanup(app.Close)
	return app
}

func (a *shopApp) opened() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.paths)
}

// withoutAccount leaves the CLI no credentials and an API that fails the test when
// it is called.
func withoutAccount(t *testing.T) {
	t.Helper()
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a run of a flow file called the API: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(apiServer.Close)
	isolateCLIEnvironment(t, apiServer.URL)
	t.Setenv("ECHOPOINT_API_KEY", "")
	t.Setenv("ECHOPOINT_ORGANIZATION_ID", "")
}

func flowFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func decodeRun[T any](t *testing.T, stdout string) T {
	t.Helper()
	var result T
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, stdout)
	}
	return result
}

const readyFlow = "name: Shop is ready\nid: " + fileFlowID + `
nodes:
  ready:
    display_name: Ask the shop
    request: {method: GET, url: "{{appUrl}}/ready"}
    expect: ["status: 200", "$.state equals ready"]
`

const closedFlow = `name: Shop is closed
nodes:
  closed:
    display_name: Ask the shop
    request: {method: GET, url: "{{appUrl}}/closed"}
    expect: ["$.state equals closed"]
`

func TestFlowRunRunsAFileWithoutAnAccount(t *testing.T) {
	app := newShopApp(t)
	withoutAccount(t)
	file := filepath.Join(flowFiles(t, map[string]string{"ready.flow.yaml": readyFlow}), "ready.flow.yaml")

	stdout, stderr, code := runCLI(t, "flow", "run", "-f", file, "--value", "appUrl="+app.URL, "-o", "json")

	if code != exitSuccess {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	result := decodeRun[map[string]any](t, stdout)
	if result["flow_id"] != fileFlowID || result["file"] != file || result["name"] != "Shop is ready" ||
		result["status"] != statusCompleted || result["success"] != true || result["execution_id"] == "" {
		t.Errorf("result = %v", result)
	}
	for _, key := range []string{"flow_url", "artifacts"} {
		if _, there := result[key]; there {
			t.Errorf("the result has %s", key)
		}
	}
	if nodes, _ := result["nodes"].([]any); len(nodes) != 1 {
		t.Errorf("nodes = %v", result["nodes"])
	}
	if !strings.Contains(stderr, "✓ Flow "+file+": completed") {
		t.Errorf("stderr = %s", stderr)
	}
}

func TestFlowRunOfAFileRefreshesNoSession(t *testing.T) {
	app := newShopApp(t)
	withoutAccount(t)
	expired := time.Now().Add(-time.Hour)
	if _, err := auth.SaveCredentials("", auth.Credentials{
		AccessToken: "old", RefreshToken: "old-refresh", ExpiresAt: &expired,
		OAuthIssuer: os.Getenv("ECHOPOINT_API_URL"), OAuthClientID: "client",
	}); err != nil {
		t.Fatal(err)
	}
	root := flowFiles(t, map[string]string{"ready.flow.yaml": readyFlow})

	_, stderr, code := runCLI(t,
		"flow", "run", "-f", filepath.Join(root, "ready.flow.yaml"), "--value", "appUrl="+app.URL)

	if code != exitSuccess {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

func TestSeveralFilesReportEachResultInTheirOrder(t *testing.T) {
	app := newShopApp(t)
	withoutAccount(t)
	summary := filepath.Join(t.TempDir(), "summary.md")
	t.Setenv("GITHUB_STEP_SUMMARY", summary)
	root := flowFiles(t, map[string]string{"closed.flow.yaml": closedFlow, "ready.flow.yaml": readyFlow})
	closed, ready := filepath.Join(root, "closed.flow.yaml"), filepath.Join(root, "ready.flow.yaml")

	for _, parallel := range []string{"1", "2"} {
		stdout, stderr, code := runCLI(t, "flow", "run", "-f", closed, "-f", ready,
			"--value", "appUrl="+app.URL, "--parallel", parallel, "-o", "json")

		if code != exitFlowFailed {
			t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
		}
		result := decodeRun[MultiFlowRunOutput](t, stdout)
		if result.Status != statusFailed || len(result.Results) != 2 ||
			result.Results[0].File != closed || result.Results[0].FlowID != "" || result.Results[0].Success ||
			result.Results[1].File != ready || !result.Results[1].Success {
			t.Errorf("result = %+v", result)
		}
		if !strings.Contains(stderr, "✗ Flow "+closed+": failed") ||
			!strings.Contains(stderr, "Node Ask the shop (closed) failed") {
			t.Errorf("stderr = %s", stderr)
		}
	}
	written, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"`" + closed + "`", "Shop is closed", "`closed`", "Ask the shop"} {
		if !strings.Contains(string(written), want) {
			t.Errorf("the step summary lacks %q:\n%s", want, written)
		}
	}
}

func TestAFileCallsAFunctionByIdAndASecretStaysOut(t *testing.T) {
	app := newShopApp(t)
	withoutAccount(t)
	t.Setenv("SHOP_KEY", appSecret)
	root := flowFiles(t, map[string]string{
		"key.flow.yaml": "name: Key\nnodes:\n  key:\n    module: " + fileFunctionID + "\n    inputs: {count: \"{{count}}\"}\n",
		"function.flow.yaml": "name: Read the key\nrole: function\nid: " + fileFunctionID + `
nodes:
  in:
    input: {required: [count], properties: {count: {type: string}}}
    next: read
  read:
    request: {method: GET, url: "{{appUrl}}/key?count={{in.count}}", headers: {X-Key: "{{appKey}}"}}
    expect: ["status: 200", "$.count equals 3"]
    outputs: {key: $.key}
    next: out
  out:
    output: {properties: {key: {type: string, value: "{{read.key}}"}}}
`,
		"values.yaml": "count: 3\nappUrl: http://127.0.0.1:1\n",
	})
	artifacts := filepath.Join(t.TempDir(), "out")

	stdout, stderr, code := runCLIWithLogs(t, "flow", "run", "-f", filepath.Join(root, "key.flow.yaml"),
		"--values-file", filepath.Join(root, "values.yaml"), "--value", "appUrl="+app.URL,
		"--secret-env", "appKey=SHOP_KEY", "--artifacts", artifacts, "--verbose", "-o", "json")

	if code != exitSuccess {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	saved, err := os.ReadFile(filepath.Join(artifacts, "key", "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	for where, content := range map[string]string{"stdout": stdout, "stderr": stderr, "result.json": string(saved)} {
		if strings.Contains(content, appSecret) {
			t.Errorf("%s shows the secret", where)
		}
	}
	if !strings.Contains(string(saved), "***") {
		t.Errorf("result.json has no masked value: %s", saved)
	}
	result := decodeRun[FlowRunResult](t, stdout)
	if want := []string{filepath.Join(artifacts, "key", "result.json")}; !slices.Equal(result.Artifacts, want) {
		t.Errorf("artifacts = %v, want %v", result.Artifacts, want)
	}
}

// Every reason to refuse is found before the first file starts.
func TestNothingRunsWhenOneFileCannot(t *testing.T) {
	app := newShopApp(t)
	withoutAccount(t)
	root := flowFiles(t, map[string]string{
		"ready.flow.yaml":  readyFlow,
		"hook.flow.yaml":   "name: Hook\nnodes:\n  arrived:\n    webhook_wait: {timeout_ms: 1000}\n",
		"values.flow.yaml": "name: Values\nnodes:\n  a:\n    request: {method: GET, url: \"{{appUrl}}/{{color}}\"}\n",
		"size.flow.yaml":   "name: Size\nnodes:\n  a:\n    request: {method: GET, url: \"{{appUrl}}/{{size}}\"}\n",
		"page.flow.yaml":   "name: Page\nnodes:\n  page:\n    browser:\n      steps:\n        - goto: \"{{appUrl}}/page\"\n",
	})
	at := func(name string) string { return filepath.Join(root, name) }
	t.Setenv("SALTIMBANQUE_CHROMIUM", at("no-browser"))
	t.Setenv("ECHOPOINT_SECRET_color", "")
	other := flowFiles(t, map[string]string{"ready.flow.yaml": readyFlow})
	for name, tc := range map[string]struct {
		args []string
		want []string
	}{
		"refused step":  {[]string{"-f", at("hook.flow.yaml")}, []string{"hook.flow.yaml", `"arrived"`, "stored run in Echopoint"}},
		"missing value": {[]string{"-f", at("size.flow.yaml")}, []string{"size.flow.yaml", `"size"`}},
		"empty secret":  {[]string{"-f", at("values.flow.yaml")}, []string{"ECHOPOINT_SECRET_color is empty", `"color"`}},
		"no browser": {[]string{"-f", at("page.flow.yaml")}, []string{
			"page.flow.yaml", "browser", "go run github.com/nanostack-dev/saltimbanque/cmd/saltimbanque@v", " install",
		}},
		"no file":                {[]string{"-f", at("nothing.flow.yaml")}, []string{"nothing.flow.yaml"}},
		"the same file":          {[]string{"-f", at("ready.flow.yaml")}, []string{"ready.flow.yaml", "twice"}},
		"plain and secret":       {[]string{"--secret-env", "appUrl=HOME"}, []string{`"appUrl"`, "plain and as a secret"}},
		"a name nobody reads":    {[]string{"--value", "appURL=x"}, []string{`"appURL" (from --value)`}},
		"a name with a dot":      {[]string{"--value", "input.appUrl=x"}, []string{`replace "appUrl" instead of "input.appUrl"`}},
		"unset variable":         {[]string{"--secret-env", "key=NOT_SET_HERE"}, []string{"NOT_SET_HERE"}},
		"one folder for two":     {[]string{"-f", filepath.Join(other, "ready.flow.yaml"), "--artifacts", at("out")}, []string{"--root", "ready"}},
		"video without a folder": {[]string{"--video"}, []string{"--video", "--artifacts"}},
		"no parallel":            {[]string{"--parallel", "0"}, []string{"--parallel must be >= 1"}},
		"no path":                {[]string{"-f", ""}, []string{"-f needs a file path"}},
	} {
		t.Run(name, func(t *testing.T) {
			args := append([]string{
				"flow", "run", "-f", at("ready.flow.yaml"), "--value", "appUrl=" + app.URL, "-o", "json",
			}, tc.args...)

			stdout, stderr, code := runCLI(t, args...)

			if code != exitError {
				t.Errorf("exit %d, want %d\n%s", code, exitError, stderr)
			}
			result := decodeRun[FlowRunResult](t, stdout)
			if result.ErrorMessage == nil || result.Status != statusError {
				t.Fatalf("result = %+v", result)
			}
			for _, want := range tc.want {
				if !strings.Contains(*result.ErrorMessage, want) || !strings.Contains(stderr, want) {
					t.Errorf("message %q or stderr %q lacks %q", *result.ErrorMessage, stderr, want)
				}
			}
		})
	}
	if opened := app.opened(); len(opened) != 0 {
		t.Errorf("a file ran: %v", opened)
	}
}

// A warning of a function is often the reason why its caller does not compile.
func TestTheWarningsOfAFileThatCannotRunAreShown(t *testing.T) {
	withoutAccount(t)
	root := flowFiles(t, map[string]string{
		"caller.flow.yaml": "name: Caller\nnodes:\n  a:\n    module: twice\n    next: b\n  b:\n    set: {x: \"{{a.q}}\"}\n",
		"twice.flow.yaml": "name: Twice\nrole: function\nid: " + fileFunctionID +
			"\nnodes:\n  c:\n    set: {q: 1}\n  d:\n    set: {q: 2}\n",
	})

	_, stderr, code := runCLI(t, "flow", "run", "-f", filepath.Join(root, "caller.flow.yaml"))

	if code != exitError || !strings.Contains(stderr, `"q" is declared more than once`) {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

// The engine checks the functions itself, before the first step. The test could not
// run, so it did not fail.
func TestAFunctionThatTheEngineRefusesIsNoFailedTest(t *testing.T) {
	app := newShopApp(t)
	withoutAccount(t)
	root := flowFiles(t, map[string]string{
		"order.flow.yaml": "name: Order\nnodes:\n  a:\n    module: " + fileFunctionID + "\n",
		// b does not run after a, so it cannot read a.
		"function.flow.yaml": "name: Wrong order\nrole: function\nid: " + fileFunctionID +
			"\nnodes:\n  a:\n    set: {x: y}\n  b:\n    set: {z: \"{{a.x}}\"}\n",
	})

	_, stderr, code := runCLI(t, "flow", "run", "-f", filepath.Join(root, "order.flow.yaml"))

	if code != exitError || !strings.Contains(stderr, "node b") || len(app.opened()) != 0 {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

func TestFlagsOfOneModeAreRefusedInTheOther(t *testing.T) {
	stub := newAPIStub(t)
	isolateCLIEnvironment(t, stub.server.URL)
	file := filepath.Join(flowFiles(t, map[string]string{"ready.flow.yaml": readyFlow}), "ready.flow.yaml")
	id := flowUUID().String()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-f", file, id}, "flow ids cannot be combined with -f"},
		{[]string{"-f", file, "other.flow.yaml"}, "repeat -f for each file"},
		{[]string{"-f", file, "--tag", "smoke"}, "--tag"},
		{[]string{"-f", file, "--match-mode", "all"}, "--match-mode"},
		{[]string{"-f", file, "--ignore-modules"}, "--ignore-modules"},
		{[]string{"-f", file, "--max-flows", "3"}, "--max-flows"},
		{[]string{"-f", file, "-e", "dev"}, "echopoint flow run <flow-id> -e dev --no-record"},
		{[]string{"-f", file, "--no-record"}, "--no-record"},
		{[]string{"-f", file, "--record"}, "--record"},
		{[]string{"-f", file, "--idempotency-key", "k"}, "--idempotency-key"},
		{[]string{id, "--root", "."}, "--root"},
		{[]string{id, "--artifacts", "d"}, "--artifacts"},
		{[]string{"--tag", "smoke", "--video"}, "--video"},
		{[]string{id, "--record", "--no-record"}, "--no-record"},
		{[]string{id, "--record", "--value", "appUrl=x"}, `"appUrl" (from --value)`},
		{[]string{id, "--no-record", "--idempotency-key", "k"}, "--idempotency-key"},
		{[]string{id, "--value", "appUrl"}, "name=value"},
	} {
		stdout, stderr, code := runCLI(t, append([]string{"flow", "run", "-o", "json"}, tc.args...)...)

		result := decodeRun[FlowRunResult](t, stdout)
		if code != exitError || result.ErrorMessage == nil || !strings.Contains(*result.ErrorMessage, tc.want) {
			t.Errorf("%v: exit %d, %s, want %q", tc.args, code, stderr, tc.want)
		}
	}
	if stub.requestCount() != 0 {
		t.Errorf("%d requests were made", stub.requestCount())
	}
}

const slowFlow = `name: Slow shop
nodes:
  slow:
    request: {method: GET, url: "{{appUrl}}/slow"}
    next: clean
  clean:
    run_when: always
    request: {method: GET, url: "{{appUrl}}/clean"}
`

func TestTheTimeLimitEndsTheRunAndTheCleanupStillRuns(t *testing.T) {
	app := newShopApp(t)
	withoutAccount(t)
	root := flowFiles(t, map[string]string{"slow.flow.yaml": slowFlow, "ready.flow.yaml": readyFlow})

	stdout, stderr, code := runCLI(
		t,
		"flow",
		"run",
		"-f",
		filepath.Join(root, "slow.flow.yaml"),
		"-f",
		filepath.Join(root, "ready.flow.yaml"),
		"--value",
		"appUrl="+app.URL,
		"--poll-timeout",
		"700ms",
		"-o",
		"json",
	)

	if code != exitTimeout {
		t.Fatalf("exit %d, want %d\n%s", code, exitTimeout, stderr)
	}
	result := decodeRun[MultiFlowRunOutput](t, stdout)
	for i, nodes := range []int{2, 0} {
		got := result.Results[i]
		if got.ExitCode != exitTimeout || got.ErrorMessage == nil ||
			!strings.Contains(*got.ErrorMessage, "--poll-timeout") ||
			len(got.Nodes) != nodes {
			t.Errorf("result %d = %+v", i, got)
		}
	}
	if opened := app.opened(); !slices.Equal(opened, []string{"/slow", "/clean"}) {
		t.Errorf("the app got %v", opened)
	}
}

// A step that failed before the limit makes a failed test, however long the
// cleanup takes.
func TestAFailureBeforeTheLimitStaysAFailure(t *testing.T) {
	app := newShopApp(t)
	withoutAccount(t)
	root := flowFiles(t, map[string]string{"late.flow.yaml": closedFlow +
		"    next: clean\n  clean:\n    run_when: always\n    delay: 1500\n"})

	_, stderr, code := runCLI(t, "flow", "run", "-f", filepath.Join(root, "late.flow.yaml"),
		"--value", "appUrl="+app.URL, "--poll-timeout", "1s")

	if code != exitFlowFailed {
		t.Errorf("exit %d, want %d\n%s", code, exitFlowFailed, stderr)
	}
}

func TestCtrlCEndsTheRunAtOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a process cannot be sent Ctrl-C there")
	}
	app := newShopApp(t)
	withoutAccount(t)
	root := flowFiles(t, map[string]string{"slow.flow.yaml": slowFlow, "ready.flow.yaml": readyFlow})
	cmd := exec.CommandContext(
		t.Context(),
		echopointBinary(t),
		"flow",
		"run",
		"-o",
		"json",
		"--value",
		"appUrl="+app.URL,
		"-f",
		filepath.Join(root, "slow.flow.yaml"),
		"-f",
		filepath.Join(root, "ready.flow.yaml"),
	)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); len(app.opened()) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the run did not start")
		}
	}

	stopped := time.Now()
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	if code := cmd.ProcessState.ExitCode(); code != exitCancelled || time.Since(stopped) > 10*time.Second {
		t.Errorf("exit %d after %v, want %d", code, time.Since(stopped), exitCancelled)
	}
	result := decodeRun[MultiFlowRunOutput](t, stdout.String())
	if result.Status != statusCancelled || len(result.Results) != 2 ||
		result.Results[0].Status != statusCancelled || result.Results[1].Status != statusCancelled {
		t.Errorf("result = %+v", result)
	}
	if opened := app.opened(); !slices.Equal(opened, []string{"/slow"}) {
		t.Errorf("the app got %v", opened)
	}
}

// The variables of this computer and the local file count for a file too, and only a
// flag that no file reads stops it.
func TestAFileReadsTheValuesOfThisComputer(t *testing.T) {
	app := newShopApp(t)
	withoutAccount(t)
	root := flowFiles(t, map[string]string{"ready.flow.yaml": readyFlow, "values.yaml": "color: red\n"})
	workIn(t, root)
	localValuesFile(t, "values:\n  appUrl: http://127.0.0.1:1\n  size: 3\n")
	t.Setenv("ECHOPOINT_VALUE_appUrl", app.URL)
	t.Setenv("ECHOPOINT_SECRET_KEY", "")

	_, stderr, code := runCLI(t, "flow", "run", "-f", "ready.flow.yaml", "--values-file", "values.yaml", "-o", "json")

	if code != exitSuccess || !slices.Equal(app.opened(), []string{"/ready"}) {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	for _, want := range []string{
		"appUrl: from ECHOPOINT_VALUE_appUrl\n",
		`Warning: no file, and no function that it calls, reads "KEY" (from ECHOPOINT_SECRET_KEY), "color" (from values.yaml), "size" (from ` +
			filepath.Join(".echopoint", "local.yaml") + ")\n",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, app.URL) || strings.Contains(stderr, "Not stored") {
		t.Errorf("stderr = %s", stderr)
	}
}

func TestTheFileFlagOfFlowRunCompletesFlowFiles(t *testing.T) {
	flag := find(t, NewRootCmd(), "flow", "run").Flags().Lookup("file")
	if flag == nil || flag.Shorthand != "f" ||
		!slices.Equal(
			flag.Annotations["cobra_annotation_bash_completion_filename_extensions"],
			[]string{"yaml", "yml"},
		) {
		t.Errorf("--file = %+v", flag)
	}
}
