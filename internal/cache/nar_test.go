package cache

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Takishima/nix-ready/internal/host"
	"github.com/Takishima/nix-ready/internal/narinfo"
)

const (
	narFile = "nar/hello.nar.xz"
	nar     = "\xfd7zXZ"
)

// named is the narinfo of hello, which names its NAR file with url.
func named(t *testing.T, url string) narinfo.Info {
	t.Helper()
	return narinfo.Info{StorePath: storePath(t, baseName), URL: url}
}

// aboutTheNAR starts every error of HasNAR: it names the narinfo, and not the URL that a cache wrote.
func aboutTheNAR(cache string) string {
	return "the NAR file of " + narinfoFile + " in " + cache + ": "
}

// compressedOnRequest answers as a cache that compresses what it sends for a client that takes gzip.
func compressedOnRequest(content string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			io.WriteString(w, content)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		io.WriteString(compressed, content)
		compressed.Close()
	}
}

// firstByte answers as a cache that knows the Range header.
func firstByte(content string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if content == "" {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(content)))
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, content[:1])
	}
}

func TestHasNAR(t *testing.T) {
	tests := []struct {
		name     string
		answer   http.HandlerFunc
		has      bool
		failure  string
		requests int32
	}{
		{name: "the whole file", answer: respond(200, nar), has: true, requests: 1},
		{name: "the first byte", answer: firstByte(nar), has: true, requests: 1},
		{name: "a file of one byte", answer: respond(200, "x"), has: true, requests: 1},
		{name: "an empty file", answer: respond(200, ""), requests: 1},
		{name: "an empty file at a cache that knows ranges", answer: firstByte(""), requests: 1},
		{name: "an empty file at a cache that compresses on request", answer: compressedOnRequest(""), requests: 1},
		{name: "404", answer: respond(404, "not here"), requests: 1},
		{name: "410", answer: respond(410, ""), requests: 1},
		{name: "403", answer: respond(403, ""), requests: 1},
		{name: "204", answer: respond(204, ""), failure: "HTTP status 204", requests: 1},
		{name: "400", answer: respond(400, ""), failure: "HTTP status 400", requests: 1},
		{name: "401", answer: respond(401, ""), failure: "HTTP status 401", requests: 1},
		{name: "405", answer: respond(405, ""), failure: "HTTP status 405", requests: 1},
		{name: "407", answer: respond(407, ""), failure: "HTTP status 407", requests: 1},
		{name: "429", answer: respond(429, ""), failure: "HTTP status 429, at attempt 5 of 5", requests: maxAttempts},
		{name: "500", answer: respond(500, ""), failure: "HTTP status 500, at attempt 5 of 5", requests: maxAttempts},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			server := fakeCache(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/"+narFile || r.Header.Get("Range") != "bytes=0-0" {
					t.Errorf("the cache got %s %s with the range %q", r.Method, r.URL.Path, r.Header.Get("Range"))
				}
				test.answer(w, r)
			})
			client, _ := clientWithoutWaits("")

			has, err := open(t, client, server.URL).HasNAR(t.Context(), named(t, narFile))

			want := aboutTheNAR(server.URL) + test.failure
			switch {
			case has != test.has:
				t.Errorf("HasNAR gave %v, want %v", has, test.has)
			case test.failure == "" && err != nil:
				t.Errorf("HasNAR gave the error %v", err)
			case test.failure != "" && (err == nil || !strings.HasPrefix(err.Error(), want[:len(want)-len(test.failure)]) || !strings.HasSuffix(err.Error(), test.failure)):
				t.Errorf("HasNAR gave the error %v, want %s", err, want)
			}
			if got := requests.Load(); got != test.requests {
				t.Errorf("the cache got %d requests, want %d", got, test.requests)
			}
		})
	}
}

func TestHasNARDoesNotWaitForTheRestOfTheFile(t *testing.T) {
	rest := make(chan struct{})
	server := fakeCache(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, nar[:1])
		w.(http.Flusher).Flush()
		<-rest
	})
	t.Cleanup(func() { close(rest) })
	client, _ := clientWithoutWaits("")

	if has, err := open(t, client, server.URL).HasNAR(t.Context(), named(t, narFile)); !has || err != nil {
		t.Errorf("HasNAR gave %v and the error %v", has, err)
	}
}

