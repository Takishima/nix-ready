// Package cache reads binary caches over HTTP or from a folder, by the rules of Nix's cache stores:
// https://github.com/NixOS/nix/blob/f9d3391f588f2b77a7b57d692d082b464d60cf91/src/libstore/http-binary-cache-store.cc
package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Takishima/nix-ready/internal/host"
	"github.com/Takishima/nix-ready/internal/narinfo"
	"github.com/Takishima/nix-ready/internal/proxy"
	"github.com/Takishima/nix-ready/internal/storepath"
	"github.com/Takishima/nix-ready/internal/trust"
	"github.com/Takishima/nix-ready/internal/untrusted"
)

const (
	cacheInfoFile = "nix-cache-info"
	// Nix's default for http-connections.
	MaxParallelRequests = 25
	maxFileSize         = 4 << 20
	skipAfterFailure    = time.Minute
)

var errTooLarge = lastingf("the file is larger than %d bytes", maxFileSize)

type Client struct {
	storeDir    storepath.Dir
	netrcFile   string
	proxies     proxy.Variables
	policy      trust.Policy
	transport   *http.Transport
	socks       *http.Transport
	timeout     time.Duration
	credentials []netrcEntry
	slots       chan struct{}
	sleep       func(context.Context, time.Duration) error
	// By address, so that a cache that did not open is still skipped when it is opened again.
	skips sync.Map
}

type Cache struct {
	client  *Client
	address string
	fetch   fetcher
	// probeNAR takes the URL of a narinfo, and says whether the cache would send that file.
	probeNAR fetcher
	priority int
	trusted  bool
}

type fetcher func(ctx context.Context, file string) ([]byte, answer, error)

type answer int

const (
	found answer = iota + 1
	missing
	forbidden
)

// NewClient goes without credentials when it cannot read the netrc file, as curl does.
func NewClient(storeDir storepath.Dir, netrcFile string, proxies proxy.Variables, policy trust.Policy) *Client {
	netrc, _ := os.ReadFile(netrcFile)
	client := &Client{
		storeDir:  storeDir,
		netrcFile: netrcFile,
		proxies:   proxies,
		policy:    policy,
		// http.DefaultTransport would read the environment itself, and pick a proxy by Go's rules.
		transport: &http.Transport{
			Proxy:       func(request *http.Request) (*url.URL, error) { return proxyOf(request.Context()), nil },
			DialContext: host.Dial,
			// With a dial function of its own, a transport asks an HTTPS cache over HTTP/1.1.
			ForceAttemptHTTP2: true,
			// Go's own error for a tunnel that the proxy refuses is the text that the proxy sent.
			OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, answer *http.Response) error {
				if answer.StatusCode != http.StatusOK {
					return tunnelRefused(answer.StatusCode)
				}
				return nil
			},
			IdleConnTimeout: idleTimeout,
			MaxIdleConns:    maxIdleConnections,
			// Go keeps two for a host, and would open a new one for most requests of a walk.
			MaxIdleConnsPerHost: MaxParallelRequests,
		},
		timeout:     requestTimeout,
		credentials: parseNetrc(string(netrc)),
		slots:       make(chan struct{}, MaxParallelRequests),
		sleep:       sleep,
	}
	// To a transport a SOCKS proxy is no proxy: in one pool, its connections would pass for direct ones.
	client.socks = &http.Transport{
		DialContext:         client.dialSOCKS,
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     idleTimeout,
		MaxIdleConns:        maxIdleConnections,
		MaxIdleConnsPerHost: MaxParallelRequests,
	}
	return client
}

