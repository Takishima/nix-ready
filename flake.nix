{
  description = "Tell a CI job whether a Nix build result is ready in its caches";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  nixConfig = {
    extra-substituters = [ "https://nix-ready.cachix.org" ];
    extra-trusted-public-keys = [
      "nix-ready.cachix.org-1:c1u7AZhzMJQTmjbNBmp1DWfO6lygpD2Aq02uOuY/RAM="
    ];
  };

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      eachSystem =
        f:
        nixpkgs.lib.genAttrs systems (
          system:
          f {
            pkgs = nixpkgs.legacyPackages.${system};
            package = self.packages.${system}.default;
            formatter = self.formatter.${system};
          }
        );
    in
    {
      packages = eachSystem (
        { pkgs, ... }:
        {
          default = pkgs.callPackage ./nix/package.nix { };
        }
      );

      devShells = eachSystem (
        {
          pkgs,
          package,
          formatter,
        }:
        {
          default = pkgs.mkShell {
            inputsFrom = [ package ];
            packages = [
              pkgs.gopls
              formatter
            ];
          };
        }
      );

      formatter = eachSystem (
        { pkgs, ... }:
        pkgs.treefmt.withConfig {
          runtimeInputs = [
            pkgs.nixfmt
            pkgs.go
          ];
          settings = {
            tree-root-file = "flake.nix";
            formatter.nixfmt = {
              command = "nixfmt";
              includes = [ "*.nix" ];
            };
            formatter.gofmt = {
              command = "gofmt";
              options = [ "-w" ];
              includes = [ "*.go" ];
            };
          };
        }
      );

      checks = eachSystem (
        {
          pkgs,
          package,
          formatter,
        }:
        {
          inherit package;
          formatting = pkgs.runCommand "formatting" { nativeBuildInputs = [ formatter ]; } ''
            cp -r ${self} tree
            chmod -R u+w tree
            cd tree
            treefmt --ci
            touch $out
          '';
        }
        // pkgs.callPackages ./nix/tests { inherit package; }
      );
    };
}
