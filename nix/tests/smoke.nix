# The harness itself: the VM cannot reach its host, the daemon builds a job,
# the cache takes it, and the package runs on the test machine.
{
  lib,
  package,
  jobs,
  cache,
  signingCache,
  ...
}:
{
  name = "smoke";

  nodes.machine = { };

  testScript = ''
    import inspect
    import json
    import socket

    nix = "nix --extra-experimental-features nix-command"

    machine.wait_for_unit("nix-daemon.socket")

    with subtest("commands reach the store through the daemon"):
        store = json.loads(machine.succeed(f"{nix} store info --json"))
        assert store["url"] == "daemon", store

    with subtest("the VM cannot reach its host"):
        # The guest sees its host at 10.0.2.2: `host` under `-netdev user` in
        # https://www.qemu.org/docs/master/system/invocation.html
        with socket.create_server(("127.0.0.1", 0)) as listener:
            port = listener.getsockname()[1]

            def probe(address: str) -> str:
                return f"nc -z -w 5 {address} {port} 2>&1"

            # The listener answers, and the guest has an address to connect from.
            socket.create_connection(("127.0.0.1", port), timeout=5).close()
            machine.wait_until_succeeds("ip -4 addr show eth0 | grep -F 10.0.2.")
            # The probe reaches a listener in the guest, so that it fails
            # below for the network alone.
            machine.succeed(f"nc -l 127.0.0.1 {port} </dev/null >/dev/null 2>&1 &")
            machine.wait_until_succeeds(probe("127.0.0.1"), timeout=30)
            status, out = machine.execute(probe("10.0.2.2"))
            assert status != 0, f"the guest connected to its host: {out}"

    with subtest("no cache outside the VM is asked"):
        substituters = machine.succeed(f"{nix} config show substituters")
        assert substituters.strip() == "", substituters

    with subtest("the CPU has no pointer authentication"):
        # An aarch64 kernel lists HWCAP_PACA as `paca`:
        # https://docs.kernel.org/arch/arm64/elf_hwcaps.html
        cpuinfo = machine.succeed("cat /proc/cpuinfo")
        assert "paca" not in cpuinfo.split(), cpuinfo

    with subtest("the test driver waits 600 seconds for the shell"):
        connect = inspect.getsource(machine.connect)
        assert "range(20)" in connect and "select(timeout=30)" in connect, connect

    with subtest("the VM waits for its console without a limit of its own"):
        requires = machine.succeed("systemctl show --property Requires --value backdoor.service")
        devices = [unit for unit in requires.split() if unit.endswith(".device")]
        assert devices, requires
        for device in devices:
            show = f"systemctl show --property JobRunningTimeoutUSec --value {device}"
            limit = machine.succeed(show).strip()
            assert limit == "infinity", f"{device}: {limit}"

    with subtest("a job builds"):
        job = machine.succeed("nix-build ${jobs} -A hello --no-out-link").strip()
        hello = machine.succeed(f"cat {job}")
        assert hello == "hello\n", hello

    with subtest("the cache holds the job only after an upload"):
        status, out = machine.execute(f"{nix} path-info --store ${cache} {job} 2>&1")
        assert status != 0 and "is not valid" in out, out
        machine.succeed(f"{nix} copy --to '${signingCache}' {job}")
        machine.succeed(f"{nix} path-info --store ${cache} {job}")

    with subtest("Nix trusts the signature of an upload, and no path without one"):
        machine.succeed(f"{nix} store verify --store ${cache} {job}")
        narinfo = "${lib.removePrefix "file://" cache}/" + job.removeprefix("/nix/store/")[:32] + ".narinfo"
        machine.succeed(f"sed -i '/^Sig: /d' {narinfo}")
        status, out = machine.execute(f"{nix} store verify --store ${cache} {job} 2>&1")
        assert status != 0 and "is untrusted" in out, out

    with subtest("nix-ready reports its version"):
        version = machine.succeed("nix-ready --version")
        assert version == "nix-ready ${package.version}\n", version
  '';
}
