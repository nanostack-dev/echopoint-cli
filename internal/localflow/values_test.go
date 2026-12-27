package localflow_test

import (
	"fmt"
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
	both.ValuesFile = file(t, "values.yaml", "password: x\n")
	bothFlags := localflow.ValueSources{
		Values: []string{"password=x"}, SecretEnv: []string{"password=SHOP"},
		LookupEnv: environment(map[string]string{"SHOP": secret}),
	}
	environ := func(variables ...string) localflow.ValueSources {
		return localflow.ValueSources{Environ: variables}
	}
	env := func(argument, value string) localflow.ValueSources {
		return localflow.ValueSources{
			SecretEnv: []string{argument}, LookupEnv: environment(map[string]string{"EMPTY": value}),
		}
	}
	for name, tc := range map[string]struct {
		sources localflow.ValueSources
		want    []string
	}{
		"plain and secret": {both, []string{`"password"`, "plain and as a secret"}},
		"both by flags":    {bothFlags, []string{`"password"`, "plain and as a secret"}},
		"both by variables": {
			environ("ECHOPOINT_VALUE_password=x", "ECHOPOINT_SECRET_password="+secret),
			[]string{`"password"`, "plain and as a secret"},
		},
		"own without name": {environ("ECHOPOINT_SECRET_=" + secret), []string{"ECHOPOINT_SECRET_", "name"}},
		"unset variable":   {env("key=SHOP_KEY", ""), []string{"SHOP_KEY", `"key"`, "not set"}},
		"empty variable":   {env("key=EMPTY", ""), []string{"EMPTY", "empty"}},
		"no variable":      {env("key", ""), []string{"--secret-env", "name=ENV_VAR"}},
		"no variable name": {env("key="+secret+"/x", ""), []string{"--secret-env", "name=ENV_VAR"}},
		"no value":         {localflow.ValueSources{Values: []string{secret}}, []string{"--value", "name=value"}},
		"no name":          {localflow.ValueSources{Values: []string{"=a"}}, []string{"--value", "name=value"}},
		"no values file": {
			localflow.ValueSources{ValuesFile: "{url: " + secret + "}"},
			[]string{"--values-file: the file cannot be read: "},
		},
		"no secrets file": {
			localflow.ValueSources{SecretsFile: `{"password":"` + secret + `"}`},
			[]string{"--secrets-file: the file cannot be read: "},
		},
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

// Somebody who forgets the name writes a value in its place. The names go to Echopoint.
func TestATextThatIsNoNameIsRefusedWithoutShowingIt(t *testing.T) {
	const secret = "hunter2-hunter2"
	for _, name := range []string{
		"", "https://u:" + secret + "@dev.test/?a", secret + "/x", secret + "?x", secret + "#x", secret + "&x",
		"a " + secret, "a\t" + secret, secret + "+x", secret + "!", secret + "%20", `"` + secret, secret + ",x",
	} {
		for from, sources := range map[string]localflow.ValueSources{
			"--value":         {Values: []string{name + "=b"}},
			"--secret-env":    {SecretEnv: []string{name + "=HOME"}},
			"ECHOPOINT_VALUE": {Environ: []string{"ECHOPOINT_VALUE_" + name + "=b"}},
			"values.yaml":     {ValuesFile: file(t, "values.yaml", fmt.Sprintf("%q: b\n", name))},
			"secrets.yaml":    {SecretsFile: file(t, "secrets.yaml", fmt.Sprintf("%q: b\n", name))},
			"local.yaml":      {Folder: repository(t, fmt.Sprintf("values: {%q: b}\n", name))},
		} {
			_, err := localflow.ReadValues(sources)
			refuses(t, err, from, "name")
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error shows the secret: %v", from, err)
			}
		}
	}
	values, err := localflow.ReadValues(localflow.ValueSources{Values: []string{"a-B_9=1", "é=2", "input.url=3"}})
	if err != nil || len(values.Inputs) != 3 {
		t.Errorf("values %v, err %v", values.Inputs, err)
	}
}

func TestAnEmptySecretOfThisComputerMattersWhenItIsRead(t *testing.T) {
	sources := localflow.ValueSources{Environ: []string{"ECHOPOINT_SECRET_key="}}
	values, err := localflow.ReadValues(sources)
	if err != nil {
		t.Fatal(err)
	}
	refuses(t, values.CheckSecrets(), "ECHOPOINT_SECRET_key", `"key"`, "empty")
	if err = values.Without([]string{"key"}).CheckSecrets(); err != nil {
		t.Error(err)
	}
	sources.Values = []string{"key=mine"}
	if values, err = localflow.ReadValues(sources); err != nil || values.CheckSecrets() != nil {
		t.Errorf("a flag gives the value, but: %v, %v", err, values.CheckSecrets())
	}
}

func TestAnEmptyFileHasNoValues(t *testing.T) {
	values, err := localflow.ReadValues(localflow.ValueSources{ValuesFile: file(t, "values.yaml", "# nothing\n")})
	if err != nil || len(values.Inputs) != 0 {
		t.Errorf("values %v, err %v", values, err)
	}
}

func TestTheFirstLevelWinsAndASecretStaysOne(t *testing.T) {
	root := repository(t, "values:\n  a: local\n  b: local\n  c: local\n  d: 4\n  token: local\n")
	folder := filepath.Join(root, "apps", "shop")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	valuesFile := file(t, "values.yaml", "a: file\nb: file\nc: file\n")

	values, err := localflow.ReadValues(localflow.ValueSources{
		Values:      []string{"a=flag", "token=flag"},
		Environ:     []string{"HOME=/", "ECHOPOINT_VALUE_a=own", "ECHOPOINT_VALUE_b=own=1", "ECHOPOINT_VALUE_empty="},
		ValuesFile:  valuesFile,
		SecretsFile: file(t, "secrets.yaml", "token: file\n"),
		Folder:      folder,
	})
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]any{
		"a": "flag", "b": "own=1", "c": "file", "d": int64(4), "token": "flag", "empty": "",
	}
	if !reflect.DeepEqual(values.Inputs, want) {
		t.Errorf("inputs %#v", values.Inputs)
	}
	if !slices.Equal(values.Secrets, []string{"token"}) {
		t.Errorf("secrets %v", values.Secrets)
	}
	for name, source := range map[string]string{
		"a": "--value", "b": "ECHOPOINT_VALUE_b", "c": valuesFile,
		"d": filepath.Join("..", "..", ".echopoint", "local.yaml"),
	} {
		if got := values.Source(name); got != source {
			t.Errorf("%s is from %q, want %q", name, got, source)
		}
	}
	if got := values.FlagNames(); !slices.Equal(got, []string{"a", "token"}) {
		t.Errorf("flags give %v", got)
	}
	left := values.Without([]string{"token", "a"})
	if !slices.Equal(left.Names(), []string{"b", "c", "d", "empty"}) || len(left.Secrets) != 0 {
		t.Errorf("left %v, secrets %v", left.Names(), left.Secrets)
	}
}
