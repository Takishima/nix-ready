package storepath

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

const (
	hash           = "0123456789abcdfghijklmnpqrsvwxyz"
	nixStore   Dir = "/nix/store"
	otherStore Dir = "/gnu/store"
)

func checkParsed(t *testing.T, got Path, err error, input, wantBaseName, wantErr string) {
	t.Helper()
	switch {
	case wantErr == "" && err != nil:
		t.Errorf("error = %v, want none", err)
	case wantErr == "" && got.BaseName() != wantBaseName:
		t.Errorf("base name = %q, want %q", got.BaseName(), wantBaseName)
	case wantErr != "" && err == nil:
		t.Errorf("no error, want %q", wantErr)
	case wantErr != "" && !(strings.HasPrefix(err.Error(), strconv.Quote(input)) && strings.HasSuffix(err.Error(), ": "+wantErr)):
		t.Errorf("error = %q, want one that quotes the input and ends in %q", err, wantErr)
	}
}

func TestParseBaseName(t *testing.T) {
	tests := []struct {
		name     string
		baseName string
		wantErr  string
	}{
		{name: "every Nix32 character", baseName: hash + "-x"},
		{name: "hash of 31", baseName: hash[:31] + "-x", wantErr: "the hash is 31 bytes long, not 32"},
		{name: "hash of 33", baseName: hash + "0-x", wantErr: "the hash is 33 bytes long, not 32"},
		{name: "name without a hash", baseName: "hello-2.12.1", wantErr: "the hash is 5 bytes long, not 32"},
		{name: "e in the hash", baseName: "e" + hash[1:] + "-x", wantErr: `the hash contains "e", which is not a Nix32 character`},
		{name: "o in the hash", baseName: "o" + hash[1:] + "-x", wantErr: `the hash contains "o", which is not a Nix32 character`},
		{name: "u in the hash", baseName: "u" + hash[1:] + "-x", wantErr: `the hash contains "u", which is not a Nix32 character`},
		{name: "t in the hash", baseName: "t" + hash[1:] + "-x", wantErr: `the hash contains "t", which is not a Nix32 character`},
		{name: "capital in the hash", baseName: "A" + hash[1:] + "-x", wantErr: `the hash contains "A", which is not a Nix32 character`},
		{name: "byte outside UTF-8 in the hash", baseName: "\xff" + hash[1:] + "-x", wantErr: `the hash contains "\xff", which is not a Nix32 character`},
		{name: "hash alone", baseName: hash, wantErr: `no "-" separates a hash from a name`},
		{name: "underscore for the dash", baseName: hash + "_x", wantErr: `no "-" separates a hash from a name`},
		{name: "empty", baseName: "", wantErr: `no "-" separates a hash from a name`},

		{name: "empty name", baseName: hash + "-", wantErr: "the name is empty"},
		{name: "name of 211", baseName: hash + "-" + strings.Repeat("a", 211)},
		{name: "name of 212", baseName: hash + "-" + strings.Repeat("a", 212), wantErr: "the name is 212 bytes long, more than 211"},
		{name: "name with dashes", baseName: hash + "-hello-2.12.1"},
		{name: "name is a dot", baseName: hash + "-.", wantErr: `the name is "."`},
		{name: "name is two dots", baseName: hash + "-..", wantErr: `the name is ".."`},
		{name: "name is three dots", baseName: hash + "-..."},
		{name: "name starts with a dot and a dash", baseName: hash + "-.-x", wantErr: `the name starts with ".-"`},
		{name: "name starts with two dots and a dash", baseName: hash + "-..-x", wantErr: `the name starts with "..-"`},
		{name: "name starts with a dot", baseName: hash + "-.x"},
		{name: "name starts with two dots", baseName: hash + "-..x"},
		{name: "output of a derivation", baseName: hash + "-x.drv^out", wantErr: `the name contains "^", which is not an ASCII letter, a digit or one of +-._?=`},
		{name: "letter outside ASCII", baseName: hash + "-é", wantErr: `the name contains "é", which is not an ASCII letter, a digit or one of +-._?=`},
		{name: "byte outside UTF-8 in the name", baseName: hash + "-x\xff", wantErr: `the name contains "\xff", which is not an ASCII letter, a digit or one of +-._?=`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseBaseName(tt.baseName)
			checkParsed(t, got, err, tt.baseName, tt.baseName, tt.wantErr)
		})
	}
}

