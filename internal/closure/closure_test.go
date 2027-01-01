package closure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Takishima/nix-ready/internal/cache"
	"github.com/Takishima/nix-ready/internal/proxy"
	"github.com/Takishima/nix-ready/internal/storepath"
	"github.com/Takishima/nix-ready/internal/trust"
)

const (
	app   = "00000000000000000000000000000001-app"
	lib   = "00000000000000000000000000000002-lib"
	glibc = "00000000000000000000000000000003-glibc"
	zlib  = "00000000000000000000000000000004-zlib"

	cacheInfoFile = "nix-cache-info"
	cacheInfo     = "StoreDir: /nix/store\n"
)

func narinfoFile(baseName string) string {
	return baseName[:32] + ".narinfo"
}

func narinfo(baseName string, references ...string) string {
	return "StorePath: /nix/store/" + baseName + "\n" +
		"URL: nar/" + baseName[:32] + ".nar\n" +
		"NarHash: sha256:0hk5p0nnk6ma30l7d8c91gj2az9db0nw5yxzj4g7y8bi4ar916b6\n" +
		"NarSize: 1\n" +
		"References: " + strings.Join(references, " ") + "\n"
}

// fakeCache serves the files a test gives it, and records which files it is asked for.
type fakeCache struct {
	address string

	mu      sync.Mutex
	files   map[string]string
	refuses bool
	// before runs for every request for a narinfo, before the answer.
	before func(*http.Request)
	asked  []string
}

func newFakeCache(t *testing.T) *fakeCache {
	t.Helper()
	fake := &fakeCache{files: map[string]string{cacheInfoFile: cacheInfo}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	fake.address = server.URL
	return fake
}

func (f *fakeCache) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	file := strings.TrimPrefix(r.URL.Path, "/")
	f.mu.Lock()
	before := f.before
	f.mu.Unlock()
	if before != nil && file != cacheInfoFile {
		before(r)
	}
	f.mu.Lock()
	f.asked = append(f.asked, file)
	content, found := f.files[file]
	refuses := f.refuses && file != cacheInfoFile
	f.mu.Unlock()
	switch {
	case refuses:
		w.WriteHeader(http.StatusUnauthorized)
	case !found:
		http.NotFound(w, r)
	default:
		io.WriteString(w, content)
	}
}

func (f *fakeCache) hold(baseName string, references ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[narinfoFile(baseName)] = narinfo(baseName, references...)
}

func (f *fakeCache) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// wasAsked checks which files the cache was asked for since the last call, in any order.
func (f *fakeCache) wasAsked(t *testing.T, files ...string) {
	t.Helper()
	f.mu.Lock()
	asked := f.asked
	f.asked = nil
	f.mu.Unlock()
	slices.Sort(asked)
	slices.Sort(files)
	if !slices.Equal(asked, files) {
		t.Errorf("%s was asked for %q, want %q", f.address, asked, files)
	}
}

func newWalker(t *testing.T, outputsOnly bool, roots []string, caches ...*fakeCache) *Walker {
	t.Helper()
	var addresses []string
	for _, fake := range caches {
		addresses = append(addresses, fake.address)
	}
	client := cache.NewClient("/nix/store", "", proxy.Variables{}, trust.Policy{AcceptUnsigned: true})
	return NewWalker(client, addresses, storePaths(t, roots...), Options{OutputsOnly: outputsOnly})
}

