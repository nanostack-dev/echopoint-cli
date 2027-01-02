package localflow

import (
	"bytes"
	"cmp"
	"encoding/json"
	"regexp"
	"slices"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	kindBrowser = string(spi.KindBrowser)
	kindModule  = string(spi.KindModule)
)

// step is a node of a definition. The name of one inside a loop or poll body is
// parent/child.
type step struct {
	name, kind string
	node       map[string]any
	// own are the ids of the nodes that the step can read.
	own []string
	// filled are the names that the loops and polls around the step give it.
	filled []string
}

// stepsOf lists the nodes of a definition, those of its loop and poll bodies
// included.
func stepsOf(definition []byte) ([]step, error) {
	decoded, err := decodeObject(definition)
	if err != nil {
		return nil, err
	}
	return appendSteps(nil, decoded, "", nil), nil
}

func appendSteps(steps []step, definition map[string]any, prefix string, filled []string) []step {
	nodes := objects(definition["nodes"])
	own := make([]string, 0, len(nodes))
	for _, node := range nodes {
		own = append(own, text(node["id"]))
	}
	for _, node := range nodes {
		current := step{
			name: prefix + text(node["id"]), kind: text(node["type"]), node: node, own: own, filled: filled,
		}
		steps = append(steps, current)
		if body, inside := current.body(); inside != nil {
			steps = appendSteps(steps, body, current.name+"/", slices.Concat(filled, inside))
		}
	}
	return steps
}

// body is what a loop or a poll repeats, with the names that it gives the steps there.
func (s step) body() (map[string]any, []string) {
	data := object(s.node["data"])
	switch s.kind {
	case string(spi.KindLoop):
		return object(data["body"]), []string{
			cmp.Or(text(data["item_var"]), "item"), cmp.Or(text(data["index_var"]), "index"),
		}
	case string(spi.KindPoll):
		return object(data["body"]), []string{"attempt"}
	default:
		return nil, nil
	}
}

func (s step) flowID() string { return text(object(s.node["data"])["flow_id"]) }

// localKinds are the steps that the engine runs on its own. A kind that is not
// here is refused: a new one can need something that only Echopoint gives.
var localKinds = []spi.Kind{
	spi.KindRequest, spi.KindDelay, spi.KindModule, spi.KindSetVariable, spi.KindLoop, spi.KindPoll, spi.KindAssert,
	spi.KindBranch, spi.KindSse, spi.KindInput, spi.KindOutput, spi.KindBrowser,
}

const storedRun = "needs a stored run in Echopoint: store the flow with 'echopoint flow create', then run it by its id"

// needsEchopoint says why the step cannot run here, or nothing.
func (s step) needsEchopoint() string {
	integration := object(object(s.node["data"])["integration"])
	switch {
	case s.kind == string(spi.KindBash):
		return "(bash) needs a stored run in Echopoint, on a self-hosted runner that allows bash"
	case text(integration["event"]) != "":
		return "(integration event) " + storedRun
	case len(integration) > 0 && s.kind == string(spi.KindRequest):
		return "(integration operation) " + storedRun
	case !slices.Contains(localKinds, spi.Kind(s.kind)):
		return "(" + s.kind + ") " + storedRun
	}
	if reference := s.launchReference(); reference != "" {
		return "reads " + reference + ", which " + storedRun
	}
	return ""
}

var launchReference = regexp.MustCompile(`\{\{\s*(webhook|inbox)\.[^{}]*\}\}`)

// launchReference finds {{webhook.url}} or {{inbox.address}}, which a launch
// fills, unless a step of the flow has that name.
func (s step) launchReference() string {
	var found string
	var search func(value any)
	search = func(value any) {
		switch typed := value.(type) {
		case string:
			for _, match := range launchReference.FindAllStringSubmatch(typed, -1) {
				if found == "" && !slices.Contains(s.own, match[1]) {
					found = match[0]
				}
			}
		case map[string]any:
			for _, item := range typed {
				search(item)
			}
		case []any:
			for _, item := range typed {
				search(item)
			}
		}
	}
	for key, item := range object(s.node["data"]) {
		// The steps in the body of a loop or a poll are looked at on their own.
		if key != "body" || (s.kind != string(spi.KindLoop) && s.kind != string(spi.KindPoll)) {
			search(item)
		}
	}
	search(s.node["assertions"])
	search(s.node["outputs"])
	return found
}

// HasBrowserStep tells whether one of the definitions has a browser step, also in
// a loop or poll body.
func HasBrowserStep(definitions ...json.RawMessage) bool {
	return hasStep(kindBrowser, definitions)
}

// HasRunTestsStep tells whether one of the definitions has a step that runs tests.
func HasRunTestsStep(definitions ...json.RawMessage) bool {
	return hasStep(string(spi.KindRunTests), definitions)
}

func hasStep(kind string, definitions []json.RawMessage) bool {
	return slices.ContainsFunc(definitions, func(definition json.RawMessage) bool {
		steps, err := stepsOf(definition)
		return err == nil && slices.ContainsFunc(steps, func(s step) bool { return s.kind == kind })
	})
}

// decodeObject keeps numbers as they are written.
func decodeObject(encoded []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var decoded map[string]any
	err := decoder.Decode(&decoded)
	return decoded, err
}

func object(value any) map[string]any {
	typed, _ := value.(map[string]any)
	return typed
}

func objects(value any) []map[string]any {
	items, _ := value.([]any)
	found := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if typed := object(item); typed != nil {
			found = append(found, typed)
		}
	}
	return found
}

func text(value any) string {
	typed, _ := value.(string)
	return typed
}
