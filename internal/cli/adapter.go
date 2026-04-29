package cli

import (
	"path/filepath"
	"sort"

	"github.com/fab-oss/foundry/internal/adapter"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

// newAdapterCmd groups commands that introspect and modify foundry.yaml's
// adapter selection. The doc shows `fab adapter set <facade> <impl>` (elo_layers.md §9).
func newAdapterCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "adapter",
		Short: "List, set, and inspect adapter selections.",
	}
	cmd.AddCommand(newAdapterListCmd(), newAdapterSetCmd(), newAdapterAvailableCmd())
	return cmd
}

func newAdapterListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "Show the adapters currently selected in foundry.yaml.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			m, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(m.Spec.Adapters))
			}
			keys := make([]string, 0, len(m.Spec.Adapters))
			for k := range m.Spec.Adapters {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				logx.Info("%-15s %s", k, m.Spec.Adapters[k])
			}
			return nil
		},
	}
}

func newAdapterSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <facade> <implementation>",
		Short: "Select an adapter implementation in foundry.yaml.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			path := filepath.Join(root, foundry.ManifestFile)
			m, err := foundry.LoadManifest(path)
			if err != nil {
				return err
			}
			if m.Spec.Adapters == nil {
				m.Spec.Adapters = map[string]string{}
			}
			m.Spec.Adapters[args[0]] = args[1]
			if err := m.Save(path); err != nil {
				return err
			}
			logx.Info("Set adapters.%s = %s", args[0], args[1])
			return nil
		},
	}
}

func newAdapterAvailableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "available",
		Short: "List adapters registered with the running CLI.",
		RunE: func(cmd *cobra.Command, args []string) error {
			out := map[string][]string{}
			for _, f := range adapter.Default().Facades() {
				out[string(f)] = adapter.Default().Names(f)
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(out))
			}
			for _, f := range adapter.Default().Facades() {
				logx.Info("%s: %v", f, out[string(f)])
			}
			return nil
		},
	}
}
