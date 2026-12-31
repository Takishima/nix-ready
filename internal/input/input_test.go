package input

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Takishima/nix-ready/internal/storepath"
)

const (
	nixStore storepath.Dir = "/nix/store"
	first                  = "0123456789abcdfghijklmnpqrsvwxyz-first"
	second                 = "zyxwvsrqpnmlkjihgfdcba9876543210-second"
)

func baseNames(paths []storepath.Path) []string {
	var names []string
	for _, path := range paths {
		names = append(names, path.BaseName())
	}
	return names
}

func TestStorePathsCutsAsNixPathInfo(t *testing.T) {
	inStore := "/nix/store/" + first
	for _, given := range []string{
		inStore,
		inStore + "/",
		inStore + "/bin/program",
		inStore + "/bin/../lib/",
		"/nix//store/" + first,
		"/nix/./store/" + first + "/.",
		"/nix/store/x/../" + first,
		"/nix/store/" + second + "/../" + first,
		"/tmp/../nix/store/" + first,
		"../nix/store/" + first,
	} {
		t.Run(given, func(t *testing.T) {
			paths, err := StorePaths(nixStore, "/work", []string{given})
			if err != nil || !slices.Equal(baseNames(paths), []string{first}) {
				t.Errorf("StorePaths(%q) = %q, %v, want %q", given, baseNames(paths), err, first)
			}
		})
	}
}

func TestStorePathsCutsInAnotherStoreDirectory(t *testing.T) {
	for dir, given := range map[storepath.Dir]string{
		"/gnu/store": "/gnu/store/" + first + "/bin",
		"/":          "/" + first + "/bin",
	} {
		t.Run(string(dir), func(t *testing.T) {
			paths, err := StorePaths(dir, "/work", []string{given})
			if err != nil || !slices.Equal(baseNames(paths), []string{first}) {
				t.Errorf("StorePaths(%q) = %q, %v, want %q", given, baseNames(paths), err, first)
			}
		})
	}
}

func TestStorePathsRefuses(t *testing.T) {
	for _, given := range []string{
		"",
		"/",
		"/nix/store",
		"/nix/store/",
		"/nix/store/" + first + "/..",
		"/nix/store/too-short",
		"/tmp/" + first,
		"/gnu/store/" + first,
		first,
		"nix/store/" + first,
	} {
		t.Run(given, func(t *testing.T) {
			if paths, err := StorePaths(nixStore, "/work", []string{given}); err == nil {
				t.Errorf("StorePaths(%q) = %q, want an error", given, baseNames(paths))
			}
		})
	}
}

func TestStorePathsSaysWhyAPathCouldNotBeFollowed(t *testing.T) {
	dir, workingDir := linkedStore(t)
	if err := os.WriteFile(filepath.Join(workingDir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for given, want := range map[string]string{
		"./folder":  filepath.Join(workingDir, "folder") + " is not a link",
		"./missing": "readlink " + filepath.Join(workingDir, "missing") + ": no such file or directory",
		"./file/x":  "readlink " + filepath.Join(workingDir, "file/x") + ": not a directory",
	} {
		t.Run(given, func(t *testing.T) {
			if _, err := StorePaths(dir, workingDir, []string{given}); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("StorePaths(%q) fails with %v, want an error with %q", given, err, want)
			}
		})
	}
}

func TestStorePathsNamesAFolderItMayNotSearch(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("no folder is closed to root")
	}
	dir, workingDir := linkedStore(t)
	closed := filepath.Join(workingDir, "closed")
	if err := os.Mkdir(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(string(dir), first), filepath.Join(closed, "result")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })

	want := "readlink " + filepath.Join(closed, "result") + ": permission denied"
	if _, err := StorePaths(dir, workingDir, []string{"./closed/result"}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("StorePaths() fails with %v, want an error with %q", err, want)
	}
}

func TestStorePathsTakesNoEmptyPathForTheWorkingDirectory(t *testing.T) {
	workingDir := "/nix/store/" + first + "/bin"

	if paths, err := StorePaths(nixStore, workingDir, []string{""}); err == nil {
		t.Errorf(`StorePaths("") = %q, want an error`, baseNames(paths))
	}
	paths, err := StorePaths(nixStore, workingDir, []string{"."})
	if err != nil || !slices.Equal(baseNames(paths), []string{first}) {
		t.Errorf(`StorePaths(".") = %q, %v, want %q`, baseNames(paths), err, []string{first})
	}
}

