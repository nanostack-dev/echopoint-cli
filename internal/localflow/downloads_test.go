package localflow_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"echopoint-cli/internal/localflow"
)

const folderList = "shop/.echopoint-downloads"

type loaded struct {
	node    string
	step    int
	file    string // the name of the page, as the masked result has it
	content string
}

// saveDownloads is one run into dir/shop.
func saveDownloads(t *testing.T, dir string, files ...loaded) (*localflow.Folder, map[string]any) {
	t.Helper()
	folder, err := localflow.OpenFolder(dir, "shop")
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	nodes := map[string]any{}
	for _, file := range files {
		if err = folder.SaveBrowserDownload(
			context.Background(),
			file.node,
			file.step,
			strings.NewReader(file.content),
		); err != nil {
			t.Fatal(err)
		}
		found, _ := nodes[file.node].(map[string]any)
		if found == nil {
			found = map[string]any{"downloads": []any{}}
			nodes[file.node] = found
		}
		list, _ := found["downloads"].([]any)
		found["downloads"] = append(list, map[string]any{"step": float64(file.step), "file": file.file})
	}
	result := resultOf(nodes)
	if err = folder.SaveResult(result); err != nil {
		t.Fatal(err)
	}
	return folder, result
}

func contentOf(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func putFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadsAreSavedUnderTheNameOfThePage(t *testing.T) {
	dir := t.TempDir()
	folder, result := saveDownloads(
		t,
		dir,
		loaded{
			"page",
			1,
			"receipt.pdf",
			"one",
		},
		loaded{"page", 4, "receipt.pdf", "two"},
		loaded{"other", 1, "receipt.pdf", "three"},
	)
	want := []string{
		folderList, "shop/other-download-1-receipt.pdf", "shop/page-download-1-receipt.pdf",
		"shop/page-download-2-receipt.pdf", "shop/result.json",
	}
	if got := filesBelow(t, dir); !slices.Equal(got, want) {
		t.Fatalf("files = %q", got)
	}
	if got := contentOf(t, filepath.Join(dir, "shop", "page-download-2-receipt.pdf")); got != "two" {
		t.Errorf("content = %q", got)
	}
	if paths := folder.Paths(); len(paths) != 4 ||
		!slices.Contains(paths, filepath.Join(dir, "shop", "page-download-1-receipt.pdf")) {
		t.Errorf("paths = %q", paths)
	}
	if written := contentOf(
		t,
		filepath.Join(dir, "shop", "result.json"),
	); !strings.Contains(
		written,
		`"saved_as": "page-download-2-receipt.pdf"`,
	) {
		t.Errorf("result = %s, %v", written, result)
	}
	if runtime.GOOS != "windows" {
		about, err := os.Stat(filepath.Join(dir, "shop", "page-download-1-receipt.pdf"))
		if err != nil || about.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v, %v", about.Mode(), err)
		}
	}
}

