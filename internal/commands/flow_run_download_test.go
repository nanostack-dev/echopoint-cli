package commands

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const downloadsFlow = `name: Get the receipts
nodes:
  page:
    display_name: Get the receipts
    browser:
      base_url: "{{appUrl}}"
      steps:
        - goto: /
        - fill: {label: Key}
          value: "{{appKey}}"
        - click: {text: First}
          downloads: first
        - click: {text: Second}
          downloads: second
        - click: {text: Hostile}
          downloads: hostile
`

func newReceipts(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<label>Key <input></label><a href="/first">First</a>
			<a href="/second">Second</a><a href="/hostile">Hostile</a>`))
	})
	for path, name := range map[string]string{
		"/first": "receipt.pdf", "/second": "receipt.pdf", "/hostile": `../../.ssh/` + appSecret + `.sh`,
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
			_, _ = w.Write([]byte("%PDF " + path))
		})
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestTheFilesThatAPageDownloadsAreKeptBesideTheResult(t *testing.T) {
	needsBrowser(t)
	app := newReceipts(t)
	withoutAccount(t)
	t.Setenv("SHOP_KEY", appSecret)
	root := flowFiles(t, map[string]string{"receipts.flow.yaml": downloadsFlow})
	out := filepath.Join(t.TempDir(), "out")
	folder := filepath.Join(out, "receipts")
	run := func(format string) (string, string) {
		stdout, stderr, code := runCLIWithLogs(t, "flow", "run", "-f", filepath.Join(root, "receipts.flow.yaml"),
			"--value", "appUrl="+app.URL, "--secret-env", "appKey=SHOP_KEY", "--artifacts", out, "-o", format)
		if code != exitSuccess {
			t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, appSecret) {
			t.Error("an output shows the secret")
		}
		return stdout, stderr
	}

	stdout, _ := run("json")

	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	var names, paths []string
	for _, entry := range entries {
		names = append(names, entry.Name())
		if entry.Name() != ".echopoint-downloads" {
			paths = append(paths, filepath.Join(folder, entry.Name()))
		}
	}
	if len(names) != 5 || !slices.Contains(names, "page-download-1-receipt.pdf") ||
		!slices.Contains(
			names,
			"page-download-2-receipt.pdf",
		) || strings.Contains(strings.Join(names, " "), appSecret) {
		t.Fatalf("files = %q", names)
	}
	if got := decodeRun[FlowRunResult](t, stdout).Artifacts; !slices.Equal(got, paths) {
		t.Errorf("artifacts = %q, want %q", got, paths)
	}
	content, err := os.ReadFile(filepath.Join(folder, "page-download-2-receipt.pdf"))
	if err != nil || string(content) != "%PDF /second" {
		t.Errorf("content = %q, %v", content, err)
	}
	saved, err := os.ReadFile(filepath.Join(folder, "result.json"))
	if err != nil || !strings.Contains(string(saved), `"saved_as": "page-download-2-receipt.pdf"`) ||
		strings.Contains(string(saved), appSecret) {
		t.Errorf("result.json = %s, %v", saved, err)
	}

	_, stderr := run("table")

	if !strings.Contains(stderr, "Files of this run: "+folder+"\n") {
		t.Errorf("the summary does not name the folder:\n%s", stderr)
	}
	if again, _ := os.ReadDir(folder); len(again) != len(entries) {
		t.Errorf("a second run leaves %v", again)
	}
}
