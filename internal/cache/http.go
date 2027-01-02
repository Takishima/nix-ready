package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Takishima/nix-ready/internal/host"
	"github.com/Takishima/nix-ready/internal/proxy"
)

const (
	maxAttempts     = 5
	firstRetryDelay = 100 * time.Millisecond
	// Nix's defaults for filetransfer-retry-delay-rate-limited and filetransfer-retry-max-delay.
	firstRetryDelayWhenLimited = 5 * time.Second
	maxRetryDelay              = time.Minute
	requestTimeout             = time.Minute
	maxRedirects               = 10
	// As in http.DefaultTransport.
	idleTimeout        = 90 * time.Second
	maxIdleConnections = 100
)

// refusals are the statuses that count as a miss and can stand for a login that is missing.
var refusals = []int{http.StatusForbidden, http.StatusNotFound, http.StatusGone}

var (
	errTooManyRedirects  = lastingf("stopped after %d redirects", maxRedirects)
	errBadRedirect       = lastingf("a redirect to an address that is not an http or https URL")
	errRedirectWithLogin = lastingf("a redirect to an address with a login is not followed")
	// It may pass: a host that needs no login sends the file once it is there.
	errLoginWithheld = errors.New("refused without a login of the netrc file, which is not sent in clear after HTTPS")
)

// transient is a failure that may pass.
type transient struct {
	error
	cacheLimitsRequests bool
	retryAfter          time.Duration
}

type chosenProxy struct{}

func proxyOf(ctx context.Context) *url.URL {
	through, _ := ctx.Value(chosenProxy{}).(*url.URL)
	return through
}

// The transport dials on a context that does not end with its request, so a SOCKS proxy that
// never answers is given the time limit of a request.
func (c *Client) dialSOCKS(ctx context.Context, _, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	return proxy.DialSOCKS(ctx, proxyOf(ctx), address)
}

// askedToWait ends a lookup whose cache asks for a longer wait than a lookup makes.
type askedToWait struct {
	error
	wait time.Duration
}

func (a askedToWait) Unwrap() error { return a.error }

type httpStatus int

func (status httpStatus) Error() string {
	return fmt.Sprintf("HTTP status %d", int(status))
}

type tunnelRefused int

func (status tunnelRefused) Error() string {
	return fmt.Sprintf("HTTP status %d for the tunnel", int(status))
}

// request is one file asked of a cache over HTTP.
type request struct {
	cache, address *url.URL
	// firstByteOnly asks whether the cache would send the file, not for what it holds.
	firstByteOnly bool
	// about names the file in an error.
	about func(error) error
}

func (c *Client) overHTTP(cache *url.URL) fetcher {
	return func(ctx context.Context, file string) ([]byte, answer, error) {
		address := cache.JoinPath(file)
		return c.inAttempts(ctx, request{cache: cache, address: address, about: func(err error) error {
			return &url.Error{Op: "Get", URL: address.String(), Err: err}
		}})
	}
}

// narOverHTTP asks for the first byte of a NAR file, with a GET as Nix sends it: an address
// that a redirect signs is signed for that method. Its errors leave the address out, which a cache wrote.
func (c *Client) narOverHTTP(cacheAddress string, cache *url.URL) fetcher {
	return func(ctx context.Context, reference string) ([]byte, answer, error) {
		address, err := narAddress(cache, reference)
		if err != nil {
			return nil, 0, err
		}
		// Nix gives up on a cache for a request that fails, not for a URL that it cannot read.
		return c.skippedAfterAFailure(cacheAddress, func(ctx context.Context, _ string) ([]byte, answer, error) {
			return c.inAttempts(ctx, request{cache: cache, address: address, firstByteOnly: true, about: func(err error) error { return err }})
		})(ctx, reference)
	}
}

