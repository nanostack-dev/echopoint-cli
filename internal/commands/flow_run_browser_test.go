package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"

	"echopoint-cli/internal/api"
)

// needsBrowser skips a test on a machine without Chromium. Call it before HOME is
// isolated: the browser that saltimbanque installs is in the cache of the user.
func needsBrowser(t *testing.T) {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = node.NewBrowserHost(t.Context(), node.BrowserOptions{Network: node.BrowserNetworkPrivate}); err != nil {
		t.Skipf("SKIPPED: this test needs Chromium: %v", err)
	}
	// The binary of the test runs with another HOME.
	if os.Getenv("SALTIMBANQUE_CHROMIUM") == "" {
		if program := installedShell(cache); program != "" {
			t.Setenv("SALTIMBANQUE_CHROMIUM", program)
		}
	}
}

func installedShell(cache string) string {
	var found string
	_ = filepath.WalkDir(filepath.Join(cache, "saltimbanque"), func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.TrimSuffix(entry.Name(), ".exe") == "chrome-headless-shell" {
			found = path
		}
		return nil
	})
	return found
}

func browserDefinition(t *testing.T, url string) api.FlowDefinition {
	t.Helper()
	var definition api.FlowDefinition
	if err := json.Unmarshal([]byte(`{"name":"Shop","version":"1.0","edges":[],"nodes":[{"id":"page","type":"browser",
		"display_name":"Open the shop","data":{"video":true,"color_scheme":"dark","steps":[{"goto":"`+url+`/page"}]}}]}`),
		&definition); err != nil {
		t.Fatal(err)
	}
	return definition
}

// browserAPI launches and hands out a stored flow with a browser step.
type browserAPI struct {
	*httptest.Server

	mu           sync.Mutex
	capabilities []string
	claims       int
	calls        []string
}