func TestStorePathsNamesEachPathItRefuses(t *testing.T) {
	paths, err := StorePaths(nixStore, "/work", []string{"/tmp/a", "/nix/store/" + first, "/nix/store/b"})
	if err == nil || !strings.Contains(err.Error(), `"/tmp/a"`) || !strings.Contains(err.Error(), `"/nix/store/b"`) {
		t.Errorf("StorePaths() = %q, %v, want an error that names /tmp/a and /nix/store/b", baseNames(paths), err)
	}
}

func TestStorePathsKeepsTheOrderGiven(t *testing.T) {
	paths, err := StorePaths(nixStore, "/work", []string{"/nix/store/" + second, "/nix/store/" + first + "/bin"})
	if err != nil || !slices.Equal(baseNames(paths), []string{second, first}) {
		t.Errorf("StorePaths() = %q, %v, want %q", baseNames(paths), err, []string{second, first})
	}
}

// linkedStore makes a store directory that holds first, and a working directory of links.
func linkedStore(t *testing.T) (dir storepath.Dir, workingDir string) {
	t.Helper()
	root := t.TempDir()
	store, work := filepath.Join(root, "store"), filepath.Join(root, "work")
	for _, folder := range []string{filepath.Join(store, first, "bin"), filepath.Join(work, "sub"), filepath.Join(work, "folder")} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"result":   filepath.Join(store, first),
		"chain":    "result",
		"absolute": filepath.Join(work, "chain"),
		"below":    filepath.Join(store, first, "bin"),
		"sub/link": "../result",
		"dangling": filepath.Join(store, second),
		"to-store": store,
		"loop":     "sub/loop",
		"sub/loop": "../loop",
		"outside":  "folder",
	} {
		if err := os.Symlink(target, filepath.Join(work, link)); err != nil {
			t.Fatal(err)
		}
	}
	return storepath.Dir(store), work
}

func TestStorePathsFollowsALinkAsNixPathInfo(t *testing.T) {
	dir, work := linkedStore(t)
	for given, want := range map[string]string{
		"./result":                      first,
		"result":                        first,
		"./result/":                     first,
		"./chain":                       first,
		"./absolute":                    first,
		"./below":                       first,
		"./sub/link":                    first,
		"./sub/../result":               first,
		filepath.Join(work, "result"):   first,
		filepath.Join(work, "sub/link"): first,
		"./dangling":                    second,
	} {
		t.Run(given, func(t *testing.T) {
			paths, err := StorePaths(dir, work, []string{given})
			if err != nil || !slices.Equal(baseNames(paths), []string{want}) {
				t.Errorf("StorePaths(%q) = %q, %v, want %q", given, baseNames(paths), err, want)
			}
		})
	}
}

func TestStorePathsFollowsNoLinkInsideAPath(t *testing.T) {
	dir, work := linkedStore(t)
	for _, given := range []string{
		"./result/bin",
		"./to-store/" + first,
		"./to-store",
		"./outside",
		"./folder",
		"./nothing",
		"./loop",
	} {
		t.Run(given, func(t *testing.T) {
			paths, err := StorePaths(dir, work, []string{given})
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", given)) {
				t.Errorf("StorePaths(%q) = %q, %v, want an error that names it", given, baseNames(paths), err)
			}
		})
	}
}

func TestStorePathsFollowsAsManyLinksAsNix(t *testing.T) {
	dir, work := linkedStore(t)
	for link := 2; link <= 1024; link++ {
		if err := os.Symlink(previousLink(link), filepath.Join(work, fmt.Sprintf("link%d", link))); err != nil {
			t.Fatal(err)
		}
	}
	if paths, err := StorePaths(dir, work, []string{"link1023"}); err != nil || !slices.Equal(baseNames(paths), []string{first}) {
		t.Errorf("StorePaths() through 1023 links = %q, %v, want %q", baseNames(paths), err, first)
	}
	if paths, err := StorePaths(dir, work, []string{"link1024"}); err == nil || !strings.Contains(err.Error(), "more than 1023 links") {
		t.Errorf("StorePaths() through 1024 links = %q, %v, want an error", baseNames(paths), err)
	}
}

// previousLink names the link before: the first one is result.
func previousLink(link int) string {
	if link == 2 {
		return "result"
	}
	return fmt.Sprintf("link%d", link-1)
}

func TestWords(t *testing.T) {
	got := Words(" /a\n/b\t/c\r\n\n/d  /e\v/f\f/g\u00a0/h,/i\x00/j")
	if want := []string{"/a", "/b", "/c", "/d", "/e", "/f", "/g\u00a0/h,/i\x00/j"}; !slices.Equal(got, want) {
		t.Errorf("Words() = %q, want %q", got, want)
	}
	if got := Words(" \n"); len(got) != 0 {
		t.Errorf("Words() = %q, want none", got)
	}
}

