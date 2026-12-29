# What SIGINT and SIGTERM do to a build that nix-fast-build has started:
# upstream's nix-fast-build, and the same with the fix for SIGTERM.
{
  lib,
  jobs,
  nix-fast-build-upstream,
  nix-fast-build-fixed,
  ...
}:
{
  name = "nix-fast-build-signals";

  nodes.machine = { };

  testScript = ''
    nix = "nix --extra-experimental-features nix-command"
    upstream = "${lib.getExe nix-fast-build-upstream}"
    fixed = "${lib.getExe nix-fast-build-fixed}"
    # The daemon runs a builder as a user of this group.
    builder = "pgrep --group nixbld"
    # The job reads the terminal once it has set its trap.
    job_waits = f"readlink /proc/$({builder})/fd/0 | grep --quiet ptmx"

    machine.wait_for_unit("nix-daemon.socket")
    output = machine.succeed("nix-instantiate --eval --raw ${jobs} -A lasts.outPath")

    def send(signal: str, nix_fast_build: str) -> None:
        """Sends the signal once the job waits, and waits for nix-fast-build to go."""
        # A shell starts a background command with SIGINT ignored.
        pid = machine.succeed(
            f"env --default-signal=INT {nix_fast_build} --file ${jobs}"
            " --select 'jobs: { inherit (jobs) lasts; }' >&2 & echo $!"
        ).strip()
        machine.wait_until_succeeds(job_waits)
        machine.succeed(f"kill -{signal} {pid}")
        machine.wait_until_fails(f"kill -0 {pid}")

    def stops_the_build(signal: str, nix_fast_build: str) -> None:
        send(signal, nix_fast_build)
        machine.wait_until_fails(builder)
        machine.fail(f"{nix} path-info {output}")

    with subtest("SIGINT stops the build of upstream's nix-fast-build"):
        stops_the_build("INT", upstream)

    with subtest("SIGINT stops the build of nix-fast-build with the fix"):
        stops_the_build("INT", fixed)

    with subtest("SIGTERM stops the build of nix-fast-build with the fix"):
        stops_the_build("TERM", fixed)

    with subtest("SIGTERM leaves the build of upstream's nix-fast-build running"):
        send("TERM", upstream)
        machine.succeed(builder)
        # Released, the build that nobody waits for goes on to its end.
        machine.succeed("pkill -USR1 --group nixbld")
        machine.wait_until_succeeds(f"{nix} path-info {output}")
  '';
}
