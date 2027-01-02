package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"echopoint-cli/internal/api"
	"echopoint-cli/internal/output"

	"github.com/google/uuid"
)

// roleFlow is one flow served by the paginating search stub.
type roleFlow struct {
	id   uuid.UUID
	role api.FlowRole
}

// roleFlows builds count flows of each role, in the order given, with distinct ids.
func roleFlows(counts ...roleCount) []roleFlow {
	var flows []roleFlow
	for group, c := range counts {
		for i := range c.count {
			flows = append(flows, roleFlow{
				id:   uuid.MustParse(fmt.Sprintf("%d50e8400-e29b-41d4-a716-4466554%05d", group+1, i)),
				role: c.role,
			})
		}
	}
	return flows
}

type roleCount struct {
	role  api.FlowRole
	count int
}

func tests(count int) roleCount       { return roleCount{api.Test, count} }
func functions(count int) roleCount   { return roleCount{api.Function, count} }
func automations(count int) roleCount { return roleCount{api.Automation, count} }

// searchStub serves POST /flows/search from flows, honouring pagination.limit and
// pagination.cursor like the server does (the cursor is opaque to the CLI; here it
// is the position after the last item), and counts launches per flow id. It
// refuses an offset, as the CLI must walk by cursor.
type searchStub struct {
	*httptest.Server
	mu       sync.Mutex
	launched map[string]int
	pages    int
	offsets  int
}

func newSearchStub(t *testing.T, flows []roleFlow) *searchStub {
	t.Helper()
	stub := &searchStub{launched: map[string]int{}}
	stub.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/flows/search") && r.Method == http.MethodPost:
			var req api.FlowSearchRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			limit, start := 20, 0
			if req.Pagination != nil {
				if req.Pagination.Limit != nil {
					limit = int(*req.Pagination.Limit)
				}
				if req.Pagination.Offset != nil && *req.Pagination.Offset != 0 {
					stub.mu.Lock()
					stub.offsets++
					stub.mu.Unlock()
				}
				if req.Pagination.Cursor != nil {
					start, _ = strconv.Atoi(strings.TrimPrefix(*req.Pagination.Cursor, "after:"))
				}
			}
			end := min(start+limit, len(flows))
			items := []api.FlowSearchItem{}
			if start < len(flows) {
				for _, f := range flows[start:end] {
					items = append(items, api.FlowSearchItem{Id: f.id, Role: f.role, Tags: []string{}})
				}
			}
			var next *string
			if end < len(flows) {
				next = new("after:" + strconv.Itoa(end))
			}
			stub.mu.Lock()
			stub.pages++
			stub.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(api.FlowSearchResponse{
				Count: len(items), Items: items, Total: int64(len(flows)), NextCursor: next,
			})
		case strings.Contains(r.URL.Path, "/launch") && r.Method == http.MethodPost:
			stub.mu.Lock()
			for _, f := range flows {
				if strings.Contains(r.URL.Path, f.id.String()) {
					stub.launched[f.id.String()]++
				}
			}
			stub.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(launchResponse(false))
		default:
			if !serveFakeJobRequest(w, r) {
				w.WriteHeader(http.StatusNotFound)
			}
		}
	}))
	t.Cleanup(stub.Close)
	return stub
}

func runTagCommand(t *testing.T, srvURL string, args ...string) (int, string, string) {
	t.Helper()
	state := makeState(t, "test-api-key", "", srvURL)
	state.OutputFormat = output.FormatJSON
	cmd := newFlowRunCmd(state)
	cmd.SetArgs(args)
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	code := exitCodeOf(t, cmd.Execute())
	return code, out.String(), errBuf.String()
}

func (s *searchStub) launchesByRole(flows []roleFlow) map[api.FlowRole]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	got := map[api.FlowRole]int{}
	for _, f := range flows {
		got[f.role] += s.launched[f.id.String()]
	}
	return got
}

// --ignore-modules is what released workflows pass. It changes nothing.
func TestATagRunsOnlyTests(t *testing.T) {
	for _, extra := range [][]string{nil, {"--ignore-modules"}, {"--ignore-modules=false"}} {
		t.Run(strings.Join(extra, " "), func(t *testing.T) {
			flows := roleFlows(functions(2), automations(1), tests(3))
			stub := newSearchStub(t, flows)

			code, stdout, stderr := runTagCommand(t, stub.URL, append([]string{"--tag", "smoke"}, extra...)...)

			got := stub.launchesByRole(flows)
			if code != exitSuccess || got[api.Test] != 3 || got[api.Function] != 0 || got[api.Automation] != 0 {
				t.Errorf("exit %d, launches %v, want each test once and nothing else", code, got)
			}
			const notice = "Skipped 1 automation and 2 functions with the given tags: --tag runs only tests."
			if !strings.Contains(stderr, notice) || strings.Contains(stdout, "Skipped") {
				t.Errorf("stderr %q, stdout %q, want the notice on stderr only", stderr, stdout)
			}
		})
	}
}

