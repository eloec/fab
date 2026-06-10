package compiler

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/fab-oss/foundry/internal/ontology"
)

// Query module compilation (elo_ontology.md §10, elo_osdk.md §4–§5).
//
// Queries are compiled at publish time, never constructed at request time
// (A7, X2). The output is a map of version-pinned keys to fixed SQL:
//
//	customer_find_by_id_v1_3_0  → SELECT id, email, tier FROM customer WHERE id = $1
//	churn_risk_customers_v1_3_0 → SELECT ... WHERE ... > $1 ...
//
// The OSDK ships the keys; the SQL lives in the registry and is resolved at
// app startup (elo_osdk.md §5 — LISTEN/NOTIFY reloads on upgrade).

// VersionKey appends the version suffix to a query name: "find_by_id" +
// "1.3.0" → "find_by_id_v1_3_0".
func VersionKey(name, version string) string {
	return name + "_v" + strings.NewReplacer(".", "_", "-", "_").Replace(version)
}

// CompileQueries produces the full compiled-query module for a snapshot:
// the default per-type queries plus every declared Query kind.
func CompileQueries(snap *ontology.Snapshot) (map[string]string, error) {
	out := map[string]string{}

	for _, t := range sortedTypes(snap) {
		table := TableName(t.Metadata.Name)
		cols := scalarColumns(snap, t)
		colList := strings.Join(cols, ", ")
		pk := t.Spec.PrimaryKey

		put := func(name, sql string) {
			out[VersionKey(table+"_"+name, snap.Version)] = sql
		}
		put("find_by_id", fmt.Sprintf("SELECT %s FROM %s WHERE %s = $1", colList, table, pk))
		put("list", fmt.Sprintf("SELECT %s FROM %s ORDER BY %s", colList, table, pk))
		for _, p := range MergedProperties(snap, t) {
			if p.IsVector() || p.Name == pk || (!p.Indexed && !p.Unique) {
				continue
			}
			put("find_by_"+p.Name, fmt.Sprintf("SELECT %s FROM %s WHERE %s = $1", colList, table, p.Name))
		}
	}

	for _, q := range snap.Queries {
		sql, err := compileDeclaredQuery(q)
		if err != nil {
			return nil, err
		}
		out[VersionKey(q.Metadata.Name, snap.Version)] = sql
	}
	return out, nil
}

// scalarColumns lists the selectable columns of a type — everything except
// vector properties, which are never returned by default (elo_oag.md §4).
func scalarColumns(snap *ontology.Snapshot, t ontology.ObjectType) []string {
	var cols []string
	for _, p := range MergedProperties(snap, t) {
		if !p.IsVector() {
			cols = append(cols, p.Name)
		}
	}
	return cols
}

var tmplRef = regexp.MustCompile(`\{\{\s*([^}]+?)\s*\}\}`)

// compileDeclaredQuery turns a Query kind's {{param}} template into fixed SQL
// with positional placeholders. Parameter order in the declaration defines
// the placeholder numbering; arithmetic inside a reference keeps the
// expression with the placeholder substituted ({{lookback_days*2}} →
// ($2 * 2)).
func compileDeclaredQuery(q ontology.Query) (string, error) {
	if q.Spec.Implementation.SQL == "" {
		return "", fmt.Errorf("query %s: no SQL implementation", q.Metadata.Name)
	}
	pos := map[string]int{}
	for i, p := range q.Spec.Parameters {
		pos[p.Name] = i + 1
	}
	var unknown []string
	sql := tmplRef.ReplaceAllStringFunc(q.Spec.Implementation.SQL, func(m string) string {
		inner := strings.TrimSpace(tmplRef.FindStringSubmatch(m)[1])
		// Fast path: the reference is exactly one parameter name.
		if n, ok := pos[inner]; ok {
			return fmt.Sprintf("$%d", n)
		}
		// Expression path: substitute each parameter name inside the
		// expression, keep the rest verbatim.
		replaced := inner
		found := false
		names := make([]string, 0, len(pos))
		for name := range pos {
			names = append(names, name)
		}
		sort.Slice(names, func(i, j int) bool { return len(names[i]) > len(names[j]) })
		for _, name := range names {
			if strings.Contains(replaced, name) {
				replaced = strings.ReplaceAll(replaced, name, fmt.Sprintf("$%d", pos[name]))
				found = true
			}
		}
		if !found {
			unknown = append(unknown, inner)
			return m
		}
		return "(" + replaced + ")"
	})
	if len(unknown) > 0 {
		return "", fmt.Errorf("query %s: template references undeclared parameters: %s",
			q.Metadata.Name, strings.Join(unknown, ", "))
	}
	return strings.TrimSpace(sql), nil
}
