package commands

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const redirectFlow = `name: Download
nodes:
  download:
    request:
      method: GET
      url: "{{appUrl}}/files/1?token={{key}}"
      headers: {X-Api-Key: "{{key}}", Accept: application/json}
FOLLOW
    expect: "status: WANT"
`

// A flow file follows a redirect only with follow_redirects: true, and what the
// step sends to its own server does not go to the next one.
func TestAFlowFileFollowsARedirectOnlyWhenItSaysSo(t *testing.T) {
	for name, tc := range map[string]struct {
		field, want string
		followed    int
	}{
		"absent": {want: "302"},
		"false":  {field: "      follow_redirects: false", want: "302"},
		"true":   {field: "      follow_redirects: true", want: "200", followed: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var arrived []http.Header
			storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				arrived = append(arrived, r.Header.Clone())
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"file":1}`))
			}))
			defer storage.Close()
			// The other server has another host name as well as another port.
			target := strings.Replace(storage.URL, "127.0.0.1", "localhost", 1) + "/stored"
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Api-Key") != appSecret || r.URL.Query().Get("token") != appSecret {
					t.Errorf("the first server got key %q and %q", r.Header.Get("X-Api-Key"), r.URL)
				}
				http.Redirect(w, r, target, http.StatusFound)
			}))
			defer app.Close()
			withoutAccount(t)
			t.Setenv("DOWNLOAD_KEY", appSecret)
			flow := strings.NewReplacer("FOLLOW", tc.field, "WANT", tc.want).Replace(redirectFlow)
			file := filepath.Join(flowFiles(t, map[string]string{"download.flow.yaml": flow}), "download.flow.yaml")

			stdout, stderr, code := runCLI(t, "flow", "run", "-f", file,
				"--value", "appUrl="+app.URL, "--secret-env", "key=DOWNLOAD_KEY", "-o", "json")

			if code != exitSuccess {
				t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
			}
			if len(arrived) != tc.followed {
				t.Fatalf("%d requests reached the other server, want %d", len(arrived), tc.followed)
			}
			for _, header := range arrived {
				if header.Get("Accept") != "application/json" {
					t.Errorf("Accept did not go along: %v", header)
				}
				for key, values := range header {
					if key == "X-Api-Key" || key == "Referer" || slices.ContainsFunc(values, func(value string) bool {
						return strings.Contains(value, appSecret)
					}) {
						t.Errorf("the other server got %s: %v", key, values)
					}
				}
			}
		})
	}
}
