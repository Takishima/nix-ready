package cache

import (
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	"github.com/Takishima/nix-ready/internal/proxy"
	"github.com/Takishima/nix-ready/internal/storepath"
	"github.com/Takishima/nix-ready/internal/trust"
)

const (
	hash         = "0123456789abcdfghijklmnpqrsvwxyz"
	baseName     = hash + "-hello-2.12.1"
	narinfoFile  = hash + ".narinfo"
	storeDirLine = "StoreDir: /nix/store\n"
	narinfoRest  = "URL: nar/hello.nar.xz\n" +
		"NarHash: sha256:0hk5p0nnk6ma30l7d8c91gj2az9db0nw5yxzj4g7y8bi4ar916b6\n" +
		"NarSize: 279592\n"
	helloNarinfo = "StorePath: /nix/store/" + baseName + "\n" + narinfoRest
)

func storePath(t *testing.T, baseName string) storepath.Path {
	t.Helper()
	path, err := storepath.ParseBaseName(baseName)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// withCacheInfo answers for nix-cache-info itself and hands every other request to narinfos.
func withCacheInfo(narinfos http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/"+cacheInfoFile) {
			io.WriteString(w, storeDirLine)
			return
		}
		narinfos(w, r)
	})
}

func fakeCache(t *testing.T, narinfos http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(withCacheInfo(narinfos))
	t.Cleanup(server.Close)
	return server
}

// hangUp closes the connection without an answer. A closed port would not do: another
// test may be given it.
func hangUp(http.ResponseWriter, *http.Request) {
	panic(http.ErrAbortHandler)
}

func respond(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

// moved sends a request for the narinfo on to another path of the cache, which holds it.
func moved(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/"+narinfoFile {
			w.Header().Set("Location", "/moved")
			w.WriteHeader(status)
			return
		}
		io.WriteString(w, helloNarinfo)
	}
}

// encoded sends body with one Content-Encoding line for each of encodings.
func encoded(body string, encodings ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Content-Encoding"] = encodings
		io.WriteString(w, body)
	}
}

type compressor func(io.Writer) io.WriteCloser

func gzipped(w io.Writer) io.WriteCloser  { return gzip.NewWriter(w) }
func zlibbed(w io.Writer) io.WriteCloser  { return zlib.NewWriter(w) }
func brotlied(w io.Writer) io.WriteCloser { return brotli.NewWriter(w) }

func deflated(w io.Writer) io.WriteCloser {
	writer, _ := flate.NewWriter(w, flate.DefaultCompression)
	return writer
}

func zstded(w io.Writer) io.WriteCloser {
	writer, _ := zstd.NewWriter(w)
	return writer
}

// compress encodes content with each step in turn, as a server that names them in that order.
func compress(content string, steps ...compressor) string {
	for _, step := range steps {
		var encoded strings.Builder
		writer := step(&encoded)
		io.WriteString(writer, content)
		writer.Close()
		content = encoded.String()
	}
	return content
}

// zstdFrame holds content unpacked, in a frame that asks for a window of 2^windowLog bytes.
func zstdFrame(content string, windowLog int) string {
	block := len(content)<<3 | 1
	header := []byte{0x28, 0xb5, 0x2f, 0xfd, 0, byte(windowLog-10) << 3, byte(block), byte(block >> 8), byte(block >> 16)}
	return string(header) + content
}

func clientWithoutWaits(netrcFile string) (*Client, *[]time.Duration) {
	return withoutWaits(NewClient("/nix/store", netrcFile, proxy.Variables{}, trust.Policy{}))
}

func withoutWaits(client *Client) (*Client, *[]time.Duration) {
	var delays []time.Duration
	client.sleep = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		return nil
	}
	return client, &delays
}

func open(t *testing.T, client *Client, address string) *Cache {
	t.Helper()
	cache, err := client.Open(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	return cache
}

func writeFile(t *testing.T, folder, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLookup(t *testing.T) {
	tests := []struct {
		name    string
		answer  http.HandlerFunc
		found   bool
		failure string
	}{
		{name: "a narinfo", answer: respond(200, helloNarinfo), found: true},
		{name: "a narinfo sent as gzip", answer: encoded(compress(helloNarinfo, gzipped), "gzip"), found: true},
		{name: "a narinfo sent as identity", answer: encoded(helloNarinfo, "identity"), found: true},
		{name: "a narinfo sent as x-gzip", answer: encoded(compress(helloNarinfo, gzipped), "x-gzip"), found: true},
		{name: "a narinfo sent as deflate", answer: encoded(compress(helloNarinfo, zlibbed), "deflate"), found: true},
		{
			name:   "a narinfo sent as deflate without the zlib header",
			answer: encoded(compress(helloNarinfo, deflated), "deflate"),
			found:  true,
		},
		{
			name:   "deflate without the zlib header and four bytes after it",
			answer: encoded(compress(helloNarinfo, deflated)+"more", "deflate"),
			found:  true,
		},
		{name: "a narinfo sent as br", answer: encoded(compress(helloNarinfo, brotlied), "br"), found: true},
		{name: "a narinfo sent as zstd", answer: encoded(compress(helloNarinfo, zstded), "zstd"), found: true},
		{name: "zstd with the largest window that Nix takes", answer: encoded(zstdFrame(helloNarinfo, 27), "zstd"), found: true},
		{
			name:   "a narinfo encoded five times, named on two lines",
			answer: encoded(compress(helloNarinfo, zstded, brotlied, zlibbed, gzipped), "ZSTD, br", ",deflate ,, gzip, none"),
			found:  true,
		},
		{
			name: "a cache that answers only who takes the encodings of Nix",
			answer: func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Accept-Encoding") != "deflate, gzip, br, zstd" {
					w.WriteHeader(http.StatusNotAcceptable)
					return
				}
				io.WriteString(w, helloNarinfo)
			},
			found: true,
		},
		{
			name: "a narinfo that names another address",
			answer: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/"+narinfoFile {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Location", "/moved")
				io.WriteString(w, helloNarinfo)
			},
			found: true,
		},
		{name: "a narinfo behind a 300", answer: moved(300), found: true},
		{name: "a narinfo behind a 302", answer: moved(302), found: true},
		{name: "a narinfo behind a 399", answer: moved(399), found: true},
		{name: "404", answer: respond(404, "not here")},
		{name: "410", answer: respond(410, "")},
		{name: "403", answer: respond(403, "")},
		{name: "a narinfo for another path with the same hash", answer: respond(200, "StorePath: /nix/store/"+hash+"-other-1.0\n"+narinfoRest)},
		{name: "302 without an address", answer: respond(302, ""), failure: "HTTP status 302"},
		{name: "400", answer: respond(400, ""), failure: "HTTP status 400"},
		{name: "401", answer: respond(401, ""), failure: "HTTP status 401"},
		{name: "407", answer: respond(407, ""), failure: "HTTP status 407"},
		{name: "501", answer: respond(501, ""), failure: "HTTP status 501"},
		{name: "505", answer: respond(505, ""), failure: "HTTP status 505"},
		{name: "511", answer: respond(511, ""), failure: "HTTP status 511"},
		{name: "a file that is no narinfo", answer: respond(200, "<html>"), failure: narinfoFile},
		{name: "an encoding that Nix does not decode", answer: encoded(helloNarinfo, "bzip2"), failure: `Content-Encoding "bzip2"`},
		{name: "a body that is not in its encoding", answer: encoded(helloNarinfo, "gzip"), failure: `Content-Encoding "gzip"`},
		{name: "an encoding with a name of a kilobyte", answer: encoded(helloNarinfo, strings.Repeat("x", 1000)), failure: `Content-Encoding "` + strings.Repeat("x", 64) + `"...`},
		{
			name:    "six encodings",
			answer:  encoded(helloNarinfo, "none, none, none, none, none, none"),
			failure: "6 encodings",
		},
		{
			name:    "a narinfo split over two gzip members",
			answer:  encoded(compress(helloNarinfo[:40], gzipped)+compress(helloNarinfo[40:], gzipped), "gzip"),
			failure: `Content-Encoding "gzip"`,
		},
		{
			name:    "gzip with a byte after its end",
			answer:  encoded(compress(helloNarinfo, gzipped)+"x", "gzip"),
			failure: "bytes follow",
		},
		{
			name:    "deflate with a byte after its end",
			answer:  encoded(compress(helloNarinfo, zlibbed)+"x", "deflate"),
			failure: "bytes follow",
		},
		{
			name:    "deflate without the zlib header and five bytes after it",
			answer:  encoded(compress(helloNarinfo, deflated)+"more!", "deflate"),
			failure: "bytes follow",
		},
		{
			name:    "zstd with a larger window than Nix takes",
			answer:  encoded(zstdFrame(helloNarinfo, 28), "zstd"),
			failure: `Content-Encoding "zstd"`,
		},
		{
			name:    "gzip that decodes to more than the size limit",
			answer:  encoded(compress(strings.Repeat("x", maxFileSize+1), gzipped), "gzip"),
			failure: "larger than",
		},
		{
			name:    "zstd that decodes to more than the size limit",
			answer:  encoded(compress(strings.Repeat("x", maxFileSize+1), zstded), "zstd"),
			failure: "larger than",
		},
		{name: "a file over the size limit", answer: respond(200, strings.Repeat("x", maxFileSize+1)), failure: "larger than"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := fakeCache(t, tt.answer)
			client, delays := clientWithoutWaits("")
			path := storePath(t, baseName)

			info, found, err := open(t, client, server.URL).Lookup(t.Context(), path)

			if found != tt.found || (err != nil) != (tt.failure != "") {
				t.Fatalf("Lookup gave found %v and the error %v", found, err)
			}
			if found && (info.StorePath != path || info.URL != "nar/hello.nar.xz") {
				t.Errorf("Lookup gave the narinfo of %s with the URL %q", info.StorePath, info.URL)
			}
			if err != nil && !(strings.Contains(err.Error(), tt.failure) && strings.Contains(err.Error(), server.URL)) {
				t.Errorf("the error %q names neither %q nor the cache", err, tt.failure)
			}
			if len(*delays) != 0 {
				t.Errorf("Lookup tried again %d times", len(*delays))
			}
		})
	}
}