// Open checks nix-cache-info as BinaryCacheStore::init does in Nix's binary-cache-store.cc.
// Unlike Nix, it never writes the file.
func (c *Client) Open(ctx context.Context, address string) (*Cache, error) {
	location, err := host.ParseAddress(address)
	if err != nil || location.Opaque != "" {
		// Such an address may hold a password where url.Parse finds none, so the error leaves it out.
		return nil, lastingf("the address of a cache is not a URL of the form scheme://host/path")
	}
	hasLogin := location.User != nil
	settings, err := addressSettings(location.RawQuery)
	// Nix reads the query as settings of its own and sends none of it.
	location.User, location.RawQuery, location.ForceQuery = nil, "", false
	cache := &Cache{client: c, address: location.String()}
	switch {
	case hasLogin:
		return nil, lastingf("%s: a login in the address of a cache is not read: it belongs in the netrc file %s", cache.address, c.netrcFile)
	case err != nil:
		return nil, lastingf("%s: %w", cache.address, err)
	case (location.Scheme == "http" || location.Scheme == "https") && location.Hostname() != "":
		cache.fetch = c.skippedAfterAFailure(cache.address, c.overHTTP(location))
		cache.probeNAR = c.narOverHTTP(cache.address, location)
	case location.Scheme == "file" && location.Host == "" && filepath.IsAbs(location.Path):
		cache.fetch = fromFolder(location.Path)
		cache.probeNAR = narInFolder(location.Path)
	default:
		return nil, lastingf("%s is not the address of a cache: it starts with none of http://host, https://host and file:///", cache.address)
	}

	cacheInfo, answer, err := cache.read(ctx, cacheInfoFile)
	switch {
	case err != nil:
		return nil, err
	// Neither of the two is an error that will not pass: the first upload to a new cache writes the file.
	case answer == forbidden:
		return nil, fmt.Errorf("%s refuses to send %s", cache.address, cacheInfoFile)
	case answer == missing && location.Scheme != "file":
		return nil, fmt.Errorf("%s has no %s, so it is not a binary cache", cache.address, cacheInfoFile)
	}
	if cache.priority, err = readCacheInfo(string(cacheInfo), c.storeDir); err != nil {
		return nil, lastingf("%s: %w", cache.address, err)
	}
	if inAddress, set := settings["priority"]; set {
		priority, err := strconv.ParseInt(inAddress, 10, 32)
		if err != nil {
			return nil, lastingf("%s: the priority %q in the address is not a number of 32 bits", cache.address, inAddress)
		}
		cache.priority = int(priority)
	}
	if inAddress, set := settings["trusted"]; set {
		switch inAddress {
		case "true", "yes", "1":
			cache.trusted = true
		case "false", "no", "0":
		default:
			return nil, lastingf("%s: the setting trusted=%q in the address is none of true, yes, 1, false, no and 0", cache.address, inAddress)
		}
	}
	return cache, nil
}

// addressSettings reads a query as decodeQuery does in Nix's url.cc: "&" alone separates the
// settings, one without "=" is skipped, and the first of a name counts.
func addressSettings(query string) (map[string]string, error) {
	settings := map[string]string{}
	for _, part := range strings.Split(query, "&") {
		name, value, isSetting := strings.Cut(part, "=")
		if !isSetting {
			continue
		}
		name, nameErr := url.PathUnescape(name)
		value, valueErr := url.PathUnescape(value)
		if nameErr != nil || valueErr != nil {
			return nil, errors.New("a % in the settings of the address is not followed by two hexadecimal digits")
		}
		if _, set := settings[name]; !set {
			settings[name] = value
		}
	}
	return settings, nil
}

// Priority ranks the cache among substituters as Nix does: the one with the lower number is asked first.
func (c *Cache) Priority() int {
	return c.priority
}

// Lookup reports a narinfo for another path than the one asked for as missing: Nix's
// substitution goal takes no such path from a cache.
func (c *Cache) Lookup(ctx context.Context, path storepath.Path) (narinfo.Info, bool, error) {
	file := path.Hash() + ".narinfo"
	text, answer, err := c.read(ctx, file)
	if err != nil || answer != found {
		return narinfo.Info{}, false, err
	}
	info, err := narinfo.Parse(c.client.storeDir, string(text))
	if err != nil {
		return narinfo.Info{}, false, lastingf("%s in %s: %w", file, c.address, err)
	}
	if info.StorePath != path {
		return narinfo.Info{}, false, nil
	}
	return info, true, nil
}

// Accepts says whether Nix would take the path of a narinfo from this cache: an address with
// trusted=true stands for the signature that the path would need.
func (c *Cache) Accepts(info narinfo.Info) (bool, error) {
	accepted, err := c.client.policy.Accepts(c.client.storeDir, info, c.trusted)
	if err != nil {
		err = fmt.Errorf("%s.narinfo in %s: %w", info.StorePath.Hash(), c.address, err)
		if !trust.Unsettled(err) {
			err = lasting{err}
		}
	}
	return accepted, err
}

