# Jobs for a test to build inside the VM: `nix-build <this file> -A <name>`.
# A job runs the sandbox shell and nothing else, so the VM can build it with
# no network and nothing but its own system in the store.
{
  hello = derivation {
    name = "hello";
    system = builtins.currentSystem;
    builder = "/bin/sh";
    args = [
      "-c"
      "echo hello > $out"
    ];
  };
}
