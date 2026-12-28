package localflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// downloadList has the name of each download of a run, one on each line. A
	// download can have any ending, so the next run finds them by this list only.
	downloadList = ".echopoint-downloads"
	// downloadMark is in the name of each download.
	downloadMark = "-download-"
)

// download is the file of one step. The page chose its name, and the run can learn
// later that the name has a secret. So the file has a plain name until the masked
// result of the run is there.
type download struct {
	node string
	step int
	name string // in the folder
	err  error
}

// SaveBrowserDownload keeps a file that a step downloads.
func (f *Folder) SaveBrowserDownload(_ context.Context, nodeID string, step int, content io.Reader) error {
	file, kept, err := f.openDownload(nodeID, step)
	if err == nil {
		_, err = io.Copy(file, content)
		if err = errors.Join(err, file.Close()); err != nil {
			err = errors.Join(err, f.root.Remove(kept.name))
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	kept.err = err
	return err
}

// openDownload returns an empty file for the content. A step that runs again gets
// its file again.
func (f *Folder) openDownload(nodeID string, step int) (*os.File, *download, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	number := 1
	for _, earlier := range f.downloads {
		if earlier.node != nodeID {
			continue
		}
		if earlier.step == step && earlier.err == nil {
			file, err := f.root.OpenFile(earlier.name, os.O_WRONLY|os.O_TRUNC, fileMode)
			return file, earlier, err
		}
		number++
	}
	kept := &download{node: nodeID, step: step}
	f.downloads = append(f.downloads, kept)
	file, name, err := f.create(fmt.Sprintf("%s%s%d", fileName(nodeID), downloadMark, number), "")
	kept.name = name
	return file, kept, err
}

// create makes a new file for a download and puts it on the list. It never opens a
// file that is there already, whoever made it.
func (f *Folder) create(name, extension string) (*os.File, string, error) {
	free := name + extension
	file, err := f.root.OpenFile(free, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileMode)
	for n := 2; errors.Is(err, fs.ErrExist); n++ {
		free = fmt.Sprintf("%s-%d%s", name, n, extension)
		file, err = f.root.OpenFile(free, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileMode)
	}
	if err != nil {
		return nil, "", err
	}
	// Before the content, so that the next run also finds the file of a run that was killed.
	if err = f.list(free); err != nil {
		return nil, "", errors.Join(err, file.Close(), f.root.Remove(free))
	}
	return file, free, nil
}

func (f *Folder) list(name string) error {
	list, err := f.root.OpenFile(downloadList, os.O_CREATE|os.O_APPEND|os.O_WRONLY, fileMode)
	if err != nil {
		return err
	}
	_, err = list.WriteString(name + "\n")
	return errors.Join(err, list.Close())
}

// clearDownloads removes what the list of an earlier run names. The list can come
// from somebody else, so it can only name a download in this folder.
func (f *Folder) clearDownloads() error {
	about, err := f.root.Lstat(downloadList)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !about.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file: remove it", filepath.Join(f.shown, downloadList))
	}
	names, err := f.root.ReadFile(downloadList)
	if err != nil {
		return err
	}
	for name := range strings.Lines(string(names)) {
		name = strings.TrimSuffix(name, "\n")
		if strings.ContainsAny(name, `/\`) || !filepath.IsLocal(name) || !strings.Contains(name, downloadMark) {
			continue
		}
		if file, statErr := f.root.Lstat(name); statErr != nil || !file.Mode().IsRegular() {
			continue
		}
		if err = f.root.Remove(name); err != nil {
			return err
		}
	}
	return f.root.Remove(downloadList)
}

// nameDownloads gives each download the name that the page proposed, as the masked
// result has it, and writes the name of the file into the result. A result that hides
// the name leaves the plain one.
func (f *Folder) nameDownloads(result map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var failed error
	for _, kept := range f.downloads {
		entry := downloadOf(result, kept)
		err := kept.err
		if err == nil {
			err = f.rename(kept, text(entry["file"]))
			f.saved = append(f.saved, filepath.Join(f.shown, kept.name))
			if entry != nil {
				entry["saved_as"] = kept.name
			}
		} else if entry != nil {
			entry["omitted"] = "unavailable"
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("a download of step %q: %w", kept.node, err))
		}
	}
	return failed
}

func (f *Folder) rename(kept *download, proposed string) error {
	stem, extension := downloadName(proposed)
	if stem == "" && extension == "" {
		return nil
	}
	if stem != "" {
		stem = "-" + stem
	}
	// The new name is ours before the file moves there, so it replaces nobody's file.
	file, name, err := f.create(kept.name+stem, extension)
	if err != nil {
		return err
	}
	if err = errors.Join(file.Close(), f.root.Rename(kept.name, name)); err != nil {
		return errors.Join(err, f.root.Remove(name))
	}
	kept.name = name
	return nil
}

func downloadOf(result map[string]any, kept *download) map[string]any {
	for _, entry := range objects(object(object(result["execution_results"])[kept.node])["downloads"]) {
		if stepNumber(entry) == fmt.Sprint(kept.step+1) {
			return entry
		}
	}
	return nil
}

var (
	plainExtension = regexp.MustCompile(`^\.[A-Za-z0-9]{1,10}$`)
	repeated       = regexp.MustCompile(`_{2,}|\.{2,}`)
)

// downloadName makes a part of a file name and an ending from the name that a page
// proposed. Letters of every language stay. Everything that a path, a shell or a
// terminal could take for something else does not.
func downloadName(proposed string) (string, string) {
	safe := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || strings.ContainsRune("-_.", r) {
			return r
		}
		return '_'
	}, proposed)
	safe = repeated.ReplaceAllStringFunc(safe, func(run string) string { return run[:1] })
	safe = strings.TrimRight(safe, "._")
	extension := path.Ext(safe)
	if !plainExtension.MatchString(extension) {
		extension = ""
	}
	stem := strings.Trim(strings.TrimSuffix(safe, extension), "._")
	for len(stem) > longestName {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return stem, extension
}
