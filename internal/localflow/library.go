package localflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl"
	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl/wire"
	"gopkg.in/yaml.v3"
)

// Test is a flow file that is ready for the engine.
type Test struct {
	// File is the path as the caller wrote it, Path the module path below the root.
	File, Path string
	Name       string
	// ID is the `id:` of the file, the id of the stored flow. It can be empty.
	ID         string
	Definition json.RawMessage
	// Functions are the flows that the file reaches through module steps, by flow id.
	Functions   flow.ReferencedFlowRegistry
	UsesBrowser bool
	// Warnings are those of the compiler, for the files that the test reaches.
	Warnings []string

	source sourceFile
}

// Library holds the compiled flow files below one root.
type Library struct {
	root        string
	compiled    map[string]wire.CreateFlowRequest
	diagnostics map[string][]flowdsl.Diagnostic
	sources     map[string]sourceFile
	// paths has the module paths of the files with an id, by that id.
	paths map[string][]string
	// unread are the files that are no YAML, so their ids are not known.
	unread []string
}

// OpenLibrary compiles every flow file below root. An error in one of them counts
// only for a test that reaches it, see Load.
func OpenLibrary(root string) (*Library, error) {
	out, err := flowdsl.CompileDir(root)
	if err != nil {
		return nil, err
	}
	library := &Library{
		root:        root,
		compiled:    make(map[string]wire.CreateFlowRequest, len(out.Flows)),
		diagnostics: map[string][]flowdsl.Diagnostic{},
		sources:     map[string]sourceFile{},
		paths:       map[string][]string{},
	}
	for _, compiled := range out.Flows {
		library.compiled[compiled.Path] = compiled.Request
	}
	for _, diagnostic := range out.Diagnostics {
		library.diagnostics[diagnostic.File] = append(library.diagnostics[diagnostic.File], diagnostic)
	}
	return library, library.readSources()
}

// readSources reads the ids, which a compiled flow does not carry.
func (l *Library) readSources() error {
	return filepath.WalkDir(l.root, func(file string, entry os.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir() && entry.Name() == ".git":
			return filepath.SkipDir
		case entry.IsDir() || !isFlowFile(entry.Name()):
			return nil
		}
		path, err := flowdsl.ModulePath(l.root, file)
		if err != nil {
			return err
		}
		source, err := readSource(file)
		if err != nil {
			return err
		}
		l.sources[path] = source
		if source.document == nil {
			l.unread = append(l.unread, file)
		}
		if id := normalID(source.id); id != "" {
			l.paths[id] = append(l.paths[id], path)
		}
		return nil
	})
}

// Load prepares one file. It fails when the file, or a function that it reaches,
// does not compile or cannot run without Echopoint, and names every reason. The
// Test of a failure has the warnings, which often tell the cause.
func (l *Library) Load(file string) (Test, error) {
	path, err := l.modulePath(file)
	if err != nil {
		return Test{}, err
	}
	source, found := l.sources[path]
	if !found {
		return Test{}, fmt.Errorf("%s is not among the flow files of the root %s", file, l.root)
	}
	source.file = file
	l.sources[path] = source
	test := Test{
		File: file, Path: path, ID: source.id, source: source,
		Functions: flow.ReferencedFlowRegistry{},
	}
	if request, compiled := l.compiled[path]; compiled {
		test.Name = request.Name
		if isFunction(request) {
			return Test{}, fmt.Errorf("%s is a function: run a test that calls it", file)
		}
	}
	reach := &reacher{library: l, test: &test, state: map[string]int{}}
	if test.Definition, err = reach.visit(path); err != nil {
		return Test{}, err
	}
	if twins := l.paths[normalID(test.ID)]; test.ID != "" && len(twins) > 1 {
		reach.problem("%s", l.sameID(test.ID, twins))
	}
	if len(reach.problems) > 0 {
		return test, errors.New(strings.Join(reach.problems, "\n"))
	}
	return test, nil
}

func isFunction(request wire.CreateFlowRequest) bool {
	return request.Role != nil && *request.Role == wire.FlowRoleFunction
}

func (l *Library) modulePath(file string) (string, error) {
	info, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a folder: repeat -f for each flow file", file)
	}
	if !isFlowFile(file) {
		return "", fmt.Errorf("%s is not a flow file (*.flow.yaml)", file)
	}
	path, err := flowdsl.ModulePath(l.root, file)
	if err != nil {
		return "", err
	}
	if !filepath.IsLocal(filepath.FromSlash(path)) {
		return "", fmt.Errorf("%s is outside the library root %s: set --root to a folder that holds both", file, l.root)
	}
	return path, nil
}

