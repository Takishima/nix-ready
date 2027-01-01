package narinfo

import (
	"encoding/base64"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Takishima/nix-ready/internal/storepath"
)

const (
	nixStore storepath.Dir = "/nix/store"

	hash       = "0123456789abcdfghijklmnpqrsvwxyz"
	self       = hash + "-hello-2.12.1"
	dependency = "zyxwvsrqpnmlkjihgfdcba9876543210-glibc-2.40"

	storePathLine = "StorePath: /nix/store/" + self + "\n"
	urlLine       = "URL: nar/hello.nar.xz\n"
	narHashLine   = "NarHash: sha256:0hk5p0nnk6ma30l7d8c91gj2az9db0nw5yxzj4g7y8bi4ar916b6\n"
	narSizeLine   = "NarSize: 279592\n"
	required      = storePathLine + urlLine + narHashLine + narSizeLine
	caLine        = "CA: fixed:sha256:183a6rxnhixiyykd7qis0y9g9cfqhpkk872a245y3zl28can0pqd\n"
)

var requiredOnly = parsed{storePath: "/nix/store/" + self, url: "nar/hello.nar.xz"}

type parsed struct {
	storePath  string
	url        string
	references []string
	signatures []string
}

func describe(info Info) parsed {
	described := parsed{storePath: nixStore.Join(info.StorePath), url: info.URL}
	for _, reference := range info.References {
		described.references = append(described.references, reference.BaseName())
	}
	for _, signature := range info.Signatures {
		described.signatures = append(described.signatures, signature.KeyName+":"+base64.StdEncoding.EncodeToString(signature.Bytes))
	}
	return described
}

