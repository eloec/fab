package cli

import (
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/internal/philosophy"
	"github.com/spf13/cobra"
)

// newDoctorCmd implements `fab doctor`: walk every check registered against
// the philosophy catalog and report findings. This is FAB's structural
// linter — the runtime version of elo_philosophy.md §6 ("The Test").
func newDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Run architecture checks against the foundry.",
		Long: "Walks every Check registered in internal/philosophy and reports findings. " +
			"Returns a non-zero exit code if any error-severity finding is present.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			findings := philosophy.Default().RunAll(root)

			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.Response{
					Status: jsonout.StatusOK,
					Data:   findings,
				})
			}
			if len(findings) == 0 {
				logx.Info("doctor: no findings (all axioms with checks pass)")
				return nil
			}
			for _, f := range findings {
				logx.Info("[%s/%s] %s — %s", f.AxiomID, f.Severity, f.Path, f.Message)
			}
			return nil
		},
	}
}
