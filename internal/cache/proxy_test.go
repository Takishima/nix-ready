package cache

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Takishima/nix-ready/internal/proxy"
)

// fakeProxy answers a forwarded request as a cache that holds hello, joins a tunnel to the
// server at tunnelTo, and records each request with the login it brought for the proxy.
type fakeProxy struct {
	tunnelTo          string
	refuseTunnelsWith int
	neverAnswers      bool
	mu                sync.Mutex
	seen              []string
}

func (p *fakeProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	forProxy := &http.Request{Header: http.Header{"Authorization": r.Header["Proxy-Authorization"]}}
	login, password, _ := forProxy.BasicAuth()
	p.record(fmt.Sprintf("%s %s login=%s:%s", r.Method, r.RequestURI, login, password))
	switch {
	case p.neverAnswers:
		<-r.Context().Done()
	case r.Method != http.MethodConnect:
		asCache(w, r)
	case p.refuseTunnelsWith != 0:
		w.WriteHeader(p.refuseTunnelsWith)
	default:
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			panic(err)
		}
		io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n")
		join(client, p.tunnelTo)
	}
}

func (p *fakeProxy) record(request string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, request)
}

func (p *fakeProxy) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.seen)
}

func asCache(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/"+cacheInfoFile) {
		io.WriteString(w, storeDirLine)
		return
	}
	io.WriteString(w, helloNarinfo)
}

func join(client net.Conn, address string) {
	server, err := net.Dial("tcp", address)
	if err != nil {
		client.Close()
		return
	}
	go func() {
		io.Copy(server, client)
		server.Close()
	}()
	io.Copy(client, server)
	client.Close()
}

func startProxy(t *testing.T, through http.Handler) string {
	t.Helper()
	server := httptest.NewServer(through)
	t.Cleanup(server.Close)
	return server.Listener.Addr().String()
}

func clientThrough(t *testing.T, proxies proxy.Variables) (*Client, *[]time.Duration) {
	t.Helper()
	client, delays := withoutWaits(NewClient("/nix/store", "", proxies))
	t.Cleanup(client.transport.CloseIdleConnections)
	t.Cleanup(client.socks.CloseIdleConnections)
	return client, delays
}

func TestLookupAsksAnHTTPCacheThroughTheProxy(t *testing.T) {
	for _, test := range []struct{ cache, variable, login string }{
		{"http://cache.example.org", "%s", ":"},
		{"http://cache.example.org", "http://user:secret@%s", "user:secret"},
		{"http://cache.example.org", "http://us%%20er:p%%40ss@%s/", "us er:p@ss"},
		// Go's own rule would ask these two without the proxy.
		{"http://localhost:8080", "http://%s", ":"},
		{"http://127.0.0.1:8080", "http://%s", ":"},
	} {
		t.Run(test.cache+" "+test.variable, func(t *testing.T) {
			through := &fakeProxy{}
			value := fmt.Sprintf(test.variable, startProxy(t, through))
			client, _ := clientThrough(t, proxy.Variables{HTTP: proxy.Variable{Name: "http_proxy", Value: value}})

			_, found, err := open(t, client, test.cache).Lookup(t.Context(), storePath(t, baseName))

			if !found || err != nil {
				t.Errorf("Lookup gave found %v and the error %v", found, err)
			}
			want := []string{
				"GET " + test.cache + "/" + cacheInfoFile + " login=" + test.login,
				"GET " + test.cache + "/" + narinfoFile + " login=" + test.login,
			}
			if got := through.requests(); !slices.Equal(got, want) {
				t.Errorf("the proxy saw %q, want %q", got, want)
			}
		})
	}
}

func TestLookupAsksAnHTTPSCacheThroughATunnel(t *testing.T) {
	secure := httptest.NewTLSServer(http.HandlerFunc(asCache))
	t.Cleanup(secure.Close)
	through := &fakeProxy{tunnelTo: secure.Listener.Addr().String()}
	value := "http://user:secret@" + startProxy(t, through)
	client, _ := clientThrough(t, proxy.Variables{HTTPS: proxy.Variable{Name: "https_proxy", Value: value}})
	client.transport.TLSClientConfig = secure.Client().Transport.(*http.Transport).TLSClientConfig

	_, found, err := open(t, client, "https://example.com").Lookup(t.Context(), storePath(t, baseName))

	if !found || err != nil {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
	if got, want := through.requests(), []string{"CONNECT example.com:443 login=user:secret"}; !slices.Equal(got, want) {
		t.Errorf("the proxy saw %q, want %q", got, want)
	}
}

// fakeSOCKS takes a login when it is offered one, joins each connection to the server at
// upstream, and records what each connection asked for.
type fakeSOCKS struct {
	upstream string
	mu       sync.Mutex
	asked    []string
}

func startSOCKS(t *testing.T, network, upstream string) (*fakeSOCKS, string) {
	t.Helper()
	address := "127.0.0.1:0"
	if network == "unix" {
		// A socket path holds 107 bytes at most, and t.TempDir has the name of the test in it.
		folder, err := os.MkdirTemp("", "socks")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(folder) })
		address = filepath.Join(folder, "proxy")
	}
	listener, err := net.Listen(network, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	through := &fakeSOCKS{upstream: upstream}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go through.serve(client)
		}
	}()
	return through, listener.Addr().String()
}