func storePaths(t *testing.T, baseNames ...string) []storepath.Path {
	t.Helper()
	var paths []storepath.Path
	for _, baseName := range baseNames {
		path, err := storepath.ParseBaseName(baseName)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return paths
}

// walk checks the result of one walk against base names in the order it should have.
func walk(t *testing.T, walker *Walker, missingSoFar, unknown []string) Result {
	t.Helper()
	result, err := walker.Walk(t.Context())
	if err != nil {
		t.Errorf("Walk gave the error %v", err)
	}
	var gotMissing, gotUnknown []string
	for _, path := range result.MissingSoFar {
		gotMissing = append(gotMissing, path.BaseName())
	}
	for _, failure := range result.Unknown {
		gotUnknown = append(gotUnknown, failure.Path.BaseName())
	}
	if !slices.Equal(gotMissing, missingSoFar) || !slices.Equal(gotUnknown, unknown) {
		t.Errorf("Walk gave %q as missing so far and %q as unknown, want %q and %q", gotMissing, gotUnknown, missingSoFar, unknown)
	}
	return result
}

func TestAPrivateCacheHoldsOnlyWhatAPublicOneLacks(t *testing.T) {
	public, private := newFakeCache(t), newFakeCache(t)
	public.hold(glibc)
	public.hold(zlib, glibc)
	private.hold(app, lib, glibc)
	private.hold(lib, zlib)
	walker := newWalker(t, false, []string{app}, public, private)

	walk(t, walker, nil, nil)

	public.wasAsked(t, cacheInfoFile, narinfoFile(app), narinfoFile(lib), narinfoFile(glibc), narinfoFile(zlib))
	private.wasAsked(t, cacheInfoFile, narinfoFile(app), narinfoFile(lib))
}

func TestAMissingDependency(t *testing.T) {
	fake := newFakeCache(t)
	fake.hold(app, lib, glibc)
	walker := newWalker(t, false, []string{app}, fake)

	walk(t, walker, []string{lib, glibc}, nil)

	fake.wasAsked(t, cacheInfoFile, narinfoFile(app), narinfoFile(lib), narinfoFile(glibc))
}

func TestCachesAreAskedInTheOrderOfNix(t *testing.T) {
	tests := []struct {
		name             string
		firstCacheInfo   string
		secondCacheInfo  string
		secondIsAskedFor bool
	}{
		{name: "the lower priority first", firstCacheInfo: "Priority: 20\n", secondCacheInfo: "Priority: 10\n", secondIsAskedFor: true},
		{name: "no priority before any above zero", firstCacheInfo: "Priority: 10\n", secondCacheInfo: cacheInfo, secondIsAskedFor: true},
		{name: "the order given at one priority", firstCacheInfo: "Priority: 10\n", secondCacheInfo: "Priority: 10\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, second := newFakeCache(t), newFakeCache(t)
			first.files[cacheInfoFile], second.files[cacheInfoFile] = tt.firstCacheInfo, tt.secondCacheInfo
			first.hold(app)
			second.hold(app)
			walker := newWalker(t, false, []string{app}, first, second)

			walk(t, walker, nil, nil)

			asked, notAsked := first, second
			if tt.secondIsAskedFor {
				asked, notAsked = second, first
			}
			asked.wasAsked(t, cacheInfoFile, narinfoFile(app))
			notAsked.wasAsked(t, cacheInfoFile)
		})
	}
}

func TestACacheGivenTwiceIsAskedOnce(t *testing.T) {
	fake := newFakeCache(t)
	walker := newWalker(t, false, []string{app}, fake, fake)

	walk(t, walker, []string{app}, nil)

	fake.wasAsked(t, cacheInfoFile, narinfoFile(app))
}

func TestALaterWalkAsksOnlyForWhatWasMissing(t *testing.T) {
	public, private := newFakeCache(t), newFakeCache(t)
	public.hold(glibc)
	private.hold(app, lib, glibc)
	walker := newWalker(t, false, []string{app}, public, private)

	walk(t, walker, []string{lib}, nil)
	public.wasAsked(t, cacheInfoFile, narinfoFile(app), narinfoFile(lib), narinfoFile(glibc))
	private.wasAsked(t, cacheInfoFile, narinfoFile(app), narinfoFile(lib))

	walk(t, walker, []string{lib}, nil)
	public.wasAsked(t, narinfoFile(lib))
	private.wasAsked(t, narinfoFile(lib))

	private.hold(lib, glibc, zlib)
	walk(t, walker, []string{zlib}, nil)
	public.wasAsked(t, narinfoFile(lib), narinfoFile(zlib))
	private.wasAsked(t, narinfoFile(lib), narinfoFile(zlib))

	public.hold(zlib)
	walk(t, walker, nil, nil)
	public.wasAsked(t, narinfoFile(zlib))
	private.wasAsked(t)

	walk(t, walker, nil, nil)
	public.wasAsked(t)
	private.wasAsked(t)
}

func TestAPathIsAskedForOnce(t *testing.T) {
	fake := newFakeCache(t)
	fake.hold(app, app, lib, glibc)
	fake.hold(lib, app, glibc, lib)
	fake.hold(glibc, glibc)
	walker := newWalker(t, false, []string{app, lib, app}, fake)

	walk(t, walker, nil, nil)

	fake.wasAsked(t, cacheInfoFile, narinfoFile(app), narinfoFile(lib), narinfoFile(glibc))
}