func TestNameAlphabet(t *testing.T) {
	const allowed = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+-._?="
	for b := range 256 {
		baseName := hash + "-x" + string([]byte{byte(b)})
		_, err := ParseBaseName(baseName)
		if accepted, want := err == nil, strings.IndexByte(allowed, byte(b)) >= 0; accepted != want {
			t.Errorf("name ending in byte %#x: accepted = %v, want %v", b, accepted, want)
		}
	}
}

func TestParse(t *testing.T) {
	const baseName = hash + "-hello-2.12.1"
	tests := []struct {
		name    string
		path    string
		wantErr string
	}{
		{name: "store path", path: "/nix/store/" + baseName},
		{name: "another store directory", path: "/gnu/store/" + baseName, wantErr: "it is not in /nix/store"},
		{name: "directory that starts like the store", path: "/nix/store2/" + baseName, wantErr: "it is not in /nix/store"},
		{name: "base name alone", path: baseName, wantErr: "it is not in /nix/store"},
		{name: "store directory", path: "/nix/store", wantErr: "it is not in /nix/store"},
		{name: "empty", path: "", wantErr: "it is not in /nix/store"},
		{name: "broken base name", path: "/nix/store/" + hash, wantErr: `no "-" separates a hash from a name`},
		{name: "trailing slash", path: "/nix/store/" + baseName + "/", wantErr: `"/" follows the name`},
		{name: "path below a store path", path: "/nix/store/" + baseName + "/bin/hello", wantErr: `"/bin/hello" follows the name`},
		{name: "a megabyte below a store path", path: "/nix/store/" + baseName + "/" + strings.Repeat("a", 1<<20), wantErr: `"/` + strings.Repeat("a", 63) + `"... follows the name`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := nixStore.Parse(tt.path)
			checkParsed(t, got, err, tt.path, baseName, tt.wantErr)
		})
	}
}

func TestParseWithAnotherStoreDirectory(t *testing.T) {
	const baseName = hash + "-hello-2.12.1"
	tests := []struct {
		name    string
		dir     Dir
		path    string
		wantErr string
	}{
		{name: "store path", dir: otherStore, path: "/gnu/store/" + baseName},
		{name: "path in /nix/store", dir: otherStore, path: "/nix/store/" + baseName, wantErr: "it is not in /gnu/store"},
		{name: "path one directory up", dir: otherStore, path: "/gnu/" + baseName, wantErr: "it is not in /gnu/store"},
		{name: "path one directory down", dir: otherStore, path: "/gnu/store/store/" + baseName, wantErr: `no "-" separates a hash from a name`},
		{name: "store at the root", dir: "/", path: "/" + baseName},
		{name: "path one directory down from the root", dir: "/", path: "/nix/" + baseName, wantErr: `no "-" separates a hash from a name`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.dir.Parse(tt.path)
			checkParsed(t, got, err, tt.path, baseName, tt.wantErr)
		})
	}
}

func TestParseDir(t *testing.T) {
	for _, dir := range []string{"/nix/store", "/gnu/store", "/"} {
		t.Run(dir, func(t *testing.T) {
			if got, err := ParseDir(dir); err != nil || got != Dir(dir) {
				t.Errorf("ParseDir(%q) = %q, %v", dir, got, err)
			}
		})
	}
	for _, dir := range []string{"", "nix/store", "/nix/store/", "/nix//store", "/nix/./store", "/nix/../store", "//"} {
		t.Run("refuses "+dir, func(t *testing.T) {
			if got, err := ParseDir(dir); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", dir)) {
				t.Errorf("ParseDir(%q) = %q, %v, want an error that names it", dir, got, err)
			}
		})
	}
}

func TestPathParts(t *testing.T) {
	path, err := nixStore.Parse("/nix/store/" + hash + "-hello-2.12.1")
	if err != nil {
		t.Fatal(err)
	}
	got := []string{path.Hash(), path.Name(), path.BaseName(), nixStore.Join(path), otherStore.Join(path), Dir("/").Join(path)}
	want := []string{hash, "hello-2.12.1", hash + "-hello-2.12.1", "/nix/store/" + hash + "-hello-2.12.1", "/gnu/store/" + hash + "-hello-2.12.1", "/" + hash + "-hello-2.12.1"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("part %d = %q, want %q", i, got[i], want[i])
		}
	}

	fromBaseName, err := ParseBaseName(hash + "-hello-2.12.1")
	if err != nil {
		t.Fatal(err)
	}
	if fromBaseName != path {
		t.Errorf("ParseBaseName gave %v, Parse gave %v", fromBaseName, path)
	}
}
