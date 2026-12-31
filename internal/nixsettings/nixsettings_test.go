package nixsettings

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

const (
	storeDirCommand = "nix-instantiate --eval --json --expr builtins.storeDir"
	configCommand   = "nix --extra-experimental-features nix-command config show --json"
	// One setting in full as Nix 2.35.4 prints it, then the two that Read takes.
	shown = `{
  "allow-dirty": {
    "aliases": [],
    "defaultValue": true,
    "description": "Whether to allow dirty Git/Mercurial trees.",
    "documentDefault": true,
    "experimentalFeature": null,
    "value": true
  },
  "netrc-file": {"aliases": [], "defaultValue": "/etc/nix/netrc", "value": "/etc/nix/netrc"},
  "substituters": {"aliases": ["binary-caches"], "value": ["https://a.example/", "file:///cache"]}
}`
)

type key struct{}

// standIn answers as the programs of Nix would, from a table of command lines.
func standIn(outputs map[string]string) RunNix {
	return func(ctx context.Context, program string, arguments ...string) ([]byte, error) {
		if ctx.Value(key{}) == nil {
			return nil, errors.New("the context was not handed on")
		}
		commandLine := strings.Join(append([]string{program}, arguments...), " ")
		output, known := outputs[commandLine]
		if !known {
			return nil, errors.New("exit status 1: " + commandLine)
		}
		return []byte(output), nil
	}
}

func read(outputs map[string]string) (Settings, error) {
	return Read(context.WithValue(context.Background(), key{}, true), standIn(outputs))
}

func TestRead(t *testing.T) {
	settings, err := read(map[string]string{storeDirCommand: `"/gnu/store"` + "\n", configCommand: shown})
	if err != nil {
		t.Fatal(err)
	}
	if settings.StoreDir != "/gnu/store" {
		t.Errorf("StoreDir = %q, want /gnu/store", settings.StoreDir)
	}
	if want := []string{"https://a.example/", "file:///cache"}; !slices.Equal(settings.Substituters, want) {
		t.Errorf("Substituters = %q, want %q", settings.Substituters, want)
	}
	if settings.NetrcFile != "/etc/nix/netrc" {
		t.Errorf("NetrcFile = %q, want /etc/nix/netrc", settings.NetrcFile)
	}
}

func TestReadTakesAnEmptyListOfSubstituters(t *testing.T) {
	settings, err := read(map[string]string{
		storeDirCommand: `"/nix/store"`,
		configCommand:   `{"netrc-file": {"value": ""}, "substituters": {"value": []}}`,
	})
	if err != nil || len(settings.Substituters) != 0 {
		t.Errorf("Read() = %+v, %v, want no substituter and no error", settings, err)
	}
}

func TestReadFails(t *testing.T) {
	const twoSettings = `{"netrc-file": {"value": "/n"}, "substituters": {"value": []}}`
	tests := []struct {
		name, storeDir, config, wantInError string
	}{
		{"nix-instantiate fails", "", twoSettings, "nix-instantiate: exit status 1"},
		{"nix fails", `"/nix/store"`, "", "nix: exit status 1"},
		{"the store directory is no string", `["/nix/store"]`, twoSettings, "nix-instantiate: json:"},
		{"the store directory is not clean", `"/nix/store/"`, twoSettings, `nix-instantiate: "/nix/store/" is not a store directory`},
		{"the store directory is relative", `"nix/store"`, twoSettings, `nix-instantiate: "nix/store" is not a store directory`},
		{"the settings are no object", `"/nix/store"`, `[]`, "nix: json:"},
		{"the settings are cut off", `"/nix/store"`, `{"netrc-file": {"value": "/n"}, "subst`, "nix: unexpected end of JSON input"},
		{"no substituters", `"/nix/store"`, `{"netrc-file": {"value": "/n"}}`, "nix config show: it lists no setting substituters"},
		{"no netrc-file", `"/nix/store"`, `{"substituters": {"value": []}}`, "nix config show: it lists no setting netrc-file"},
		{"substituters without a value", `"/nix/store"`, `{"netrc-file": {"value": "/n"}, "substituters": {}}`, "nix config show: the setting substituters:"},
		{"substituters as one string", `"/nix/store"`, `{"netrc-file": {"value": "/n"}, "substituters": {"value": "a b"}}`, "nix config show: the setting substituters: json:"},
		{"netrc-file as a list", `"/nix/store"`, `{"netrc-file": {"value": []}, "substituters": {"value": []}}`, "nix config show: the setting netrc-file: json:"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			outputs := map[string]string{}
			if test.storeDir != "" {
				outputs[storeDirCommand] = test.storeDir
			}
			if test.config != "" {
				outputs[configCommand] = test.config
			}
			settings, err := read(outputs)
			if err == nil || !strings.Contains(err.Error(), test.wantInError) {
				t.Errorf("Read() = %+v, %v, want an error with %q", settings, err, test.wantInError)
			}
		})
	}
}
