package cli

import (
	"fmt"
	"path/filepath"

	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

func newLayerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "layer",
		Short: "Manage layers in foundry.yaml.",
	}
	cmd.AddCommand(newLayerAddCmd(), newLayerListCmd(), newLayerRemoveCmd())
	return cmd
}

func newLayerAddCmd() *cobra.Command {
	var version string
	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Activate an additional official layer.",
		Args:  cobra.ExactArgs(1),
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
			name := args[0]
			for _, l := range m.Spec.Layers {
				if l.Name == name {
					return fmt.Errorf("layer %q is already active", name)
				}
			}
			if version == "" {
				version = ">=1.0.0, <2.0.0"
			}
			m.Spec.Layers = append(m.Spec.Layers, foundry.LayerSelection{Name: name, Version: version})
			if err := m.Save(path); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"added": name, "version": version}))
			}
			logx.Info("Added layer %s %s. Run `fab sync` to materialize it.", name, version)
			return nil
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "version range (default: >=1.0.0, <2.0.0)")
	return cmd
}

func newLayerListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List active layers.",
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
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(m.LayerNames()))
			}
			for _, l := range m.Spec.Layers {
				logx.Info("%-20s %s (official)", l.Name, l.Version)
			}
			for _, e := range m.Spec.External {
				logx.Info("%-20s %s (external: %s)", e.Name, e.Version, e.URL)
			}
			return nil
		},
	}
}

func newLayerRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <name>",
		Short: "Deactivate an official layer.",
		Args:  cobra.ExactArgs(1),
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
			name := args[0]
			if name == "meta-elo" {
				return fmt.Errorf("meta-elo is mandatory and cannot be removed")
			}
			out := m.Spec.Layers[:0]
			removed := false
			for _, l := range m.Spec.Layers {
				if l.Name == name {
					removed = true
					continue
				}
				out = append(out, l)
			}
			if !removed {
				return fmt.Errorf("layer %q not active", name)
			}
			m.Spec.Layers = out
			if err := m.Save(path); err != nil {
				return err
			}
			logx.Info("Removed layer %s. Run `fab sync` to drop the symlink.", name)
			return nil
		},
	}
}
