package localflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
)

const (
	folderMode  = 0o700
	fileMode    = 0o600
	resultFile  = "result.json"
	pictureType = ".jpg"
	videoType   = ".mp4"
	gifType     = ".gif"
	// longestName keeps a file name below the limit of every file system.
	longestName = 80
)

// Folder keeps the files of one test below the folder of all artifacts. It is a
// node.BrowserVideos and a node.BrowserDownloads. Every write goes through an os.Root, so neither a name of
// the flow nor a link leads out of it.
type Folder struct {
	shown string // the path to print
	root  *os.Root

	mu        sync.Mutex
	saved     []string
	downloads []*download
}

// OpenFolder makes DIR/<test> and removes the result, the pictures, the videos and
// the downloads that an earlier run of the test left there. DIR belongs to the caller.
func OpenFolder(dir, test string) (*Folder, error) {
	local := filepath.FromSlash(test)
	if !filepath.IsLocal(local) || filepath.Clean(local) == "." {
		return nil, fmt.Errorf("the test %q has no folder below %s", test, dir)
	}
	if err := os.MkdirAll(dir, folderMode); err != nil {
		return nil, err
	}
	all, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer all.Close()
	if err = all.MkdirAll(local, folderMode); err != nil {
		return nil, err
	}
	root, err := all.OpenRoot(local)
	if err != nil {
		return nil, err
	}
	folder := &Folder{shown: filepath.Join(dir, local), root: root}
	if err = folder.clear(); err != nil {
		return nil, errors.Join(err, root.Close())
	}
	return folder, nil
}

// clear removes the downloads that an earlier run listed. Without the result of an
// earlier run it leaves the pictures: then they are not from a run.
func (f *Folder) clear() error {
	if err := f.clearDownloads(); err != nil {
		return err
	}
	if _, err := f.root.Lstat(resultFile); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	entries, err := fs.ReadDir(f.root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		ours := name == resultFile || slices.Contains([]string{pictureType, videoType, gifType}, path.Ext(name))
		if entry.IsDir() || !ours {
			continue
		}
		if err = f.root.Remove(name); err != nil {
			return err
		}
	}
	return nil
}

// Path is the folder as the user named it.
func (f *Folder) Path() string { return f.shown }

// Close releases the folder. The files stay.
func (f *Folder) Close() error { return f.root.Close() }

// Paths lists the files that this run saved.
func (f *Folder) Paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(slices.Values(f.saved))
}

// SaveBrowserVideo keeps the video of a step.
func (f *Folder) SaveBrowserVideo(_ context.Context, nodeID string, video node.BrowserVideoFile) error {
	extension := videoType
	if video.ContentType == "image/gif" {
		extension = gifType
	}
	return f.write(fileName(nodeID), extension, io.NewSectionReader(video.Content, 0, video.Size))
}

// SaveResult names the downloads, and writes the pictures of the browser steps and
// result.json, which has the masked result of the engine without the bytes of the
// pictures.
func (f *Folder) SaveResult(result map[string]any) error {
	failed := f.nameDownloads(result)
	for _, nodeID := range slices.Sorted(maps.Keys(object(result["execution_results"]))) {
		for _, picture := range picturesOf(result, nodeID) {
			encoded := text(picture["data"])
			delete(picture, "data")
			if encoded == "" {
				continue
			}
			name := fileName(nodeID) + "-" + stepNumber(picture) + "-" + fileName(text(picture["name"]))
			failed = errors.Join(failed, f.write(name, pictureType,
				base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded))))
		}
	}
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return errors.Join(failed, err)
	}
	return errors.Join(failed, f.write(strings.TrimSuffix(resultFile, ".json"), ".json",
		strings.NewReader(string(encoded)+"\n")))
}

// taken tells whether a file of this run has the name. A disk can take two names for
// one, such as "ß" for "SS", so it has the last word.
func (f *Folder) taken(name string) bool {
	there, err := f.root.Lstat(name)
	return slices.ContainsFunc(f.saved, func(shown string) bool {
		saved := filepath.Base(shown)
		if strings.EqualFold(saved, name) {
			return true
		}
		if err != nil {
			return false
		}
		other, otherErr := f.root.Lstat(saved)
		return otherErr == nil && os.SameFile(there, other)
	})
}

// write saves one file under a name that no other file of this run has.
func (f *Folder) write(name, extension string, content io.Reader) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	free := name + extension
	for n := 2; f.taken(free); n++ {
		free = fmt.Sprintf("%s-%d%s", name, n, extension)
	}
	file, err := f.root.OpenFile(free, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fileMode)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, content)
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, f.root.Remove(free))
	}
	f.saved = append(f.saved, filepath.Join(f.shown, free))
	return nil
}

var unsafeInName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// fileName turns a name of the flow into a part of a file name.
func fileName(name string) string {
	safe := unsafeInName.ReplaceAllString(name, "_")
	return safe[:min(len(safe), longestName)]
}

// stepNumber counts from 1, as the messages of a browser step do. The entry is a
// picture or a download.
func stepNumber(entry map[string]any) string {
	switch step := entry["step"].(type) {
	case float64:
		return fmt.Sprint(int(step) + 1)
	case json.Number:
		index, _ := step.Int64()
		return fmt.Sprint(index + 1)
	default:
		return "0"
	}
}

func picturesOf(result map[string]any, nodeID string) []map[string]any {
	return objects(object(object(result["execution_results"])[nodeID])["screenshots"])
}

//nolint:gosec // the reasons of the engine in plain words, no credentials
var leftOutReasons = map[string]string{
	"may_show_secret": "it can show a secret",
	"too_large":       "it is too large",
	"over_limit":      "it is too large",
	"unreadable":      "it could not be read",
	"unavailable":     "it could not be saved",
	"failed":          "the recording failed",
}

// LeftOut names each picture and video that the engine did not deliver.
func LeftOut(result map[string]any) []string {
	var out []string
	say := func(what string, about map[string]any) {
		reason := text(about["omitted"])
		if reason == "" {
			return
		}
		if known, found := leftOutReasons[reason]; found {
			reason = known
		} else if message := text(about["message"]); message != "" {
			reason = message
		}
		out = append(out, what+": "+reason)
	}
	results := object(result["execution_results"])
	for _, nodeID := range slices.Sorted(maps.Keys(results)) {
		for _, picture := range picturesOf(result, nodeID) {
			say(fmt.Sprintf("picture %q of step %q", text(picture["name"]), nodeID), picture)
		}
		say(fmt.Sprintf("video of step %q", nodeID), object(object(results[nodeID])["video"]))
	}
	return out
}