func TestResultFile(t *testing.T) {
	// The first two results are as nix-fast-build 2b7deb6 writes them with --skip-cached.
	const file = `{
  "results": [
    {
      "attr": "built",
      "cacheStatus": "notBuilt",
      "drvPath": "/nix/store/built.drv",
      "duration": 0.0,
      "error": null,
      "outputs": {"out": "/nix/store/evaluated-and-built"},
      "success": true,
      "type": "EVAL"
    },
    {
      "attr": "built",
      "duration": 1.5,
      "error": null,
      "outputs": {"out": "/nix/store/built-out", "dev": "/nix/store/built-dev"},
      "success": true,
      "type": "BUILD"
    },
    {"attr": "inACache", "cacheStatus": "cached", "outputs": {"out": "/nix/store/cached"}, "success": true, "type": "EVAL"},
    {"attr": "inTheStore", "cacheStatus": "local", "outputs": {"out": "/nix/store/local"}, "success": true, "type": "EVAL"},
    {"attr": "otherSystem", "outputs": {"out": "/nix/store/other-system"}, "success": true, "type": "EVAL"},
    {"attr": "unsupported", "error": "is not available on the requested hostPlatform", "skipped": true, "success": true, "type": "EVAL"},
    {"attr": "built", "error": null, "success": true, "type": "UPLOAD"},
    {"attr": "built", "error": "exit 1", "success": false, "type": "CACHIX"}
  ]
}`
	got, err := ResultFile([]byte(file))
	want := []string{"/nix/store/built-dev", "/nix/store/built-out", "/nix/store/cached", "/nix/store/local"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ResultFile() = %q, %v, want %q", got, err, want)
	}
}

func TestResultFileWithoutResults(t *testing.T) {
	got, err := ResultFile([]byte(`{"results": []}`))
	if err != nil || len(got) != 0 {
		t.Errorf("ResultFile() = %q, %v, want no output and no error", got, err)
	}
}

func TestResultFileFails(t *testing.T) {
	tests := []struct {
		name, file, wantInError string
	}{
		{"no JSON", `<testsuites/>`, "invalid character"},
		{"a list", `[]`, "json:"},
		{"no results", `{}`, `it has no "results"`},
		{"results are null", `{"results": null}`, `it has no "results"`},
		{"results are no list", `{"results": {}}`, "json:"},
		{"an output is no string", `{"results": [{"type": "BUILD", "outputs": {"out": 1}}]}`, "json:"},
		{
			"a failed evaluation",
			`{"results": [{"type": "EVAL", "attr": "broken", "success": false, "error": "undefined variable"}]}`,
			`the evaluation of "broken" failed`,
		},
		{
			"a failed build",
			`{"results": [{"type": "BUILD", "attr": "flaky", "success": false, "outputs": {"out": "/nix/store/x"}}]}`,
			`the build of "flaky" failed`,
		},
		{
			"a build without outputs",
			`{"results": [{"type": "BUILD", "attr": "contentAddressed", "success": true}]}`,
			`the file names no output of "contentAddressed"`,
		},
		{
			"a cached evaluation without outputs",
			`{"results": [{"type": "EVAL", "attr": "contentAddressed", "success": true, "cacheStatus": "cached", "outputs": {}}]}`,
			`the file names no output of "contentAddressed"`,
		},
		{
			"an output without a path",
			`{"results": [{"type": "BUILD", "attr": "job", "success": true, "outputs": {"out": "/nix/store/x", "dev": null}}]}`,
			`the file names no path for the output "dev" of "job"`,
		},
		{
			"an output with an empty path",
			`{"results": [{"type": "EVAL", "attr": "job", "success": true, "cacheStatus": "local", "outputs": {"out": ""}}]}`,
			`the file names no path for the output "out" of "job"`,
		},
		{
			"an unknown cacheStatus",
			`{"results": [{"type": "EVAL", "attr": "odd", "success": true, "cacheStatus": "remote", "outputs": {"out": "/nix/store/x"}}]}`,
			`"odd" has the cacheStatus "remote"`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ResultFile([]byte(test.file))
			if err == nil || !strings.Contains(err.Error(), test.wantInError) {
				t.Errorf("ResultFile() = %q, %v, want an error with %q", got, err, test.wantInError)
			}
		})
	}
}