func TestParseSamples(t *testing.T) {
	tests := []struct {
		file string
		want parsed
	}{
		{
			file: "cache.nixos.org/x52lzqsw0akbghagjdk7w9q89ydjdy3j.narinfo",
			want: parsed{
				storePath: "/nix/store/x52lzqsw0akbghagjdk7w9q89ydjdy3j-hello-2.12.3",
				url:       "nar/0hk5p0nnk6ma30l7d8c91gj2az9db0nw5yxzj4g7y8bi4ar916b6.nar.zst",
				references: []string{
					"q4ncxd1d509cmav0w39vfsavxq85ljrl-glibc-2.44-94",
					"x52lzqsw0akbghagjdk7w9q89ydjdy3j-hello-2.12.3",
				},
				signatures: []string{"cache.nixos.org-1:OAKOl3Wcm/0PhCt9u6hriWdnlNCkj3ddOU86XU8zLf9MJeEYVyvBA3cw3fGNR8QrFrngHZYfR42yKsaG+5zrBw=="},
			},
		},
		{
			file: "cache.nixos.org/wj7phsmi7ncidl8k00p489krqss7n9sd.narinfo",
			want: parsed{
				storePath:  "/nix/store/wj7phsmi7ncidl8k00p489krqss7n9sd-hello-2.12.3.tar.gz",
				url:        "nar/0fsxp2bgcinx2wmqw6w5x82j2bmsvl87ls3szxvffn4f5za9ipyi.nar.zst",
				signatures: []string{"cache.nixos.org-1:w0Y6DIyNx+0DIeJy0fmcClW6vR+GR6SUuNuU4OonjABhIdSHutyaZ3j9+IOSrDpV4rnpdlj9+18ticWaOyYxAg=="},
			},
		},
		{
			file: "nix-ready.cachix.org/qqjyalxw4crdyw98iajh9927wwv2lpz1.narinfo",
			want: parsed{
				storePath:  "/nix/store/qqjyalxw4crdyw98iajh9927wwv2lpz1-nix-ready-0.1.0-dev",
				url:        "nar/9ff23bd7-0f70-43a4-a6e4-efb1216fe4a5.nar.zst",
				signatures: []string{"nix-ready.cachix.org-1:uyCtfpgId5BTiPQ+mThb23JtpYbrfX1rf0p29wwIoCNylegxGkFzml3o8zaY8wsS0hoBU/a6VyxzD944oLGXDg=="},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			text, err := os.ReadFile("testdata/" + tt.file)
			if err != nil {
				t.Fatal(err)
			}
			info, err := Parse(nixStore, string(text))
			if err != nil {
				t.Fatal(err)
			}
			if got := describe(info); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParse(t *testing.T) {
	withReferences := func(references ...string) parsed {
		return parsed{storePath: requiredOnly.storePath, url: requiredOnly.url, references: references}
	}
	withSignatures := func(signatures ...string) parsed {
		return parsed{storePath: requiredOnly.storePath, url: requiredOnly.url, signatures: signatures}
	}
	replace := func(line, with string) string {
		return strings.Replace(required, line, with, 1)
	}

	tests := []struct {
		name    string
		text    string
		want    parsed
		wantErr string
	}{
		{name: "required fields alone", text: required, want: requiredOnly},
		{name: "unknown field", text: required + "System: x86_64-linux\n", want: requiredOnly},
		{name: "no final newline", text: strings.TrimSuffix(required, "\n"), wantErr: "line 4: no newline ends the value"},
		{name: "empty", text: "", wantErr: "StorePath is missing"},
		{name: "blank line at the end", text: required + "\n", wantErr: `line 5: no ":" ends the field name`},
		{name: "line without a colon at the end", text: required + "junk\n", wantErr: `line 5: no ":" ends the field name`},
		{name: "line without a colon hides the next line", text: required + "junk\nSig: key-1:YWJj\n", want: requiredOnly},
		{name: "blank line hides the next line", text: "\n" + required, wantErr: "StorePath is missing"},
		{name: "byte after the colon is skipped", text: replace(urlLine, "URL:nar/hello.nar.xz\n"), want: parsed{storePath: requiredOnly.storePath, url: "ar/hello.nar.xz"}},
		{name: "colon at the end of a line takes the next line as the value", text: required + "References:\nSig: key-1:YWJj\n", wantErr: `line 5: References: "Sig:" is not the base name of a store path: no "-" separates a hash from a name`},
		{name: "colon at the end of the last line", text: required + "References:\n", wantErr: "line 5: no newline ends the value"},
		{name: "colon as the last byte", text: required + "References:", wantErr: "line 5: no newline ends the value"},
		{name: "error after a line without a colon", text: required + "junk\nSig: key-1:YWJj\nSig: YWJj\n", wantErr: `line 7: Sig: no ":" separates a key name from a signature`},
		{name: "carriage returns", text: strings.ReplaceAll(required, "\n", "\r\n"), wantErr: `line 1: StorePath: "/nix/store/` + self + `\r" is not a store path: the name contains "\r", which is not an ASCII letter, a digit or one of +-._?=`},

		{name: "without StorePath", text: replace(storePathLine, ""), wantErr: "StorePath is missing"},
		{name: "without NarHash", text: replace(narHashLine, ""), wantErr: "NarHash is missing"},
		{name: "without URL", text: replace(urlLine, ""), wantErr: "URL is missing or empty"},
		{name: "empty URL", text: replace(urlLine, "URL: \n"), wantErr: "URL is missing or empty"},
		{name: "without NarSize", text: replace(narSizeLine, ""), wantErr: "NarSize is missing or zero"},
		{name: "NarSize of zero", text: replace(narSizeLine, "NarSize: 0\n"), wantErr: "NarSize is missing or zero"},

		{name: "second StorePath replaces the first", text: required + "StorePath: /nix/store/" + dependency + "\n", want: parsed{storePath: "/nix/store/" + dependency, url: requiredOnly.url}},
		{name: "second URL replaces the first", text: required + "URL: nar/other.nar\n", want: parsed{storePath: requiredOnly.storePath, url: "nar/other.nar"}},
		{name: "second NarSize replaces the first", text: required + "NarSize: 0\n", wantErr: "NarSize is missing or zero"},

		{name: "StorePath in another store", text: replace(storePathLine, "StorePath: /gnu/store/"+self+"\n"), wantErr: `line 1: StorePath: "/gnu/store/` + self + `" is not a store path: it is not in /nix/store`},
		{name: "StorePath with a trailing slash", text: replace(storePathLine, "StorePath: /nix/store/"+self+"/\n"), want: requiredOnly},
		{name: "StorePath with a doubled slash", text: replace(storePathLine, "StorePath: /nix/store//"+self+"\n"), want: requiredOnly},
		{name: "StorePath below a store path", text: replace(storePathLine, "StorePath: /nix/store/"+self+"/bin/hello\n"), wantErr: `line 1: StorePath: "/nix/store/` + self + `/bin/hel"... is not a store path: "/bin/hello" follows the name`},
		{name: "StorePath is a base name", text: replace(storePathLine, "StorePath: "+self+"\n"), wantErr: `line 1: StorePath: "` + self + `" is not a store path: it is not in /nix/store`},
		{name: "absolute URL with a query", text: replace(urlLine, "URL: https://cache.example.org/nar/hello.nar.xz?download=1\n"), want: parsed{storePath: requiredOnly.storePath, url: "https://cache.example.org/nar/hello.nar.xz?download=1"}},

		{name: "NarSize of 2^64-1", text: replace(narSizeLine, "NarSize: 18446744073709551615\n"), want: requiredOnly},
		{name: "NarSize of 2^64", text: replace(narSizeLine, "NarSize: 18446744073709551616\n"), wantErr: `line 4: NarSize: "18446744073709551616" is not a whole number below 2^64`},
		{name: "NarSize with a unit", text: replace(narSizeLine, "NarSize: 273K\n"), wantErr: `line 4: NarSize: "273K" is not a whole number below 2^64`},
		{name: "NarSize with a plus sign", text: replace(narSizeLine, "NarSize: +279592\n"), want: requiredOnly},
		{name: "NarSize with two plus signs", text: replace(narSizeLine, "NarSize: ++279592\n"), wantErr: `line 4: NarSize: "++279592" is not a whole number below 2^64`},
		{name: "negative NarSize", text: replace(narSizeLine, "NarSize: -1\n"), wantErr: `line 4: NarSize: "-1" is not a whole number below 2^64`},
		{name: "FileSize of zero", text: required + "FileSize: 0\n", want: requiredOnly},
		{name: "FileSize is not a number", text: required + "FileSize: large\n", wantErr: `line 5: FileSize: "large" is not a whole number below 2^64`},

		{name: "references, the path itself among them, in the order of their base names", text: required + "References: " + dependency + " " + self + "\n", want: withReferences(self, dependency)},
		{name: "the same reference twice", text: required + "References: " + self + " " + dependency + " " + self + "\n", want: withReferences(self, dependency)},
		{name: "empty References", text: required + "References: \n", want: requiredOnly},
		{name: "several spaces around references", text: required + "References:  " + dependency + "  " + self + " \n", want: withReferences(self, dependency)},
		{name: "tab between references", text: required + "References: " + dependency + "\t" + self + "\n", wantErr: `line 5: References: "` + dependency + `\t` + self[:20] + `"... is not the base name of a store path: the name contains "\t", which is not an ASCII letter, a digit or one of +-._?=`},
		{name: "reference in full", text: required + "References: /nix/store/" + dependency + "\n", wantErr: `line 5: References: "/nix/store/` + dependency + `" is not the base name of a store path: the hash is 43 bytes long, not 32`},
		{name: "second References after one that names a path", text: required + "References: " + dependency + "\nReferences: " + self + "\n", wantErr: "line 6: References: an earlier References line already names a path"},
		{name: "empty References after one that names a path", text: required + "References: " + dependency + "\nReferences: \n", wantErr: "line 6: References: an earlier References line already names a path"},
		{name: "second References after an empty one", text: required + "References: \nReferences: " + dependency + "\n", want: withReferences(dependency)},

		{name: "Deriver", text: required + "Deriver: " + self + ".drv\n", want: requiredOnly},
		{name: "unknown deriver", text: required + "Deriver: unknown-deriver\n", want: requiredOnly},
		{name: "Deriver in full", text: required + "Deriver: /nix/store/" + self + ".drv\n", wantErr: `line 5: Deriver: "/nix/store/` + self + `.drv" is not the base name of a store path: the hash is 43 bytes long, not 32`},

		{name: "two signatures", text: required + "Sig: key-1:YWJj\nSig: key-2:ZGVm\n", want: withSignatures("key-1:YWJj", "key-2:ZGVm")},
		{name: "signatures in the order of their key names, then of their bytes", text: required + "Sig: key-2:AAAA\nSig: key-1:0000\nSig: key-1:AAAA\n", want: withSignatures("key-1:AAAA", "key-1:0000", "key-2:AAAA")},
		{name: "the same signature twice", text: required + "Sig: key-1:YWJj\nSig: key-1:YWJj\n", want: withSignatures("key-1:YWJj")},
		{name: "the same signature written two ways", text: required + "Sig: key-1:YWJj\nSig: key-1:YWJjZ\n", want: withSignatures("key-1:YWJj")},
		{name: "signature with padding", text: required + "Sig: key-1:YWI=\n", want: withSignatures("key-1:YWI=")},
		{name: "signature without its padding", text: required + "Sig: key-1:YWI\n", want: withSignatures("key-1:YWI=")},
		{name: "signature with a character too many", text: required + "Sig: key-1:YWJjZ\n", want: withSignatures("key-1:YWJj")},
		{name: "signature ends at the first padding", text: required + "Sig: key-1:YWI= trailing\n", want: withSignatures("key-1:YWI=")},
		{name: "key name outside ASCII", text: required + "Sig: clé-1:YWJj\n", want: withSignatures("clé-1:YWJj")},
		{name: "Sig without a colon", text: required + "Sig: YWJj\n", wantErr: `line 5: Sig: no ":" separates a key name from a signature`},
		{name: "empty key name", text: required + "Sig: :YWJj\n", wantErr: "line 5: Sig: the key name is empty"},
		{name: "space in the key name", text: required + "Sig: my key:YWJj\n", wantErr: `line 5: Sig: the key name "my key" contains a space or a control character`},
		{name: "DEL in the key name", text: required + "Sig: key\x7f1:YWJj\n", wantErr: `line 5: Sig: the key name "key\x7f1" contains a space or a control character`},
		{name: "empty signature", text: required + "Sig: key-1:\n", wantErr: "line 5: Sig: the signature is empty"},
		{name: "signature of padding alone", text: required + "Sig: key-1:==\n", wantErr: "line 5: Sig: the signature is empty"},
		{name: "signature of one character", text: required + "Sig: key-1:Y\n", wantErr: "line 5: Sig: the signature is empty"},
		{name: "signature in URL-safe Base64", text: required + "Sig: key-1:YW_j\n", wantErr: `line 5: Sig: "_" is not a Base64 character`},
		{name: "second colon in Sig", text: required + "Sig: key-1:YWJj:ZGVm\n", wantErr: `line 5: Sig: ":" is not a Base64 character`},
		{name: "carriage return in the signature", text: required + "Sig: key-1:YWJj\rZGVm\n", wantErr: `line 5: Sig: "\r" is not a Base64 character`},

		{name: "empty Compression", text: required + "Compression: \n", want: requiredOnly},
		{name: "unknown Compression", text: required + "Compression: rot13\n", wantErr: `line 5: Compression: "rot13" is not a compression method that Nix knows`},

		{name: "CA", text: required + caLine, want: requiredOnly},
		{name: "second CA after one that holds an address", text: required + caLine + caLine, wantErr: "line 6: CA: an earlier CA line already holds a content address"},
		{name: "empty CA after one that holds an address", text: required + caLine + "CA: \n", wantErr: "line 6: CA: an earlier CA line already holds a content address"},
		{name: "second CA after an empty one", text: required + "CA: \n" + caLine, want: requiredOnly},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := Parse(nixStore, tt.text)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("error = %v, want none", err)
			case tt.wantErr == "" && !reflect.DeepEqual(describe(info), tt.want):
				t.Errorf("got %+v, want %+v", describe(info), tt.want)
			case tt.wantErr != "" && err == nil:
				t.Errorf("no error, want %q", tt.wantErr)
			case tt.wantErr != "" && err.Error() != tt.wantErr:
				t.Errorf("error = %q, want %q", err, tt.wantErr)
			case tt.wantErr != "" && !reflect.DeepEqual(info, Info{}):
				t.Errorf("got %+v beside the error, want nothing", info)
			}
		})
	}
}

func TestAnErrorHoldsNoMoreThan64BytesOfAValue(t *testing.T) {
	megabyte := strings.Repeat("a", 1<<20)
	for _, line := range []string{
		"StorePath: " + megabyte,
		"StorePath: /nix/store/" + self + "/" + megabyte,
		"Compression: " + megabyte,
		"FileSize: " + megabyte,
		"NarSize: " + megabyte,
		"References: " + megabyte,
		"Deriver: " + megabyte,
		"Sig: " + megabyte + " :YWJj",
	} {
		_, err := Parse(nixStore, required+line+"\n")
		if err == nil || len(err.Error()) > 250 || !strings.Contains(err.Error(), strings.Repeat("a", 60)+`"...`) {
			t.Errorf("%.20s: got the error %.300v, want one of at most 250 bytes with a value that is cut", line, err)
		}
	}
}

func TestParseWithAnotherStoreDirectory(t *testing.T) {
	const otherStore storepath.Dir = "/gnu/store"
	inOtherStore := strings.Replace(required, "/nix/store/", "/gnu/store/", 1)

	info, err := Parse(otherStore, inOtherStore)
	if err != nil || info.StorePath.BaseName() != self {
		t.Errorf("a StorePath in %s: got %q and the error %v", otherStore, info.StorePath.BaseName(), err)
	}
	wantErr := `line 1: StorePath: "/nix/store/` + self + `" is not a store path: it is not in /gnu/store`
	if _, err := Parse(otherStore, required); err == nil || err.Error() != wantErr {
		t.Errorf("a StorePath in /nix/store: error = %v, want %q", err, wantErr)
	}

	// Nix writes the paths of a store at the root with two slashes.
	atTheRoot := strings.Replace(required, "/nix/store/", "//", 1)
	info, err = Parse("/", atTheRoot)
	if err != nil || info.StorePath.BaseName() != self {
		t.Errorf("a StorePath at the root: got %q and the error %v", info.StorePath.BaseName(), err)
	}
}

func TestCompressionMethods(t *testing.T) {
	methods := []string{"none", "br", "bzip2", "compress", "grzip", "gzip", "lrzip", "lz4", "lzip", "lzma", "lzop", "xz", "zstd"}
	for _, method := range methods {
		info, err := Parse(nixStore, required+"Compression: "+method+"\n")
		if err != nil {
			t.Errorf("Compression %q: error = %v, want none", method, err)
		} else if got := describe(info); !reflect.DeepEqual(got, requiredOnly) {
			t.Errorf("Compression %q: got %+v, want %+v", method, got, requiredOnly)
		}
	}
}
