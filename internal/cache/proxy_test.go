package cache

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Takishima/nix-ready/internal/proxy"
)

// fakeProxy answers a forwarded request as a cache that holds hello, joins a tunnel to the
// server at tunnelTo, and records each request with the login it brought for the proxy.
type fakeProxy struct {
	tunnelTo      string
	refuseTunnels bool
	neverAnswers  bool
	mu            sync.Mutex
	seen          []string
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
	case p.refuseTunnels:
		w.WriteHeader(http.StatusProxyAuthRequired)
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

func TestLookupAsksThroughASOCKS5Proxy(t *testing.T) {
	server := fakeCache(t, respond(200, helloNarinfo))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	asked := make(chan string, 1)
	go func() {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		greeting, request := make([]byte, 3), make([]byte, 5)
		io.ReadFull(client, greeting)
		client.Write([]byte{5, 0})
		io.ReadFull(client, request)
		nameAndPort := make([]byte, int(request[4])+2)
		io.ReadFull(client, nameAndPort)
		name, port := nameAndPort[:request[4]], binary.BigEndian.Uint16(nameAndPort[request[4]:])
		asked <- fmt.Sprintf("%v %s:%d", request[:4], name, port)
		client.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		join(client, server.Listener.Addr().String())
	}()
	value := "socks5://" + listener.Addr().String()
	client, _ := clientThrough(t, proxy.Variables{All: proxy.Variable{Name: "all_proxy", Value: value}})

	_, found, err := open(t, client, "http://cache.example.org").Lookup(t.Context(), storePath(t, baseName))

	if !found || err != nil {
		t.Errorf("Lookup gave found %v and the error %v", found, err)
	}
	if got, want := <-asked, "[5 1 0 3] cache.example.org:80"; got != want {
		t.Errorf("the proxy was asked for %q, want %q", got, want)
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
	for name, test := range map[string]struct{ cache, proxy string }{
		"a lost connection, for a cache over HTTP":  {"http://cache.example.org", startProxy(t, http.HandlerFunc(hangUp))},
		"a lost connection, for a cache over HTTPS": {"https://cache.example.org", startProxy(t, http.HandlerFunc(hangUp))},
		"a tunnel that the proxy refuses":           {"https://cache.example.org", startProxy(t, &fakeProxy{refuseTunnels: true})},
	} {
		t.Run(name, func(t *testing.T) {
			client, delays := clientThrough(t, proxy.Variables{All: proxy.Variable{Name: "ALL_PROXY", Value: test.proxy}})

			_, err := client.Open(t.Context(), test.cache)

			if err == nil || !strings.Contains(err.Error(), test.cache+"/"+cacheInfoFile) || !strings.Contains(err.Error(), `through the proxy "`+test.proxy+`": `) {
				t.Errorf("Open gave the error %v, want one that names the file and the proxy %s", err, test.proxy)
			}
			if len(*delays) != 4 {
				t.Errorf("Open tried again %d times, want 4", len(*delays))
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
	for _, value := range []string{"socks4://user:secret@127.0.0.1:1080", "http://user:secret@127.0.0.1:65536"} {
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
	refusing := startProxy(t, &fakeProxy{refuseTunnels: true})
	client, _ := clientThrough(t, proxy.Variables{HTTPS: proxy.Variable{Name: "https_proxy", Value: refusing}})

	_, err := client.Open(t.Context(), "https://cache.example.org")

	if err == nil || !strings.Contains(err.Error(), "HTTP status 407 for the tunnel") || strings.Contains(err.Error(), "Proxy Authentication Required") {
		t.Errorf("Open gave the error %v, want the status 407 without the text that the proxy sent", err)
	}
}
