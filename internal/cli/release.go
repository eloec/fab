package cli

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/fab-oss/foundry/internal/build"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/internal/service"
	"github.com/spf13/cobra"
)

// newReleaseCmd implements `fab release --version <v>` (elo_services.md §11):
// build every assembly (dev-mode artifact generation), then emit the signed
// SBOM into dist/sbom-v<version>.yaml. --json prints the SBOM itself.
func newReleaseCmd() *cobra.Command {
	var version string
	cmd := &cobra.Command{
		Use:   "release",
		Short: "Build all assemblies and generate the release SBOM.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if version == "" {
				return fmt.Errorf("--version is required (e.g. fab release --version 1.3.0)")
			}
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			fm, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
			if err != nil {
				return err
			}
			lock, _ := foundry.LoadLock(filepath.Join(root, foundry.LockFile)) // optional — SBOM falls back to foundry.yaml
			assemblies, err := service.LoadAssemblies(root)
			if err != nil {
				return err
			}
			for _, a := range assemblies {
				if _, err := build.BuildAssembly(build.Options{
					Root:   root,
					Mode:   build.ModeDev,
					Schema: composerSchemaCompiler(),
				}, a.Metadata.Name); err != nil {
					return writeBuildError(cmd, err)
				}
			}

			// Ontology block: compose the snapshot the release runs against.
			var ont *service.SBOMOntology
			if snap, err := (layer.Composer{Root: root}).Compose(fm.Metadata.Name, version); err == nil {
				ont = &service.SBOMOntology{Name: snap.Name, Version: snap.Version, Digest: snap.Digest()}
			}

			path, sbom, err := service.Generate(root, service.GenerateInput{
				Version:    version,
				GitRef:     gitRef(root),
				Foundry:    fm,
				Lock:       lock,
				Assemblies: assemblies,
				Ontology:   ont,
			})
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(sbom))
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				rel = path
			}
			logx.Info("Released %s: %d assemblies, SBOM at %s (digest %s)",
				version, len(assemblies), rel, sbom.Digest())
			return nil
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "release version (required)")
	return cmd
}

// gitRef returns the current short commit SHA, or "" outside a git checkout.
func gitRef(root string) string {
	git, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	cmd := exec.Command(git, "rev-parse", "--short", "HEAD")
	cmd.Dir = root
	cmd.Stderr = nil
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
