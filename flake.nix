{
  description = "ars — local-first skill manager for AI coding agents";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems =
        f:
        nixpkgs.lib.genAttrs systems (
          system:
          f {
            inherit system;
            pkgs = nixpkgs.legacyPackages.${system};
          }
        );
    in
    {
      packages = forAllSystems (
        { pkgs, ... }:
        let
          version = "0.1.0-dev";
          ars = pkgs.buildGoModule {
            pname = "ars";
            inherit version;
            src = self;
            vendorHash = null;
            subPackages = [ "cmd/ars" ];
            ldflags = [
              "-s"
              "-w"
              "-X ars/internal/cli.Version=${version}"
            ];
            checkPhase = ''
              runHook preCheck
              go test -v ./...
              runHook postCheck
            '';
            meta = with pkgs.lib; {
              description = "Local-first skill manager for AI coding agents";
              mainProgram = "ars";
            };
          };
        in
        {
          inherit ars;
          default = ars;
        }
      );

      apps = forAllSystems (
        { system, ... }:
        {
          default = {
            type = "app";
            program = "${self.packages.${system}.default}/bin/ars";
            meta.description = "Local-first skill manager for AI coding agents";
          };
        }
      );

      devShells = forAllSystems (
        { pkgs, ... }:
        {
          default = pkgs.mkShell {
            name = "ars-dev";
            packages = with pkgs; [
              go
              gopls
              golangci-lint
              govulncheck
              gotools
              gotests
              gofumpt
              delve
              git
              nixfmt
            ];
          };
        }
      );

      checks = forAllSystems (
        { system, ... }:
        {
          build-and-test = self.packages.${system}.default;
        }
      );

      formatter = forAllSystems ({ pkgs, ... }: pkgs.nixfmt);
    };
}
