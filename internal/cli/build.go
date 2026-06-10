package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/fab-oss/foundry/internal/app"
	"github.com/fab-oss/foundry/internal/build"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

// newBuildCmd implements `fab build <target>` for both targets:
//
//   - apps (elo_apps.md §8): app.yaml validation + layer gate + Terraform/k8s
//     generation;
//   - assemblies (elo_build.md §11): the full pipeline — resolve check,
//     per-layer sstate, schema compile, go build, entrypoint + Dockerfile +
//     routing ConfigMap generation, optional --push.
func newBuildCmd() *cobra.Command {
	var modeFlag string
	var push bool
	cmd := &cobra.Command{
		Use:   "build <app|assembly>",
		Short: "Build an app's infra artifacts or an assembly's deployable package.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			name := args[0]
			mode, err := build.ParseMode(modeFlag)
			if err != nil {
				return writeBuildError(cmd, err)
			}
			if _, statErr := os.Stat(filepath.Join(root, "apps", name, app.ManifestFile)); statErr == nil {
				return buildApp(cmd, root, name)
			}
			if _, statErr := os.Stat(filepath.Join(root, "assemblies", name+".yaml")); statErr == nil {
				return buildAssembly(cmd, root, name, mode, push)
			}
			return writeBuildError(cmd, &build.Error{
				Code:           "UNKNOWN_TARGET",
				Message:        fmt.Sprintf("%q is neither apps/%s/app.yaml nor assemblies/%s.yaml", name, name, name),
				FixDescription: "create the app or assembly manifest, or check the name",
			})
		},
	}
	cmd.Flags().StringVar(&modeFlag, "mode", "dev", "build mode: dev | prod")
	cmd.Flags().BoolVar(&push, "push", false, "build and push the assembly image (requires docker buildx)")
	return cmd
}

// buildApp is the app branch: layer-dependency gate, then artifact generation.
func buildApp(cmd *cobra.Command, root, name string) error {
	fm, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
	if err != nil {
		return err
	}
	am, err := app.LoadFromAppDir(filepath.Join(root, "apps", name))
	if err != nil {
		return err
	}
	if err := checkAppLayerGate(cmd, fm, am); err != nil {
		return err
	}
	gen := app.Generator{Root: root, BSP: fm.Spec.BSP, Adapters: fm.Spec.Adapters}
	if err := gen.Generate(am); err != nil {
		return err
	}
	if globalJSON {
		return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
			"app":     name,
			"outputs": []string{"infra/apps/" + name + "/", "infra/k8s/apps/" + name + "/"},
		}))
	}
	logx.Info("Built %s — wrote infra/apps/%s/ and infra/k8s/apps/%s/", name, name, name)
	return nil
}

// checkAppLayerGate runs the elo_apps.md §6 gate: every declared resource
// type must have its backing layer active in foundry.yaml. With --json the
// failure is the MISSING_LAYER_DEPENDENCY structured error from
// elo_agentic.md §3.
func checkAppLayerGate(cmd *cobra.Command, fm *foundry.Manifest, am *app.Manifest) error {
	active := map[string]bool{}
	for _, l := range fm.Spec.Layers {
		active[l.Name] = true
	}
	for _, e := range fm.Spec.External {
		active[e.Name] = true
	}
	errs := am.CheckLayerDependencies(active)
	if len(errs) == 0 {
		return nil
	}
	if globalJSON {
		details := make([]string, 0, len(errs))
		for _, e := range errs {
			details = append(details, e.Error())
		}
		_ = jsonout.Write(cmd.OutOrStdout(), jsonout.Fail("MISSING_LAYER_DEPENDENCY",
			"app declares resources whose backing layers are not active", &jsonout.Fix{
				Command:     "fab layer add <layer>",
				Description: fmt.Sprintf("Run `fab layer add` for: %v", details),
			}))
	}
	return errs[0]
}

// buildAssembly is the assembly branch: the §11 pipeline, with the schema
// compiler hook bound to the layer composer (the orchestrator binding).
func buildAssembly(cmd *cobra.Command, root, name string, mode build.Mode, push bool) error {
	res, err := build.BuildAssembly(build.Options{
		Root:   root,
		Mode:   mode,
		Push:   push,
		Schema: composerSchemaCompiler(),
	}, name)
	if err != nil {
		return writeBuildError(cmd, err)
	}
	if globalJSON {
		return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(res))
	}
	for _, s := range res.Steps {
		logx.Step("%-16s %s %s", s.Name, s.Status, s.Detail)
	}
	logx.Info("Built assembly %s (mode=%s, cache=%v)", name, mode, res.CacheHit)
	return nil
}

// composerSchemaCompiler binds the build pipeline's SchemaCompiler hook to
// the layer composer — `fab schema compile` in-process.
func composerSchemaCompiler() build.SchemaCompiler {
	return func(root string) error {
		_, err := layer.Composer{Root: root}.Compose("local", "0.0.0-dev")
		return err
	}
}

// writeBuildError maps a structured *build.Error onto the agent-readable
// jsonout envelope (elo_agentic.md §3); plain errors pass through.
func writeBuildError(cmd *cobra.Command, err error) error {
	var be *build.Error
	if globalJSON && errors.As(err, &be) {
		_ = jsonout.Write(cmd.OutOrStdout(), jsonout.Fail(be.Code, be.Message, &jsonout.Fix{
			Command:     be.FixCommand,
			Description: be.FixDescription,
		}))
	}
	return err
}
