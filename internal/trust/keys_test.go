package trust

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func secretKeyFile(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "key.sec")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func ownSecretKey(name string) string {
	return name + ":" + base64.StdEncoding.EncodeToString(ownKey)
}

func TestReadKeysKeepsTheFirstKeyOfAName(t *testing.T) {
	other := strings.Replace(runKey, "run-key-1", "own-1", 1)
	keys, err := readKeys([]string{ownPublicKey("own-1"), other, runKey}, []string{secretKeyFile(t, ownSecretKey("run-key-1"))}, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys.byName) != 2 || !bytes.Equal(keys.byName["own-1"], ownKey.Public().(ed25519.PublicKey)) || bytes.Equal(keys.byName["run-key-1"], keys.byName["own-1"]) {
		t.Errorf("got the keys %v, want the first key of each of two names", keys)
	}
}

func TestReadKeysTakesThePublicHalfOfASecretKey(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.sec")
	// Nix reads no further than the padding.
	for _, content := range []string{ownSecretKey("own-1"), ownSecretKey("own-1") + "\n", ownSecretKey("own-1") + " and more"} {
		keys, err := readKeys(nil, []string{missing, t.TempDir(), secretKeyFile(t, content)}, os.ReadFile)
		if err != nil {
			t.Fatal(err)
		}
		if len(keys.byName) != 1 || !bytes.Equal(keys.byName["own-1"], ownKey.Public().(ed25519.PublicKey)) || len(keys.unread) != 0 {
			t.Errorf("got the keys %v, want the public half of the secret key alone", keys)
		}
	}
}

func TestReadKeysFails(t *testing.T) {
	encoded := strings.TrimPrefix(runKey, "run-key-1:")
	tests := []struct {
		name, key, want string
	}{
		{"no colon", encoded, "public key 2 is not of the form <name>:<key in Base64>"},
		{"no name", ":" + encoded, "public key 2 is not of the form <name>:<key in Base64>"},
		{"nothing", "", "public key 2 is not of the form <name>:<key in Base64>"},
		{"no key", "run-key-1:", `the public key "run-key-1" holds 0 bytes, not 32`},
		{"a key that is too short", "run-key-1:" + encoded[4:], `the public key "run-key-1" holds 29 bytes, not 32`},
		{"a secret key", ownSecretKey("own-1"), `the public key "own-1" holds 64 bytes, not 32`},
		{"a character outside Base64", "run-key-1:!" + encoded, `the public key "run-key-1" is not in Base64`},
		{"a long name", strings.Repeat("k", 1000) + ":", `the public key "` + strings.Repeat("k", 64) + `"... holds 0 bytes, not 32`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			keys, err := readKeys([]string{runKey, test.key}, nil, os.ReadFile)
			if err == nil || err.Error() != test.want {
				t.Errorf("readKeys = %v, %v, want the error %q", keys, err, test.want)
			}
		})
	}
}

// Nix's daemon reads such a file as root, so the signature may be by a key that it trusts.
func TestASecretKeyFileThatMayNotBeReadLeavesASignatureByAnUnknownKeyOpen(t *testing.T) {
	refused := func(file string) ([]byte, error) {
		return nil, &fs.PathError{Op: "open", Path: file, Err: fs.ErrPermission}
	}
	policy := Policy{Keys: NewKeys([]string{ownPublicKey("own-1")}, []string{"/etc/nix/first.sec", "/etc/nix/second.sec"}, refused)}
	byUnknownKey := "Sig: " + strings.Repeat("k", 1000) + ":AAAA\n"

	accepted, err := policy.Accepts(nixStore, parse(t, nixStore, dependentInfo+dependentSig), false)
	want := `the key "run-key-1" signed it, and the secret key file /etc/nix/first.sec, which may hold that key, cannot be read`
	if accepted || err == nil || err.Error() != want || StopsNix(err) || !Unsettled(err) {
		t.Errorf("a signature by an unknown key: Accepts = %t, %v, want the error %q, which is unsettled and does not stop Nix", accepted, err, want)
	}
	_, err = policy.Accepts(nixStore, parse(t, nixStore, dependentInfo+byUnknownKey), false)
	if err == nil || strings.Contains(err.Error(), strings.Repeat("k", 65)) {
		t.Errorf("got the error %v, want one with at most 64 bytes of the key name", err)
	}

	for name, text := range map[string]string{
		"no signature":                     dependentInfo,
		"a bad signature by a known key":   dependentInfo + strings.Replace(dependentSig, "run-key-1", "own-1", 1),
		"a good signature beside the rest": dependentInfo + dependentSig + sign(t, "own-1", dependentInfo),
	} {
		accepted, err := policy.Accepts(nixStore, parse(t, nixStore, text), false)
		if want := name == "a good signature beside the rest"; accepted != want || err != nil {
			t.Errorf("%s: Accepts = %t, %v, want %t and no error", name, accepted, err, want)
		}
	}
}