func (p *fakeSOCKS) serve(client net.Conn) {
	read := func(length byte) []byte {
		bytes := make([]byte, length)
		io.ReadFull(client, bytes)
		return bytes
	}
	upToZero := func() string {
		var text []byte
		for next := read(1)[0]; next != 0; next = read(1)[0] {
			text = append(text, next)
		}
		return string(text)
	}
	login, host, granted := "none", "an address", []byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	var port []byte
	if version := read(1)[0]; version == 4 {
		request := read(7)
		login, port, granted = upToZero(), request[1:3], []byte{0, 90, 0, 0, 0, 0, 0, 0}
		if request[3] == 0 && request[4] == 0 && request[5] == 0 {
			host = upToZero()
		}
	} else {
		if methods := read(read(1)[0]); slices.Contains(methods, 2) {
			client.Write([]byte{5, 2})
			user := read(read(2)[1])
			login = string(user) + ":" + string(read(read(1)[0]))
			client.Write([]byte{1, 0})
		} else {
			client.Write([]byte{5, 0})
		}
		switch read(4)[3] {
		case 1:
			read(net.IPv4len)
		case 4:
			read(net.IPv6len)
		default:
			host = string(read(read(1)[0]))
		}
		port = read(2)
	}
	p.mu.Lock()
	p.asked = append(p.asked, fmt.Sprintf("login %s, to %s, port %d", login, host, binary.BigEndian.Uint16(port)))
	p.mu.Unlock()
	client.Write(granted)
	join(client, p.upstream)
}

func (p *fakeSOCKS) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.asked)
}

func TestLookupAsksThroughASOCKSProxy(t *testing.T) {
	secure := httptest.NewTLSServer(http.HandlerFunc(asCache))
	t.Cleanup(secure.Close)
	plain := fakeCache(t, respond(200, helloNarinfo))
	for _, test := range []struct{ cache, variable, want string }{
		{"http://cache.example.org", "socks5h://%s", "login none, to cache.example.org, port 80"},
		{"http://localhost:8080", "socks5://%s", "login none, to an address, port 8080"},
		{"http://cache.example.org", "socks5h://user:secret@%s", "login user:secret, to cache.example.org, port 80"},
		{"http://cache.example.org", "socks5h://:secret@%s", "login :secret, to cache.example.org, port 80"},
		{"http://cache.example.org", "socks5h://@%s", "login :, to cache.example.org, port 80"},
		{"http://cache.example.org", "socks4a://someone@%s", "login someone, to cache.example.org, port 80"},
		{"http://localhost:8080", "socks4://%s", "login , to an address, port 8080"},
		{"http://localhost:8080", "socks://%s", "login , to an address, port 8080"},
		{"https://example.com", "socks5h://%s", "login none, to example.com, port 443"},
	} {
		t.Run(test.cache+" "+test.variable, func(t *testing.T) {
			upstream := plain
			if strings.HasPrefix(test.cache, "https:") {
				upstream = secure
			}
			through, address := startSOCKS(t, "tcp", upstream.Listener.Addr().String())
			client, _ := clientThrough(t, proxy.Variables{All: proxy.Variable{Name: "all_proxy", Value: fmt.Sprintf(test.variable, address)}})
			client.socks.TLSClientConfig = secure.Client().Transport.(*http.Transport).TLSClientConfig
			client.timeout = 5 * time.Second

			_, found, err := open(t, client, test.cache).Lookup(t.Context(), storePath(t, baseName))

			if !found || err != nil {
				t.Errorf("Lookup gave found %v and the error %v", found, err)
			}
			if got, want := through.requests(), []string{test.want}; !slices.Equal(got, want) {
				t.Errorf("the proxy was asked for %q, want %q", got, want)
			}
		})
	}
}

