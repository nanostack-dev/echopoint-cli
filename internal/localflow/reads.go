package localflow

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Reads tells whether the file, or a function that it reaches, reads the value. In
// doubt it says yes: a no stops a run or warns about it.
func (t *Test) Reads(name string) bool {
	return readsValue(t.Definition, name) || slices.ContainsFunc(slices.Collect(maps.Keys(t.Functions)),
		func(id string) bool { return readsValue(t.Functions[id].FlowDefinition, name) })
}

func readsValue(definition json.RawMessage, name string) bool {
	steps, err := stepsOf(definition)
	return err != nil || slices.ContainsFunc(steps, func(s step) bool { return s.reads(name) })
}

func (s step) reads(name string) bool {
	data := object(s.node["data"])
	switch s.kind {
	case string(spi.KindInput):
		// The input of a function has the names themselves.
		if _, declared := object(data["properties"])[name]; declared {
			return true
		}
	case string(spi.KindAssert):
		// Without a target it checks the values of the run, by path.
		if text(data["target"]) == "" && slices.ContainsFunc(textsIn(s.node), func(found string) bool {
			return strings.Contains(found, name)
		}) {
			return true
		}
	}
	return refersTo(s.node, name)
}

var reference = regexp.MustCompile(`\{\{\s*([^{}]+?)\s*\}\}`)

// refersTo finds {{name}}, and {{name.path}} into it, in any text of the value.
func refersTo(value any, name string) bool {
	return slices.ContainsFunc(textsIn(value), func(found string) bool {
		return slices.ContainsFunc(reference.FindAllStringSubmatch(found, -1), func(match []string) bool {
			return match[1] == name || strings.HasPrefix(match[1], name+".")
		})
	})
}

func textsIn(value any) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case map[string]any:
		var found []string
		for _, item := range typed {
			found = append(found, textsIn(item)...)
		}
		return found
	case []any:
		var found []string
		for _, item := range typed {
			found = append(found, textsIn(item)...)
		}
		return found
	default:
		return nil
	}
}

// StillRemote names what keeps a claimed Job on the environment although values
// replaces a name: another value with the same address in it, and a module step that
// gives its function a value of its own. Ask it before the Job has the new values.
func StillRemote(job jobrunner.Job, values Values, environment string) []string {
	var found []string
	for _, name := range values.Names() {
		found = append(found, sameAddress(job, values, name, environment)...)
		found = append(found, boundElsewhere("the flow", job.FlowDefinition, name)...)
		for _, id := range slices.Sorted(maps.Keys(job.ReferencedFlows)) {
			found = append(found, boundElsewhere("the function "+id, job.ReferencedFlows[id].FlowDefinition, name)...)
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// inputs are the values that one flow of a Job gets.
type inputs struct {
	values  map[string]any
	secrets []string
}

func inputsOf(job jobrunner.Job) []inputs {
	all := []inputs{{job.Inputs, job.SecretInputKeys}}
	for _, function := range job.ReferencedFlows {
		all = append(all, inputs{function.InputOverrides, function.SecretInputKeys})
	}
	return all
}

func sameAddress(job jobrunner.Job, values Values, name, environment string) []string {
	if environment == "" {
		environment = "Echopoint"
	}
	var found []string
	for _, replaced := range inputsOf(job) {
		address := strings.TrimRight(text(replaced.values[name]), "/")
		if !isAddress(address) || values.Inputs[name] == replaced.values[name] {
			continue
		}
		for _, others := range inputsOf(job) {
			for other, value := range others.values {
				_, given := values.Inputs[other]
				if !given && !slices.Contains(others.secrets, other) && startsWithAddress(text(value), address) {
					found = append(
						found,
						fmt.Sprintf("%s still has the address that %s has in %s", other, name, environment),
					)
				}
			}
		}
	}
	return found
}

const shortestAddress = 8

func isAddress(value string) bool {
	return len(value) >= shortestAddress &&
		(strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://"))
}

func startsWithAddress(value, address string) bool {
	rest, found := strings.CutPrefix(value, address)
	return found && (rest == "" || strings.ContainsRune("/?#:", rune(rest[0])))
}

func boundElsewhere(owner string, definition json.RawMessage, name string) []string {
	steps, err := stepsOf(definition)
	if err != nil {
		return nil
	}
	var found []string
	for _, s := range steps {
		binding, bound := object(object(s.node["data"])["input_bindings"])[name]
		if s.kind == kindModule && bound && !refersTo(binding, name) {
			found = append(found, fmt.Sprintf(
				"step %q of %s gives its function another %s, so the value of this computer does not get there",
				s.name, owner, name))
		}
	}
	return found
}
