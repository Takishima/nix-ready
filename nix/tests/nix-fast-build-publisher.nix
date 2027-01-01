# What the cache holds when nix-fast-build returns, and nix-ready wait behind
# it. The publisher is a post-build hook that queues and a service that uploads.
{
  lib,
  jobs,
  cache,
  signingCache,
  nix-fast-build-upstream,
  ...
}:
let
  queue = "/run/publisher-queue";
in
{
  name = "nix-fast-build-publisher";

  nodes.machine =
    { config, pkgs, ... }:
    {
      nix.settings.post-build-hook = lib.getExe (
        pkgs.writeShellApplication {
          name = "queue-outputs";
          text = ''echo "$OUT_PATHS" >> ${queue}'';
        }
      );

      # The test starts it, so that the upload comes late.
      systemd.services.publisher = {
        serviceConfig.Type = "oneshot";
        path = [ config.nix.package ];
        script = ''
          xargs nix --extra-experimental-features nix-command copy --to '${signingCache}' < ${queue}
        '';
      };
    };

  testScript = ''
    nix = "nix --extra-experimental-features nix-command"
    build = "${lib.getExe nix-fast-build-upstream} --file ${jobs} --select "

    def in_cache(output: str) -> str:
        return f"{nix} path-info --store ${cache} {output} 2>&1"

    def start_wait(name: str, output: str) -> None:
        """Starts a wait for the output, and returns once it has found the output missing."""
        # The driver's shell ends at a command that fails, so the exit code is caught.
        machine.succeed(
            f"(code=0; nix-ready wait --cache ${cache} {output} > /tmp/{name}.out 2> /tmp/{name}.err"
            f" || code=$?; echo $code > /tmp/{name}.status) >&2 &"
        )
        machine.wait_until_succeeds(f"grep --quiet '^waiting: 1 path is in no cache' /tmp/{name}.out")

    def ended(name: str) -> list[str]:
        """Waits for the wait to end, and returns its exit code, stdout and stderr."""
        machine.wait_until_succeeds(f"test -s /tmp/{name}.status")
        return [machine.succeed(f"cat /tmp/{name}.{part}") for part in ("status", "out", "err")]

    machine.wait_for_unit("nix-daemon.socket")
    hello = machine.succeed("nix-instantiate --eval --raw ${jobs} -A hello.outPath")
    logs = machine.succeed("nix-instantiate --eval --raw ${jobs} -A logs.outPath")

    with subtest("nix-fast-build returns before the publisher has uploaded what it built"):
        machine.succeed(build + "'jobs: { inherit (jobs) hello; }'")
        queued = machine.succeed("cat ${queue}").split()
        assert queued == [hello], queued
        status, out = machine.execute(in_cache(hello))
        assert status != 0 and "is not valid" in out, out

    with subtest("nix-ready wait exits with 1 at its time limit while the publisher has not uploaded"):
        status, out = machine.execute(f"nix-ready wait --cache ${cache} --timeout 3s {hello}")
        assert status == 1, out
        assert out.startswith("waiting: 1 path is in no cache; next look in 1s\n"), out
        assert out.endswith(f"missing {hello}\nnot ready: 1 path is in no cache\n"), out

    with subtest("nix-ready wait is still waiting after nix-fast-build has returned"):
        start_wait("late", hello)
        machine.fail("test -e /tmp/late.status")

    with subtest("the cache holds the output once the publisher has run"):
        machine.succeed("systemctl start publisher")
        machine.succeed(in_cache(hello))

    with subtest("nix-ready wait exits with 0 once the publisher has uploaded"):
        status, out, err = ended("late")
        assert status == "0\n" and err == "", (status, out, err)
        assert out.splitlines()[-1] == "ready", out

    with subtest("SIGTERM stops nix-ready wait, which exits with 2 and prints no result"):
        start_wait("stopped", logs)
        machine.succeed("pkill -TERM --exact nix-ready")
        status, out, err = ended("stopped")
        assert status == "2\n" and err == "nix-ready: stopped by SIGTERM\n", (status, out, err)
        assert out.splitlines()[-1].startswith("waiting: "), out

    with subtest("with --copy-to, nix-fast-build has uploaded what it built when it returns"):
        status, out = machine.execute(in_cache(logs))
        assert status != 0 and "is not valid" in out, out
        machine.succeed(build + "'jobs: { inherit (jobs) logs; }' --copy-to '${signingCache}'")
        machine.succeed(in_cache(logs))
  '';
}
