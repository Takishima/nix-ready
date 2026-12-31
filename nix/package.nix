{
  lib,
  buildGoModule,
  versionCheckHook,
}:

buildGoModule (finalAttrs: {
  pname = "nix-ready";
  version = "0.1.0-dev";

  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      ../cmd
      ../internal
    ];
  };

  vendorHash = "sha256-egL8k8LVux6DaDL9tAm66TUx+n7nhOojXt453AKLFeo=";

  ldflags = [
    "-s"
    "-w"
    "-X main.version=${finalAttrs.version}"
  ];

  doInstallCheck = true;
  nativeInstallCheckInputs = [ versionCheckHook ];

  meta = {
    description = "Tell a CI job whether a Nix build result is ready in its caches";
    homepage = "https://github.com/Takishima/nix-ready";
    license = lib.licenses.mit;
    mainProgram = "nix-ready";
    platforms = lib.platforms.linux;
  };
})
