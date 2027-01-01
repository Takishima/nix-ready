package host

import (
	"net/url"
	"reflect"
	"testing"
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
