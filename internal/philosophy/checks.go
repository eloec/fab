package philosophy

import (
	"os"
	"path/filepath"
	"strings"
)

// Built-in checks live here. Other packages can register additional checks
// against existing axiom IDs via Catalog.RegisterCheck.
//
// We keep the checks deliberately narrow — they look at the foundry's on-disk
// state and emit findings. They never reach into the runtime. That makes them
// safe to run in CI without provisioning a database.

func init() {
	c := defaultCatalog
	c.RegisterCheck("A2", checkNoHandEditedGen)
	c.RegisterCheck("A8", checkGitignoreHasFabCache)
	c.RegisterCheck("A9", checkEscapeHatchDirsExist)
}

// checkNoHandEditedGen reports any file in gen/ that is marked with a
// "DO NOT EDIT" header missing — i.e. files we suspect have been hand-edited.
// At this stage we don't have generated content to inspect; the check is a
// placeholder that grows as the build pipeline lands. We still register it so
// `fab doctor` lists A2 with zero findings, which proves the wiring works.
func checkNoHandEditedGen(root string) []Finding {
	gen := filepath.Join(root, "gen")
	if _, err := os.Stat(gen); err != nil {
		return nil // no gen/ yet; nothing to check
	}
	var findings []Finding
	_ = filepath.Walk(gen, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if !looksGenerated(p) {
			return nil
		}
		// Heuristic: every generated file should mention "GENERATED" in the first 256 bytes.
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		buf := make([]byte, 256)
		n, _ := f.Read(buf)
		if !strings.Contains(strings.ToUpper(string(buf[:n])), "GENERATED") {
			findings = append(findings, Finding{
				AxiomID:  "A2",
				Severity: SeverityWarn,
				Path:     p,
				Message:  "file under gen/ does not declare itself GENERATED — it may have been hand-edited (A2)",
			})
		}
		return nil
	})
	return findings
}

func looksGenerated(p string) bool {
	switch filepath.Ext(p) {
	case ".go", ".py", ".ts", ".js", ".sql", ".proto", ".tf", ".yaml", ".yml":
		return true
	}
	return false
}

// checkGitignoreHasFabCache ensures .fab/ is gitignored — committing the cache
// would defeat the bundle model from elo_init.md. This is in the spirit of A8
// (secure / sane default) — gitignore covers a foot-gun.
func checkGitignoreHasFabCache(root string) []Finding {
	gi := filepath.Join(root, ".gitignore")
	b, err := os.ReadFile(gi)
	if err != nil {
		return []Finding{{
			AxiomID: "A8", Severity: SeverityWarn, Path: gi,
			Message: ".gitignore missing — `fab init` should have created one with .fab/ in it",
		}}
	}
	if !strings.Contains(string(b), ".fab/") {
		return []Finding{{
			AxiomID: "A8", Severity: SeverityError, Path: gi,
			Message: ".gitignore does not exclude .fab/ — bundle cache will be committed",
		}}
	}
	return nil
}

// checkEscapeHatchDirsExist confirms the escape-hatch table from A9 still has
// the directories it claims. Today this is shallow — we only verify that the
// override directory for Terraform exists once apps land. As `fab build`
// evolves it will be tightened.
func checkEscapeHatchDirsExist(root string) []Finding {
	// At this stage no apps exist, so there are no infra/apps/<name>/ dirs to
	// validate. The check is inert; once elo_apps lands, it grows.
	_ = root
	return nil
}
