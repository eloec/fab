package cli

import (
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

// newSchemaCmd groups the schema commands described across elo_ontology.md
// and elo_layers.md: validate, compile, publish, tag, promote, list.
//
// validate runs the layer resolver + ontology Snapshot.Validate. compile
// composes a snapshot in-memory (richer publish/tag commands wire registry
// adapters in elo_build.md and elo_osdk.md commits).
func newSchemaCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "schema", Short: "Schema commands: validate, compile, publish."}
	cmd.AddCommand(newSchemaValidateCmd(), newSchemaCompileCmd())
	return cmd
}

func newSchemaValidateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Validate the merged ontology against all axioms with checks.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			snap, err := layer.Composer{Root: root}.Compose("local", "0.0.0-dev")
			if err != nil {
				if globalJSON {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.Fail("SCHEMA_INVALID", err.Error(), nil))
				}
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"objects": len(snap.ObjectTypes),
					"links":   len(snap.LinkTypes),
					"aspects": len(snap.Aspects),
					"actions": len(snap.ActionTypes),
				}))
			}
			logx.Info("schema validates: %d objects, %d links, %d aspects, %d actions",
				len(snap.ObjectTypes), len(snap.LinkTypes), len(snap.Aspects), len(snap.ActionTypes))
			return nil
		},
	}
}

func newSchemaCompileCmd() *cobra.Command {
	var name, version string
	cmd := &cobra.Command{
		Use:   "compile",
		Short: "Compose layers into an ontology snapshot.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			snap, err := layer.Composer{Root: root}.Compose(name, version)
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(snap))
			}
			logx.Info("Compiled snapshot %s:%s digest=%s", snap.Name, snap.Version, snap.Digest())
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "local", "ontology name")
	cmd.Flags().StringVar(&version, "version", "0.0.0-dev", "snapshot version")
	return cmd
}
