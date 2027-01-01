package trust

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/Takishima/nix-ready/internal/narinfo"
	"github.com/Takishima/nix-ready/internal/nixhash"
	"github.com/Takishima/nix-ready/internal/storepath"
)

const compressedHashSize = 20

// contentAddressed gives the base name that the content address of a narinfo stands for, as
// makeFixedOutputPathFromCA does in Nix's store-dir-config.cc. Its errors are Nix's own.
func contentAddressed(storeDir storepath.Dir, info narinfo.Info) (string, error) {
	var others []string
	referencesItself := false
	for _, reference := range info.References {
		if reference == info.StorePath {
			referencesItself = true
		} else {
			others = append(others, printed(storeDir, reference))
		}
	}
	address, name := info.CA, info.StorePath.Name()
	ofArchive := address.Method == narinfo.NixArchive
	switch {
	case address.Method == narinfo.Text && referencesItself:
		return "", errors.New("the content address is of a text, and the path references itself")
	case address.Method == narinfo.Text && address.Hash.Algorithm != "sha256":
		return "", fmt.Errorf("the content address is of a text, and its hash is %s, not sha256", address.Hash.Algorithm)
	case address.Method == narinfo.Text:
		return makeBaseName(storeDir, kind("text", others, false), address.Hash.Base16(), name), nil
	case ofArchive && address.Hash.Algorithm == "sha256":
		return makeBaseName(storeDir, kind("source", others, referencesItself), address.Hash.Base16(), name), nil
	case referencesItself || len(others) > 0:
		return "", errors.New("the content address is of a kind that allows no reference, and the path has one")
	}
	method := ""
	if ofArchive {
		method = "r:"
	}
	inner := sha256.Sum256([]byte("fixed:out:" + method + address.Hash.Base16() + ":"))
	return makeBaseName(storeDir, "output:out", "sha256:"+hex.EncodeToString(inner[:]), name), nil
}

func kind(kind string, others []string, referencesItself bool) string {
	parts := append([]string{kind}, others...)
	if referencesItself {
		parts = append(parts, "self")
	}
	return strings.Join(parts, ":")
}

// makeBaseName follows makeStorePath and compressHash: the hash of a path is a SHA-256 folded to 20 bytes.
func makeBaseName(storeDir storepath.Dir, kind, hash, name string) string {
	whole := sha256.Sum256([]byte(kind + ":" + hash + ":" + string(storeDir) + ":" + name))
	var folded [compressedHashSize]byte
	for i, b := range whole {
		folded[i%compressedHashSize] ^= b
	}
	return nixhash.EncodeNix32(folded[:]) + "-" + name
}
