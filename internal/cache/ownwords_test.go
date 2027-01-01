package cache

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Takishima/nix-ready/internal/proxy"
)

// The resolver refuses a label of more than 63 bytes without asking a server.
var noSuchHost = "s3cret\u009b" + strings.Repeat("a", 64) + ".invalid"

// sending answers the first bytes of each connection with answer, whatever they ask.
func sending(t *testing.T, answer string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer connection.Close()
				connection.Read(make([]byte, 4096))
				io.WriteString(connection, answer)
				connection.(*net.TCPConn).CloseWrite()
				io.Copy(io.Discard, connection)
			}()
		}
	}()
	return listener.Addr().String()
}

func redirectingTo(t *testing.T, location string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestAnErrorHoldsNothingThatACacheSent(t *testing.T) {
	const tried = ", at attempt 5 of 5"
	for name, test := range map[string]struct{ cache, want string }{
		"a first line that is not HTTP":       {"http://" + sending(t, "SSH-2.0-s3cret\x1b[31m\r\n"), errUnreadable.Error()},
		"a status that is no number":          {"http://" + sending(t, "HTTP/1.1 s3cret OK\r\n\r\n"), errUnreadable.Error()},
		"a status line of a megabyte":         {"http://" + sending(t, "HTTP/1.1 "+strings.Repeat("x", 1<<20)), errUnreadable.Error()},
		"a header line without a colon":       {"http://" + sending(t, "HTTP/1.1 200 OK\r\ns3cret\u009b\r\n\r\n"), errUnreadable.Error()},
		"a length that is no number":          {"http://" + sending(t, "HTTP/1.1 200 OK\r\nContent-Length: s3cret\r\n\r\n"), errUnreadable.Error()},
		"an unknown Transfer-Encoding":        {"http://" + sending(t, "HTTP/1.1 200 OK\r\nTransfer-Encoding: s3cret\r\n\r\n"), errUnreadable.Error()},
		"a chunk length that is no number":    {"http://" + sending(t, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\ns3cret\r\n"), errUnreadable.Error()},
		"an answer that stops in its body":    {"http://" + sending(t, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nStoreDir"), errCutShort.Error()},
		"no answer":                           {"http://" + sending(t, ""), errCutShort.Error()},
		"a plain answer to a TLS handshake":   {"https://" + sending(t, "s3cret\r\n"), errUnreadable.Error()},
		"a redirect to a name that is none":   {redirectingTo(t, "http://"+noSuchHost+"/"), "after a redirect: " + errHostName.Error()},
		"a redirect to a port that is closed": {redirectingTo(t, "http://127.0.0.1:1/s3cret"), "after a redirect: " + syscall.ECONNREFUSED.Error()},
		"a redirect to a port that is none":   {redirectingTo(t, "http://127.0.0.1:99999/s3cret"), "after a redirect: " + errNoConnection.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := clientWithoutWaits("")
			t.Cleanup(client.transport.CloseIdleConnections)

			_, err := client.Open(t.Context(), test.cache)

			if want := `Get "` + test.cache + "/" + cacheInfoFile + `": ` + test.want + tried; err == nil || err.Error() != want {
				t.Errorf("Open gave the error %.300v, want %s", err, want)
			}
		})
	}
}

func TestAnErrorHoldsNothingThatAProxySent(t *testing.T) {
	const fiveTimes = ", at attempt 5 of 5"
	for name, test := range map[string]struct {
		cache, variable, answer string
		want                    error
		tried                   string
	}{
		"no HTTP, for a cache over HTTP":  {"http://cache.example.org", "http://%s", "SSH-2.0-s3cret\x1b[31m\r\n", errUnreadable, fiveTimes},
		"no HTTP, for a cache over HTTPS": {"https://cache.example.org", "http://%s", "HTTP/1.1 s3cret\u009b\r\n\r\n", errUnreadable, fiveTimes},
		"no SOCKS":                        {"http://cache.example.org", "socks5h://%s", "SSH-2.0-s3cret\r\n", proxy.SOCKSError("did not answer as a SOCKS5 proxy"), fiveTimes},
		"SOCKS that refuses the login":    {"http://cache.example.org", "socks5h://user:s3cret@%s", "\x05\x02\x01\x01", proxy.SOCKSError("refused the login"), ""},
		"SOCKS that refuses to connect":   {"http://cache.example.org", "socks5h://%s", "\x05\x00\x05\x02\x00\x03\x06s3cret\x00\x00", proxy.SOCKSError("refused the connection with code 2"), fiveTimes},
		"SOCKS that hangs up":             {"http://cache.example.org", "socks5h://%s", "\x05", errCutShort, fiveTimes},
		"no TLS, for a proxy over HTTPS":  {"http://cache.example.org", "https://%s", "s3cret\r\n", errNoConnection, fiveTimes},
		"a tunnel that is refused":        {"https://cache.example.org", "http://%s", "HTTP/1.1 502 s3cret\r\n\r\n", tunnelRefused(502), fiveTimes},
	} {
		t.Run(name, func(t *testing.T) {
			address := sending(t, test.answer)
			client, _ := clientThrough(t, proxy.Variables{All: proxy.Variable{Name: "ALL_PROXY", Value: fmt.Sprintf(test.variable, address)}})

			_, err := client.Open(t.Context(), test.cache)

			want := fmt.Sprintf("Get %q: through the proxy %q: %v%s", test.cache+"/"+cacheInfoFile, address, test.want, test.tried)
			if err == nil || err.Error() != want {
				t.Errorf("Open gave the error %.300v, want %s", err, want)
			}
		})
	}
}

func selfSigned(t *testing.T, change func(*x509.Certificate)) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{"s3cret.example"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	change(template)
	encoded, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{encoded}, PrivateKey: key}
}

func TestACertificateThatFailsIsAnErrorWithoutItsNames(t *testing.T) {
	for name, test := range map[string]struct {
		change  func(*x509.Certificate)
		trusted bool
		want    error
	}{
		"signed by an authority that is not trusted": {func(*x509.Certificate) {}, false, errUntrusted},
		"for another name":                           {func(c *x509.Certificate) { c.IPAddresses = nil }, true, errOtherName},
		"expired":                                    {func(c *x509.Certificate) { c.NotAfter = c.NotBefore }, true, errExpired},
		"for a client":                               {func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} }, true, errBadCertificate},
	} {
		t.Run(name, func(t *testing.T) {
			presented := selfSigned(t, test.change)
			server := httptest.NewUnstartedServer(respond(200, storeDirLine))
			server.TLS = &tls.Config{Certificates: []tls.Certificate{presented}}
			server.Config.ErrorLog = log.New(io.Discard, "", 0)
			server.StartTLS()
			t.Cleanup(server.Close)
			client, _ := clientWithoutWaits("")
			if test.trusted {
				leaf, _ := x509.ParseCertificate(presented.Certificate[0])
				trusted := x509.NewCertPool()
				trusted.AddCert(leaf)
				client.transport.TLSClientConfig = &tls.Config{RootCAs: trusted}
			}

			_, err := client.Open(t.Context(), server.URL)

			if want := `Get "` + server.URL + "/" + cacheInfoFile + `": ` + test.want.Error() + ", at attempt 5 of 5"; err == nil || err.Error() != want {
				t.Errorf("Open gave the error %v, want %s", err, want)
			}
		})
	}
}

func TestATimeoutOfTheNetworkIsNotThatOfTheRequest(t *testing.T) {
	silentResolver := &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "i/o timeout", Name: "s3cret", IsTimeout: true}}

	if err := transientUnlessFinal(inOwnWords(silentResolver)); err != errTimedOut {
		t.Errorf("got the error %v, want %v and no other attempt", err, errTimedOut)
	}
}

func TestATimeoutAfterARedirectIsNotTriedAgain(t *testing.T) {
	silent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(silent.Close)
	client, delays := clientWithoutWaits("")
	t.Cleanup(client.transport.CloseIdleConnections)
	client.timeout = 100 * time.Millisecond

	_, err := client.Open(t.Context(), redirectingTo(t, silent.URL))

	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "after a redirect: ") || len(*delays) != 0 {
		t.Errorf("Open gave the error %v and tried again %d times, want a timeout after a redirect and 0", err, len(*delays))
	}
}