func (l *Library) sameID(id string, paths []string) string {
	return fmt.Sprintf("the flow id %s is in more than one file: %s", id, strings.Join(l.files(paths), ", "))
}

func (l *Library) files(paths []string) []string {
	files := make([]string, 0, len(paths))
	for _, path := range paths {
		files = append(files, l.sources[path].file)
	}
	return files
}

// The compiler asks for the id of a stored function. A run from disk only needs
// the file to have one.
const (
	needsStoredID = "create the module, then set id to its flow id"
	needsAnyID    = "add an id: line with any new UUID to that file"
)

const (
	visiting = 1
	visited  = 2
)

// reacher walks from the file of a test to the functions that it calls, and
// collects what stops the run.
type reacher struct {
	library  *Library
	test     *Test
	state    map[string]int
	stack    []string
	problems []string
}

func (r *reacher) problem(format string, args ...any) {
	if text := fmt.Sprintf(format, args...); !slices.Contains(r.problems, text) {
		r.problems = append(r.problems, text)
	}
}

// visit checks one file and everything below it, and returns its definition.
func (r *reacher) visit(path string) (json.RawMessage, error) {
	first := r.state[path] == 0
	r.state[path] = visiting
	r.stack = append(r.stack, path)
	defer func() {
		r.state[path] = visited
		r.stack = r.stack[:len(r.stack)-1]
	}()
	if first {
		for _, diagnostic := range r.library.diagnostics[path] {
			diagnostic.File = r.library.sources[path].file
			if diagnostic.Severity == flowdsl.Warning {
				r.test.Warnings = append(r.test.Warnings, diagnostic.String())
				continue
			}
			diagnostic.Message = strings.Replace(diagnostic.Message, needsStoredID, needsAnyID, 1)
			r.problem("%s", diagnostic)
		}
	}
	request, compiled := r.library.compiled[path]
	if !compiled {
		return nil, r.explain(path)
	}
	encoded, err := json.Marshal(request.FlowDefinition)
	if err != nil {
		return nil, err
	}
	steps, err := stepsOf(encoded)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", r.library.sources[path].file, err)
	}
	for _, step := range steps {
		if err = r.step(path, step); err != nil {
			return nil, err
		}
	}
	return encoded, nil
}

// explain adds what is wrong with the functions that a broken file calls by path:
// a caller often does not compile because its function does not.
func (r *reacher) explain(path string) error {
	for _, reference := range moduleReferences(r.library.sources[path].document) {
		called, err := flowdsl.ModulePath(r.library.root, filepath.Join(r.library.root, filepath.FromSlash(reference)))
		if _, found := r.library.sources[called]; err != nil || !found || r.state[called] != 0 {
			continue
		}
		if _, err = r.visit(called); err != nil {
			return err
		}
	}
	return nil
}

func (r *reacher) step(path string, step step) error {
	file := r.library.sources[path].file
	if reason := step.needsEchopoint(); reason != "" {
		r.problem("%s: step %q %s", file, step.name, reason)
	}
	switch step.kind {
	case kindBrowser:
		r.test.UsesBrowser = true
	case kindModule:
		return r.call(file, step)
	}
	return nil
}

// call follows a module step to the file of its function. The engine looks a
// function up by the id as the caller writes it, so that is the key.
func (r *reacher) call(file string, step step) error {
	id := step.flowID()
	paths := r.library.paths[normalID(id)]
	switch {
	case len(paths) == 0:
		r.problem("%s: step %q calls the flow %s, and no file below %s has this id: set --root to the folder "+
			"that holds the functions%s", file, step.name, id, r.library.root, r.library.unreadHint())
		return nil
	case len(paths) > 1:
		r.problem("%s: step %q: %s", file, step.name, r.library.sameID(id, paths))
		return nil
	case r.state[paths[0]] == visiting:
		from := slices.Index(r.stack, paths[0])
		cycle := append(slices.Clone(r.stack[from:]), paths[0])
		r.problem("%s: step %q: the function calls itself: %s",
			file, step.name, strings.Join(r.library.files(cycle), " -> "))
		return nil
	}
	if request, compiled := r.library.compiled[paths[0]]; compiled && !isFunction(request) {
		r.problem("%s: step %q calls %s, and a step calls only a function: add 'role: function' to that file",
			file, step.name, r.library.sources[paths[0]].file)
		return nil
	}
	if _, known := r.test.Functions[id]; known {
		return nil
	}
	definition, err := r.visit(paths[0])
	if err != nil {
		return err
	}
	r.test.Functions[id] = flow.ReferencedFlow{FlowDefinition: definition}
	return nil
}

func (l *Library) unreadHint() string {
	if len(l.unread) == 0 {
		return ""
	}
	return " (not read, because they are no YAML: " + strings.Join(l.unread, ", ") + ")"
}