func (c *Cache) read(ctx context.Context, file string) ([]byte, answer, error) {
	release, err := c.client.slot(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("%s in %s: %w", file, c.address, err)
	}
	defer release()
	return c.fetch(ctx, file)
}

// slot waits for one of the requests that the client makes at a time.
func (c *Client) slot(ctx context.Context) (release func(), err error) {
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	// With a free slot the select may take it although the context is cancelled, and a
	// read from a folder asks no context.
	if err := ctx.Err(); err != nil {
		<-c.slots
		return nil, err
	}
	return func() { <-c.slots }, nil
}

// skippedAfterAFailure gives up on a cache for a while once a request to it has failed, as Nix does from 2.36 on:
// https://github.com/NixOS/nix/blob/2.36.1/src/libstore/http-binary-cache-store.cc#L148-L187
func (c *Client) skippedAfterAFailure(address string, fetch fetcher) fetcher {
	kept, _ := c.skips.LoadOrStore(address, &skip{})
	skip := kept.(*skip)
	return func(ctx context.Context, file string) ([]byte, answer, error) {
		skip.mu.Lock()
		if time.Now().Before(skip.until) {
			defer skip.mu.Unlock()
			return nil, 0, skip.err
		}
		skip.mu.Unlock()
		content, answer, err := fetch(ctx, file)
		// A caller that stopped the request has learned nothing about the cache, and neither has
		// one that held a login back: Nix gives up on no cache for the refusal of a file.
		if err != nil && ctx.Err() == nil && !errors.Is(err, errLoginWithheld) {
			skip.mu.Lock()
			defer skip.mu.Unlock()
			lasts := skipAfterFailure
			// Asking before the time that the cache named would only spend a request.
			var asked askedToWait
			namesATime := errors.As(err, &asked)
			if namesATime {
				lasts = max(lasts, asked.wait)
			}
			// A lookup that was in flight does not prolong the skip, unless its cache names a later time.
			if now := time.Now(); !now.Before(skip.until) || namesATime && now.Add(lasts).After(skip.until) {
				skip.until = now.Add(lasts)
				skip.err = notAsked{fmt.Errorf("%s is not asked again for %.0f seconds after an error: %v", address, lasts.Round(time.Second).Seconds(), err)}
			}
		}
		return content, answer, err
	}
}

type skip struct {
	mu    sync.Mutex
	until time.Time
	err   error
}

func fromFolder(folder string) fetcher {
	return func(_ context.Context, file string) ([]byte, answer, error) {
		opened, err := os.Open(filepath.Join(folder, file))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, missing, nil
		case err != nil:
			return nil, 0, err
		}
		defer opened.Close()
		content, err := readWhole(opened)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", opened.Name(), err)
		}
		return content, found, nil
	}
}

func readWhole(file io.Reader) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(file, maxFileSize+1))
	if err == nil && len(content) > maxFileSize {
		err = errTooLarge
	}
	return content, err
}

func readCacheInfo(cacheInfo string, want storepath.Dir) (priority int, err error) {
	for line := range strings.SplitSeq(cacheInfo, "\n") {
		name, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		value = strings.Trim(value, " \t\r\n")
		switch name {
		case "StoreDir":
			if value != string(want) {
				return 0, fmt.Errorf("it is for the store directory %s, not %q", untrusted.Quote(value), want)
			}
		case "Priority":
			if priority, err = leadingInt(value); err != nil {
				return 0, fmt.Errorf("its Priority %s does not start with a number of 32 bits", untrusted.Quote(value))
			}
		}
	}
	return priority, nil
}

// leadingInt ignores what follows the digits, as the stoi of C++ does, which Nix reads a
// Priority with.
func leadingInt(text string) (int, error) {
	digits := strings.TrimLeft(strings.TrimLeft(text, "+-"), "0123456789")
	number, err := strconv.ParseInt(strings.TrimSuffix(text, digits), 10, 32)
	return int(number), err
}