func TestOpenReadsCacheInfo(t *testing.T) {
	tests := []struct {
		name    string
		answer  http.HandlerFunc
		failure string
	}{
		{name: "the store directory", answer: respond(200, storeDirLine)},
		{name: "blanks and CRLF", answer: respond(200, "StoreDir:   /nix/store \r\nPriority: 40\r\n")},
		{name: "sent as br", answer: encoded(compress(storeDirLine, brotlied), "br")},
		{name: "empty, under an encoding that Nix does not decode", answer: encoded("", "bzip2")},
		{name: "no StoreDir line", answer: respond(200, "")},
		{name: "another store directory", answer: respond(200, "StoreDir: /gnu/store\n"), failure: `"/gnu/store"`},
		{name: "a slash after the store directory", answer: respond(200, "StoreDir: /nix/store/\n"), failure: `"/nix/store/"`},
		{name: "a second StoreDir line", answer: respond(200, storeDirLine+"StoreDir: /gnu/store\n"), failure: `"/gnu/store"`},
		{name: "a store directory of a megabyte", answer: respond(200, "StoreDir: /"+strings.Repeat("a", 1<<20)+"\n"), failure: `"/` + strings.Repeat("a", 63) + `"...`},
		{name: "404", answer: respond(404, ""), failure: "not a binary cache"},
		{name: "410", answer: respond(410, ""), failure: "not a binary cache"},
		{name: "403", answer: respond(403, ""), failure: "refuses"},
		{name: "401", answer: respond(401, ""), failure: "HTTP status 401"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.answer)
			t.Cleanup(server.Close)
			client, _ := clientWithoutWaits("")

			_, err := client.Open(t.Context(), server.URL)

			if (err != nil) != (tt.failure != "") {
				t.Fatalf("Open gave the error %v", err)
			}
			if err != nil && !(strings.Contains(err.Error(), tt.failure) && strings.Contains(err.Error(), server.URL)) {
				t.Errorf("the error %q names neither %q nor the cache", err, tt.failure)
			}
		})
	}
}

func TestOpenReadsThePriority(t *testing.T) {
	tests := []struct {
		name      string
		cacheInfo string
		query     string
		priority  int
		failure   string
	}{
		{name: "no line", cacheInfo: storeDirLine},
		{name: "a line", cacheInfo: storeDirLine + "Priority: 40\n", priority: 40},
		{name: "text after the number", cacheInfo: "Priority: 40 as cache.nixos.org\n", priority: 40},
		{name: "a sign", cacheInfo: "Priority: -5\r\n", priority: -5},
		{name: "a sign after the number", cacheInfo: "Priority: 40-50\n", priority: 40},
		{name: "two lines", cacheInfo: "Priority: 40\nPriority: +30\n", priority: 30},
		{name: "another case", cacheInfo: "priority: 40\n"},
		{name: "a blank before the name", cacheInfo: " Priority: 40\n"},
		{name: "no colon", cacheInfo: "Priority\n"},
		{name: "no number", cacheInfo: "Priority: high\n", failure: `its Priority "high"`},
		{name: "two signs", cacheInfo: "Priority: +-5\n", failure: `its Priority "+-5"`},
		{name: "an empty line", cacheInfo: "Priority:\n", failure: `its Priority ""`},
		{name: "more than 32 bits", cacheInfo: "Priority: 2147483648\n", failure: `its Priority "2147483648"`},
		{name: "a megabyte", cacheInfo: "Priority: " + strings.Repeat("x", 1<<20) + "\n", failure: `its Priority "` + strings.Repeat("x", 64) + `"...`},
		{name: "in the address", cacheInfo: storeDirLine, query: "?priority=5", priority: 5},
		{name: "in the address and in a line", cacheInfo: "Priority: 40\n", query: "?priority=%2d5", priority: -5},
		{name: "twice in the address", cacheInfo: storeDirLine, query: "?priority=5&priority=15", priority: 5},
		{name: "another case in the address", cacheInfo: "Priority: 40\n", query: "?Priority=5", priority: 40},
		{name: "text after the number in the address", cacheInfo: storeDirLine, query: "?priority=5x", failure: `the priority "5x" in the address`},
		{name: "empty in the address", cacheInfo: storeDirLine, query: "?priority=", failure: `the priority "" in the address`},
		{name: "without = in the address", cacheInfo: "Priority: 40\n", query: "?priority", priority: 40},
		{name: "without = and then with a number", cacheInfo: storeDirLine, query: "?priority&priority=5", priority: 5},
		{name: "after an empty setting", cacheInfo: storeDirLine, query: "?&priority=5&", priority: 5},
		{name: "a plus sign in the address", cacheInfo: storeDirLine, query: "?priority=+5", priority: 5},
		{name: "an escaped name", cacheInfo: storeDirLine, query: "?%70riority=5", priority: 5},
		{name: "an escaped blank in the address", cacheInfo: storeDirLine, query: "?priority=%205", failure: `the priority " 5" in the address`},
		{name: "a semicolon in the address", cacheInfo: storeDirLine, query: "?priority=5;x=1", failure: `the priority "5;x=1" in the address`},
		{name: "an escaped & in the address", cacheInfo: storeDirLine, query: "?priority=5%26x=1", failure: `the priority "5&x=1" in the address`},
		{name: "a semicolon before the setting", cacheInfo: "Priority: 40\n", query: "?x=1;priority=5", priority: 40},
		{name: "a damaged escape in the address", cacheInfo: storeDirLine, query: "?priority=5%zz", failure: "a % in the settings of the address is not followed by two hexadecimal digits"},
		{name: "a damaged escape in another setting", cacheInfo: storeDirLine, query: "?x=%z&priority=5", failure: "a % in the settings of the address is not followed by two hexadecimal digits"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(respond(200, tt.cacheInfo))
			t.Cleanup(server.Close)
			client, _ := clientWithoutWaits("")

			cache, err := client.Open(t.Context(), server.URL+tt.query)

			switch {
			case tt.failure != "":
				if err == nil || !strings.Contains(err.Error(), tt.failure) || !strings.Contains(err.Error(), server.URL) {
					t.Errorf("Open gave the error %v, want one that names %q and the cache", err, tt.failure)
				}
			case err != nil:
				t.Errorf("Open gave the error %v", err)
			case cache.Priority() != tt.priority:
				t.Errorf("the priority is %d, want %d", cache.Priority(), tt.priority)
			}
		})
	}
}

