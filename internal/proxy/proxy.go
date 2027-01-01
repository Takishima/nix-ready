// Package proxy picks the proxy of a request by the rules of curl, which picks it for Nix:
// https://github.com/curl/curl/blob/curl-8_24_0/lib/proxy.c
package proxy

import (
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Takishima/nix-ready/internal/host"
)

// Variables holds the proxy variables of an environment. The zero value names no proxy.
type Variables struct {
	HTTP, HTTPS, All, NoProxy Variable
}

// Variable keeps the name it was read under, for errors.
type Variable struct{ Name, Value string }

type VariableError struct{ Name, Problem string }

func (e *VariableError) Error() string {
	return "the proxy in " + e.Name + " " + e.Problem
}

// Read takes each variable under the first name that holds a value. HTTP_PROXY is not
// among the names: a web server sets it from the Proxy header of a request.
func Read(getenv func(string) string) Variables {
	first := func(names ...string) Variable {
		for _, name := range names {
			if value := getenv(name); value != "" {
				return Variable{name, value}
			}
		}
		return Variable{}
	}
	return Variables{
		HTTP:    first("http_proxy"),
		HTTPS:   first("https_proxy", "HTTPS_PROXY"),
		All:     first("all_proxy", "ALL_PROXY"),
		NoProxy: first("no_proxy", "NO_PROXY"),
	}
}

// For returns the proxy for a request to target, and nil when the request goes direct.
func (v Variables) For(target *url.URL) (*url.URL, error) {
	if exempt(target.Hostname(), v.NoProxy.Value) {
		return nil, nil
	}
	chosen := v.HTTP
	if target.Scheme == "https" {
		chosen = v.HTTPS
	}
	if chosen.Value == "" {
		chosen = v.All
	}
	if chosen.Value == "" {
		return nil, nil
	}
	return chosen.address()
}