func (c *Client) inAttempts(ctx context.Context, asked request) ([]byte, answer, error) {
	for attempt := 1; ; attempt++ {
		content, answer, err := c.get(ctx, asked)
		var failure transient
		switch {
		case !errors.As(err, &failure):
			return content, answer, err
		case failure.retryAfter > maxRetryDelay:
			return nil, 0, askedToWait{fmt.Errorf("%w, and the cache asks to wait %.0f seconds, where a lookup waits %.0f at most",
				failure.error, failure.retryAfter.Round(time.Second).Seconds(), maxRetryDelay.Seconds()), failure.retryAfter}
		case attempt == maxAttempts:
			return nil, 0, fmt.Errorf("%w, at attempt %d of %d", failure.error, attempt, maxAttempts)
		}
		if err := c.sleep(ctx, failure.delayAfter(attempt)); err != nil {
			return nil, 0, asked.about(err)
		}
	}
}

func (c *Client) get(ctx context.Context, asked request) ([]byte, answer, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	response, err := c.follow(ctx, asked)
	if err != nil {
		return nil, 0, transientUnlessFinal(asked.about(err))
	}
	defer response.Body.Close()

	switch {
	case response.StatusCode == http.StatusOK:
	case response.StatusCode == http.StatusPartialContent && asked.firstByteOnly:
	// An empty file has no first byte, and Nix can take no path from one.
	case response.StatusCode == http.StatusRequestedRangeNotSatisfiable && asked.firstByteOnly:
		return nil, missing, nil
	case response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone:
		return nil, missing, nil
	case response.StatusCode == http.StatusForbidden:
		return nil, forbidden, nil
	default:
		err := asked.about(httpStatus(response.StatusCode))
		if WillNotPass(err) {
			return nil, 0, err
		}
		limitsRequests := response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusServiceUnavailable
		return nil, 0, transient{err, limitsRequests, retryAfter(response.Header, time.Now())}
	}
	if asked.firstByteOnly {
		return hasFirstByte(response, asked.about)
	}
	content, err := readWhole(response.Body)
	if err != nil {
		return nil, 0, transientUnlessFinal(asked.about(inOwnWords(err)))
	}
	// Nix does not ask again for an answer that it cannot decode.
	if content, err = decode(content, response.Header.Values("Content-Encoding")); err != nil {
		return nil, 0, asked.about(lasting{err})
	}
	return content, found, nil
}

// hasFirstByte reads no further: a cache that knows no Range header sends the whole file.
func hasFirstByte(response *http.Response, about func(error) error) ([]byte, answer, error) {
	// An answer that ends where its connection closes may have been cut before its first byte.
	saysWhereItEnds := response.ContentLength >= 0 || len(response.TransferEncoding) > 0 || response.ProtoMajor > 1
	switch read, err := io.ReadFull(response.Body, make([]byte, 1)); {
	case read == 1:
		return nil, found, nil
	case err == io.EOF && response.StatusCode == http.StatusOK && saysWhereItEnds:
		return nil, missing, nil
	default:
		return nil, 0, transientUnlessFinal(about(inOwnWords(err)))
	}
}

// follow asks the transport for each address itself: Go's client quotes a Location that it
// cannot parse in its error and sends the last address on as Referer, signature and all.
func (c *Client) follow(ctx context.Context, asked request) (*http.Response, error) {
	// held names each file, by host name and path as Nix writes it, whose login was held back and not sent since.
	address, overHTTPS, held := asked.address, asked.cache.Scheme == "https", map[string]bool{}
	for redirects := 0; ; redirects++ {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
		if err != nil {
			return nil, errBadRedirect
		}
		// Naming the encodings keeps Go from undoing gzip itself.
		request.Header.Set("Accept-Encoding", acceptedEncodings)
		if asked.firstByteOnly {
			// Compressed on the way, an empty file has a first byte too.
			request.Header.Set("Accept-Encoding", "identity")
			request.Header.Set("Range", "bytes=0-0")
		}
		overHTTPS = overHTTPS || address.Scheme == "https"
		// A host that moves the request to HTTPS gets the login there, as it does from Nix.
		written, err := withPathInNixForm(address)
		if err != nil {
			return nil, errBadRedirect
		}
		file := strings.ToLower(address.Hostname()) + written.EscapedPath() + "?" + address.RawQuery
		if c.authorize(request, overHTTPS) {
			held[file] = true
		} else {
			delete(held, file)
		}
		response, err := c.ask(request)
		if err != nil {
			if redirects > 0 {
				err = fmt.Errorf("after a redirect: %w", err)
			}
			return nil, err
		}
		// curl follows the Location of any status from 300 to 399.
		location := response.Header.Get("Location")
		if response.StatusCode/100 != 3 || location == "" {
			// Nix sends each login on the way, so a refusal without one does not say what Nix would get.
			if len(held) > 0 && slices.Contains(refusals, response.StatusCode) {
				response.Body.Close()
				return nil, errLoginWithheld
			}
			return response, nil
		}
		response.Body.Close()
		reference, err := host.ParseAddress(location)
		if err != nil {
			return nil, errBadRedirect
		}
		next := address.ResolveReference(reference)
		switch {
		case (next.Scheme != "http" && next.Scheme != "https") || next.Hostname() == "":
			return nil, errBadRedirect
		case next.User != nil:
			return nil, errRedirectWithLogin
		case redirects == maxRedirects:
			return nil, errTooManyRedirects
		}
		address = next
	}
}

