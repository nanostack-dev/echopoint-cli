package flowfile

import (
	"encoding/json"
	"testing"

	runnerflow "github.com/nanostack-dev/echopoint-runner/pkg/flow"
)

const databaseDefinition = `{"name":"db","version":"1.0","edges":[],"nodes":[
  {"id":"save","type":"postgres","display_name":"Save","data":{"integration":{"id":"postgres"},
    "statement":"INSERT INTO users (email, note) VALUES ({{$email}}, 'from {{$email}}')"}},
  {"id":"each","type":"loop","display_name":"Each","data":{"items":"[1]","body":{"nodes":[
    {"id":"cache","type":"redis","display_name":"Cache","data":{"integration":{"id":"redis"},
      "command":"SET","args":["k","v"]}}],"edges":[]}}}]}`

func TestPrepareDatabaseNodesPassesTheRunnerParse(t *testing.T) {
	var tree any
	if err := json.Unmarshal([]byte(databaseDefinition), &tree); err != nil {
		t.Fatal(err)
	}
	if err := prepareDatabaseNodes(tree); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	nodes := tree.(map[string]any)["nodes"].([]any)
	save := nodes[0].(map[string]any)["data"].(map[string]any)
	if save["statement"] != "INSERT INTO users (email, note) VALUES ($1, $2)" {
		t.Errorf("statement %q", save["statement"])
	}
	definition, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runnerflow.ParseFromJSONWithOptions(definition, runnerflow.ParseOptions{
		AllowUnknownInitialInputs: true,
	}); err != nil {
		t.Fatalf("the runner refuses the prepared flow: %v", err)
	}
}

func TestPrepareDatabaseNodesReportsAStatementItCannotLower(t *testing.T) {
	var tree any
	if err := json.Unmarshal([]byte(`{"nodes":[{"id":"save","type":"postgres",`+
		`"data":{"statement":"SELECT * FROM \"{{t}}\""}}]}`), &tree); err != nil {
		t.Fatal(err)
	}
	err := prepareDatabaseNodes(tree)
	if err == nil {
		t.Fatal("want an error for a template in a quoted name")
	}
	want := "postgres node save: statement: line 1, column 16: a quoted name cannot hold a template; move the value out of it"
	if err.Error() != want {
		t.Errorf("got %q\nwant %q", err, want)
	}
}
