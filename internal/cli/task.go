package cli

import (
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/internal/task"
	"github.com/spf13/cobra"
)

// newTaskCmd implements `fab task list` and `fab task run` from
// elo_tasks.md §4. Both shell out to `just` with the merged gen/justfile so
// behaviour matches a developer who runs `just` directly.
func newTaskCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "task", Short: "Run layer-contributed tasks (justfile recipes)."}
	cmd.AddCommand(newTaskListCmd(), newTaskRunCmd(), newTaskMergeCmd())
	return cmd
}

func newTaskListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List recipes from gen/justfile.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			recipes, err := task.List(root)
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(recipes))
			}
			for _, r := range recipes {
				logx.Info("%s", r)
			}
			return nil
		},
	}
}

func newTaskRunCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "run <recipe> [args...]",
		Short: "Run a recipe from gen/justfile.",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			return task.Run(root, args[0], args[1:])
		},
	}
}

func newTaskMergeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "merge",
		Short: "Regenerate gen/justfile from active layers.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			plan, err := layer.Resolver{Root: root}.Resolve()
			if err != nil {
				return err
			}
			if err := task.Merge(task.MergeOptions{Root: root, Plan: plan}); err != nil {
				return err
			}
			logx.Info("Wrote %s", task.GeneratedJustfile)
			return nil
		},
	}
}
