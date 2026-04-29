package cli

import (
	"fmt"
	"path/filepath"

	"github.com/fab-oss/foundry/internal/app"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

// newBuildCmd implements `fab build <app>` from elo_apps.md §8.
//
// At this stage the build pipeline is just app.yaml validation + Terraform/k8s
// generation. The full pipeline (proto codegen, OSDK regen, wheel/binary
// builds, sstate caching) lands in the elo_build.md commit.
func newBuildCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "build <app>",
		Short: "Generate infra and OSDK stubs for an app.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			fm, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
			if err != nil {
				return err
			}
			am, err := app.LoadFromAppDir(filepath.Join(root, "apps", args[0]))
			if err != nil {
				return err
			}

			active := map[string]bool{}
			for _, l := range fm.Spec.Layers {
				active[l.Name] = true
			}
			if errs := am.CheckLayerDependencies(active); len(errs) > 0 {
				if globalJSON {
					details := make([]string, 0, len(errs))
					for _, e := range errs {
						details = append(details, e.Error())
					}
					return jsonout.Write(cmd.OutOrStdout(), jsonout.Fail("MISSING_LAYER_DEPENDENCY", "app declares resources whose backing layers are not active", &jsonout.Fix{
						Description: fmt.Sprintf("Run `fab layer add` for: %v", details),
					}))
				}
				return errs[0]
			}

			gen := app.Generator{Root: root, BSP: fm.Spec.BSP, Adapters: fm.Spec.Adapters}
			if err := gen.Generate(am); err != nil {
				return err
			}
			logx.Info("Built %s — wrote infra/apps/%s/ and infra/k8s/apps/%s/", args[0], args[0], args[0])
			return nil
		},
	}
}
