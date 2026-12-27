package localflow_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"echopoint-cli/internal/localflow"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTheLocalFileIsFoundUpToTheRootOfTheRepository(t *testing.T) {
	local := filepath.Join(".echopoint", "local.yaml")
	for name, tc := range map[string]struct {
		files []string
		from  string
		want  []string
	}{
		"in the folder":       {[]string{"repo/.git", "repo/app/" + local}, "repo/app", []string{"repo/app"}},
		"at the root":         {[]string{"repo/.git/HEAD", "repo/" + local}, "repo/app/web", []string{"repo"}},
		"the nearest":         {[]string{"repo/.git", "repo/" + local, "repo/app/" + local}, "repo/app/web", []string{"repo/app"}},
		"not above the root":  {[]string{"repo/.git", local}, "repo/app", nil},
		"no repository":       {[]string{"plain/" + local}, "plain/app", nil},
		"no repository, here": {[]string{"plain/" + local}, "plain", []string{"plain"}},
		"no file":             {[]string{"repo/.git"}, "repo", nil},
		"a file in its place": {[]string{"repo/.git", "repo/.echopoint"}, "repo", nil},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for _, path := range tc.files {
				folder := filepath.ToSlash(filepath.Dir(filepath.Dir(path)))
				write(t, filepath.Join(root, path), "values: {\"in\": \""+folder+"\"}\n")
			}
			folder := filepath.Join(root, tc.from)
			if err := os.MkdirAll(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			values, err := localflow.ReadValues(localflow.ValueSources{Folder: folder})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			if value, found := values.Inputs["in"].(string); found {
				got = append(got, value)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got the file of %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTheLocalFileHoldsPlainValuesOnly(t *testing.T) {
	const secret = "hunter2-hunter2"
	for name, tc := range map[string]struct {
		content string
		want    []string
	}{
		"secrets":      {"values: {a: b}\nsecrets:\n  key: " + secret + "\n", []string{"local.yaml:2", "ECHOPOINT_SECRET_<name>", "--secret-env"}},
		"no values":    {secret + ": x\n", []string{"local.yaml:1", "values"}},
		"a text":       {secret, []string{"local.yaml", "values"}},
		"values twice": {"values: {a: b}\nvalues: {}\n", []string{"local.yaml:2", "twice"}},
		"a list":       {"values: [a]\n", []string{"local.yaml", "names and values"}},
		"nested":       {"values:\n  a: {b: c}\n", []string{"local.yaml:2", `"a"`}},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			write(t, filepath.Join(folder, ".echopoint", "local.yaml"), tc.content)
			_, err := localflow.ReadValues(localflow.ValueSources{Folder: folder})
			refuses(t, err, tc.want...)
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error shows the secret: %v", err)
			}
		})
	}
	for _, empty := range []string{"", "# nothing\n", "values:\n"} {
		folder := t.TempDir()
		write(t, filepath.Join(folder, ".echopoint", "local.yaml"), empty)
		values, err := localflow.ReadValues(localflow.ValueSources{Folder: folder})
		if err != nil || len(values.Inputs) != 0 {
			t.Errorf("%q: values %v, err %v", empty, values, err)
		}
	}
}
