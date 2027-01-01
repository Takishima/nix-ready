package host

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestTheHostIsReadAsCurlDoes(t *testing.T) {
	for address, want := range map[string]string{
		"http://127.1:8080/nix-cache-info": "127.0.0.1:8080",
		"http://127.0.1":                   "127.0.0.1",
		"http://2130706433":                "127.0.0.1",
		"http://0x7f.1":                    "127.0.0.1",
		"http://0X7F.0.0.0x1":              "127.0.0.1",
		"http://0177.0.0.01":               "127.0.0.1",
		"http://017700000001":              "127.0.0.1",
		"http://127.0.0.1.":                "127.0.0.1",
		"http://127.1.":                    "127.0.0.1",
		"http://1.2.0x304":                 "1.2.3.4",
		"http://1.0x20304":                 "1.2.3.4",
		"http://0":                         "0.0.0.0",
		"http://4294967295":                "255.255.255.255",
		"http://%31%32%37.0.0.1":           "127.0.0.1",
		"http://%3127%2E1:80":              "127.0.0.1:80",
		"http://%6Cocalhost:8080":          "localhost:8080",
		"http://LOCAL%68ost":               "LOCALhost",
		"http://cache%2dexample.org.":      "cache-example.org.",
		"https://alice@0x7f.1":             "127.0.0.1",
		"//0x7f.1/moved":                   "127.0.0.1",

		"http://4294967296":   "4294967296",
		"http://256.0.0.1":    "256.0.0.1",
		"http://1.2.3.256":    "1.2.3.256",
		"http://1.2.65536":    "1.2.65536",
		"http://1.16777216":   "1.16777216",
		"http://1.2.3.4.5":    "1.2.3.4.5",
		"http://1..2":         "1..2",
		"http://08.1":         "08.1",
		"http://0x.1":         "0x.1",
		"http://0x7g.1":       "0x7g.1",
		"http://1e100.net":    "1e100.net",
		"http://cache_1~test": "cache_1~test",
	} {
		t.Run(address, func(t *testing.T) {
			got, err := ParseAddress(address)
			if err != nil || got.Host != want {
				t.Errorf("ParseAddress gave %v and the error %v, want the host %q", got, err, want)
			}
		})
	}
}

func TestAnAddressWithoutSuchAHostIsReadAsURLParseDoes(t *testing.T) {
	for _, address := range []string{
		"http://cache.example.org:8080/prefix?priority=5#top",
		"http://[::1]:8080",
		"http://[fe80::1%25eth0]",
		"http://example.org/127.1?next=//0x7f.1#//%6Cocalhost",
		"file:///var/cache",
		"/moved/0x7f.1",
		"moved?to=//127.1",
		"http:127.1",
		"",
	} {
		t.Run(address, func(t *testing.T) {
			got, err := ParseAddress(address)
			want, wantErr := url.Parse(address)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(err, wantErr) {
				t.Errorf("ParseAddress gave %#v and the error %v, want %#v and %v", got, err, want, wantErr)
			}
		})
	}
}

func TestAHostThatCurlRefusesIsAnError(t *testing.T) {
	for _, address := range []string{
		"http://cache%2Fexample.org",
		"http://cache.example.org%3A80",
		"http://alice%40cache.example.org",
		"http://%5B::1%5D",
		"http://cache%25example.org",
		"http://cache.example.org%",
		"http://cache%zzexample.org",
		"http://cache%00.example.org",
		"http://cache%20example.org",
		"http://cache$example.org",
		"http://cache+example.org",
		"http://cache.example.org..",
		"http://127.0.0.1..",
		"http://.",
		"http://%2E",
	} {
		t.Run(address, func(t *testing.T) {
			if got, err := ParseAddress(address); err == nil {
				t.Errorf("ParseAddress gave %q, want an error", got)
			}
		})
	}
}

func TestAHostThatIsNotASCIIIsAnErrorAsInNix(t *testing.T) {
	for _, address := range []string{
		"http://bücher.example",
		"http://b%C3%BCcher.example",
		"http://b%FCcher.example",
		"http://cache.example%E3%80%82",
		"//b%C3%BCcher.example/moved",
	} {
		t.Run(address, func(t *testing.T) {
			if got, err := ParseAddress(address); err == nil {
				t.Errorf("ParseAddress gave %q, want an error", got)
			}
		})
	}
}

