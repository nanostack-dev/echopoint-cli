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

// Reads tells whether the file, or a function that it reaches, reads the one value of
// this name, by the rule that Echopoint has for a stored flow (RunScope.Reads there):
// {{name}} as a whole, a property of an input step, or a key that an assert without a
// target checks. {{input.appUrl}} is the output of the step input, so it reads neither
// input.appUrl nor input.
func (t *Test) Reads(name string) bool {
	return readsValue(t.Definition, name) || slices.ContainsFunc(slices.Collect(maps.Keys(t.Functions)),
		func(id string) bool { return readsValue(t.Functions[id].FlowDefinition, name) })
}

func readsValue(definition json.RawMessage, name string) bool {
	steps, err := stepsOf(definition)
	return err != nil || slices.ContainsFunc(steps, func(s step) bool { return s.reads(name) })
}

func (s step) reads(name string) bool {
	if strings.Contains(name, ".") {
		return false
	}
	if s.declares(name) || s.checks(name) {
		return true
	}
	if slices.Contains(s.filled, name) {
		return false
	}
	node := s.node
	if body, _ := s.body(); body != nil {
		// The steps in the body of a loop or a poll are looked at on their own.
		data := maps.Clone(object(node["data"]))
		delete(data, "body")
		node = maps.Clone(node)
		node["data"] = data
	}
	return refersTo(node, name)
}

// declares tells whether an input step has the property.
func (s step) declares(name string) bool {
	_, declared := object(object(s.node["data"])["properties"])[name]
	return s.kind == string(spi.KindInput) && declared
}

// checks tells whether an assert without a target, which checks the values of the run,
// takes the name by path or as a header.
func (s step) checks(name string) bool {
	target := object(s.node["data"])["target"]
	written, isText := target.(string)
	if s.kind != string(spi.KindAssert) || target != nil && (!isText || strings.TrimSpace(written) != "") {
		return false
	}
	return slices.ContainsFunc(slices.Concat(textsIn(s.node["assertions"]), textsIn(s.node["outputs"])),
		func(found string) bool { return found == name || rootKey(found) == name })
}

var pathRoot = regexp.MustCompile(`^\s*\$(?:\.([^\[\]*?(), \t\r\n]+)|\[(?:'([^']*)'|"([^"]*)")\])`)

// rootKey is the first key of a JSON path. $.account.id gives account.id, because no
// single value of a run has the name account and an id.
func rootKey(path string) string {
	found := pathRoot.FindStringSubmatch(path)
	if found == nil {
		return ""
	}
	return strings.TrimRight(found[1]+found[2]+found[3], ".")
}

var reference = regexp.MustCompile(`\{\{\s*([^{}]+?)\s*\}\}`)

// refersTo finds {{name}} in any text of the value.
func refersTo(value any, name string) bool {
	return slices.ContainsFunc(textsIn(value), func(found string) bool {
		return slices.ContainsFunc(reference.FindAllStringSubmatch(found, -1), func(match []string) bool {
			return match[1] == name
		})
	})
}

// UnreadHint says what to replace in place of a name with a dot, or nothing.
func UnreadHint(names []string) string {
	for _, name := range names {
		if dot := strings.LastIndex(name, "."); dot >= 0 && dot < len(name)-1 {
			return fmt.Sprintf(". A name with a dot is the output of a step or a part of a value: "+
				"replace %q instead of %q", name[dot+1:], name)
		}
	}
	return ""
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

// passesInputOn tells whether the binding reads the name from an input step, which has
// the value of the run. When a caller gives the function another one, the step that
// calls it has the warning.
func passesInputOn(steps []step, binding any, name string) bool {
	return slices.ContainsFunc(steps, func(s step) bool {
		return s.declares(name) && refersTo(binding, text(s.node["id"])+"."+name)
	})
}

func boundElsewhere(owner string, definition json.RawMessage, name string) []string {
	steps, err := stepsOf(definition)
	if err != nil {
		return nil
	}
	var found []string
	for _, s := range steps {
		binding, bound := object(object(s.node["data"])["input_bindings"])[name]
		if s.kind == kindModule && bound && !refersTo(binding, name) && !passesInputOn(steps, binding, name) {
			found = append(found, fmt.Sprintf(
				"step %q of %s gives its function another %s, so the value of this computer does not get there",
				s.name, owner, name))
		}
	}
	return found
}
