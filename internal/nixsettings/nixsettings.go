// Package nixsettings reads what Nix holds for the user who runs it: the store directory, the
// substituters, the netrc file and what decides whether a path needs a signature.
package nixsettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Takishima/nix-ready/internal/storepath"
)

type Settings struct {
	StoreDir     storepath.Dir
	Substituters []string
	NetrcFile    string
	// A path needs a signature by one of the keys, or by the public half of a secret key.
	RequireSigs       bool
	TrustedPublicKeys []string
	SecretKeyFiles    []string
}

type config map[string]struct{ Value json.RawMessage }

// RunNix starts a program of Nix and returns its standard output.
type RunNix func(ctx context.Context, program string, arguments ...string) ([]byte, error)

func Read(ctx context.Context, run RunNix) (Settings, error) {
	var (
		settings Settings
		storeDir string
		err      error
	)
	// The directory is no setting of its own, and this program prints it without nix-command.
	if err = readJSON(ctx, run, &storeDir, "nix-instantiate", "--eval", "--json", "--expr", "builtins.storeDir"); err != nil {
		return Settings{}, err
	}
	if settings.StoreDir, err = storepath.ParseDir(storeDir); err != nil {
		return Settings{}, fmt.Errorf("nix-instantiate: %w", err)
	}

	var shown config
	if err = readJSON(ctx, run, &shown, "nix", "--extra-experimental-features", "nix-command", "config", "show", "--json"); err != nil {
		return Settings{}, err
	}
	err = errors.Join(
		shown.read("substituters", &settings.Substituters),
		shown.read("netrc-file", &settings.NetrcFile),
		shown.read("require-sigs", &settings.RequireSigs),
		shown.read("trusted-public-keys", &settings.TrustedPublicKeys),
		shown.read("secret-key-files", &settings.SecretKeyFiles),
	)
	if err != nil {
		return Settings{}, err
	}
	return settings, nil
}

func (c config) read(name string, into any) error {
	setting, found := c[name]
	if !found {
		return fmt.Errorf("nix config show: it lists no setting %s", name)
	}
	if err := json.Unmarshal(setting.Value, into); err != nil {
		return fmt.Errorf("nix config show: the setting %s: %w", name, err)
	}
	return nil
}

func readJSON(ctx context.Context, run RunNix, into any, program string, arguments ...string) error {
	output, err := run(ctx, program, arguments...)
	if err == nil {
		err = json.Unmarshal(output, into)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", program, err)
	}
	return nil
}
