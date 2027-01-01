// Package trusttest signs narinfos as a cache would, for the tests of other packages.
package trusttest

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"testing"

	"github.com/Takishima/nix-ready/internal/narinfo"
	"github.com/Takishima/nix-ready/internal/storepath"
	"github.com/Takishima/nix-ready/internal/trust"
)

const keyName = "test-1"

var key = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize))

// PublicKey is the key that Sign signs with, as Nix's trusted-public-keys would list it.
var PublicKey = keyName + ":" + base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))

// Sign appends the Sig line that Nix would write for the narinfo with the secret half of PublicKey.
func Sign(t testing.TB, storeDir storepath.Dir, text string) string {
	t.Helper()
	info, err := narinfo.Parse(storeDir, text)
	if err != nil {
		t.Fatal(err)
	}
	signature := ed25519.Sign(key, []byte(trust.Fingerprint(storeDir, info)))
	return text + "Sig: " + keyName + ":" + base64.StdEncoding.EncodeToString(signature) + "\n"
}
