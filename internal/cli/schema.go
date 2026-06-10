package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/fab-oss/foundry/internal/compiler"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// newSchemaCmd groups the schema lifecycle (elo_ontology.md §8–§9):
//
//	validate → compile → generate → diff → migrate → publish → tag →
//	promote → rollback → list → compat → pull
//
// The registry behind publish/tag/promote/rollback is the persistent
// FileRegistry at .fab/registry — git stays the source of truth (A1); the
// registry is derived state.
func newSchemaCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "schema", Short: "Schema lifecycle: validate, compile, generate, migrate, publish, promote."}
	cmd.AddCommand(
		newSchemaValidateCmd(),
		newSchemaCompileCmd(),
		newSchemaGenerateCmd(),
		newSchemaDiffCmd(),
		newSchemaMigrateCmd(),
		newSchemaPublishCmd(),
		newSchemaTagCmd(),
		newSchemaPromoteCmd(),
		newSchemaRollbackCmd(),
		newSchemaListCmd(),
		newSchemaCompatCmd(),
		newSchemaPullCmd(),
	)
	return cmd
}

// ---- shared helpers ----

// ontologyName reads metadata.name from foundry.yaml; "local" when absent so
// bare schema dirs still work.
func ontologyName(root string) string {
	m, err := foundry.LoadManifest(filepath.Join(root, "foundry.yaml"))
	if err != nil || m.Metadata.Name == "" {
		return "local"
	}
	return m.Metadata.Name
}

func openRegistry(root string) *ontology.FileRegistry {
	return ontology.NewFileRegistry(filepath.Join(root, ".fab", "registry"))
}

func composeCurrent(root, version string) (*ontology.Snapshot, error) {
	return layer.Composer{Root: root}.Compose(ontologyName(root), version)
}

// resolveRef loads a snapshot by version or tag from the registry.
func resolveRef(reg *ontology.FileRegistry, name, ref string) (*ontology.Snapshot, error) {
	if s, err := reg.GetVersion(context.Background(), name, ref); err == nil {
		return s, nil
	}
	return reg.Resolve(context.Background(), name, ref)
}

// appBinds reads apps/*/app.yaml bind declarations for compat reporting.
// Parsed locally so the schema command does not depend on the app package's
// evolving surface.
func appBinds(root string) compiler.AppBinds {
	out := compiler.AppBinds{}
	entries, err := os.ReadDir(filepath.Join(root, "apps"))
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, "apps", e.Name(), "app.yaml"))
		if err != nil {
			continue
		}
		var doc struct {
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Spec struct {
				Binds struct {
					Reads  []string `yaml:"reads"`
					Writes []string `yaml:"writes"`
				} `yaml:"binds"`
			} `yaml:"spec"`
		}
		if yaml.Unmarshal(b, &doc) != nil {
			continue
		}
		name := doc.Metadata.Name
		if name == "" {
			name = e.Name()
		}
		seen := map[string]bool{}
		for _, t := range append(doc.Spec.Binds.Reads, doc.Spec.Binds.Writes...) {
			if !seen[t] {
				out[name] = append(out[name], t)
				seen[t] = true
			}
		}
	}
	return out
}

// ---- commands ----

func newSchemaValidateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Validate the merged ontology: references, cascade safety, function ownership, OAG invariants.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			snap, err := composeCurrent(root, "0.0.0-dev")
			if err != nil {
				if globalJSON {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.Fail("SCHEMA_INVALID", err.Error(), nil))
				}
				return err
			}
			findings := compiler.ValidateDeep(snap)
			if globalJSON {
				payload := map[string]any{
					"objects": len(snap.ObjectTypes), "links": len(snap.LinkTypes),
					"aspects": len(snap.Aspects), "actions": len(snap.ActionTypes),
					"retrievers": len(snap.Retrievers), "findings": findings,
				}
				if compiler.HasErrors(findings) {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.FailDetails("SCHEMA_INVALID",
						"deep validation found errors", nil, map[string]any{"findings": findings}))
				}
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(payload))
			}
			for _, f := range findings {
				logx.Info("%s %s: %s", strings.ToUpper(f.Severity), f.Code, f.Message)
			}
			if compiler.HasErrors(findings) {
				return fmt.Errorf("schema validation failed with %d findings", len(findings))
			}
			logx.Info("schema validates: %d objects, %d links, %d aspects, %d actions, %d retrievers",
				len(snap.ObjectTypes), len(snap.LinkTypes), len(snap.Aspects), len(snap.ActionTypes), len(snap.Retrievers))
			return nil
		},
	}
}