func TestOpenReadsWhetherTheCacheIsTrusted(t *testing.T) {
	tests := []struct {
		query   string
		trusted bool
		failure string
	}{
		{query: ""},
		{query: "?trusted=true", trusted: true},
		{query: "?trusted=yes", trusted: true},
		{query: "?trusted=1", trusted: true},
		{query: "?priority=5&trusted=1", trusted: true},
		{query: "?trusted=false"},
		{query: "?trusted=no"},
		{query: "?trusted=0"},
		{query: "?Trusted=1"},
		{query: "?trusted=1&trusted=0", trusted: true},
		{query: "?trusted=0&trusted=1"},
		{query: "?trusted=TRUE", failure: `the setting trusted="TRUE" in the address is none of true, yes, 1, false, no and 0`},
		{query: "?trusted=", failure: `the setting trusted="" in the address is none of true, yes, 1, false, no and 0`},
		{query: "?trusted"},
		{query: "?trusted&trusted=1", trusted: true},
		{query: "?%74rusted=%31", trusted: true},
		{query: "?x=1;trusted=1"},
		{query: "?trusted=true;x=1", failure: `the setting trusted="true;x=1" in the address is none of true, yes, 1, false, no and 0`},
		{query: "?trusted=+1", failure: `the setting trusted="+1" in the address is none of true, yes, 1, false, no and 0`},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			server := fakeCache(t, respond(200, helloNarinfo))
			client, _ := clientWithoutWaits("")

			cache, err := client.Open(t.Context(), server.URL+tt.query)

			if tt.failure != "" {
				if err == nil || !strings.Contains(err.Error(), tt.failure) || !strings.Contains(err.Error(), server.URL) || !WillNotPass(err) {
					t.Fatalf("Open gave the error %v, want one that will not pass and names %q and the cache", err, tt.failure)
				}
				return
			}
			if err != nil {
				t.Fatalf("Open gave the error %v", err)
			}
			info, found, err := cache.Lookup(t.Context(), storePath(t, baseName))
			if !found || err != nil {
				t.Fatalf("Lookup found the narinfo: %t, with the error %v", found, err)
			}
			if accepted, err := cache.Accepts(info); accepted != tt.trusted || err != nil {
				t.Errorf("the cache accepts a path without a signature: %t, with the error %v, want %t", accepted, err, tt.trusted)
			}
		})
	}
}

func TestAcceptsFollowsThePolicyOfTheClient(t *testing.T) {
	// The path does not come from this content address, and has no reference.
	const claimsAnAddress = helloNarinfo + "CA: fixed:r:sha256:0hk5p0nnk6ma30l7d8c91gj2az9db0nw5yxzj4g7y8bi4ar916b6\n"
	server := fakeCache(t, respond(200, claimsAnAddress))
	lookup := func(policy trust.Policy) (bool, error) {
		cache := open(t, NewClient("/nix/store", "", proxy.Variables{}, policy), server.URL)
		info, found, err := cache.Lookup(t.Context(), storePath(t, baseName))
		if !found || err != nil {
			t.Fatalf("Lookup found the narinfo: %t, with the error %v", found, err)
		}
		return cache.Accepts(info)
	}

	if accepted, err := lookup(trust.Policy{}); accepted || err != nil {
		t.Errorf("with signatures required: Accepts = %t, %v, want false", accepted, err)
	}
	accepted, err := lookup(trust.Policy{AcceptUnsigned: true})
	want := narinfoFile + " in " + server.URL + ": the content address gives another store path"
	if accepted || err == nil || err.Error() != want || !WillNotPass(err) || !trust.StopsNix(err) {
		t.Errorf("with no signature required: Accepts = %t, %v, want the error %q, which will not pass and stops Nix", accepted, err, want)
	}
}

// The narinfo may get a signature by a known key, and another cache may get the path.
func TestASignatureThatAKeyFileOutOfReachMayCoverIsAnErrorThatMayPass(t *testing.T) {
	server := fakeCache(t, respond(200, helloNarinfo+"Sig: other-1:AAAA\n"))
	refused := func(file string) ([]byte, error) {
		return nil, &fs.PathError{Op: "open", Path: file, Err: fs.ErrPermission}
	}
	policy := trust.Policy{Keys: trust.NewKeys(nil, []string{"/etc/nix/key.sec"}, refused)}
	cache := open(t, NewClient("/nix/store", "", proxy.Variables{}, policy), server.URL)
	info, found, err := cache.Lookup(t.Context(), storePath(t, baseName))
	if !found || err != nil {
		t.Fatalf("Lookup found the narinfo: %t, with the error %v", found, err)
	}

	accepted, err := cache.Accepts(info)

	want := narinfoFile + " in " + server.URL + `: the key "other-1" signed it, and the secret key file /etc/nix/key.sec, which may hold that key, cannot be read`
	if accepted || err == nil || err.Error() != want || WillNotPass(err) || trust.StopsNix(err) {
		t.Errorf("Accepts = %t, %v, want the error %q, which may pass and does not stop Nix", accepted, err, want)
	}
}

func TestOpenAsksBelowThePathOfTheAddress(t *testing.T) {
	for _, suffix := range []string{"/prefix", "/prefix/", "/prefix?priority=5", "/prefix?"} {
		t.Run(suffix, func(t *testing.T) {
			var (
				mu    sync.Mutex
				asked []string
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked = append(asked, r.URL.RequestURI())
				mu.Unlock()
				io.WriteString(w, storeDirLine)
			}))
			t.Cleanup(server.Close)
			client, _ := clientWithoutWaits("")

			open(t, client, server.URL+suffix).Lookup(t.Context(), storePath(t, baseName))

			mu.Lock()
			defer mu.Unlock()
			if want := []string{"/prefix/" + cacheInfoFile, "/prefix/" + narinfoFile}; !reflect.DeepEqual(asked, want) {
				t.Errorf("the cache was asked for %q, want %q", asked, want)
			}
		})
	}
}

func TestOpenRefusesAnAddress(t *testing.T) {
	const noCache, noURL, login = "is not the address of a cache", "is not a URL", "a login in the address"
	tests := []struct {
		address, failure string
	}{
		{address: "ftp://cache.example/", failure: noCache},
		{address: "s3://bucket", failure: noCache},
		{address: "/var/cache", failure: noCache},
		{address: "file://cache.example/var/cache", failure: noCache},
		{address: "file://", failure: noCache},
		{address: "file:var/cache", failure: noURL},
		{address: "https://", failure: noCache},
		{address: "http:///prefix", failure: noCache},
		{address: "https:cache.example/prefix", failure: noURL},
		{address: "https://alice:s3cret@cache.example/", failure: login},
		{address: "https://s3cret@cache.example/", failure: login},
		{address: "https://alice:s3cret@cache.example/%zz", failure: noURL},
		{address: "https://alice:s3cret@cache$example/", failure: noURL},
		{address: "https://alice:s3cret@b%C3%BCcher.example/", failure: noURL},
		{address: "https:alice:s3cret@cache.example", failure: noURL},
		{address: "alice:s3cret@cache.example", failure: noURL},
	}
	for _, tt := range tests {
		t.Run(tt.address, func(t *testing.T) {
			client, delays := clientWithoutWaits("")

			_, err := client.Open(t.Context(), tt.address)

			if err == nil || !strings.Contains(err.Error(), tt.failure) || len(*delays) != 0 {
				t.Fatalf("Open gave the error %v after %d more attempts, want one that holds %q at once", err, len(*delays), tt.failure)
			}
			if strings.Contains(err.Error(), "alice") || strings.Contains(err.Error(), "s3cret") {
				t.Errorf("the error %q holds the login", err)
			}
		})
	}
}

