package proxy

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

const (
	first  = "http://a.test:3128"
	second = "http://b.test:3128"
)

// choose reads the variables from "name=value" pairs.
func choose(t *testing.T, target string, environment ...string) (*url.URL, error) {
	t.Helper()
	values := map[string]string{}
	for _, pair := range environment {
		name, value, _ := strings.Cut(pair, "=")
		values[name] = value
	}
	address, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	return Read(func(name string) string { return values[name] }).For(address)
}

// pick returns the proxy as text, "" for none.
func pick(t *testing.T, target string, environment ...string) (string, error) {
	t.Helper()
	proxy, err := choose(t, target, environment...)
	if proxy == nil {
		return "", err
	}
	return proxy.String(), err
}

func TestTheVariableIsChosenAsCurlDoes(t *testing.T) {
	const overHTTP, overHTTPS = "http://cache.example.org", "https://cache.example.org"
	for _, test := range []struct {
		target      string
		environment []string
		want        string
	}{
		{overHTTP, nil, ""},
		{overHTTP, []string{"http_proxy=" + first}, first},
		{overHTTP, []string{"HTTP_PROXY=" + first}, ""},
		{overHTTP, []string{"http_proxy=" + first, "HTTP_PROXY=" + second}, first},
		{overHTTP, []string{"http_proxy=", "HTTP_PROXY=" + first}, ""},
		{overHTTP, []string{"https_proxy=" + first}, ""},
		{overHTTP, []string{"all_proxy=" + first}, first},
		{overHTTP, []string{"ALL_PROXY=" + first}, first},
		{overHTTP, []string{"all_proxy=" + first, "ALL_PROXY=" + second}, first},
		{overHTTP, []string{"all_proxy=", "ALL_PROXY=" + second}, second},
		{overHTTP, []string{"http_proxy=" + first, "all_proxy=" + second}, first},
		{overHTTP, []string{"http_proxy=", "all_proxy=" + second}, second},
		{overHTTP, []string{"HTTP_PROXY=" + first, "ALL_PROXY=" + second}, second},
		{overHTTP, []string{"http_proxy=" + first, "REQUEST_METHOD=GET"}, first},
		{overHTTPS, nil, ""},
		{overHTTPS, []string{"https_proxy=" + first}, first},
		{overHTTPS, []string{"HTTPS_PROXY=" + first}, first},
		{overHTTPS, []string{"https_proxy=" + first, "HTTPS_PROXY=" + second}, first},
		{overHTTPS, []string{"https_proxy=", "HTTPS_PROXY=" + second}, second},
		{overHTTPS, []string{"http_proxy=" + first}, ""},
		{overHTTPS, []string{"all_proxy=" + first}, first},
		{overHTTPS, []string{"HTTPS_PROXY=" + first, "all_proxy=" + second}, first},
		{overHTTP, []string{"http_proxy=" + first, "NO_PROXY=*"}, ""},
		{overHTTP, []string{"http_proxy=" + first, "no_proxy=other.test", "NO_PROXY=*"}, first},
		{overHTTP, []string{"http_proxy=" + first, "no_proxy=", "NO_PROXY=*"}, ""},
		{overHTTP, []string{"http_proxy=not an address", "no_proxy=*"}, ""},
		{overHTTP, []string{"https_proxy=not an address"}, ""},
	} {
		t.Run(test.target+" "+strings.Join(test.environment, " "), func(t *testing.T) {
			got, err := pick(t, test.target, test.environment...)
			if err != nil || got != test.want {
				t.Errorf("proxy = %q, %v, want %q", got, err, test.want)
			}
		})
	}
}

