# nix

Nix code for `nix-ready`, except `flake.nix`, which stays at the repository root and imports from here.

| File | What it is |
|---|---|
| `package.nix` | The package, built with `buildGoModule` |
| `tests/` | The NixOS VM tests and their harness. Has its own `AGENTS.md` |

## List every file the package is built from

`package.nix` names the files that make up the package's source. A new file or directory that the Go build needs is added to that list, or the build does not see it. Nothing else goes on it: a change to a file that is not listed does not rebuild the package.

## Keep one source of truth

- The version is written once, in `package.nix`. The build passes it to the program and checks that the program reports it.
- The systems are listed once, in `flake.nix`.
- Where two places need a value, one derives it from the other, as `finalAttrs.version` does. A copy drifts.

## Keep builds pinned

- Add no flake input where nixpkgs has the package. Each input is one more thing to update and to trust. The nix-fast-build input is the exception: [the tests run upstream's own commits](tests/AGENTS.md#a-nix-fast-build-test-records-what-upstream-does-today), and nixpkgs has its releases only.
- Take tools from this flake's lock, never from a bare `nixpkgs#<pkg>`. That resolves through the machine's [registry](https://nix.dev/manual/nix/latest/command-ref/new-cli/nix3-registry.html), so the version depends on the machine.
- [`vendorHash`](https://nixos.org/manual/nixpkgs/stable/#var-go-vendorHash) pins the modules that `go.mod` and `go.sum` name, so it moves with them. After a change to either file, `nix run --inputs-from . nixpkgs#nix-update -- --flake --version=skip default` [rewrites it](https://github.com/Mic92/nix-update#readme), as the weekly workflow `update-go-modules` does.

## Reuse before you write

Check nixpkgs `lib` and its builders first.

| Instead of | Use |
|---|---|
| `"${pkg}/bin/foo"` or a lookup in `PATH` | `lib.getExe pkg` |
| `writeScript` or `runCommand` for a script | [`writeShellApplication`](https://nixos.org/manual/nixpkgs/stable/#trivial-builder-writeShellApplication), which runs shellcheck |
| `import` with arguments passed by hand | `callPackage`, or [`callPackages`](https://nixos.org/manual/nixpkgs/unstable/#function-library-lib.customisation.callPackagesWith) for a file that returns a set of derivations |
| `rec { }` | `finalAttrs`, so the value can still be overridden |

## Fail loudly

A check fails when what it covers breaks. Do not hide a missing file or an unexpected input with `|| true` or a silent filter.
