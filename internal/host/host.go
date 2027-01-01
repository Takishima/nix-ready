// Package host reads a host, and finds this machine under localhost, as curl does for Nix,
// in urlapi.c and vdns/hostip.c: https://github.com/curl/curl/tree/curl-8_24_0/lib
package host

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	authority = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*:)?//([^/?#]*)`)
	// Nix refuses a name that is not ASCII: its curl reads one by a locale that Nix never sets.
	validName = regexp.MustCompile(`^[A-Za-z0-9._~-]*$`)

	errUnreadable = errors.New("the host cannot be read")
)

const fallbackDelay = 300 * time.Millisecond

// ParseAddress is url.Parse, except that it decodes an escape in the host and takes an IPv4
// address of one to four numbers, each decimal, octal or hexadecimal.
func ParseAddress(address string) (*url.URL, error) {
	if found := authority.FindStringSubmatchIndex(address); found != nil {
		start, end := found[2], found[3]
		start += strings.LastIndex(address[start:end], "@") + 1
		host, err := read(address[start:end])
		if err != nil {
			return nil, err
		}
		address = address[:start] + host + address[end:]
	}
	return url.Parse(address)
}

// read leaves an IPv6 address, which stands in brackets, to url.Parse.
func read(hostAndPort string) (string, error) {
	if strings.HasPrefix(hostAndPort, "[") {
		return hostAndPort, nil
	}
	escaped, port := hostAndPort, ""
	if colon := strings.IndexByte(hostAndPort, ':'); colon >= 0 {
		escaped, port = hostAndPort[:colon], hostAndPort[colon:]
	}
	host, err := url.PathUnescape(escaped)
	switch address, isAddress := ipv4(host); {
	case err != nil:
		return "", errUnreadable
	case isAddress:
		return address.String() + port, nil
	case !validName.MatchString(host), host == ".", strings.HasSuffix(host, ".."):
		return "", errUnreadable
	}
	return host + port, nil
}

// ipv4 gives the last number the bytes that the others leave, and takes one dot after it.
func ipv4(host string) (netip.Addr, bool) {
	numbers := strings.Split(strings.TrimSuffix(host, "."), ".")
	if len(numbers) > 4 {
		return netip.Addr{}, false
	}
	var address uint32
	for at, digits := range numbers {
		base, bits, last := 10, 8, at == len(numbers)-1
		switch {
		case strings.HasPrefix(strings.ToLower(digits), "0x"):
			digits, base = digits[2:], 16
		case strings.HasPrefix(digits, "0"):
			base = 8
		}
		if last {
			bits = 8 * (5 - len(numbers))
		}
		number, err := strconv.ParseUint(digits, base, bits)
		if err != nil {
			return netip.Addr{}, false
		}
		if !last {
			number <<= 8 * (3 - at)
		}
		address |= uint32(number)
	}
	var bytes [4]byte
	binary.BigEndian.PutUint32(bytes[:], address)
	return netip.AddrFrom4(bytes), true
}

// LookUp is net.Resolver.LookupNetIP, except that it asks no resolver for localhost or a name
// under it: for curl, such a name is this machine, whatever a resolver says.
func LookUp(ctx context.Context, network, name string) ([]netip.Addr, error) {
	if !namesThisMachine(name) {
		return net.DefaultResolver.LookupNetIP(ctx, network, name)
	}
	ipv6, ipv4 := netip.IPv6Loopback(), netip.AddrFrom4([4]byte{127, 0, 0, 1})
	switch network {
	case "ip4":
		return []netip.Addr{ipv4}, nil
	case "ip6":
		return []netip.Addr{ipv6}, nil
	}
	return []netip.Addr{ipv6, ipv4}, nil
}

// Dial is net.Dialer.DialContext, except that it finds a name over TCP as LookUp does.
func Dial(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	if name, port, err := net.SplitHostPort(address); err == nil && network == "tcp" && namesThisMachine(name) {
		return dialThisMachine(ctx, port, dialer.DialContext)
	}
	return dialer.DialContext(ctx, network, address)
}

type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// dialThisMachine dials ::1, and 127.0.0.1 beside it once ::1 failed or took fallbackDelay:
// that is how Go's dialer reaches a name with both kinds of address.
func dialThisMachine(ctx context.Context, port string, dial dialFunc) (net.Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type dialed struct {
		conn net.Conn
		err  error
	}
	results, returned := make(chan dialed), make(chan struct{})
	defer close(returned)
	try := func(loopback string) {
		conn, err := dial(ctx, "tcp", net.JoinHostPort(loopback, port))
		select {
		case results <- dialed{conn, err}:
		case <-returned:
			if err == nil {
				conn.Close()
			}
		}
	}
	tryIPv4 := sync.OnceFunc(func() { go try("127.0.0.1") })
	go try("::1")
	fallback := time.NewTimer(fallbackDelay)
	defer fallback.Stop()
	var err error
	for waiting := 2; waiting > 0; {
		select {
		case <-fallback.C:
			tryIPv4()
		case result := <-results:
			if result.err == nil {
				return result.conn, nil
			}
			waiting, err = waiting-1, result.err
			tryIPv4()
		}
	}
	return nil, err
}

func namesThisMachine(name string) bool {
	lower := strings.ToLower(strings.TrimSuffix(name, "."))
	return lower == "localhost" || strings.HasSuffix(lower, ".localhost")
}