func TestTheAddressOfANARFile(t *testing.T) {
	tests := []struct {
		name, cache, url, want string
		failure                error
	}{
		{name: "below the cache", url: "nar/x.nar.xz", want: "http://cache.example/nar/x.nar.xz"},
		{name: "a cache that ends in a slash", cache: "http://cache.example/", url: "nar/x", want: "http://cache.example/nar/x"},
		{name: "a cache below a path", cache: "http://cache.example/sub/cache", url: "nar/x", want: "http://cache.example/sub/cache/nar/x"},
		{name: "a cache below a path that ends in a slash", cache: "http://cache.example/sub/cache/", url: "nar/x", want: "http://cache.example/sub/cache/nar/x"},
		{name: "from the root of the host", cache: "http://cache.example/sub/cache", url: "/nar/x", want: "http://cache.example/nar/x"},
		{name: "a folder up", cache: "http://cache.example/sub/cache", url: "../nar/x", want: "http://cache.example/sub/nar/x"},
		{name: "above the root", url: "../../nar/x", want: "http://cache.example/nar/x"},
		{name: "an empty part", url: "nar//x", want: "http://cache.example/nar//x"},
		{name: "a query alone", cache: "http://cache.example/sub/cache", url: "?a=1", want: "http://cache.example/sub/cache/?a=1"},
		{name: "a cache whose path Nix escapes", cache: "http://cache.example/a,b=c;d&e+$f", url: "nar/x", want: "http://cache.example/a%2Cb%3Dc%3Bd%26e%2B%24f/nar/x"},
		{name: "a cache whose path needs no escape", cache: "http://cache.example/a%41b:c@d", url: "nar/x", want: "http://cache.example/aAb:c@d/nar/x"},
		{name: "a cache with an escaped slash in its path", cache: "http://cache.example/a%2fb", url: "nar/x", want: "http://cache.example/a%2Fb/nar/x"},

		{name: "a query", url: "nar/x?hash=abc", want: "http://cache.example/nar/x?hash=abc"},
		{name: "a query in the order of its names", url: "nar/x?b=2&a=1", want: "http://cache.example/nar/x?a=1&b=2"},
		{name: "a name twice", url: "nar/x?a=1&a=2", want: "http://cache.example/nar/x?a=1"},
		{name: "a part without an equals sign", url: "nar/x?flag&a=1", want: "http://cache.example/nar/x?a=1"},
		{name: "a semicolon in a value", url: "nar/x?a=1;b=2", want: "http://cache.example/nar/x?a=1%3Bb%3D2"},
		{name: "a value without a name", url: "nar/x?=v", want: "http://cache.example/nar/x?=v"},
		{name: "an empty query", url: "nar/x?", want: "http://cache.example/nar/x"},
		{name: "an escape that a query does not need", url: "nar/x?k=%41%2F", want: "http://cache.example/nar/x?k=A/"},
		{name: "a query that Nix escapes", url: "nar/x?k='[]+", want: "http://cache.example/nar/x?k=%27%5B%5D%2B"},
		{name: "what a query keeps", url: "nar/x?k=a/b?c:d@e~", want: "http://cache.example/nar/x?k=a/b?c:d@e~"},
		{name: "an escape in lower case", url: "nar/x?k=%c3%a9", want: "http://cache.example/nar/x?k=%C3%A9"},

		{name: "a path that Nix escapes", url: "nar/x!$&'()*+,;=y", want: "http://cache.example/nar/x%21%24%26%27%28%29%2A%2B%2C%3B%3Dy"},
		{name: "what a path keeps", url: "nar/x:y@z~-._", want: "http://cache.example/nar/x:y@z~-._"},
		{name: "an escape that a path does not need", url: "nar/x%41y", want: "http://cache.example/nar/xAy"},
		{name: "an escaped slash", url: "nar%2Fnar/x%2fy", want: "http://cache.example/nar%2Fnar/x%2Fy"},
		{name: "an escaped space", url: "nar/x%20y", want: "http://cache.example/nar/x%20y"},
		{name: "a fragment", url: "nar/x#f'/?#", want: "http://cache.example/nar/x"},
		{name: "an escaped folder up", url: "nar/%2E%2e/other/x", want: "http://cache.example/other/x"},
		{name: "an escaped folder up above the root", url: "%2E%2E/.%2E/nar/%2E/x", want: "http://cache.example/nar/x"},
		{name: "an escaped folder up after a plain one", cache: "http://cache.example/a/b", url: "c/%2E%2E/../x", want: "http://cache.example/a/x"},
		{name: "a host alone", url: "http://other.example?flag#f", want: "http://other.example"},

		{name: "another host", url: "http://other.example:8080/nar/x", want: "http://other.example:8080/nar/x"},
		{name: "another host over HTTPS", url: "https://other.example/nar/x", want: "https://other.example/nar/x"},
		{name: "another host without a scheme", cache: "https://cache.example", url: "//other.example/nar/x", want: "https://other.example/nar/x"},
		{name: "a scheme in upper case", url: "HTTP://other.example/nar/x", want: "http://other.example/nar/x"},
		{name: "a host as curl reads it", url: "//0x7f.1/nar/x", want: "http://127.0.0.1/nar/x"},
		{name: "an IPv6 host", url: "http://[::1]:8080/nar/x", want: "http://[::1]:8080/nar/x"},
		{name: "an IPv6 host and no scheme", url: "//[::1]:8080/nar/x", want: "http://[::1]:8080/nar/x"},
		{name: "the scheme of the cache and two slashes in the path", url: "http:b://c/x", want: "http://cache.example/b://c/x"},
		{name: "a port with zeros before it", url: "//other.example:0008080/nar/x", want: "http://other.example:8080/nar/x"},
		{name: "a colon and no port", url: "//other.example:/nar/x", want: "http://other.example/nar/x"},
		{name: "the scheme of the cache and no host", cache: "http://cache.example/sub/cache", url: "http:nar/x", want: "http://cache.example/sub/cache/nar/x"},
		{name: "the scheme of the cache and a path from the root", cache: "http://cache.example/sub/cache", url: "http:/nar/x", want: "http://cache.example/nar/x"},
		{name: "the scheme of the cache before a part with a colon", url: "http:a:b/../nar/x", want: "http://cache.example/nar/x"},
		{name: "the scheme of the cache before a query", cache: "http://cache.example/sub/cache", url: "http:?a=1", want: "http://cache.example/sub/cache/?a=1"},
		{name: "another scheme and a path from the root", cache: "http://cache.example:8080/sub/cache", url: "https:/nar/x", want: "https://cache.example:8080/nar/x"},
		{name: "the scheme of the cache in upper case and a path from the root", url: "HTTP:/nar/x", want: "http://cache.example/nar/x"},

		{name: "a space", url: "nar/a b", failure: errNARURL},
		{name: "a space in a query", url: "nar/x?k=a b", failure: errNARURL},
		{name: "a space in a fragment", url: "nar/x#a b", failure: errNARURL},
		{name: "a percent sign without two digits", url: "nar/x%2", failure: errNARURL},
		{name: "a percent sign before no digits", url: "nar/x%zzy", failure: errNARURL},
		{name: "a percent sign in a query", url: "nar/x?k=%", failure: errNARURL},
		{name: "a percent sign in a fragment", url: "nar/x#%", failure: errNARURL},
		{name: "a byte outside ASCII", url: "nar/\u00e9", failure: errNARURL},
		{name: "a tab", url: "nar/x\ty", failure: errNARURL},
		{name: "a bracket in a path", url: "nar/x[y", failure: errNARURL},
		{name: "a brace in a query", url: "nar/x?k={", failure: errNARURL},
		{name: "a bracket in a fragment", url: "nar/x#[", failure: errNARURL},
		{name: "a quotation mark", url: `nar/x"y`, failure: errNARURL},
		{name: "a backslash", url: `nar/x\y`, failure: errNARURL},
		{name: "a host that curl cannot read", url: "http://exa mple/nar/x", failure: errNARURL},
		{name: "a login", url: "http://user:secret@other.example/nar/x", failure: errNARWithLogin},
		{name: "another protocol", url: "ftp://other.example/nar/x", failure: errNARScheme},
		{name: "another scheme and no host", url: "https:nar/x", failure: errNARAbortsNix},
		{name: "a scheme of one letter", url: "x:y/../nar/x", failure: errNARAbortsNix},
		{name: "no host", url: "http:///nar/x", failure: errNARScheme},
		{name: "a port above 65535", url: "//other.example:65536/nar/x", failure: errNARURL},
		{name: "a port above 65535 behind a scheme", url: "https://other.example:99999/nar/x", failure: errNARURL},
		{name: "the port 0", url: "//[::1]:0/nar/x", failure: errNARURL},
		{name: "two ports", url: "//other.example:80:/nar/x", failure: errNARURL},
		{name: "an empty host and no scheme", cache: "http://cache.example/sub/cache", url: "///sub/cache/nar/x", failure: errNARScheme},
		{name: "two slashes alone", url: "//", failure: errNARScheme},
		{name: "the scheme of the cache in upper case and no host", url: "HTTP:nar/x", failure: errNARAbortsNix},
		{name: "a file of this machine", url: "file:///var/nar/x", failure: errNARLocalFile},
		{name: "a file of another machine", url: "file://localhost/var/nar/x", failure: errNARScheme},
		{name: "a file without a host part", url: "file:/var/nar/x", failure: errNARScheme},
		{name: "a file without a folder", url: "file:nar/x", failure: errNARAbortsNix},
		{name: "another scheme and one part", url: "https:x", failure: errNARAbortsNix},
		{name: "another scheme and two slashes in the path", url: "a:b://c/x", failure: errNARAbortsNix},
		{name: "another scheme, two slashes in the path and a space", url: "a:b://c d/x", failure: errNARURL},
		{name: "the scheme of the cache, two slashes in the path and a space", url: "http:b://c d/x", failure: errNARURL},
		{name: "a colon and two slashes in the path, and a space", url: "nar:x//y z/x", failure: errNARURL},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.cache == "" {
				test.cache = "http://cache.example"
			}
			cache, err := host.ParseAddress(test.cache)
			if err != nil {
				t.Fatal(err)
			}

			address, err := narAddress(cache, test.url)

			var got string
			if address != nil {
				got = address.String()
			}
			if got != test.want || !errors.Is(err, test.failure) {
				t.Errorf("narAddress gave %q and the error %v, want %q and the error %v", got, err, test.want, test.failure)
			}
		})
	}
}

