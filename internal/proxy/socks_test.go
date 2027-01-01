package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	noLoginChosen = "\x05\x00"
	loginChosen   = "\x05\x02"
	loginTaken    = "\x01\x00"
	opened5       = "\x05\x00\x00\x01\x7f\x00\x00\x01\x1f\x90"
	opened4       = "\x00\x5a\x00\x00\x00\x00\x00\x00"
	fromTheCache  = "hello"

	withoutLogin = "\x05\x01\x00"
	withLogin    = "\x05\x02\x00\x02"
	byNameTo80   = "\x05\x01\x00\x03\x0acache.test\x00\x50"
	ipv4         = "\xc0\x00\x02\x07"

	hangsUp      = ""
	neverAnswers = "never"
)

var ipv6 = string(netip.MustParseAddr("2001:db8::7").AsSlice())

// fakeSOCKS gives each connection the next script: it sends one answer of the script after
// each message of the client, and hangs up at the end of the script.
type fakeSOCKS struct {
	address string
	silent  chan struct{}
	mu      sync.Mutex
	got     [][]string
}

func startSOCKS(t *testing.T, network string, scripts ...[]string) *fakeSOCKS {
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
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		listener.Close()
	})
	fake := &fakeSOCKS{address: listener.Addr().String(), silent: make(chan struct{})}
	go func() {
		for _, script := range scripts {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			fake.connected()
			message := make([]byte, 1024)
			for _, answer := range script {
				length, err := client.Read(message)
				if err != nil {
					break
				}
				fake.received(message[:length])
				if answer == neverAnswers {
					close(fake.silent)
					<-done
					break
				}
				io.WriteString(client, answer)
			}
			client.Close()
		}
	}()
	return fake
}

func (f *fakeSOCKS) connected() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, []string{})
}

func (f *fakeSOCKS) received(message []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got[len(f.got)-1] = append(f.got[len(f.got)-1], string(message))
}

func (f *fakeSOCKS) sent() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