func TestATagThatOnlyTestsHaveSaysNothingAboutOthers(t *testing.T) {
	stub := newSearchStub(t, roleFlows(tests(2)))

	code, _, stderr := runTagCommand(t, stub.URL, "--tag", "smoke")

	if code != exitSuccess || strings.Contains(stderr, "Skipped") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

func TestIgnoreModulesIsAcceptedWithFlowIDsAndHidden(t *testing.T) {
	flows := roleFlows(functions(1))
	stub := newSearchStub(t, flows)

	code, _, _ := runTagCommand(t, stub.URL, flows[0].id.String(), "--ignore-modules")

	if got := stub.launchesByRole(flows); code != exitSuccess || got[api.Function] != 1 {
		t.Errorf("exit %d, launches %v, want the function that its id names", code, got)
	}
	if flag := newFlowRunCmd(&AppState{}).Flags().Lookup("ignore-modules"); flag == nil || !flag.Hidden {
		t.Errorf("--ignore-modules = %+v, want a hidden flag", flag)
	}
}

func TestATagWithoutATestRunsNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		flows []roleFlow
		want  string
	}{
		"no flow":         {nil, "no flows matched the given tags"},
		"only functions":  {roleFlows(functions(3)), "no test matched the given tags, only 3 functions: --tag runs only tests"},
		"only automation": {roleFlows(automations(1)), "no test matched the given tags, only 1 automation: --tag runs only tests"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newSearchStub(t, tc.flows)

			code, _, _ := runTagCommand(t, stub.URL, "--tag", "smoke")

			if got := stub.launchesByRole(tc.flows); code != exitError || len(stub.launched) != 0 {
				t.Errorf("exit %d, launches %v, want %d and none", code, got, exitError)
			}
			_, _, err := resolveSmoke(t, stub, maxTagResolvedFlows)
			if err == nil || err.Error() != tc.want {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func resolveSmoke(t *testing.T, stub *searchStub, maxFlows int) ([]string, flowsByRole, error) {
	t.Helper()
	return resolveTestIDsByTags(
		context.Background(), makeState(t, "test-api-key", "", stub.URL), []string{"smoke"}, "any", maxFlows,
	)
}

func TestTheSafetyCapCountsOnlyTests(t *testing.T) {
	// 130 matches span two search pages and exceed the cap, but only 40 are tests, and the
	// last of them sit on the second page.
	stub := newSearchStub(t, roleFlows(functions(60), automations(30), tests(40)))

	ids, others, err := resolveSmoke(t, stub, maxTagResolvedFlows)

	if err != nil || len(ids) != 40 || others[api.Function] != 60 || others[api.Automation] != 30 {
		t.Errorf("%d ids, others %v, err %v", len(ids), others, err)
	}
	if stub.pages != 2 || stub.offsets != 0 {
		t.Errorf("%d pages, %d by offset, want 2 by cursor", stub.pages, stub.offsets)
	}
}

func TestTheSafetyCapRefusesTooManyTests(t *testing.T) {
	stub := newSearchStub(t, roleFlows(functions(10), tests(maxTagResolvedFlows+1)))

	_, _, err := resolveSmoke(t, stub, maxTagResolvedFlows)
	if err == nil || !strings.Contains(err.Error(), "matched 51 tests, exceeding the CLI safety cap of 50") ||
		!strings.Contains(err.Error(), "--max-flows") {
		t.Errorf("error = %v, want the safety cap error naming --max-flows", err)
	}

	ids, _, err := resolveSmoke(t, stub, maxTagResolvedFlows+10)
	if err != nil || len(ids) != maxTagResolvedFlows+1 {
		t.Errorf("with a higher cap: %d ids, err %v", len(ids), err)
	}
}

func TestATagRefusesToScanTooManyMatches(t *testing.T) {
	stub := newSearchStub(t, roleFlows(functions(maxTagScannedFlows+1)))

	_, _, err := resolveSmoke(t, stub, maxTagResolvedFlows)

	if err == nil || !strings.Contains(err.Error(), "too many to find the tests among them") {
		t.Errorf("error = %v, want the scan bound error", err)
	}
}
