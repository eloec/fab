// Package cli wires every fab subcommand into the cobra root.
//
// Layout: one command per file (init.go, sync.go, layer.go, upgrade.go, ...).
// The root command owns the global --json and --quiet flags so all subcommands
// share the same output discipline (elo_agentic.md §3 — every command supports
// --json).
package cli

import (
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/internal/version"
	"github.com/spf13/cobra"
)

var globalJSON bool
var globalQuiet bool

// NewRoot returns the top-level `fab` command with every subcommand attached.
func NewRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "fab",
		Short:         "FAB foundry CLI — composable software stacks (Yocto for SaaS).",
		Long:          "fab installs upstream layer bundles, scaffolds and resolves foundries, and drives the schema → ontology → OSDK → assembly pipeline.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version.String(),
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			logx.SetQuiet(globalQuiet)
		},
	}
	root.PersistentFlags().BoolVar(&globalJSON, "json", false, "emit machine-readable JSON output")
	root.PersistentFlags().BoolVarP(&globalQuiet, "quiet", "q", false, "suppress informational output")

	root.AddCommand(
		newInitCmd(),
		newSyncCmd(),
		newLayerCmd(),
		newUpgradeCmd(),
		newResolveCmd(),
		newDoctorCmd(),
		newSchemaCmd(),
		newAdapterCmd(),
		newBuildCmd(),
		newTaskCmd(),
		newMCPCmd(),
		newOSDKCmd(),     // elo_osdk.md — generate/status/list/deprecate/retire
		newPipelineCmd(), // elo_pipelines.md — run/status/show/replay
		newDeployCmd(),   // elo_apps.md §8 — deploy + promote
		newReleaseCmd(),  // elo_services.md §11 — SBOM release
		newAppCmd(),      // elo_apps.md §8 — show/add-resource
		newNewCmd(),      // elo_agentic.md §4 — scaffolds with CLAUDE.md
		newOAGCmd(),      // elo_oag.md §16 — embed/doctor/retriever
	)
	return root
}
