package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

func newInitCmd() *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:   "init <name>",
		Short: "Scaffold a new foundry repository.",
		Long: "Create a new foundry directory at <name> (or --dir) with foundry.yaml, " +
			"foundry.lock, and the standard subdirectories described in elo_init.md §6.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			root := dir
			if root == "" {
				root = name
			}
			abs, err := filepath.Abs(root)
			if err != nil {
				return err
			}
			if exists, err := dirNonEmpty(abs); err != nil {
				return err
			} else if exists {
				return reportInitError(abs, errors.New("directory exists and is not empty"))
			}
			if err := foundry.Scaffold(abs, name); err != nil {
				return reportInitError(abs, err)
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"name": name,
					"path": abs,
				}))
			}
			logx.Info("Scaffolded foundry %q at %s", name, abs)
			logx.Info("Next: cd %s && fab sync", filepath.Base(abs))
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "target directory (default: <name>)")
	return cmd
}

func dirNonEmpty(p string) (bool, error) {
	entries, err := os.ReadDir(p)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return len(entries) > 0, nil
}

func reportInitError(path string, err error) error {
	if globalJSON {
		_ = jsonout.Write(os.Stdout, jsonout.Fail("INIT_FAILED", err.Error(), &jsonout.Fix{
			Description: "Choose a fresh directory or pass --dir <empty-dir>",
		}))
		return err
	}
	return fmt.Errorf("init %s: %w", path, err)
}