func TestNoProxyIsReadAsCurlDoes(t *testing.T) {
	const (
		byName    = "http://cache.example.org"
		byAddress = "http://127.0.0.1:8080"
		byIPv6    = "http://[::1]:8080"
		withZone  = "http://[fe80::1%25eth0]:8080"
	)
	for _, test := range []struct {
		target, noProxy string
		exempt          bool
	}{
		{byName, "*", true},
		{byName, "*,other.test", false},
		{byName, " * ", false},
		{byName, "* example.org", false},
		{byName, "cache.example.org", true},
		{byName, "CACHE.Example.ORG", true},
		{"http://CACHE.EXAMPLE.ORG", "example.org", true},
		{byName, "example.org", true},
		{byName, ".example.org", true},
		{"http://example.org", ".example.org", true},
		{byName, "example.org.", true},
		{"http://cache.example.org.", "example.org", true},
		{byName, "org", true},
		{byName, "ample.org", false},
		{byName, "x.cache.example.org", false},
		{byName, "*.example.org", false},
		{byName, "*.org", false},
		{byName, ".", false},
		{"http://cache.example.org:8080", "cache.example.org:8080", false},
		{byName, "other.test,example.org", true},
		{byName, "a.test,b.test,cache.example.org", true},
		{byName, "other.test, example.org", true},
		{byName, "other.test ,example.org", true},
		{byName, "other.test,,example.org", true},
		{byName, " example.org", true},
		{byName, ",example.org", true},
		{byName, "other.test example.org", false},
		{byName, "other.test\texample.org", false},
		{byName, "example.org\t,other.test", true},
		{byName, "other.test,\texample.org", true},
		{byName, "other.test \t ,example.org", true},
		{byName, "127.0.0.1", false},
		{"http://localhost:8080", "", false},
		{"http://localhost:8080", "localhost", true},
		{"http://localhost:8080", "127.0.0.1", false},
		{byAddress, "", false},
		{byAddress, "127.0.0.1", true},
		{byAddress, "127.0.0.1/32", true},
		{byAddress, "127.0.0.0/8", true},
		{byAddress, "127.0.0.1/8", true},
		{byAddress, "127.0.0.0/31", true},
		{byAddress, "0.0.0.0/1", true},
		{byAddress, "128.0.0.0/1", false},
		{byAddress, "10.0.0.0/8", false},
		// curl 8.22.0 and 8.23.0 take a network of length 0 as one address.
		{byAddress, "0.0.0.0/0", true},
		{byAddress, "::/0", false},
		{byAddress, "127.0.0.1/33", false},
		{byAddress, "127.0.0.1/", false},
		{byAddress, "127.0.0.1:8080", false},
		{byAddress, "127.0.0", false},
		{byAddress, "127.1", false},
		{byAddress, ".127.0.0.1", false},
		{byAddress, "localhost", false},
		{byIPv6, "", false},
		{byIPv6, "::1", true},
		{byIPv6, "0:0:0:0:0:0:0:1", true},
		{byIPv6, "::1/128", true},
		{byIPv6, "::/0", true},
		{byIPv6, "0.0.0.0/0", false},
		{byIPv6, "[::1]", false},
		{withZone, "fe80::1", true},
		{withZone, "fe80::/10", true},
		{withZone, "fe80::2", false},
		{withZone, "fe80::1%eth0", false},
	} {
		t.Run(test.target+" "+test.noProxy, func(t *testing.T) {
			got, err := pick(t, test.target, "http_proxy="+first, "no_proxy="+test.noProxy)
			if err != nil || (got == "") != test.exempt {
				t.Errorf("proxy = %q, %v, want exempt %v", got, err, test.exempt)
			}
		})
	}
}

