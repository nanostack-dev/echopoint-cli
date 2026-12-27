package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"echopoint-cli/internal/api"
)

const payError = "TypeError: Cannot read properties of null (reading 'sum')"

// newBrokenShop is an app whose button Pay runs a script that fails, and whose button Key
// fails with the secret in the text of the error.
func newBrokenShop(t *testing.T) *httptest.Server {
	t.Helper()
	pages := map[string]string{
		"/": `<title>All teas</title><h1>All teas</h1><a href="/green">Green tea</a>
			<button id="pay">Pay</button><button id="key">Key</button><script src="/app.js"></script>`,
		"/green": `<title>Green tea</title><h1>Green tea</h1>`,
		"/app.js": `function total(cart) { return cart.sum }
pay.onclick = () => { total(null) };
key.onclick = () => { throw new Error("no order for ` + appSecret + `") };`,
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".js") {
			w.Header().Set("Content-Type", "text/javascript")
		}
		_, _ = io.WriteString(w, pages[r.URL.Path])
	}))
	t.Cleanup(app.Close)
	return app
}

func brokenShopFlow(setting, steps string) string {
	return "name: Pay\nnodes:\n  shop:\n    display_name: Pay for the tea\n    browser:\n      base_url: \"{{appUrl}}\"\n" +
		setting + "      steps:\n        - goto: /\n" + steps
}

func TestAnErrorOfThePageFailsAFileUnlessItIsAllowed(t *testing.T) {
	needsBrowser(t)
	app := newBrokenShop(t)
	withoutAccount(t)
	const (
		setting = "      fail_on_page_errors: "
		pay     = "        - click: button \"Pay\"\n        - expect: heading \"All teas\"\n"
	)
	for name, tc := range map[string]struct {
		setting string
		fails   bool
	}{
		"on":                    {setting + "true\n", true},
		"another error allowed": {setting + "{allow: [\"TypeError: x is null\"]}\n", true},
		"no setting":            {"", false},
		"off":                   {setting + "false\n", false},
		"allowed":               {setting + "{allow: [{contains: \"reading 'sum'\"}]}\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			root := flowFiles(t, map[string]string{"pay.flow.yaml": brokenShopFlow(tc.setting, pay)})

			stdout, stderr, code := runCLI(t, "flow", "run", "-f", filepath.Join(root, "pay.flow.yaml"),
				"--value", "appUrl="+app.URL, "-o", "json")

			if !tc.fails {
				if code != exitSuccess || strings.Contains(stdout+stderr, "page_errors") {
					t.Errorf("exit %d\n%s%s", code, stdout, stderr)
				}
				return
			}
			if code != exitFlowFailed {
				t.Fatalf("exit %d, want %d\n%s%s", code, exitFlowFailed, stdout, stderr)
			}
			checkPayError(t, app.URL, stdout, stderr)
		})
	}
}