func TestALoginInTheAddressPointsToTheNetrcFile(t *testing.T) {
	netrcFile := filepath.Join(t.TempDir(), "netrc")
	client, _ := clientWithoutWaits(netrcFile)

	_, err := client.Open(t.Context(), "https://alice:s3cret@cache.example/")

	if err == nil || !strings.Contains(err.Error(), "the netrc file "+netrcFile) {
		t.Errorf("Open gave the error %v, want one that names %s", err, netrcFile)
	}
}

func TestFolderCache(t *testing.T) {
	const absent = "zyxwvsrqpnmlkjihgfdcba9876543210-glibc-2.40"
	folder := t.TempDir()
	writeFile(t, folder, cacheInfoFile, storeDirLine)
	writeFile(t, folder, narinfoFile, helloNarinfo)
	client, _ := clientWithoutWaits("")

	t.Run("a narinfo", func(t *testing.T) {
		path := storePath(t, baseName)
		info, found, err := open(t, client, "file://"+folder).Lookup(t.Context(), path)
		if !found || err != nil || info.StorePath != path {
			t.Errorf("Lookup gave the narinfo of %s, found %v and the error %v", info.StorePath, found, err)
		}
	})
	t.Run("a space in the address", func(t *testing.T) {
		spaced := filepath.Join(t.TempDir(), "my cache")
		if err := os.Mkdir(spaced, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, spaced, narinfoFile, helloNarinfo)
		address := "file://" + strings.ReplaceAll(spaced, " ", "%20")
		if _, found, err := open(t, client, address).Lookup(t.Context(), storePath(t, baseName)); !found || err != nil {
			t.Errorf("Lookup gave found %v and the error %v", found, err)
		}
	})
	t.Run("no file", func(t *testing.T) {
		if _, found, err := open(t, client, "file://"+folder).Lookup(t.Context(), storePath(t, absent)); found || err != nil {
			t.Errorf("Lookup gave found %v and the error %v", found, err)
		}
	})
	t.Run("no folder", func(t *testing.T) {
		address := "file://" + filepath.Join(t.TempDir(), "absent")
		if _, found, err := open(t, client, address).Lookup(t.Context(), storePath(t, baseName)); found || err != nil {
			t.Errorf("Lookup gave found %v and the error %v", found, err)
		}
	})
	t.Run("a folder in place of the narinfo", func(t *testing.T) {
		unreadable := filepath.Join(folder, "00000000000000000000000000000000.narinfo")
		if err := os.Mkdir(unreadable, 0o755); err != nil {
			t.Fatal(err)
		}
		path := storePath(t, "00000000000000000000000000000000-hello-2.12.1")
		_, found, err := open(t, client, "file://"+folder).Lookup(t.Context(), path)
		if found || err == nil || !strings.Contains(err.Error(), unreadable) {
			t.Errorf("Lookup gave found %v and the error %v", found, err)
		}
	})
	t.Run("a file in place of the folder", func(t *testing.T) {
		address := "file://" + filepath.Join(folder, narinfoFile)
		if _, err := client.Open(t.Context(), address); err == nil {
			t.Error("Open gave no error")
		}
	})
	t.Run("another store directory", func(t *testing.T) {
		other := t.TempDir()
		writeFile(t, other, cacheInfoFile, "StoreDir: /gnu/store\n")
		if _, err := client.Open(t.Context(), "file://"+other); err == nil || !strings.Contains(err.Error(), other) {
			t.Errorf("Open gave the error %v", err)
		}
	})
}

func TestClientWithAnotherStoreDirectory(t *testing.T) {
	const inNixStore, inOtherStore = "0000000000000000000000000000000n", "0000000000000000000000000000000s"
	client := NewClient("/gnu/store", "", proxy.Variables{}, trust.Policy{})
	folder, forNixStore := t.TempDir(), t.TempDir()
	writeFile(t, folder, cacheInfoFile, "StoreDir: /gnu/store\n")
	writeFile(t, folder, inOtherStore+".narinfo", "StorePath: /gnu/store/"+inOtherStore+"-hello-2.12.1\n"+narinfoRest)
	writeFile(t, folder, inNixStore+".narinfo", "StorePath: /nix/store/"+inNixStore+"-hello-2.12.1\n"+narinfoRest)
	writeFile(t, forNixStore, cacheInfoFile, storeDirLine)
	cache := open(t, client, "file://"+folder)

	if _, found, err := cache.Lookup(t.Context(), storePath(t, inOtherStore+"-hello-2.12.1")); !found || err != nil {
		t.Errorf("a narinfo for /gnu/store: Lookup gave found %v and the error %v", found, err)
	}
	_, found, err := cache.Lookup(t.Context(), storePath(t, inNixStore+"-hello-2.12.1"))
	if found || err == nil || !strings.Contains(err.Error(), "it is not in /gnu/store") {
		t.Errorf("a narinfo for /nix/store: Lookup gave found %v and the error %v", found, err)
	}
	_, err = client.Open(t.Context(), "file://"+forNixStore)
	if err == nil || !strings.Contains(err.Error(), `"/nix/store", not "/gnu/store"`) {
		t.Errorf("a cache for /nix/store: Open gave the error %v", err)
	}
}

// Go picks between a free slot and a cancelled context at random, so one try shows nothing.
func TestFolderCacheStopsWhenCancelled(t *testing.T) {
	const absent = "zyxwvsrqpnmlkjihgfdcba9876543210-glibc-2.40"
	folder, empty := t.TempDir(), t.TempDir()
	writeFile(t, folder, cacheInfoFile, storeDirLine)
	client, _ := clientWithoutWaits("")
	cache := open(t, client, "file://"+folder)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	for range 100 {
		_, found, err := cache.Lookup(ctx, storePath(t, absent))
		if found || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), " in file://"+folder) {
			t.Fatalf("Lookup gave found %v and the error %v", found, err)
		}
		if _, err := client.Open(ctx, "file://"+empty); !errors.Is(err, context.Canceled) {
			t.Fatalf("Open gave the error %v", err)
		}
	}
}

func TestLookupPassesOnALaterAttempt(t *testing.T) {
	var requests atomic.Int32
	server := fakeCache(t, func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, helloNarinfo)
	})
	client, delays := clientWithoutWaits("")

	_, found, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

	if !found || err != nil {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
	if want := []time.Duration{5 * time.Second, 10 * time.Second}; !reflect.DeepEqual(*delays, want) {
		t.Errorf("Lookup waited %v between its attempts, want %v", *delays, want)
	}
}

func TestLookupGivesUpAfterTheLastAttempt(t *testing.T) {
	for _, status := range []int{408, 429, 500, 502, 503, 504} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			growing := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond}
			if status == 429 || status == 503 {
				growing = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second}
			}
			var requests atomic.Int32
			server := fakeCache(t, func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(status)
			})
			client, delays := clientWithoutWaits("")

			_, found, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

			if found || err == nil || !strings.Contains(err.Error(), fmt.Sprintf("HTTP status %d, at attempt 5 of 5", status)) {
				t.Errorf("Lookup gave found %v and the error %v", found, err)
			}
			if requests.Load() != 5 || !reflect.DeepEqual(*delays, growing) {
				t.Errorf("Lookup asked %d times and waited %v, want 5 times and %v", requests.Load(), *delays, growing)
			}
		})
	}
}

// always answers every request for a narinfo with status and these lines of Retry-After.
func always(requests *atomic.Int32, status int, retryAfter ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header()["Retry-After"] = retryAfter
		w.WriteHeader(status)
	}
}

