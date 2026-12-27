package localflow

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// ValueSources is where the values of a run come from. A flag wins over a file.
type ValueSources struct {
	// Values are name=value, always text.
	Values []string
	// ValuesFile is a YAML or JSON map whose values keep their type.
	ValuesFile string
	// SecretsFile is such a map too. Its values are text and secret.
	SecretsFile string
	// SecretEnv are name=ENV_VAR.
	SecretEnv []string
	// LookupEnv reads an environment variable.
	LookupEnv func(string) (string, bool)
}

// Values are the inputs of a run.
type Values struct {
	Inputs map[string]any
	// Secrets names the inputs that the engine masks, sorted.
	Secrets []string
}

// Names lists the names of all inputs.
func (v Values) Names() []string { return slices.Sorted(maps.Keys(v.Inputs)) }

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ReadValues reads all sources. No error holds a value that can be secret.
func ReadValues(sources ValueSources) (Values, error) {
	plain, err := readMap(sources.ValuesFile, plainValue)
	if err != nil {
		return Values{}, err
	}
	for _, argument := range sources.Values {
		name, value, found := strings.Cut(argument, "=")
		if name = strings.TrimSpace(name); !found || name == "" {
			return Values{}, fmt.Errorf("--value %q: write it as name=value", argument)
		}
		plain[name] = value
	}
	secret, err := readMap(sources.SecretsFile, secretValue)
	if err != nil {
		return Values{}, err
	}
	for _, argument := range sources.SecretEnv {
		name, value, envErr := secretFromEnv(argument, sources.LookupEnv)
		if envErr != nil {
			return Values{}, envErr
		}
		secret[name] = value
	}
	values := Values{Inputs: plain, Secrets: slices.Sorted(maps.Keys(secret))}
	for _, name := range values.Secrets {
		if _, both := plain[name]; both {
			return Values{}, fmt.Errorf("the value %q is given as plain and as a secret: keep one", name)
		}
	}
	maps.Copy(values.Inputs, secret)
	return values, nil
}

// secretFromEnv never repeats an argument that it cannot read: somebody can have
// written the secret itself.
func secretFromEnv(argument string, lookup func(string) (string, bool)) (string, string, error) {
	name, variable, _ := strings.Cut(argument, "=")
	name = strings.TrimSpace(name)
	if name == "" || !envName.MatchString(variable) {
		return "", "", fmt.Errorf("--secret-env takes name=ENV_VAR, with the name of an environment variable")
	}
	value, found := lookup(variable)
	if !found {
		return "", "", fmt.Errorf("the environment variable %s is not set, and the secret %q reads it", variable, name)
	}
	if value == "" {
		return "", "", fmt.Errorf("the environment variable %s is empty, and the secret %q reads it", variable, name)
	}
	return name, value, nil
}

// readMap reads a flat map of names and values. JSON is YAML too. The reader of
// YAML quotes the text it does not understand, so its own error stays out.
func readMap(file string, read func(*yaml.Node) (any, string)) (map[string]any, error) {
	values := map[string]any{}
	if file == "" {
		return values, nil
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if yaml.Unmarshal(content, &document) != nil {
		return nil, fmt.Errorf("%s is not valid YAML or JSON", file)
	}
	if len(document.Content) == 0 {
		return values, nil
	}
	body := document.Content[0]
	if body.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a map of names and values", file)
	}
	for i := 0; i+1 < len(body.Content); i += 2 {
		key, node := body.Content[i], body.Content[i+1]
		name := strings.TrimSpace(key.Value)
		if key.Kind != yaml.ScalarNode || name == "" {
			return nil, fmt.Errorf("%s:%d: a value needs a name", file, key.Line)
		}
		if _, twice := values[name]; twice {
			return nil, fmt.Errorf("%s:%d: %q is there twice", file, key.Line, name)
		}
		if node.Kind == yaml.AliasNode {
			node = node.Alias
		}
		if node.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("%s:%d: %q must be a text, a number, true or false", file, key.Line, name)
		}
		value, problem := read(node)
		if problem != "" {
			return nil, fmt.Errorf("%s:%d: %q %s", file, key.Line, name, problem)
		}
		values[name] = value
	}
	return values, nil
}

const noValue = "has no value"

// plainValue keeps the type that the file gives. A date stays the text it is.
func plainValue(node *yaml.Node) (any, string) {
	switch node.ShortTag() {
	case "!!null":
		return nil, noValue + `: write "" for an empty text`
	case "!!int", "!!float", "!!bool":
		var value any
		if node.Decode(&value) != nil {
			return nil, "is not a number"
		}
		if number, isInt := value.(int); isInt {
			return int64(number), ""
		}
		return value, ""
	default:
		return node.Value, ""
	}
}

// secretValue keeps the text as it is written, so 0123 stays 0123.
func secretValue(node *yaml.Node) (any, string) {
	if node.ShortTag() == "!!null" || node.Value == "" {
		return nil, noValue
	}
	return node.Value, ""
}