func TestLookupAsksThroughASOCKSProxyOnASocket(t *testing.T) {
	through, socket := startSOCKS(t, "unix", fakeCache(t, respond(200, helloNarinfo)).Listener.Addr().String())
	client, _ := clientThrough(t, proxy.Variables{HTTP: proxy.Variable{Name: "http_proxy", Value: "socks5h://localhost" + socket}})

	_, found, err := open(t, client, "http://cache.example.org").Lookup(t.Context(), storePath(t, baseName))

	if !found || err != nil {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
	if got, want := through.requests(), []string{"login none, to cache.example.org, port 80"}; !slices.Equal(got, want) {
		t.Errorf("the proxy was asked for %q, want %q", got, want)
	}
}

func TestAProxyOnASocketThatFailsIsAnErrorThatNamesTheSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "none")
	client, _ := clientThrough(t, proxy.Variables{HTTP: proxy.Variable{Name: "http_proxy", Value: "socks5h://localhost" + socket}})

	_, err := client.Open(t.Context(), "http://cache.example.org")

	want := fmt.Sprintf("Get %q: through the proxy %q: %v, at attempt 5 of 5", "http://cache.example.org/"+cacheInfoFile, socket, syscall.ENOENT)
	if err == nil || err.Error() != want {
		t.Errorf("Open gave the error %v, want %s", err, want)
	}
}

func TestAnHTTPSCacheIsAskedOverHTTP2ThroughASOCKSProxy(t *testing.T) {
	protocols := make(chan string, 1)
	secure := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protocols <- r.Proto
		asCache(w, r)
	}))
	secure.EnableHTTP2 = true
	secure.StartTLS()
	t.Cleanup(secure.Close)
	_, address := startSOCKS(t, "tcp", secure.Listener.Addr().String())
	client, _ := clientThrough(t, proxy.Variables{All: proxy.Variable{Name: "all_proxy", Value: "socks5h://" + address}})
	client.socks.TLSClientConfig = secure.Client().Transport.(*http.Transport).TLSClientConfig

	open(t, client, "https://example.com")

	if got := <-protocols; got != "HTTP/2.0" {
		t.Errorf("Open asked over %s, want HTTP/2.0", got)
	}
}

func TestASpellingOfAHostThatNoProxyDoesNotNameIsAskedThroughTheSOCKSProxy(t *testing.T) {
	server := fakeCache(t, respond(200, helloNarinfo))
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	through, address := startSOCKS(t, "tcp", server.Listener.Addr().String())
	client, _ := clientThrough(t, proxy.Variables{
		All:     proxy.Variable{Name: "all_proxy", Value: "socks5h://" + address},
		NoProxy: proxy.Variable{Name: "no_proxy", Value: "localhost"},
	})

	open(t, client, "http://localhost:"+port)
	// The full-width l makes another spelling of localhost, and Go keeps one pool for the two.
	open(t, client, "http://\uff4cocalhost:"+port)

	if got, want := through.requests(), []string{"login none, to localhost, port " + port}; !slices.Equal(got, want) {
		t.Errorf("the proxy was asked for %q, want %q", got, want)
	}
}

func TestASOCKSProxyThatNeverAnswersIsLeftWhenTheRequestTimesOut(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	left := make(chan struct{})
	go func() {
		silent, err := listener.Accept()
		if err != nil {
			return
		}
		defer silent.Close()
		io.Copy(io.Discard, silent)
		close(left)
	}()
	client, _ := clientThrough(t, proxy.Variables{HTTP: proxy.Variable{Name: "http_proxy", Value: "socks5h://" + listener.Addr().String()}})
	client.timeout = 100 * time.Millisecond

	_, err = client.Open(t.Context(), "http://cache.example.org")

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Open gave the error %v, want %v", err, context.DeadlineExceeded)
	}
	select {
	case <-left:
	case <-time.After(5 * time.Second):
		t.Error("the connection to the proxy stayed open after the request timed out")
	}
}

func TestLookupGoesDirectForAHostThatNoProxyNames(t *testing.T) {
	server := fakeCache(t, respond(200, helloNarinfo))
	through := &fakeProxy{}
	client, _ := clientThrough(t, proxy.Variables{
		HTTP:    proxy.Variable{Name: "http_proxy", Value: startProxy(t, through)},
		NoProxy: proxy.Variable{Name: "no_proxy", Value: "127.0.0.0/8"},
	})

	_, found, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

	if got := through.requests(); !found || err != nil || len(got) != 0 {
		t.Errorf("Lookup gave found %v and the error %v, and the proxy saw %q", found, err, got)
	}
}

