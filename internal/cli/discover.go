package cli

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/fab-oss/foundry/internal/foundry"
)

// findFoundryRoot walks up from CWD looking for a foundry.yaml. Equivalent to
// `git rev-parse --show-toplevel` for a git repo. The FAB_ROOT env var
// short-circuits the walk for CI sandboxes (gaps.md raised this open question;
// we resolve it here in favour of nearest-ancestor with env override).
func findFoundryRoot() (string, error) {
	if env := os.Getenv("FAB_ROOT"); env != "" {
		return env, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	d := cwd
	for {
		if _, err := os.Stat(filepath.Join(d, foundry.ManifestFile)); err == nil {
			return d, nil
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", errors.New("no foundry.yaml found in current directory or any parent (run `fab init` first, or set FAB_ROOT)")
		}
		d = parent
	}
}
