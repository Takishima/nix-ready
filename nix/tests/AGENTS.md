# nix/tests

NixOS VM tests. `default.nix` turns every other `*.nix` file in this directory into the check `vm-<name>`, so a new test needs no wiring.

| File | What it is |
|---|---|
| `default.nix` | The harness: the wiring, the settings every node gets, and the key pair of the cache |
| `harness/jobs.nix` | The jobs a test builds inside the VM |
| `smoke.nix` | Tests the harness itself. The one to copy |
| `check.nix` | `nix-ready check` with the node's Nix, a cache that `nix copy` fills and signs, a path without a signature, a NAR file that is gone, two proxies, and a cache that asks to wait |
| `nix-fast-build-*.nix` | What nix-fast-build does today, one behaviour per file |
| `nix-fast-build-publisher.nix` | Also `nix-ready wait` behind the build, with the publisher that uploads late |
| `nix-fast-build-fixed.patch` | The fix for SIGTERM that `default.nix` adds to upstream's build |
| `nix-fast-build-upload-filter.patch` | The flag `--upload-filter` that `default.nix` adds to upstream's build |
| `remembered-miss.nix` | A consumer's Nix that asked a cache too early: it fails with Nix's defaults and fetches with [`narinfo-cache-negative-ttl = 0`](https://nix.dev/manual/nix/latest/command-ref/conf-file.html#conf-narinfo-cache-negative-ttl) |

A test is a [`runNixOSTest`](https://nixos.org/manual/nixpkgs/unstable/#tester-runNixOSTest) module: `name`, `nodes`, `testScript`. It also gets `package`, `jobs` (the path of `harness/jobs.nix`), `cache` (the URL of a binary cache inside the VM, empty until the test uploads to it), `signingCache` (that URL for an upload) and three builds of nix-fast-build: `nix-fast-build-upstream`, `nix-fast-build-fixed` and `nix-fast-build-upload-filter`.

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

## An upload is signed

Nix [takes a path from a cache only with a signature by a trusted key](https://nix.dev/manual/nix/latest/command-ref/conf-file.html#conf-require-sigs), and `nix-ready` says ready only for what Nix would take.

- Upload to `signingCache`: `nix copy --to '${signingCache}'`, in quotes, because the address has a `?`. It is `cache` with [`secret-key`](https://nix.dev/manual/nix/latest/store/types/local-binary-cache-store.html#store-local-binary-cache-store-secret-key), so Nix signs what it copies there. Read from `cache`.
- Every node lists the public half in [`trusted-public-keys`](https://nix.dev/manual/nix/latest/command-ref/conf-file.html#conf-trusted-public-keys), as a consumer does for its cache. `require-sigs` keeps its default.
- The secret half stands in `default.nix`, as in the [harmonia test of nixpkgs](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/tests/harmonia.nix). No machine outside a test VM trusts it. Never use it elsewhere.
- A content-addressed path, such as one from `nix-store --add`, needs no signature. `remembered-miss.nix` uploads such paths.

## A subtest states one promise

- Name each `with subtest("...")` as a sentence that is true when it passes.
- Test the refusal as well as the success. An upload that is only seen to work has not shown that the cache was empty before it.
- An assertion carries the output it judged: `assert status != 0, out`.
- Wait for a state, never `sleep`: a unit, a port, a process that exists or is gone, a file.

## A nix-fast-build test records what upstream does today

The design counts on what [nix-fast-build](https://github.com/Mic92/nix-fast-build) does and on what it leaves undone. Each `nix-fast-build-*.nix` shows one such behaviour with the real program, so that a change upstream fails a test.

- Name a subtest as the sentence that holds for upstream today, a fault included: `SIGTERM leaves the build of upstream's nix-fast-build running`. The name of a failing subtest then says what changed.
- `nix-fast-build-upstream` is upstream at the commit that `flake.lock` pins, a flake input built with this flake's nixpkgs. `nix-fast-build-fixed` is that build with `nix-fast-build-fixed.patch` among its [`patches`](https://nixos.org/manual/nixpkgs/unstable/#var-stdenv-patches), for the test that runs the same steps on both. `nix-fast-build-upload-filter` is that build with `nix-fast-build-upload-filter.patch` instead. No build has two patches, so each differs from upstream in one change alone. The nix-eval-jobs and the Nix they call come from that nixpkgs too, and change when `flake.lock` moves it.
- A patch is a copy of one commit in the [fork](https://github.com/Takishima/nix-fast-build). Make it in a clone of the fork with `git format-patch -1 --stdout <commit>`. Never edit it by hand: its [first line](https://git-scm.com/docs/git-format-patch#_discussion) names the commit it copies.
- `.github/workflows/watch-nix-fast-build.yml` checks the flake every week with `nix-fast-build-upstream` at upstream's head. [`--override-input`](https://nix.dev/manual/nix/latest/command-ref/new-cli/nix3-flake-check.html#opt-override-input) swaps the input for that run and writes no lock file, so the run commits nothing. The patched builds follow the input, so each differs from upstream in its patch alone in that run too. GitHub [notifies](https://docs.github.com/en/actions/concepts/workflows-and-actions/notifications-for-workflow-runs) one person of a failure: whoever created the workflow, then whoever last changed its `cron` line, and after a disable whoever enabled it again.
- When a subtest of a `nix-fast-build-*` test fails in the weekly run, upstream changed: the required checks pass the same test with the pin. The pull request that follows moves the pin to upstream's head and makes the test say what upstream does now. Once upstream stops its build on SIGTERM, `nix-fast-build-fixed.patch` goes, and `nix-fast-build-fixed` with it. Once upstream has `--upload-filter`, the other patch and its build go.
- When the weekly run fails in the build of nix-fast-build, at `applying patch`, upstream changed the lines that a patch changes. Nix [stops at the first build that fails](https://nix.dev/manual/nix/latest/command-ref/conf-file.html#conf-keep-going), so no weekly run shows what else upstream changed until the patch applies again. The pull request that follows moves the pin to upstream's head. If upstream now does what the patch adds, the patch goes. If not, its commit is rebased onto that head in the fork, and the patch is made again from the new commit.

## A test runs on both systems, with KVM only on x86_64-linux

A VM test [asks its builder for the `kvm` and `nixos-test` features](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/lib/testing/run.nix#L47-L63). No builder in CI has them for aarch64-linux: nixbuild.net [supports KVM for x86_64-linux only](https://docs.nixbuild.net/kvm-builds/), and GitHub's ARM runner [has no `/dev/kvm`](https://github.com/actions/runner-images/issues/14062). So `default.nix` drops both requirements on every other system. The test still builds on a machine of its own system, where QEMU [falls back to running the VM in software](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/lib/qemu-common.nix#L39-L44), which is slower.

The test driver of nixpkgs [gives a VM 300 seconds to reach its shell](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/lib/test-driver/src/test_driver/machine/__init__.py#L1410-L1422), and no setting raises that. In software on nixbuild.net a boot with one CPU took 190 to 260 seconds, and once more than 300. So every node has two, through [`virtualisation.cores`](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/modules/virtualisation/qemu-vm.nix#L545-L553), and each new test file adds one more boot to that check.

With two CPUs a boot took about 150 seconds on a fast builder there, and more than 300 on the slowest ones. Pointer authentication is slow in software, so on aarch64-linux a node's CPU is `max` with [`pauth=off`](https://www.qemu.org/docs/master/system/arm/cpu-features.html#tcg-vcpu-features), which makes a boot on a fast builder about a tenth shorter. `smoke.nix` fails when the guest has pointer authentication.

With it off, a boot on a slow nixbuild.net builder still took more than 300 seconds. So `default.nix` builds the driver to wait 600 seconds, 20 rounds of 30 where nixpkgs has 10, through an [overlay](https://nixos.org/manual/nixpkgs/unstable/#chap-overlays). [`--replace-fail`](https://nixos.org/manual/nixpkgs/unstable/#fun-substitute-replace-fail) fails that build when nixpkgs changes the line, and `smoke.nix` fails when the driver waits less.

The VM has a limit of its own too. The service behind the driver's shell [requires the VM's two console devices](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/modules/testing/test-instrumentation.nix#L19-L27), and nixpkgs [gives a device 300 seconds to appear](https://github.com/NixOS/nixpkgs/blob/08188e72276848880a783b2a36619fe3766f3173/nixos/modules/testing/test-instrumentation.nix#L75-L83) through [`DefaultDeviceTimeoutSec`](https://www.freedesktop.org/software/systemd/man/latest/systemd-system.conf.html#DefaultDeviceTimeoutSec=). On slow nixbuild.net builders three VMs started that wait about 170 seconds into their boot, gave up 300 seconds later, and started no shell. So `default.nix` sets the limit to `infinity`, which [turns it off](https://www.freedesktop.org/software/systemd/man/latest/systemd.unit.html#JobTimeoutSec=): a VM that still waits for its console ends with the driver's 600 seconds. `smoke.nix` fails when a console device has a limit again.

## Check before committing

1. On x86_64-linux with `/dev/kvm`: `nix build .#checks.x86_64-linux.vm-<name> -L` passes.
2. On x86_64-linux without it: `nix run .#checks.x86_64-linux.vm-<name>.driver` passes. The driver runs the test outside the Nix sandbox, and QEMU runs the VM in software there too.
3. `nix eval --raw .#checks.aarch64-linux.vm-<name>.drvPath` evaluates.
4. Say in the pull request which of these ran, and for which system the test first runs in CI.
