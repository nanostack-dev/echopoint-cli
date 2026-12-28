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
	name string // in the folder, empty without a file
	err  error  // why there is no file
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
	if err != nil {
		kept.name = ""
	}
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
		if earlier.step == step {
			if earlier.name != "" {
				file, err := f.root.OpenFile(earlier.name, os.O_WRONLY|os.O_TRUNC, fileMode)
				return file, earlier, err
			}
			return f.newDownload(earlier, number)
		}
		number++
	}
	kept := &download{node: nodeID, step: step}
	f.downloads = append(f.downloads, kept)
	return f.newDownload(kept, number)
}

func (f *Folder) newDownload(kept *download, number int) (*os.File, *download, error) {
	file, name, err := f.create(fmt.Sprintf("%s%s%d", fileName(kept.node), downloadMark, number), "")
	kept.name = name
	return file, kept, err
}

// exclusive makes a new file. It never opens one that is there already, whoever made
// it, and takes the next free name instead.
func (f *Folder) exclusive(name, extension string) (*os.File, string, error) {
	free := name + extension
	file, err := f.root.OpenFile(free, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileMode)
	for n := 2; errors.Is(err, fs.ErrExist); n++ {
		free = fmt.Sprintf("%s-%d%s", name, n, extension)
		file, err = f.root.OpenFile(free, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileMode)
	}
	return file, free, err
}

// create makes a new file for a download and puts it on the list.
func (f *Folder) create(name, extension string) (*os.File, string, error) {
	file, free, err := f.exclusive(name, extension)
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
	// The line before can be cut, when the disk was full.
	_, err = list.WriteString("\n" + name + "\n")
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
// result has it, and writes the name of the file into the result. The plain name
// stays when the result has none, and when the disk refuses the other one.
func (f *Folder) nameDownloads(result map[string]any) error {
	if len(f.downloads) == 0 {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var failed error
	var names strings.Builder
	for _, kept := range f.downloads {
		entry := downloadOf(result, kept)
		stem, extension := downloadName(text(entry["file"]))
		if kept.err != nil {
			about := fmt.Sprintf("the download of browser step %d in step %q", kept.step+1, kept.node)
			if name := stem + extension; name != "" {
				about += " (" + name + ")"
			}
			failed = errors.Join(failed, fmt.Errorf("%s: %w", about, kept.err))
			if entry != nil {
				entry["omitted"] = "unavailable"
			}
			continue
		}
		f.rename(kept, stem, extension)
		names.WriteString(kept.name + "\n")
		f.saved = append(f.saved, filepath.Join(f.shown, kept.name))
		if entry != nil {
			entry["saved_as"] = kept.name
		}
	}
	f.replaceList(names.String())
	return failed
}

func (f *Folder) rename(kept *download, stem, extension string) {
	if stem == "" && extension == "" {
		return
	}
	if stem != "" {
		stem = "-" + stem
	}
	// The new name is ours before the file moves there, so it replaces nobody's file.
	file, name, err := f.create(kept.name+stem, extension)
	if err != nil {
		return
	}
	if errors.Join(file.Close(), f.root.Rename(kept.name, name)) != nil {
		_ = f.root.Remove(name)
		return
	}
	kept.name = name
}

// replaceList takes the names off the list that no file has any more: a file of the
// user can have one of them later. When that fails, the longer list stays.
func (f *Folder) replaceList(names string) {
	if names == "" {
		_ = f.root.Remove(downloadList)
		return
	}
	file, name, err := f.exclusive(downloadList, ".new")
	if err != nil {
		return
	}
	_, err = file.WriteString(names)
	if errors.Join(err, file.Close()) != nil || f.root.Rename(name, downloadList) != nil {
		_ = f.root.Remove(name)
	}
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
	// Signs above and below a letter. No language needs more, and a disk can refuse a pile.
	markPile = regexp.MustCompile(`(\pM{4})\pM+`)
)

// downloadName makes a part of a file name and an ending from the name that a page
// proposed. Letters of every language stay. Everything that a path, a shell or a
// terminal could take for something else does not.
func downloadName(proposed string) (string, string) {
	safe := strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) {
			return '_' // nobody can see it
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || strings.ContainsRune("-_.", r) {
			return r
		}
		return '_'
	}, proposed)
	safe = markPile.ReplaceAllString(safe, "$1")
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
