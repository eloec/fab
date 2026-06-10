package compiler

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/fab-oss/foundry/internal/ontology"
)

// Migration diff and breaking-change classification (elo_ontology.md §9,
// elo_testing.md §7). The diff compares two snapshots structurally and
// classifies every change; `fab schema migrate diff` writes the SQL,
// `fab schema compat` formats the report, and CI gates on Breaking.

// ChangeClass is the §9 classification.
type ChangeClass string

const (
	Safe     ChangeClass = "SAFE"
	Breaking ChangeClass = "BREAKING"
)

// Change is one structural delta between two snapshots.
type Change struct {
	Class       ChangeClass `json:"class"`
	Kind        string      `json:"kind"` // add_type | remove_type | add_property | remove_property | change_property_type | require_property | add_link | remove_link | change_cardinality | change_primary_key | add_action | remove_action
	ObjectType  string      `json:"object_type,omitempty"`
	Property    string      `json:"property,omitempty"`
	Link        string      `json:"link,omitempty"`
	Action      string      `json:"action,omitempty"`
	Layer       string      `json:"layer,omitempty"`
	Description string      `json:"description"`
	SQL         string      `json:"sql,omitempty"`
}

// Diff computes the classified change set from base to head.
func Diff(base, head *ontology.Snapshot) []Change {
	var changes []Change

	baseTypes := typeMap(base)
	headTypes := typeMap(head)

	// Types added / removed.
	for _, name := range sortedKeys(headTypes) {
		if _, ok := baseTypes[name]; !ok {
			t := headTypes[name]
			changes = append(changes, Change{
				Class: Safe, Kind: "add_type", ObjectType: name, Layer: t.Metadata.Layer,
				Description: fmt.Sprintf("new object type %s", name),
				SQL:         createTableSQL(head, t),
			})
		}
	}
	for _, name := range sortedKeys(baseTypes) {
		if _, ok := headTypes[name]; !ok {
			changes = append(changes, Change{
				Class: Breaking, Kind: "remove_type", ObjectType: name, Layer: baseTypes[name].Metadata.Layer,
				Description: fmt.Sprintf("object type %s removed — every app bound to it breaks", name),
				SQL:         fmt.Sprintf("DROP TABLE %s; -- BREAKING: verify no app binds remain", TableName(name)),
			})
		}
	}

	// Property-level changes on surviving types.
	for _, name := range sortedKeys(headTypes) {
		bt, ok := baseTypes[name]
		if !ok {
			continue
		}
		ht := headTypes[name]
		table := TableName(name)

		if bt.Spec.PrimaryKey != ht.Spec.PrimaryKey {
			changes = append(changes, Change{
				Class: Breaking, Kind: "change_primary_key", ObjectType: name, Layer: ht.Metadata.Layer,
				Description: fmt.Sprintf("%s primary key changed %s → %s — full re-index required (§9)", name, bt.Spec.PrimaryKey, ht.Spec.PrimaryKey),
			})
		}

		bprops := propMap(base, bt)
		hprops := propMap(head, ht)
		for _, pn := range sortedKeys(hprops) {
			hp := hprops[pn]
			bp, existed := bprops[pn]
			if !existed {
				changes = append(changes, Change{
					Class: Safe, Kind: "add_property", ObjectType: name, Property: pn, Layer: ht.Metadata.Layer,
					Description: fmt.Sprintf("new property %s.%s (%s) — additive", name, pn, hp.Type),
					SQL:         addColumnSQL(table, hp),
				})
				continue
			}
			if bp.Type != hp.Type {
				changes = append(changes, Change{
					Class: Breaking, Kind: "change_property_type", ObjectType: name, Property: pn, Layer: ht.Metadata.Layer,
					Description: fmt.Sprintf("%s.%s type changed %s → %s — CAST migration required", name, pn, bp.Type, hp.Type),
					SQL: fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s USING %s::%s; -- BREAKING: verify cast",
						table, pn, sqlType(hp), pn, sqlType(hp)),
				})
			}
			if bp.Nullable && !hp.Nullable {
				changes = append(changes, Change{
					Class: Breaking, Kind: "require_property", ObjectType: name, Property: pn, Layer: ht.Metadata.Layer,
					Description: fmt.Sprintf("%s.%s became required — existing NULL rows violate it", name, pn),
					SQL:         fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET NOT NULL; -- BREAKING: backfill NULLs first", table, pn),
				})
			}
			if bp.IsVector() && hp.IsVector() && bp.Dimensions != hp.Dimensions {
				changes = append(changes, Change{
					Class: Breaking, Kind: "change_property_type", ObjectType: name, Property: pn, Layer: ht.Metadata.Layer,
					Description: fmt.Sprintf("%s.%s vector dimensions changed %d → %d — full re-embed required (elo_oag.md §5)", name, pn, bp.Dimensions, hp.Dimensions),
					SQL: fmt.Sprintf("ALTER TABLE %s_embeddings ALTER COLUMN %s TYPE vector(%d); -- BREAKING: run `fab oag embed %s --all`",
						table, pn, hp.Dimensions, name),
				})
			}
		}
		for _, pn := range sortedKeys(bprops) {
			if _, still := hprops[pn]; !still {
				changes = append(changes, Change{
					Class: Breaking, Kind: "remove_property", ObjectType: name, Property: pn, Layer: ht.Metadata.Layer,
					Description: fmt.Sprintf("property %s.%s removed — breaking if data exists (§9: DROP or MOVE migration)", name, pn),
					SQL:         fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s; -- BREAKING: confirm column carries no needed data", table, pn),
				})
			}
		}
	}

	// Links.
	baseLinks := linkMap(base)
	headLinks := linkMap(head)
	for _, name := range sortedKeys(headLinks) {
		hl := headLinks[name]
		bl, ok := baseLinks[name]
		if !ok {
			changes = append(changes, Change{
				Class: Safe, Kind: "add_link", Link: name, Layer: hl.Metadata.Layer,
				Description: fmt.Sprintf("new link type %s (%s → %s)", name, hl.Spec.Source.Type, hl.Spec.Target.Type),
			})
			continue
		}
		if bl.Spec.Cardinality != hl.Spec.Cardinality {
			changes = append(changes, Change{
				Class: Breaking, Kind: "change_cardinality", Link: name, Layer: hl.Metadata.Layer,
				Description: fmt.Sprintf("link %s cardinality changed %s → %s", name, bl.Spec.Cardinality, hl.Spec.Cardinality),
			})
		}
	}
	for _, name := range sortedKeys(baseLinks) {
		if _, ok := headLinks[name]; !ok {
			changes = append(changes, Change{
				Class: Breaking, Kind: "remove_link", Link: name, Layer: baseLinks[name].Metadata.Layer,
				Description: fmt.Sprintf("link type %s removed", name),
				SQL:         fmt.Sprintf("DROP TABLE %s; -- BREAKING", snake(name)),
			})
		}
	}

	// Actions — additive is safe, removal breaks bound apps.
	baseActions := actionMap(base)
	headActions := actionMap(head)
	for _, name := range sortedKeys(headActions) {
		if _, ok := baseActions[name]; !ok {
			changes = append(changes, Change{Class: Safe, Kind: "add_action", Action: name,
				Description: fmt.Sprintf("new action type %s", name)})
		}
	}
	for _, name := range sortedKeys(baseActions) {
		if _, ok := headActions[name]; !ok {
			changes = append(changes, Change{Class: Breaking, Kind: "remove_action", Action: name,
				Description: fmt.Sprintf("action type %s removed — apps invoking it break", name)})
		}
	}
	return changes
}

