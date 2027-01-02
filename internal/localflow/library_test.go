package localflow_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"echopoint-cli/internal/localflow"
)

const (
	loginID  = "11111111-1111-4111-8111-111111111111"
	ticketID = "22222222-2222-4222-8222-222222222222"
	stepID   = "33333333-3333-4333-8333-333333333333"
)

// library writes flow files below a new folder and returns it.
func library(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func load(t *testing.T, root, file string) (localflow.Test, error) {
	t.Helper()
	opened, err := localflow.OpenLibrary(root)
	if err != nil {
		t.Fatal(err)
	}
	return opened.Load(filepath.Join(root, filepath.FromSlash(file)))
}

func mustLoad(t *testing.T, root, file string) localflow.Test {
	t.Helper()
	test, err := load(t, root, file)
	if err != nil {
		t.Fatalf("load %s: %v", file, err)
	}
	return test
}

func refuses(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one with %q", parts)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q lacks %q", err, part)
		}
	}
}

func function(id, nodes string) string {
	return "name: Function " + id[:2] + "\nrole: function\nid: " + id + "\nnodes:\n" + nodes
}

const wait = "  wait:\n    delay: 1\n"

func TestLoadFindsEveryFunctionThatTheFileReaches(t *testing.T) {
	root := library(t, map[string]string{
		"shop.flow.yaml": "name: Shop\nid: 44444444-4444-4444-8444-444444444444\nnodes:\n" +
			"  each:\n    loop:\n      items: [1]\n      body:\n        nodes:\n" +
			"          login:\n            module: " + strings.ToUpper(loginID) + "\n",
		"functions/login.flow.yaml": function(loginID, "  again:\n    poll:\n      max_attempts: 1\n"+
			"      interval_ms: 1\n      body:\n        nodes:\n          ticket:\n            module: "+ticketID+"\n"),
		"functions/ticket.flow.yaml": function(ticketID, "  step:\n    module: functions/step\n"),
		"functions/step.flow.yaml":   function(stepID, wait),
		"other.flow.yaml":            function("55555555-5555-4555-8555-555555555555", wait),
	})

	test := mustLoad(t, root, "shop.flow.yaml")

	if test.Name != "Shop" || test.Path != "shop" || test.ID != "44444444-4444-4444-8444-444444444444" ||
		test.File != filepath.Join(root, "shop.flow.yaml") {
		t.Errorf("test = %q %q %q %q", test.File, test.Name, test.Path, test.ID)
	}
	want := []string{loginID, ticketID, stepID}
	got := slices.Sorted(maps.Keys(test.Functions))
	for i, id := range got {
		got[i] = strings.ToLower(id)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("functions %v, want %v", got, want)
	}
	for id, function := range test.Functions {
		if !json.Valid(function.FlowDefinition) || !strings.Contains(string(function.FlowDefinition), `"nodes"`) {
			t.Errorf("function %s has the definition %s", id, function.FlowDefinition)
		}
	}
}

func TestAStepCallsOnlyAFunction(t *testing.T) {
	root := library(t, map[string]string{
		"caller.flow.yaml": "name: Caller\nnodes:\n  other:\n    module: " + loginID + "\n",
		"other.flow.yaml":  "name: Other\nid: " + loginID + "\nnodes:\n" + wait,
	})

	_, err := load(t, root, "caller.flow.yaml")

	refuses(t, err, `step "other" calls `, "other.flow.yaml", "a step calls only a function")
}

