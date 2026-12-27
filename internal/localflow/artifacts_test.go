package localflow_test

import (
	"encoding/base64"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"

	"echopoint-cli/internal/localflow"
)

func picture(step int, name, data string) map[string]any {
	return map[string]any{
		"step": float64(step), "name": name, "content_type": "image/jpeg",
		"data": base64.StdEncoding.EncodeToString([]byte(data)),
	}
}

func resultOf(nodes map[string]any) map[string]any {
	return map[string]any{"success": false, "execution_results": nodes}
}

func save(t *testing.T, dir, test string, result map[string]any) *localflow.Folder {
	t.Helper()
	folder, err := localflow.OpenFolder(dir, test)
	if err != nil {
		t.Fatal(err)
	}
	if err = folder.SaveResult(result); err != nil {
		t.Fatal(err)
	}
	if err = folder.Close(); err != nil {
		t.Fatal(err)
	}
	return folder
}

func filesBelow(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			relative, _ := filepath.Rel(dir, path)
			files = append(files, filepath.ToSlash(relative))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestAFolderHasTheResultThePicturesAndTheVideo(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	folder, err := localflow.OpenFolder(dir, "shop/open")
	if err != nil {
		t.Fatal(err)
	}
	for contentType, id := range map[string]string{"video/mp4": "page", "image/gif": "phone"} {
		video := node.BrowserVideoFile{ContentType: contentType, Size: 5, Content: strings.NewReader("video and more")}
		if err = folder.SaveBrowserVideo(t.Context(), id, video); err != nil {
			t.Fatal(err)
		}
	}
	if err = folder.SaveResult(resultOf(map[string]any{
		"page": map[string]any{
			"final_url":   "http://a",
			"screenshots": []any{picture(0, "open", "one"), picture(2, "failure", "two")},
		},
		"api": map[string]any{"node_type": "request"},
	})); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"shop/open/page-1-open.jpg", "shop/open/page-3-failure.jpg", "shop/open/page.mp4", "shop/open/phone.gif",
		"shop/open/result.json",
	}
	if got := filesBelow(t, dir); !slices.Equal(got, want) {
		t.Fatalf("files %v, want %v", got, want)
	}
	for name, content := range map[string]string{
		"page-1-open.jpg": "one", "page-3-failure.jpg": "two", "page.mp4": "video", "phone.gif": "video",
	} {
		got, readErr := os.ReadFile(filepath.Join(dir, "shop", "open", name))
		if readErr != nil || string(got) != content {
			t.Errorf("%s holds %q, %v", name, got, readErr)
		}
	}
	saved, err := os.ReadFile(filepath.Join(dir, "shop", "open", "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), `"data"`) || !strings.Contains(string(saved), `"final_url": "http://a"`) ||
		!strings.Contains(string(saved), `"failure"`) {
		t.Errorf("result.json = %s", saved)
	}
	paths := folder.Paths()
	if len(paths) != len(want) || !slices.Contains(paths, filepath.Join(dir, "shop", "open", "page-3-failure.jpg")) {
		t.Errorf("paths %v", paths)
	}
	if runtime.GOOS == "windows" {
		return
	}
	for path, mode := range map[string]fs.FileMode{
		"": 0o700, "shop": 0o700, "shop/open": 0o700, "shop/open/result.json": 0o600,
		"shop/open/page.mp4": 0o600, "shop/open/page-1-open.jpg": 0o600,
	} {
		info, statErr := os.Stat(filepath.Join(dir, path))
		if statErr != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v, want %v", path, info.Mode().Perm(), statErr, mode)
		}
	}
}

func TestNamesOfAFlowStayInTheFolder(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "out")
	folder, err := localflow.OpenFolder(dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	video := node.BrowserVideoFile{ContentType: "video/mp4", Size: 1, Content: strings.NewReader("v")}
	if err = folder.SaveBrowserVideo(t.Context(), "../../video", video); err != nil {
		t.Fatal(err)
	}
	if err = folder.SaveResult(resultOf(map[string]any{
		"../../node": map[string]any{"screenshots": []any{
			picture(0, "../../../up", "a"), picture(0, "..", "b"), picture(1, "a/b", "c"), picture(1, "a b", "d"),
			picture(2, strings.Repeat("long", 200), "e"), picture(3, "Écran", "f"),
		}},
	})); err != nil {
		t.Fatal(err)
	}

	files := filesBelow(t, parent)
	if len(files) != 8 {
		t.Errorf("%d files, want 8, one for each picture: %v", len(files), files)
	}
	for _, name := range files {
		if !strings.HasPrefix(name, "out/test/") || strings.Count(name, "/") != 2 {
			t.Errorf("%s is outside the folder of the test", name)
		}
	}
	for _, test := range []string{"../test", "/test", ""} {
		if _, err = localflow.OpenFolder(dir, test); err == nil {
			t.Errorf("the test %q has a folder", test)
		}
	}
}

func TestALinkDoesNotLeadOutOfTheFolder(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(dir, "test")); err != nil {
		t.Skip(err)
	}
	folder, err := localflow.OpenFolder(dir, "test")
	if err == nil {
		err = folder.SaveResult(resultOf(nil))
	}
	if err == nil || len(filesBelow(t, elsewhere)) != 0 {
		t.Errorf("err %v, files elsewhere %v", err, filesBelow(t, elsewhere))
	}
}

func TestTheFilesOfTheLastRunAreReplacedAndNoOthers(t *testing.T) {
	dir := t.TempDir()
	save(t, dir, "shop", resultOf(map[string]any{
		"page": map[string]any{"screenshots": []any{picture(4, "failure", "old")}},
	}))
	save(t, dir, "shop/open", resultOf(nil))
	if err := os.WriteFile(filepath.Join(dir, "shop", "notes.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}

	save(t, dir, "shop", resultOf(nil))

	want := []string{"shop/notes.txt", "shop/open/result.json", "shop/result.json"}
	if got := filesBelow(t, dir); !slices.Equal(got, want) {
		t.Errorf("files %v, want %v", got, want)
	}
}

// DIR can be a folder of the caller, such as the one with the flow files: a folder
// beside shop.flow.yaml can be called shop and hold pictures that no run made.
func TestPicturesThatNoRunMadeStay(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "shop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shop", "logo.jpg"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}

	save(t, dir, "shop", resultOf(nil))

	if got, want := filesBelow(t, dir), []string{"shop/logo.jpg", "shop/result.json"}; !slices.Equal(got, want) {
		t.Errorf("files %v, want %v", got, want)
	}
}

func TestWhatWasLeftOutIsNamedWithItsReason(t *testing.T) {
	got := localflow.LeftOut(resultOf(map[string]any{
		"b": map[string]any{
			"screenshots": []any{
				picture(0, "open", "x"),
				map[string]any{"step": float64(1), "name": "card", "omitted": "may_show_secret"},
			},
			"video": map[string]any{"omitted": "no_converter", "message": "Install ffmpeg."},
		},
		"a": map[string]any{"video": map[string]any{"omitted": "something_new"}},
		"c": map[string]any{"video": map[string]any{"content_type": "video/mp4"}},
	}))
	want := []string{
		`video of step "a": something_new`,
		`picture "card" of step "b": it can show a secret`,
		`video of step "b": Install ffmpeg.`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("left out %q, want %q", got, want)
	}
}