func TestTheAddressOfAProxyIsReadAsCurlDoes(t *testing.T) {
	for value, want := range map[string]string{
		"proxy.test:3128":                       "http://proxy.test:3128",
		"http://proxy.test:3128/":               "http://proxy.test:3128",
		"http://proxy.test:3128/some/path?x=1":  "http://proxy.test:3128",
		"HTTP://proxy.test:3128":                "http://proxy.test:3128",
		"http://[::1]:3128":                     "http://[::1]:3128",
		"http://user:secret@proxy.test:3128":    "http://user:secret@proxy.test:3128",
		"user:secret@proxy.test:3128":           "http://user:secret@proxy.test:3128",
		"http://@proxy.test:3128":               "http://proxy.test:3128",
		"http://:@proxy.test:3128":              "http://proxy.test:3128",
		"http:/proxy.test:3128":                 "http://proxy.test:3128",
		"http:///proxy.test:3128":               "http://proxy.test:3128",
		"https://proxy.test:3128":               "https://proxy.test:3128",
		"socks5://proxy.test:9050":              "socks5://proxy.test:9050",
		"socks5h://user:secret@proxy.test:9050": "socks5h://user:secret@proxy.test:9050",
		"http://proxy.test:0":                   "http://proxy.test:0",
		"http://proxy.test:65535":               "http://proxy.test:65535",
		"http://proxy.test:0003128":             "http://proxy.test:3128",
		"http://proxy.test:":                    "http://proxy.test:1080",
		"http://proxy.test:/":                   "http://proxy.test:1080",
		// Without a port, curl 8.22.0 and 8.23.0 ask an HTTP proxy at port 80.
		"http://proxy.test":        "http://proxy.test:1080",
		"proxy.test":               "http://proxy.test:1080",
		"https://proxy.test":       "https://proxy.test:443",
		"socks5://proxy.test":      "socks5://proxy.test:1080",
		"socks5h://proxy.test":     "socks5h://proxy.test:1080",
		"socks5h://localhost/":     "socks5h://localhost:1080",
		"socks5h://localhost/?x=1": "socks5h://localhost:1080",
		"socks5h://localhost#x":    "socks5h://localhost:1080",
		"http://localhost/run":     "http://localhost:1080",
		"socks://proxy.test":       "socks4://proxy.test:1080",
		"socks4://proxy.test:9050": "socks4://proxy.test:9050",
		"SOCKS4A://proxy.test":     "socks4a://proxy.test:1080",

		"127.1":                           "http://127.0.0.1:1080",
		"http://0x7f.1:3128":              "http://127.0.0.1:3128",
		"socks5h://2130706433":            "socks5h://127.0.0.1:1080",
		"http://user:secret@proxy%2Etest": "http://user:secret@proxy.test:1080",

		"socks5h://localhost/run/sock":               "socks5h:///run/sock",
		"socks5h://%6Cocalhost/run/sock":             "socks5h:///run/sock",
		"socks5://LOCALHOST:1080/run/sock?x":         "socks5:///run/sock",
		"socks://localhost/run/sock#x":               "socks4:///run/sock",
		"socks4a://user:secret@localhost/run/so%2Fk": "socks4a://user:secret@/run/so/k",
		"socks5h://localhost/run/100%":               "socks5h:///run/100%25",
		"socks5h://proxy.test/run/sock":              "socks5h://proxy.test:1080",
		"socks5h://localhost./run/sock":              "socks5h://localhost.:1080",
		"socks5h://localhost/run/./none/../sock":     "socks5h:///run/sock",
		"socks5h://localhost/../run//%2E/.%2e/sock":  "socks5h:///run/sock",
		"socks5h://localhost/run/..sock/.%2e%2E/a.":  "socks5h:///run/..sock/.../a.",
		"socks5h://localhost/run/sock/.":             "socks5h:///run/sock/",
		"socks5h://localhost/run/..":                 "socks5h://localhost:1080",
		"socks5h://localhost/run/a@b":                "socks5h:///run/a@b",
		"socks4a://user:secret@LOCALHOST/run/a@b":    "socks4a://user:secret@/run/a@b",
		"socks://localhost/run/sock?a@b":             "socks4:///run/sock",

		"socks5h://@proxy.test":  "socks5h://:@proxy.test:1080",
		"socks5://:@proxy.test":  "socks5://:@proxy.test:1080",
		"socks4://@proxy.test":   "socks4://:@proxy.test:1080",
		"socks5h://@localhost/s": "socks5h://:@/s",
	} {
		t.Run(value, func(t *testing.T) {
			got, err := pick(t, "http://cache.example.org", "http_proxy="+value)
			if err != nil || got != want {
				t.Errorf("proxy = %q, %v, want %q", got, err, want)
			}
		})
	}
}

