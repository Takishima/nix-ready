package trust

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Takishima/nix-ready/internal/nixhash"
	"github.com/Takishima/nix-ready/internal/untrusted"
)

// Keys are read when a path first needs a signature, as in Nix: until then a damaged key is no error.
type Keys struct {
	read   func() (keyRing, error)
	needed atomic.Bool
}

type keyRing struct {
	byName map[string]ed25519.PublicKey
	// Nix's daemon may read these secret key files as root, and then trusts their keys.
	unread []string
}

func NewKeys(publicKeys, secretKeyFiles []string, readFile func(string) ([]byte, error)) *Keys {
	return &Keys{read: sync.OnceValues(func() (keyRing, error) { return readKeys(publicKeys, secretKeyFiles, readFile) })}
}

// Read reads the keys now, for keys that are an error also where no path needs one.
func (k *Keys) Read() error {
	_, err := k.read()
	return err
}

// Err gives the error of keys that a path needed. Nix fails at such a path, whatever a cache holds.
func (k *Keys) Err() error {
	if k == nil || !k.needed.Load() {
		return nil
	}
	return k.Read()
}

func (k *Keys) ring() (keyRing, error) {
	if k == nil {
		return keyRing{}, nil
	}
	k.needed.Store(true)
	return k.read()
}

// readKeys follows getDefaultPublicKeys in Nix's keys.cc: the first key of a name counts, and a
// secret key stands for its public half. An error shows no more of a key than its name.
func readKeys(publicKeys, secretKeyFiles []string, readFile func(string) ([]byte, error)) (keyRing, error) {
	keys := keyRing{byName: map[string]ed25519.PublicKey{}}
	for number, text := range publicKeys {
		name, key, err := parseKey(text)
		switch {
		case name == "":
			return keyRing{}, fmt.Errorf("public key %d is not of the form <name>:<key in Base64>", number+1)
		case err != nil:
			return keyRing{}, fmt.Errorf("the public key %s is not in Base64", untrusted.Quote(name))
		case len(key) != ed25519.PublicKeySize:
			return keyRing{}, fmt.Errorf("the public key %s holds %d bytes, not %d", untrusted.Quote(name), len(key), ed25519.PublicKeySize)
		}
		keys.add(name, key)
	}
	for _, file := range secretKeyFiles {
		text, err := readFile(file)
		switch {
		case errors.Is(err, fs.ErrPermission):
			keys.unread = append(keys.unread, file)
			continue
		case err != nil:
			continue
		}
		name, key, err := parseKey(string(text))
		if name == "" || err != nil || len(key) != ed25519.PrivateKeySize {
			return keyRing{}, fmt.Errorf("the secret key file %s does not hold <name>:<%d bytes in Base64>", file, ed25519.PrivateKeySize)
		}
		keys.add(name, key[ed25519.PrivateKeySize-ed25519.PublicKeySize:])
	}
	return keys, nil
}

func (k keyRing) add(name string, key []byte) {
	if _, held := k.byName[name]; !held {
		k.byName[name] = key
	}
}

// parseKey gives no name for a text without a colon, or with nothing before it.
func parseKey(text string) (name string, key []byte, err error) {
	name, encoded, _ := strings.Cut(text, ":")
	if name == text {
		return "", nil, nil
	}
	key, err = nixhash.DecodeBase64(encoded)
	return name, key, err
}