func newSchemaCompileCmd() *cobra.Command {
	var version string
	cmd := &cobra.Command{
		Use:   "compile",
		Short: "Compose layers into an ontology snapshot and write it under .fab/snapshots/.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			snap, err := composeCurrent(root, version)
			if err != nil {
				return err
			}
			dir := filepath.Join(root, ".fab", "snapshots")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			b, err := snap.MarshalJSON()
			if err != nil {
				return err
			}
			path := filepath.Join(dir, version+".json")
			if err := os.WriteFile(path, b, 0o644); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"snapshot": path, "digest": snap.Digest(),
				}))
			}
			logx.Info("Compiled snapshot %s:%s digest=%s → %s", snap.Name, snap.Version, snap.Digest(), path)
			return nil
		},
	}
	cmd.Flags().StringVar(&version, "version", "0.0.0-dev", "snapshot version")
	return cmd
}

func newSchemaGenerateCmd() *cobra.Command {
	var version string
	cmd := &cobra.Command{
		Use:   "generate",
		Short: "Generate SQL DDL, proto contracts, and compiled query modules into gen/ (A2 — never hand-edited).",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			snap, err := composeCurrent(root, version)
			if err != nil {
				return err
			}
			files, err := writeGenerated(root, snap)
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"generated": files}))
			}
			for _, f := range files {
				logx.Info("generated %s", f)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&version, "version", "0.0.0-dev", "snapshot version")
	return cmd
}

// writeGenerated emits every compiler artifact for a snapshot.
func writeGenerated(root string, snap *ontology.Snapshot) ([]string, error) {
	queries, err := compiler.CompileQueries(snap)
	if err != nil {
		return nil, err
	}
	outputs := map[string]string{
		filepath.Join("gen", "sql", "objects.sql"):                            compiler.GenerateDDL(snap),
		filepath.Join("gen", "sql", "registry.sql"):                           compiler.RegistryDDL(),
		filepath.Join("gen", "proto", compiler.TableName(snap.Name)+".proto"): compiler.GenerateProto(snap),
	}
	var files []string
	for rel, content := range outputs {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return nil, err
		}
		files = append(files, rel)
	}
	// Query module: one JSON map per version, the artifact the OSDK runtime
	// loads by key (elo_osdk.md §5).
	qpath := filepath.Join(root, "gen", "queries", snap.Version+".json")
	if err := os.MkdirAll(filepath.Dir(qpath), 0o755); err != nil {
		return nil, err
	}
	var qb strings.Builder
	qb.WriteString("{\n")
	keys := make([]string, 0, len(queries))
	for k := range queries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		comma := ","
		if i == len(keys)-1 {
			comma = ""
		}
		fmt.Fprintf(&qb, "  %q: %q%s\n", k, queries[k], comma)
	}
	qb.WriteString("}\n")
	if err := os.WriteFile(qpath, []byte(qb.String()), 0o644); err != nil {
		return nil, err
	}
	files = append(files, filepath.Join("gen", "queries", snap.Version+".json"))
	sort.Strings(files)
	return files, nil
}

func newSchemaDiffCmd() *cobra.Command {
	var base string
	cmd := &cobra.Command{
		Use:   "diff",
		Short: "Classify schema changes against a published version or tag (elo_ontology.md §9).",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			reg := openRegistry(root)
			name := ontologyName(root)
			baseSnap, err := resolveRef(reg, name, base)
			if err != nil {
				return failf(cmd, "UNKNOWN_BASE", fmt.Sprintf("base %q is not a published version or tag", base),
					"fab schema publish --version <v>", "publish a baseline snapshot first")
			}
			head, err := composeCurrent(root, "HEAD")
			if err != nil {
				return err
			}
			changes := compiler.Diff(baseSnap, head)
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"base": baseSnap.Version, "changes": changes, "breaking": compiler.HasBreaking(changes),
				}))
			}
			for _, c := range changes {
				logx.Info("%s: %s", c.Class, c.Description)
			}
			if len(changes) == 0 {
				logx.Info("no schema changes against %s", baseSnap.Version)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&base, "base", "prod", "published version or tag to diff against")
	return cmd
}

func newSchemaMigrateCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "migrate", Short: "Generate and apply SQL migrations (A2 — generated, never hand-edited)."}
	cmd.AddCommand(newSchemaMigrateDiffCmd(), newSchemaMigrateApplyCmd())
	return cmd
}

func newSchemaMigrateDiffCmd() *cobra.Command {
	var base, slug string
	cmd := &cobra.Command{
		Use:   "diff",
		Short: "Write classified migration SQL into schema/migrations/<layer>/.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			reg := openRegistry(root)
			name := ontologyName(root)
			baseSnap, err := resolveRef(reg, name, base)
			if err != nil {
				// First migration: diff against an empty snapshot so the
				// initial DDL lands as 0001_initial.
				baseSnap = &ontology.Snapshot{Name: name, Version: "0.0.0"}
				if slug == "" {
					slug = "initial"
				}
			}
			if slug == "" {
				slug = "schema_change"
			}
			head, err := composeCurrent(root, "HEAD")
			if err != nil {
				return err
			}
			changes := compiler.Diff(baseSnap, head)
			files, err := compiler.WriteMigrations(filepath.Join(root, "schema", "migrations"), slug, changes)
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"migrations": files, "breaking": compiler.HasBreaking(changes), "changes": changes,
				}))
			}
			for _, f := range files {
				logx.Info("wrote %s", f)
			}
			if len(files) == 0 {
				logx.Info("no migration needed")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&base, "base", "prod", "published version or tag to diff against")
	cmd.Flags().StringVar(&slug, "slug", "", "migration file slug")
	return cmd
}

func newSchemaMigrateApplyCmd() *cobra.Command {
	var dbURL string
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Apply pending migrations (psql when --db-url is set; otherwise records intent).",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			dir := filepath.Join(root, "schema", "migrations")
			var pending []string
			applied := readAppliedMigrations(root)
			filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() && strings.HasSuffix(p, ".sql") && !applied[p] {
					pending = append(pending, p)
				}
				return nil
			})
			sort.Strings(pending)
			if dryRun {
				if globalJSON {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"pending": pending}))
				}
				for _, p := range pending {
					logx.Info("pending: %s", p)
				}
				return nil
			}
			for _, p := range pending {
				if dbURL != "" {
					psql, err := exec.LookPath("psql")
					if err != nil {
						return failf(cmd, "PSQL_NOT_FOUND", "psql binary is required to apply against --db-url",
							"apt install postgresql-client", "install the PostgreSQL client tools")
					}
					out, err := exec.Command(psql, dbURL, "-v", "ON_ERROR_STOP=1", "-f", p).CombinedOutput()
					if err != nil {
						return fmt.Errorf("apply %s: %v\n%s", p, err, out)
					}
				}
				applied[p] = true
			}
			if err := writeAppliedMigrations(root, applied); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"applied": pending}))
			}
			for _, p := range pending {
				logx.Info("applied %s", p)
			}
			if dbURL == "" && len(pending) > 0 {
				logx.Info("no --db-url given: migrations recorded as applied for the in-process dev store")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection URL (uses psql)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "list pending migrations without applying")
	return cmd
}

func readAppliedMigrations(root string) map[string]bool {
	out := map[string]bool{}
	b, err := os.ReadFile(filepath.Join(root, ".fab", "migrations-applied.txt"))
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out[line] = true
		}
	}
	return out
}