// Run beside Nix 2.35.4, 2.35.6 and 2.36.1: each ended with a failed assertion and asked no further cache.
func TestAURLAtWhichNixAbortsIsMarked(t *testing.T) {
	server := fakeCache(t, http.NotFound)
	client, _ := clientWithoutWaits("")
	cache := open(t, client, server.URL)

	for url, want := range map[string]bool{"https:nar/x": true, "ftp://other.example/nar/x": false, "nar /x": false} {
		_, err := cache.HasNAR(t.Context(), named(t, url))

		if err == nil || AbortsNix(err) != want || !WillNotPass(err) {
			t.Errorf("for %s, HasNAR gave the error %v, AbortsNix says %v of it, want %v, and WillNotPass %v, want true", url, err, AbortsNix(err), want, WillNotPass(err))
		}
	}
}

func TestHasNARAsksWhereTheNarinfoPoints(t *testing.T) {
	var asked []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, password, _ := r.BasicAuth()
		asked = append(asked, fmt.Sprintf("%s %s range=%s login=%s:%s", r.Method, r.URL.RequestURI(), r.Header.Get("Range"), login, password))
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/signed?key=1", http.StatusFound)
			return
		}
		firstByte(nar)(w, r)
	}))
	t.Cleanup(other.Close)
	server := fakeCache(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the cache got a request for %s", r.URL.Path)
	})
	netrcFile := filepath.Join(t.TempDir(), "netrc")
	writeFile(t, filepath.Dir(netrcFile), "netrc", "machine localhost login alice password one\nmachine 127.0.0.1 login bob password two\n")
	client, _ := clientWithoutWaits(netrcFile)
	elsewhere := named(t, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+"/moved?b=2&a=%41")

	if has, err := open(t, client, server.URL).HasNAR(t.Context(), elsewhere); !has || err != nil {
		t.Errorf("HasNAR gave %v and the error %v", has, err)
	}
	want := []string{"GET /moved?a=A&b=2 range=bytes=0-0 login=alice:one", "GET /signed?key=1 range=bytes=0-0 login=alice:one"}
	if fmt.Sprint(asked) != fmt.Sprint(want) {
		t.Errorf("the other host got %q, want %q", asked, want)
	}
}

