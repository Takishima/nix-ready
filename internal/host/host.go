// Package host reads the host of an address as curl does, which reads it for Nix:
// https://github.com/curl/curl/blob/curl-8_24_0/lib/urlapi.c
package host

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	authority = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*:)?//([^/?#]*)`)
	// Nix refuses a name that is not ASCII: its curl reads one by a locale that Nix never sets.
	validName = regexp.MustCompile(`^[A-Za-z0-9._~-]*$`)

	errUnreadable = errors.New("the host cannot be read")
)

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