func TestLookupWaitsAtLeastWhatRetryAfterSays(t *testing.T) {
	seconds := func(numbers ...int) []time.Duration {
		var delays []time.Duration
		for _, number := range numbers {
			delays = append(delays, time.Duration(number)*time.Second)
		}
		return delays
	}
	unread := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond}
	tests := []struct {
		name       string
		status     int
		retryAfter []string
		want       []time.Duration
	}{
		{name: "more than the client's own wait", status: 503, retryAfter: []string{"12"}, want: seconds(12, 12, 20, 40)},
		{name: "less than the client's own wait", status: 503, retryAfter: []string{"2"}, want: seconds(5, 10, 20, 40)},
		{name: "on a status that no cache limits requests with", status: 500, retryAfter: []string{"3"}, want: seconds(3, 3, 3, 3)},
		{name: "the longest wait", status: 429, retryAfter: []string{"60"}, want: seconds(60, 60, 60, 60)},
		{name: "a plus sign", status: 500, retryAfter: []string{"+3"}, want: seconds(3, 3, 3, 3)},
		{name: "a zero in front", status: 500, retryAfter: []string{"03"}, want: seconds(3, 3, 3, 3)},
		{name: "the last of two lines", status: 500, retryAfter: []string{"9", "3"}, want: seconds(3, 3, 3, 3)},
		{name: "the last line that can be read", status: 500, retryAfter: []string{"4", "soon"}, want: seconds(4, 4, 4, 4)},
		{name: "zero", status: 500, retryAfter: []string{"0"}, want: unread},
		{name: "a negative number", status: 500, retryAfter: []string{"-5"}, want: unread},
		{name: "a fraction", status: 500, retryAfter: []string{"1.5"}, want: unread},
		{name: "a unit", status: 500, retryAfter: []string{"3s"}, want: unread},
		{name: "a word", status: 500, retryAfter: []string{"soon"}, want: unread},
		{name: "an empty line", status: 500, retryAfter: []string{""}, want: unread},
		{name: "a number of more than 32 bits", status: 500, retryAfter: []string{"4294967296"}, want: unread},
		{name: "a date that has passed", status: 500, retryAfter: []string{"Wed, 21 Oct 2015 07:28:00 GMT"}, want: unread},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			server := fakeCache(t, always(&requests, tt.status, tt.retryAfter...))
			client, delays := clientWithoutWaits("")

			_, found, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

			if found || err == nil || requests.Load() != 5 {
				t.Errorf("Lookup gave found %v and the error %v after %d requests, want 5", found, err, requests.Load())
			}
			if !reflect.DeepEqual(*delays, tt.want) {
				t.Errorf("Lookup waited %v between its attempts, want %v", *delays, tt.want)
			}
		})
	}
}

func TestLookupReadsADateInRetryAfter(t *testing.T) {
	for _, layout := range []string{http.TimeFormat, time.RFC850, time.ANSIC} {
		t.Run(layout, func(t *testing.T) {
			server := fakeCache(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", time.Now().Add(30*time.Second).UTC().Format(layout))
				w.WriteHeader(http.StatusInternalServerError)
			})
			client, delays := clientWithoutWaits("")

			_, _, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

			if err == nil || len(*delays) != 4 {
				t.Fatalf("Lookup gave the error %v and waited %v", err, *delays)
			}
			for _, delay := range *delays {
				if delay <= 20*time.Second || delay > 30*time.Second {
					t.Errorf("Lookup waited %v for a date 30 seconds ahead", delay)
				}
			}
		})
	}
}

// fromAnswer answers every request for a narinfo with a 503, and from the given request on with this Retry-After.
func fromAnswer(requests *atomic.Int32, first int32, retryAfter string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) >= first {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}
}

func TestLookupNamesALongRetryAfterThatComesWithItsLastAnswer(t *testing.T) {
	var requests atomic.Int32
	server := fakeCache(t, fromAnswer(&requests, maxAttempts, "300"))
	client, delays := clientWithoutWaits("")

	_, _, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

	if want := "HTTP status 503, and the cache asks to wait 300 seconds, where a lookup waits 60 at most"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Lookup gave the error %v, want one that ends in %q", err, want)
	}
	if requests.Load() != maxAttempts || len(*delays) != maxAttempts-1 {
		t.Errorf("Lookup asked %d times and waited %v, want %d requests", requests.Load(), *delays, maxAttempts)
	}
}

func TestLookupEndsWhenRetryAfterIsLongerThanItWaits(t *testing.T) {
	tests := map[string]string{
		"61":         "HTTP status 503, and the cache asks to wait 61 seconds, where a lookup waits 60 at most",
		"4294967295": "HTTP status 503, and the cache asks to wait 4294967295 seconds, where a lookup waits 60 at most",
		time.Now().Add(2 * time.Hour).UTC().Format(http.TimeFormat): " seconds, where a lookup waits 60 at most",
	}
	for retryAfter, want := range tests {
		t.Run(retryAfter, func(t *testing.T) {
			var requests atomic.Int32
			server := fakeCache(t, always(&requests, http.StatusServiceUnavailable, retryAfter))
			client, delays := clientWithoutWaits("")

			_, found, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

			if found || err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Lookup gave found %v and the error %v", found, err)
			}
			if requests.Load() != 1 || len(*delays) != 0 {
				t.Errorf("Lookup asked %d times and waited %v, want 1 request and no wait", requests.Load(), *delays)
			}
		})
	}
}

func TestLookupTriesALostConnectionAgain(t *testing.T) {
	server := fakeCache(t, hangUp)
	client, delays := clientWithoutWaits("")

	_, found, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

	if found || err == nil || len(*delays) != 4 {
		t.Errorf("Lookup gave found %v and the error %v after %d more attempts, want 4", found, err, len(*delays))
	}
}

func TestLookupStopsAfterTenRedirects(t *testing.T) {
	var requests atomic.Int32
	server := fakeCache(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Redirect(w, r, r.URL.Path, http.StatusFound)
	})
	client, delays := clientWithoutWaits("")

	_, found, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

	if found || !errors.Is(err, errTooManyRedirects) {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
	if requests.Load() != 11 || len(*delays) != 0 {
		t.Errorf("Lookup asked %d times and tried again %d times, want 11 and 0", requests.Load(), len(*delays))
	}
}

func TestErrorNamesTheAddressAskedNotWhereARedirectLed(t *testing.T) {
	lost := httptest.NewServer(http.HandlerFunc(hangUp))
	t.Cleanup(lost.Close)
	server := fakeCache(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, lost.URL+"/bucket?X-Amz-Signature=s3cret", http.StatusFound)
	})
	client, _ := clientWithoutWaits("")

	_, found, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

	if found || err == nil || !strings.Contains(err.Error(), server.URL+"/"+narinfoFile) || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
}