func newBrowserAPI(t *testing.T, definition api.FlowDefinition) *browserAPI {
	t.Helper()
	fake := &browserAPI{}
	note := func(call string) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.calls = append(fake.calls, call)
	}
	fake.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/launch"):
			launched := launchResponse(false)
			launched.Execution.FlowSnapshot = definition
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(launched)
		case strings.Contains(r.URL.Path, "/claim"):
			var body struct {
				Capabilities []string `json:"capabilities"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			fake.mu.Lock()
			fake.capabilities, fake.claims = body.Capabilities, fake.claims+1
			fake.mu.Unlock()
			claimed := fakeClaimResponse()
			claimed.Job.FlowDefinition = definition
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(claimed)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/video"):
			video, _ := io.ReadAll(r.Body)
			if len(video) > 0 && r.Header.Get("X-Job-Token") == fakeClaimResponse().JobToken {
				note("video " + r.Header.Get("Content-Type"))
			}
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			note("complete")
			w.WriteHeader(http.StatusNoContent)
		default:
			if !serveFakeJobRequest(w, r) {
				w.WriteHeader(http.StatusNotFound)
			}
		}
	}))
	t.Cleanup(fake.Close)
	return fake
}

func browserCapabilities() []string {
	return []string{
		jobrunner.CapabilityBrowserNode, jobrunner.CapabilityBrowserPageSettings, jobrunner.CapabilityBrowserVideo,
		jobrunner.CapabilityBrowserPageErrors, jobrunner.CapabilityBrowserSession,
	}
}

func TestAStoredFlowWithABrowserStepRunsAndItsVideoIsUploaded(t *testing.T) {
	needsBrowser(t)
	app := newShopApp(t)
	fake := newBrowserAPI(t, browserDefinition(t, app.URL))
	isolateCLIEnvironment(t, fake.URL)

	stdout, stderr, code := runCLI(t, "flow", "run", flowUUID().String(), "-o", "json")

	if code != exitSuccess {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	for _, want := range browserCapabilities() {
		if !slices.Contains(fake.capabilities, want) {
			t.Errorf("the claim does not declare %s: %v", want, fake.capabilities)
		}
	}
	if want := []string{"video video/mp4", "complete"}; !slices.Equal(fake.calls, want) {
		t.Errorf("calls %v, want %v", fake.calls, want)
	}
}

// Without a browser the CLI says so in one sentence and leaves the Job unclaimed,
// so a second launch with the same idempotency key can still run it.
func TestAStoredFlowWithABrowserStepNeedsABrowserHere(t *testing.T) {
	fake := newBrowserAPI(t, browserDefinition(t, "http://127.0.0.1:1"))
	isolateCLIEnvironment(t, fake.URL)
	t.Setenv("SALTIMBANQUE_CHROMIUM", filepath.Join(t.TempDir(), "no-browser"))

	started := time.Now()
	stdout, stderr, code := runCLI(t, "flow", "run", flowUUID().String(), "-o", "json")

	result := decodeRun[FlowRunResult](t, stdout)
	if code != exitError || result.ErrorMessage == nil || !strings.Contains(*result.ErrorMessage, " install") ||
		!strings.Contains(*result.ErrorMessage, "browser step") || result.ExecutionID != executionUUID().String() {
		t.Errorf("exit %d\n%s%s", code, stdout, stderr)
	}
	if fake.claims != 0 {
		t.Error("the Job was claimed")
	}
	if took := time.Since(started); took > 15*time.Second {
		t.Errorf("the answer took %v", took)
	}
}

const pageFlow = `name: Open the shop
nodes:
  page:
    display_name: Open the shop
    browser:
      timeout_ms: 3000
      steps:
        - goto: "{{appUrl}}/page"
        - fill: {label: Name}
          value: "{{appKey}}"
        - expect: heading "{{title}}"
          timeout_ms: 500
`

func TestAFileWithABrowserStepKeepsItsPictureAndHidesTheSecret(t *testing.T) {
	needsBrowser(t)
	app := newShopApp(t)
	withoutAccount(t)
	t.Setenv("SHOP_KEY", appSecret)
	root := flowFiles(t, map[string]string{"page.flow.yaml": pageFlow})
	artifacts := filepath.Join(t.TempDir(), "out")
	run := func(title string, more ...string) (FlowRunResult, int) {
		args := append([]string{
			"flow", "run", "-f", filepath.Join(root, "page.flow.yaml"), "--value", "appUrl=" + app.URL,
			"--value", "title=" + title, "--secret-env", "appKey=SHOP_KEY", "--artifacts", artifacts, "-o", "json",
		}, more...)
		stdout, stderr, code := runCLIWithLogs(t, args...)
		saved, err := os.ReadFile(filepath.Join(artifacts, "page", "result.json"))
		if err != nil {
			t.Fatalf("exit %d: %v\n%s%s", code, err, stdout, stderr)
		}
		for where, content := range map[string]string{"stdout": stdout, "stderr": stderr, "result.json": string(saved)} {
			if strings.Contains(content, appSecret) {
				t.Errorf("%s shows the secret", where)
			}
		}
		return decodeRun[FlowRunResult](t, stdout), code
	}

	result, code := run("Closed", "--video")

	picture := filepath.Join(artifacts, "page", "page-3-failure.jpg")
	video := filepath.Join(artifacts, "page", "page.mp4")
	if code != exitFlowFailed || !slices.Contains(result.Artifacts, picture) ||
		!slices.Contains(result.Artifacts, video) {
		t.Fatalf("exit %d, result %+v", code, result)
	}
	if content, err := os.ReadFile(picture); err != nil || !strings.HasPrefix(string(content), "\xff\xd8") {
		t.Errorf("the picture is no JPEG: %v", err)
	}
	if content, err := os.ReadFile(video); err != nil || len(content) < 12 || string(content[4:8]) != "ftyp" {
		t.Errorf("the video is no mp4: %v", err)
	}

	result, code = run("Shop")

	if code != exitSuccess ||
		!slices.Equal(result.Artifacts, []string{filepath.Join(artifacts, "page", "result.json")}) {
		t.Errorf("exit %d, result %+v", code, result)
	}
	if files, _ := os.ReadDir(filepath.Join(artifacts, "page")); len(files) != 1 {
		t.Errorf("the files of the red run are still there: %v", files)
	}
}

// A function signs in once, and two browser steps of the file start with its session at the
// same time.
func TestAFunctionSignsInForTheBrowserStepsOfAFile(t *testing.T) {
	needsBrowser(t)
	const cookie, token = "cookie-0123456789abcdef", "token-0123456789abcdef"
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/sign-in" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: cookie, Path: "/", HttpOnly: true})
			_, _ = fmt.Fprintf(w, `<h1>Welcome</h1><script>localStorage.auth = '{"token":"%s"}'</script>`, token)
			return
		}
		who := "stranger"
		if sent, err := r.Cookie("sid"); err == nil && sent.Value == cookie {
			who = "Ada"
		}
		_, _ = fmt.Fprintf(w, `<h1>Hello %s</h1><p></p><script>
			document.querySelector("p").textContent = localStorage.auth</script>`, who)
	}))
	t.Cleanup(app.Close)
	withoutAccount(t)
	visit := `
    browser:
      base_url: "{{appUrl}}"
      session: "{{in.session}}"
      steps:
        - goto: /home
        - expect: heading "Hello Ada"
        - read: {css: p}
          save_as: shown
        - screenshot: home
`
	root := flowFiles(t, map[string]string{
		"home.flow.yaml": "name: Home\nnodes:\n  in:\n    module: " + fileFunctionID +
			"\n    outputs: {session: out.session}\n    next: [one, two]\n  one:" + visit + "  two:" + visit,
		"function.flow.yaml": "name: Sign in\nrole: function\nid: " + fileFunctionID + `
nodes:
  sign-in:
    browser:
      base_url: "{{appUrl}}"
      keep_session: true
      steps: [{goto: /sign-in}, {expect: heading "Welcome"}]
    next: out
  out:
    output: {properties: {session: {type: string, value: "{{sign-in.session}}", secret: true}}}
`,
	})
	artifacts := filepath.Join(t.TempDir(), "out")

	stdout, stderr, code := runCLIWithLogs(t, "flow", "run", "-f", filepath.Join(root, "home.flow.yaml"),
		"--value", "appUrl="+app.URL, "--artifacts", artifacts, "--verbose", "-o", "json")

	if code != exitSuccess {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	saved, err := os.ReadFile(filepath.Join(artifacts, "home", "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	for where, content := range map[string]string{"stdout": stdout, "stderr": stderr, "result.json": string(saved)} {
		if strings.Contains(content, cookie) || strings.Contains(content, token) {
			t.Errorf("%s shows a part of the session", where)
		}
	}
	if result := decodeRun[FlowRunResult](t, stdout); len(result.Artifacts) != 3 {
		t.Errorf("artifacts = %v, want the result and the picture of each step", result.Artifacts)
	}
}