func TestLocalhostAndANameUnderItNameThisMachine(t *testing.T) {
	for name, want := range map[string]bool{
		"localhost":       true,
		"localhost.":      true,
		"LOCALHOST":       true,
		"cache.localhost": true,
		"a.b.LocalHost.":  true,

		"localhost.example.org": false,
		"notlocalhost":          false,
		"local.host":            false,
		"localhost..":           false,
		"127.0.0.1":             false,
		"":                      false,
	} {
		if got := namesThisMachine(name); got != want {
			t.Errorf("namesThisMachine(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestLookUpAnswersForANameUnderLocalhostWithoutAResolver(t *testing.T) {
	ipv6, ipv4 := netip.MustParseAddr("::1"), netip.MustParseAddr("127.0.0.1")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for network, want := range map[string][]netip.Addr{"ip": {ipv6, ipv4}, "ip4": {ipv4}, "ip6": {ipv6}} {
		found, err := LookUp(cancelled, network, "cache.localhost.")
		if err != nil || !slices.Equal(found, want) {
			t.Errorf("LookUp(%q) gave %v and the error %v, want %v", network, found, err, want)
		}
	}
	if found, err := LookUp(cancelled, "ip", "localhost.example.org"); err == nil {
		t.Errorf("LookUp gave %v for a name that is not under localhost, want the error of the resolver", found)
	}
}

func TestDialFindsANameUnderLocalhostAtThisMachine(t *testing.T) {
	for _, loopback := range []string{"127.0.0.1", "::1"} {
		t.Run(loopback, func(t *testing.T) {
			listener, err := net.Listen("tcp", net.JoinHostPort(loopback, "0"))
			if err != nil {
				t.Skipf("this machine does not listen at %s: %v", loopback, err)
			}
			t.Cleanup(func() { listener.Close() })
			_, port, _ := net.SplitHostPort(listener.Addr().String())

			conn, err := Dial(t.Context(), "tcp", net.JoinHostPort("cache.localhost.", port))

			if err != nil {
				t.Fatalf("Dial gave the error %v", err)
			}
			conn.Close()
			if got, want := conn.RemoteAddr().String(), listener.Addr().String(); got != want {
				t.Errorf("Dial reached %s, want %s", got, want)
			}
		})
	}
}

type loopbackConn struct {
	net.Conn
	loopback string
	closed   atomic.Bool
}

func (c *loopbackConn) Close() error {
	c.closed.Store(true)
	return nil
}

type answer struct {
	after time.Duration
	err   error
}

// answering is a dial that each loopback address answers as given, unless the dial is cancelled first.
func answering(answers map[string]answer) dialFunc {
	return func(ctx context.Context, _, address string) (net.Conn, error) {
		loopback, _, _ := net.SplitHostPort(address)
		select {
		case <-time.After(answers[loopback].after):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if err := answers[loopback].err; err != nil {
			return nil, err
		}
		return &loopbackConn{loopback: loopback}, nil
	}
}

func TestThisMachineIsDialledAtIPv4BesideAnIPv6ThatIsSlowAndAtOnceAfterOneThatFails(t *testing.T) {
	refused, unreachable := errors.New("refused"), errors.New("unreachable")
	for name, test := range map[string]struct {
		ipv6, ipv4 answer
		reached    string
		failure    error
		after      time.Duration
	}{
		"::1 answers":                           {reached: "::1"},
		"::1 fails":                             {ipv6: answer{err: unreachable}, reached: "127.0.0.1"},
		"::1 is slow":                           {ipv6: answer{after: time.Second}, reached: "127.0.0.1", after: fallbackDelay},
		"::1 is slow, and 127.0.0.1 refuses":    {ipv6: answer{after: time.Second}, ipv4: answer{err: refused}, reached: "::1", after: time.Second},
		"::1 fails, and 127.0.0.1 refuses":      {ipv6: answer{err: unreachable}, ipv4: answer{err: refused}, failure: refused},
		"::1 refuses late, after 127.0.0.1 did": {ipv6: answer{after: time.Second, err: refused}, ipv4: answer{err: unreachable}, failure: refused, after: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()

				conn, err := dialThisMachine(t.Context(), "80", answering(map[string]answer{"::1": test.ipv6, "127.0.0.1": test.ipv4}))

				if err != test.failure || time.Since(start) != test.after {
					t.Fatalf("the dial gave the error %v after %v, want %v after %v", err, time.Since(start), test.failure, test.after)
				}
				if err == nil && conn.(*loopbackConn).loopback != test.reached {
					t.Errorf("the dial reached %s, want %s", conn.(*loopbackConn).loopback, test.reached)
				}
			})
		})
	}
}

func TestAConnectionToThisMachineThatComesAfterTheDialReturnedIsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		late := &loopbackConn{loopback: "::1"}
		dial := func(_ context.Context, _, address string) (net.Conn, error) {
			if strings.HasPrefix(address, "[::1]") {
				time.Sleep(time.Second)
				return late, nil
			}
			return &loopbackConn{loopback: "127.0.0.1"}, nil
		}

		conn, err := dialThisMachine(t.Context(), "80", dial)

		if err != nil || conn.(*loopbackConn).loopback != "127.0.0.1" {
			t.Fatalf("the dial gave %v and the error %v, want the connection to 127.0.0.1", conn, err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !late.closed.Load() {
			t.Error("the connection to ::1 that came late stayed open")
		}
	})
}

func TestDialTakesThePathOfASocketAsNoName(t *testing.T) {
	// A socket path holds 107 bytes at most, and t.TempDir has the name of the test in it.
	folder, err := os.MkdirTemp("", "host")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(folder) })
	socket := filepath.Join(folder, "proxy.localhost:1")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })

	conn, err := Dial(t.Context(), "unix", socket)

	if err != nil {
		t.Fatalf("Dial gave the error %v", err)
	}
	conn.Close()
}
