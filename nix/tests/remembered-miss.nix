# A consumer that asked a cache before the upload: Nix remembers the miss and
# fails with its defaults, and fetches with narinfo-cache-negative-ttl = 0.
{
  lib,
  cache,
  ...
}:
let
  folder = lib.removePrefix "file://" cache;
in
{
  name = "remembered-miss";

  nodes.machine = {
    nix.settings.substituters = lib.mkForce [ "http://localhost" ];

    # Nix remembers a miss from a cache over HTTP, and none from a folder.
    services.nginx = {
      enable = true;
      virtualHosts.localhost.root = folder;
    };

    # The test starts nginx, which keeps it out of the boot.
    systemd.services.nginx.wantedBy = lib.mkForce [ ];
  };

  testScript = ''
    nix = "nix --extra-experimental-features nix-command"
    check = "nix-ready check"
    fetch = "nix-store --realise"

    def fails_to_fetch(path: str) -> None:
        status, out = machine.execute(f"{fetch} {path} 2>&1")
        assert status != 0 and "no substituter that can build it" in out, out

    # To a consumer, a cache has a path once it has the path's narinfo.
    # Nix fetches a content-addressed path without a signature.
    def unpublished(name: str) -> tuple[str, str]:
        machine.succeed(f"echo {name} > /tmp/{name}")
        path = machine.succeed(f"nix-store --add /tmp/{name}").strip()
        narinfo = path.removeprefix("/nix/store/")[:32] + ".narinfo"
        machine.succeed(
            f"{nix} copy --to ${cache} {path}",
            f"mv ${folder}/{narinfo} /tmp",
            f"nix-store --delete {path}",
        )
        return path, narinfo

    def publish(narinfo: str) -> None:
        machine.succeed(f"mv /tmp/{narinfo} ${folder}")

    machine.wait_for_unit("nix-daemon.socket")
    asked_by_nix, its_narinfo = unpublished("asked-by-nix")
    asked_by_check, checks_narinfo = unpublished("asked-by-check")
    machine.succeed("systemctl start nginx")
    machine.wait_for_open_port(80)

    with subtest("with Nix's defaults, a consumer that asked before the upload still fails once check says ready"):
        fails_to_fetch(asked_by_nix)
        publish(its_narinfo)
        machine.succeed(f"{check} {asked_by_nix}")
        fails_to_fetch(asked_by_nix)

    with subtest("an early nix-ready check leaves no remembered miss behind"):
        status, out = machine.execute(f"{check} {asked_by_check} 2>&1")
        assert status == 1, out
        publish(checks_narinfo)
        machine.succeed(f"{fetch} {asked_by_check}")

    with subtest("narinfo-cache-negative-ttl = 0 in nix.conf changes nothing before the daemon restarts"):
        # /etc/nix/nix.conf is a link into the store.
        machine.succeed(
            "cp --remove-destination $(readlink -f /etc/nix/nix.conf) /etc/nix/nix.conf",
            "echo 'narinfo-cache-negative-ttl = 0' >> /etc/nix/nix.conf",
        )
        fails_to_fetch(asked_by_nix)

    with subtest("once the daemon has restarted with narinfo-cache-negative-ttl = 0, the consumer fetches the path"):
        machine.succeed("systemctl restart nix-daemon", f"{fetch} {asked_by_nix}")
  '';
}
