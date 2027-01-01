package check

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Takishima/nix-ready/internal/storepath"
	"github.com/Takishima/nix-ready/internal/trust"
	"github.com/Takishima/nix-ready/internal/trust/trusttest"
)

const (
	app   = "00000000000000000000000000000001-app"
	lib   = "00000000000000000000000000000002-lib"
	glibc = "00000000000000000000000000000003-glibc"
	other = "00000000000000000000000000000004-other"
)

type fileCache struct {
	t        *testing.T
	folder   string
	storeDir storepath.Dir
}

func newCache(t *testing.T, storeDir storepath.Dir) fileCache {
	t.Helper()
	folder := t.TempDir()
	cache := fileCache{t, folder, storeDir}
	cache.write("nix-cache-info", "StoreDir: "+string(storeDir)+"\n")
	return cache
}

func (c fileCache) address() string {
	return "file://" + c.folder
}

func (c fileCache) write(file, content string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.folder, file), []byte(content), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func (c fileCache) hold(baseName string, references ...string) {
	c.t.Helper()
	c.write(baseName[:32]+".narinfo", c.unsigned(baseName, references...))
}

func (c fileCache) holdSigned(baseName string, references ...string) {
	c.t.Helper()
	c.write(baseName[:32]+".narinfo", trusttest.Sign(c.t, c.storeDir, c.unsigned(baseName, references...)))
}

// holdNAR writes the file that the narinfo of hold names.
func (c fileCache) holdNAR(baseName string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Join(c.folder, "nar"), 0o700); err != nil {
		c.t.Fatal(err)
	}
	c.write("nar/"+baseName[:32]+".nar", "a NAR file")
}

func (c fileCache) unsigned(baseName string, references ...string) string {
	return "StorePath: " + c.in(baseName) + "\n" +
		"URL: nar/" + baseName[:32] + ".nar\n" +
		"NarHash: sha256:0hk5p0nnk6ma30l7d8c91gj2az9db0nw5yxzj4g7y8bi4ar916b6\n" +
		"NarSize: 1\n" +
		"References: " + strings.Join(references, " ") + "\n"
}

func (c fileCache) in(baseName string) string {
	return strings.TrimSuffix(string(c.storeDir), "/") + "/" + baseName
}

// run asks for no signature: the narinfos that hold writes carry none.
func run(t *testing.T, request Request) Report {
	t.Helper()
	request.AcceptUnsigned = true
	report, err := Run(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func trusting(keys ...string) *trust.Keys {
	return trust.NewKeys(keys, nil, os.ReadFile)
}

func wantPaths(t *testing.T, list string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", list, got, want)
	}
}

func TestAClosureThatTheCachesHoldIsReady(t *testing.T) {
	first, second := newCache(t, "/nix/store"), newCache(t, "/nix/store")
	first.hold(app, lib)
	second.hold(lib, glibc)
	first.hold(glibc)

	report := run(t, Request{
		StoreDir: "/nix/store",
		Caches:   []string{first.address(), second.address()},
		Paths:    []string{first.in(app) + "/bin/app"},
	})
	if len(report.Missing)+len(report.MissingOnPurpose)+len(report.Unknown) != 0 {
		t.Errorf("Run() = %+v, want an empty report", report)
	}
}

func TestAPathInNoCacheIsMissing(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib, glibc)
	cache.hold(other)

	report := run(t, Request{
		StoreDir: "/nix/store",
		Caches:   []string{cache.address()},
		Paths:    []string{cache.in(other), cache.in(app)},
	})
	wantPaths(t, "Missing", report.Missing, cache.in(lib), cache.in(glibc))
	if len(report.MissingOnPurpose)+len(report.Unknown) != 0 {
		t.Errorf("Run() = %+v, want only missing paths", report)
	}
}

func TestAPathThatMayBeMissingIsListedApart(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib, glibc, other)
	cache.hold(other)

	report := run(t, Request{
		StoreDir:     "/nix/store",
		Caches:       []string{cache.address()},
		Paths:        []string{cache.in(app)},
		MayBeMissing: []string{cache.in(lib) + "/lib", cache.in(other)},
	})
	wantPaths(t, "Missing", report.Missing, cache.in(glibc))
	wantPaths(t, "MissingOnPurpose", report.MissingOnPurpose, cache.in(lib))
}