func TestARedirectIsAskedThroughTheProxyOfItsOwnHost(t *testing.T) {
	server := fakeCache(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://second.example/moved", http.StatusFound)
	})
	through := &fakeProxy{}
	client, _ := clientThrough(t, proxy.Variables{
		HTTP:    proxy.Variable{Name: "http_proxy", Value: startProxy(t, through)},
		NoProxy: proxy.Variable{Name: "no_proxy", Value: "127.0.0.1"},
	})

	_, found, err := open(t, client, server.URL).Lookup(t.Context(), storePath(t, baseName))

	if !found || err != nil {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
	if got, want := through.requests(), []string{"GET http://second.example/moved login=:"}; !slices.Equal(got, want) {
		t.Errorf("the proxy saw %q, want %q", got, want)
	}
}

func TestAProxyThatFailsIsAnErrorThatNamesIt(t *testing.T) {
	for name, test := range map[string]struct {
		cache, proxy string
		wantRetries  int
	}{
		"a lost connection, for a cache over HTTP":  {"http://cache.example.org", startProxy(t, http.HandlerFunc(hangUp)), 4},
		"a lost connection, for a cache over HTTPS": {"https://cache.example.org", startProxy(t, http.HandlerFunc(hangUp)), 4},
		"a tunnel that the proxy cannot open":       {"https://cache.example.org", startProxy(t, &fakeProxy{refuseTunnelsWith: http.StatusBadGateway}), 4},
		"a tunnel that the proxy refuses":           {"https://cache.example.org", startProxy(t, &fakeProxy{refuseTunnelsWith: http.StatusProxyAuthRequired}), 0},
	} {
		t.Run(name, func(t *testing.T) {
			client, delays := clientThrough(t, proxy.Variables{All: proxy.Variable{Name: "ALL_PROXY", Value: test.proxy}})

			_, err := client.Open(t.Context(), test.cache)

			if err == nil || !strings.Contains(err.Error(), test.cache+"/"+cacheInfoFile) || !strings.Contains(err.Error(), `through the proxy "`+test.proxy+`": `) {
				t.Errorf("Open gave the error %v, want one that names the file and the proxy %s", err, test.proxy)
			}
			if len(*delays) != test.wantRetries {
				t.Errorf("Open tried again %d times, want %d", len(*delays), test.wantRetries)
			}
		})
	}
}

func TestATimeoutThroughAProxyIsNotTriedAgain(t *testing.T) {
	for _, address := range []string{"http://cache.example.org", "https://cache.example.org"} {
		t.Run(address, func(t *testing.T) {
			value := startProxy(t, &fakeProxy{neverAnswers: true})
			client, delays := clientThrough(t, proxy.Variables{All: proxy.Variable{Name: "all_proxy", Value: value}})
			client.timeout = time.Millisecond

			_, err := client.Open(t.Context(), address)

			var timeout interface{ Timeout() bool }
			if !errors.As(err, &timeout) || !timeout.Timeout() || len(*delays) != 0 {
				t.Errorf("Open gave the error %v and tried again %d times, want a timeout and 0", err, len(*delays))
			}
		})
	}
}

func TestAProxyVariableThatCannotBeUsedIsNotTriedAgain(t *testing.T) {
	for _, value := range []string{"ftp://user:secret@127.0.0.1:1080", "http://user:secret@127.0.0.1:65536"} {
		t.Run(value, func(t *testing.T) {
			client, delays := clientThrough(t, proxy.Variables{HTTP: proxy.Variable{Name: "http_proxy", Value: value}})

			_, err := client.Open(t.Context(), "http://cache.example.org")

			var unusable *proxy.VariableError
			if !errors.As(err, &unusable) || unusable.Name != "http_proxy" || strings.Contains(err.Error(), "secret") {
				t.Errorf("Open gave the error %v, want one about http_proxy that leaves its value out", err)
			}
			if len(*delays) != 0 {
				t.Errorf("Open tried again %d times", len(*delays))
			}
		})
	}
}

func TestATunnelThatTheProxyRefusesIsAnErrorWithItsStatusAlone(t *testing.T) {
	refusing := startProxy(t, &fakeProxy{refuseTunnelsWith: http.StatusProxyAuthRequired})
	client, _ := clientThrough(t, proxy.Variables{HTTPS: proxy.Variable{Name: "https_proxy", Value: refusing}})

	_, err := client.Open(t.Context(), "https://cache.example.org")

	if err == nil || !strings.Contains(err.Error(), "HTTP status 407 for the tunnel") || strings.Contains(err.Error(), "Proxy Authentication Required") {
		t.Errorf("Open gave the error %v, want the status 407 without the text that the proxy sent", err)
	}
}
