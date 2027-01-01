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
	// One setting in full as Nix 2.35.4 prints it, then the ones that Read takes.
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
  "require-sigs": {"aliases": [], "defaultValue": true, "value": true},
  "secret-key-files": {"aliases": [], "defaultValue": [], "value": ["/etc/nix/key.sec"]},
  "substituters": {"aliases": ["binary-caches"], "value": ["https://a.example/", "file:///cache"]},
  "trusted-public-keys": {"aliases": ["binary-cache-public-keys"], "value": ["a.example-1:YWJj", "b.example-1:ZGVm"]}
}`
	fewest = `{"netrc-file": {"value": "/n"}, "require-sigs": {"value": false}, "secret-key-files": {"value": []},
		"substituters": {"value": []}, "trusted-public-keys": {"value": []}}`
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
	if !settings.RequireSigs {
		t.Error("RequireSigs = false, want true")
	}
	if want := []string{"a.example-1:YWJj", "b.example-1:ZGVm"}; !slices.Equal(settings.TrustedPublicKeys, want) {
		t.Errorf("TrustedPublicKeys = %q, want %q", settings.TrustedPublicKeys, want)
	}
	if want := []string{"/etc/nix/key.sec"}; !slices.Equal(settings.SecretKeyFiles, want) {
		t.Errorf("SecretKeyFiles = %q, want %q", settings.SecretKeyFiles, want)
	}
}

func TestReadTakesEmptyListsAndSignaturesSwitchedOff(t *testing.T) {
	settings, err := read(map[string]string{storeDirCommand: `"/nix/store"`, configCommand: fewest})
	if err != nil || len(settings.Substituters) != 0 || len(settings.TrustedPublicKeys) != 0 || settings.RequireSigs {
		t.Errorf("Read() = %+v, %v, want no substituter, no key, no signature required and no error", settings, err)
	}
}

func TestReadFails(t *testing.T) {
	with := func(setting, value string) string {
		return strings.Replace(fewest, `"`+setting+`": {"value": `, `"`+setting+`": {"value": `+value+`, "defaultValue": `, 1)
	}
	without := func(setting string) string {
		return strings.Replace(fewest, `"`+setting+`"`, `"another-setting"`, 1)
	}
	tests := []struct {
		name, storeDir, config, wantInError string
	}{
		{"nix-instantiate fails", "", fewest, "nix-instantiate: exit status 1"},
		{"nix fails", `"/nix/store"`, "", "nix: exit status 1"},
		{"the store directory is no string", `["/nix/store"]`, fewest, "nix-instantiate: json:"},
		{"the store directory is not clean", `"/nix/store/"`, fewest, `nix-instantiate: "/nix/store/" is not a store directory`},
		{"the store directory is relative", `"nix/store"`, fewest, `nix-instantiate: "nix/store" is not a store directory`},
		{"the settings are no object", `"/nix/store"`, `[]`, "nix: json:"},
		{"the settings are cut off", `"/nix/store"`, `{"netrc-file": {"value": "/n"}, "subst`, "nix: unexpected end of JSON input"},
		{"no substituters", `"/nix/store"`, without("substituters"), "nix config show: it lists no setting substituters"},
		{"no netrc-file", `"/nix/store"`, without("netrc-file"), "nix config show: it lists no setting netrc-file"},
		{"no require-sigs", `"/nix/store"`, without("require-sigs"), "nix config show: it lists no setting require-sigs"},
		{"no trusted-public-keys", `"/nix/store"`, without("trusted-public-keys"), "nix config show: it lists no setting trusted-public-keys"},
		{"no secret-key-files", `"/nix/store"`, without("secret-key-files"), "nix config show: it lists no setting secret-key-files"},
		{"substituters without a value", `"/nix/store"`, strings.Replace(fewest, `"substituters": {"value": []}`, `"substituters": {}`, 1), "nix config show: the setting substituters:"},
		{"substituters as one string", `"/nix/store"`, with("substituters", `"a b"`), "nix config show: the setting substituters: json:"},
		{"netrc-file as a list", `"/nix/store"`, with("netrc-file", `[]`), "nix config show: the setting netrc-file: json:"},
		{"require-sigs as a string", `"/nix/store"`, with("require-sigs", `"true"`), "nix config show: the setting require-sigs: json:"},
		{"trusted-public-keys as one string", `"/nix/store"`, with("trusted-public-keys", `"a:b"`), "nix config show: the setting trusted-public-keys: json:"},
		{"secret-key-files as one string", `"/nix/store"`, with("secret-key-files", `"/key"`), "nix config show: the setting secret-key-files: json:"},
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
