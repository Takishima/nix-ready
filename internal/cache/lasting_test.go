package cache

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Takishima/nix-ready/internal/proxy"
)

func cacheInfoAnswering(t *testing.T, status int, body string) string {
	t.Helper()
	server := httptest.NewServer(respond(status, body))
	t.Cleanup(server.Close)
	return server.URL
}

func TestWhichErrorsWillNotPass(t *testing.T) {
	lookup := func(narinfos http.HandlerFunc) func(*testing.T, *Client) error {
		return func(t *testing.T, client *Client) error {
			_, _, err := open(t, client, fakeCache(t, narinfos).URL).Lookup(t.Context(), storePath(t, baseName))
			return err
		}
	}
	openOf := func(address func(*testing.T) string) func(*testing.T, *Client) error {
		return func(t *testing.T, client *Client) error {
			_, err := client.Open(t.Context(), address(t))
			return err
		}
	}
	plain := func(address string) func(*testing.T) string {
		return func(*testing.T) string { return address }
	}
	inFolder := func(narinfo func(t *testing.T, file string)) func(*testing.T, *Client) error {
		return func(t *testing.T, client *Client) error {
			folder := t.TempDir()
			narinfo(t, filepath.Join(folder, narinfoFile))
			_, _, err := open(t, client, "file://"+folder).Lookup(t.Context(), storePath(t, baseName))
			return err
		}
	}

	throughSOCKS := func(scheme, login, answer string) proxy.Variables {
		return proxy.Variables{All: proxy.Variable{Name: "all_proxy", Value: scheme + "://" + login + sending(t, answer)}}
	}

	type test struct {
		name        string
		failure     func(*testing.T, *Client) error
		proxies     proxy.Variables
		want        bool
		wantRetries int
	}
	tests := []test{
		{name: "a lost connection", failure: lookup(hangUp), wantRetries: 4},
		{name: "a certificate that is not trusted", wantRetries: 4, failure: openOf(func(t *testing.T) string {
			server := httptest.NewTLSServer(withCacheInfo(respond(http.StatusOK, helloNarinfo)))
			t.Cleanup(server.Close)
			return server.URL
		})},
		{name: "nix-cache-info with a 503", failure: openOf(func(t *testing.T) string {
			return cacheInfoAnswering(t, http.StatusServiceUnavailable, "")
		}), wantRetries: 4},
		{name: "a narinfo that a folder cache cannot read", failure: inFolder(func(t *testing.T, file string) {
			if err := os.Mkdir(file, 0o700); err != nil {
				t.Fatal(err)
			}
		})},
		// A lookup does not try a timeout again, and a wait asks again all the same.
		{name: "a timeout", failure: func(t *testing.T, client *Client) error {
			cache := open(t, client, fakeCache(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }).URL)
			client.timeout = time.Millisecond
			_, _, err := cache.Lookup(t.Context(), storePath(t, baseName))
			return err
		}},
		// The answer that could not be decoded was for another file of the cache.
		{name: "a cache that is skipped after an error that will not pass", failure: func(t *testing.T, client *Client) error {
			cache := open(t, client, fakeCache(t, encoded(helloNarinfo, "compress")).URL)
			if _, _, err := cache.Lookup(t.Context(), storePath(t, baseName)); !WillNotPass(err) {
				t.Fatalf("WillNotPass(%v) = false for the lookup that is not skipped", err)
			}
			_, _, err := cache.Lookup(t.Context(), storePath(t, strings.Repeat("1", 32)+"-lib"))
			return err
		}},
		// The first upload to a new cache writes nix-cache-info.
		{name: "no nix-cache-info", failure: openOf(func(t *testing.T) string {
			return cacheInfoAnswering(t, http.StatusNotFound, "")
		})},
		{name: "nix-cache-info that the cache refuses", failure: openOf(func(t *testing.T) string {
			return cacheInfoAnswering(t, http.StatusForbidden, "")
		})},
		{name: "a cache that asks to wait longer than a lookup waits", failure: lookup(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "300")
			w.WriteHeader(http.StatusServiceUnavailable)
		})},
		{name: "a tunnel that the proxy cannot open", wantRetries: 4, failure: openOf(plain("https://cache.example.org")), proxies: proxy.Variables{
			HTTPS: proxy.Variable{Name: "https_proxy", Value: startProxy(t, &fakeProxy{refuseTunnelsWith: http.StatusBadGateway})},
		}},
		{name: "no SOCKS in the answer of the proxy", wantRetries: 4, failure: openOf(plain("http://cache.example.org")),
			proxies: throughSOCKS("socks5h", "", "SSH-2.0\r\n")},
		{name: "a SOCKS proxy that refuses the connection", wantRetries: 4, failure: openOf(plain("http://cache.example.org")),
			proxies: throughSOCKS("socks5h", "", "\x05\x00\x05\x05\x00\x01\x00\x00\x00\x00\x00\x00")},
		{name: "errors for one path that may all pass", failure: func(*testing.T, *Client) error {
			return errors.Join(errors.Join(httpStatus(http.StatusBadGateway)), errors.New("lost"), httpStatus(http.StatusServiceUnavailable))
		}},

		{name: "a tunnel that the proxy refuses", want: true, failure: openOf(plain("https://cache.example.org")), proxies: proxy.Variables{
			HTTPS: proxy.Variable{Name: "https_proxy", Value: startProxy(t, &fakeProxy{refuseTunnelsWith: http.StatusProxyAuthRequired})},
		}},
		{name: "a proxy variable that cannot be used", want: true, failure: openOf(plain("http://cache.example.org")), proxies: proxy.Variables{
			HTTP: proxy.Variable{Name: "http_proxy", Value: "http://127.0.0.1:65536"},
		}},
		{name: "a login that the SOCKS proxy refuses", want: true, failure: openOf(plain("http://cache.example.org")),
			proxies: throughSOCKS("socks5h", "user:secret@", "\x05\x02\x01\x01")},
		{name: "a SOCKS proxy that takes none of the logins", want: true, failure: openOf(plain("http://cache.example.org")),
			proxies: throughSOCKS("socks5h", "user:secret@", "\x05\xff")},
		{name: "a user name too long for the SOCKS proxy", want: true, failure: openOf(plain("http://cache.example.org")),
			proxies: throughSOCKS("socks5h", strings.Repeat("u", 256)+":secret@", "\x05\x02")},
		{name: "a host name too long for the SOCKS proxy", want: true, failure: openOf(plain("http://" + strings.Repeat("n", 256))),
			proxies: throughSOCKS("socks5h", "", "")},
		{name: "an IPv6 address that a SOCKS4 proxy is asked for", want: true, failure: openOf(plain("http://[2001:db8::7]")),
			proxies: throughSOCKS("socks4", "", "")},
		{name: "more redirects than are followed", want: true, failure: lookup(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, r.URL.Path+"x", http.StatusFound)
		})},
		{name: "a redirect to no address of HTTP", want: true, failure: lookup(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "ftp://cache.example.org/", http.StatusFound)
		})},
		{name: "a redirect to an address with a login", want: true, failure: lookup(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://user:secret@cache.example.org/", http.StatusFound)
		})},
		{name: "an answer that is too large", want: true, failure: lookup(respond(http.StatusOK, strings.Repeat("x", maxFileSize+1)))},
		{name: "an answer in an encoding that is not decoded", want: true, failure: lookup(encoded(helloNarinfo, "compress"))},
		{name: "a narinfo that does not parse", want: true, failure: lookup(respond(http.StatusOK, "StorePath: /nix/store/hello\n"))},
		{name: "a narinfo in a folder cache that does not parse", want: true, failure: inFolder(func(t *testing.T, file string) {
			writeFile(t, filepath.Dir(file), filepath.Base(file), "StorePath: /nix/store/hello\n")
		})},
		{name: "nix-cache-info for another store directory", want: true, failure: openOf(func(t *testing.T) string {
			return cacheInfoAnswering(t, http.StatusOK, "StoreDir: /gnu/store\n")
		})},
		{name: "nix-cache-info with a Priority that is no number", want: true, failure: openOf(func(t *testing.T) string {
			return cacheInfoAnswering(t, http.StatusOK, storeDirLine+"Priority: high\n")
		})},
		{name: "a priority in the address that is no number", want: true, failure: openOf(func(t *testing.T) string {
			return cacheInfoAnswering(t, http.StatusOK, storeDirLine) + "?priority=high"
		})},
		{name: "an address that is no URL", want: true, failure: openOf(plain("cache.example.org:80"))},
		{name: "an address of another scheme", want: true, failure: openOf(plain("s3://bucket"))},
		{name: "an address with a login", want: true, failure: openOf(plain("https://user:secret@cache.example.org"))},
		{name: "errors for one path of which the last will not pass", want: true, failure: func(*testing.T, *Client) error {
			return errors.Join(errors.New("lost"), httpStatus(http.StatusServiceUnavailable), httpStatus(http.StatusUnauthorized))
		}},
		{name: "errors for one path of which that of a cache not opened will not pass", want: true, failure: func(*testing.T, *Client) error {
			return errors.Join(errors.Join(errors.New("lost"), lastingf("refused")), httpStatus(http.StatusServiceUnavailable))
		}},
	}
	for status, mayPass := range map[int]bool{
		204: false, 400: false, 401: false, 407: false, 418: false, 501: false, 505: false, 511: false,
		408: true, 429: true, 500: true, 502: true, 503: true, 504: true,
	} {
		row := test{name: fmt.Sprintf("the status %d", status), failure: lookup(respond(status, "")), want: !mayPass}
		if mayPass {
			row.wantRetries = 4
		}
		tests = append(tests, row)
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client, delays := clientThrough(t, test.proxies)

			err := test.failure(t, client)

			if err == nil {
				t.Fatal("got no error")
			}
			if got := WillNotPass(err); got != test.want {
				t.Errorf("WillNotPass(%v) = %v, want %v", err, got, test.want)
			}
			if len(*delays) != test.wantRetries {
				t.Errorf("the client tried again %d times after %v, want %d", len(*delays), err, test.wantRetries)
			}
		})
	}
}

func TestNoErrorIsNoneThatWillNotPass(t *testing.T) {
	if WillNotPass(nil) {
		t.Error("WillNotPass(nil) = true")
	}
}
