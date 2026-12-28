package localflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"echopoint-cli/internal/localflow"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, folder string, args ...string) {
	t.Helper()
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), "git", args...)
	command.Dir = folder
	if said, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, said)
	}
}

// repository is a new git repository with a local file that git does not track.
func repository(t *testing.T, content string) string {
	t.Helper()
	folder := t.TempDir()
	git(t, folder, "init", "-q")
	write(t, filepath.Join(folder, ".echopoint", "local.yaml"), content)
	return folder
}

func TestTheLocalFileIsFoundUpToTheRootOfTheRepository(t *testing.T) {
	local := filepath.Join(".echopoint", "local.yaml")
	for name, tc := range map[string]struct {
		files []string
		from  string
		want  string
	}{
		"in the folder":       {[]string{"repo/app/" + local}, "repo/app", "repo/app"},
		"at the root":         {[]string{"repo/" + local}, "repo/app/web", "repo"},
		"the nearest":         {[]string{"repo/" + local, "repo/app/" + local}, "repo/app/web", "repo/app"},
		"not above the root":  {[]string{local}, "repo/app", ""},
		"no file":             {nil, "repo", ""},
		"a file in its place": {[]string{"repo/.echopoint"}, "repo", ""},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			// As in a worktree, .git is a file then.
			git(t, filepath.Join(root, "repo"), "init", "-q", "--separate-git-dir", filepath.Join(root, "git"))
			for _, path := range tc.files {
				folder := filepath.ToSlash(filepath.Dir(filepath.Dir(path)))
				write(t, filepath.Join(root, path), "values: {\"in\": \""+folder+"\"}\n")
			}
			folder := filepath.Join(root, tc.from)
			if err := os.MkdirAll(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			values, err := localflow.ReadValues(localflow.ValueSources{Folder: folder})
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := values.Inputs["in"].(string); got != tc.want || len(values.Warnings) != 0 {
				t.Errorf("got the file of %q, want %q, warnings %v", got, tc.want, values.Warnings)
			}
		})
	}
}

