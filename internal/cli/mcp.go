package cli

import (
	"path/filepath"

	"github.com/fab-oss/foundry/internal/agentic"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/spf13/cobra"
)

// newMCPCmd implements `fab mcp <query>` — the CLI wrapper around the
// MCP-style state queries from elo_agentic.md §2. The HTTP transport (real
// MCP server) is a separate binary; this command is the in-process query
// surface so agents using the CLI directly get the same answers.
func newMCPCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "mcp", Short: "Agent-readable state queries (MCP)."}
	cmd.AddCommand(
		newMCPTypesCmd(), newMCPTypeCmd(), newMCPProvidersCmd(),
		newMCPLayersGraphCmd(), newMCPDependentsCmd(),
		newMCPAssembliesCmd(), newMCPContainsCmd(),
		newMCPBuildStatusCmd(), newMCPBuildErrorsCmd(),
		newMCPRetrieversCmd(),
		newMCPServeCmd(),
	)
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
	// Plan/snapshot failures degrade gracefully: file-backed queries
	// (assemblies, build state) still answer when the layer graph is broken —
	// that is exactly when an agent needs them.
	plan, _ := layer.Resolver{Root: root}.Resolve()
	var snap *ontology.Snapshot
	if plan != nil {
		snap, _ = layer.Composer{Root: root}.ComposePlan(plan, m.Metadata.Name, "0.0.0-dev")
	}
	return &agentic.Server{Root: root, Manifest: m, Plan: plan, Snapshot: snap}, nil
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

func newMCPProvidersCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "providers <type>",
		Short: "List the layers contributing to one ObjectType.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadAgenticServer()
			if err != nil {
				return err
			}
			providers := s.OntologyProviders(args[0])
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(providers))
			}
			for _, p := range providers {
				logx.Info("%s", p)
			}
			return nil
		},
	}
}

func newMCPAssembliesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "assemblies",
		Short: "Show which services run in which assembly.",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadAgenticServer()
			if err != nil {
				return err
			}
			topo, err := s.AssembliesTopology()
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(topo))
			}
			for _, a := range topo {
				logx.Info("%-20s %-12s services=%v workers=%v functions=%v", a.Name, a.Type, a.Services, a.Workers, a.Functions)
			}
			return nil
		},
	}
}

func newMCPContainsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "contains <service>",
		Short: "Show which assemblies run a service, worker, or function.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadAgenticServer()
			if err != nil {
				return err
			}
			names, err := s.AssembliesContains(args[0])
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(names))
			}
			for _, n := range names {
				logx.Info("%s", n)
			}
			return nil
		},
	}
}

func newMCPBuildStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "build-status",
		Short: "Report which layers need rebuilding (content hash vs sstate).",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadAgenticServer()
			if err != nil {
				return err
			}
			status := s.BuildStatus()
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(status))
			}
			for _, st := range status {
				logx.Info("%-20s stale=%-5v %s", st.Layer, st.Stale, st.Reason)
			}
			return nil
		},
	}
}

func newMCPBuildErrorsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "build-errors",
		Short: "Show the structured errors from the last build.",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadAgenticServer()
			if err != nil {
				return err
			}
			errs, err := s.BuildErrors()
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(errs))
			}
			if len(errs) == 0 {
				logx.Info("no build errors recorded")
				return nil
			}
			for _, e := range errs {
				logx.Info("%s: %s", e.Code, e.Message)
				if e.Fix != nil && e.Fix.Command != "" {
					logx.Info("  fix: %s", e.Fix.Command)
				}
			}
			return nil
		},
	}
}

// newMCPRetrieversCmd implements `fab mcp retrievers` — the oag.retrievers()
// query from elo_oag.md §14: which retrievers exist and what they return,
// readable from declarations alone.
func newMCPRetrieversCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "retrievers",
		Short: "List declared OAG retrievers and their surfaces.",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadAgenticServer()
			if err != nil {
				return err
			}
			views := s.OAGRetrievers()
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(views))
			}
			for _, v := range views {
				logx.Info("%-24s objects=%v semantic=%s lexical=%s fusion=%s returns=%v",
					v.Name, v.Objects, v.Semantic, v.Lexical, v.Fusion, v.Returns)
			}
			if len(views) == 0 {
				logx.Info("no retrievers declared")
			}
			return nil
		},
	}
}