func TestAPathThatNoTrustedKeySignedIsUntrusted(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.holdSigned(app, lib, glibc, other)
	cache.hold(lib)
	cache.hold(other)
	request := Request{
		StoreDir:     "/nix/store",
		Caches:       []string{cache.address()},
		Paths:        []string{cache.in(app)},
		MayBeMissing: []string{cache.in(glibc), cache.in(other)},
		Keys:         trusting(trusttest.PublicKey),
	}

	report, err := Run(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	wantPaths(t, "Untrusted", report.Untrusted, cache.in(lib))
	wantPaths(t, "MissingOnPurpose", report.MissingOnPurpose, cache.in(glibc), cache.in(other))
	if len(report.Missing)+len(report.Unknown) != 0 {
		t.Errorf("Run() = %+v, want no missing and no unknown path", report)
	}

	request.Keys = nil
	report, err = Run(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	wantPaths(t, "Untrusted without a key", report.Untrusted, cache.in(app))
}

func TestAPathWithoutItsNARFileIsSetApartOnRequest(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib, glibc, other)
	cache.hold(lib)
	cache.hold(glibc)
	cache.holdNAR(app)
	cache.holdNAR(other)
	request := Request{
		StoreDir:     "/nix/store",
		Caches:       []string{cache.address()},
		Paths:        []string{cache.in(app)},
		MayBeMissing: []string{cache.in(glibc), cache.in(other)},
	}

	if report := run(t, request); len(report.Missing)+len(report.NoNARFile)+len(report.Unknown) != 0 {
		t.Errorf("without NARFiles, Run() = %+v, want no path that is not ready", report)
	}

	request.NARFiles = true
	report := run(t, request)
	wantPaths(t, "NoNARFile", report.NoNARFile, cache.in(lib))
	wantPaths(t, "MissingOnPurpose", report.MissingOnPurpose, cache.in(glibc), cache.in(other))
	if len(report.Missing)+len(report.Untrusted)+len(report.Unknown) != 0 {
		t.Errorf("Run() = %+v, want no missing, untrusted or unknown path", report)
	}
}

func TestADamagedKeyIsAnErrorOnlyWhereAPathNeedsASignature(t *testing.T) {
	cache, empty := newCache(t, "/nix/store"), newCache(t, "/nix/store")
	cache.holdSigned(app)
	secretKeyFile := filepath.Join(cache.folder, "nix-cache-info")
	damaged := func() *trust.Keys { return trust.NewKeys([]string{"damaged"}, nil, os.ReadFile) }
	tests := []struct {
		name    string
		request Request
		want    string
	}{
		{"a public key", Request{Caches: []string{cache.address()}, Keys: damaged()}, "public key 1 is not of the form <name>:<key in Base64>"},
		{
			"a secret key file", Request{Caches: []string{cache.address()}, Keys: trust.NewKeys(nil, []string{secretKeyFile}, os.ReadFile)},
			"the secret key file " + secretKeyFile + " does not hold <name>:<64 bytes in Base64>",
		},
		{
			"behind a cache that needs a signature", Request{Caches: []string{cache.address(), cache.address() + "?trusted=1"}, Keys: damaged()},
			"public key 1 is not of the form <name>:<key in Base64>",
		},
		{"no signature is required", Request{Caches: []string{cache.address()}, Keys: damaged(), AcceptUnsigned: true}, ""},
		{"the cache is trusted", Request{Caches: []string{cache.address() + "?trusted=1"}, Keys: damaged()}, ""},
		{"a trusted cache is asked first", Request{Caches: []string{cache.address() + "?trusted=1", cache.address()}, Keys: damaged()}, ""},
		{"no cache that needs a signature holds the path", Request{Caches: []string{empty.address(), cache.address() + "?trusted=1"}, Keys: damaged()}, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.request.StoreDir, test.request.Paths = "/nix/store", []string{cache.in(app)}
			report, err := Run(t.Context(), test.request)
			switch {
			case test.want != "" && (err == nil || err.Error() != test.want):
				t.Errorf("Run() = %+v, %v, want the error %q", report, err, test.want)
			case test.want == "" && (err != nil || len(report.Missing)+len(report.Untrusted)+len(report.Unknown) != 0):
				t.Errorf("Run() = %+v, %v, want a report that is ready", report, err)
			}
		})
	}
}