func TestLookupReportsATimeoutAsAnError(t *testing.T) {
	server := fakeCache(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	client, delays := clientWithoutWaits("")
	cache := open(t, client, server.URL)
	client.timeout = time.Millisecond

	_, found, err := cache.Lookup(t.Context(), storePath(t, baseName))

	var timeout interface{ Timeout() bool }
	if found || !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
	if len(*delays) != 0 {
		t.Errorf("Lookup tried again %d times", len(*delays))
	}
}

func TestLookupStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var requests atomic.Int32
	server := fakeCache(t, func(_ http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		cancel()
		<-r.Context().Done()
	})
	client, delays := clientWithoutWaits("")

	_, found, err := open(t, client, server.URL).Lookup(ctx, storePath(t, baseName))

	if found || !errors.Is(err, context.Canceled) {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
	if requests.Load() != 1 || len(*delays) != 0 {
		t.Errorf("Lookup asked %d times and tried again %d times, want 1 and 0", requests.Load(), len(*delays))
	}
}

func TestLookupStopsWhenCancelledBetweenAttempts(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var requests atomic.Int32
	server := fakeCache(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	client := NewClient("/nix/store", "", proxy.Variables{}, trust.Policy{})
	var stopped error
	client.sleep = func(ctx context.Context, delay time.Duration) error {
		cancel()
		stopped = sleep(ctx, delay)
		return stopped
	}

	_, found, err := open(t, client, server.URL).Lookup(ctx, storePath(t, baseName))

	if !errors.Is(stopped, context.Canceled) {
		t.Errorf("the wait for the next attempt ended with %v", stopped)
	}
	if found || !errors.Is(err, context.Canceled) || requests.Load() != 1 {
		t.Errorf("Lookup gave found %v and the error %v after %d requests, want 1", found, err, requests.Load())
	}
	if !strings.Contains(err.Error(), server.URL+"/"+narinfoFile) {
		t.Errorf("the error %v does not name the address", err)
	}
}

func TestCredentialsComeFromTheNetrcFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, password, _ := r.BasicAuth()
		switch {
		case login != "alice" || password != "s3cret":
			w.WriteHeader(http.StatusUnauthorized)
		case strings.HasSuffix(r.URL.Path, cacheInfoFile):
			io.WriteString(w, storeDirLine)
		default:
			io.WriteString(w, helloNarinfo)
		}
	}))
	t.Cleanup(server.Close)
	netrcFile := filepath.Join(t.TempDir(), "netrc")

	t.Run("the login of the host", func(t *testing.T) {
		writeFile(t, filepath.Dir(netrcFile), "netrc", "machine 127.0.0.1 login alice password s3cret\n")
		client, _ := clientWithoutWaits(netrcFile)
		if _, found, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName)); !found || err != nil {
			t.Errorf("Lookup gave found %v and the error %v", found, err)
		}
	})
	t.Run("a wrong password", func(t *testing.T) {
		writeFile(t, filepath.Dir(netrcFile), "netrc", "machine 127.0.0.1 login alice password wr0ng\n")
		client, _ := clientWithoutWaits(netrcFile)
		_, err := client.Open(t.Context(), server.URL)
		if err == nil || !strings.Contains(err.Error(), "HTTP status 401") || strings.Contains(err.Error(), "wr0ng") {
			t.Errorf("Open gave the error %v", err)
		}
	})
	t.Run("no file", func(t *testing.T) {
		client, _ := clientWithoutWaits(filepath.Join(t.TempDir(), "absent"))
		if _, err := client.Open(t.Context(), server.URL); err == nil || !strings.Contains(err.Error(), "HTTP status 401") {
			t.Errorf("Open gave the error %v", err)
		}
	})
}

func TestTheHostOfACacheIsReadAsCurlDoes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, _, _ := r.BasicAuth()
		switch {
		case login != "alice" || !strings.HasPrefix(r.Host, "127.0.0.1:"):
			w.WriteHeader(http.StatusUnauthorized)
		case strings.HasSuffix(r.URL.Path, cacheInfoFile):
			io.WriteString(w, storeDirLine)
		default:
			io.WriteString(w, helloNarinfo)
		}
	}))
	t.Cleanup(server.Close)
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	netrcFile := filepath.Join(t.TempDir(), "netrc")
	writeFile(t, filepath.Dir(netrcFile), "netrc", "machine 127.0.0.1 login alice password s3cret\n")

	for _, host := range []string{"127.1", "0x7f.1", "2130706433", "0177.0.0.1", "127.0.0.1.", "%31%32%37.0.0.1"} {
		t.Run(host, func(t *testing.T) {
			client, _ := clientWithoutWaits(netrcFile)
			_, found, err := open(t, client, "http://"+host+":"+port).Lookup(t.Context(), storePath(t, baseName))
			if !found || err != nil {
				t.Errorf("Lookup gave found %v and the error %v", found, err)
			}
		})
	}
}

func TestACacheUnderLocalhostIsAskedAtThisMachine(t *testing.T) {
	server := fakeCache(t, respond(200, helloNarinfo))
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	client, _ := clientWithoutWaits("")

	_, found, err := open(t, client, "http://cache.localhost.:"+port).Lookup(t.Context(), storePath(t, baseName))

	if !found || err != nil {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
}

func TestAnHTTPSCacheIsAskedOverHTTP2(t *testing.T) {
	protocols := make(chan string, 1)
	secure := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protocols <- r.Proto
		io.WriteString(w, storeDirLine)
	}))
	secure.EnableHTTP2 = true
	secure.StartTLS()
	t.Cleanup(secure.Close)
	client, _ := clientWithoutWaits("")
	client.transport.TLSClientConfig = secure.Client().Transport.(*http.Transport).TLSClientConfig

	open(t, client, secure.URL)

	if got := <-protocols; got != "HTTP/2.0" {
		t.Errorf("Open asked over %s, want HTTP/2.0", got)
	}
}

// hosts answers for every host of a redirect test: it sends a request for the narinfo on to
// target, a request for /signed on to second.example, and records what else arrives.
type hosts struct {
	target, holds string
	status        int
	mu            sync.Mutex
	seen          []string
}

func (h *hosts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A request in clear for one of these moves to HTTPS: to the same file, or to another.
	moves := map[string]string{
		"/to-https":        "https://example.com/to-https",
		"/to-a-port":       "https://EXAMPLE.com:443/to-a-port",
		"/to-a+plus":       "https://example.com/to-a+plus",
		"/to-a/slash":      "https://example.com/to-a/slash",
		"/to-a-query":      "https://example.com/to-a-query?other",
		"/to-another-file": "https://example.com/another-file",
	}
	if to, moved := moves[r.URL.Path]; moved && r.TLS == nil {
		http.Redirect(w, r, to, http.StatusMovedPermanently)
		return
	}
	switch r.URL.Path {
	case "/" + cacheInfoFile:
		io.WriteString(w, storeDirLine)
	case "/" + narinfoFile:
		w.Header().Set("Location", h.target)
		w.WriteHeader(http.StatusFound)
	case "/signed":
		http.Redirect(w, r, "http://second.example/moved", http.StatusFound)
	default:
		login, password, _ := r.BasicAuth()
		h.mu.Lock()
		h.seen = append(h.seen, fmt.Sprintf("%s%s login=%s:%s referer=%s", r.Host, r.URL.Path, login, password, r.Referer()))
		h.mu.Unlock()
		switch {
		case r.URL.Path == h.holds:
			io.WriteString(w, "held")
		case h.status != 0:
			w.WriteHeader(h.status)
		default:
			http.NotFound(w, r)
		}
	}
}

// reach makes the client find every host at the fake servers: over HTTPS at secure, else at plain.
func reach(client *Client, plain, secure *httptest.Server) {
	client.transport.TLSClientConfig = secure.Client().Transport.(*http.Transport).TLSClientConfig
	client.transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		server := plain
		if strings.HasSuffix(address, ":443") {
			server = secure
		}
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, server.Listener.Addr().String())
	}
}

