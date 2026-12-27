package localflow_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"

	"echopoint-cli/internal/localflow"
)

func TestReadsFindsAValueWhereverAStepReadsIt(t *testing.T) {
	test := localflow.Test{
		Definition: json.RawMessage(`{"nodes":[
			{"id":"a","type":"request","data":{"url":"{{ appUrl }}/x","headers":{"X":"{{{account.id}}}"}}},
			{"id":"l","type":"loop","data":{"items":"{{list}}","body":{"nodes":[
				{"id":"in","type":"request","data":{"url":"{{inLoop}}"}}]}}},
			{"id":"c","type":"assert","data":{},"assertions":[{"extractor":{"type":"json_path","path":"$.byPath"}}]}]}`),
		Functions: flow.ReferencedFlowRegistry{"f": {FlowDefinition: json.RawMessage(`{"nodes":[
			{"id":"i","type":"input","data":{"properties":{"declared":{"type":"string"}}}},
			{"id":"r","type":"request","data":{"url":"{{inFunction}}"}}]}`)}},
	}
	for _, name := range []string{"appUrl", "account", "account.id", "list", "inLoop", "byPath", "declared", "inFunction"} {
		if !test.Reads(name) {
			t.Errorf("%s is read", name)
		}
	}
	for _, name := range []string{"appurl", "app", "url", "id", "accoun"} {
		if test.Reads(name) {
			t.Errorf("%s is not read", name)
		}
	}
}

func TestStillRemoteNamesWhatTheReplacementDoesNotReach(t *testing.T) {
	values, err := localflow.ReadValues(localflow.ValueSources{
		Values: []string{"appUrl=http://localhost:3000", "user=ann", "short=x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	job := jobrunner.Job{
		Inputs: map[string]any{
			"appUrl": "https://shop.dev/", "loginUrl": "https://shop.dev/login", "same": "https://shop.dev",
			"other": "https://shop.development/x", "user": "bob", "users": "bobby", "hidden": "https://shop.dev/key",
			"short": "http://", "docs": "http://docs",
		},
		SecretInputKeys: []string{"hidden"},
		FlowDefinition: json.RawMessage(`{"nodes":[
			{"id":"fixed","type":"module","data":{"flow_id":"f","input_bindings":{"appUrl":"https://shop.dev"}}},
			{"id":"passed","type":"module","data":{"flow_id":"f","input_bindings":{"appUrl":"{{appUrl}}/api"}}}]}`),
		ReferencedFlows: flow.ReferencedFlowRegistry{"f": {
			InputOverrides: map[string]any{"inFunction": "https://shop.dev?x=1"},
			FlowDefinition: json.RawMessage(`{"nodes":[
				{"id":"deep","type":"module","data":{"flow_id":"g","input_bindings":{"appUrl":"{{loginUrl}}"}}}]}`),
		}},
	}

	got := localflow.StillRemote(job, values, "dev")

	want := []string{
		"inFunction still has the address that appUrl has in dev",
		"loginUrl still has the address that appUrl has in dev",
		"same still has the address that appUrl has in dev",
		`step "deep" of the function f gives its function another appUrl, so the value of this computer does not get there`,
		`step "fixed" of the flow gives its function another appUrl, so the value of this computer does not get there`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}
