package trust

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/Takishima/nix-ready/internal/narinfo"
	"github.com/Takishima/nix-ready/internal/storepath"
)

const (
	nixStore storepath.Dir = "/nix/store"

	nixosKey  = "cache.nixos.org-1:6NCHdD59X431o0gWypbMrAURkbJ16ZPMQFGspcDShjY="
	cachixKey = "nix-ready.cachix.org-1:c1u7AZhzMJQTmjbNBmp1DWfO6lygpD2Aq02uOuY/RAM="
	// A key made for one run of Nix 2.35.4, which signed the two narinfos below with it.
	runKey = "run-key-1:I8UwJbD7we0Am+A+6vpYl9NjydmizROBSTmAOp79yP4="

	dependency = "1gvx1vzlhlhkbhbvdp18jswpplr9if4k-dependency"
	dependent  = "fpm50y2zgr9l7j7kdd5xjsa1jkzs06jc-dependent"
	selfRef    = "z51x8r69j4g1qqpr57w6xmdxgvg2yp6q-selfref"

	dependentInfo = "StorePath: /nix/store/" + dependent + "\n" +
		"URL: nar/0ga76yrlzjy6fzqjlmdfhg1sx4573j97sx97bv0sy0nmivfvzp5v.nar.xz\n" +
		"NarHash: sha256:1dw8xl72vc6r02i93am2jc59y240njk68gx4jg865mr5l2l8cbrk\n" +
		"NarSize: 168\n" +
		"References: " + dependency + "\n"
	dependentSig = "Sig: run-key-1:zrumyf7KapndVU2a6I5gGKYYR8eUzeCGHw/reiim7fHep7DQTz3Ercdpt5amKHphrRLFyL0/vPps0DTbHpUADA==\n"

	selfRefInfo = "StorePath: /nix/store/" + selfRef + "\n" +
		"URL: nar/0wzphnhqn7wwd9kjjfrh0b1cvmwm400zr5qapnz6zi6jf475qkbi.nar.xz\n" +
		"NarHash: sha256:0m3k6vlx38fafpm6pddldfpkjm77an8rla7g45046vgms0vnx38x\n" +
		"NarSize: 224\n" +
		"References: " + dependency + " " + selfRef + "\n"
	selfRefSig = "Sig: run-key-1:XG9gJGuOUb1NOlPgaZzJSGNt1vrzFHljgSrPIu036xSusVO1Oy6bVnFrueLxFrkAaSoCUtL6NP6CicH3vvp1Cg==\n"
)

// ownKey signs in the tests: a secret key in the 64 bytes that Nix keeps, and its public half.
var ownKey = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))

func ownPublicKey(name string) string {
	return name + ":" + base64.StdEncoding.EncodeToString(ownKey.Public().(ed25519.PublicKey))
}