func writeAppliedMigrations(root string, applied map[string]bool) error {
	if err := os.MkdirAll(filepath.Join(root, ".fab"), 0o755); err != nil {
		return err
	}
	keys := make([]string, 0, len(applied))
	for k := range applied {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return os.WriteFile(filepath.Join(root, ".fab", "migrations-applied.txt"),
		[]byte(strings.Join(keys, "\n")+"\n"), 0o644)
}

func newSchemaPublishCmd() *cobra.Command {
	var version, gitRef string
	cmd := &cobra.Command{
		Use:   "publish",
		Short: "Publish an immutable, versioned snapshot to the registry (elo_ontology.md §8).",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			if version == "" {
				return failf(cmd, "MISSING_VERSION", "publish requires --version",
					"fab schema publish --version 1.0.0", "pick a semver for this snapshot")
			}
			snap, err := composeCurrent(root, version)
			if err != nil {
				return err
			}
			if findings := compiler.ValidateDeep(snap); compiler.HasErrors(findings) {
				if globalJSON {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.FailDetails("SCHEMA_INVALID",
						"publish blocked by validation errors", nil, map[string]any{"findings": findings}))
				}
				for _, f := range findings {
					logx.Info("%s %s: %s", strings.ToUpper(f.Severity), f.Code, f.Message)
				}
				return fmt.Errorf("publish blocked by validation errors")
			}
			snap.GitRef = gitRef
			reg := openRegistry(root)
			if err := reg.Publish(context.Background(), snap); err != nil {
				return err
			}
			// Compile and store the version-pinned query module — A7: queries
			// are compiled at publish time, not constructed at request time.
			queries, err := compiler.CompileQueries(snap)
			if err != nil {
				return err
			}
			if err := reg.SetCompiledQueries(snap.Name, version, queries); err != nil {
				return err
			}
			if _, err := writeGenerated(root, snap); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"name": snap.Name, "version": version, "digest": snap.Digest(),
					"compiled_queries": len(queries),
				}))
			}
			logx.Info("published %s:%s digest=%s (%d compiled queries)", snap.Name, version, snap.Digest(), len(queries))
			return nil
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "semver for the snapshot (required)")
	cmd.Flags().StringVar(&gitRef, "git-ref", "", "commit SHA this snapshot was built from")
	return cmd
}

func newSchemaTagCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tag <tag> <version>",
		Short: "Point an environment tag at a published version.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			reg := openRegistry(root)
			name := ontologyName(root)
			if err := reg.Tag(context.Background(), name, args[0], args[1]); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"tag": args[0], "version": args[1]}))
			}
			logx.Info("tag %q → %s:%s", args[0], name, args[1])
			return nil
		},
	}
}

func newSchemaPromoteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "promote <from-tag> <to-tag>",
		Short: "Atomically point <to-tag> at <from-tag>'s version (elo_ontology.md §8).",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			reg := openRegistry(root)
			name := ontologyName(root)
			version, err := reg.Promote(context.Background(), name, args[0], args[1])
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"from": args[0], "to": args[1], "version": version,
				}))
			}
			logx.Info("promoted: %q now points at %s:%s", args[1], name, version)
			return nil
		},
	}
}

func newSchemaRollbackCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rollback <tag>",
		Short: "Revert a tag to its previous version.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			reg := openRegistry(root)
			name := ontologyName(root)
			version, err := reg.Rollback(context.Background(), name, args[0])
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"tag": args[0], "version": version}))
			}
			logx.Info("rolled back: %q now points at %s:%s", args[0], name, version)
			return nil
		},
	}
}

func newSchemaListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List published snapshots and their tags.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			reg := openRegistry(root)
			name := ontologyName(root)
			snaps, err := reg.List(context.Background(), name)
			if err != nil {
				return err
			}
			tags := reg.TagsFor(name)
			tagByVersion := map[string][]string{}
			for tag, v := range tags {
				tagByVersion[v] = append(tagByVersion[v], tag)
			}
			type row struct {
				Version string   `json:"version"`
				Tags    []string `json:"tags,omitempty"`
				GitRef  string   `json:"git_ref,omitempty"`
				Status  string   `json:"status"`
			}
			var rows []row
			for _, s := range snaps {
				status := "published"
				if st, ok := reg.Lifecycle(name, s.Version); ok {
					status = st.Status
				}
				sort.Strings(tagByVersion[s.Version])
				rows = append(rows, row{Version: s.Version, Tags: tagByVersion[s.Version], GitRef: s.GitRef, Status: status})
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"name": name, "snapshots": rows}))
			}
			for _, r := range rows {
				logx.Info("%s:%-10s %-18s %-10s git:%s", name, r.Version, strings.Join(r.Tags, ","), r.Status, r.GitRef)
			}
			if len(rows) == 0 {
				logx.Info("no published snapshots — run `fab schema publish --version <v>`")
			}
			return nil
		},
	}
}

