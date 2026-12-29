# What the cache holds when nix-fast-build returns. The separate publisher is
# a post-build hook that queues each output and a service that uploads later.
{
  lib,
  jobs,
  cache,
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
          xargs nix --extra-experimental-features nix-command copy --to ${cache} < ${queue}
        '';
      };
    };

  testScript = ''
    nix = "nix --extra-experimental-features nix-command"
    build = "${lib.getExe nix-fast-build-upstream} --file ${jobs} --select "

    def in_cache(output: str) -> str:
        return f"{nix} path-info --store ${cache} {output} 2>&1"

    machine.wait_for_unit("nix-daemon.socket")
    hello = machine.succeed("nix-instantiate --eval --raw ${jobs} -A hello.outPath")
    logs = machine.succeed("nix-instantiate --eval --raw ${jobs} -A logs.outPath")

    with subtest("nix-fast-build returns before the publisher has uploaded what it built"):
        machine.succeed(build + "'jobs: { inherit (jobs) hello; }'")
        queued = machine.succeed("cat ${queue}").split()
        assert queued == [hello], queued
        status, out = machine.execute(in_cache(hello))
        assert status != 0 and "is not valid" in out, out

    with subtest("the cache holds the output once the publisher has run"):
        machine.succeed("systemctl start publisher")
        machine.succeed(in_cache(hello))

    with subtest("with --copy-to, nix-fast-build has uploaded what it built when it returns"):
        status, out = machine.execute(in_cache(logs))
        assert status != 0 and "is not valid" in out, out
        machine.succeed(build + "'jobs: { inherit (jobs) logs; }' --copy-to ${cache}")
        machine.succeed(in_cache(logs))
  '';
}