func (c *Client) ask(request *http.Request) (*http.Response, error) {
	through, err := c.proxies.For(request.URL)
	if err != nil {
		return nil, err
	}
	transport := c.transport
	if proxy.SpeaksSOCKS(through) {
		transport = c.socks
	}
	response, err := transport.RoundTrip(request.WithContext(context.WithValue(request.Context(), chosenProxy{}, through)))
	switch {
	case err == nil:
		return response, nil
	case through == nil:
		return nil, inOwnWords(err)
	}
	// A proxy on a socket has a path and no host.
	return nil, &url.Error{Op: "through the proxy", URL: through.Host + through.Path, Err: inOwnWords(err)}
}

// authorize gives a request the login of its own host, as curl does, also after a redirect. Unlike curl,
// it holds one back that would go in clear once the cache or an address on the way was asked over HTTPS.
func (c *Client) authorize(request *http.Request, overHTTPS bool) (withheld bool) {
	login, password, found := findLogin(c.credentials, request.URL.Hostname())
	switch {
	case !found:
	case overHTTPS && request.URL.Scheme != "https":
		return true
	default:
		request.SetBasicAuth(login, password)
	}
	return false
}

// mayPassLater agrees with classifyError in Nix's filetransfer.cc from 400 up. Below that,
// where Nix tries again, it does not.
func mayPassLater(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	case http.StatusNotImplemented, http.StatusHTTPVersionNotSupported, http.StatusNetworkAuthenticationRequired:
		return false
	}
	return status >= 500
}

// Like Nix, a lookup does not try a timeout again, although a later lookup may get an answer.
// Unlike Nix, it does not try a proxy variable again that it cannot use.
func transientUnlessFinal(err error) error {
	notAgainNow := []error{context.Canceled, context.DeadlineExceeded, errTimedOut, errLoginWithheld}
	if WillNotPass(err) || slices.ContainsFunc(notAgainNow, func(target error) bool { return errors.Is(err, target) }) {
		return err
	}
	return transient{error: err}
}

// delayAfter follows computeRetryDelayMs in Nix's filetransfer.cc with its jitter off,
// which only makes a wait shorter.
func (t transient) delayAfter(attempt int) time.Duration {
	first := firstRetryDelay
	if t.cacheLimitsRequests {
		first = firstRetryDelayWhenLimited
	}
	return max(t.retryAfter, first<<(attempt-1))
}

// retryAfter reads the header as Nix does: the last line that is a number of seconds or a
// date counts. Of the dates that curl reads for Nix, it reads the three forms of HTTP.
func retryAfter(header http.Header, now time.Time) time.Duration {
	var wait time.Duration
	for _, value := range header.Values("Retry-After") {
		if seconds, err := strconv.ParseUint(strings.TrimPrefix(value, "+"), 10, 32); err == nil {
			wait = time.Duration(seconds) * time.Second
		} else if date, err := http.ParseTime(value); err == nil {
			wait = max(0, date.Sub(now))
		}
	}
	return wait
}

func sleep(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