func TestLookupAfterARedirect(t *testing.T) {
	const netrc = "machine first.example login alice password one\n" +
		"machine second.example login bob password two\n" +
		"machine example.com login carol password three\n"
	tests := []struct {
		name, cache, target string
		seen                []string
		failure             error
	}{
		{
			name: "the login of the next host", cache: "http://first.example", target: "http://second.example/moved",
			seen: []string{"second.example/moved login=bob:two referer="},
		},
		{
			name: "a host as curl reads it", cache: "http://first.example", target: "http://s%65cond.example/moved",
			seen: []string{"second.example/moved login=bob:two referer="},
		},
		{
			name: "an address as curl reads it", cache: "http://first.example", target: "//0x7f.1/moved",
			seen: []string{"127.0.0.1/moved login=: referer="},
		},
		{
			name: "no login for a subdomain", cache: "http://first.example", target: "http://sub.first.example/moved",
			seen: []string{"sub.first.example/moved login=: referer="},
		},
		{
			name: "the same host", cache: "http://first.example", target: "/moved",
			seen: []string{"first.example/moved login=alice:one referer="},
		},
		{
			name: "from https to https", cache: "https://example.com", target: "/moved",
			seen: []string{"example.com/moved login=carol:three referer="},
		},
		{
			name: "no login in clear after https", cache: "https://example.com", target: "http://example.com/moved",
			seen: []string{"example.com/moved login=: referer="}, failure: errLoginWithheld,
		},
		{
			name: "no login in clear after a redirect through https", cache: "http://first.example", target: "https://example.com/signed",
			seen: []string{"second.example/moved login=: referer="}, failure: errLoginWithheld,
		},
		{
			name: "a host without a login, in clear after https", cache: "https://example.com", target: "http://sub.first.example/moved",
			seen: []string{"sub.first.example/moved login=: referer="},
		},
		{
			name: "no Referer with a signature", cache: "http://first.example", target: "/signed?X-Amz-Signature=s1gnature",
			seen: []string{"second.example/moved login=bob:two referer="},
		},
		{
			name: "a login in the redirect", cache: "http://first.example", target: "http://bob:hunter2@second.example/moved",
			failure: errRedirectWithLogin,
		},
		{
			name: "no URL", cache: "http://first.example", target: "https://bob:hunter2@second.example/%zz?X-Amz-Signature=s1gnature",
			failure: errBadRedirect,
		},
		{
			name: "another scheme", cache: "http://first.example", target: "ftp://second.example/moved",
			failure: errBadRedirect,
		},
		{
			name: "a host outside ASCII", cache: "http://first.example", target: "http://s%C3%A9cond.example/moved",
			failure: errBadRedirect,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := &hosts{target: tt.target}
			plain, secure := httptest.NewServer(handler), httptest.NewTLSServer(handler)
			t.Cleanup(plain.Close)
			t.Cleanup(secure.Close)
			folder := t.TempDir()
			writeFile(t, folder, "netrc", netrc)
			client, delays := clientWithoutWaits(filepath.Join(folder, "netrc"))
			reach(client, plain, secure)

			_, found, err := open(t, client, tt.cache).Lookup(t.Context(), storePath(t, baseName))

			if found || !errors.Is(err, tt.failure) || len(*delays) != 0 {
				t.Errorf("Lookup gave found %v and the error %v, and tried again %d times", found, err, len(*delays))
			}
			if tt.failure != nil && (!strings.Contains(err.Error(), tt.cache+"/"+narinfoFile) || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "s1gnature")) {
				t.Errorf("the error is %v", err)
			}
			if !slices.Equal(handler.seen, tt.seen) {
				t.Errorf("after the redirect arrived %q, want %q", handler.seen, tt.seen)
			}
		})
	}
}

func TestLookupStopsWhenCancelledWhileItWaitsForASlot(t *testing.T) {
	server := fakeCache(t, respond(http.StatusOK, helloNarinfo))
	client, _ := clientWithoutWaits("")
	cache := open(t, client, server.URL)
	for range MaxParallelRequests {
		client.slots <- struct{}{}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, found, err := cache.Lookup(ctx, storePath(t, baseName))

	if found || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), narinfoFile+" in "+server.URL) {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
}

func TestClientLimitsParallelRequests(t *testing.T) {
	const (
		lookups     = 2 * MaxParallelRequests
		requestWait = 10 * time.Second
	)
	var (
		mu             sync.Mutex
		inFlight, peak int
	)
	arrived := make(chan struct{}, lookups)
	release := make(chan struct{})
	server := fakeCache(t, func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		inFlight++
		peak = max(peak, inFlight)
		mu.Unlock()
		arrived <- struct{}{}
		<-release
		mu.Lock()
		inFlight--
		mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	})
	client, _ := clientWithoutWaits("")
	caches := []*Cache{open(t, client, server.URL+"/a"), open(t, client, server.URL+"/b")}
	path := storePath(t, baseName)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var done sync.WaitGroup
	for i := range lookups {
		done.Go(func() {
			_, found, err := caches[i%len(caches)].Lookup(ctx, path)
			if ctx.Err() == nil && (found || err != nil) {
				t.Errorf("Lookup gave found %v and the error %v", found, err)
			}
		})
	}
	seen := 0
	awaitRequest := func() {
		select {
		case <-arrived:
			seen++
		case <-time.After(requestWait):
			cancel()
			close(release)
			done.Wait()
			t.Fatalf("the server saw %d of %d requests, and then none for %v", seen, lookups, requestWait)
		}
	}
	for range MaxParallelRequests {
		awaitRequest()
	}
	// Without a limit the other lookups could still be on their way, and the peak would not show them.
	if waiting := len(client.slots); waiting != MaxParallelRequests {
		t.Errorf("the client holds %d slots while the server holds %d requests", waiting, MaxParallelRequests)
	}
	for range lookups - MaxParallelRequests {
		release <- struct{}{}
		awaitRequest()
	}
	close(release)
	done.Wait()

	mu.Lock()
	defer mu.Unlock()
	if peak != MaxParallelRequests {
		t.Errorf("the server saw %d requests at once, want %d", peak, MaxParallelRequests)
	}
}

// pipes hands each connection that a client dials to a server. Inside a synctest bubble,
// a goroutine that waits on such a connection counts as blocked, as one on a socket does not.
type pipes chan net.Conn

func (p pipes) Accept() (net.Conn, error) {
	connection, open := <-p
	if !open {
		return nil, net.ErrClosed
	}
	return connection, nil
}

func (p pipes) Close() error {
	close(p)
	return nil
}

func (p pipes) Addr() net.Addr { return &net.UnixAddr{} }

func (p pipes) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	p <- server
	return client, nil
}

// inMemory lets the client reach a fake cache over pipes, so that the clock of a synctest
// bubble moves while connections are open.
func inMemory(t *testing.T, client *Client, cache http.Handler) {
	t.Helper()
	server := &http.Server{Handler: cache}
	network := make(pipes)
	go server.Serve(network)
	t.Cleanup(func() { server.Close() })
	client.transport.DialContext = network.dial
}

func openInMemory(t *testing.T, client *Client, narinfos http.HandlerFunc) *Cache {
	t.Helper()
	inMemory(t, client, withCacheInfo(narinfos))
	return open(t, client, "http://cache.example")
}

func TestAFailedLookupSkipsTheCacheForAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		var fails atomic.Bool
		fails.Store(true)
		client, _ := clientWithoutWaits("")
		cache := openInMemory(t, client, func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			if fails.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			io.WriteString(w, helloNarinfo)
		})
		path := storePath(t, baseName)

		_, _, failure := cache.Lookup(t.Context(), path)
		if failure == nil || requests.Load() != maxAttempts {
			t.Fatalf("Lookup gave the error %v after %d requests, want %d", failure, requests.Load(), maxAttempts)
		}
		fails.Store(false)
		time.Sleep(skipAfterFailure - time.Nanosecond)

		_, found, err := cache.Lookup(t.Context(), path)
		want := "http://cache.example is not asked again for 60 seconds after an error: " + failure.Error()
		if found || err == nil || err.Error() != want {
			t.Errorf("within the minute, Lookup gave found %v and the error %v, want the error %s", found, err, want)
		}
		if requests.Load() != maxAttempts {
			t.Errorf("within the minute, the cache got %d more requests", requests.Load()-maxAttempts)
		}
		time.Sleep(time.Nanosecond)

		if _, found, err := cache.Lookup(t.Context(), path); !found || err != nil {
			t.Errorf("after the minute, Lookup gave found %v and the error %v", found, err)
		}
	})
}

func TestACacheThatAsksToWaitIsSkippedUntilThen(t *testing.T) {
	for name, asksWithAnswer := range map[string]int32{"with its first answer": 1, "with the last answer of a lookup": maxAttempts} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var requests atomic.Int32
				client, _ := clientWithoutWaits("")
				cache := openInMemory(t, client, fromAnswer(&requests, asksWithAnswer, "300"))
				path := storePath(t, baseName)
				lookup := func() string {
					_, _, err := cache.Lookup(t.Context(), path)
					if err == nil {
						t.Fatal("Lookup gave no error")
					}
					return err.Error()
				}

				first := lookup()
				for _, pause := range []time.Duration{skipAfterFailure, 4*time.Minute - time.Nanosecond} {
					time.Sleep(pause)
					if got, want := lookup(), "http://cache.example is not asked again for 300 seconds after an error: "+first; got != want {
						t.Errorf("%v after the answer, Lookup gave the error %s, want %s", pause, got, want)
					}
				}
				if requests.Load() != asksWithAnswer {
					t.Errorf("within the 300 seconds, the cache got %d more requests", requests.Load()-asksWithAnswer)
				}
				time.Sleep(time.Nanosecond)

				if lookup(); requests.Load() != asksWithAnswer+1 {
					t.Errorf("after the 300 seconds, the cache got %d more requests, want 1", requests.Load()-asksWithAnswer)
				}
			})
		})
	}
}

