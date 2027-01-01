package nixhash

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

// The digests of the text "nix-ready", in each form that "nix hash convert" of Nix 2.35.4 prints.
var converted = []struct {
	algorithm, base16, nix32, base64 string
}{
	{"md5", "9fcfef7f3eef29734f827aa522f23e6a", "3a7vr259bsh97p6agg7rzyzkwz", "n8/vfz7vKXNPgnqlIvI+ag=="},
	{"sha1", "8e759457dca4b7362d25e02b96632a46fc134091", "j5017z2659ircaz04lnkddx4vibr8xcf", "jnWUV9yktzYtJeArlmMqRvwTQJE="},
	{
		"sha256",
		"f4ce676d5f0cc1b01da29a2e1439ac0d59e79e6eca3643158b3b42629c328736",
		"0dl76af64hivical6dnadsgffn8dmhwi8blsl8fv1h8cbxnngkpl",
		"9M5nbV8MwbAdopouFDmsDVnnnm7KNkMViztCYpwyhzY=",
	},
	{
		"sha512",
		"fd25083b9957762dea5afb6abb4b61ae68f734afe745a91a418a378734cdb7e8150ff1303e9721edb42619e999d6f357af55f7e2f2293495fe1f7f0233408d57",
		"1bqsh1k09zizzlm6hlz5qppanpmgwynk7lij9mlxlhrfgihy47ibs5prls8fdwa84dajig7mwsgfs5fc55vnspvbbm2sxjpk4xhh9gx",
		"/SUIO5lXdi3qWvtqu0thrmj3NK/nRakaQYo3hzTNt+gVD/EwPpch7bQmGemZ1vNXr1X34vIpNJX+H38CM0CNVw==",
	},
}

func TestParseReadsEachFormThatNixWrites(t *testing.T) {
	for _, digest := range converted {
		want, err := hex.DecodeString(digest.base16)
		if err != nil {
			t.Fatal(err)
		}
		forms := map[string]string{
			"base 16":              digest.algorithm + ":" + digest.base16,
			"base 16 in capitals":  digest.algorithm + ":" + strings.ToUpper(digest.base16),
			"Nix's base 32":        digest.algorithm + ":" + digest.nix32,
			"Base64":               digest.algorithm + ":" + digest.base64,
			"SRI":                  digest.algorithm + "-" + digest.base64,
			"SRI without padding":  digest.algorithm + "-" + strings.TrimRight(digest.base64, "="),
			"SRI with more behind": digest.algorithm + "-" + strings.TrimRight(digest.base64, "=") + "=junk",
		}
		for form, text := range forms {
			t.Run(digest.algorithm+" in "+form, func(t *testing.T) {
				hash, err := Parse(text)
				if err != nil {
					t.Fatalf("Parse(%q) failed: %v", text, err)
				}
				if hash.Algorithm != digest.algorithm || !bytes.Equal(hash.Digest, want) {
					t.Errorf("Parse(%q) = %s:%x, want %s:%x", text, hash.Algorithm, hash.Digest, digest.algorithm, want)
				}
			})
		}
	}
}

func TestAHashIsPrintedAsNixPrintsIt(t *testing.T) {
	for _, digest := range converted {
		hash, err := Parse(digest.algorithm + ":" + digest.base16)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := hash.Nix32(), digest.algorithm+":"+digest.nix32; got != want {
			t.Errorf("Nix32() = %q, want %q", got, want)
		}
		if got, want := hash.Base16(), digest.algorithm+":"+digest.base16; got != want {
			t.Errorf("Base16() = %q, want %q", got, want)
		}
	}
	if got := EncodeNix32(nil); got != "" {
		t.Errorf("EncodeNix32 of nothing = %q, want nothing", got)
	}
}

