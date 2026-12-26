# Nix flake for building, testing, and developing ars.
# Provides the ars binary package, default app, Go development shell,
# build-and-test check, and nixfmt formatter across Linux and macOS targets.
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
      # Single source of truth shared with internal/cli via //go:embed.
      version = nixpkgs.lib.strings.trim (builtins.readFile ./internal/cli/version.txt);
      forAllSystems =
        f:
        nixpkgs.lib.genAttrs systems (
          system:
          let
            pkgs = nixpkgs.legacyPackages.${system};
            # Override nixpkgs go_1_27 (1.27.4) to 1.27.5 to resolve stdlib
            # vulnerabilities GO-2026-7038, GO-2026-7049, GO-2026-7051, GO-2026-7052.
            go = pkgs.go_1_27.overrideAttrs {
              version = "1.27.5";
              src = pkgs.fetchurl {
                url = "https://go.dev/dl/go1.27.5.src.tar.gz";
                hash = "sha256-cri6xmlmaxpycG8HA7q/iTbzFhg6/UzcR5rbKlmzR3k=";
              };
            };
          in
          f {
            inherit system pkgs go;
          }
        );
    in
    {
      packages = forAllSystems (
        { pkgs, go, ... }:
        let
          buildGoModule = pkgs.buildGoModule.override { inherit go; };
          ars = buildGoModule {
            pname = "ars";
            inherit version;
            src = self;
            # Hash of Go module dependencies (go.yaml.in/yaml/v3, github.com/yuin/goldmark).
            vendorHash = "sha256-frawx0ZMkxwRpMGVLF1fTIQlytIWZ6SJpf7DWx8K5lI=";
            subPackages = [ "cmd/ars" ];
            nativeCheckInputs = [ pkgs.git ];
            ldflags = [
              "-s"
              "-w"
              # Inject the flake version into internal/cli.Version at link time.
              "-X github.com/not-lucky/ars/internal/cli.Version=${version}"
            ];
            # Override the default checkPhase so all internal packages are tested,
            # not only subPackages (cmd/ars).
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
        { pkgs, go, ... }:
        {
          default = pkgs.mkShell {
            name = "ars-dev";
            packages = [
              go
            ]
            ++ (with pkgs; [
              gopls
              golangci-lint
              govulncheck
              gotools
              gotests
              gofumpt
              delve
              git
              nixfmt
            ]);
          };
        }
      );

      checks = forAllSystems (
        { system, ... }:
        {
          # Building the default package runs its checkPhase across all Go packages.
          build-and-test = self.packages.${system}.default;
        }
      );

      formatter = forAllSystems ({ pkgs, ... }: pkgs.nixfmt);
    };
}
