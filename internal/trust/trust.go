// Package trust decides whether Nix would take a path from a cache, by the rules of its path-info.cc:
// https://github.com/NixOS/nix/blob/2.36.1/src/libstore/path-info.cc
package trust

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Takishima/nix-ready/internal/narinfo"
	"github.com/Takishima/nix-ready/internal/storepath"
	"github.com/Takishima/nix-ready/internal/untrusted"
)

// Policy with no field set takes a path with a content address only.
type Policy struct {
	// AcceptUnsigned is Nix with require-sigs switched off.
	AcceptUnsigned bool
	Keys           *Keys
}

// stopsNix marks an error at which Nix gives up on a path and asks no further cache for it.
type stopsNix struct{ error }

func StopsNix(err error) bool {
	var marked stopsNix
	return errors.As(err, &marked)
}

// unsettled marks an error that says nothing against the narinfo: a later look may end otherwise.
type unsettled struct{ error }

func Unsettled(err error) bool {
	var marked unsettled
	return errors.As(err, &marked)
}

// Accepts says whether Nix would take the path of a narinfo from a cache. A cache is trusted
// when its address says so. An error is a narinfo or a key at which Nix fails, or an unsettled case.
func (p Policy) Accepts(storeDir storepath.Dir, info narinfo.Info, fromTrustedCache bool) (bool, error) {
	trusted, err := p.trusts(storeDir, info, fromTrustedCache)
	if err != nil || !trusted {
		return false, err
	}
	// Nix fetches such a path and then fails: it compares with the sha256 hash of what it got.
	if info.NarHash.Algorithm != "sha256" {
		return false, fmt.Errorf("the NAR hash is a %s hash, and Nix takes a NAR file by its sha256 hash alone", info.NarHash.Algorithm)
	}
	return true, nil
}

func (p Policy) trusts(storeDir storepath.Dir, info narinfo.Info, fromTrustedCache bool) (bool, error) {
	accepted := p.AcceptUnsigned || fromTrustedCache
	var keys keyRing
	if !accepted {
		var err error
		// Nix reads its keys before it looks at the path, so a damaged key stops it at any path.
		if keys, err = p.Keys.ring(); err != nil {
			return false, stopsNix{err}
		}
	}
	if info.CA != nil {
		addressed, err := contentAddressed(storeDir, info)
		switch {
		// Where no path needs a signature, Nix reads the content address of a path with a
		// reference only after the fetch, and then asks the next cache.
		case err != nil && accepted && len(info.References) > 0:
			return false, err
		case err != nil:
			return false, stopsNix{err}
		case addressed == info.StorePath.BaseName():
			return true, nil
		}
	}
	if !accepted {
		var err error
		if accepted, err = keys.signed(storeDir, info); err != nil {
			return false, err
		}
	}
	if !accepted || info.CA == nil {
		return accepted, nil
	}
	// Nix fetches such a path and then fails: with an error, or at an assertion when it has no reference.
	err := errors.New("the content address gives another store path")
	if len(info.References) == 0 {
		return false, stopsNix{err}
	}
	return false, err
}

// signed checks every signature by a known key, as Nix does: one of the wrong length is an
// error even beside a good one.
func (k keyRing) signed(storeDir storepath.Dir, info narinfo.Info) (bool, error) {
	signedText := []byte(Fingerprint(storeDir, info))
	signed := false
	var unknown []string
	for _, signature := range info.Signatures {
		key, known := k.byName[signature.KeyName]
		switch {
		case !known:
			unknown = append(unknown, signature.KeyName)
		case len(signature.Bytes) != ed25519.SignatureSize:
			return false, stopsNix{fmt.Errorf("the signature by the key %s is %d bytes long, not %d",
				untrusted.Quote(signature.KeyName), len(signature.Bytes), ed25519.SignatureSize)}
		case ed25519.Verify(key, signedText, signature.Bytes):
			signed = true
		}
	}
	if !signed && len(unknown) > 0 && len(k.unread) > 0 {
		return false, unsettled{fmt.Errorf("the key %s signed it, and the secret key file %s, which may hold that key, cannot be read",
			untrusted.Quote(unknown[0]), k.unread[0])}
	}
	return signed, nil
}

// Fingerprint is the text that a signature of a path signs.
func Fingerprint(storeDir storepath.Dir, info narinfo.Info) string {
	references := make([]string, len(info.References))
	for i, reference := range info.References {
		references[i] = printed(storeDir, reference)
	}
	return "1;" + printed(storeDir, info.StorePath) + ";" + info.NarHash.Nix32() + ";" +
		strconv.FormatUint(info.NarSize, 10) + ";" + strings.Join(references, ",")
}

// printed writes a path of a store at the root with two slashes, as Nix's printStorePath does.
func printed(storeDir storepath.Dir, path storepath.Path) string {
	return string(storeDir) + "/" + path.BaseName()
}