func parse(t *testing.T, storeDir storepath.Dir, text string) narinfo.Info {
	t.Helper()
	info, err := narinfo.Parse(storeDir, text)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func trusting(keys ...string) *Keys {
	return NewKeys(keys, nil, os.ReadFile)
}

// sign gives the Sig line that Nix would write for the narinfo with the secret half of ownKey.
func sign(t *testing.T, keyName, text string) string {
	t.Helper()
	signature := ed25519.Sign(ownKey, []byte(Fingerprint(nixStore, parse(t, nixStore, text))))
	return "Sig: " + keyName + ":" + base64.StdEncoding.EncodeToString(signature) + "\n"
}

func TestASampleSignedByItsCacheIsAccepted(t *testing.T) {
	tests := []struct {
		file, key string
	}{
		{"cache.nixos.org/x52lzqsw0akbghagjdk7w9q89ydjdy3j.narinfo", nixosKey},
		{"nix-ready.cachix.org/qqjyalxw4crdyw98iajh9927wwv2lpz1.narinfo", cachixKey},
	}
	for _, test := range tests {
		t.Run(test.file, func(t *testing.T) {
			text, err := os.ReadFile("../narinfo/testdata/" + test.file)
			if err != nil {
				t.Fatal(err)
			}
			info := parse(t, nixStore, string(text))
			for _, keys := range [][]string{{test.key}, {runKey, test.key}} {
				accepted, err := Policy{Keys: trusting(keys...)}.Accepts(nixStore, info, false)
				if !accepted || err != nil {
					t.Errorf("with the keys %q: Accepts = %t, %v, want true", keys, accepted, err)
				}
			}
			accepted, err := Policy{Keys: trusting(runKey)}.Accepts(nixStore, info, false)
			if accepted || err != nil {
				t.Errorf("with another key alone: Accepts = %t, %v, want false", accepted, err)
			}
		})
	}
}

func TestTheSignedTextIsTheFingerprintOfNix(t *testing.T) {
	text, err := os.ReadFile("../narinfo/testdata/cache.nixos.org/x52lzqsw0akbghagjdk7w9q89ydjdy3j.narinfo")
	if err != nil {
		t.Fatal(err)
	}
	const hello, glibc = "x52lzqsw0akbghagjdk7w9q89ydjdy3j-hello-2.12.3", "q4ncxd1d509cmav0w39vfsavxq85ljrl-glibc-2.44-94"
	want := "1;/nix/store/" + hello + ";sha256:0hk5p0nnk6ma30l7d8c91gj2az9db0nw5yxzj4g7y8bi4ar916b6;279592;/nix/store/" + glibc + ",/nix/store/" + hello
	if got := Fingerprint(nixStore, parse(t, nixStore, string(text))); got != want {
		t.Errorf("Fingerprint = %q, want %q", got, want)
	}

	atTheRoot := strings.Replace(string(text), "/nix/store/", "//", 1)
	want = "1;//" + hello + ";sha256:0hk5p0nnk6ma30l7d8c91gj2az9db0nw5yxzj4g7y8bi4ar916b6;279592;//" + glibc + ",//" + hello
	if got := Fingerprint("/", parse(t, "/", atTheRoot)); got != want {
		t.Errorf("Fingerprint in a store at the root = %q, want %q", got, want)
	}
}

func TestAccepts(t *testing.T) {
	replace := func(text, old, with string) string {
		if !strings.Contains(text, old) {
			t.Fatalf("%q is not in the narinfo", old)
		}
		return strings.Replace(text, old, with, 1)
	}
	goodSig := sign(t, "own-1", dependentInfo)
	tests := []struct {
		name         string
		text         string
		policy       Policy
		trustedCache bool
		want         bool
	}{
		{name: "a signature that Nix made, by a trusted key", text: dependentInfo + dependentSig, policy: Policy{Keys: trusting(runKey)}, want: true},
		{name: "a path that references itself", text: selfRefInfo + selfRefSig, policy: Policy{Keys: trusting(runKey)}, want: true},
		{name: "a signature of its own, by a trusted key", text: dependentInfo + goodSig, policy: Policy{Keys: trusting(ownPublicKey("own-1"))}, want: true},
		{name: "an unknown key", text: dependentInfo + dependentSig, policy: Policy{Keys: trusting(ownPublicKey("own-1"))}},
		{name: "the right name with another key", text: dependentInfo + dependentSig, policy: Policy{Keys: trusting(ownPublicKey("run-key-1"))}},
		{name: "no signature", text: dependentInfo, policy: Policy{Keys: trusting(runKey)}},
		{name: "no key", text: dependentInfo + dependentSig, policy: Policy{}},
		{name: "two signatures, the first by a trusted key", text: dependentInfo + goodSig + dependentSig, policy: Policy{Keys: trusting(ownPublicKey("own-1"))}, want: true},
		{name: "two signatures, the second by a trusted key", text: dependentInfo + goodSig + dependentSig, policy: Policy{Keys: trusting(runKey)}, want: true},
		{name: "two signatures under one name, one of them good", text: dependentInfo + dependentSig + sign(t, "run-key-1", dependentInfo), policy: Policy{Keys: trusting(runKey)}, want: true},
		{name: "two signatures, neither by a trusted key", text: dependentInfo + goodSig + dependentSig, policy: Policy{Keys: trusting(cachixKey)}},
		{name: "a dropped reference", text: replace(dependentInfo, "References: "+dependency, "References: ") + dependentSig, policy: Policy{Keys: trusting(runKey)}},
		{name: "an added reference", text: replace(dependentInfo, "References: ", "References: "+dependent+" ") + dependentSig, policy: Policy{Keys: trusting(runKey)}},
		{name: "another NAR size", text: replace(dependentInfo, "NarSize: 168", "NarSize: 169") + dependentSig, policy: Policy{Keys: trusting(runKey)}},
		{name: "another NAR hash", text: replace(dependentInfo, "NarHash: sha256:1", "NarHash: sha256:0") + dependentSig, policy: Policy{Keys: trusting(runKey)}},
		{name: "another path", text: replace(dependentInfo, dependent, dependency) + dependentSig, policy: Policy{Keys: trusting(runKey)}},
		{name: "the NAR hash in base 16", text: replace(dependentInfo, "sha256:1dw8xl72vc6r02i93am2jc59y240njk68gx4jg865mr5l2l8cbrk", "sha256:332f86a8a025d762d093a43f64a6b480089f0a93a2aa91a200d9b02d0eed88b7") + dependentSig, policy: Policy{Keys: trusting(runKey)}, want: true},
		{name: "another URL", text: replace(dependentInfo, "URL: nar/", "URL: https://elsewhere.example/") + dependentSig, policy: Policy{Keys: trusting(runKey)}, want: true},
		{name: "a signature of 64 bytes of zero", text: dependentInfo + "Sig: run-key-1:" + strings.Repeat("A", 86) + "==\n", policy: Policy{Keys: trusting(runKey)}},
		{name: "a signature of the wrong length under an unknown name", text: dependentInfo + "Sig: other-1:AAAA\n", policy: Policy{Keys: trusting(runKey)}},

		{name: "no signature, and none is required", text: dependentInfo, policy: Policy{AcceptUnsigned: true}, want: true},
		{name: "no signature, from a trusted cache", text: dependentInfo, policy: Policy{Keys: trusting(runKey)}, trustedCache: true, want: true},
		{name: "a signature of the wrong length, and none is required", text: dependentInfo + "Sig: run-key-1:AAAA\n", policy: Policy{AcceptUnsigned: true, Keys: trusting(runKey)}, want: true},
		{name: "a signature of the wrong length, from a trusted cache", text: dependentInfo + "Sig: run-key-1:AAAA\n", policy: Policy{Keys: trusting(runKey)}, trustedCache: true, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			accepted, err := test.policy.Accepts(nixStore, parse(t, nixStore, test.text), test.trustedCache)
			if accepted != test.want || err != nil {
				t.Errorf("Accepts = %t, %v, want %t", accepted, err, test.want)
			}
		})
	}
}