func TestTheLoginOfAProxyIsReadAsCurlDoes(t *testing.T) {
	for value, want := range map[string][2]string{
		"http://user:secret@proxy.test":            {"user", "secret"},
		"user:secret@proxy.test":                   {"user", "secret"},
		"socks5h://user:secret@proxy.test":         {"user", "secret"},
		"http://user@proxy.test":                   {"user", ""},
		"http://user:@proxy.test":                  {"user", ""},
		"http://:secret@proxy.test":                {"", "secret"},
		"http://user:sec:ret@proxy.test":           {"user", "sec:ret"},
		"http://us%20er:s%40c%3Ar%2Fet@proxy.test": {"us er", "s@c:r/et"},
		"http://us%3Aer:secret@proxy.test":         {"us:er", "secret"},
		"http://user;opt:sec+ret@proxy.test":       {"user;opt", "sec+ret"},
		`http://CORP\user:secret@proxy.test`:       {`CORP\user`, "secret"},
		"http://user:100%secret@proxy.test":        {"user", "100%secret"},
		"http://user:sec%2zret%@proxy.test":        {"user", "sec%2zret%"},
		"http://us%20er:sec%zzret@proxy.test":      {"us er", "sec%zzret"},
		"http://us^er:s{e|c\"r<e>t`[]@proxy.test":  {"us^er", "s{e|c\"r<e>t`[]"},
		"http://user:sec%7Fret%80@proxy.test":      {"user", "sec\x7fret\x80"},
	} {
		t.Run(value, func(t *testing.T) {
			got, err := choose(t, "http://cache.example.org", "http_proxy="+value)
			if err != nil || got.User == nil {
				t.Fatalf("proxy = %v, %v, want one with a login", got, err)
			}
			password, _ := got.User.Password()
			if login := [2]string{got.User.Username(), password}; login != want {
				t.Errorf("login = %q, want %q", login, want)
			}
		})
	}
}

func TestAnUnusableProxyIsAnErrorThatKeepsTheValueToItself(t *testing.T) {
	for value, problem := range map[string]string{
		"http://user:secret@proxy.test:3128 x": "cannot be read as an address",
		" http://user:secret@proxy.test:3128":  "cannot be read as an address",
		"http://user:secret@proxy.test:3128 ":  "cannot be read as an address",
		"http://user:secret\t@proxy.test:3128": "cannot be read as an address",
		"http://user:secret\x7f@proxy.test":    "cannot be read as an address",
		"http://user:sec@ret@proxy.test:3128":  "cannot be read as an address",
		"http://user@corp:secret@proxy.test":   "cannot be read as an address",
		"http://user:secret@proxy%2Ftest":      "cannot be read as an address",
		"http://user:secret@proxy$test":        "cannot be read as an address",
		"http://user:secret@b%C3%BCcher.test":  "cannot be read as an address",
		"http://user:secret@proxy.test:80a":    "cannot be read as an address",
		"http:proxy.test:3128":                 "cannot be read as an address",
		"http://user:secret@proxy.test:65536":  "has a port that is no number from 0 to 65535",
		"http://user:secret@[::1]:99999":       "has a port that is no number from 0 to 65535",
		"socks5h://proxy.test:4294968376":      "has a port that is no number from 0 to 65535",
		"proxy.test:":                          "has a port that is no number from 0 to 65535",
		"user:secret@[::1]:":                   "has a port that is no number from 0 to 65535",
		"http://user:sec/ret@proxy.test:3128":  "has an @ after a /, a ? or a #",
		"http://user:sec?ret@proxy.test:3128":  "has an @ after a /, a ? or a #",
		"http://user:3128#sec@proxy.test:3128": "has an @ after a /, a ? or a #",
		"socks5h://proxy.test/run/a@b":         "has an @ after a /, a ? or a #",
		"http://localhost/run/a@b":             "has an @ after a /, a ? or a #",
		"http://user:sec%0Aret@proxy.test":     "holds a control character in its login",
		"http://user%00:secret@proxy.test":     "holds a control character in its login",
		"socks5h://user:secret@localhost/s%00": "names a socket with a control character in its path",
		"socks4://user:secret@localhost/s%1Fk": "names a socket with a control character in its path",
		"http://":                              "names no host",
		"http://user:secret@:3128":             "names no host",
		"ftp://user:secret@proxy.test:3128":    "has a scheme that is none of http, https, socks, socks4, socks4a, socks5 and socks5h",
	} {
		t.Run(value, func(t *testing.T) {
			got, err := pick(t, "https://cache.example.org", "HTTPS_PROXY="+value)
			var unusable *VariableError
			if got != "" || !errors.As(err, &unusable) {
				t.Fatalf("proxy = %q, %v, want a VariableError", got, err)
			}
			text := err.Error()
			if !strings.HasPrefix(text, "the proxy in HTTPS_PROXY "+problem) {
				t.Errorf("error = %q, want it to name HTTPS_PROXY and say %q", text, problem)
			}
			if strings.Contains(text, "sec") || strings.Contains(text, "user") {
				t.Errorf("error = %q, which shows a part of the login", text)
			}
		})
	}
}
