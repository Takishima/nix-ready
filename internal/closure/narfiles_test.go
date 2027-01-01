package closure

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Takishima/nix-ready/internal/cache"
	"github.com/Takishima/nix-ready/internal/proxy"
	"github.com/Takishima/nix-ready/internal/trust"
	"github.com/Takishima/nix-ready/internal/trust/trusttest"
)

func narFile(baseName string) string {
	return "nar/" + baseName[:32] + ".nar"
}

func (f *fakeCache) holdNAR(baseNames ...string) {
	f.set(func() {
		for _, baseName := range baseNames {
			f.files[narFile(baseName)] = "a NAR file"
		}
	})
}

// newNARWalker takes a path only from a cache that has its NAR file.
func newNARWalker(t *testing.T, policy trust.Policy, roots []string, caches ...*fakeCache) *Walker {
	t.Helper()
	var addresses []string
	for _, fake := range caches {
		addresses = append(addresses, fake.address)
	}
	client := cache.NewClient("/nix/store", "", proxy.Variables{}, policy)
	return NewWalker(client, addresses, storePaths(t, roots...), Options{NARFiles: true})
}

var unsignedIsFine = trust.Policy{AcceptUnsigned: true}

// walkForNARFiles checks the paths without a NAR file, the missing and the unknown paths of one walk.
func walkForNARFiles(t *testing.T, walker *Walker, noNARFile, missingSoFar, unknown []string) Result {
	t.Helper()
	result := walk(t, walker, missingSoFar, unknown)
	var got []string
	for _, path := range result.NoNARFile {
		got = append(got, path.BaseName())
	}
	if !slices.Equal(got, noNARFile) {
		t.Errorf("Walk gave %q as without a NAR file, want %q", got, noNARFile)
	}
	return result
}

func TestAPathWhoseNARFileNoCacheHasIsSetApart(t *testing.T) {
	fake := newFakeCache(t)
	fake.hold(app, zlib, lib)
	fake.hold(lib, glibc)
	fake.hold(zlib)
	fake.hold(glibc)
	fake.holdNAR(app, glibc)
	walker := newNARWalker(t, unsignedIsFine, []string{app}, fake)

	walkForNARFiles(t, walker, []string{lib, zlib}, nil, nil)

	fake.wasAsked(t, cacheInfoFile, narinfoFile(app), narFile(app), narinfoFile(lib), narFile(lib), narinfoFile(zlib), narFile(zlib))
	if held := walker.Held(); held != 1 {
		t.Errorf("Held() = %d, want 1", held)
	}
}

func TestALaterWalkAsksAgainForAPathWithoutItsNARFile(t *testing.T) {
	fake := newFakeCache(t)
	fake.hold(app, lib)
	fake.hold(lib)
	fake.holdNAR(lib)
	walker := newNARWalker(t, unsignedIsFine, []string{app}, fake)
	walkForNARFiles(t, walker, []string{app}, nil, nil)
	fake.wasAsked(t, cacheInfoFile, narinfoFile(app), narFile(app))

	fake.holdNAR(app)
	walkForNARFiles(t, walker, nil, nil, nil)

	fake.wasAsked(t, narinfoFile(app), narFile(app), narinfoFile(lib), narFile(lib))
}

func TestANARFileInALaterCacheIsEnough(t *testing.T) {
	without, with := newFakeCache(t), newFakeCache(t)
	without.hold(app)
	with.hold(app)
	with.holdNAR(app)

	for _, caches := range [][]*fakeCache{{without, with}, {with, without}} {
		walkForNARFiles(t, newNARWalker(t, unsignedIsFine, []string{app}, caches...), nil, nil, nil)
	}

	without.wasAsked(t, cacheInfoFile, narinfoFile(app), narFile(app), cacheInfoFile)
}