func TestALookupInFlightProlongsTheSkipWhenItsCacheAsksToWaitLonger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const slowAnswer = skipAfterFailure / 2
		slow := storePath(t, strings.Repeat("1", 32)+"-slow")
		var requests atomic.Int32
		client, _ := clientWithoutWaits("")
		cache := openInMemory(t, client, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if strings.Contains(r.URL.Path, slow.Hash()) {
				time.Sleep(slowAnswer)
				w.Header().Set("Retry-After", "300")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		})
		path := storePath(t, baseName)

		var inFlight sync.WaitGroup
		inFlight.Go(func() { cache.Lookup(t.Context(), slow) })
		synctest.Wait()
		cache.Lookup(t.Context(), path)
		inFlight.Wait()
		asked := requests.Load()
		time.Sleep(5*time.Minute - time.Nanosecond)
		_, _, err := cache.Lookup(t.Context(), path)

		if requests.Load() != asked || err == nil || !strings.Contains(err.Error(), "is not asked again for 300 seconds after an error: ") {
			t.Errorf("within the 300 seconds, the cache got %d more requests and Lookup gave the error %v", requests.Load()-asked, err)
		}
		time.Sleep(time.Nanosecond)

		if cache.Lookup(t.Context(), path); requests.Load() != asked+1 {
			t.Errorf("after the 300 seconds, the cache got %d more requests, want 1", requests.Load()-asked)
		}
	})
}

func TestACacheThatDidNotOpenIsSkippedWhenItIsOpenedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		client, _ := clientWithoutWaits("")
		inMemory(t, client, always(&requests, http.StatusInternalServerError))
		failedOpen := func() string {
			_, err := client.Open(t.Context(), "http://cache.example?priority=10")
			if err == nil {
				t.Fatal("Open gave no error")
			}
			return err.Error()
		}

		first := failedOpen()
		time.Sleep(skipAfterFailure - time.Nanosecond)
		if got, want := failedOpen(), "http://cache.example is not asked again for 60 seconds after an error: "+first; got != want {
			t.Errorf("within the minute, Open gave the error %s, want %s", got, want)
		}
		if requests.Load() != maxAttempts {
			t.Errorf("within the minute, the cache got %d more requests", requests.Load()-maxAttempts)
		}
		time.Sleep(time.Nanosecond)

		if failedOpen(); requests.Load() != 2*maxAttempts {
			t.Errorf("after the minute, the cache got %d requests in all, want %d", requests.Load(), 2*maxAttempts)
		}
	})
}

func TestWhichAnswersSkipTheCache(t *testing.T) {
	tests := []struct {
		name     string
		narinfos http.HandlerFunc
		skips    bool
	}{
		{name: "a status that is an error", narinfos: respond(http.StatusUnauthorized, ""), skips: true},
		{name: "a lost connection", narinfos: hangUp, skips: true},
		{name: "no answer in time", narinfos: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, skips: true},
		{name: "an answer that cannot be decoded", narinfos: encoded(helloNarinfo, "bzip2"), skips: true},
		{name: "a narinfo that cannot be read", narinfos: respond(http.StatusOK, "junk")},
		{name: "a missing narinfo", narinfos: respond(http.StatusNotFound, "")},
		{name: "a narinfo that the cache refuses to send", narinfos: respond(http.StatusForbidden, "")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var requests atomic.Int32
				client, _ := clientWithoutWaits("")
				cache := openInMemory(t, client, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					tt.narinfos(w, r)
				})
				path := storePath(t, baseName)

				cache.Lookup(t.Context(), path)
				asked := requests.Load()
				cache.Lookup(t.Context(), path)

				if skipped := requests.Load() == asked; skipped != tt.skips {
					t.Errorf("the cache was skipped: %v, want %v", skipped, tt.skips)
				}
			})
		})
	}
}

func TestALookupThatItsCallerStopsDoesNotSkipTheCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var requests atomic.Int32
		client, _ := clientWithoutWaits("")
		cache := openInMemory(t, client, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				cancel()
				<-r.Context().Done()
			}
			io.WriteString(w, helloNarinfo)
		})
		path := storePath(t, baseName)

		if _, _, err := cache.Lookup(ctx, path); !errors.Is(err, context.Canceled) {
			t.Fatalf("the stopped Lookup gave the error %v", err)
		}
		if _, found, err := cache.Lookup(t.Context(), path); !found || err != nil {
			t.Errorf("the next Lookup gave found %v and the error %v", found, err)
		}
	})
}

func TestALookupInFlightDoesNotProlongTheSkip(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const slowAnswer = skipAfterFailure / 2
		slow := storePath(t, strings.Repeat("1", 32)+"-slow")
		var requests atomic.Int32
		client, _ := clientWithoutWaits("")
		cache := openInMemory(t, client, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if strings.Contains(r.URL.Path, slow.Hash()) {
				time.Sleep(slowAnswer)
			}
			w.WriteHeader(http.StatusUnauthorized)
		})
		path := storePath(t, baseName)

		var inFlight sync.WaitGroup
		inFlight.Go(func() { cache.Lookup(t.Context(), slow) })
		synctest.Wait()
		cache.Lookup(t.Context(), path)
		inFlight.Wait()
		time.Sleep(skipAfterFailure - slowAnswer)
		asked := requests.Load()
		cache.Lookup(t.Context(), path)

		if requests.Load() != asked+1 {
			t.Errorf("a minute after the first failure, the cache got %d requests, want 1", requests.Load()-asked)
		}
	})
}

func TestAFolderCacheIsNotSkippedAfterAFailure(t *testing.T) {
	folder := t.TempDir()
	writeFile(t, folder, cacheInfoFile, storeDirLine)
	inTheWay := filepath.Join(folder, narinfoFile)
	if err := os.Mkdir(inTheWay, 0o755); err != nil {
		t.Fatal(err)
	}
	client, _ := clientWithoutWaits("")
	cache := open(t, client, "file://"+folder)
	path := storePath(t, baseName)

	if _, found, err := cache.Lookup(t.Context(), path); found || err == nil {
		t.Fatalf("Lookup read a folder as a narinfo: found %v and the error %v", found, err)
	}
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	writeFile(t, folder, narinfoFile, helloNarinfo)

	if _, found, err := cache.Lookup(t.Context(), path); !found || err != nil {
		t.Errorf("the next Lookup gave found %v and the error %v", found, err)
	}
}

func TestClientKeepsIdleConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var dialled, connected atomic.Int32
		answer := make(chan struct{})
		server := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, narinfoFile) {
					<-answer
				}
				io.WriteString(w, storeDirLine)
			}),
			ConnState: func(_ net.Conn, state http.ConnState) {
				switch state {
				case http.StateNew:
					dialled.Add(1)
					connected.Add(1)
				case http.StateClosed:
					connected.Add(-1)
				}
			},
		}
		network := make(pipes)
		go server.Serve(network)
		defer server.Close()
		client, _ := clientWithoutWaits("")
		client.transport.DialContext = network.dial

		cache := open(t, client, "http://cache.example")
		for range 3 {
			var lookups sync.WaitGroup
			for range MaxParallelRequests {
				lookups.Go(func() { cache.Lookup(t.Context(), storePath(t, baseName)) })
			}
			synctest.Wait()
			for range MaxParallelRequests {
				answer <- struct{}{}
			}
			lookups.Wait()
			synctest.Wait()
		}
		if dialled.Load() != MaxParallelRequests {
			t.Errorf("the client dialled %d times for three rounds of %d lookups at once, want %d", dialled.Load(), MaxParallelRequests, MaxParallelRequests)
		}

		for host := range maxIdleConnections {
			open(t, client, fmt.Sprintf("http://cache%d.example", host))
		}
		synctest.Wait()
		if connected.Load() != maxIdleConnections {
			t.Errorf("the client keeps %d connections after it asked %d hosts, want %d", connected.Load(), 1+maxIdleConnections, maxIdleConnections)
		}
	})
}