func TestOnlyFilesThatTheTestReachesCanStopIt(t *testing.T) {
	broken := "name: Broken\nid: " + ticketID + "\nrole: function\nnodes:\n  wait:\n    delay: -1\n"
	files := map[string]string{
		"alone.flow.yaml":  "name: Alone\nnodes:\n" + wait,
		"caller.flow.yaml": "name: Caller\nnodes:\n  ticket:\n    module: " + ticketID + "\n",
		"broken.flow.yaml": broken,
		"twin-a.flow.yaml": function(loginID, wait),
		"twin-b.flow.yaml": function(loginID, wait),
		"twins.flow.yaml":  "name: Twins\nnodes:\n  login:\n    module: " + loginID + "\n",
		"folder.flow.yaml": "name: Warned\nfolder: a/b\nnodes:\n" + wait,
	}
	root := library(t, files)

	if test := mustLoad(t, root, "alone.flow.yaml"); len(test.Warnings) != 0 {
		t.Errorf("warnings of other files: %v", test.Warnings)
	}
	_, err := load(t, root, "caller.flow.yaml")
	refuses(t, err, "broken.flow.yaml:6", "delay must be greater than 0")
	_, err = load(t, root, "twins.flow.yaml")
	refuses(t, err, loginID, "twin-a.flow.yaml", "twin-b.flow.yaml")
	if test := mustLoad(t, root, "folder.flow.yaml"); len(test.Warnings) != 1 {
		t.Errorf("warnings %v, want the one about the folder", test.Warnings)
	}
}

