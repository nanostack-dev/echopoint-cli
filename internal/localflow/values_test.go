package localflow_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"echopoint-cli/internal/localflow"
)

func file(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func environment(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, found := values[name]
		return value, found
	}
}

func TestValuesKeepTheirTypeFromAFileAndAFlagIsText(t *testing.T) {
	want := map[string]any{
		"text": "a", "count": int64(3), "big": int64(9007199254740993), "rate": 1.5, "on": true, "quoted": "3",
		"day": "2026-12-27", "empty": "", "flag": "42",
	}
	for name, content := range map[string]string{
		"values.yaml": "text: a\ncount: 3\nbig: 9007199254740993\nrate: 1.5\non: true\nquoted: \"3\"\nday: 2026-12-27\nempty: \"\"\n",
		"values.json": "{\n\t\"text\": \"a\", \"count\": 3, \"big\": 9007199254740993, \"rate\": 1.5, \"on\": true, \"quoted\": \"3\"," +
			" \"day\": \"2026-12-27\", \"empty\": \"\"}",
	} {
		values, err := localflow.ReadValues(localflow.ValueSources{
			ValuesFile: file(t, name, content), Values: []string{"flag=42"},
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(values.Inputs, want) || len(values.Secrets) != 0 {
			t.Errorf("%s: %#v, secrets %v", name, values.Inputs, values.Secrets)
		}
	}
}

func TestAFlagWinsOverAFile(t *testing.T) {
	values, err := localflow.ReadValues(localflow.ValueSources{
		ValuesFile:  file(t, "values.yaml", "url: file\nother: file\n"),
		Values:      []string{"url=http://a/?b=c"},
		SecretsFile: file(t, "secrets.yaml", "key: file-secret\npin: 0123\n"),
		SecretEnv:   []string{"key=SHOP_KEY"},
		LookupEnv:   environment(map[string]string{"SHOP_KEY": "env-secret"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"url": "http://a/?b=c", "other": "file", "key": "env-secret", "pin": "0123"}
	if !reflect.DeepEqual(values.Inputs, want) {
		t.Errorf("inputs %#v", values.Inputs)
	}
	if !slices.Equal(values.Secrets, []string{"key", "pin"}) {
		t.Errorf("secrets %v", values.Secrets)
	}
}

func TestBadValuesAreRefusedWithoutShowingASecret(t *testing.T) {
	const secret = "hunter2-hunter2"
	secrets := func(content string) localflow.ValueSources {
		return localflow.ValueSources{SecretsFile: file(t, "secrets.yaml", content)}
	}
	plain := func(content string) localflow.ValueSources {
		return localflow.ValueSources{ValuesFile: file(t, "values.yaml", content)}
	}
	both := secrets("password: " + secret + "\n")
	both.Values = []string{"password=x"}
	env := func(argument, value string) localflow.ValueSources {
		return localflow.ValueSources{
			SecretEnv: []string{argument}, LookupEnv: environment(map[string]string{"EMPTY": value}),
		}
	}
	for name, tc := range map[string]struct {
		sources localflow.ValueSources
		want    []string
	}{
		"plain and secret":  {both, []string{`"password"`, "plain and as a secret"}},
		"unset variable":    {env("key=SHOP_KEY", ""), []string{"SHOP_KEY", `"key"`, "not set"}},
		"empty variable":    {env("key=EMPTY", ""), []string{"EMPTY", "empty"}},
		"no variable":       {env("key", ""), []string{"--secret-env", "name=ENV_VAR"}},
		"no variable name":  {env("key="+secret+"/x", ""), []string{"--secret-env", "name=ENV_VAR"}},
		"no value":          {localflow.ValueSources{Values: []string{"url"}}, []string{"--value", "name=value"}},
		"no name":           {localflow.ValueSources{Values: []string{"=a"}}, []string{"--value", "name=value"}},
		"no file":           {localflow.ValueSources{ValuesFile: "nothing.yaml"}, []string{"nothing.yaml"}},
		"nested value":      {plain("a:\n  b: 1\n"), []string{"values.yaml:1", `"a"`}},
		"list":              {plain("- a\n"), []string{"values.yaml", "names and values"}},
		"null":              {plain("a: 1\nb:\n"), []string{"values.yaml:2", `"b"`, "no value"}},
		"twice":             {plain("a: 1\na: 2\n"), []string{"values.yaml:2", `"a"`, "twice"}},
		"secret text":       {secrets(secret), []string{"secrets.yaml", "names and values"}},
		"nested secret":     {secrets("a: [" + secret + "]\n"), []string{"secrets.yaml:1", `"a"`}},
		"secret alias":      {secrets("a: *" + secret + "\n"), []string{"secrets.yaml", "YAML"}},
		"secret bad quotes": {secrets("a: 'b\n" + secret + "\n"), []string{"secrets.yaml", "YAML"}},
		"empty secret":      {secrets("a: ''\n"), []string{"secrets.yaml:1", `"a"`, "no value"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := localflow.ReadValues(tc.sources)
			refuses(t, err, tc.want...)
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error shows the secret: %v", err)
			}
		})
	}
}

func TestAnEmptyFileHasNoValues(t *testing.T) {
	values, err := localflow.ReadValues(localflow.ValueSources{ValuesFile: file(t, "values.yaml", "# nothing\n")})
	if err != nil || len(values.Inputs) != 0 {
		t.Errorf("values %v, err %v", values, err)
	}
}