// A login or a signed query in them would reach a CI log.
func TestAnErrorAboutANARFileHoldsNeitherItsURLNorAnAddressThatACacheWrote(t *testing.T) {
	server := fakeCache(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://user:secret@elsewhere.example/nar?signature=s3cret", http.StatusFound)
	})

	for url, want := range map[string]error{
		"nar/x?signature=s3cret":                    errRedirectWithLogin,
		"https://ci:secret@cdn.example/nar/x":       errNARWithLogin,
		"https://cdn.example/nar/a b?token=s3cret":  errNARURL,
		"ftp://cdn.example/nar/x?token=s3cret":      errNARScheme,
		"file:///home/secret/nar/x":                 errNARLocalFile,
		"http://127.0.0.1:1/secret?token=s3cret#at": syscall.ECONNREFUSED,
	} {
		// A failed request skips the cache for the client that made it.
		client, _ := clientWithoutWaits("")

		_, err := open(t, client, server.URL).HasNAR(t.Context(), named(t, url))

		if err == nil || !strings.HasPrefix(err.Error(), aboutTheNAR(server.URL)+want.Error()) || strings.Contains(err.Error(), "ecret") {
			t.Errorf("for %s, HasNAR gave the error %v, want %s%v and nothing of the URL", url, err, aboutTheNAR(server.URL), want)
		}
	}
}

