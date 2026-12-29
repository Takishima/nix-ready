# Jobs for a test to build inside the VM: `nix-build <this file> -A <name>`.
# A job runs the sandbox shell and nothing else, so the VM can build it with
# no network and nothing but its own system in the store.
let
  job =
    name: script:
    derivation {
      inherit name;
      system = builtins.currentSystem;
      builder = "/bin/sh";
      args = [
        "-c"
        script
      ];
    };
in
rec {
  hello = job "hello" "echo hello > $out";

  logs = job "logs" "echo a line of the log; echo logged > $out";

  fails = job "fails" "echo this job fails; exit 1";

  # Reads a terminal that nothing writes to, which takes no CPU, until SIGUSR1.
  lasts = job "lasts" "trap : USR1; read -r _ < /dev/ptmx; echo lasted > $out";

  dependency = job "dependency" "echo dependency > $out";
  dependent = job "dependent" "echo ${dependency} > $out";
}