func newSchemaCompatCmd() *cobra.Command {
	var base, head string
	var assert bool
	cmd := &cobra.Command{
		Use:   "compat",
		Short: "Breaking-change report between two snapshots (elo_testing.md §7 — the CI gate).",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			reg := openRegistry(root)
			name := ontologyName(root)
			baseSnap, err := resolveRef(reg, name, base)
			if err != nil {
				return failf(cmd, "UNKNOWN_BASE", fmt.Sprintf("base %q is not a published version or tag", base),
					"fab schema publish --version <v>", "publish a baseline snapshot first")
			}
			var headSnap *ontology.Snapshot
			if head == "" {
				headSnap, err = composeCurrent(root, "HEAD")
			} else {
				headSnap, err = resolveRef(reg, name, head)
			}
			if err != nil {
				return err
			}
			report := compiler.Compat(baseSnap, headSnap, appBinds(root))
			if globalJSON {
				if report.Breaking && assert {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.FailDetails("BREAKING_SCHEMA_CHANGE",
						"breaking changes present", nil, map[string]any{"report": report}))
				}
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(report))
			}
			fmt.Fprint(cmd.OutOrStdout(), report.Format())
			if report.Breaking && assert {
				return fmt.Errorf("breaking schema changes present")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&base, "base", "prod", "base version or tag")
	cmd.Flags().StringVar(&head, "head", "", "head version or tag (default: current working schema)")
	cmd.Flags().BoolVar(&assert, "assert-safe", false, "exit non-zero when breaking changes are present (CI gate)")
	return cmd
}

func newSchemaPullCmd() *cobra.Command {
	var ref string
	return func() *cobra.Command {
		cmd := &cobra.Command{
			Use:   "pull",
			Short: "Drift detection: compare the working schema against a published snapshot (A1 — files are canonical).",
			RunE: func(cmd *cobra.Command, args []string) error {
				root, err := findFoundryRoot()
				if err != nil {
					return err
				}
				reg := openRegistry(root)
				name := ontologyName(root)
				published, err := resolveRef(reg, name, ref)
				if err != nil {
					return failf(cmd, "UNKNOWN_REF", fmt.Sprintf("%q is not a published version or tag", ref),
						"fab schema list", "see what is published")
				}
				current, err := composeCurrent(root, published.Version)
				if err != nil {
					return err
				}
				changes := compiler.Diff(published, current)
				drifted := len(changes) > 0
				if globalJSON {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
						"drifted": drifted, "changes": changes,
					}))
				}
				if !drifted {
					logx.Info("no drift: working schema matches %s:%s", name, published.Version)
					return nil
				}
				logx.Info("working schema has drifted from %s:%s:", name, published.Version)
				for _, c := range changes {
					logx.Info("  %s: %s", c.Class, c.Description)
				}
				return nil
			},
		}
		cmd.Flags().StringVar(&ref, "ref", "prod", "published version or tag to compare against")
		return cmd
	}()
}

// failf emits a structured error with a fix (elo_agentic.md §3 — every
// structured error includes a concrete fix).
func failf(cmd *cobra.Command, code, msg, fixCmd, fixDesc string) error {
	if globalJSON {
		return jsonout.Write(cmd.OutOrStdout(), jsonout.Fail(code, msg, &jsonout.Fix{
			Command: fixCmd, Description: fixDesc,
		}))
	}
	return fmt.Errorf("%s (fix: %s)", msg, fixCmd)
}