// checkPayError looks for the text, the step, the place and the caller of the error.
func checkPayError(t *testing.T, appURL, stdout, stderr string) {
	t.Helper()
	result := decodeRun[FlowRunResult](t, stdout)
	if len(result.Nodes) != 1 || len(result.Nodes[0].PageErrors) != 1 {
		t.Fatalf("no page error in %s", stdout)
	}
	got := result.Nodes[0].PageErrors[0]
	if got.Step != 1 || got.Message != payError || got.Times != 1 || got.URL != appURL+"/app.js" ||
		got.Line != 1 || got.Column == 0 || !strings.Contains(got.Stack, "at total (") {
		t.Errorf("page error = %+v", got)
	}
	want := fmt.Sprintf("    Page error in step 2: %s\n      at total (%s/app.js:1:", payError, appURL)
	if !strings.Contains(stderr, want) || !strings.Contains(stderr, "      at pay.onclick (") {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
}

func TestAnErrorOfThePageHidesTheSecret(t *testing.T) {
	needsBrowser(t)
	app := newBrokenShop(t)
	withoutAccount(t)
	t.Setenv("SHOP_KEY", appSecret)
	root := flowFiles(t, map[string]string{"key.flow.yaml": brokenShopFlow(
		"      fail_on_page_errors: {allow: [\"Error: {{appKey}}\"]}\n", "        - click: button \"Key\"\n")})

	stdout, stderr, code := runCLIWithLogs(t, "flow", "run", "-f", filepath.Join(root, "key.flow.yaml"),
		"--value", "appUrl="+app.URL, "--secret-env", "appKey=SHOP_KEY", "-o", "json")

	if code != exitFlowFailed || strings.Contains(stdout+stderr, appSecret) {
		t.Errorf("exit %d\n%s%s", code, stdout, stderr)
	}
	result := decodeRun[FlowRunResult](t, stdout)
	if len(result.Nodes) != 1 || len(result.Nodes[0].PageErrors) != 1 ||
		result.Nodes[0].PageErrors[0].Message != "Error: no order for ***" {
		t.Errorf("result = %s", stdout)
	}
}

func TestAFileGoesBackAndForward(t *testing.T) {
	needsBrowser(t)
	app := newBrokenShop(t)
	withoutAccount(t)
	root := flowFiles(t, map[string]string{"history.flow.yaml": brokenShopFlow("", `        - click: link "Green tea"
        - expect: heading "Green tea"
        - go: back
        - expect: heading "All teas"
        - go: forward
        - expect: heading "Green tea"
`)})

	stdout, stderr, code := runCLI(t, "flow", "run", "-f", filepath.Join(root, "history.flow.yaml"),
		"--value", "appUrl="+app.URL, "-o", "json")

	if code != exitSuccess {
		t.Errorf("exit %d\n%s%s", code, stdout, stderr)
	}
}

func TestAStoredFlowFailsOnAnErrorOfThePage(t *testing.T) {
	needsBrowser(t)
	app := newBrokenShop(t)
	var definition api.FlowDefinition
	if err := json.Unmarshal([]byte(`{"name":"Pay","version":"1.0","edges":[],"nodes":[{"id":"shop","type":"browser",
		"display_name":"Pay for the tea","data":{"base_url":"`+app.URL+`","fail_on_page_errors":{},
		"steps":[{"goto":"/"},{"click":{"role":"button","name":"Pay"}}]}}]}`), &definition); err != nil {
		t.Fatal(err)
	}
	fake := newBrowserAPI(t, definition)
	isolateCLIEnvironment(t, fake.URL)

	stdout, stderr, code := runCLI(t, "flow", "run", flowUUID().String(), "--verbose", "-o", "json")

	if code != exitFlowFailed {
		t.Fatalf("exit %d, want %d\n%s%s", code, exitFlowFailed, stdout, stderr)
	}
	checkPayError(t, app.URL, stdout, stderr)
}

func TestTheSummaryShowsTheFirstPageErrorsAndCallers(t *testing.T) {
	frames := strings.Repeat("\n    at next (https://shop.example/app.js:3:1)", 7)
	found := []PageErrorSummary{
		// The message can have several lines, and only the lines of callers are printed.
		{Step: 1, Message: "Error: a b", Page: "receipt", Times: 3, Stack: "Error: a\n::error::b" + frames},
		{Step: 1, Message: "without a stack", URL: "https://shop.example/app.js", Line: 1, Column: 2},
		// GitHub ends a line at \r too, and the page can write one.
		{Step: 1, Message: "Error: 2", Stack: "Error: 2\n    at two (https://shop.example/app.js:4:1)\r::error::c"},
		{Step: 2, Message: "Error: 3", Stack: "Error: 3\n    at three (https://shop.example/app.js:5:1)"},
	}
	first := "    Page error in step 2, on page receipt, 3 times: Error: a b\n" +
		strings.Repeat("      at next (https://shop.example/app.js:3:1)\n", 5)
	second := "    Page error in step 2: without a stack\n      at https://shop.example/app.js:1:2\n"
	third := "    Page error in step 2: Error: 2\n      at two (https://shop.example/app.js:4:1)\n"
	const rest = "    The rest is in page_errors of -o json\n"
	for _, tc := range []struct {
		found []PageErrorSummary
		want  string
	}{
		{nil, ""},
		{found[1:3], second + third},
		{found[:1], first + rest},
		{found, first + second + third + rest},
		{found[1:], second + third + "    Page error in step 3: Error: 3\n      at three (https://shop.example/app.js:5:1)\n"},
	} {
		var printed strings.Builder
		writePageErrors(&printed, tc.found)
		if got := printed.String(); got != tc.want {
			t.Errorf("%d errors:\n%s\nwant:\n%s", len(tc.found), got, tc.want)
		}
	}
}

// GitHub ends an annotation at the first line break, and the error of the page is often
// below it.
func TestTheGitHubAnnotationHasTheErrorOfThePage(t *testing.T) {
	needsBrowser(t)
	app := newBrokenShop(t)
	withoutAccount(t)
	t.Setenv("GITHUB_ACTIONS", "true")
	root := flowFiles(t, map[string]string{"pay.flow.yaml": brokenShopFlow("      fail_on_page_errors: true\n",
		"        - click: button \"Pay\"\n        - expect: heading \"All teas\"\n")})
	file := filepath.Join(root, "pay.flow.yaml")

	_, stderr, _ := runCLI(t, "flow", "run", "-f", file, "--value", "appUrl="+app.URL)

	var annotation string
	for line := range strings.Lines(stderr) {
		if strings.HasPrefix(line, "::error::Flow "+file+" failed: step 2 ") {
			annotation = line
		}
	}
	if !strings.Contains(annotation, payError) || !strings.Contains(annotation, "%0Awhen it is expected") {
		t.Errorf("annotation = %q\n%s", annotation, stderr)
	}
	if got, want := annotationText("100% wrong\r\nbelow\n"), "100%25 wrong%0D%0Abelow\n"; got != want {
		t.Errorf("annotation = %q, want %q", got, want)
	}
}