// soon ends a dial that waits for an answer that never comes.
func soon(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// lookingUp stands in for the resolver: a name has the addresses listed for it.
func lookingUp(names map[string][]string) lookUpFunc {
	return func(_ context.Context, _, host string) ([]netip.Addr, error) {
		var found []netip.Addr
		for _, text := range names[host] {
			found = append(found, netip.MustParseAddr(text))
		}
		if len(found) == 0 {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return found, nil
	}
}

func TestDialSOCKSSendsWhatCurlSends(t *testing.T) {
	resolver := lookingUp(map[string][]string{
		"cache.test": {"192.0.2.7"},
		"both.test":  {"192.0.2.7", "::ffff:192.0.2.8", "2001:db8::7"},
		"six.test":   {"2001:db8::7"},
	})
	for name, test := range map[string]struct {
		scheme string
		login  *url.Userinfo
		target string
		script []string
		want   []string
	}{
		"socks5h asks by name": {
			"socks5h", nil, "cache.test:80",
			[]string{noLoginChosen, opened5 + fromTheCache},
			[]string{withoutLogin, byNameTo80},
		},
		"socks5h asks for an IPv4 address as one": {
			"socks5h", nil, "192.0.2.7:443",
			[]string{noLoginChosen, opened5 + fromTheCache},
			[]string{withoutLogin, "\x05\x01\x00\x01" + ipv4 + "\x01\xbb"},
		},
		"socks5h asks for an IPv6 address as one": {
			"socks5h", nil, "[2001:db8::7]:443",
			[]string{noLoginChosen, opened5 + fromTheCache},
			[]string{withoutLogin, "\x05\x01\x00\x04" + ipv6 + "\x01\xbb"},
		},
		"socks5 looks the name up": {
			"socks5", nil, "cache.test:80",
			[]string{noLoginChosen, opened5 + fromTheCache},
			[]string{withoutLogin, "\x05\x01\x00\x01" + ipv4 + "\x00\x50"},
		},
		"socks5 asks for the IPv6 address of a name that has both": {
			"socks5", nil, "both.test:80",
			[]string{noLoginChosen, opened5 + fromTheCache},
			[]string{withoutLogin, "\x05\x01\x00\x04" + ipv6 + "\x00\x50"},
		},
		"a login": {
			"socks5h", url.UserPassword("user", "secret"), "cache.test:80",
			[]string{loginChosen, loginTaken, opened5 + fromTheCache},
			[]string{withLogin, "\x01\x04user\x06secret", byNameTo80},
		},
		"a login that the proxy does not ask for": {
			"socks5h", url.UserPassword("user", "secret"), "cache.test:80",
			[]string{noLoginChosen, opened5 + fromTheCache},
			[]string{withLogin, byNameTo80},
		},
		"a login without a user name": {
			"socks5h", url.UserPassword("", "secret"), "cache.test:80",
			[]string{loginChosen, loginTaken, opened5 + fromTheCache},
			[]string{withLogin, "\x01\x00\x06secret", byNameTo80},
		},
		"a login without a password": {
			"socks5h", url.UserPassword("user", ""), "cache.test:80",
			[]string{loginChosen, loginTaken, opened5 + fromTheCache},
			[]string{withLogin, "\x01\x04user\x00", byNameTo80},
		},
		"an empty login": {
			"socks5h", url.UserPassword("", ""), "cache.test:80",
			[]string{loginChosen, loginTaken, opened5 + fromTheCache},
			[]string{withLogin, "\x01\x00\x00", byNameTo80},
		},
		"a user name and a password of 255 bytes": {
			"socks5h", url.UserPassword(strings.Repeat("u", 255), strings.Repeat("p", 255)), "cache.test:80",
			[]string{loginChosen, loginTaken, opened5 + fromTheCache},
			[]string{withLogin, "\x01\xff" + strings.Repeat("u", 255) + "\xff" + strings.Repeat("p", 255), byNameTo80},
		},
		"a proxy that asks for a login it was not offered": {
			"socks5h", nil, "cache.test:80",
			[]string{loginChosen, loginTaken, opened5 + fromTheCache},
			[]string{withoutLogin, "\x01\x00\x00", byNameTo80},
		},
		"a name of 255 bytes": {
			"socks5h", nil, strings.Repeat("n", 255) + ":80",
			[]string{noLoginChosen, opened5 + fromTheCache},
			[]string{withoutLogin, "\x05\x01\x00\x03\xff" + strings.Repeat("n", 255) + "\x00\x50"},
		},
		"an answer that ends with a name": {
			"socks5h", nil, "cache.test:80",
			[]string{noLoginChosen, "\x05\x00\x00\x03\x05proxy\x1f\x90" + fromTheCache},
			[]string{withoutLogin, byNameTo80},
		},
		"an answer that ends with an IPv6 address": {
			"socks5h", nil, "cache.test:80",
			[]string{noLoginChosen, "\x05\x00\x00\x04" + ipv6 + "\x1f\x90" + fromTheCache},
			[]string{withoutLogin, byNameTo80},
		},
		"socks4 looks the name up": {
			"socks4", nil, "cache.test:80",
			[]string{opened4 + fromTheCache},
			[]string{"\x04\x01\x00\x50" + ipv4 + "\x00"},
		},
		"socks4 asks for the IPv4 address of a name that has both": {
			"socks4", nil, "both.test:80",
			[]string{opened4 + fromTheCache},
			[]string{"\x04\x01\x00\x50" + ipv4 + "\x00"},
		},
		"socks4 sends the user name": {
			"socks4", url.UserPassword("someone", "secret"), "192.0.2.7:443",
			[]string{opened4 + fromTheCache},
			[]string{"\x04\x01\x01\xbb" + ipv4 + "someone\x00"},
		},
		"socks4a asks by name": {
			"socks4a", url.User("someone"), "cache.test:80",
			[]string{opened4 + fromTheCache},
			[]string{"\x04\x01\x00\x50\x00\x00\x00\x01someone\x00cache.test\x00"},
		},
		"socks4a asks for an address as a name": {
			"socks4a", nil, "192.0.2.7:80",
			[]string{opened4 + fromTheCache},
			[]string{"\x04\x01\x00\x50\x00\x00\x00\x01\x00192.0.2.7\x00"},
		},
		"socks4a with a name of 254 bytes": {
			"socks4a", nil, strings.Repeat("n", 254) + ":80",
			[]string{opened4 + fromTheCache},
			[]string{"\x04\x01\x00\x50\x00\x00\x00\x01\x00" + strings.Repeat("n", 254) + "\x00"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake := startSOCKS(t, "tcp", test.script)

			conn, err := dialSOCKS(soon(t), &url.URL{Scheme: test.scheme, Host: fake.address, User: test.login}, test.target, resolver, true)

			if err != nil {
				t.Fatalf("dialSOCKS gave the error %v", err)
			}
			defer conn.Close()
			if got, want := fake.sent(), [][]string{test.want}; !reflect.DeepEqual(got, want) {
				t.Errorf("the proxy got %q, want %q", got, want)
			}
			next := make([]byte, len(fromTheCache))
			if _, err := io.ReadFull(conn, next); err != nil || string(next) != fromTheCache {
				t.Errorf("the connection then gave %q, %v, want %q", next, err, fromTheCache)
			}
		})
	}
}

func TestDialSOCKSReachesAProxyOnASocket(t *testing.T) {
	for scheme, script := range map[string][]string{
		"socks5h": {noLoginChosen, opened5 + fromTheCache},
		"socks4a": {opened4 + fromTheCache},
	} {
		t.Run(scheme, func(t *testing.T) {
			fake := startSOCKS(t, "unix", script)

			conn, err := DialSOCKS(soon(t), &url.URL{Scheme: scheme, Path: fake.address}, "cache.test:80")

			if err != nil {
				t.Fatalf("DialSOCKS gave the error %v", err)
			}
			conn.Close()
			if got := fake.sent(); len(got) != 1 || len(got[0]) != len(script) {
				t.Errorf("the proxy got %q, want one connection with %d messages", got, len(script))
			}
		})
	}
}

func TestDialSOCKSAsksForTheIPv4AddressWhenTheProxyCannotReachTheIPv6One(t *testing.T) {
	const cannotReachIPv6 = "\x05\x08\x00\x01\x00\x00\x00\x00\x00\x00"
	resolver := lookingUp(map[string][]string{"both.test": {"192.0.2.7", "2001:db8::7"}, "six.test": {"2001:db8::7"}})
	forIPv6, forIPv4 := "\x05\x01\x00\x04"+ipv6+"\x00\x50", "\x05\x01\x00\x01"+ipv4+"\x00\x50"

	t.Run("a name with both", func(t *testing.T) {
		fake := startSOCKS(t, "tcp", []string{noLoginChosen, cannotReachIPv6}, []string{noLoginChosen, opened5})

		conn, err := dialSOCKS(soon(t), &url.URL{Scheme: "socks5", Host: fake.address}, "both.test:80", resolver, true)

		if err != nil {
			t.Fatalf("dialSOCKS gave the error %v", err)
		}
		conn.Close()
		if got, want := fake.sent(), [][]string{{withoutLogin, forIPv6}, {withoutLogin, forIPv4}}; !reflect.DeepEqual(got, want) {
			t.Errorf("the proxy got %q, want %q", got, want)
		}
	})
	for name, test := range map[string]struct {
		target, answer string
		want           SOCKSError
	}{
		"a name with an IPv6 address alone": {"six.test:80", cannotReachIPv6, "refused the connection with code 8"},
		"an IPv6 address":                   {"[2001:db8::7]:80", cannotReachIPv6, "refused the connection with code 8"},
		"a name with both, refused with another code": {
			"both.test:80", "\x05\x04\x00\x01\x00\x00\x00\x00\x00\x00", "refused the connection with code 4",
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake := startSOCKS(t, "tcp", []string{noLoginChosen, test.answer}, []string{noLoginChosen, opened5})

			_, err := dialSOCKS(soon(t), &url.URL{Scheme: "socks5", Host: fake.address}, test.target, resolver, true)

			if !errors.Is(err, test.want) || len(fake.sent()) != 1 {
				t.Errorf("dialSOCKS gave the error %v over %d connections, want %q over one", err, len(fake.sent()), test.want)
			}
		})
	}
}

func TestDialSOCKSTakesANameUnderLocalhostAsThisMachine(t *testing.T) {
	fake := startSOCKS(t, "tcp", []string{opened4 + fromTheCache})
	_, port, _ := net.SplitHostPort(fake.address)

	conn, err := DialSOCKS(soon(t), &url.URL{Scheme: "socks4", Host: "proxy.localhost:" + port}, "cache.localhost.:80")

	if err != nil {
		t.Fatalf("DialSOCKS gave the error %v", err)
	}
	conn.Close()
	if got, want := fake.sent(), [][]string{{"\x04\x01\x00\x50\x7f\x00\x00\x01\x00"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the proxy got %q, want %q", got, want)
	}
}

func TestDialSOCKSAsksForNoIPv6AddressOnAMachineThatOpensNoIPv6Socket(t *testing.T) {
	resolver := lookingUp(map[string][]string{"both.test": {"2001:db8::7", "192.0.2.7"}, "six.test": {"2001:db8::7"}})

	t.Run("a name with both", func(t *testing.T) {
		fake := startSOCKS(t, "tcp", []string{noLoginChosen, opened5})

		conn, err := dialSOCKS(soon(t), &url.URL{Scheme: "socks5", Host: fake.address}, "both.test:80", resolver, false)

		if err != nil {
			t.Fatalf("dialSOCKS gave the error %v", err)
		}
		conn.Close()
		if got, want := fake.sent(), [][]string{{withoutLogin, "\x05\x01\x00\x01" + ipv4 + "\x00\x50"}}; !reflect.DeepEqual(got, want) {
			t.Errorf("the proxy got %q, want %q", got, want)
		}
	})
	t.Run("a name with an IPv6 address alone", func(t *testing.T) {
		fake := startSOCKS(t, "tcp")

		_, err := dialSOCKS(soon(t), &url.URL{Scheme: "socks5", Host: fake.address}, "six.test:80", resolver, false)

		var lookup *net.DNSError
		if !errors.As(err, &lookup) || len(fake.sent()) != 0 {
			t.Errorf("dialSOCKS gave the error %v over %d connections, want a DNSError over none", err, len(fake.sent()))
		}
	})
}

func TestOpensIPv6SocketsSaysWhatThisMachineDoes(t *testing.T) {
	socket, err := net.ListenPacket("udp6", "[::]:0")
	if err == nil {
		socket.Close()
	}

	if got, want := opensIPv6Sockets(), err == nil; got != want {
		t.Errorf("opensIPv6Sockets() = %v, want %v", got, want)
	}
}

func TestDialSOCKSAsksForAnIPv6AddressOnlyWhereThisMachineOpensIPv6Sockets(t *testing.T) {
	want := "\x05\x01\x00\x01\x7f\x00\x00\x01\x00\x50"
	if socket, err := net.ListenPacket("udp6", "[::]:0"); err == nil {
		socket.Close()
		want = "\x05\x01\x00\x04" + string(netip.IPv6Loopback().AsSlice()) + "\x00\x50"
	}
	fake := startSOCKS(t, "tcp", []string{noLoginChosen, opened5})

	conn, err := DialSOCKS(soon(t), &url.URL{Scheme: "socks5", Host: fake.address}, "cache.localhost:80")

	if err != nil {
		t.Fatalf("DialSOCKS gave the error %v", err)
	}
	conn.Close()
	if got, want := fake.sent(), [][]string{{withoutLogin, want}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the proxy got %q, want %q", got, want)
	}
}

func TestASOCKSProxyThatDoesNotOpenTheConnectionIsAnErrorInFixedWords(t *testing.T) {
	resolver := lookingUp(map[string][]string{"cache.test": {"192.0.2.7"}})
	const (
		toCache   = "cache.test:80"
		notSOCKS5 = "the SOCKS proxy did not answer as a SOCKS5 proxy"
		noLogins  = "the SOCKS proxy accepts none of the logins that it was offered"
		tooLong   = "the SOCKS proxy cannot be sent a user name or a password of more than 255 bytes"
	)
	login := url.UserPassword("user", "secret")
	for name, test := range map[string]struct {
		scheme string
		login  *url.Userinfo
		target string
		script []string
		want   string
		// Whether asking the proxy again gives the same error.
		lasts bool
	}{
		"no SOCKS5 in the first answer":     {"socks5h", nil, toCache, []string{"\x04\x00"}, notSOCKS5, false},
		"none of the logins":                {"socks5h", login, toCache, []string{"\x05\xff"}, noLogins, true},
		"a login by another method":         {"socks5h", nil, toCache, []string{"\x05\x01"}, noLogins, true},
		"a login that is refused":           {"socks5h", login, toCache, []string{loginChosen, "\x01\x01"}, "the SOCKS proxy refused the login", true},
		"a user name of 256 bytes":          {"socks5h", url.UserPassword(strings.Repeat("u", 256), "secret"), toCache, []string{loginChosen}, tooLong, true},
		"a password of 256 bytes":           {"socks5h", url.UserPassword("user", strings.Repeat("p", 256)), toCache, []string{loginChosen}, tooLong, true},
		"a name of 256 bytes":               {"socks5h", nil, strings.Repeat("n", 256) + ":80", nil, "the SOCKS proxy cannot be sent a host name of more than 255 bytes", true},
		"a connection that is refused":      {"socks5h", nil, toCache, []string{noLoginChosen, "\x05\x05\x00\x01\x00\x00\x00\x00\x00\x00"}, "the SOCKS proxy refused the connection with code 5", false},
		"a refusal that ends with a name":   {"socks5h", nil, toCache, []string{noLoginChosen, "\x05\x04\x00\x03\x06s3cret\x00\x00"}, "the SOCKS proxy refused the connection with code 4", false},
		"no SOCKS5 in the last answer":      {"socks5h", nil, toCache, []string{noLoginChosen, "\x04\x00\x00\x01\x00\x00\x00\x00\x00\x00"}, notSOCKS5, false},
		"an answer with an unknown address": {"socks5h", nil, toCache, []string{noLoginChosen, "\x05\x00\x00\x09\x00\x00\x00\x00\x00\x00"}, notSOCKS5, false},
		"socks4, a connection refused":      {"socks4", nil, toCache, []string{"\x00\x5b\x00\x00\x00\x00\x00\x00"}, "the SOCKS proxy refused the connection with code 91", false},
		"socks4, no SOCKS4 in the answer":   {"socks4", nil, toCache, []string{"\x04\x5a\x00\x00\x00\x00\x00\x00"}, "the SOCKS proxy did not answer as a SOCKS4 proxy", false},
		"socks4, a user name of 256 bytes":  {"socks4", url.User(strings.Repeat("u", 256)), toCache, nil, "the SOCKS proxy cannot be sent a user name of more than 255 bytes", true},
		"socks4, an IPv6 address":           {"socks4", nil, "[2001:db8::7]:80", nil, "the SOCKS proxy speaks SOCKS4, which reaches IPv4 addresses alone", true},
		"socks4a, a name of 255 bytes":      {"socks4a", nil, strings.Repeat("n", 255) + ":80", nil, "the SOCKS proxy cannot be sent a host name of more than 254 bytes", true},
	} {
		t.Run(name, func(t *testing.T) {
			fake := startSOCKS(t, "tcp", test.script)

			_, err := dialSOCKS(soon(t), &url.URL{Scheme: test.scheme, Host: fake.address, User: test.login}, test.target, resolver, true)

			var fixed SOCKSError
			if !errors.As(err, &fixed) || err.Error() != test.want {
				t.Errorf("dialSOCKS gave the error %v, want the SOCKSError %q", err, test.want)
			}
			if got := fixed.WillNotPass(); got != test.lasts {
				t.Errorf("WillNotPass() = %v for the error %v, want %v", got, err, test.lasts)
			}
		})
	}
}

func TestDialSOCKSPassesOnAnErrorOfTheNetwork(t *testing.T) {
	resolver := lookingUp(map[string][]string{"six.test": {"2001:db8::7"}})
	is := func(want error) func(error) bool {
		return func(err error) bool { return errors.Is(err, want) }
	}
	noSuchHost := func(err error) bool {
		var lookup *net.DNSError
		return errors.As(err, &lookup)
	}
	noDial := func(err error) bool {
		var step *net.OpError
		return errors.As(err, &step) && step.Op == "dial"
	}
	for name, test := range map[string]struct {
		scheme, target string
		script         []string
		want           func(error) bool
	}{
		"a proxy that hangs up at once":    {"socks5h", "cache.test:80", []string{hangsUp}, is(io.EOF)},
		"one that hangs up after a login":  {"socks5h", "cache.test:80", []string{loginChosen, hangsUp}, is(io.EOF)},
		"socks4, a proxy that hangs up":    {"socks4", "192.0.2.7:80", []string{hangsUp}, is(io.EOF)},
		"an answer cut short":              {"socks5h", "cache.test:80", []string{noLoginChosen, "\x05\x00\x00"}, is(io.ErrUnexpectedEOF)},
		"an answer without its last bytes": {"socks5h", "cache.test:80", []string{noLoginChosen, "\x05\x00\x00\x01\x7f\x00\x00"}, is(io.EOF)},
		"socks5, a name that is unknown":   {"socks5", "missing.test:80", nil, noSuchHost},
		"socks4, a name without IPv4":      {"socks4", "six.test:80", nil, noSuchHost},
		"a port above 65535":               {"socks5h", "cache.test:65536", nil, noDial},
		"a target without a port":          {"socks5h", "cache.test", nil, noDial},
	} {
		t.Run(name, func(t *testing.T) {
			fake := startSOCKS(t, "tcp", test.script)

			_, err := dialSOCKS(soon(t), &url.URL{Scheme: test.scheme, Host: fake.address}, test.target, resolver, true)

			if !test.want(err) {
				t.Errorf("dialSOCKS gave the error %v", err)
			}
		})
	}
	t.Run("a proxy that takes no connection", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listener.Close()

		_, err = DialSOCKS(soon(t), &url.URL{Scheme: "socks5h", Host: listener.Addr().String()}, "cache.test:80")

		if !noDial(err) {
			t.Errorf("DialSOCKS gave the error %v", err)
		}
	})
}

func TestDialSOCKSStopsWhenItsContextEnds(t *testing.T) {
	for name, script := range map[string][]string{
		"before the first answer": {neverAnswers},
		"before the last answer":  {noLoginChosen, neverAnswers},
	} {
		t.Run(name, func(t *testing.T) {
			fake := startSOCKS(t, "tcp", script)
			ctx, cancel := context.WithCancel(t.Context())
			go func() {
				<-fake.silent
				cancel()
			}()

			stopped := make(chan error, 1)
			go func() {
				_, err := DialSOCKS(ctx, &url.URL{Scheme: "socks5h", Host: fake.address}, "cache.test:80")
				stopped <- err
			}()

			select {
			case err := <-stopped:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("DialSOCKS gave the error %v, want %v", err, context.Canceled)
				}
			case <-time.After(5 * time.Second):
				t.Error("DialSOCKS went on after its context ended")
			}
		})
	}
}

func TestSpeaksSOCKS(t *testing.T) {
	for address, want := range map[string]bool{
		"socks4://proxy.test:1080":  true,
		"socks4a://proxy.test:1080": true,
		"socks5://proxy.test:1080":  true,
		"socks5h://proxy.test:1080": true,
		"http://proxy.test:3128":    false,
		"https://proxy.test:3128":   false,
	} {
		through, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if got := SpeaksSOCKS(through); got != want {
			t.Errorf("SpeaksSOCKS(%s) = %v, want %v", address, got, want)
		}
	}
	if SpeaksSOCKS(nil) {
		t.Error("SpeaksSOCKS(nil) = true, want false")
	}
}
