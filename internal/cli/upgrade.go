package cli

import (
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

// newUpgradeCmd is a thin wrapper over sync that re-clones HEAD of the bundle
// repo. A real implementation will check the registry for the latest release
// compatible with the manifest's version ranges (elo_init.md §8); for now we
// accept --ref and re-run the syncer.
func newUpgradeCmd() *cobra.Command {
	var ref string
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Bump the bundle pin to a new release.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			logx.Step("Upgrading bundle (ref=%s)", ref)
			_, err = foundry.Syncer{Root: root, Ref: ref}.Run(cmd.Context())
			if err != nil {
				return err
			}
			logx.Info("Upgrade complete. Review the new foundry.lock before committing.")
			return nil
		},
	}
	cmd.Flags().StringVar(&ref, "ref", "", "tag or branch to upgrade to (default: latest tag)")
	return cmd
}
