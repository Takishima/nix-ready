# Where nix-fast-build folds a build's log, and the result formats it writes.
{
  lib,
  jobs,
  nix-fast-build-upstream,
  ...
}:
{
  name = "nix-fast-build-reports";

  nodes.machine = { };

  testScript = ''
    import json
    import xml.etree.ElementTree as ET

    nix = "nix --extra-experimental-features nix-command"
    build_logs = (
        "${lib.getExe nix-fast-build-upstream} --file ${jobs}"
        " --select 'jobs: { inherit (jobs) logs; }'"
    )

    def is_log(line: str) -> bool:
        return line.endswith("a line of the log")

    machine.wait_for_unit("nix-daemon.socket")

    with subtest("nix-fast-build streams its results as JSON lines"):
        lines = machine.succeed(
            f"GITHUB_ACTIONS=true {build_logs} --stream-json-lines"
            " --result-file /tmp/results.json 2> /tmp/github.log"
        )
        streamed = [json.loads(result) for result in lines.splitlines()]
        assert [result["type"] for result in streamed] == ["EVAL", "BUILD"], lines

    with subtest("nix-fast-build writes its results as JSON"):
        written = json.loads(machine.succeed("cat /tmp/results.json"))
        assert written == {"results": streamed}, written

    with subtest("nix-fast-build folds a build's log on GitHub Actions"):
        printed = machine.succeed("cat /tmp/github.log").splitlines()
        groups = [number for number, line in enumerate(printed) if line.startswith("::group::")]
        assert len(groups) == 1, printed
        folded, end = printed[groups[0] + 1 : groups[0] + 3]
        assert is_log(folded) and end == "::endgroup::", printed

    with subtest("nix-fast-build does not fold a build's log on GitLab CI"):
        machine.succeed(f"{nix} store delete {streamed[1]['outputs']['out']}")
        printed = machine.succeed(
            f"GITLAB_CI=true {build_logs} --result-format junit"
            " --result-file /tmp/results.xml 2>&1"
        ).splitlines()
        assert any(is_log(line) for line in printed), printed
        markers = [line for line in printed if "::group::" in line or "section_start" in line]
        assert not markers, markers

    with subtest("nix-fast-build writes its results as JUnit"):
        suites = ET.fromstring(machine.succeed("cat /tmp/results.xml"))
        cases = [(case.get("classname"), case.get("name")) for case in suites.iter("testcase")]
        assert suites.tag == "testsuites", suites.tag
        assert cases == [("Eval", "logs"), ("Build", "logs")], cases
  '';
}
