# nix/tests

NixOS VM tests. `default.nix` turns every other `*.nix` file in this directory into the check `vm-<name>`, so a new test needs no wiring.

| File | What it is |
|---|---|
| `default.nix` | The harness: the wiring, and the settings every node gets |
| `harness/jobs.nix` | The jobs a test builds inside the VM |
| `smoke.nix` | Tests the harness itself. The one to copy |

A test is a [`runNixOSTest`](https://nixos.org/manual/nixpkgs/unstable/#tester-runNixOSTest) module: `name`, `nodes`, `testScript`. It also gets `package`, `jobs` (the path of `harness/jobs.nix`) and `cache` (the URL of a binary cache inside the VM, empty until the test uploads to it).

## Tests run offline

The VM has no network, so nothing a test needs may come from outside it.

- Every node sets [`virtualisation.restrictNetwork`](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/modules/virtualisation/qemu-vm.nix#L704-L714). A build in the Nix sandbox has no network anyway. A run of the test's driver is outside the sandbox, and the setting cuts the VM off there too.
- Every node has an empty list of substituters. The harness sets it with `lib.mkForce`, which [outranks a plain definition](https://nixos.org/manual/nixos/unstable/#sec-option-definitions-setting-priorities) without an error, so a node that needs a substituter sets its own with `lib.mkForce` too.
- A job builds with the [sandbox shell](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/pkgs/by-name/bu/busybox-sandbox-shell/package.nix) alone: `/bin/sh` and its builtins. Anything else, `stdenv` included, is a store path the VM cannot fetch.

## Commands go through the Nix daemon

The test script runs as root, and root [uses the store directly](https://nix.dev/manual/nix/latest/command-ref/new-cli/nix3-help-stores.html#auto). Every node sets `NIX_REMOTE=daemon`, so a command in a test meets the daemon, as a CI job on a build node does.

## Keep Nix's default settings

Users run Nix with its defaults, so a test under other settings shows nothing about them. A node changes a Nix setting only when the test is about that setting. For a `nix` subcommand, pass `--extra-experimental-features nix-command` on the command line and leave `nix.conf` alone.

## A subtest states one promise

- Name each `with subtest("...")` as a sentence that is true when it passes.
- Test the refusal as well as the success. An upload that is only seen to work has not shown that the cache was empty before it.
- An assertion carries the output it judged: `assert status != 0, out`.
- Wait for a unit or a port, never `sleep`.

## A test runs on both systems, with KVM only on x86_64-linux

A VM test [asks its builder for the `kvm` and `nixos-test` features](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/lib/testing/run.nix#L47-L63). No builder in CI has them for aarch64-linux: nixbuild.net [supports KVM for x86_64-linux only](https://docs.nixbuild.net/kvm-builds/), and GitHub's ARM runner [has no `/dev/kvm`](https://github.com/actions/runner-images/issues/14062). So `default.nix` drops both requirements on every other system. The test still builds on a machine of its own system, where QEMU [falls back to running the VM in software](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/lib/qemu-common.nix#L39-L44), which is slower.

## Check before committing

1. On x86_64-linux with `/dev/kvm`: `nix build .#checks.x86_64-linux.vm-<name> -L` passes.
2. On x86_64-linux without it: `nix run .#checks.x86_64-linux.vm-<name>.driver` passes. The driver runs the test outside the Nix sandbox, and QEMU runs the VM in software there too.
3. `nix eval --raw .#checks.aarch64-linux.vm-<name>.drvPath` evaluates.
4. Say in the pull request which of these ran, and for which system the test first runs in CI.
