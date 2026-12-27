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

// ValueSources is where the values of a run come from. The first level wins: the
// flags, then the variables of this computer, then the two files of the flags, then
// the local file.
type ValueSources struct {
	// Values are name=value, always text.
	Values []string
	// SecretEnv are name=ENV_VAR.
	SecretEnv []string
	// Environ are the variables of this computer as NAME=value, of which those with
	// the prefix valuePrefix or secretPrefix count.
	Environ []string
	// ValuesFile is a YAML or JSON map whose values keep their type.
	ValuesFile string
	// SecretsFile is such a map too. Its values are text and secret.
	SecretsFile string
	// Folder is where the search for the local file starts. Empty reads none.
	Folder string
	// LookupEnv reads an environment variable.
	LookupEnv func(string) (string, bool)
}

const (
	valuePrefix  = "ECHOPOINT_VALUE_"
	secretPrefix = "ECHOPOINT_SECRET_" //nolint:gosec // the start of a name, no credential
)

// Values are the inputs of a run.
type Values struct {
	Inputs map[string]any
	// Secrets names the inputs that the engine masks, sorted.
	Secrets []string

	given level
}

// given is one value. Its source is what a person can look for.
type given struct {
	value    any
	secret   bool
	fromFlag bool
	source   string
}

// level holds the values of sources that do not win over each other.
type level map[string]given

func (l level) add(name string, one given) error {
	if other, there := l[name]; there && other.secret != one.secret {
		return fmt.Errorf("the value %q is given as plain and as a secret: keep one", name)
	}
	l[name] = one
	return nil
}

func (l level) addAll(values map[string]any, secret bool, source string) error {
	for name, value := range values {
		if err := l.add(name, given{value: value, secret: secret, source: source}); err != nil {
			return err
		}
	}
	return nil
}

func valuesOf(all level) Values {
	values := Values{Inputs: make(map[string]any, len(all)), given: all}
	for name, one := range all {
		values.Inputs[name] = one.value
		if one.secret {
			values.Secrets = append(values.Secrets, name)
		}
	}
	slices.Sort(values.Secrets)
	return values
}

// Names lists the names of all inputs.
func (v Values) Names() []string { return slices.Sorted(maps.Keys(v.Inputs)) }

// Source says where the value of a name comes from, such as --value.
func (v Values) Source(name string) string { return v.given[name].source }

// FlagNames lists the names that --value or --secret-env gives.
func (v Values) FlagNames() []string {
	return slices.DeleteFunc(v.Names(), func(name string) bool { return !v.given[name].fromFlag })
}

// Without returns the values without those of names.
func (v Values) Without(names []string) Values {
	left := maps.Clone(v.given)
	maps.DeleteFunc(left, func(name string, _ given) bool { return slices.Contains(names, name) })
	return valuesOf(left)
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ReadValues reads all sources. No error holds a value that can be secret. A name
// that one level calls secret stays secret when another level gives its value.
func ReadValues(sources ValueSources) (Values, error) {
	merged := level{}
	for _, read := range []func(ValueSources) (level, error){localLevel, fileLevel, environmentLevel, flagLevel} {
		higher, err := read(sources)
		if err != nil {
			return Values{}, err
		}
		for name, one := range higher {
			one.secret = one.secret || merged[name].secret
			merged[name] = one
		}
	}
	return valuesOf(merged), nil
}

func flagLevel(sources ValueSources) (level, error) {
	values := level{}
	for _, argument := range sources.Values {
		name, value, found := strings.Cut(argument, "=")
		if name = strings.TrimSpace(name); !found || name == "" {
			return nil, fmt.Errorf("--value %q: write it as name=value", argument)
		}
		if err := values.add(name, given{value: value, fromFlag: true, source: "--value"}); err != nil {
			return nil, err
		}
	}
	for _, argument := range sources.SecretEnv {
		name, value, err := secretFromEnv(argument, sources.LookupEnv)
		if err != nil {
			return nil, err
		}
		if err = values.add(name, given{value: value, secret: true, fromFlag: true, source: "--secret-env"}); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func environmentLevel(sources ValueSources) (level, error) {
	values := level{}
	for _, variable := range sources.Environ {
		key, value, _ := strings.Cut(variable, "=")
		name, plain := strings.CutPrefix(key, valuePrefix)
		secret := false
		if !plain {
			name, secret = strings.CutPrefix(key, secretPrefix)
		}
		switch {
		case !plain && !secret:
			continue
		case name == "":
			return nil, fmt.Errorf("the environment variable %s needs the name of a value at its end", key)
		case secret && value == "":
			return nil, emptySecret(key, name)
		}
		if err := values.add(name, given{value: value, secret: secret, source: key}); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func fileLevel(sources ValueSources) (level, error) {
	values := level{}
	plain, err := readMap(sources.ValuesFile, plainValue)
	if err != nil {
		return nil, err
	}
	if err = values.addAll(plain, false, sources.ValuesFile); err != nil {
		return nil, err
	}
	secret, err := readMap(sources.SecretsFile, secretValue)
	if err != nil {
		return nil, err
	}
	return values, values.addAll(secret, true, sources.SecretsFile)
}

func emptySecret(variable, name string) error {
	return fmt.Errorf("the environment variable %s is empty, and the secret %q reads it", variable, name)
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
		return "", "", emptySecret(variable, name)
	}
	return name, value, nil
}

// readMap reads a file that is a flat map of names and values.
func readMap(file string, read func(*yaml.Node) (any, string)) (map[string]any, error) {
	if file == "" {
		return map[string]any{}, nil
	}
	body, err := readBody(file)
	if err != nil {
		return nil, err
	}
	return readPairs(file, body, read)
}

// readBody reads a YAML file, which JSON is too, or returns nil for one without
// content. The reader of YAML quotes the text it does not understand, so its own
// error stays out.
func readBody(file string) (*yaml.Node, error) {
	content, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if yaml.Unmarshal(content, &document) != nil {
		return nil, fmt.Errorf("%s is not valid YAML or JSON", file)
	}
	if len(document.Content) == 0 {
		return nil, nil
	}
	return document.Content[0], nil
}

// readPairs reads a flat map of names and values.
func readPairs(file string, body *yaml.Node, read func(*yaml.Node) (any, string)) (map[string]any, error) {
	values := map[string]any{}
	if body == nil {
		return values, nil
	}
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
