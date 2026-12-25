package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// parseStepValues turns repeated `node.output=value` arguments into the
// `{node: {output: value}}` shape of a step run request. A value is read as JSON
// when it is valid JSON (a number, a boolean, null, an object, a quoted string)
// and is the plain string otherwise; with asString every value stays a string,
// which is what a secret output holds.
func parseStepValues(pairs []string, flag string, asString bool) (map[string]map[string]any, error) {
	values := map[string]map[string]any{}
	for _, pair := range pairs {
		key, raw, found := strings.Cut(pair, "=")
		if !found {
			return nil, fmt.Errorf("%s %q: write it as node.output=value", flag, redactPair(pair, asString))
		}
		node, output, found := strings.Cut(key, ".")
		if !found || node == "" || output == "" {
			return nil, fmt.Errorf("%s %q: the key is node.output, such as signup.email", flag, key)
		}
		if values[node] == nil {
			values[node] = map[string]any{}
		}
		if asString {
			values[node][output] = raw
			continue
		}
		values[node][output] = parseStepValue(raw)
	}
	return values, nil
}

// redactPair keeps a secret out of an error message.
func redactPair(pair string, secret bool) string {
	if secret {
		return "<value hidden>"
	}
	return pair
}

func parseStepValue(raw string) any {
	if !json.Valid([]byte(raw)) {
		return raw
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(raw)))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return raw
	}
	return value
}

// stepValueConflict names a node.output given both as a value and as a secret value.
func stepValueConflict(values, secrets map[string]map[string]any) string {
	for node, outputs := range secrets {
		for output := range outputs {
			if _, plain := values[node][output]; plain {
				return node + "." + output
			}
		}
	}
	return ""
}

func stringValues(values map[string]map[string]any) map[string]map[string]string {
	converted := make(map[string]map[string]string, len(values))
	for node, outputs := range values {
		converted[node] = make(map[string]string, len(outputs))
		for output, value := range outputs {
			converted[node][output], _ = value.(string)
		}
	}
	return converted
}