func TestACacheThatFails(t *testing.T) {
	tests := []struct {
		name            string
		failingIsFirst  bool
		otherHoldsLib   bool
		unknown         []string
		failingWasAsked []string
	}{
		{name: "before a cache that holds the path", failingIsFirst: true, otherHoldsLib: true, failingWasAsked: []string{app}},
		{name: "after a cache that holds the path", otherHoldsLib: true},
		{name: "before a cache that lacks the path", failingIsFirst: true, unknown: []string{lib}, failingWasAsked: []string{app}},
		{name: "after a cache that lacks the path", unknown: []string{lib}, failingWasAsked: []string{lib}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failing, other := newFakeCache(t), newFakeCache(t)
			failing.refuses = true
			other.hold(app, lib)
			if tt.otherHoldsLib {
				other.hold(lib)
			}
			caches := []*fakeCache{other, failing}
			if tt.failingIsFirst {
				slices.Reverse(caches)
			}
			walker := newWalker(t, false, []string{app}, caches...)

			result := walk(t, walker, nil, tt.unknown)

			for _, failure := range result.Unknown {
				if message := failure.Err.Error(); !strings.Contains(message, "HTTP status 401") || !strings.Contains(message, failing.address) {
					t.Errorf("the error for %s is %q", failure.Path.BaseName(), message)
				}
			}
			asked := []string{cacheInfoFile}
			for _, baseName := range tt.failingWasAsked {
				asked = append(asked, narinfoFile(baseName))
			}
			failing.wasAsked(t, asked...)
		})
	}
}

// A narinfo that cannot be read is an error about one file: the cache is asked again at once.
func TestAnErrorIsNotRemembered(t *testing.T) {
	first, second := newFakeCache(t), newFakeCache(t)
	unreadable := func(fake *fakeCache, baseNames ...string) {
		fake.set(func() {
			for _, baseName := range baseNames {
				fake.files[narinfoFile(baseName)] = "unreadable"
			}
		})
	}
	unreadable(first, app, lib)
	unreadable(second, app, lib)
	walker := newWalker(t, false, []string{app, lib}, first, second)

	result := walk(t, walker, nil, []string{app, lib})
	for _, failure := range result.Unknown {
		for _, fake := range []*fakeCache{first, second} {
			if !strings.Contains(failure.Err.Error(), fake.address) {
				t.Errorf("the error for %s does not name %s: %v", failure.Path.BaseName(), fake.address, failure.Err)
			}
		}
	}

	first.hold(app)
	first.set(func() { delete(first.files, narinfoFile(lib)) })
	walk(t, walker, nil, []string{lib})

	second.set(func() { delete(second.files, narinfoFile(lib)) })
	walk(t, walker, []string{lib}, nil)
}

func TestACacheThatCannotBeOpened(t *testing.T) {
	broken, other := newFakeCache(t), newFakeCache(t)
	broken.set(func() { delete(broken.files, cacheInfoFile) })
	broken.hold(lib)
	other.hold(app, lib, glibc)
	walker := newWalker(t, false, []string{app}, broken, other)

	result := walk(t, walker, nil, []string{lib, glibc})
	for _, failure := range result.Unknown {
		if message := failure.Err.Error(); !strings.Contains(message, broken.address+" has no "+cacheInfoFile) {
			t.Errorf("the error for %s is %q", failure.Path.BaseName(), message)
		}
	}
	broken.wasAsked(t, cacheInfoFile)

	broken.set(func() { broken.files[cacheInfoFile] = cacheInfo })
	walk(t, walker, []string{glibc}, nil)
	broken.wasAsked(t, cacheInfoFile, narinfoFile(lib), narinfoFile(glibc))

	walk(t, walker, []string{glibc}, nil)
	broken.wasAsked(t, narinfoFile(glibc))
}

func TestOutputsOnlyFollowsNoReference(t *testing.T) {
	fake := newFakeCache(t)
	fake.hold(app, lib)
	walker := newWalker(t, true, []string{app, zlib}, fake)

	walk(t, walker, []string{zlib}, nil)

	fake.wasAsked(t, cacheInfoFile, narinfoFile(app), narinfoFile(zlib))
}

func heapInUse() uint64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