// A cut answer is no empty file: what cannot be found out is an error.
func TestANARFileWhoseAnswerEndsBeforeItsFirstByte(t *testing.T) {
	server := fakeCache(t, http.NotFound)
	for name, test := range map[string]struct {
		answer string
		cut    bool
	}{
		"a length of 0":            {answer: "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"},
		"chunks that end":          {answer: "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n"},
		"a length that is not met": {answer: "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n", cut: true},
		"chunks that do not end":   {answer: "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n", cut: true},
		"no length":                {answer: "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n", cut: true},
		"no length in HTTP/1.0":    {answer: "HTTP/1.0 200 OK\r\n\r\n", cut: true},
		"a range without its byte": {answer: "HTTP/1.1 206 Partial Content\r\nContent-Range: bytes 0-0/5000\r\nConnection: close\r\n\r\n", cut: true},
		"a range of no length":     {answer: "HTTP/1.1 206 Partial Content\r\nContent-Length: 0\r\n\r\n", cut: true},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := clientWithoutWaits("")
			t.Cleanup(client.transport.CloseIdleConnections)
			ends := named(t, "http://"+sending(t, test.answer)+"/nar/x")

			has, err := open(t, client, server.URL).HasNAR(t.Context(), ends)

			want := fmt.Sprintf("%s%v, at attempt 5 of 5", aboutTheNAR(server.URL), errCutShort)
			if has || test.cut != (err != nil) || (err != nil && err.Error() != want) {
				t.Errorf("HasNAR gave %v and the error %v, want false and, for a cut answer, %s", has, err, want)
			}
		})
	}
}

// Over HTTP/2 an answer needs no length: its stream says where it ends.
func TestAnEmptyNARFileOverHTTP2IsMissing(t *testing.T) {
	secure := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/"+cacheInfoFile {
			io.WriteString(w, storeDirLine)
		}
		w.(http.Flusher).Flush()
	}))
	secure.EnableHTTP2 = true
	secure.StartTLS()
	t.Cleanup(secure.Close)
	client, _ := clientWithoutWaits("")
	client.transport.TLSClientConfig = secure.Client().Transport.(*http.Transport).TLSClientConfig

	has, err := open(t, client, secure.URL).HasNAR(t.Context(), named(t, "nar/x"))

	if has || err != nil {
		t.Errorf("HasNAR gave %v and the error %v, want false and no error", has, err)
	}
}

