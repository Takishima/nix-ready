# nix/tests

NixOS VM tests. `default.nix` turns every other `*.nix` file in this directory into the check `vm-<name>`, so a new test needs no wiring.

| File | What it is |
|---|---|
| `default.nix` | The harness: the wiring, and the settings every node gets |
| `harness/jobs.nix` | The jobs a test builds inside the VM |
| `smoke.nix` | Tests the harness itself. The one to copy |
| `nix-fast-build-*.nix` | What nix-fast-build does today, one behaviour per file |

A test is a [`runNixOSTest`](https://nixos.org/manual/nixpkgs/unstable/#tester-runNixOSTest) module: `name`, `nodes`, `testScript`. It also gets `package`, `jobs` (the path of `harness/jobs.nix`), `cache` (the URL of a binary cache inside the VM, empty until the test uploads to it) and two builds of nix-fast-build, `nix-fast-build-upstream` and `nix-fast-build-fixed`.

## Tests run offline

The VM has no network, so nothing a test needs may come from outside it.

- Every node sets [`virtualisation.restrictNetwork`](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/modules/virtualisation/qemu-vm.nix#L704-L714). A build in the Nix sandbox has no network anyway. A run of the test's driver is outside the sandbox, and the setting cuts the VM off there too.
- Every node has an empty list of substituters. The harness sets it with `lib.mkForce`, which [outranks a plain definition](https://nixos.org/manual/nixos/unstable/#sec-option-definitions-setting-priorities) without an error, so a node that needs a substituter sets its own with `lib.mkForce` too.
- A job builds with the [sandbox shell](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/pkgs/by-name/bu/busybox-sandbox-shell/package.nix) alone: `/bin/sh` and its builtins. Anything else, `stdenv` included, is a store path the VM cannot fetch.
- A job that has to last blocks, as `lasts` does, and never loops. The shell's [configuration](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/pkgs/by-name/bu/busybox-sandbox-shell/package.nix#L14-L32) turns on no `sleep`, and a loop would take a CPU from a VM that runs in software on aarch64-linux.

## Commands go through the Nix daemon

The test script runs as root, and root [uses the store directly](https://nix.dev/manual/nix/latest/command-ref/new-cli/nix3-help-stores.html#auto). Every node sets `NIX_REMOTE=daemon`, so a command in a test meets the daemon, as a CI job on a build node does.

## Keep Nix's default settings

Users run Nix with its defaults, so a test under other settings shows nothing about them. A node changes a Nix setting only when the test is about that setting. For a `nix` subcommand, pass `--extra-experimental-features nix-command` on the command line and leave `nix.conf` alone.

## A subtest states one promise

- Name each `with subtest("...")` as a sentence that is true when it passes.
- Test the refusal as well as the success. An upload that is only seen to work has not shown that the cache was empty before it.
- An assertion carries the output it judged: `assert status != 0, out`.
- Wait for a state, never `sleep`: a unit, a port, a process that exists or is gone, a file.

## A nix-fast-build test records what upstream does today

The design counts on what [nix-fast-build](https://github.com/Mic92/nix-fast-build) does and on what it leaves undone. Each `nix-fast-build-*.nix` shows one such behaviour with the real program, so that a change upstream fails a test.

- Name a subtest as the sentence that holds for upstream today, a fault included: `SIGTERM leaves the build of upstream's nix-fast-build running`. The name of a failing subtest then says what changed.
- `nix-fast-build-upstream` is upstream at the commit that `flake.lock` pins. `nix-fast-build-fixed` is that commit with [the fix for SIGTERM](https://github.com/Takishima/nix-fast-build/commit/db85ad21ecc213411274b5ccb3a8366f73141263), for the test that runs the same steps on both. Both are flake inputs built with this flake's nixpkgs, so the two differ in that fix alone. The nix-eval-jobs and the Nix they call come from that nixpkgs too, and change when `flake.lock` moves it.
- `.github/workflows/watch-nix-fast-build.yml` checks the flake every week with `nix-fast-build-upstream` at upstream's head. [`--override-input`](https://nix.dev/manual/nix/latest/command-ref/new-cli/nix3-flake-check.html#opt-override-input) swaps the input for that run and writes no lock file, so the run commits nothing. GitHub [notifies](https://docs.github.com/en/actions/concepts/workflows-and-actions/notifications-for-workflow-runs) one person of a failure: whoever created the workflow, then whoever last changed its `cron` line, and after a disable whoever enabled it again.
- When a subtest of a `nix-fast-build-*` test fails in the weekly run, upstream changed: the required checks pass the same test with the pin. The pull request that follows moves the pin to upstream's head and makes the test say what upstream does now. While upstream still leaves its build running on SIGTERM, it also moves `nix-fast-build-fixed` to the fix on top of that head, so that the two still differ in the fix alone. The rebased fix needs a new tag in the fork, `sigterm-stops-build-<first seven characters of its commit>`: the flake pins that commit, and once the next rebase moves the fork's branch on, only the tag keeps Git from [removing it](https://git-scm.com/docs/git-gc#NOTES). Once upstream stops its build on SIGTERM, `nix-fast-build-fixed` goes.

## A test runs on both systems, with KVM only on x86_64-linux

A VM test [asks its builder for the `kvm` and `nixos-test` features](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/lib/testing/run.nix#L47-L63). No builder in CI has them for aarch64-linux: nixbuild.net [supports KVM for x86_64-linux only](https://docs.nixbuild.net/kvm-builds/), and GitHub's ARM runner [has no `/dev/kvm`](https://github.com/actions/runner-images/issues/14062). So `default.nix` drops both requirements on every other system. The test still builds on a machine of its own system, where QEMU [falls back to running the VM in software](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/lib/qemu-common.nix#L39-L44), which is slower.

The test driver [gives a VM 300 seconds to reach its shell](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/lib/test-driver/src/test_driver/machine/__init__.py#L1410-L1422), and no setting raises that. In software on nixbuild.net a boot with one CPU took 190 to 260 seconds, and once more than 300. So every node has two, through [`virtualisation.cores`](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/modules/virtualisation/qemu-vm.nix#L545-L553), and each new test file adds one more boot to that check.

## Check before committing

1. On x86_64-linux with `/dev/kvm`: `nix build .#checks.x86_64-linux.vm-<name> -L` passes.
2. On x86_64-linux without it: `nix run .#checks.x86_64-linux.vm-<name>.driver` passes. The driver runs the test outside the Nix sandbox, and QEMU runs the VM in software there too.
3. `nix eval --raw .#checks.aarch64-linux.vm-<name>.drvPath` evaluates.
4. Say in the pull request which of these ran, and for which system the test first runs in CI.
