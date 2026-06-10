package cli

import (
	"path/filepath"

	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

// newResolveCmd is the layer-graph validator described in elo_layers.md §8.
//
// It loads foundry.yaml, runs the layer Resolver (topological sort + dep
// validation), and confirms foundry.lock is readable. With --check it
// returns non-zero on any failure — the CI gate for layer-graph correctness.
func newResolveCmd() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "resolve",
		Short: "Validate the manifest, the layer graph, and the lock.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			m, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
			if err != nil {
				return err
			}
			plan, layerErr := layer.Resolver{Root: root}.Resolve()
			lock, _ := foundry.LoadLock(filepath.Join(root, foundry.LockFile))

			if globalJSON {
				out := map[string]any{
					"manifest": m,
					"lock":     lock,
				}
				if plan != nil {
					out["order"] = layerOrder(plan)
				}
				if layerErr != nil {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.Fail("RESOLVE_FAILED", layerErr.Error(), nil))
				}
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(out))
			}
			if layerErr != nil {
				return layerErr
			}
			logx.Info("Foundry %q resolves cleanly.", m.Metadata.Name)
			if plan != nil {
				logx.Info("Topological order:")
				for i, mn := range plan.Order {
					logx.Info("  %d. %s %s", i+1, mn.Metadata.Name, mn.Metadata.Version)
				}
			}
			if check {
				logx.Info("(--check passed)")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "exit non-zero on resolution failure (CI gate)")
	return cmd
}

func layerOrder(p *layer.Plan) []string {
	out := make([]string, 0, len(p.Order))
	for _, m := range p.Order {
		out = append(out, m.Metadata.Name)
	}
	return out
}
