package localflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	localFolder = ".echopoint"
	localValues = "values"
	gitTimeout  = 10 * time.Second
)

// localFile holds plain values of one developer for the flows of a repository.
var localFile = filepath.Join(localFolder, "local.yaml")

// localLevel reads the local file. One that came with the repository is refused: its
// author would choose the address that gets the secrets of the environment. Outside a
// repository nobody can tell where it came from, so it stays out with a warning.
func localLevel(sources ValueSources) (level, string, error) {
	folder, inRepository, err := findLocalFile(sources.Folder)
	if err != nil || folder == "" {
		return level{}, "", err
	}
	file := filepath.Join(folder, localFile)
	shown := file
	if short, relErr := filepath.Rel(sources.Folder, file); relErr == nil {
		shown = short
	}
	if !inRepository {
		return level{}, shown + " is not read, because this folder is in no git repository: give its values with --values-file", nil
	}
	if err = checkOwnFile(folder, shown); err != nil {
		return nil, "", err
	}
	plain, err := readLocalFile(file, shown)
	if err != nil {
		return nil, "", err
	}
	values := level{}
	return values, "", values.addAll(plain, given{source: shown})
}

// findLocalFile returns the folder that holds the local file. It looks in folder and
// above it, up to the root of its git repository, and outside a repository in folder
// only. The nearest file is the only one.
func findLocalFile(folder string) (string, bool, error) {
	if folder == "" {
		return "", false, nil
	}
	root, inRepository := repositoryRoot(folder)
	for {
		_, err := os.Lstat(filepath.Join(folder, localFile))
		if err == nil {
			return folder, inRepository, nil
		}
		if errors.Is(err, fs.ErrPermission) {
			return "", false, err
		}
		if folder == root {
			return "", false, nil
		}
		folder = filepath.Dir(folder)
	}
}

// repositoryRoot is the nearest folder with .git, which is a file in a worktree, or
// folder itself outside a repository.
func repositoryRoot(folder string) (string, bool) {
	for candidate := folder; ; candidate = filepath.Dir(candidate) {
		if _, err := os.Stat(filepath.Join(candidate, ".git")); err == nil {
			return candidate, true
		}
		if candidate == filepath.Dir(candidate) {
			return folder, false
		}
	}
}

// checkOwnFile refuses a local file that is not only on this computer.
func checkOwnFile(folder, shown string) error {
	const repair = "Put " + localFolder + "/local.yaml in .gitignore, or move the values to a file of --values-file. " +
		"Nothing ran"
	for _, path := range []string{localFolder, localFile} {
		info, err := os.Lstat(filepath.Join(folder, path))
		if err != nil {
			return fmt.Errorf("%s cannot be checked: %w", shown, withoutPath(err))
		}
		if info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return fmt.Errorf("%s is for this computer only, and it is a symbolic link or in a folder that is one: "+
				"replace the link with a file of your own. %s", shown, repair)
		}
	}
	tracked, err := trackedByGit(folder)
	if err != nil {
		return fmt.Errorf("%s is for this computer only, and git cannot tell whether it came with the "+
			"repository: %w. %s", shown, err, repair)
	}
	if tracked != "" {
		return fmt.Errorf(
			"%s is for this computer only, and git tracks it: whoever commits it chooses where your runs "+
				"send the secrets of the environment. Take it out with: git rm --cached %s. %s",
			shown,
			filepath.Join(filepath.Dir(filepath.Dir(shown)), tracked),
			repair,
		)
	}
	return nil
}

// trackedByGit returns the path by which git tracks the local file of folder, or its
// folder, which is a link or a submodule then. A disk can ignore the case of letters,
// so the path in git can have another one.
func trackedByGit(folder string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	git := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "ls-files", "-z", "--", ":(icase)"+localFolder)
	git.Dir = folder
	// A git hook has variables that name another repository, or change how a path is read.
	git.Env = slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return strings.HasPrefix(variable, "GIT_") && !strings.HasPrefix(variable, "GIT_CONFIG")
	})
	var said bytes.Buffer
	git.Stderr = &said
	listed, err := git.Output()
	if err != nil {
		if line, _, _ := strings.Cut(strings.TrimSpace(said.String()), "\n"); line != "" {
			return "", errors.New(line)
		}
		return "", err
	}
	for path := range strings.SplitSeq(string(listed), "\x00") {
		if strings.EqualFold(path, localFolder) || strings.EqualFold(path, filepath.ToSlash(localFile)) {
			return filepath.FromSlash(path), nil
		}
	}
	return "", nil
}

func readLocalFile(file, shown string) (map[string]any, error) {
	content, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", shown, withoutPath(err))
	}
	body, err := parseBody(content, shown)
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
