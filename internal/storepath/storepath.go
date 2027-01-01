// Package storepath parses store paths by the rules of Nix's path.cc:
// https://github.com/NixOS/nix/blob/4c5b3e8b459e8eda95d41a876f9890a6a8ec405a/src/libstore/path.cc
package storepath

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Takishima/nix-ready/internal/untrusted"
)

const (
	hashLen       = 32
	nix32Alphabet = "0123456789abcdfghijklmnpqrsvwxyz"
	maxNameLen    = 211
	nameAlphabet  = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+-._?="
)

// Dir is a store directory as Nix holds it: an absolute, clean path.
type Dir string

type Path struct {
	baseName string
}

// ParseError quotes Text whole, however long it is.
type ParseError struct{ Text, Problem string }

func (e *ParseError) Error() string {
	return strconv.Quote(e.Text) + " " + e.Problem
}

// ParseDir takes the directory in the form that Nix prints it in, and cleans nothing.
func ParseDir(dir string) (Dir, error) {
	if !path.IsAbs(dir) || path.Clean(dir) != dir {
		return "", fmt.Errorf("%q is not a store directory: it is not an absolute path in its shortest form", dir)
	}
	return Dir(dir), nil
}

// Parse takes a path in full, <dir>/<hash>-<name>, and nothing below it.
func (d Dir) Parse(path string) (Path, error) {
	inStore, found := strings.CutPrefix(path, d.withSlash())
	if !found {
		return Path{}, &ParseError{path, fmt.Sprintf("is not a store path: it is not in %s", d)}
	}
	baseName, below, isBelow := strings.Cut(inStore, "/")
	if err := checkBaseName(baseName); err != nil {
		return Path{}, &ParseError{path, "is not a store path: " + err.Error()}
	}
	if isBelow {
		return Path{}, &ParseError{path, "is not a store path: " + untrusted.Quote("/"+below) + " follows the name"}
	}
	return Path{baseName}, nil
}

func (d Dir) Join(p Path) string {
	return d.withSlash() + p.baseName
}

// Of all clean directories, only the root ends in a slash already.
func (d Dir) withSlash() string {
	return strings.TrimSuffix(string(d), "/") + "/"
}

func ParseBaseName(baseName string) (Path, error) {
	if err := checkBaseName(baseName); err != nil {
		return Path{}, &ParseError{baseName, "is not the base name of a store path: " + err.Error()}
	}
	return Path{baseName}, nil
}

func (p Path) Hash() string {
	hash, _, _ := strings.Cut(p.baseName, "-")
	return hash
}

func (p Path) Name() string {
	_, name, _ := strings.Cut(p.baseName, "-")
	return name
}

func (p Path) BaseName() string {
	return p.baseName
}

// Clone gives the path memory of its own, apart from the text it was parsed from.
func (p Path) Clone() Path {
	return Path{strings.Clone(p.baseName)}
}

func checkBaseName(baseName string) error {
	hash, name, found := strings.Cut(baseName, "-")
	if !found {
		return errors.New(`no "-" separates a hash from a name`)
	}
	if len(hash) != hashLen {
		return fmt.Errorf("the hash is %d bytes long, not %d", len(hash), hashLen)
	}
	if c := firstOutside(hash, nix32Alphabet); c != "" {
		return fmt.Errorf("the hash contains %q, which is not a Nix32 character", c)
	}
	return checkName(name)
}

func checkName(name string) error {
	switch {
	case name == "":
		return errors.New("the name is empty")
	case len(name) > maxNameLen:
		return fmt.Errorf("the name is %d bytes long, more than %d", len(name), maxNameLen)
	case name == "." || name == "..":
		return fmt.Errorf("the name is %q", name)
	case strings.HasPrefix(name, ".-"):
		return errors.New(`the name starts with ".-"`)
	case strings.HasPrefix(name, "..-"):
		return errors.New(`the name starts with "..-"`)
	}
	if c := firstOutside(name, nameAlphabet); c != "" {
		return fmt.Errorf("the name contains %q, which is not an ASCII letter, a digit or one of +-._?=", c)
	}
	return nil
}

// The result is a string so that a byte outside UTF-8 stays itself.
func firstOutside(s, alphabet string) string {
	rest := strings.TrimLeft(s, alphabet)
	_, size := utf8.DecodeRuneInString(rest)
	return rest[:size]
}