func TestHasNARInAFolder(t *testing.T) {
	folder := t.TempDir()
	writeFile(t, folder, cacheInfoFile, storeDirLine)
	for _, inside := range []string{"nar", "empty", "nar/folder.nar", "other"} {
		if err := os.MkdirAll(filepath.Join(folder, inside), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, folder, narFile, nar)
	writeFile(t, folder, "nar/hello.nar.xz?hash=abc", nar)
	writeFile(t, folder, "nar/empty.nar", "")
	writeFile(t, folder, "nar/http:x.nar", nar)
	if err := os.Symlink("absent", filepath.Join(folder, "nar/dangling.nar")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(folder, "nar/pipe.nar"), 0o644); err != nil {
		t.Fatal(err)
	}
	client, _ := clientWithoutWaits("")
	cache := open(t, client, "file://"+folder)

	tests := []struct {
		name, url string
		has       bool
		failure   error
	}{
		{name: "a file", url: narFile, has: true},
		{name: "a query is part of the name", url: narFile + "?hash=abc", has: true},
		{name: "a query that no file has in its name", url: narFile + "?hash=other"},
		{name: "a scheme is part of the name", url: "nar/http:x.nar", has: true},
		{name: "an escape is part of the name", url: "nar/hello%2Enar.xz"},
		{name: "no file", url: "nar/absent.nar"},
		{name: "no folder", url: "absent/hello.nar.xz"},
		{name: "a link to nothing", url: "nar/dangling.nar"},
		{name: "an empty file", url: "nar/empty.nar"},
		{name: "an empty part", url: "nar//hello.nar.xz", has: true},
		{name: "a folder", url: "nar/folder.nar", failure: errNARNotAFile},
		{name: "a pipe", url: "nar/pipe.nar", failure: errNARNotAFile},
		{name: "a file below a file", url: narFile + "/x", failure: syscall.ENOTDIR},
		{name: "from the root", url: "/" + filepath.Join(folder, narFile), failure: errNARInFolder},
		{name: "a folder up", url: "other/../" + narFile, failure: errNARInFolder},
		{name: "this folder", url: "./" + narFile, failure: errNARInFolder},
		{name: "this folder at the end", url: "nar/.", failure: errNARInFolder},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			has, err := cache.HasNAR(t.Context(), named(t, test.url))

			if has != test.has || !errors.Is(err, test.failure) {
				t.Errorf("HasNAR gave %v and the error %v, want %v and the error %v", has, err, test.has, test.failure)
			}
			about := aboutTheNAR("file://" + folder)
			if err != nil && (!strings.HasPrefix(err.Error(), about) || strings.Contains(strings.TrimPrefix(err.Error(), about), folder)) {
				t.Errorf("the error %v does not start with %s, or names the file", err, about)
			}
		})
	}
}

// Nix fetches such a file. Its name is the word of the cache, which no signature covers.
func TestHasNAROpensNoFileOfThisMachineForACacheOverHTTP(t *testing.T) {
	folder := t.TempDir()
	writeFile(t, folder, "hello.nar", nar)
	server := fakeCache(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the cache got a request for %s", r.URL.Path)
	})
	client, _ := clientWithoutWaits("")
	cache := open(t, client, server.URL)

	for _, url := range []string{"file://" + folder + "/hello.nar", "file://" + folder + "/absent.nar"} {
		if has, err := cache.HasNAR(t.Context(), named(t, url)); has || !errors.Is(err, errNARLocalFile) {
			t.Errorf("for %s, HasNAR gave %v and the error %v, want %v", url, has, err, errNARLocalFile)
		}
	}
}

