package proxy

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Takishima/nix-ready/internal/host"
)

const (
	connect = 1

	noLogin         = 0
	userAndPassword = 2

	byIPv4 = 1
	byName = 3
	byIPv6 = 4

	granted                 = 90
	addressTypeNotSupported = 8

	// SOCKS gives the length of a name, a user name or a password one byte.
	maxFieldLength = 255
)

var (
	errNotSOCKS4 = SOCKSError("did not answer as a SOCKS4 proxy")
	errNotSOCKS5 = SOCKSError("did not answer as a SOCKS5 proxy")

	// A proxy is sent the same login, name and address however often it is asked.
	errLoginRefused  = SOCKSError("refused the login")
	errNoLoginTaken  = SOCKSError("accepts none of the logins that it was offered")
	errUserTooLong   = SOCKSError("cannot be sent a user name of more than 255 bytes")
	errLoginTooLong  = SOCKSError("cannot be sent a user name or a password of more than 255 bytes")
	errNameTooLong4a = SOCKSError("cannot be sent a host name of more than 254 bytes")
	errNameTooLong5  = SOCKSError("cannot be sent a host name of more than 255 bytes")
	errIPv4Alone     = SOCKSError("speaks SOCKS4, which reaches IPv4 addresses alone")
	willNotPass      = []SOCKSError{
		errLoginRefused, errNoLoginTaken, errUserTooLong, errLoginTooLong, errNameTooLong4a, errNameTooLong5, errIPv4Alone,
	}

	longAgo = time.Unix(1, 0)

	opensIPv6Sockets = sync.OnceValue(func() bool {
		socket, err := syscall.Socket(syscall.AF_INET6, syscall.SOCK_DGRAM, 0)
		if err == nil {
			syscall.Close(socket)
		}
		return err == nil
	})
)

// SOCKSError holds fixed words and numbers, and nothing else that the proxy sent.
type SOCKSError string

func (e SOCKSError) Error() string { return "the SOCKS proxy " + string(e) }

// WillNotPass says that asking the proxy again does not change the error.
func (e SOCKSError) WillNotPass() bool { return slices.Contains(willNotPass, e) }

func refusedWith(code byte) SOCKSError {
	return SOCKSError(fmt.Sprintf("refused the connection with code %d", code))
}

// destination is the name of a host, for the proxy to look up, or else its address.
type destination struct {
	name    string
	address netip.Addr
}

func SpeaksSOCKS(through *url.URL) bool {
	return through != nil && strings.HasPrefix(through.Scheme, "socks")
}

// DialSOCKS connects to target, a host and a port, through a SOCKS proxy as curl 8.24.0 does:
// https://github.com/curl/curl/blob/curl-8_24_0/lib/socks.c
func DialSOCKS(ctx context.Context, through *url.URL, target string) (net.Conn, error) {
	return dialSOCKS(ctx, through, target, host.LookUp, opensIPv6Sockets())
}

type lookUpFunc func(ctx context.Context, network, name string) ([]netip.Addr, error)

func dialSOCKS(ctx context.Context, through *url.URL, target string, lookUp lookUpFunc, ipv6Sockets bool) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(target)
	port, notAPort := strconv.ParseUint(portText, 10, 16)
	if err != nil || notAPort != nil {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.AddrError{Err: "no host with a port", Addr: target}}
	}
	destinations, err := destinationsOf(ctx, through.Scheme, host, lookUp, ipv6Sockets)
	if err != nil {
		return nil, err
	}
	conn, err := dialOnce(ctx, through, destinations[0], uint16(port))
	if errors.Is(err, refusedWith(addressTypeNotSupported)) && len(destinations) > 1 {
		return dialOnce(ctx, through, destinations[1], uint16(port))
	}
	return conn, err
}