var (
	schemeThenSlashes = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*):/{1,3}`)
	escape            = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
)

// address reads the value as curl does, which takes more in a login than url.Parse does.
// Its errors leave the value out: it may hold a password.
func (v Variable) address() (*url.URL, error) {
	unusable := func(problem string) (*url.URL, error) { return nil, &VariableError{v.Name, problem} }
	scheme, rest := "http", v.Value
	found := schemeThenSlashes.FindStringSubmatch(rest)
	if found != nil {
		scheme, rest = strings.ToLower(found[1]), rest[len(found[0]):]
	}
	authority, rest := upTo(rest, "/?#")
	login, hostAndPort, hasLogin := strings.Cut(authority, "@")
	if !hasLogin {
		login, hostAndPort = "", authority
	}
	parsed, err := host.ParseAddress("//" + hostAndPort)
	// For curl, a SOCKS proxy at localhost with a path is a socket, and that path may hold an @.
	atLocalhost := strings.HasPrefix(scheme, "socks") && err == nil && strings.EqualFold(parsed.Hostname(), "localhost")
	switch {
	case strings.ContainsFunc(v.Value, blankOrControl):
		return unusable("cannot be read as an address")
	case strings.Contains(rest, "@") && !atLocalhost:
		// What stands before it is the start of a login more often than a host.
		return unusable("has an @ after a /, a ? or a #, which a login holds as %2F, %3F or %23")
	case err != nil, strings.Contains(hostAndPort, "@"), nameWithColon(hostAndPort, parsed):
		return unusable("cannot be read as an address")
	case parsed.Hostname() == "":
		return unusable("names no host")
	}
	user, password, _ := strings.Cut(login, ":")
	user, password = unescaped(user), unescaped(password)
	isControl := func(r rune) bool { return r < ' ' }
	if strings.ContainsFunc(user+password, isControl) {
		return unusable("holds a control character in its login")
	}

	port := parsed.Port()
	number, err := strconv.ParseUint(port, 10, 16)
	switch {
	// The transport would try such a port again, and wraps one above 2^32 around.
	case port != "" && err != nil:
		return unusable("has a port that is no number from 0 to 65535")
	case port != "":
		port = strconv.FormatUint(number, 10)
	// Without a scheme, curl refuses a colon that no port follows.
	case found == nil && strings.HasSuffix(hostAndPort, ":"):
		return unusable("has a port that is no number from 0 to 65535")
	}
	switch scheme {
	case "http", "socks4", "socks4a", "socks5", "socks5h":
		port = orDefault(port, "1080")
	case "https":
		port = orDefault(port, "443")
	case "socks":
		scheme, port = "socks4", orDefault(port, "1080")
	default:
		return unusable("has a scheme that is none of http, https, socks, socks4, socks4a, socks5 and socks5h")
	}
	proxy := &url.URL{Scheme: scheme, Host: net.JoinHostPort(parsed.Hostname(), port)}
	path, _ := upTo(rest, "?#")
	if socket := unescaped(withoutDotSegments(path)); atLocalhost && len(socket) > 1 {
		if strings.ContainsFunc(socket, isControl) {
			return unusable("names a socket with a control character in its path")
		}
		proxy.Host, proxy.Path = "", socket
	}
	// curl sends a SOCKS proxy an empty login too.
	if user != "" || password != "" || SpeaksSOCKS(proxy) && hasLogin {
		proxy.User = url.UserPassword(user, password)
	}
	return proxy, nil
}

// url.Parse takes "name:more:80" as the host "name:more".
func nameWithColon(host string, parsed *url.URL) bool {
	return !strings.HasPrefix(host, "[") && strings.Contains(parsed.Hostname(), ":")
}

func blankOrControl(r rune) bool {
	return r <= ' ' || r == 0x7f
}

// unescaped keeps a % that no two hex digits follow.
func unescaped(text string) string {
	return escape.ReplaceAllStringFunc(text, func(escaped string) string {
		value, _ := strconv.ParseUint(escaped[1:], 16, 8)
		return string([]byte{byte(value)})
	})
}

// upTo cuts text before the first of the stops.
func upTo(text, stops string) (before, rest string) {
	if end := strings.IndexAny(text, stops); end >= 0 {
		return text[:end], text[end:]
	}
	return text, ""
}

// withoutDotSegments drops the segments . and .. of a path as curl does, for which %2e is a dot too:
// https://datatracker.ietf.org/doc/html/rfc3986#section-5.2.4
func withoutDotSegments(path string) string {
	var kept []string
	segments := strings.Split(path, "/")[1:]
	for at, segment := range segments {
		switch strings.ReplaceAll(strings.ToLower(segment), "%2e", ".") {
		case "..":
			kept = kept[:max(len(kept)-1, 0)]
			fallthrough
		case ".":
			if at == len(segments)-1 {
				kept = append(kept, "")
			}
		default:
			kept = append(kept, segment)
		}
	}
	return "/" + strings.Join(kept, "/")
}

func orDefault(port, fallback string) string {
	if port == "" {
		return fallback
	}
	return port
}

// exempt reads no_proxy as proxy_check_noproxy does in curl 8.24.0: the list ends at a
// blank that no comma follows, and a lone * exempts every host.
func exempt(host, noProxy string) bool {
	if noProxy == "*" {
		return true
	}
	address, err := netip.ParseAddr(host)
	isAddress := err == nil
	if !isAddress {
		host = strings.TrimSuffix(host, ".")
	}
	for rest := noProxy; rest != ""; {
		entry, after := upTo(strings.TrimLeft(rest, " \t"), " \t,")
		rest = strings.TrimLeft(after, " \t")
		switch {
		case entry == "":
		case isAddress && inNetwork(address.WithZone(""), entry):
			return true
		case !isAddress && inDomain(host, entry):
			return true
		}
		if !strings.HasPrefix(rest, ",") {
			break
		}
		rest = strings.TrimLeft(rest, ",")
	}
	return false
}

// inDomain takes an entry as the host itself or as a domain above it, with or without a
// dot before it.
func inDomain(host, entry string) bool {
	entry = strings.TrimPrefix(strings.TrimSuffix(entry, "."), ".")
	above := len(host) - len(entry)
	switch {
	case above == 0:
		return strings.EqualFold(host, entry)
	case above > 0:
		return host[above-1] == '.' && strings.EqualFold(host[above:], entry)
	}
	return false
}

// inNetwork takes an entry as one address or as a network in CIDR form.
func inNetwork(address netip.Addr, entry string) bool {
	network, length, hasLength := strings.Cut(entry, "/")
	base, err := netip.ParseAddr(network)
	if err != nil || base.Zone() != "" {
		return false
	}
	bits := uint64(base.BitLen())
	if hasLength {
		if bits, err = strconv.ParseUint(length, 10, 8); err != nil {
			return false
		}
	}
	return netip.PrefixFrom(base, int(bits)).Contains(address)
}