func TestTheWalkerKeepsNoNarinfoInMemory(t *testing.T) {
	const narinfoSize = 1 << 18
	roots := numbered(100)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file := strings.TrimPrefix(r.URL.Path, "/")
		root, isRoot := strings.CutSuffix(file, "000.narinfo")
		switch {
		case file == cacheInfoFile:
			io.WriteString(w, cacheInfo)
		case isRoot:
			dependency := root + "001-dependency"
			io.WriteString(w, narinfo(root+"000-root", dependency)+"Padding: "+strings.Repeat("x", narinfoSize)+"\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := cache.NewClient("/nix/store", "", proxy.Variables{}, trust.Policy{AcceptUnsigned: true})
	walker := NewWalker(client, []string{server.URL}, storePaths(t, roots...), Options{})
	before := heapInUse()

	result, err := walker.Walk(t.Context())

	if err != nil || len(result.MissingSoFar) != len(roots) {
		t.Fatalf("Walk gave %d paths as missing so far and the error %v", len(result.MissingSoFar), err)
	}
	if kept := int64(heapInUse() - before); kept > int64(len(roots))*narinfoSize/4 {
		t.Errorf("after the walk %d more bytes are in use, with %d narinfos of %d bytes read", kept, len(roots), narinfoSize)
	}
	runtime.KeepAlive(walker)
}

func TestTheResultIsInTheOrderOfBaseNames(t *testing.T) {
	roots := numbered(4 * cache.MaxParallelRequests)
	empty, failing := newFakeCache(t), newFakeCache(t)
	failing.refuses = true

	walk(t, newWalker(t, false, roots, empty), roots, nil)
	walk(t, newWalker(t, false, roots, failing), nil, roots)
}

// numbered gives count root paths whose hashes end in 000.
func numbered(count int) []string {
	var baseNames []string
	for i := range count {
		baseNames = append(baseNames, fmt.Sprintf("%029d000-root", i))
	}
	return baseNames
}

// The bubble fails when a goroutine is still blocked at its end.
func TestWalkStopsWhenCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		roots := numbered(4 * cache.MaxParallelRequests)
		ctx, cancel := context.WithCancel(t.Context())
		fake := newFakeCache(t)
		fake.before = func(r *http.Request) {
			cancel()
			<-r.Context().Done()
		}
		walker := newWalker(t, false, roots, fake)

		if _, err := walker.Walk(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Walk gave the error %v", err)
		}

		fake.set(func() { fake.before = nil })
		walk(t, walker, roots, nil)
	})
}

func TestHeldCountsWhatEveryWalkFoundAlsoOneThatWasCutOff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	fake := newFakeCache(t)
	fake.hold(app, lib)
	fake.before = func(r *http.Request) {
		if strings.HasSuffix(r.URL.Path, narinfoFile(glibc)) {
			cancel()
			<-r.Context().Done()
		}
	}
	walker := newWalker(t, false, []string{app, zlib}, fake)
	wantHeld := func(want int) {
		t.Helper()
		if held := walker.Held(); held != want {
			t.Errorf("Held() = %d, want %d", held, want)
		}
	}

	wantHeld(0)
	walk(t, walker, []string{lib, zlib}, nil)
	wantHeld(1)

	fake.hold(lib, glibc)
	if _, err := walker.Walk(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Walk gave the error %v", err)
	}
	wantHeld(2)

	fake.set(func() { fake.before = nil })
	walk(t, walker, []string{glibc, zlib}, nil)
	wantHeld(2)
}

func TestTheLimitOnParallelRequestsHoldsAcrossCaches(t *testing.T) {
	const (
		lookups    = 2 * 3 * cache.MaxParallelRequests
		lookupWait = 10 * time.Second
	)
	roots := numbered(lookups / 2)
	var (
		mu             sync.Mutex
		inFlight, peak int
	)
	type gate struct{ arrived, release chan struct{} }
	atFirst := gate{make(chan struct{}, lookups), make(chan struct{})}
	atSecond := gate{make(chan struct{}, lookups), make(chan struct{})}
	hold := func(at gate) func(*http.Request) {
		return func(*http.Request) {
			mu.Lock()
			inFlight++
			peak = max(peak, inFlight)
			mu.Unlock()
			at.arrived <- struct{}{}
			<-at.release
			mu.Lock()
			inFlight--
			mu.Unlock()
		}
	}
	first, second := newFakeCache(t), newFakeCache(t)
	first.before, second.before = hold(atFirst), hold(atSecond)
	for _, root := range roots {
		second.hold(root)
	}
	walker := newWalker(t, false, roots, first, second)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		result, err := walker.Walk(ctx)
		if unfound := len(result.MissingSoFar) + len(result.Unknown); ctx.Err() == nil && (err != nil || unfound != 0) {
			t.Errorf("Walk did not find %d paths and gave the error %v", unfound, err)
		}
	}()
	seen, heldAtFirst := 0, 0
	awaitLookup := func() {
		select {
		case <-atFirst.arrived:
			heldAtFirst++
		case <-atSecond.arrived:
		case <-time.After(lookupWait):
			cancel()
			close(atFirst.release)
			close(atSecond.release)
			<-ended
			t.Fatalf("the caches saw %d of %d lookups, and then none for %v", seen, lookups, lookupWait)
		}
		seen++
	}
	for range cache.MaxParallelRequests {
		awaitLookup()
	}
	for range lookups - cache.MaxParallelRequests {
		// A path is asked for in the second cache only once the first has answered.
		// Released from the second, the last lookups could wait on one held in the first.
		if heldAtFirst > 0 {
			heldAtFirst--
			atFirst.release <- struct{}{}
		} else {
			atSecond.release <- struct{}{}
		}
		awaitLookup()
	}
	close(atFirst.release)
	close(atSecond.release)
	<-ended

	if peak != cache.MaxParallelRequests {
		t.Errorf("the caches saw %d requests at once, want %d", peak, cache.MaxParallelRequests)
	}
}