// Run beside Nix 2.35.4, 2.35.6 and 2.36.1: each fetched the NAR file and then failed with "hash mismatch".
func TestANarHashThatIsNotSha256IsAnErrorOfTheCacheOnceThePathIsTrusted(t *testing.T) {
	const sha512 = "sha512:1bqsh1k09zizzlm6hlz5qppanpmgwynk7lij9mlxlhrfgihy47ibs5prls8fdwa84dajig7mwsgfs5fc55vnspvbbm2sxjpk4xhh9gx"
	text := strings.Replace(dependentInfo, "sha256:1dw8xl72vc6r02i93am2jc59y240njk68gx4jg865mr5l2l8cbrk", sha512, 1)
	keys := trusting(ownPublicKey("own-1"))

	accepted, err := Policy{Keys: keys}.Accepts(nixStore, parse(t, nixStore, text), false)
	if accepted || err != nil {
		t.Errorf("without a signature: Accepts = %t, %v, want false and no error", accepted, err)
	}

	for name, policy := range map[string]Policy{"signed": {Keys: keys}, "no signature required": {AcceptUnsigned: true}} {
		accepted, err := policy.Accepts(nixStore, parse(t, nixStore, text+sign(t, "own-1", text)), false)
		want := "the NAR hash is a sha512 hash, and Nix takes a NAR file by its sha256 hash alone"
		if accepted || err == nil || err.Error() != want || StopsNix(err) {
			t.Errorf("%s: Accepts = %t, %v, want the error %q, which does not stop Nix", name, accepted, err, want)
		}
	}
}

func TestASignatureOfTheWrongLengthByATrustedKeyStopsNix(t *testing.T) {
	keys := trusting(runKey)
	for _, signature := range []string{
		"Sig: run-key-1:" + strings.Repeat("A", 84) + "\n",
		"Sig: run-key-1:" + strings.Repeat("A", 87) + "=\n",
		"Sig: run-key-1:AAAA\n" + dependentSig,
		dependentSig + "Sig: run-key-1:AAAA\n",
	} {
		accepted, err := Policy{Keys: keys}.Accepts(nixStore, parse(t, nixStore, dependentInfo+signature), false)
		if accepted || err == nil || !StopsNix(err) || !strings.Contains(err.Error(), `the signature by the key "run-key-1" is `) {
			t.Errorf("%q: Accepts = %t, %v, want an error that stops Nix", signature, accepted, err)
		}
	}
}

func TestAnErrorHoldsNoMoreThan64BytesOfAKeyName(t *testing.T) {
	name := strings.Repeat("k", 1000)
	keys := trusting(name + ":" + strings.TrimPrefix(runKey, "run-key-1:"))
	_, err := Policy{Keys: keys}.Accepts(nixStore, parse(t, nixStore, dependentInfo+"Sig: "+name+":AAAA\n"), false)
	if err == nil || strings.Contains(err.Error(), strings.Repeat("k", 65)) {
		t.Errorf("got the error %v, want one with at most 64 bytes of the key name", err)
	}
}
