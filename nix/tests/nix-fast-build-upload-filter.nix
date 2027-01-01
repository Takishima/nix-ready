# What nix-fast-build pushes when --upload-filter rejects an attribute:
# upstream's nix-fast-build, and the same with the patch that adds the flag.
{
  lib,
  jobs,
  cache,
  nix-fast-build-upstream,
  nix-fast-build-upload-filter,
  ...
}:
{
  name = "nix-fast-build-upload-filter";

  nodes.machine = { };

  testScript = ''
    import json

    nix = "nix --extra-experimental-features nix-command"
    accepts_dependent = 'drv: drv.name == "dependent"'
    arguments = (
        " --file ${jobs} --select 'jobs: { inherit (jobs) hello dependency dependent; }'"
        f" --copy-to ${cache} --upload-filter '{accepts_dependent}'"
    )

    def in_cache(output: str) -> str:
        return f"{nix} path-info --store ${cache} {output} 2>&1"

    machine.wait_for_unit("nix-daemon.socket")
    outputs = {
        name: machine.succeed(f"nix-instantiate --eval --raw ${jobs} -A {name}.outPath")
        for name in ["dependency", "dependent", "hello"]
    }

    with subtest("upstream's nix-fast-build refuses --upload-filter"):
        status, out = machine.execute(
            "${lib.getExe nix-fast-build-upstream}" + arguments + " 2>&1"
        )
        assert status == 2 and "unrecognized arguments: --upload-filter" in out, out

    with subtest("before nix-fast-build with the patch runs, neither the store nor the cache holds an output"):
        for output in outputs.values():
            machine.fail(f"test -e {output}")
            status, out = machine.execute(in_cache(output))
            assert status != 0 and "is not valid" in out, out

    with subtest("with the patch, nix-fast-build builds an attribute that the filter rejects"):
        lines = machine.succeed(
            "${lib.getExe nix-fast-build-upload-filter}" + arguments + " --stream-json-lines"
        )
        results = [json.loads(result) for result in lines.splitlines()]
        built = {
            result["attr"]: result["outputs"]["out"]
            for result in results
            if result["type"] == "BUILD"
        }
        assert built == outputs, results
        machine.succeed(f"{nix} path-info " + " ".join(outputs.values()))

    with subtest("with the patch, nix-fast-build reports the upload of a rejected attribute as skipped"):
        skipped = {
            result["attr"]: result.get("skipped", False)
            for result in results
            if result["type"] == "UPLOAD"
        }
        assert skipped == {"dependency": True, "dependent": False, "hello": True}, results

    with subtest("with the patch, the cache holds the accepted attribute and not a rejected one"):
        machine.succeed(in_cache(outputs["dependent"]))
        status, out = machine.execute(in_cache(outputs["hello"]))
        assert status != 0 and "is not valid" in out, out

    with subtest("with the patch, the cache holds a rejected attribute that an uploaded one refers to"):
        machine.succeed(in_cache(outputs["dependency"]))
  '';
}