// destinationsOf looks the name up here for socks4 and socks5. Where IPv6 sockets open, socks5
// gets an IPv6 address first and an IPv4 address second, for a proxy that cannot reach the first.
func destinationsOf(ctx context.Context, scheme, host string, lookUp lookUpFunc, ipv6Sockets bool) ([]destination, error) {
	address, err := netip.ParseAddr(host)
	switch {
	case scheme == "socks4a", scheme == "socks5h" && err != nil:
		return []destination{{name: host}}, nil
	case err == nil:
		return []destination{{address: address}}, nil
	}
	found, err := lookUp(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for i := range found {
		found[i] = found[i].Unmap()
	}
	families := []func(netip.Addr) bool{netip.Addr.Is6, netip.Addr.Is4}
	if scheme == "socks4" || !ipv6Sockets {
		families = families[1:]
	}
	var destinations []destination
	for _, inFamily := range families {
		if at := slices.IndexFunc(found, inFamily); at >= 0 {
			destinations = append(destinations, destination{address: found[at]})
		}
	}
	if len(destinations) == 0 {
		return nil, &net.DNSError{Err: "no address that the proxy can be asked for", Name: host, IsNotFound: true}
	}
	return destinations, nil
}

func dialOnce(ctx context.Context, through *url.URL, to destination, port uint16) (net.Conn, error) {
	network, address := "tcp", through.Host
	if through.Path != "" {
		network, address = "unix", through.Path
	}
	conn, err := host.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(longAgo) })
	if strings.HasPrefix(through.Scheme, "socks4") {
		err = socks4(conn, through.User.Username(), to, port)
	} else {
		err = socks5(conn, through.User, to, port)
	}
	if !stop() {
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func socks4(conn net.Conn, user string, to destination, port uint16) error {
	// An address that starts with three zero bytes says that a name follows the user name.
	address := []byte{0, 0, 0, 1}
	switch {
	case len(user) > maxFieldLength:
		return errUserTooLong
	// curl counts the zero byte that ends the name.
	case len(to.name) >= maxFieldLength:
		return errNameTooLong4a
	case to.name == "" && !to.address.Is4():
		return errIPv4Alone
	case to.name == "":
		address = to.address.AsSlice()
	}
	request := append(binary.BigEndian.AppendUint16([]byte{4, connect}, port), address...)
	request = append(append(request, user...), 0)
	if to.name != "" {
		request = append(append(request, to.name...), 0)
	}
	answer, err := exchange(conn, request, 8)
	switch {
	case err != nil:
		return err
	case answer[0] != 0:
		return errNotSOCKS4
	case answer[1] != granted:
		return refusedWith(answer[1])
	}
	return nil
}

func socks5(conn net.Conn, login *url.Userinfo, to destination, port uint16) error {
	if len(to.name) > maxFieldLength {
		return errNameTooLong5
	}
	offer := []byte{5, 1, noLogin}
	if login != nil {
		offer = []byte{5, 2, noLogin, userAndPassword}
	}
	chosen, err := exchange(conn, offer, 2)
	switch {
	case err != nil:
		return err
	case chosen[0] != 5:
		return errNotSOCKS5
	case chosen[1] == userAndPassword:
		if err := logIn(conn, login); err != nil {
			return err
		}
	case chosen[1] != noLogin:
		return errNoLoginTaken
	}

	request := []byte{5, connect, 0}
	switch {
	case to.name != "":
		request = append(append(request, byName, byte(len(to.name))), to.name...)
	case to.address.Is4():
		request = append(append(request, byIPv4), to.address.AsSlice()...)
	default:
		request = append(append(request, byIPv6), to.address.AsSlice()...)
	}
	answer, err := exchange(conn, binary.BigEndian.AppendUint16(request, port), 5)
	switch {
	case err != nil:
		return err
	case answer[0] != 5:
		return errNotSOCKS5
	case answer[1] != 0:
		return refusedWith(answer[1])
	}
	// The answer ends with the address that the proxy connected from, and a port. The fifth
	// byte read is the first of that address, or the length of a name.
	left := 0
	switch answer[3] {
	case byIPv4:
		left = net.IPv4len - 1
	case byIPv6:
		left = net.IPv6len - 1
	case byName:
		left = int(answer[4])
	default:
		return errNotSOCKS5
	}
	_, err = io.CopyN(io.Discard, conn, int64(left)+2)
	return err
}

// logIn sends an empty user name or password too, as curl does, where RFC 1929 asks for one
// byte at least.
func logIn(conn net.Conn, login *url.Userinfo) error {
	user := login.Username()
	password, _ := login.Password()
	if len(user) > maxFieldLength || len(password) > maxFieldLength {
		return errLoginTooLong
	}
	request := append([]byte{1, byte(len(user))}, user...)
	request = append(append(request, byte(len(password))), password...)
	answer, err := exchange(conn, request, 2)
	switch {
	case err != nil:
		return err
	case answer[1] != 0:
		return errLoginRefused
	}
	return nil
}

// exchange reads no byte past the answer: what follows belongs to the cache.
func exchange(conn net.Conn, message []byte, answerLength int) ([]byte, error) {
	if _, err := conn.Write(message); err != nil {
		return nil, err
	}
	answer := make([]byte, answerLength)
	_, err := io.ReadFull(conn, answer)
	return answer, err
}
