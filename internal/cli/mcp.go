package cli

import (
	"path/filepath"

	"github.com/fab-oss/foundry/internal/agentic"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

// newMCPCmd implements `fab mcp <query>` — the CLI wrapper around the
// MCP-style state queries from elo_agentic.md §2. The HTTP transport (real
// MCP server) is a separate binary; this command is the in-process query
// surface so agents using the CLI directly get the same answers.
func newMCPCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "mcp", Short: "Agent-readable state queries (MCP)."}
	cmd.AddCommand(newMCPTypesCmd(), newMCPTypeCmd(), newMCPLayersGraphCmd(), newMCPDependentsCmd(), newMCPServeCmd())
	return cmd
}

func loadAgenticServer() (*agentic.Server, error) {
	root, err := findFoundryRoot()
	if err != nil {
		return nil, err
	}
	m, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
	if err != nil {
		return nil, err
	}
	plan, _ := layer.Resolver{Root: root}.Resolve()
	snap, _ := layer.Composer{Root: root}.ComposePlan(plan, m.Metadata.Name, "0.0.0-dev")
	return &agentic.Server{Manifest: m, Plan: plan, Snapshot: snap}, nil
}

func newMCPTypesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "types",
		Short: "List ObjectType names across active layers.",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadAgenticServer()
			if err != nil {
				return err
			}
			types := s.OntologyTypes()
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(types))
			}
			for _, t := range types {
				logx.Info("%s", t)
			}
			return nil
		},
	}
}

func newMCPTypeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "type <name>",
		Short: "Show full schema for one ObjectType.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadAgenticServer()
			if err != nil {
				return err
			}
			view := s.OntologyType(args[0])
			if view == nil {
				if globalJSON {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.Fail("NOT_FOUND", "type not in active ontology", nil))
				}
				logx.Warn("type %q not found", args[0])
				return nil
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(view))
			}
			logx.Info("name:    %s", view.Name)
			logx.Info("layer:   %s", view.Layer)
			for _, p := range view.Properties {
				logx.Info("property: %s %s", p.Name, p.Type)
			}
			return nil
		},
	}
}

func newMCPLayersGraphCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "layers-graph",
		Short: "Print the topological order of active layers.",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadAgenticServer()
			if err != nil {
				return err
			}
			graph := s.LayersGraph()
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(graph))
			}
			for _, n := range graph {
				logx.Info("%-20s %s deps=%v", n.Name, n.Version, n.DependsOn)
			}
			return nil
		},
	}
}

func newMCPDependentsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "dependents <layer>",
		Short: "Print transitive dependents of a layer.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadAgenticServer()
			if err != nil {
				return err
			}
			deps := s.LayersDependents(args[0])
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(deps))
			}
			for _, d := range deps {
				logx.Info("%s", d)
			}
			return nil
		},
	}
}