// Nix fetches what a narinfo references before it finds that the cache lacks the NAR file.
func TestWhatACacheWithoutTheNARFileReferencesIsNeededToo(t *testing.T) {
	without, with := newFakeCache(t), newFakeCache(t)
	without.hold(app, lib)
	with.hold(app, zlib)
	with.hold(lib)
	with.holdNAR(app, lib)

	walkForNARFiles(t, newNARWalker(t, unsignedIsFine, []string{app}, without, with), nil, []string{zlib}, nil)

	with.wasAsked(t, cacheInfoFile, narinfoFile(app), narFile(app), narinfoFile(lib), narFile(lib), narinfoFile(zlib))

	walkForNARFiles(t, newNARWalker(t, unsignedIsFine, []string{app}, with, without), nil, []string{zlib}, nil)
	without.wasAsked(t, cacheInfoFile, narinfoFile(app), narFile(app), narinfoFile(lib), narinfoFile(zlib), cacheInfoFile, narinfoFile(zlib))
}

func TestANARFileIsAskedOnlyOfACacheThatNixWouldTakeThePathFrom(t *testing.T) {
	keys := trust.NewKeys([]string{trusttest.PublicKey}, nil, os.ReadFile)
	unsigned, signed := newFakeCache(t), newFakeCache(t)
	unsigned.hold(app)
	unsigned.holdNAR(app)
	signed.holdSigned(t, app)

	for _, caches := range [][]*fakeCache{{unsigned, signed}, {signed, unsigned}} {
		result := walkForNARFiles(t, newNARWalker(t, trust.Policy{Keys: keys}, []string{app}, caches...), []string{app}, nil, nil)
		if len(result.Untrusted) != 0 {
			t.Errorf("Walk gave %v as untrusted, want none", result.Untrusted)
		}
	}

	unsigned.wasAsked(t, cacheInfoFile, narinfoFile(app), cacheInfoFile, narinfoFile(app))
}

func TestACacheThatFailsForANARFileIsPassedOver(t *testing.T) {
	damaged, whole := newFakeCache(t), newFakeCache(t)
	damaged.files[narinfoFile(app)] = strings.Replace(narinfo(app, lib), "URL: nar/", "URL: nar /", 1)
	whole.hold(app)
	whole.holdNAR(app)

	result := walkForNARFiles(t, newNARWalker(t, unsignedIsFine, []string{app}, damaged), nil, nil, []string{app})
	want := "the NAR file of " + app[:32] + ".narinfo in " + damaged.address + ": "
	if len(result.Unknown) == 1 && !strings.HasPrefix(result.Unknown[0].Err.Error(), want) {
		t.Errorf("the error is %q, want one that starts with %q", result.Unknown[0].Err, want)
	}

	walkForNARFiles(t, newNARWalker(t, unsignedIsFine, []string{app}, damaged, whole), nil, []string{lib}, nil)
	walkForNARFiles(t, newNARWalker(t, unsignedIsFine, []string{app}, whole, damaged), nil, nil, nil)
}

func TestAURLAtWhichNixAbortsEndsTheLookupOfThePath(t *testing.T) {
	aborting, whole := newFakeCache(t), newFakeCache(t)
	aborting.files[narinfoFile(app)] = strings.Replace(narinfo(app), "URL: nar/", "URL: https:nar/", 1)
	whole.hold(app)
	whole.holdNAR(app)

	walkForNARFiles(t, newNARWalker(t, unsignedIsFine, []string{app}, aborting, whole), nil, nil, []string{app})

	whole.wasAsked(t, cacheInfoFile)
}

func TestAPathWithoutItsNARFileIsUnknownWhenAnotherCacheFails(t *testing.T) {
	without, failing := newFakeCache(t), newFakeCache(t)
	without.hold(app)
	failing.refuses = true

	for _, caches := range [][]*fakeCache{{without, failing}, {failing, without}} {
		walkForNARFiles(t, newNARWalker(t, unsignedIsFine, []string{app}, caches...), nil, nil, []string{app})
	}
}

func TestPathsWithoutANARFileAreInTheOrderOfBaseNames(t *testing.T) {
	roots := numbered(4 * cache.MaxParallelRequests)
	fake := newFakeCache(t)
	for _, root := range roots {
		fake.hold(root)
	}

	walkForNARFiles(t, newNARWalker(t, unsignedIsFine, roots, fake), roots, nil, nil)
}