// No signature covers the URL of a narinfo, so it takes no login out of HTTPS. A refusal without
// that login is an error that a later look may not get, and the cache is asked on.
// The login counts as sent once the host has moved the same file to HTTPS.
func TestANARFileOverHTTPGetsNoLoginOfACacheOverHTTPS(t *testing.T) {
	tests := []struct {
		url, seen string
		has       bool
		failure   error
	}{
		{url: "http://example.com/nar/held", seen: "example.com/nar/held login=: referer=", has: true},
		{url: "nar/below", seen: "example.com/nar/below login=alice:one referer="},
		{url: "https://example.com/nar/secure", seen: "example.com/nar/secure login=alice:one referer="},
		{url: "http://example.com/nar/clear", seen: "example.com/nar/clear login=: referer=", failure: errLoginWithheld},
		{url: "http:/nar/clear-too", seen: "example.com/nar/clear-too login=: referer=", failure: errLoginWithheld},
		{url: "http://example.com/signed", seen: "second.example/moved login=: referer=", failure: errLoginWithheld},
		{url: "http://example.com/to-https", seen: "example.com/to-https login=alice:one referer="},
		{url: "http://example.com/to-a-port", seen: "EXAMPLE.com:443/to-a-port login=alice:one referer="},
		{url: "http://example.com/to-a+plus", seen: "example.com/to-a+plus login=alice:one referer="},
		{url: "http://example.com/to-a%2Fslash", seen: "example.com/to-a/slash login=alice:one referer=", failure: errLoginWithheld},
		{url: "http://example.com/to-a-query", seen: "example.com/to-a-query login=alice:one referer=", failure: errLoginWithheld},
		{url: "http://example.com/to-another-file", seen: "example.com/another-file login=alice:one referer=", failure: errLoginWithheld},
		{url: "http://sub.first.example/nar/no-login", seen: "sub.first.example/nar/no-login login=: referer="},
	}
	handler := &hosts{holds: "/nar/held"}
	plain, secure := httptest.NewServer(handler), httptest.NewTLSServer(handler)
	t.Cleanup(plain.Close)
	t.Cleanup(secure.Close)
	folder := t.TempDir()
	writeFile(t, folder, "netrc", "machine example.com login alice password one\n")
	client, delays := clientWithoutWaits(filepath.Join(folder, "netrc"))
	reach(client, plain, secure)
	cache := open(t, client, "https://example.com")

	var want []string
	for _, tt := range tests {
		has, err := cache.HasNAR(t.Context(), named(t, tt.url))
		if has != tt.has || !errors.Is(err, tt.failure) || WillNotPass(err) {
			t.Errorf("for %s, HasNAR gave %v and the error %v, want %v and %v, which may pass", tt.url, has, err, tt.has, tt.failure)
		}
		want = append(want, tt.seen)
	}

	if !slices.Equal(handler.seen, want) || len(*delays) != 0 {
		t.Errorf("the hosts got %q after %d delays, want %q after none", handler.seen, len(*delays), want)
	}
}

func TestOnlyARefusalCountsAsTheAnswerToAHeldBackLogin(t *testing.T) {
	tests := []struct {
		status            int
		refused, answered bool
	}{
		{status: http.StatusForbidden, refused: true},
		{status: http.StatusNotFound, refused: true},
		{status: http.StatusGone, refused: true},
		{status: http.StatusRequestedRangeNotSatisfiable, answered: true},
		// Never a miss: each stays the error that it is with a login.
		{status: http.StatusUnauthorized},
		{status: http.StatusTooManyRequests},
		{status: http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			handler := &hosts{status: tt.status}
			plain, secure := httptest.NewServer(handler), httptest.NewTLSServer(handler)
			t.Cleanup(plain.Close)
			t.Cleanup(secure.Close)
			folder := t.TempDir()
			writeFile(t, folder, "netrc", "machine example.com login alice password one\n")
			client, _ := clientWithoutWaits(filepath.Join(folder, "netrc"))
			reach(client, plain, secure)

			has, err := open(t, client, "https://example.com").HasNAR(t.Context(), named(t, "http://example.com/nar/clear"))

			var status httpStatus
			if has || errors.Is(err, errLoginWithheld) != tt.refused || (err == nil) != tt.answered ||
				errors.As(err, &status) == (tt.refused || tt.answered) {
				t.Errorf("HasNAR gave %v and the error %v", has, err)
			}
		})
	}
}

func TestARedirectOfANARFileOutOfHTTPSGetsNoLogin(t *testing.T) {
	handler := &hosts{}
	plain, secure := httptest.NewServer(handler), httptest.NewTLSServer(handler)
	t.Cleanup(plain.Close)
	t.Cleanup(secure.Close)
	folder := t.TempDir()
	writeFile(t, folder, "netrc", "machine second.example login bob password two\n")
	client, _ := clientWithoutWaits(filepath.Join(folder, "netrc"))
	reach(client, plain, secure)

	has, err := open(t, client, "http://first.example").HasNAR(t.Context(), named(t, "https://example.com/signed"))

	if want := []string{"second.example/moved login=: referer="}; has || !errors.Is(err, errLoginWithheld) || !slices.Equal(handler.seen, want) {
		t.Errorf("HasNAR gave %v and the error %v, and the host after the redirect got %q, want %q", has, err, handler.seen, want)
	}
}

func TestAFailedNARRequestSkipsTheCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		client, _ := clientWithoutWaits("")
		cache := openInMemory(t, client, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if strings.HasPrefix(r.URL.Path, "/nar/") {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			io.WriteString(w, helloNarinfo)
		})

		_, failure := cache.HasNAR(t.Context(), named(t, narFile))
		if failure == nil || requests.Load() != maxAttempts {
			t.Fatalf("HasNAR gave the error %v after %d requests, want %d", failure, requests.Load(), maxAttempts)
		}
		time.Sleep(skipAfterFailure - time.Nanosecond)

		want := "http://cache.example is not asked again for 60 seconds after an error: HTTP status 500, at attempt 5 of 5"
		if _, found, err := cache.Lookup(t.Context(), storePath(t, baseName)); found || err == nil || err.Error() != want {
			t.Errorf("within the minute, Lookup gave found %v and the error %v, want the error %s", found, err, want)
		}
		if _, err := cache.HasNAR(t.Context(), named(t, narFile)); err == nil || !strings.HasSuffix(err.Error(), want) || WillNotPass(err) {
			t.Errorf("within the minute, HasNAR gave the error %v, want one that may pass and ends in %s", err, want)
		}
		if requests.Load() != maxAttempts {
			t.Errorf("within the minute, the cache got %d more requests", requests.Load()-maxAttempts)
		}
		time.Sleep(time.Nanosecond)

		if _, found, err := cache.Lookup(t.Context(), storePath(t, baseName)); !found || err != nil {
			t.Errorf("after the minute, Lookup gave found %v and the error %v", found, err)
		}
	})
}

func TestAURLThatNixCannotReadDoesNotSkipTheCache(t *testing.T) {
	server := fakeCache(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/"+narFile {
			firstByte(nar)(w, r)
			return
		}
		io.WriteString(w, helloNarinfo)
	})
	client, _ := clientWithoutWaits("")
	cache := open(t, client, server.URL)

	_, err := cache.HasNAR(t.Context(), named(t, "nar/a b"))
	if !errors.Is(err, errNARURL) || !WillNotPass(err) {
		t.Fatalf("HasNAR gave the error %v, want one that will not pass", err)
	}

	if has, err := cache.HasNAR(t.Context(), named(t, narFile)); !has || err != nil {
		t.Errorf("for the next path, HasNAR gave %v and the error %v", has, err)
	}
}

func TestHasNARStopsWhenCancelled(t *testing.T) {
	arrived := make(chan struct{})
	server := fakeCache(t, func(_ http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	})
	client, _ := clientWithoutWaits("")
	cache := open(t, client, server.URL)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-arrived
		cancel()
	}()

	has, err := cache.HasNAR(ctx, named(t, narFile))

	if has || !errors.Is(err, context.Canceled) {
		t.Errorf("HasNAR gave %v and the error %v", has, err)
	}
}

func TestHasNARStopsWhenCancelledWhileItWaitsForASlot(t *testing.T) {
	folder := t.TempDir()
	writeFile(t, folder, cacheInfoFile, storeDirLine)
	if err := os.Mkdir(filepath.Join(folder, "nar"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, folder, narFile, nar)
	client, _ := clientWithoutWaits("")
	cache := open(t, client, "file://"+folder)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// With a free slot the select may take either, so one run does not show it.
	for range 200 {
		if has, err := cache.HasNAR(ctx, named(t, narFile)); has || !errors.Is(err, context.Canceled) {
			t.Fatalf("with a free slot, HasNAR gave %v and the error %v", has, err)
		}
	}
	for range MaxParallelRequests {
		client.slots <- struct{}{}
	}
	if has, err := cache.HasNAR(ctx, named(t, narFile)); has || !errors.Is(err, context.Canceled) {
		t.Errorf("without a free slot, HasNAR gave %v and the error %v", has, err)
	}
}