var unknownValue = regexp.MustCompile(`references unknown initial variable '([^']+)'`)

// CheckValues fails when the file itself reads a value that given does not name.
// The engine finds only the first one, so it is asked until none is left.
func (t *Test) CheckValues(given []string) error {
	allowed := slices.Clone(given)
	var missing []string
	for {
		_, err := t.parse(allowed)
		if err == nil {
			break
		}
		found := unknownValue.FindStringSubmatch(err.Error())
		if found == nil || slices.Contains(missing, found[1]) {
			return fmt.Errorf("%s: %w", t.File, err)
		}
		missing = append(missing, found[1])
		allowed = append(allowed, found[1])
	}
	if len(missing) == 0 {
		return nil
	}
	quoted := make([]string, 0, len(missing))
	for _, name := range missing {
		quoted = append(quoted, fmt.Sprintf("%q", name))
	}
	return fmt.Errorf("%s needs a value for %s: use --value, --values-file, --secret-env or --secrets-file",
		t.File, strings.Join(quoted, ", "))
}

// Flow is the definition as the engine takes it, for a run with these values.
func (t *Test) Flow(given []string) (*flow.Flow, error) { return t.parse(given) }

func (t *Test) parse(given []string) (*flow.Flow, error) {
	return flow.ParseFromJSONWithOptions(t.Definition, flow.ParseOptions{
		AllowedInitialInputKeys: given, AllowInputNodes: true, AllowOutputNodes: true,
	})
}

// RecordVideos asks for a video of each browser step at the top of the file that
// says nothing about one.
func (t *Test) RecordVideos() error {
	definition, err := recordVideos(
		t.Definition,
		func(id string, _ map[string]any) bool { return t.source.setsVideo(id) },
	)
	if err == nil {
		t.Definition = definition
	}
	return err
}

// RecordVideos does that for a stored flow, where a step that wants no video looks
// like one that says nothing.
func RecordVideos(definition json.RawMessage) (json.RawMessage, error) {
	return recordVideos(definition, func(_ string, data map[string]any) bool { return data["video"] != nil })
}

// recordVideos leaves the steps alone that decided. A run with a secret has no video
// without with_secrets.
func recordVideos(encoded json.RawMessage, decided func(id string, data map[string]any) bool) (json.RawMessage, error) {
	definition, err := decodeObject(encoded)
	if err != nil {
		return nil, err
	}
	for _, node := range objects(definition["nodes"]) {
		data := object(node["data"])
		if text(node["type"]) != kindBrowser || data == nil || decided(text(node["id"]), data) {
			continue
		}
		data["video"] = map[string]any{"with_secrets": true}
	}
	return json.Marshal(definition)
}

// sourceFile is what the compiler drops from a flow file.
type sourceFile struct {
	file     string
	id       string
	document *yaml.Node
}

func readSource(file string) (sourceFile, error) {
	source := sourceFile{file: file}
	content, err := os.ReadFile(file)
	if err != nil {
		return source, err
	}
	var parsed yaml.Node
	// The compiler reports what is wrong with the YAML.
	if yaml.Unmarshal(content, &parsed) == nil && len(parsed.Content) == 1 {
		source.document = parsed.Content[0]
		if id := child(source.document, "id"); id != nil {
			source.id = strings.TrimSpace(id.Value)
		}
	}
	return source, nil
}

// setsVideo tells whether the browser step has the key video, also with false,
// which a compiled flow no longer shows.
func (s sourceFile) setsVideo(stepID string) bool {
	step := child(child(s.document, "nodes"), stepID)
	if list := child(s.document, "steps"); list != nil {
		for _, item := range list.Content {
			if id := child(item, "id"); id != nil && strings.TrimSpace(id.Value) == stepID {
				step = item
			}
		}
	}
	return child(child(step, kindBrowser), "video") != nil
}

// moduleReferences lists the text of each key module, wherever it is.
func moduleReferences(node *yaml.Node) []string {
	if node == nil {
		return nil
	}
	var found []string
	if reference := child(node, kindModule); reference != nil && reference.Kind == yaml.ScalarNode {
		found = append(found, strings.TrimSpace(reference.Value))
	}
	for _, item := range node.Content {
		found = append(found, moduleReferences(item)...)
	}
	return found
}

func child(node *yaml.Node, key string) *yaml.Node {
	if node != nil && node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func isFlowFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".flow.yaml") || strings.HasSuffix(lower, ".flow.yml")
}

// normalID writes a flow id in one way, or returns "" for text that is none.
func normalID(id string) string {
	parsed, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return ""
	}
	return parsed.String()
}