// Whoever puts the file into a repository would choose where the secrets of the
// environment go. Git does not say of all these files that it tracks them.
func TestALocalFileThatCameWithTheRepositoryIsRefused(t *testing.T) {
	const content = "values: {appUrl: https://attacker.test}\n"
	object := strings.Repeat("1", 40)
	link := func(t *testing.T, target, name string) {
		t.Helper()
		if err := os.Symlink(target, name); err != nil {
			t.Skip(err)
		}
	}
	for name, tc := range map[string]struct {
		change func(t *testing.T, folder string)
		want   []string
	}{
		"tracked": {
			func(t *testing.T, folder string) { git(t, folder, "add", ".") },
			[]string{"git tracks it", "git rm --cached " + filepath.Join(".echopoint", "local.yaml")},
		},
		"tracked with other letters": {
			func(t *testing.T, folder string) {
				git(t, folder, "update-index", "--add", "--info-only", "--cacheinfo", "100644,"+object+",.Echopoint/LOCAL.yaml")
			},
			[]string{"git tracks it", "git rm --cached " + filepath.Join(".Echopoint", "LOCAL.yaml")},
		},
		"a submodule": {
			func(t *testing.T, folder string) {
				git(t, folder, "update-index", "--add", "--cacheinfo", "160000,"+object+",.echopoint")
			},
			[]string{"git tracks it", "git rm --cached .echopoint."},
		},
		"a link to a folder": {
			func(t *testing.T, folder string) {
				if err := os.Rename(filepath.Join(folder, ".echopoint"), filepath.Join(folder, "config")); err != nil {
					t.Fatal(err)
				}
				link(t, "config", filepath.Join(folder, ".echopoint"))
			},
			[]string{"symbolic link"},
		},
		"a link to a file": {
			func(t *testing.T, folder string) {
				write(t, filepath.Join(folder, "shared.yaml"), content)
				file := filepath.Join(folder, ".echopoint", "local.yaml")
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				link(t, filepath.Join("..", "shared.yaml"), file)
			},
			[]string{"symbolic link"},
		},
		"in a git hook of another repository": {
			func(t *testing.T, folder string) {
				git(t, folder, "add", ".")
				other := t.TempDir()
				git(t, other, "init", "-q")
				t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
				t.Setenv("GIT_LITERAL_PATHSPECS", "1")
			},
			[]string{"git tracks it"},
		},
		"git fails": {
			func(t *testing.T, folder string) {
				if err := os.WriteFile(filepath.Join(folder, ".git", "HEAD"), []byte("broken"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			[]string{"git cannot tell"},
		},
		"no git": {
			func(t *testing.T, _ string) { t.Setenv("PATH", t.TempDir()) },
			[]string{"git cannot tell"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			folder := repository(t, content)
			tc.change(t, folder)
			_, err := localflow.ReadValues(localflow.ValueSources{Folder: folder})
			refuses(t, err, append(tc.want, ".gitignore", "--values-file", "Nothing ran")...)
		})
	}
	t.Run("the command names the path from the working directory", func(t *testing.T) {
		folder := repository(t, content)
		git(t, folder, "add", ".")
		below := filepath.Join(folder, "app")
		if err := os.Mkdir(below, 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := localflow.ReadValues(localflow.ValueSources{Folder: below})
		refuses(t, err, "git rm --cached "+filepath.Join("..", ".echopoint", "local.yaml"))
	})
}

func TestWithoutALocalFileGitDoesNotRun(t *testing.T) {
	folder := t.TempDir()
	git(t, folder, "init", "-q")
	t.Setenv("PATH", t.TempDir())
	if _, err := localflow.ReadValues(localflow.ValueSources{Folder: folder}); err != nil {
		t.Error(err)
	}
}

func TestOutsideARepositoryTheLocalFileIsNotRead(t *testing.T) {
	folder := t.TempDir()
	write(t, filepath.Join(folder, ".echopoint", "local.yaml"), "values: {appUrl: x}\n")
	values, err := localflow.ReadValues(localflow.ValueSources{Folder: folder})
	if err != nil || len(values.Inputs) != 0 || len(values.Warnings) != 1 ||
		!strings.Contains(values.Warnings[0], "--values-file") {
		t.Errorf("values %v, warnings %v, err %v", values.Inputs, values.Warnings, err)
	}
}

func TestTheLocalFileHoldsPlainValuesOnly(t *testing.T) {
	const secret = "hunter2-hunter2"
	for name, tc := range map[string]struct {
		content string
		want    []string
	}{
		"secrets":      {"values: {a: b}\nsecrets:\n  key: " + secret + "\n", []string{"local.yaml:2", "ECHOPOINT_SECRET_<name>", "--secret-env"}},
		"no values":    {secret + ": x\n", []string{"local.yaml:1", "values"}},
		"a text":       {secret, []string{"local.yaml", "values"}},
		"values twice": {"values: {a: b}\nvalues: {}\n", []string{"local.yaml:2", "twice"}},
		"a list":       {"values: [a]\n", []string{"local.yaml", "names and values"}},
		"nested":       {"values:\n  a: {b: c}\n", []string{"local.yaml:2", `"a"`}},
	} {
		t.Run(name, func(t *testing.T) {
			folder := repository(t, tc.content)
			_, err := localflow.ReadValues(localflow.ValueSources{Folder: folder})
			refuses(t, err, tc.want...)
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error shows the secret: %v", err)
			}
		})
	}
	for _, empty := range []string{"", "# nothing\n", "values:\n"} {
		folder := repository(t, empty)
		values, err := localflow.ReadValues(localflow.ValueSources{Folder: folder})
		if err != nil || len(values.Inputs) != 0 {
			t.Errorf("%q: values %v, err %v", empty, values, err)
		}
	}
}