func TestWithOutputsOnlyNoReferenceIsFollowed(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib)

	report := run(t, Request{
		StoreDir:    "/nix/store",
		Caches:      []string{cache.address()},
		Paths:       []string{cache.in(app), cache.in(other)},
		OutputsOnly: true,
	})
	wantPaths(t, "Missing", report.Missing, cache.in(other))
}

func TestARelativePathStartsInTheWorkingDirectory(t *testing.T) {
	cache := newCache(t, "/nix/store")
	workingDir := t.TempDir()
	if err := os.Symlink(cache.in(app), filepath.Join(workingDir, "result")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cache.in(lib), filepath.Join(workingDir, "unfree")); err != nil {
		t.Fatal(err)
	}

	report := run(t, Request{
		StoreDir:     "/nix/store",
		WorkingDir:   workingDir,
		Caches:       []string{cache.address()},
		Paths:        []string{"./result", cache.in(lib)},
		MayBeMissing: []string{"unfree"},
	})
	wantPaths(t, "Missing", report.Missing, cache.in(app))
	wantPaths(t, "MissingOnPurpose", report.MissingOnPurpose, cache.in(lib))
}

func TestACacheThatDoesNotOpenLeavesAMissingPathUnknown(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib)
	ofAnotherStore := newCache(t, "/gnu/store")

	report := run(t, Request{
		StoreDir:     "/nix/store",
		Caches:       []string{ofAnotherStore.address(), cache.address()},
		Paths:        []string{cache.in(app)},
		MayBeMissing: []string{cache.in(lib)},
	})
	if len(report.Missing)+len(report.MissingOnPurpose) != 0 || len(report.Unknown) != 1 {
		t.Fatalf("Run() = %+v, want one unknown path", report)
	}
	unknown := report.Unknown[0]
	if unknown.Path != cache.in(lib) || !strings.Contains(unknown.Err.Error(), ofAnotherStore.address()) {
		t.Errorf("Unknown = %+v, want %s with an error that names the cache", unknown, cache.in(lib))
	}
}

func TestOneStoreDirectoryServesTheWholeRun(t *testing.T) {
	for _, storeDir := range []storepath.Dir{"/gnu/store", "/"} {
		t.Run(string(storeDir), func(t *testing.T) {
			cache := newCache(t, storeDir)
			cache.hold(app, lib)

			report := run(t, Request{
				StoreDir: storeDir,
				Caches:   []string{cache.address()},
				Paths:    []string{cache.in(app) + "/bin"},
			})
			wantPaths(t, "Missing", report.Missing, cache.in(lib))
		})
	}
}

func TestRunFails(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app)
	inStore := cache.in(app)
	tests := []struct {
		name        string
		request     Request
		wantInError string
	}{
		{"no path", Request{Caches: []string{cache.address()}}, "no path to check"},
		{"no cache", Request{Paths: []string{inStore}}, "no cache to ask"},
		{"a path outside the store", Request{Caches: []string{cache.address()}, Paths: []string{"/tmp/app"}}, `"/tmp/app" is not a store path`},
		{
			"a path that may be missing outside the store",
			Request{Caches: []string{cache.address()}, Paths: []string{inStore}, MayBeMissing: []string{"./result"}},
			`"./result" is not a store path`,
		},
		{
			"a path of another store directory",
			Request{Caches: []string{cache.address()}, Paths: []string{"/gnu/store/" + app}},
			"is not in /nix/store",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.request.StoreDir = "/nix/store"
			report, err := Run(context.Background(), test.request)
			if err == nil || !strings.Contains(err.Error(), test.wantInError) {
				t.Errorf("Run() = %+v, %v, want an error with %q", report, err, test.wantInError)
			}
		})
	}
}

func TestRunStopsWithItsContext(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	report, err := Run(ctx, Request{StoreDir: "/nix/store", AcceptUnsigned: true, Caches: []string{cache.address()}, Paths: []string{cache.in(app)}})
	if err == nil {
		t.Errorf("Run() = %+v, want the error of the context", report)
	}
}
