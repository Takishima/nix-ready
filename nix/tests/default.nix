# NixOS VM tests. Every other `*.nix` file here becomes the check `vm-<name>`.
{
  lib,
  stdenv,
  pkgs,
  package,
  nix-fast-build-upstream,
}:
let
  withPatch =
    patch:
    nix-fast-build-upstream.overrideAttrs (old: {
      patches = old.patches or [ ] ++ [ patch ];
    });
  nix-fast-build-fixed = withPatch ./nix-fast-build-fixed.patch;
  nix-fast-build-upload-filter = withPatch ./nix-fast-build-upload-filter.patch;

  # In software a slow builder needs more than the test driver's 10 rounds of 30 seconds.
  waitLongerForShell = _: prev: {
    nixos-test-driver = prev.nixos-test-driver.overrideAttrs (old: {
      postPatch = old.postPatch or "" + ''
        substituteInPlace test_driver/machine/__init__.py \
          --replace-fail 'for _ in range(10):' 'for _ in range(20):'
      '';
    });
  };
  inherit (pkgs.extend waitLongerForShell) testers;

  cache = "file:///var/lib/binary-cache";

  # The key pair of that cache. Its secret half signs only what a test VM builds.
  publicKey = "nix-ready-test-1:sVOZYyDQ9DE/PtDVuFvSSn6x6xb+hDoV0P0Yuv40zIA=";
  secretKeyFile = pkgs.writeText "nix-ready-test-1.secret" "nix-ready-test-1:nqDUKKvfGBK1/0MHkbdy0rwc/glshZl2nTAz5P405tKxU5ljIND0MT8+0NW4W9JKfrHrFv6EOhXQ/Ri6/jTMgA==";

  run =
    file:
    testers.runNixOSTest {
      imports = [ file ];

      # CI has KVM for x86_64-linux only. Elsewhere a test asks for neither
      # feature, so that a builder takes it, and QEMU runs the VM in software.
      requiredFeatures = lib.mkIf (!stdenv.hostPlatform.isx86_64) {
        kvm = false;
        nixos-test = false;
      };

      defaults = {
        environment.systemPackages = [ package ];

        # The test script runs as root, which would use the store directly.
        environment.variables.NIX_REMOTE = "daemon";

        # A build in the Nix sandbox has no network. A run of the driver is
        # outside the sandbox, and this cuts the VM off there too.
        virtualisation.restrictNetwork = true;

        # With no network, the default cache would only fail slowly.
        nix.settings.substituters = lib.mkForce [ ];

        # A consumer trusts the key of its cache. Nix still requires a signature.
        nix.settings.trusted-public-keys = [ publicKey ];

        # In software, a boot with one CPU can pass the test driver's limit.
        virtualisation.cores = 2;

        # Pointer authentication is slow in software.
        virtualisation.qemu.options = lib.mkIf stdenv.hostPlatform.isAarch64 [ "-cpu max,pauth=off" ];

        # nixpkgs lets the VM wait 300 seconds for its console, and then no shell
        # starts. Without that limit the test driver's wait alone ends a slow boot.
        systemd.settings.Manager.DefaultDeviceTimeoutSec = lib.mkForce "infinity";
      };

      _module.args = {
        inherit
          package
          nix-fast-build-upstream
          nix-fast-build-fixed
          nix-fast-build-upload-filter
          ;
        jobs = ./harness/jobs.nix;
        # A binary cache inside the VM, empty until a test uploads to it.
        inherit cache;
        # The address to upload to: Nix signs what it copies there.
        signingCache = "${cache}?secret-key=${secretKeyFile}";
      };
    };

  tests = lib.filterAttrs (
    file: type: type == "regular" && lib.hasSuffix ".nix" file && file != "default.nix"
  ) (builtins.readDir ./.);
in
lib.mapAttrs' (
  file: _: lib.nameValuePair "vm-${lib.removeSuffix ".nix" file}" (run (./. + "/${file}"))
) tests
