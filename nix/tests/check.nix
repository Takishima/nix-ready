# nix-ready check, with the node's Nix, a cache that `nix copy` fills and signs, a path that
# no key signed, a NAR file that is gone, two proxies, a cache that asks to wait and
# nix-fast-build's result file.
{
  lib,
  jobs,
  cache,
  signingCache,
  nix-fast-build-upstream,
  ...
}:
{
  name = "check";

  nodes.machine = {
    nix.settings.substituters = lib.mkForce [ cache ];

    # The cache over HTTP. It answers a proxy alone: tinyproxy adds Via to a request,
    # and microsocks asks from 127.0.0.2.
    services.nginx = {
      enable = true;
      virtualHosts.localhost = {
        root = lib.removePrefix "file://" cache;
        extraConfig = ''
          set $proxy $http_via;
          if ($remote_addr = 127.0.0.2) { set $proxy socks; }
          if ($proxy = "") { return 403; }
        '';
        # A cache that limits requests, and asks for a longer wait than a lookup allows.
        locations."/limited/" = {
          return = "503";
          extraConfig = "add_header Retry-After 120 always;";
        };
      };
    };
    services.tinyproxy.enable = true;
    services.microsocks = {
      enable = true;
      outgoingBindIp = "127.0.0.2";
      authUsername = "";
      authPasswordFile = builtins.toFile "password" "secret";
    };

    # The test starts the three: in software, a boot is close to the driver's limit.
    systemd.services.nginx.wantedBy = lib.mkForce [ ];
    systemd.services.tinyproxy.wantedBy = lib.mkForce [ ];
    systemd.services.microsocks.wantedBy = lib.mkForce [ ];
  };

  testScript = ''
    import json

    nix = "nix --extra-experimental-features nix-command"
    check = "nix-ready check"

    machine.wait_for_unit("nix-daemon.socket")
    machine.succeed("nix-build ${jobs} -A dependent --out-link /tmp/result")
    dependent = machine.succeed("readlink /tmp/result").strip()
    dependency = machine.succeed(f"cat {dependent}").strip()

    with subtest("check says not ready while the cache is empty"):
        status, out = machine.execute(f"{check} --cache ${cache} {dependent}")
        assert status == 1, out
        assert out == f"missing {dependent}\nnot ready: 1 path is in no cache\n", out

    with subtest("check says ready once the cache holds the closure"):
        machine.succeed(f"{nix} copy --to '${signingCache}' {dependent}")
        out = machine.succeed(f"{check} --cache ${cache} {dependent}")
        assert out == "ready\n", out

    with subtest("without --cache, check asks the substituters of Nix"):
        status, out = machine.execute(f"NIX_CONFIG='substituters =' {check} {dependent} 2>&1")
        assert status == 2 and out == "nix-ready: no cache to ask\n", out
        out = machine.succeed(f"{check} /tmp/result")
        assert out == "ready\n", out

    hello = machine.succeed("nix-build ${jobs} -A hello --no-out-link").strip()
    narinfo_of_hello = "${lib.removePrefix "file://" cache}/" + hello.removeprefix("/nix/store/")[:32] + ".narinfo"
    machine.succeed(
        f"{nix} copy --to '${signingCache}' {hello}",
        f"nix-store --delete {hello}",
        f"cp {narinfo_of_hello} /tmp/signed.narinfo",
        f"sed -i '/^Sig: /d' {narinfo_of_hello}",
    )

    with subtest("check says not ready for a path that no trusted key signed, and Nix does not fetch it"):
        status, out = machine.execute(f"{check} {hello}")
        assert status == 1, out
        assert out == f"untrusted {hello}\nnot ready: 1 path has no trusted signature\n", out
        status, out = machine.execute(f"nix-store --realise {hello} 2>&1")
        assert status != 0 and "no substituter that can build it" in out, out

    with subtest("with --no-check-sigs, check says ready for that path"):
        out = machine.succeed(f"{check} --no-check-sigs {hello}")
        assert out == "ready\n", out

    with subtest("check says ready once the narinfo has its signature, and Nix fetches the path"):
        machine.succeed(f"cp /tmp/signed.narinfo {narinfo_of_hello}")
        out = machine.succeed(f"{check} {hello}")
        assert out == "ready\n", out
        machine.succeed(f"nix-store --realise {hello}")

    nar_of_hello = "${lib.removePrefix "file://" cache}/" + machine.succeed(f"sed -n 's/^URL: //p' {narinfo_of_hello}").strip()
    machine.succeed(f"nix-store --delete {hello}", f"mv {nar_of_hello} /tmp/hello.nar")

    with subtest("check finds that a NAR file is gone only with --nar-files, and Nix does not fetch the path"):
        out = machine.succeed(f"{check} {hello}")
        assert out == "ready\n", out
        status, out = machine.execute(f"{check} --nar-files {hello}")
        assert status == 1, out
        assert out == f"no NAR file {hello}\nnot ready: 1 path has no NAR file\n", out
        status, out = machine.execute(f"nix-store --realise {hello} 2>&1")
        assert status != 0 and "does not exist in binary cache" in out, out

    with subtest("with --nar-files, check says ready once the NAR file is back, and Nix fetches the path"):
        machine.succeed(f"mv /tmp/hello.nar {nar_of_hello}")
        out = machine.succeed(f"{check} --nar-files {hello}")
        assert out == "ready\n", out
        machine.succeed(f"nix-store --realise {hello}")

    with subtest("check asks a cache through the proxy of the environment, as Nix does"):
        machine.succeed("systemctl start nginx tinyproxy")
        machine.wait_for_open_port(80)
        machine.wait_for_open_port(8888)
        through_proxy = "http_proxy=http://127.0.0.1:8888"
        status, out = machine.execute(f"{check} --cache http://localhost {dependent} 2>&1")
        assert status == 2 and "http://localhost refuses to send nix-cache-info" in out, out
        out = machine.succeed(f"{through_proxy} {check} --cache http://localhost {dependent}")
        assert out == "ready\n", out
        machine.succeed(f"{through_proxy} {nix} path-info --store http://localhost {dependent}")

    with subtest("check asks a cache through a SOCKS proxy whose login has no user name, as Nix does"):
        machine.succeed("systemctl start microsocks")
        machine.wait_for_open_port(1080)
        through_socks = "http_proxy=socks5h://:secret@127.0.0.1:1080"
        out = machine.succeed(f"{through_socks} {check} --cache http://127.0.0.1 {dependent}")
        assert out == "ready\n", out
        machine.succeed(f"{through_socks} {nix} path-info --store http://127.0.0.1 {dependent}")
        wrong_password = "http_proxy=socks5h://:wrong@127.0.0.1:1080"
        status, out = machine.execute(f"{wrong_password} {check} --cache http://127.0.0.1 {dependent} 2>&1")
        assert status == 2 and "the SOCKS proxy refused the login" in out, out

    with subtest("check reads a host as Nix does: an escape, an address in hexadecimal, and no name outside ASCII"):
        spelled = "http_proxy=http://0x7f.1:8888"
        nix_that_remembers_nothing = f"XDG_CACHE_HOME=$(mktemp -d) {nix}"
        out = machine.succeed(f"{spelled} {check} --cache http://%6Cocalhost {dependent}")
        assert out == "ready\n", out
        machine.succeed(f"{spelled} {nix_that_remembers_nothing} path-info --store http://%6Cocalhost {dependent}")
        status, out = machine.execute(f"{spelled} {check} --cache http://b%C3%BCcher.localhost {dependent} 2>&1")
        assert status == 2 and "is not a URL" in out, out
        status, out = machine.execute(f"{spelled} {nix} path-info --store http://b%C3%BCcher.localhost {dependent} 2>&1")
        assert status != 0 and "URL using bad/illegal format" in out, out

    with subtest("check finds a proxy at localhost on this machine where the hosts file names another, as Nix does"):
        machine.succeed("echo 192.0.2.1 localhost > /tmp/hosts && mkdir /tmp/no-nscd")
        # nscd keeps answering from the old hosts file, so its socket is hidden as well.
        elsewhere = "unshare --mount sh -c 'mount --bind /tmp/hosts /etc/hosts && mount --bind /tmp/no-nscd /run/nscd && exec \"$@\"' sh env http_proxy=http://localhost:8888"
        out = machine.succeed(f"{elsewhere} {check} --cache http://localhost {dependent}")
        assert out == "ready\n", out
        machine.succeed(f"{elsewhere} {nix_that_remembers_nothing} path-info --store http://localhost {dependent}")

    limited = "--cache http://localhost/limited"
    asks_to_wait = "HTTP status 503, and the cache asks to wait 120 seconds, where a lookup waits 60 at most"

    def asked_of_the_limited_cache() -> int:
        return int(machine.succeed("grep --count ' /limited/' /var/log/nginx/access.log").strip())

    with subtest("check asks a cache once when it asks to wait longer than a lookup waits"):
        status, out = machine.execute(f"{through_proxy} {check} {limited} {dependent} 2>&1")
        assert status == 2 and asks_to_wait in out and "attempt" not in out, out
        assert asked_of_the_limited_cache() == 1

    with subtest("wait does not ask that cache again before the time it named"):
        status, out = machine.execute(f"{through_proxy} nix-ready wait {limited} --timeout 10s {dependent} 2>&1")
        assert status == 2 and asks_to_wait in out, out
        assert "http://localhost/limited is not asked again for" in out.splitlines()[-2], out
        assert asked_of_the_limited_cache() == 2

    narinfo = dependency.removeprefix("/nix/store/")[:32] + ".narinfo"

    with subtest("check quotes no more than 64 bytes of a value from a narinfo"):
        machine.succeed(
            f"sed -i 's/^Compression: .*/Compression: {'A' * 1000}/' ${lib.removePrefix "file://" cache}/{narinfo}"
        )
        status, out = machine.execute(f"{check} --cache ${cache} {dependent}")
        problem = f'Compression: "{"A" * 64}"... is not a compression method that Nix knows'
        assert status == 2, out
        assert out == f"unknown {dependency}: {narinfo} in ${cache}: line 3: {problem}\n", out

    with subtest("check names a dependency whose narinfo is gone, and exits with 1"):
        machine.succeed("rm ${lib.removePrefix "file://" cache}/" + narinfo)
        status, out = machine.execute(f"{check} --cache ${cache} {dependent}")
        assert status == 1, out
        assert out == f"missing {dependency}\nnot ready: 1 path is in no cache\n", out

    with subtest("check takes the outputs of a build from nix-fast-build's result file"):
        machine.succeed(
            "${lib.getExe nix-fast-build-upstream} --file ${jobs}"
            " --select 'jobs: { inherit (jobs) dependent; }'"
            " --result-file /tmp/results.json"
        )
        status, out = machine.execute(f"{check} --from-result /tmp/results.json --json")
        assert status == 1, out
        assert json.loads(out) == {
            "type": "result",
            "status": "notReady",
            "missing": [dependency],
            "untrusted": [],
            "noNarFile": [],
            "allowedMissing": [],
            "unknown": [],
        }, out
  '';
}
