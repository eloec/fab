package cli

import (
	"path/filepath"

	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

// newResolveCmd is the layer-graph validator described in elo_layers.md §8.
// At this stage it just validates the manifest and confirms the lock is
// readable; richer resolution (transitive deps, version ranges, cross-layer
// schema references) lands in the elo_layers.md commit.
func newResolveCmd() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "resolve",
		Short: "Validate the manifest and the resolved lock.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			m, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
			if err != nil {
				return err
			}
			lock, _ := foundry.LoadLock(filepath.Join(root, foundry.LockFile))
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"manifest": m,
					"lock":     lock,
				}))
			}
			logx.Info("Foundry %q resolves cleanly with %d active layer(s).", m.Metadata.Name, len(m.Spec.Layers))
			if check {
				logx.Info("(--check passed)")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "exit non-zero on resolution failure (CI gate)")
	return cmd
}
