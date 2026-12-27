package localflow

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// localFile holds plain values of one developer for the flows of a repository.
var localFile = filepath.Join(".echopoint", "local.yaml")

const localValues = "values"

func localLevel(sources ValueSources) (level, error) {
	values := level{}
	file, err := findLocalFile(sources.Folder)
	if err != nil || file == "" {
		return values, err
	}
	shown := file
	if short, relErr := filepath.Rel(sources.Folder, file); relErr == nil {
		shown = short
	}
	plain, err := readLocalFile(file, shown)
	if err != nil {
		return nil, err
	}
	return values, values.addAll(plain, false, shown)
}

// findLocalFile looks in folder and above it, up to the root of its git repository.
// Outside a repository it looks in folder only. The nearest file is the only one.
func findLocalFile(folder string) (string, error) {
	if folder == "" {
		return "", nil
	}
	root := repositoryRoot(folder)
	for {
		file := filepath.Join(folder, localFile)
		_, err := os.Stat(file)
		if err == nil {
			return file, nil
		}
		if errors.Is(err, fs.ErrPermission) {
			return "", err
		}
		if folder == root {
			return "", nil
		}
		folder = filepath.Dir(folder)
	}
}

// repositoryRoot is the nearest folder with .git, which is a file in a worktree, or
// folder itself outside a repository.
func repositoryRoot(folder string) string {
	for candidate := folder; ; candidate = filepath.Dir(candidate) {
		if _, err := os.Stat(filepath.Join(candidate, ".git")); err == nil {
			return candidate
		}
		if candidate == filepath.Dir(candidate) {
			return folder
		}
	}
}

func readLocalFile(file, shown string) (map[string]any, error) {
	body, err := readBody(file)
	if err != nil || body == nil {
		return nil, err
	}
	if body.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a map with the key %s", shown, localValues)
	}
	var values *yaml.Node
	for i := 0; i+1 < len(body.Content); i += 2 {
		key, value := body.Content[i], body.Content[i+1]
		switch {
		case key.Value != localValues:
			// The key can be a secret that somebody pasted, so only its line is named.
			return nil, fmt.Errorf(
				"%s:%d: only the key %s is known here, with plain values below it; give a secret with "+
					"%s<name> or --secret-env",
				shown,
				key.Line,
				localValues,
				secretPrefix,
			)
		case values != nil:
			return nil, fmt.Errorf("%s:%d: %q is there twice", shown, key.Line, localValues)
		case value.ShortTag() != nullTag:
			values = value
		}
	}
	return readPairs(shown, values, plainValue)
}
