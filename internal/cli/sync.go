package cli

import (
	"fmt"
	"os"

	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

func newSyncCmd() *cobra.Command {
	var bundleURL, bundleRef string
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Clone the upstream bundle and link active layers.",
		Long:  "Implements elo_init.md §5 — clone bundle into .fab/cache/, symlink active layers, write foundry.lock.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return reportSyncError(err)
			}
			logx.Step("Syncing foundry at %s", root)

			lock, err := foundry.Syncer{
				Root: root,
				URL:  bundleURL,
				Ref:  bundleRef,
			}.Run(cmd.Context())
			if err != nil {
				return reportSyncError(err)
			}

			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"bundle": lock.Bundle,
					"layers": layerNames(lock),
				}))
			}
			logx.Info("Synced bundle %s @ %s", lock.Bundle.URL, shortRef(lock.Bundle.GitRef))
			for _, l := range lock.Bundle.Layers {
				logx.Info("  layer %s %s", l.Name, l.Version)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&bundleURL, "bundle-url", "", "override bundle URL (default: foundry-oss/foundry)")
	cmd.Flags().StringVar(&bundleRef, "bundle-ref", "", "override bundle ref/tag")
	return cmd
}

func reportSyncError(err error) error {
	if globalJSON {
		_ = jsonout.Write(os.Stdout, jsonout.Fail("SYNC_FAILED", err.Error(), &jsonout.Fix{
			Description: "Run `fab init <name>` first, or check network connectivity",
		}))
		return err
	}
	return fmt.Errorf("sync: %w", err)
}

func shortRef(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

func layerNames(lock *foundry.Lock) []string {
	if lock == nil || lock.Bundle == nil {
		return nil
	}
	out := make([]string, 0, len(lock.Bundle.Layers))
	for _, l := range lock.Bundle.Layers {
		out = append(out, l.Name)
	}
	return out
}
