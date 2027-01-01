package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Takishima/nix-ready/internal/host"
	"github.com/Takishima/nix-ready/internal/narinfo"
)

const (
	keptInAPath  = ":@"
	keptInAQuery = ":@/?"
)

// upToThePath matches the host part of a URL and what stands before it.
var upToThePath = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*:)?//[^/]*`)

var (
	errNARURL       = lastingf("Nix cannot read its URL")
	errNARScheme    = lastingf("its URL is no address that starts with http://host or https://host")
	errNARLocalFile = lastingf("its URL names a file on this machine, which is opened for no cache over HTTP")
	errNARWithLogin = lastingf("its URL holds a login, which is not sent")
	errNARInFolder  = lastingf("in a folder its URL has to be a path below the folder, without a . or .. part")
	errNARNotAFile  = lastingf("it is not a regular file")
	errNARAbortsNix = abortsNix{lastingf("its URL has a scheme before a path that does not start with a slash, at which Nix aborts")}
)

// abortsNix marks an error at which Nix ends with a failed assertion, whatever another cache holds.
type abortsNix struct{ error }

func (a abortsNix) Unwrap() error { return a.error }

func AbortsNix(err error) bool {
	var marked abortsNix
	return errors.As(err, &marked)
}

// HasNAR says whether the cache would send the NAR file of a narinfo. It asks for the first
// byte alone, which an empty file lacks: what the file holds, only a download tells.
func (c *Cache) HasNAR(ctx context.Context, info narinfo.Info) (bool, error) {
	var answer answer
	release, err := c.client.slot(ctx)
	if err == nil {
		defer release()
		_, answer, err = c.probeNAR(ctx, info.URL)
	}
	if err != nil {
		return false, fmt.Errorf("the NAR file of %s.narinfo in %s: %w", info.StorePath.Hash(), c.address, err)
	}
	return answer == found, nil
}

// narAddress resolves the URL of a narinfo as makeRequest does in Nix's
// http-binary-cache-store.cc, and writes it as ParsedURL::to_string does in its url.cc.
func narAddress(cache *url.URL, reference string) (*url.URL, error) {
	if !boostReads(reference) {
		return nil, errNARURL
	}
	// For boost, a URL with the scheme of the cache and no host is a relative one.
	if relative, found := strings.CutPrefix(reference, cache.Scheme+":"); found && !strings.HasPrefix(relative, "//") {
		// Without "./", a first part with a colon would read as a scheme.
		if reference = relative; !strings.HasPrefix(relative, "/") {
			reference = "./" + relative
		}
	}
	// Behind a scheme, Go reads a host part as strictly as boost does, and keeps one that is empty.
	if strings.HasPrefix(reference, "//") {
		reference = cache.Scheme + ":" + reference
	}
	relative, err := host.ParseAddress(reference)
	if err != nil {
		return nil, errNARURL
	}
	// Nix gives a URL with a scheme and no host part that of the cache. With a path that does
	// not start with a slash, it then fails an assertion.
	switch hasHostPart := strings.HasPrefix(reference[len(relative.Scheme):], "://"); {
	case relative.Opaque != "":
		return nil, errNARAbortsNix
	case relative.Scheme != "" && !hasHostPart:
		relative.Host = cache.Host
	}
	// boost takes an escaped "." or ".." part for a plain one, so the escapes go before the parts do.
	base, err := withPathInNixForm(cache.JoinPath("/"))
	if err == nil {
		relative, err = withPathInNixForm(relative)
	}
	if err != nil {
		return nil, errNARURL
	}
	address := base.ResolveReference(relative)
	switch {
	// Nix fetches such a file. A cache wrote its name, so nix-ready does not.
	case address.Scheme == "file" && address.Host == "" && strings.HasPrefix(address.Path, "/"):
		return nil, errNARLocalFile
	case (address.Scheme != "http" && address.Scheme != "https") || address.Hostname() == "":
		return nil, errNARScheme
	case address.User != nil:
		return nil, errNARWithLogin
	}
	if address.Host, err = hostInNixForm(address); err != nil {
		return nil, err
	}

	settings, err := addressSettings(address.RawQuery)
	if err != nil {
		return nil, errNARURL
	}
	var query []string
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		query = append(query, percentEncode(name, keptInAQuery)+"="+percentEncode(settings[name], keptInAQuery))
	}
	address.RawQuery, address.ForceQuery = strings.Join(query, "&"), false
	address.Fragment, address.RawFragment = "", ""
	return address, nil
}