func TestParseFails(t *testing.T) {
	sha256 := converted[2]
	tests := []struct {
		name, text, want string
	}{
		{"no algorithm", sha256.nix32, "names no algorithm"},
		{"an empty value", "", "names no algorithm"},
		{"an unknown algorithm", "sha999:" + sha256.nix32, `"sha999" is none of the hash algorithms`},
		{"an algorithm in capitals", "SHA256:" + sha256.nix32, `"SHA256" is none of the hash algorithms`},
		{"blake3", "blake3:" + sha256.nix32, `"blake3" is none of the hash algorithms`},
		{"an unknown algorithm in the SRI form", "sha999-" + sha256.base64, `"sha999" is none of the hash algorithms`},
		{"an SRI hash behind a colon", "sha256:sha256-" + sha256.base64, "is not a sha256 digest of 32 bytes"},
		{"a digest that is too short", "sha256:" + sha256.nix32[1:], "is not a sha256 digest of 32 bytes"},
		{"a character outside base 16", "sha256:g" + sha256.base16[1:], "is not a sha256 digest of 32 bytes"},
		{"a character outside Nix's base 32", "sha256:e" + sha256.nix32[1:], "is not a sha256 digest of 32 bytes"},
		{"a character outside Base64", "sha256:!" + sha256.base64[1:], "is not a sha256 digest of 32 bytes"},
		{"Base64 without padding", "sha256:" + strings.TrimRight(sha256.base64, "="), "is not a sha256 digest of 32 bytes"},
		{"an SRI hash that is too short", "sha256-" + sha256.base64[4:], "is not a sha256 digest of 32 bytes"},
		{"a digest of another algorithm", "sha1:" + sha256.nix32, "is not a sha1 digest of 20 bytes"},
		// The first digit of 52 holds one bit of the digest, and the first of 26 holds three.
		{"bits beyond a sha256 digest", "sha256:2" + sha256.nix32[1:], "is not a sha256 digest of 32 bytes"},
		{"bits beyond an md5 digest", "md5:8" + converted[0].nix32[1:], "is not a md5 digest of 16 bytes"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			hash, err := Parse(test.text)
			if err == nil {
				t.Fatalf("Parse(%q) = %v, want an error", test.text, hash)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("Parse(%q) failed with %q, want an error with %q", test.text, err, test.want)
			}
		})
	}
}

func TestAnErrorHoldsNoMoreThan64BytesOfAHash(t *testing.T) {
	long := strings.Repeat("A", 1000)
	for _, text := range []string{long, long + ":" + long, "sha256:" + long, "sha256-" + long} {
		_, err := Parse(text)
		if err == nil {
			t.Fatalf("Parse of %d bytes succeeded", len(text))
		}
		if strings.Contains(err.Error(), strings.Repeat("A", 65)) {
			t.Errorf("the error holds more than 64 bytes of the hash: %v", err)
		}
	}
}

func TestParseDigestTakesNoSRIForm(t *testing.T) {
	sha256 := converted[2]
	if _, err := ParseDigest("sha256", sha256.nix32); err != nil {
		t.Errorf("ParseDigest failed for Nix's base 32: %v", err)
	}
	if hash, err := ParseDigest("sha256", "sha256-"+sha256.base64); err == nil {
		t.Errorf("ParseDigest read the SRI form as %v", hash)
	}
}

func TestDecodeBase64ReadsAsNixDoes(t *testing.T) {
	tests := []struct {
		encoded string
		want    string
	}{
		{"aGVsbG8=", "hello"},
		{"aGVsbG8", "hello"},
		{"aGVs\nbG8=\n", "hello"},
		{"aGVsbG8=aGVsbG8=", "hello"},
		// Two bits are left over, and are dropped.
		{"aGVsbG9", "hello"},
		{"", ""},
	}
	for _, test := range tests {
		decoded, err := DecodeBase64(test.encoded)
		if err != nil || string(decoded) != test.want {
			t.Errorf("DecodeBase64(%q) = %q, %v, want %q", test.encoded, decoded, err, test.want)
		}
	}
	if decoded, err := DecodeBase64("aGVs bG8="); err == nil {
		t.Errorf("DecodeBase64 read a space as %q", decoded)
	}
}
