# What nix-fast-build's --skip-cached asks the cache for before it skips a job.
{
  lib,
  jobs,
  cache,
  nix-fast-build-upstream,
  ...
}:
{
  name = "nix-fast-build-skip-cached";

  nodes.machine.nix.settings.substituters = lib.mkForce [ cache ];

  testScript = ''
    import json

    nix = "nix --extra-experimental-features nix-command"

    def skip_cached() -> list[dict]:
        lines = machine.succeed(
            "${lib.getExe nix-fast-build-upstream} --file ${jobs}"
            " --select 'jobs: { inherit (jobs) dependent; }'"
            " --skip-cached --stream-json-lines"
        )
        return [json.loads(result) for result in lines.splitlines()]

    machine.wait_for_unit("nix-daemon.socket")

    with subtest("with --skip-cached, nix-fast-build builds a job that the cache does not hold"):
        evaluation, build = skip_cached()
        assert evaluation["cacheStatus"] == "notBuilt" and build["type"] == "BUILD", evaluation
        output = build["outputs"]["out"]
        dependency = machine.succeed(f"cat {output}").strip()

    with subtest("the cache holds the output, and no longer its dependency"):
        machine.succeed(f"{nix} copy --to ${cache} {output}")
        narinfo = dependency.removeprefix("/nix/store/")[:32] + ".narinfo"
        machine.succeed("rm ${lib.removePrefix "file://" cache}/" + narinfo)
        machine.fail(f"{nix} path-info --store ${cache} {dependency}")
        machine.succeed(f"{nix} path-info --store ${cache} {output}")
        machine.succeed(f"{nix} store delete {output} {dependency}")

    with subtest("with --skip-cached, nix-fast-build skips a job whose output the cache holds without its dependency"):
        results = skip_cached()
        assert [result["type"] for result in results] == ["EVAL"], results
        assert results[0]["cacheStatus"] == "cached", results
        machine.fail(f"{nix} path-info {output}")
  '';
}