func TestAHostileNameIsOnlyAPartOfTheFileName(t *testing.T) {
	for proposed, want := range map[string]string{
		"../../etc/passwd":             "-etc_passwd",
		`..\..\boot.ini`:               "-boot.ini",
		"/abs/olute.txt":               "-abs_olute.txt",
		".bashrc":                      ".bashrc",
		"..":                           "",
		"...":                          "",
		"":                             "",
		"***":                          "",
		"***.pdf":                      ".pdf",
		"a\x1b[31m\nb\x00.pdf":         "-a_31m_b.pdf",
		"invoice\u202efdp.exe":         "-invoice_fdp.exe",
		"a.pdf. . ":                    "-a.pdf",
		"archive.tar.gz":               "-archive.tar.gz",
		"a:stream.txt":                 "-a_stream.txt",
		"$(rm -rf ~) `id`;.sh":         "-rm_-rf_id.sh",
		"reçu № 12.pdf":                "-reçu_12.pdf",
		"領収書.pdf":                      "-領収書.pdf",
		"report." + long("x", 40):      "-report." + long("x", 40),
		"bad\xff\xfeutf.txt":           "-bad_utf.txt",
		"result.json":                  "-result.json",
		long("a", 300) + ".pdf":        "-" + long("a", 80) + ".pdf",
		"a" + long("é", 300) + ".html": "-a" + long("é", 39) + ".html",
	} {
		t.Run(proposed, func(t *testing.T) {
			dir := t.TempDir()
			saveDownloads(t, dir, loaded{"page", 1, proposed, "x"})
			want := []string{folderList, "shop/page-download-1" + want, "shop/result.json"}
			got := filesBelow(t, filepath.Dir(dir))
			for i := range got {
				_, got[i], _ = strings.Cut(got[i], "/")
				if !utf8.ValidString(got[i]) {
					t.Errorf("%q is no text", got[i])
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("files = %q, want %q", got, want)
			}
		})
	}
}

func long(text string, times int) string { return strings.Repeat(text, times) }

func TestTheNextRunRemovesTheListedDownloadsAndNoOthers(t *testing.T) {
	dir := t.TempDir()
	saveDownloads(
		t,
		dir,
		loaded{"page", 1, "a.pdf", "old"},
		loaded{"page", 2, "b.weird", "old"},
		loaded{"page", 3, "", "old"},
	)
	for _, mine := range []string{"notes.pdf", "page-download-9-mine.pdf", "page-download-1-new.pdf"} {
		putFile(t, filepath.Join(dir, "shop", mine), "mine")
	}
	saveDownloads(t, dir, loaded{"page", 1, "new.pdf", "new"})
	want := []string{
		folderList, "shop/notes.pdf", "shop/page-download-1-new-2.pdf", "shop/page-download-1-new.pdf",
		"shop/page-download-9-mine.pdf", "shop/result.json",
	}
	if got := filesBelow(t, dir); !slices.Equal(got, want) {
		t.Fatalf("files = %q", got)
	}
	if got := contentOf(t, filepath.Join(dir, "shop", "page-download-1-new.pdf")); got != "mine" {
		t.Errorf("the file of the user has %q", got)
	}
	saveDownloads(t, dir)
	if got := filesBelow(
		t,
		dir,
	); slices.Contains(got, folderList) ||
		slices.Contains(got, "shop/page-download-1-new-2.pdf") {
		t.Errorf("files after a run without downloads = %q", got)
	}
}

// A run that was killed has no result.json and no names of the page.
func TestTheNextRunRemovesTheDownloadsOfAKilledRun(t *testing.T) {
	dir := t.TempDir()
	folder, err := localflow.OpenFolder(dir, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if err = folder.SaveBrowserDownload(context.Background(), "page", 1, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	folder.Close()
	if got := filesBelow(t, dir); !slices.Equal(got, []string{folderList, "shop/page-download-1"}) {
		t.Fatalf("files = %q", got)
	}
	saveDownloads(t, dir)
	if got := filesBelow(t, dir); !slices.Equal(got, []string{"shop/result.json"}) {
		t.Errorf("files = %q", got)
	}
}

func TestAListOfSomebodyElseRemovesOnlyDownloadsOfTheFolder(t *testing.T) {
	dir := t.TempDir()
	stay := []string{"up-download-1.txt", "shop/sub/x-download-1.txt", "shop/notes.txt", "shop/a-download-1/keep.txt"}
	for _, path := range stay {
		putFile(t, filepath.Join(dir, filepath.FromSlash(path)), "x")
	}
	putFile(t, filepath.Join(dir, "shop", "page-download-1.txt"), "x")
	putFile(
		t,
		filepath.Join(dir, filepath.FromSlash(folderList)),
		"../up-download-1.txt\n"+filepath.Join(dir, "up-download-1.txt")+
			"\nsub/x-download-1.txt\nnotes.txt\na-download-1\n\n.\nmissing-download-1\npage-download-1.txt\n",
	)
	saveDownloads(t, dir)
	slices.Sort(stay)
	want := slices.Sorted(slices.Values(append(stay, "shop/result.json")))
	if got := slices.Sorted(slices.Values(filesBelow(t, dir))); !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
}

func TestLinksDoNotLeadADownloadOutOfTheFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege")
	}
	dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "victim")
	putFile(t, outside, "safe")
	putFile(t, filepath.Join(dir, "shop", "x"), "")
	for _, name := range []string{"page-download-1", "page-download-1-2-a.txt"} {
		if err := os.Symlink(outside, filepath.Join(dir, "shop", name)); err != nil {
			t.Fatal(err)
		}
	}
	saveDownloads(t, dir, loaded{"page", 1, "a.txt", "new"})
	if got := contentOf(t, outside); got != "safe" {
		t.Errorf("the file outside has %q", got)
	}
	if err := errors.Join(
		os.Remove(filepath.Join(dir, folderList)),
		os.Symlink(outside, filepath.Join(dir, folderList)),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := localflow.OpenFolder(dir, "shop"); err == nil || !strings.Contains(err.Error(), "is not a file") {
		t.Errorf("err = %v", err)
	}
}

func TestADownloadThatEndsEarlyIsNotKept(t *testing.T) {
	dir := t.TempDir()
	folder, err := localflow.OpenFolder(dir, "shop")
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	broken := io.MultiReader(strings.NewReader("half"), iotest.ErrReader(errors.New("no space left")))
	if err = folder.SaveBrowserDownload(context.Background(), "page", 1, broken); err == nil {
		t.Fatal("no error")
	}
	entry := map[string]any{"step": float64(1), "file": "a.pdf"}
	err = folder.SaveResult(resultOf(map[string]any{"page": map[string]any{"downloads": []any{entry}}}))
	if err == nil ||
		!strings.Contains(err.Error(), `the download of browser step 2 in step "page" (a.pdf): no space left`) {
		t.Errorf("err = %v", err)
	}
	if entry["saved_as"] != nil || entry["omitted"] != "unavailable" {
		t.Errorf("entry = %v", entry)
	}
	if got := filesBelow(t, dir); !slices.Equal(got, []string{"shop/result.json"}) {
		t.Errorf("files = %q", got)
	}
}

// A result that hides the name, because it can hold a short secret, has no entry.
func TestADownloadWithoutANameInTheResultHasAPlainName(t *testing.T) {
	dir := t.TempDir()
	folder, err := localflow.OpenFolder(dir, "shop")
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	for _, content := range []string{"first", "again"} { // a step that runs again replaces its file
		if err = folder.SaveBrowserDownload(context.Background(), "page", 1, strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err = folder.SaveResult(resultOf(map[string]any{"page": map[string]any{}})); err != nil {
		t.Fatal(err)
	}
	if paths := folder.Paths(); !slices.Contains(paths, filepath.Join(dir, "shop", "page-download-1")) ||
		len(paths) != 2 {
		t.Errorf("paths = %q", paths)
	}
	if got := contentOf(t, filepath.Join(dir, "shop", "page-download-1")); got != "again" {
		t.Errorf("content = %q", got)
	}
}

// The plain name is on the list while the run lasts. Later a file of the user can have it.
func TestAFileOfTheUserWithAnEarlierNameOfADownloadStays(t *testing.T) {
	dir := t.TempDir()
	saveDownloads(t, dir, loaded{"page", 1, "a.pdf", "x"})
	putFile(t, filepath.Join(dir, "shop", "page-download-1"), "mine")
	saveDownloads(t, dir)
	if got := filesBelow(t, dir); !slices.Equal(got, []string{"shop/page-download-1", "shop/result.json"}) {
		t.Errorf("files = %q", got)
	}
}

func TestACutLineOfTheListHidesNoOtherDownload(t *testing.T) {
	dir := t.TempDir()
	folder, err := localflow.OpenFolder(dir, "shop")
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	putFile(t, filepath.Join(dir, filepath.FromSlash(folderList)), "page-downl")
	if err = folder.SaveBrowserDownload(context.Background(), "page", 1, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	saveDownloads(t, dir)
	if got := filesBelow(t, dir); !slices.Equal(got, []string{"shop/result.json"}) {
		t.Errorf("files = %q", got)
	}
}

func TestAStepThatRunsAgainAfterAFailedSaveHasItsFile(t *testing.T) {
	dir := t.TempDir()
	folder, err := localflow.OpenFolder(dir, "shop")
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	_ = folder.SaveBrowserDownload(context.Background(), "page", 1, iotest.ErrReader(errors.New("cut")))
	if err = folder.SaveBrowserDownload(context.Background(), "page", 1, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	entry := map[string]any{"step": float64(1), "file": "a.pdf"}
	if err = folder.SaveResult(
		resultOf(map[string]any{"page": map[string]any{"downloads": []any{entry}}}),
	); err != nil {
		t.Fatal(err)
	}
	if entry["saved_as"] != "page-download-1-a.pdf" || entry["omitted"] != nil {
		t.Errorf("entry = %v", entry)
	}
}

// Many disks take "ß" and "SS" for one name.
func TestAPictureDoesNotReplaceADownload(t *testing.T) {
	dir := t.TempDir()
	folder, err := localflow.OpenFolder(dir, "shop")
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	if err = folder.SaveBrowserDownload(context.Background(), "page", 1, strings.NewReader("download")); err != nil {
		t.Fatal(err)
	}
	if err = folder.SaveResult(resultOf(map[string]any{
		"page":          map[string]any{"downloads": []any{map[string]any{"step": float64(1), "file": "ß.jpg"}}},
		"page-download": map[string]any{"screenshots": []any{picture(0, "SS", "picture")}},
	})); err != nil {
		t.Fatal(err)
	}
	if got := contentOf(t, filepath.Join(dir, "shop", "page-download-1-ß.jpg")); got != "download" {
		t.Errorf("the download has %q", got)
	}
	if paths := folder.Paths(); len(paths) != 3 {
		t.Errorf("paths = %q", paths)
	}
}
