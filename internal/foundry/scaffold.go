package foundry

import (
	"fmt"
	"os"
	"path/filepath"
)

// Scaffold creates the directory layout shown in elo_init.md §6.
//
// The result mirrors the directory tree from the doc: foundry.yaml,
// foundry.lock placeholder, layers/, schema/, apps/, assemblies/, deployments/,
// .gitignore (with .fab/), and a top-level CLAUDE.md so agents have context
// the moment the foundry is created.
func Scaffold(root, name string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", root, err)
	}

	// 1. foundry.yaml (the only file the FDE will edit before first sync)
	manifest := Default(name)
	if err := manifest.Save(filepath.Join(root, ManifestFile)); err != nil {
		return err
	}

	// 2. Empty foundry.lock placeholder — fab sync will populate it.
	if err := (&Lock{}).Save(filepath.Join(root, LockFile)); err != nil {
		return err
	}

	// 3. Standard subdirectories. Per elo_layers.md §10 these are the FDE's
	// world; everything else is platform.
	for _, d := range []string{"layers", "schema/objects", "schema/links",
		"schema/aspects", "schema/actions", "apps", "assemblies",
		"deployments", "pipelines", ".fab/cache"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			return fmt.Errorf("create %s: %w", d, err)
		}
	}

	// 4. .gitignore — .fab/ is managed by fab sync; dist/ holds built wheels.
	gitignore := "# Managed by fab — do not commit\n.fab/\ndist/\n"
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(gitignore), 0o644); err != nil {
		return err
	}

	// 5. CLAUDE.md — elo_agentic.md §5 requires one at every boundary.
	claude := scaffoldClaudeMD(name)
	if err := os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte(claude), 0o644); err != nil {
		return err
	}

	// 6. justfile — FDE-owned; imports gen/justfile once it exists.
	just := "# " + name + " — FDE-owned root justfile\n" +
		"# Recipes from active layers are merged into gen/justfile by `fab sync`.\n\n" +
		"default:\n    @just --list\n\n" +
		"# Uncomment after the first `fab sync`:\n" +
		"# import 'gen/justfile'\n"
	return os.WriteFile(filepath.Join(root, "justfile"), []byte(just), 0o644)
}

func scaffoldClaudeMD(name string) string {
	return "# " + name + "\n\n" +
		"This is a FAB foundry — a composable software stack assembled from FAB layers.\n\n" +
		"## What you are looking at\n\n" +
		"- `foundry.yaml` — layer selection and adapter choices. Edit this.\n" +
		"- `foundry.lock` — pinned bundle SHA + per-layer digests. Generated, committed, never hand-edited.\n" +
		"- `layers/meta-*` — official layers (symlinks into `.fab/cache/` after `fab sync`).\n" +
		"- `layers/<your-layer>/` — local layers, regular directories owned by this repo.\n" +
		"- `schema/`, `apps/`, `assemblies/`, `deployments/`, `pipelines/` — FDE-owned content.\n\n" +
		"## Common commands\n\n" +
		"- `fab sync` — pull the bundle and create symlinks for active layers.\n" +
		"- `fab layer add meta-<name>` — activate an additional official layer.\n" +
		"- `fab upgrade` — bump the bundle pin to the latest compatible release.\n" +
		"- `fab build <assembly>` — generate Terraform, k8s manifests, and OSDK packages.\n\n" +
		"## Do not\n\n" +
		"- Fork upstream layers. Use aspects/hooks/wrapping layers instead (see meta-elo CLAUDE.md).\n" +
		"- Edit anything inside `gen/` or `.fab/cache/` — both are regenerated.\n" +
		"- Hand-edit `foundry.lock`.\n"
}
