// Package nixhash reads and prints hashes by the rules of Nix's hash.cc:
// https://github.com/NixOS/nix/blob/2.36.1/src/libutil/hash.cc
package nixhash

import (
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/Takishima/nix-ready/internal/untrusted"
)

const (
	nix32Alphabet  = "0123456789abcdfghijklmnpqrsvwxyz"
	base64Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
)

// Nix reads blake3 too, behind an experimental feature that is off by default.
var digestSizes = map[string]int{"md5": 16, "sha1": 20, "sha256": 32, "sha512": 64}

type Hash struct {
	Algorithm string
	Digest    []byte
}

// Parse reads <algorithm>:<digest>, or <algorithm>-<digest in Base64> as in an SRI hash.
func Parse(text string) (Hash, error) {
	algorithm, digest, found := strings.Cut(text, ":")
	if found {
		return ParseDigest(algorithm, digest)
	}
	algorithm, digest, found = strings.Cut(text, "-")
	if !found {
		return Hash{}, fmt.Errorf("the hash %s names no algorithm", untrusted.Quote(text))
	}
	size, err := digestSize(algorithm)
	if err != nil {
		return Hash{}, err
	}
	return withSize(algorithm, size, digest, DecodeBase64)
}

// ParseDigest tells base 16, Nix's base 32 and Base64 apart by the length of the digest.
func ParseDigest(algorithm, digest string) (Hash, error) {
	size, err := digestSize(algorithm)
	if err != nil {
		return Hash{}, err
	}
	switch len(digest) {
	case hex.EncodedLen(size):
		return withSize(algorithm, size, digest, hex.DecodeString)
	case nix32Len(size):
		return withSize(algorithm, size, digest, decodeNix32)
	case (4*size/3 + 3) &^ 3:
		return withSize(algorithm, size, digest, DecodeBase64)
	}
	return Hash{}, notADigest(algorithm, size, digest)
}

func digestSize(algorithm string) (int, error) {
	size, known := digestSizes[algorithm]
	if !known {
		return 0, fmt.Errorf("%s is none of the hash algorithms md5, sha1, sha256 and sha512", untrusted.Quote(algorithm))
	}
	return size, nil
}

func withSize(algorithm string, size int, digest string, decode func(string) ([]byte, error)) (Hash, error) {
	decoded, err := decode(digest)
	if err != nil || len(decoded) != size {
		return Hash{}, notADigest(algorithm, size, digest)
	}
	return Hash{algorithm, decoded}, nil
}

func notADigest(algorithm string, size int, digest string) error {
	return fmt.Errorf("%s is not a %s digest of %d bytes in base 16, Nix's base 32 or Base64", untrusted.Quote(digest), algorithm, size)
}

// Base16 prints the hash as Nix does where it computes a store path from it.
func (h Hash) Base16() string {
	return h.Algorithm + ":" + hex.EncodeToString(h.Digest)
}

// Nix32 prints the hash as Nix does in the text that a signature signs.
func (h Hash) Nix32() string {
	return h.Algorithm + ":" + EncodeNix32(h.Digest)
}

func nix32Len(size int) int {
	return (size*8-1)/5 + 1
}

// EncodeNix32 writes the last byte first, as BaseNix32::encode does in base-nix-32.cc.
func EncodeNix32(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	encoded := make([]byte, 0, nix32Len(len(data)))
	for n := nix32Len(len(data)) - 1; n >= 0; n-- {
		bit := n * 5
		i, j := bit/8, bit%8
		digit := data[i] >> j
		if i+1 < len(data) {
			digit |= data[i+1] << (8 - j)
		}
		encoded = append(encoded, nix32Alphabet[digit&0x1f])
	}
	return string(encoded)
}

// decodeNix32 gives one byte more than the digits fill when the first digit has bits to spare
// that are set, as BaseNix32::decode does.
func decodeNix32(encoded string) ([]byte, error) {
	var decoded []byte
	for n := range len(encoded) {
		digit := strings.IndexByte(nix32Alphabet, encoded[len(encoded)-n-1])
		if digit < 0 {
			return nil, fmt.Errorf("%q is not a character of Nix's base 32", encoded[len(encoded)-n-1])
		}
		bit := n * 5
		i, j := bit/8, bit%8
		overflow := digit >> (8 - j)
		for len(decoded) <= i || overflow != 0 && len(decoded) <= i+1 {
			decoded = append(decoded, 0)
		}
		decoded[i] |= byte(digit << j)
		if overflow != 0 {
			decoded[i+1] |= byte(overflow)
		}
	}
	return decoded, nil
}

// DecodeBase64 follows base64::decode in Nix's base-n.cc: it skips a newline, stops at the
// first "=" and drops the bits that do not fill a byte.
func DecodeBase64(encoded string) ([]byte, error) {
	var decoded []byte
	var buffer, bits uint
	for i := 0; i < len(encoded) && encoded[i] != '='; i++ {
		if encoded[i] == '\n' {
			continue
		}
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