func TestLoadNamesWhatIsMissing(t *testing.T) {
	root := library(t, map[string]string{
		"caller.flow.yaml": "name: Caller\nnodes:\n  ticket:\n    module: " + ticketID + "\n",
		"loop-a.flow.yaml": function(loginID, "  b:\n    module: "+stepID+"\n"),
		"loop-b.flow.yaml": function(stepID, "  a:\n    module: "+loginID+"\n"),
		"cycle.flow.yaml":  "name: Cycle\nnodes:\n  a:\n    module: " + loginID + "\n",
		"wrong.flow.yaml":  "name: Wrong\nnodes:\n  a:\n    delay: x\n",
		"login.flow.yaml":  function("66666666-6666-4666-8666-666666666666", wait),
		"data.yaml":        "a: 1\n",
	})
	outside := library(t, map[string]string{"far.flow.yaml": "name: Far\nnodes:\n" + wait})

	_, err := load(t, root, "caller.flow.yaml")
	refuses(t, err, "caller.flow.yaml", `"ticket"`, ticketID, "--root")
	_, err = load(t, root, "cycle.flow.yaml")
	refuses(t, err, "loop-a.flow.yaml", "loop-b.flow.yaml", "calls itself")
	_, err = load(t, root, "wrong.flow.yaml")
	refuses(t, err, "wrong.flow.yaml:4")
	_, err = load(t, root, "login.flow.yaml")
	refuses(t, err, "login.flow.yaml", "is a function")
	_, err = load(t, root, "data.yaml")
	refuses(t, err, "data.yaml", "is not a flow file")
	_, err = load(t, root, "nothing.flow.yaml")
	refuses(t, err, "nothing.flow.yaml")
	_, err = load(t, root, "")
	refuses(t, err, "is a folder")
	opened, err := localflow.OpenLibrary(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = opened.Load(filepath.Join(outside, "far.flow.yaml"))
	refuses(t, err, "far.flow.yaml", "is outside", "--root")
}

// A caller that does not compile often has a function that does not, or one with a
// warning that tells why.
func TestABrokenCallerNamesWhatIsWrongWithItsFunctions(t *testing.T) {
	caller := "name: Caller\nnodes:\n  a:\n    module: fn/%\n    next: b\n  b:\n    set: {x: \"{{a.q}}\"}\n"
	root := library(t, map[string]string{
		"broken.flow.yaml":    strings.ReplaceAll(caller, "%", "broken"),
		"twice.flow.yaml":     strings.ReplaceAll(caller, "%", "twice"),
		"no-id.flow.yaml":     strings.ReplaceAll(caller, "%", "no-id"),
		"fn/broken.flow.yaml": function(loginID, "  w:\n    delay: x\n"),
		"fn/twice.flow.yaml":  function(ticketID, "  c:\n    set: {q: 1}\n  d:\n    set: {q: 2}\n"),
		"fn/no-id.flow.yaml":  "name: No id\nrole: function\nnodes:\n" + wait,
	})

	_, err := load(t, root, "broken.flow.yaml")
	refuses(t, err, "broken.flow.yaml:7", "fn/broken.flow.yaml:6")
	test, err := load(t, root, "twice.flow.yaml")
	refuses(t, err, "twice.flow.yaml:7")
	if len(test.Warnings) != 1 || !strings.Contains(test.Warnings[0], "declared more than once") {
		t.Errorf("warnings %q", test.Warnings)
	}
	// Nobody has to store a function to run it here.
	_, err = load(t, root, "no-id.flow.yaml")
	refuses(t, err, "no-id.flow.yaml:4", `"fn/no-id"`, "any new UUID")
	if strings.Contains(err.Error(), "create the module") {
		t.Errorf("the error asks to store the function: %v", err)
	}
}

// refusedSteps has one step of each kind that Echopoint has to prepare or serve.
func refusedSteps() map[string]string {
	return map[string]string{
		"webhook_wait": "webhook_wait: {timeout_ms: 1000}",
		"email_wait":   "email_wait: {timeout_ms: 1000}",
		"postgres":     "postgres: {statement: SELECT 1}",
		"redis":        "redis: {command: GET, args: [a]}",
		"bash":         "bash: {command: echo hello}",
		"operation":    "integration: {id: stripe, operation: customer.create}",
		"event":        "integration: {id: stripe, event: customer.created}",
		"webhook url":  `request: {method: GET, url: "https://example.com/?to={{webhook.url}}"}`,
		"inbox":        `request: {method: GET, url: "https://example.com/?to={{ inbox.address }}"}`,
	}
}

func TestAStepThatNeedsEchopointIsRefusedWhereverItIs(t *testing.T) {
	for name, step := range refusedSteps() {
		t.Run(name, func(t *testing.T) {
			node := func(indent string) string { return indent + "needy:\n" + indent + "  " + step + "\n" }
			body := "      body:\n        nodes:\n" + node("          ")
			root := library(t, map[string]string{
				"top.flow.yaml":      "name: Top\nnodes:\n" + node("  "),
				"loop.flow.yaml":     "name: Loop\nnodes:\n  each:\n    loop:\n      items: [1]\n" + body,
				"poll.flow.yaml":     "name: Poll\nnodes:\n  each:\n    poll:\n      max_attempts: 1\n      interval_ms: 1\n" + body,
				"function.flow.yaml": function(loginID, node("  ")),
				"caller.flow.yaml":   "name: Caller\nnodes:\n  login:\n    module: " + loginID + "\n",
			})
			for file, where := range map[string][]string{
				"top.flow.yaml":    {"top.flow.yaml", `"needy"`},
				"loop.flow.yaml":   {"loop.flow.yaml", `"each/needy"`},
				"poll.flow.yaml":   {"poll.flow.yaml", `"each/needy"`},
				"caller.flow.yaml": {"function.flow.yaml", `"needy"`},
			} {
				_, err := load(t, root, file)
				refuses(t, err, append(where, "needs a stored run in Echopoint")...)
			}
		})
	}
}

// Only an automation has this step, and never in a body, so it has one place.
func TestARunTestsStepNeedsEchopoint(t *testing.T) {
	root := library(t, map[string]string{"deploy.flow.yaml": "name: Deploy\nrole: automation\nnodes:\n" +
		"  check:\n    run_tests: {tags: [anchor]}\n"})

	_, err := load(t, root, "deploy.flow.yaml")

	refuses(t, err, "deploy.flow.yaml", `"check" (run_tests)`, "needs a stored run in Echopoint")
}

func TestAStepOfTheFlowMayBeCalledWebhook(t *testing.T) {
	root := library(t, map[string]string{"own.flow.yaml": "name: Own\nnodes:\n" +
		"  webhook:\n    set: {url: a}\n    next: read\n" +
		"  read:\n    request: {method: GET, url: \"https://example.com/{{webhook.url}}\"}\n"})

	mustLoad(t, root, "own.flow.yaml")
}

func TestAllRefusedStepsAreNamedAtOnce(t *testing.T) {
	root := library(t, map[string]string{"two.flow.yaml": "name: Two\nnodes:\n" +
		"  a:\n    bash: {command: echo a}\n  b:\n    webhook_wait: {timeout_ms: 1000}\n"})

	_, err := load(t, root, "two.flow.yaml")

	refuses(t, err, `"a"`, `"b"`)
}

const openPage = "    browser:\n      steps:\n        - goto: \"{{appUrl}}/\"\n"

func TestABrowserStepIsFoundWhereverItIs(t *testing.T) {
	root := library(t, map[string]string{
		"none.flow.yaml": "name: None\nnodes:\n" + wait,
		"top.flow.yaml":  "name: Top\nnodes:\n  page:\n" + openPage,
		"loop.flow.yaml": "name: Loop\nnodes:\n  each:\n    loop:\n      items: [1]\n      body:\n        nodes:\n" +
			"          page:\n            browser:\n              steps:\n                - goto: \"{{appUrl}}/\"\n",
		"function.flow.yaml": function(loginID, "  page:\n"+openPage),
		"caller.flow.yaml":   "name: Caller\nnodes:\n  login:\n    module: " + loginID + "\n",
	})
	for file, want := range map[string]bool{
		"none.flow.yaml": false, "top.flow.yaml": true, "loop.flow.yaml": true, "caller.flow.yaml": true,
	} {
		test := mustLoad(t, root, file)
		if test.UsesBrowser != want {
			t.Errorf("%s: UsesBrowser = %v", file, test.UsesBrowser)
		}
		definitions := []json.RawMessage{test.Definition}
		for _, function := range test.Functions {
			definitions = append(definitions, function.FlowDefinition)
		}
		if got := localflow.HasBrowserStep(definitions...); got != want {
			t.Errorf("%s: HasBrowserStep = %v", file, got)
		}
	}
}

func TestARunTestsStepIsFound(t *testing.T) {
	deploy := json.RawMessage(`{"nodes":[{"id":"check","type":"run_tests","data":{"tags":["anchor"]}}]}`)
	other := json.RawMessage(`{"nodes":[{"id":"wait","type":"delay","data":{"duration":1}}]}`)
	if localflow.HasRunTestsStep(other) || !localflow.HasRunTestsStep(other, deploy) {
		t.Error("want the step found in the second definition only")
	}
}

func TestRecordVideosLeavesASettingOfTheFileAlone(t *testing.T) {
	root := library(t, map[string]string{"pages.flow.yaml": "name: Pages\nnodes:\n" +
		"  plain:\n" + openPage + "  gif:\n" + openPage + "      video: {format: gif}\n" +
		"  never:\n" + openPage + "      video: false\n  wait:\n    delay: 1\n"})
	test := mustLoad(t, root, "pages.flow.yaml")

	if err := test.RecordVideos(); err != nil {
		t.Fatal(err)
	}

	var definition struct {
		Nodes []struct {
			ID   string         `json:"id"`
			Data map[string]any `json:"data"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(test.Definition, &definition); err != nil {
		t.Fatal(err)
	}
	videos := map[string]string{}
	for _, node := range definition.Nodes {
		encoded, _ := json.Marshal(node.Data["video"])
		videos[node.ID] = string(encoded)
	}
	want := map[string]string{
		"plain": `{"with_secrets":true}`, "gif": `{"format":"gif"}`, "never": "null", "wait": "null",
	}
	if !maps.Equal(videos, want) {
		t.Errorf("videos %v, want %v", videos, want)
	}
}

func TestCheckValuesNamesEachValueThatIsMissing(t *testing.T) {
	root := library(t, map[string]string{"read.flow.yaml": "name: Read\nnodes:\n" +
		"  a:\n    request: {method: GET, url: \"{{appUrl}}/{{path}}\"}\n    next: b\n" +
		"  b:\n    request: {method: GET, url: \"{{appUrl}}/{{$runId}}\", headers: {X-Key: \"{{key}}\"}}\n"})
	test := mustLoad(t, root, "read.flow.yaml")

	err := test.CheckValues([]string{"path"})

	refuses(t, err, "read.flow.yaml", `"appUrl"`, `"key"`)
	if strings.Contains(err.Error(), `"path"`) {
		t.Errorf("%q names a value that is given", err)
	}
	if err = test.CheckValues([]string{"path", "appUrl", "key"}); err != nil {
		t.Errorf("all values are given: %v", err)
	}
}
