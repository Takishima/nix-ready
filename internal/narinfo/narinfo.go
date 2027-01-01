// Package narinfo parses .narinfo files by the rules of Nix's nar-info.cc:
// https://github.com/NixOS/nix/blob/f9d3391f588f2b77a7b57d692d082b464d60cf91/src/libstore/nar-info.cc
package narinfo

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/Takishima/nix-ready/internal/storepath"
	"github.com/Takishima/nix-ready/internal/untrusted"
)

type Info struct {
	StorePath storepath.Path
	// URL is the address of the NAR file as written: relative to the cache, or absolute.
	URL        string
	References []storepath.Path
	Signatures []Signature
}

type Signature struct {
	KeyName string
	Bytes   []byte
}

const base64Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

// The names in compression-algo.hh, at that commit.
var compressionMethods = []string{
	"none", "br", "bzip2", "compress", "grzip", "gzip", "lrzip", "lz4", "lzip", "lzma", "lzop", "xz", "zstd",
}

// Parse accepts and refuses what Nix does, with one exception: it does not read
// the hashes in NarHash, FileHash and CA, so a malformed one passes.
func Parse(storeDir storepath.Dir, text string) (Info, error) {
	var (
		info                                           Info
		haveStorePath, haveNarHash, haveContentAddress bool
		narSize                                        uint64
	)
	line := 1
	for rest := text; rest != ""; {
		name, afterColon, found := strings.Cut(rest, ":")
		if !found {
			return Info{}, fmt.Errorf(`line %d: no ":" ends the field name`, line)
		}
		// Nix skips the byte after the colon without looking at it.
		value, next, found := strings.Cut(afterColon[min(1, len(afterColon)):], "\n")
		if !found {
			return Info{}, fmt.Errorf("line %d: no newline ends the value", line)
		}

		var err error
		switch name {
		case "StorePath":
			// Nix cleans the path before it looks at it.
			info.StorePath, err = storeDir.Parse(path.Clean(value))
			haveStorePath = true
		case "URL":
			info.URL = value
		case "Compression":
			if value != "" && !slices.Contains(compressionMethods, value) {
				err = fmt.Errorf("%s is not a compression method that Nix knows", untrusted.Quote(value))
			}
		case "FileSize":
			_, err = parseSize(value)
		case "NarHash":
			haveNarHash = true
		case "NarSize":
			narSize, err = parseSize(value)
		case "References":
			if len(info.References) > 0 {
				err = errors.New("an earlier References line already names a path")
			} else {
				info.References, err = parseReferences(value)
			}
		case "Deriver":
			if value != "unknown-deriver" {
				_, err = storepath.ParseBaseName(value)
			}
		case "Sig":
			var signature Signature
			signature, err = parseSignature(value)
			info.Signatures = append(info.Signatures, signature)
		case "CA":
			if haveContentAddress {
				err = errors.New("an earlier CA line already holds a content address")
			}
			haveContentAddress = value != ""
		}
		if err != nil {
			return Info{}, fmt.Errorf("line %d: %s: %w", line, name, withShortQuote(err))
		}

		line += strings.Count(rest[:len(rest)-len(next)], "\n")
		rest = next
	}

	switch {
	case !haveStorePath:
		return Info{}, errors.New("StorePath is missing")
	case !haveNarHash:
		return Info{}, errors.New("NarHash is missing")
	case info.URL == "":
		return Info{}, errors.New("URL is missing or empty")
	case narSize == 0:
		return Info{}, errors.New("NarSize is missing or zero")
	}
	// Nix holds the signatures as a set, by key name and then by bytes.
	slices.SortFunc(info.Signatures, compareSignatures)
	info.Signatures = slices.CompactFunc(info.Signatures, func(a, b Signature) bool {
		return compareSignatures(a, b) == 0
	})
	return info, nil
}

func withShortQuote(err error) error {
	var refused *storepath.ParseError
	if errors.As(err, &refused) {
		return fmt.Errorf("%s %s", untrusted.Quote(refused.Text), refused.Problem)
	}
	return err
}

// Nix reads a size with boost::lexical_cast, which takes one leading "+".
func parseSize(value string) (uint64, error) {
	size, err := strconv.ParseUint(strings.TrimPrefix(value, "+"), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s is not a whole number below 2^64", untrusted.Quote(value))
	}
	return size, nil
}

func parseReferences(value string) ([]storepath.Path, error) {
	var references []storepath.Path
	for baseName := range strings.SplitSeq(value, " ") {
		if baseName == "" {
			continue
		}
		reference, err := storepath.ParseBaseName(baseName)
		if err != nil {
			return nil, err
		}
		references = append(references, reference)
	}
	// Nix holds the references as a set, in the order of their base names.
	slices.SortFunc(references, func(a, b storepath.Path) int {
		return strings.Compare(a.BaseName(), b.BaseName())
	})
	return slices.Compact(references), nil
}

// parseSignature follows named_signature::parse in named-key.cc, at that commit.
func parseSignature(value string) (Signature, error) {
	keyName, encoded, found := strings.Cut(value, ":")
	switch {
	case !found:
		return Signature{}, errors.New(`no ":" separates a key name from a signature`)
	case keyName == "":
		return Signature{}, errors.New("the key name is empty")
	case strings.ContainsFunc(keyName, isSpaceOrControl):
		return Signature{}, fmt.Errorf("the key name %s contains a space or a control character", untrusted.Quote(keyName))
	}
	decoded, err := decodeBase64(encoded)
	switch {
	case err != nil:
		return Signature{}, err
	case len(decoded) == 0:
		return Signature{}, errors.New("the signature is empty")
	}
	return Signature{keyName, decoded}, nil
}

// decodeBase64 follows base64::decode in base-n.cc, at that commit: it stops at
// the first "=" and drops the bits that do not fill a byte.
func decodeBase64(encoded string) ([]byte, error) {
	var decoded []byte
	var buffer, bits uint
	for i := 0; i < len(encoded) && encoded[i] != '='; i++ {
		digit := strings.IndexByte(base64Alphabet, encoded[i])
		if digit < 0 {
			return nil, fmt.Errorf("%q is not a Base64 character", encoded[i:i+1])
		}
		buffer = buffer<<6 | uint(digit)
		bits += 6
		if bits >= 8 {
			bits -= 8
			decoded = append(decoded, byte(buffer>>bits))
		}
	}
	return decoded, nil
}

func compareSignatures(a, b Signature) int {
	return cmp.Or(strings.Compare(a.KeyName, b.KeyName), bytes.Compare(a.Bytes, b.Bytes))
}

func isSpaceOrControl(r rune) bool {
	return r <= ' ' || r == 0x7f
}