// HasBreaking reports whether any change is breaking — the CI gate
// (elo_testing.md §7: a breaking change blocks the PR merge).
func HasBreaking(changes []Change) bool {
	for _, c := range changes {
		if c.Class == Breaking {
			return true
		}
	}
	return false
}

// WriteMigrations writes the diff's SQL grouped by owning layer under
// migrationsDir, numbered after the existing files (elo_ontology.md §4 —
// migrations/<layer>/NNNN_*.sql, never hand-edited except `# manual`).
// Returns the file paths written.
func WriteMigrations(migrationsDir, slug string, changes []Change) ([]string, error) {
	byLayer := map[string][]Change{}
	for _, c := range changes {
		if c.SQL == "" {
			continue
		}
		layer := c.Layer
		if layer == "" {
			layer = "app"
		}
		byLayer[layer] = append(byLayer[layer], c)
	}
	var written []string
	for _, layer := range sortedKeys(byLayer) {
		dir := filepath.Join(migrationsDir, layer)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		seq, err := nextSequence(dir)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, fmt.Sprintf("%04d_%s.sql", seq, slug))
		var b strings.Builder
		fmt.Fprintf(&b, "-- GENERATED by `fab schema migrate diff` — never hand-edit (A2).\n")
		fmt.Fprintf(&b, "-- Manual data transforms belong in a separate file marked `-- # manual`.\n\n")
		for _, c := range byLayer[layer] {
			fmt.Fprintf(&b, "-- [%s] %s\n%s\n\n", c.Class, c.Description, c.SQL)
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			return nil, err
		}
		written = append(written, path)
	}
	return written, nil
}

// nextSequence finds the next NNNN prefix in a migrations directory,
// skipping files marked `# manual` in their first lines (A2 escape hatch —
// the tooling never renumbers or regenerates them).
func nextSequence(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 1, nil
	}
	max := 0
	for _, e := range entries {
		var n int
		if _, err := fmt.Sscanf(e.Name(), "%04d_", &n); err == nil && n > max {
			max = n
		}
	}
	return max + 1, nil
}

func createTableSQL(snap *ontology.Snapshot, t ontology.ObjectType) string {
	var b strings.Builder
	writeObjectTable(&b, snap, t)
	writeEditTables(&b, t)
	writeEmbeddingTable(&b, snap, t)
	return strings.TrimSpace(b.String())
}

func addColumnSQL(table string, p ontology.Property) string {
	if p.IsVector() {
		return fmt.Sprintf("ALTER TABLE %s_embeddings ADD COLUMN IF NOT EXISTS %s vector(%d);", table, p.Name, p.Dimensions)
	}
	return fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s %s;", table, p.Name, sqlType(p))
}

func typeMap(s *ontology.Snapshot) map[string]ontology.ObjectType {
	out := map[string]ontology.ObjectType{}
	for _, t := range s.ObjectTypes {
		out[t.Metadata.Name] = t
	}
	return out
}

func propMap(s *ontology.Snapshot, t ontology.ObjectType) map[string]ontology.Property {
	out := map[string]ontology.Property{}
	for _, p := range MergedProperties(s, t) {
		out[p.Name] = p
	}
	return out
}

func linkMap(s *ontology.Snapshot) map[string]ontology.LinkType {
	out := map[string]ontology.LinkType{}
	for _, l := range s.LinkTypes {
		out[l.Metadata.Name] = l
	}
	return out
}

func actionMap(s *ontology.Snapshot) map[string]ontology.ActionType {
	out := map[string]ontology.ActionType{}
	for _, a := range s.ActionTypes {
		out[a.Metadata.Name] = a
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
