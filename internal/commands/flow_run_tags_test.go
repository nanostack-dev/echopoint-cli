package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"echopoint-cli/internal/api"
	"echopoint-cli/internal/output"

	"github.com/google/uuid"
)

// searchListResponse builds a minimal FlowSearchResponse for /flows/search mocks.
// Every item is a test.
func searchListResponse(flowIDs []string, total int64) api.FlowSearchResponse {
	items := make([]api.FlowSearchItem, 0, len(flowIDs))
	for _, id := range flowIDs {
		items = append(items, api.FlowSearchItem{Id: uuid.MustParse(id), Role: api.Test, Tags: []string{}})
	}
	return api.FlowSearchResponse{Count: len(items), Items: items, Total: total}
}

// exitCodeOf extracts the exit code from the *exitCodeError that flows-run commands
// always return (emitOutput/runError carry the code via this sentinel; the human
// message is written to os.Stderr, not the error).
func exitCodeOf(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return exitSuccess
	}
	var ec *exitCodeError
	if !errors.As(err, &ec) {
		t.Fatalf("expected *exitCodeError, got %T: %v", err, err)
	}
	return ec.code
}

func TestFlowRun_TagAndPositionalRejected(t *testing.T) {
	stub := newAPIStub(t)
	state := makeState(t, "test-api-key", "", stub.server.URL)
	cmd := newFlowRunCmd(state)
	cmd.SetArgs([]string{flowUUID().String(), "--tag", "prod"})
	var buf bytes.Buffer
	cmd.SetErr(&buf)
	cmd.SetOut(&buf)

	if code := exitCodeOf(t, cmd.Execute()); code != exitError {
		t.Errorf("expected exit code %d (rejected before any API call), got %d", exitError, code)
	}
	if stub.requestCount() != 0 {
		t.Errorf("sent %d requests, want the flags refused before any API call", stub.requestCount())
	}
}

func TestFlowRun_InvalidMatchMode(t *testing.T) {
	stub := newAPIStub(t)
	state := makeState(t, "test-api-key", "", stub.server.URL)
	cmd := newFlowRunCmd(state)
	cmd.SetArgs([]string{"--tag", "prod", "--match-mode", "bogus"})
	var buf bytes.Buffer
	cmd.SetErr(&buf)
	cmd.SetOut(&buf)

	if code := exitCodeOf(t, cmd.Execute()); code != exitError {
		t.Errorf("expected exit code %d for invalid --match-mode, got %d", exitError, code)
	}
	if stub.requestCount() != 0 {
		t.Errorf("sent %d requests, want the flags refused before any API call", stub.requestCount())
	}
}

func TestFlowRun_ExitCodeErrorPrintsNoCobraUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	state := makeState(t, "test-api-key", "", srv.URL)
	cmd := newFlowRunCmd(state)
	cmd.SetArgs([]string{"--tag", "prod", "--match-mode", "bogus"})
	var buf bytes.Buffer
	cmd.SetErr(&buf)
	cmd.SetOut(&buf)

	_ = cmd.Execute()
	for _, noise := range []string{"Error:", "Usage:"} {
		if strings.Contains(buf.String(), noise) {
			t.Errorf("cobra printed %q for an exit code error:\n%s", noise, buf.String())
		}
	}
}

// TestFlowRun_TagResolutionRunsResolvedFlows exercises the full path: --tag resolves
// flow IDs via /flows/search, then the existing launch/run path executes each resolved
// flow. Uses --parallel 2 to confirm parallelism is preserved for tag-resolved runs.
func TestFlowRun_TagResolutionRunsResolvedFlows(t *testing.T) {
	ids := []string{
		"550e8400-e29b-41d4-a716-446655440020",
		"550e8400-e29b-41d4-a716-446655440021",
		"550e8400-e29b-41d4-a716-446655440022",
	}

	var mu sync.Mutex
	launchCount := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/flows/search") && r.Method == http.MethodPost:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(searchListResponse(ids, int64(len(ids))))
		case strings.Contains(r.URL.Path, "/launch") && r.Method == http.MethodPost:
			mu.Lock()
			launchCount++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(launchResponse(false))
		default:
			if !serveFakeJobRequest(w, r) {
				w.WriteHeader(http.StatusNotFound)
			}
		}
	}))
	defer srv.Close()

	state := makeState(t, "test-api-key", "", srv.URL)
	state.OutputFormat = output.FormatJSON
	cmd := newFlowRunCmd(state)
	cmd.SetArgs([]string{
		"--tag", "production",
		"--match-mode", "any",
		"--parallel", "2",
	})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if code := exitCodeOf(t, cmd.Execute()); code != exitSuccess {
		t.Fatalf("expected exit success running tag-resolved flows, got code %d\noutput: %s", code, out.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if launchCount != len(ids) {
		t.Errorf("expected %d launches (one per resolved flow), got %d", len(ids), launchCount)
	}
}

func TestFlowRun_MaxFlowsOutOfRange(t *testing.T) {
	stub := newSearchStub(t, roleFlows(tests(1)))
	for _, value := range []string{"0", "1001"} {
		code, _, _ := runTagCommand(t, stub.URL, "--tag", "smoke", "--max-flows", value)
		if code != exitError {
			t.Errorf("--max-flows %s: exit code = %d, want %d", value, code, exitError)
		}
	}
}