// hostInNixForm refuses a port that Nix refuses before it asks, which is any but 1 to 65535:
// a request that failed for its port would skip the cache.
func hostInNixForm(address *url.URL) (string, error) {
	port := address.Port()
	if port == "" {
		return strings.TrimSuffix(address.Host, ":"), nil
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return "", errNARURL
	}
	return net.JoinHostPort(address.Hostname(), strconv.FormatUint(number, 10)), nil
}

// withPathInNixForm keeps an escape in a part of the path only where Nix's url.cc writes one.
func withPathInNixForm(address *url.URL) (*url.URL, error) {
	escaped := strings.Split(address.EscapedPath(), "/")
	plain := make([]string, len(escaped))
	for i, part := range escaped {
		var err error
		if plain[i], err = url.PathUnescape(part); err != nil {
			return nil, err
		}
		escaped[i] = percentEncode(plain[i], keptInAPath)
	}
	written := *address
	written.Path, written.RawPath = strings.Join(plain, "/"), strings.Join(escaped, "/")
	return &written, nil
}

// boostReads says whether boost's parser, which reads the URL for Nix, takes reference: each part
// holds the characters that RFC 3986 gives it, a query also "[" and "]", and a fragment also "#".
func boostReads(reference string) bool {
	rest, fragment, _ := strings.Cut(reference, "#")
	rest, query, _ := strings.Cut(rest, "?")
	// A host may be an IPv6 address in brackets, so the parser of hosts reads it.
	path := rest[len(upToThePath.FindString(rest)):]
	return holdsOnly(path, "/") && holdsOnly(query, "/?[]") && holdsOnly(fragment, "/?#")
}

// holdsOnly takes unreserved characters, sub-delims, ":" and "@", those of more, and escapes.
func holdsOnly(text, more string) bool {
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '%' && (i+2 >= len(text) || !isHexDigit(text[i+1]) || !isHexDigit(text[i+2])):
			return false
		case c == '%':
			i += 2
		case !isUnreserved(c) && strings.IndexByte("!$&'()*+,;=:@"+more, c) < 0:
			return false
		}
	}
	return true
}

// percentEncode is the function of that name in Nix's url.cc.
func percentEncode(text, keep string) string {
	var encoded strings.Builder
	for i := 0; i < len(text); i++ {
		if c := text[i]; isUnreserved(c) || strings.IndexByte(keep, c) >= 0 {
			encoded.WriteByte(c)
		} else {
			fmt.Fprintf(&encoded, "%%%02X", c)
		}
	}
	return encoded.String()
}

func isUnreserved(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~", c) >= 0
}

func isHexDigit(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// narInFolder takes the URL as a path below the folder, as checkBinaryCachePath does in Nix's
// local-binary-cache-store.cc: a query or a scheme in it is part of a file name.
func narInFolder(folder string) fetcher {
	return func(_ context.Context, reference string) ([]byte, answer, error) {
		parts := strings.Split(reference, "/")
		if parts[0] == "" || slices.Contains(parts, ".") || slices.Contains(parts, "..") {
			return nil, 0, errNARInFolder
		}
		return firstByteOf(folder + "/" + reference)
	}
}

// firstByteOf fails where Nix could not read the file either, such as at a folder. It opens
// a regular file alone: a cache names the file, and a pipe or a device may never answer.
func firstByteOf(file string) ([]byte, answer, error) {
	described, err := os.Stat(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, missing, nil
	case err == nil && !described.Mode().IsRegular():
		return nil, 0, errNARNotAFile
	}
	var opened *os.File
	if err == nil {
		opened, err = os.Open(file)
	}
	if err == nil {
		defer opened.Close()
		var read int
		switch read, err = opened.Read(make([]byte, 1)); {
		case read == 1:
			return nil, found, nil
		case err == io.EOF:
			return nil, missing, nil
		}
	}
	// The error of the file system names the file, and a cache wrote that name.
	var failure *fs.PathError
	if errors.As(err, &failure) {
		err = failure.Err
	}
	return nil, 0, err
}