func TestADamagedSecretKeyFileIsAnErrorThatShowsNoneOfIt(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString(ownKey)
	for _, content := range []string{
		secret,
		":" + secret,
		"own-1:" + secret[:40],
		"own-1:" + secret[:20] + " " + secret[20:],
		ownPublicKey("own-1"),
		"",
	} {
		file := secretKeyFile(t, content)
		want := "the secret key file " + file + " does not hold <name>:<64 bytes in Base64>"
		keys, err := readKeys(nil, []string{file}, os.ReadFile)
		if err == nil || err.Error() != want {
			t.Errorf("%q: readKeys = %v, %v, want the error %q", content, keys, err, want)
		}
	}
}

func TestADamagedKeyIsAnErrorFromTheFirstPathThatNeedsASignature(t *testing.T) {
	file := secretKeyFile(t, "damaged")
	unsigned := parse(t, nixStore, dependentInfo)
	addressed := parse(t, nixStore, info(textLeaf, "CA: text:sha256:02s4b20l4ii8l4hjc5y998p9y5b0kzbq1dkdvsk4jgj38cgid4cz\n"))
	tests := []struct {
		name                       string
		publicKeys, secretKeyFiles []string
		want                       string
	}{
		{"a public key", []string{runKey, "damaged"}, nil, "public key 2 is not of the form <name>:<key in Base64>"},
		{"a secret key file", nil, []string{file}, "the secret key file " + file + " does not hold <name>:<64 bytes in Base64>"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			keys := NewKeys(test.publicKeys, test.secretKeyFiles, os.ReadFile)
			if accepted, err := (Policy{Keys: keys}).Accepts(nixStore, unsigned, true); !accepted || err != nil {
				t.Errorf("from a trusted cache: Accepts = %t, %v, want true", accepted, err)
			}
			if accepted, err := (Policy{AcceptUnsigned: true, Keys: keys}).Accepts(nixStore, unsigned, false); !accepted || err != nil {
				t.Errorf("where no signature is required: Accepts = %t, %v, want true", accepted, err)
			}
			if err := keys.Err(); err != nil {
				t.Errorf("Err() = %v before a path needed a signature, want none", err)
			}
			// Nix reads its keys before it sees that the path is content-addressed.
			accepted, err := Policy{Keys: keys}.Accepts(nixStore, addressed, false)
			if accepted || err == nil || !StopsNix(err) || keys.Err() == nil || keys.Err().Error() != test.want {
				t.Errorf("Accepts = %t, %v and Err() = %v, want an error that stops Nix and the error %q", accepted, err, keys.Err(), test.want)
			}
			if err := keys.Read(); err == nil || err.Error() != test.want {
				t.Errorf("Read() = %v, want the error %q", err, test.want)
			}
		})
	}
	if err := (*Keys)(nil).Err(); err != nil {
		t.Errorf("Err() of no keys = %v, want none", err)
	}
}
