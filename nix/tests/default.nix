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
        cache = "file:///var/lib/binary-cache";
      };
    };

  tests = lib.filterAttrs (
    file: type: type == "regular" && lib.hasSuffix ".nix" file && file != "default.nix"
  ) (builtins.readDir ./.);
in
lib.mapAttrs' (
  file: _: lib.nameValuePair "vm-${lib.removeSuffix ".nix" file}" (run (./. + "/${file}"))
) tests
