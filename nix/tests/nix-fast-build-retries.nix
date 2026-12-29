# Which failed builds nix-fast-build runs again.
{
  lib,
  jobs,
  nix-fast-build-upstream,
  ...
}:
{
  name = "nix-fast-build-retries";

  nodes.machine = { };

  testScript = ''
    build_fails = (
        "${lib.getExe nix-fast-build-upstream} --file ${jobs}"
        " --select 'jobs: { inherit (jobs) fails; }'"
    )

    def builder_runs(flags: str) -> int:
        status, printed = machine.execute(f"{build_fails} {flags} 2>&1")
        assert status == 1, printed
        return printed.count("fails> this job fails")

    machine.wait_for_unit("nix-daemon.socket")

    with subtest("without --retries, nix-fast-build runs a failing job once"):
        runs = builder_runs("")
        assert runs == 1, runs

    with subtest("with --retries 2, nix-fast-build runs a job that always fails three times"):
        runs = builder_runs("--retries 2")
        assert runs == 3, runs
  '';
}
