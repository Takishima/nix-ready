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

// newStrictWalker takes a path only with a signature by the key of trusttest.
func newStrictWalker(t *testing.T, roots []string, caches ...*fakeCache) *Walker {
	t.Helper()
	keys := trust.NewKeys([]string{trusttest.PublicKey}, nil, os.ReadFile)
	var addresses []string
	for _, fake := range caches {
		addresses = append(addresses, fake.address)
	}
	client := cache.NewClient("/nix/store", "", proxy.Variables{}, trust.Policy{Keys: keys})
	return NewWalker(client, addresses, storePaths(t, roots...), Options{})
}

func (f *fakeCache) holdSigned(t *testing.T, baseName string, references ...string) {
	t.Helper()
	signed := trusttest.Sign(t, "/nix/store", narinfo(baseName, references...))
	f.set(func() { f.files[narinfoFile(baseName)] = signed })
}

// walkStrictly checks the untrusted and the unknown paths of one walk, which finds none missing.
func walkStrictly(t *testing.T, walker *Walker, untrusted, unknown []string) Result {
	t.Helper()
	result := walk(t, walker, nil, unknown)
	var got []string
	for _, path := range result.Untrusted {
		got = append(got, path.BaseName())
	}
	if !slices.Equal(got, untrusted) {
		t.Errorf("Walk gave %q as untrusted, want %q", got, untrusted)
	}
	return result
}

func TestAPathThatNoTrustedKeySignedIsUntrusted(t *testing.T) {
	fake := newFakeCache(t)
	fake.holdSigned(t, app, zlib, lib)
	fake.hold(lib, glibc)
	fake.hold(zlib)
	walker := newStrictWalker(t, []string{app}, fake)

	walkStrictly(t, walker, []string{lib, zlib}, nil)

	fake.wasAsked(t, cacheInfoFile, narinfoFile(app), narinfoFile(lib), narinfoFile(zlib))
	if held := walker.Held(); held != 1 {
		t.Errorf("Held() = %d, want 1", held)
	}
}

func TestASignatureInALaterCacheIsEnough(t *testing.T) {
	unsigned, signed := newFakeCache(t), newFakeCache(t)
	unsigned.hold(app)
	signed.holdSigned(t, app)
	walker := newStrictWalker(t, []string{app}, unsigned, signed)

	walkStrictly(t, walker, nil, nil)

	unsigned.wasAsked(t, cacheInfoFile, narinfoFile(app))
	signed.wasAsked(t, cacheInfoFile, narinfoFile(app))
}

func TestALaterWalkAsksAgainForAnUntrustedPath(t *testing.T) {
	fake := newFakeCache(t)
	fake.hold(app, lib)
	walker := newStrictWalker(t, []string{app}, fake)
	walkStrictly(t, walker, []string{app}, nil)
	fake.wasAsked(t, cacheInfoFile, narinfoFile(app))

	fake.holdSigned(t, app, lib)
	fake.holdSigned(t, lib)
	walkStrictly(t, walker, nil, nil)

	fake.wasAsked(t, narinfoFile(app), narinfoFile(lib))
}

func TestAnUntrustedPathIsUnknownWhenAnotherCacheFails(t *testing.T) {
	unsigned, failing := newFakeCache(t), newFakeCache(t)
	unsigned.hold(app)
	failing.refuses = true

	for _, caches := range [][]*fakeCache{{unsigned, failing}, {failing, unsigned}} {
		walkStrictly(t, newStrictWalker(t, []string{app}, caches...), nil, []string{app})
	}
}

func TestUntrustedPathsAreInTheOrderOfBaseNames(t *testing.T) {
	roots := numbered(4 * cache.MaxParallelRequests)
	fake := newFakeCache(t)
	for _, root := range roots {
		fake.hold(root)
	}

	walkStrictly(t, newStrictWalker(t, roots, fake), roots, nil)
}

func TestAnErrorThatStopsNixEndsTheLookupOfThePath(t *testing.T) {
	damaged, signed := newFakeCache(t), newFakeCache(t)
	keyName, _, _ := strings.Cut(trusttest.PublicKey, ":")
	damaged.files[narinfoFile(app)] = narinfo(app) + "Sig: " + keyName + ":AAAA\n"
	signed.holdSigned(t, app)

	result := walkStrictly(t, newStrictWalker(t, []string{app}, damaged, signed), nil, []string{app})

	want := narinfoFile(app) + " in " + damaged.address + ": the signature by the key "
	if len(result.Unknown) == 1 && !strings.HasPrefix(result.Unknown[0].Err.Error(), want) {
		t.Errorf("the error is %q, want one that starts with %q", result.Unknown[0].Err, want)
	}
	signed.wasAsked(t, cacheInfoFile)

	walkStrictly(t, newStrictWalker(t, []string{app}, signed, damaged), nil, nil)
	damaged.wasAsked(t, cacheInfoFile, narinfoFile(app), cacheInfoFile)
}
