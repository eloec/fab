// Package osdk generates the typed client SDK described in elo_osdk.md.
//
// Apps never query the database directly. They import the generated OSDK and
// call typed methods. The generator reads an ontology Snapshot, narrows it
// via the app's binds (token scoping, §3), and emits a Go package containing
// only what the app declared:
//
//   - a typed struct per bound ObjectType (declared properties only)
//   - a typed ObjectSet builder per type (filters per property and type)
//   - link traversal methods where both endpoints are bound
//   - action invocation methods with typed inputs
//   - pre-compiled query functions with typed row structs (§4)
//   - edit-history access and revert (elo_ontology.md §14)
//   - vector KNN / lexical match builders for OAG properties (elo_oag.md §12)
//
// The generated package embeds its token-scoped snapshot and version-pinned
// query module; the runtime resolves them at startup (§5). Undeclared types
// do not exist in the package — capability scoping at the type system level
// (elo_apps.md §11).
package osdk

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/fab-oss/foundry/internal/app"
	"github.com/fab-oss/foundry/internal/compiler"
	"github.com/fab-oss/foundry/internal/ontology"
)

// TypeBind scopes one bound object type. An empty Properties list means
// every property (minus restricted-by-policy at runtime).
type TypeBind struct {
	Name       string
	Properties []string
}

// Binds is the app's declared surface (app.yaml spec.binds).
type Binds struct {
	Reads   []TypeBind
	Writes  []TypeBind
	Actions []string
	Queries []string
}

func (b Binds) boundTypes() map[string]TypeBind {
	out := map[string]TypeBind{}
	for _, t := range append(append([]TypeBind{}, b.Reads...), b.Writes...) {
		if existing, ok := out[t.Name]; ok {
			existing.Properties = unionStrings(existing.Properties, t.Properties)
			out[t.Name] = existing
		} else {
			out[t.Name] = t
		}
	}
	return out
}

func (b Binds) writable(name string) bool {
	for _, t := range b.Writes {
		if t.Name == name {
			return true
		}
	}
	return false
}

// BindsFromApp converts an app.yaml manifest's bind lists into the
// generator's scoped form. Plain type names bind every property; the richer
// per-property scoping uses TypeBind directly.
func BindsFromApp(m *app.Manifest) Binds {
	var b Binds
	if m == nil || m.Spec.Binds == nil {
		return b
	}
	for _, r := range m.Spec.Binds.Reads {
		b.Reads = append(b.Reads, TypeBind{Name: r})
	}
	for _, w := range m.Spec.Binds.Writes {
		b.Writes = append(b.Writes, TypeBind{Name: w})
	}
	b.Actions = append(b.Actions, m.Spec.Binds.Actions...)
	b.Queries = append(b.Queries, m.Spec.Binds.Queries...)
	return b
}

// Generator produces the token-scoped Go OSDK package for one app.
type Generator struct {
	Snapshot *ontology.Snapshot
	AppName  string
	Binds    Binds
	OutDir   string // package directory, e.g. apps/<app>/osdk
}

// Generate writes the complete OSDK package: osdk.go plus README.md.
func (g Generator) Generate() error {
	if g.Snapshot == nil {
		return fmt.Errorf("osdk: snapshot is required")
	}
	if len(g.Binds.Reads)+len(g.Binds.Writes) == 0 {
		return fmt.Errorf("osdk: app %q declares no binds — nothing to generate", g.AppName)
	}
	for name := range g.Binds.boundTypes() {
		if g.Snapshot.FindObjectType(name) == nil {
			return fmt.Errorf("osdk: app %q binds unknown object type %q", g.AppName, name)
		}
	}
	if err := os.MkdirAll(g.OutDir, 0o755); err != nil {
		return err
	}
	src, err := g.render()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(g.OutDir, "osdk.go"), []byte(src), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(g.OutDir, "README.md"), []byte(g.readme()), 0o644)
}

// ScopedSnapshot returns the token-scoped snapshot the package embeds:
// bound types (projected properties), links between bound types, bound
// actions, bound queries, policies and aspects for bound types.
func (g Generator) ScopedSnapshot() *ontology.Snapshot {
	bound := g.Binds.boundTypes()
	out := &ontology.Snapshot{
		Name: g.Snapshot.Name, Version: g.Snapshot.Version,
		GitRef: g.Snapshot.GitRef, CreatedAt: g.Snapshot.CreatedAt, Layers: g.Snapshot.Layers,
	}
	for _, t := range g.Snapshot.ObjectTypes {
		tb, ok := bound[t.Metadata.Name]
		if !ok {
			continue
		}
		scoped := t
		if len(tb.Properties) > 0 {
			keep := map[string]bool{t.Spec.PrimaryKey: true}
			for _, p := range tb.Properties {
				keep[p] = true
			}
			var props []ontology.Property
			for _, p := range t.Spec.Properties {
				if keep[p.Name] {
					props = append(props, p)
				}
			}
			scoped.Spec.Properties = props
		}
		out.ObjectTypes = append(out.ObjectTypes, scoped)
	}
	for _, l := range g.Snapshot.LinkTypes {
		if _, src := bound[l.Spec.Source.Type]; src {
			if _, dst := bound[l.Spec.Target.Type]; dst {
				out.LinkTypes = append(out.LinkTypes, l)
			}
		}
	}
	actionSet := map[string]bool{}
	for _, a := range g.Binds.Actions {
		actionSet[a] = true
	}
	for _, a := range g.Snapshot.ActionTypes {
		if actionSet[a.Metadata.Name] {
			out.ActionTypes = append(out.ActionTypes, a)
		}
	}
	querySet := map[string]bool{}
	for _, q := range g.Binds.Queries {
		querySet[q] = true
	}
	for _, q := range g.Snapshot.Queries {
		if querySet[q.Metadata.Name] {
			out.Queries = append(out.Queries, q)
		}
	}
	for _, p := range g.Snapshot.AccessPolicies {
		if _, ok := bound[p.Spec.ObjectType]; ok {
			out.AccessPolicies = append(out.AccessPolicies, p)
		}
	}
	for _, a := range g.Snapshot.Aspects {
		if _, ok := bound[a.Spec.Extends.Type]; ok {
			out.Aspects = append(out.Aspects, a)
		}
	}
	for _, f := range g.Snapshot.Functions {
		for _, w := range f.Spec.Output.Writes {
			if _, ok := bound[w.ObjectType]; ok {
				out.Functions = append(out.Functions, f)
				break
			}
		}
	}
	return out
}

func (g Generator) render() (string, error) {
	scoped := g.ScopedSnapshot()
	snapJSON, err := scoped.MarshalJSON()
	if err != nil {
		return "", err
	}
	queries, err := compiler.CompileQueries(scoped)
	if err != nil {
		return "", err
	}
	pkg := packageName(g.AppName)

	b := &strings.Builder{}
	fmt.Fprintf(b, "// Code generated by `fab osdk generate` — DO NOT EDIT (A2).\n")
	fmt.Fprintf(b, "// App: %s  Ontology: %s:%s\n", g.AppName, g.Snapshot.Name, g.Snapshot.Version)
	fmt.Fprintf(b, "// Token-scoped per app.yaml binds (elo_osdk.md §3): types not declared\n")
	fmt.Fprintf(b, "// in binds do not exist in this package.\n")
	fmt.Fprintf(b, "package %s\n\n", pkg)
	fmt.Fprintf(b, "import (\n\truntime \"github.com/fab-oss/foundry/pkg/osdk/runtime\"\n)\n\n")

	fmt.Fprintf(b, "// Version pinning (elo_osdk.md §7).\nconst (\n")
	fmt.Fprintf(b, "\tOntologyName    = %q\n", g.Snapshot.Name)
	fmt.Fprintf(b, "\tOntologyVersion = %q\n", g.Snapshot.Version)
	fmt.Fprintf(b, "\tSnapshotDigest  = %q\n", g.Snapshot.Digest())
	fmt.Fprintf(b, ")\n\n")

	fmt.Fprintf(b, "// snapshotJSON is the embedded token-scoped snapshot.\nconst snapshotJSON = %s\n\n", backquote(string(snapJSON)))

	fmt.Fprintf(b, "// compiledQueries is the version-pinned query module (elo_osdk.md §5).\nvar compiledQueries = map[string]string{\n")
	qkeys := sortedKeys(queries)
	for _, k := range qkeys {
		fmt.Fprintf(b, "\t%q: %q,\n", k, queries[k])
	}
	fmt.Fprintf(b, "}\n\n")

	fmt.Fprintf(b, `// OSDK is the typed, permission-scoped client for %s.
type OSDK struct {
	rt *runtime.Client
}

// Connect builds an OSDK over the embedded snapshot. The store persists to
// FAB_STORE_FILE when set (local dev); the PostgreSQL backend slots in behind
// the same runtime without regenerating (elo_ontology.md §18).
func Connect(actor runtime.Actor) (*OSDK, error) {
	rt, err := runtime.Connect(runtime.Config{
		SnapshotJSON:    snapshotJSON,
		Version:         OntologyVersion,
		Actor:           actor,
		CompiledQueries: compiledQueries,
	})
	if err != nil {
		return nil, err
	}
	return &OSDK{rt: rt}, nil
}

// New wraps an existing runtime client (tests, assemblies sharing a store).
func New(rt *runtime.Client) *OSDK { return &OSDK{rt: rt} }

// Runtime exposes the underlying client — the documented escape hatch (A9).
func (o *OSDK) Runtime() *runtime.Client { return o.rt }

// Save persists the dev store when FAB_STORE_FILE is configured.
func (o *OSDK) Save() error { return o.rt.Save() }

`, g.AppName)

	// Per-type surfaces, deterministic order.
	types := append([]ontology.ObjectType{}, scoped.ObjectTypes...)
	sort.Slice(types, func(i, j int) bool { return types[i].Metadata.Name < types[j].Metadata.Name })
	for _, t := range types {
		g.renderType(b, scoped, t)
	}

	g.renderActions(b, scoped)
	g.renderQueries(b, scoped)
	renderHelpers(b)
	return b.String(), nil
}

// renderType emits the struct, the typed set builder, CRUD, edit history, and
// OAG operators for one bound type.
func (g Generator) renderType(b *strings.Builder, scoped *ontology.Snapshot, t ontology.ObjectType) {
	name := t.Metadata.Name
	props := compiler.MergedProperties(scoped, t)
	writable := g.Binds.writable(name)

	// Struct — vector properties are never surfaced (elo_oag.md §4).
	fmt.Fprintf(b, "// %s is the typed view of the %s object type (layer %s).\n", name, name, t.Metadata.Layer)
	fmt.Fprintf(b, "type %s struct {\n", name)
	for _, p := range props {
		if p.IsVector() {
			continue
		}
		fmt.Fprintf(b, "\t%s %s `json:%q`\n", goField(p.Name), goType(p), p.Name)
	}
	fmt.Fprintf(b, "}\n\n")

	// Row mapper.
	fmt.Fprintf(b, "func %sFromRow(r runtime.Row) %s {\n\treturn %s{\n", lowerFirst(name), name, name)
	for _, p := range props {
		if p.IsVector() {
			continue
		}
		fmt.Fprintf(b, "\t\t%s: %s(r[%q]),\n", goField(p.Name), coerceFunc(p), p.Name)
	}
	fmt.Fprintf(b, "\t}\n}\n\n")

	// Set builder.
	set := name + "Set"
	fmt.Fprintf(b, "// %s is a lazy, composable, permission-scoped ObjectSet over %s\n", set, name)
	fmt.Fprintf(b, "// (elo_ontology.md §2, elo_oag.md §8).\n")
	fmt.Fprintf(b, "type %s struct {\n\to   *OSDK\n\tset *runtime.ObjectSet\n}\n\n", set)
	fmt.Fprintf(b, "// %s starts a query over every visible %s.\n", plural(name), name)
	fmt.Fprintf(b, "func (o *OSDK) %s() *%s {\n\treturn &%s{o: o, set: o.rt.NewSet(%q)}\n}\n\n", plural(name), set, set, name)

	// Typed filters per property and type.
	for _, p := range props {
		if p.IsVector() {
			continue
		}
		field := goField(p.Name)
		switch goType(p) {
		case "string":
			fmt.Fprintf(b, "func (s *%s) %sEq(v string) *%s { return &%s{o: s.o, set: s.set.Filter(%q, v)} }\n", set, field, set, set, p.Name)
			fmt.Fprintf(b, "func (s *%s) %sNe(v string) *%s { return &%s{o: s.o, set: s.set.Where(%q, \"ne\", v)} }\n", set, field, set, set, p.Name)
			fmt.Fprintf(b, "func (s *%s) %sIn(vs ...string) *%s { return &%s{o: s.o, set: s.set.Where(%q, \"in\", vs)} }\n", set, field, set, set, p.Name)
			fmt.Fprintf(b, "func (s *%s) %sContains(v string) *%s { return &%s{o: s.o, set: s.set.Where(%q, \"contains\", v)} }\n", set, field, set, set, p.Name)
		case "float64", "int64":
			gt := goType(p)
			for _, op := range []string{"Eq", "Gt", "Gte", "Lt", "Lte"} {
				fmt.Fprintf(b, "func (s *%s) %s%s(v %s) *%s { return &%s{o: s.o, set: s.set.Where(%q, %q, v)} }\n",
					set, field, op, gt, set, set, p.Name, strings.ToLower(op))
			}
		case "bool":
			fmt.Fprintf(b, "func (s *%s) %sEq(v bool) *%s { return &%s{o: s.o, set: s.set.Filter(%q, v)} }\n", set, field, set, set, p.Name)
		}
	}
	b.WriteString("\n")

	// Generic escape hatch (A9), sort, paging.
	fmt.Fprintf(b, "// Filter is the untyped escape hatch (A9). Field accepts `prop__op` suffixes.\n")
	fmt.Fprintf(b, "func (s *%s) Filter(field string, value any) *%s { return &%s{o: s.o, set: s.set.Filter(field, value)} }\n", set, set, set)
	fmt.Fprintf(b, "func (s *%s) SortBy(field string) *%s { return &%s{o: s.o, set: s.set.SortBy(field)} }\n", set, set, set)
	fmt.Fprintf(b, "func (s *%s) Limit(n int) *%s { return &%s{o: s.o, set: s.set.Limit(n)} }\n", set, set, set)
	fmt.Fprintf(b, "func (s *%s) Offset(n int) *%s { return &%s{o: s.o, set: s.set.Offset(n)} }\n\n", set, set, set)

	// OAG operators: nearest per vector property, match per indexed string.
	for _, p := range props {
		if p.IsVector() {
			fmt.Fprintf(b, "// Nearest%s is vector KNN within this permission-scoped set (elo_oag.md §12).\n", goField(p.Name))
			fmt.Fprintf(b, "func (s *%s) Nearest%s(vec []float32, k int) *%s { return &%s{o: s.o, set: s.set.Nearest(%q, vec, k)} }\n",
				set, goField(p.Name), set, set, p.Name)
		}
		if p.Indexed && p.Type == "string" {
			fmt.Fprintf(b, "// Match%s is lexical relevance over the indexed text (elo_oag.md §12).\n", goField(p.Name))
			fmt.Fprintf(b, "func (s *%s) Match%s(query string) *%s { return &%s{o: s.o, set: s.set.Match(%q, query)} }\n",
				set, goField(p.Name), set, set, p.Name)
		}
	}
	b.WriteString("\n")

	// Traversals where the other endpoint is also bound.
	for _, l := range scoped.LinkTypes {
		linkMethod := goField(snakeOf(l.Metadata.Name))
		if l.Spec.Source.Type == name {
			fmt.Fprintf(b, "// Traverse%s hops %s → %s via the %s link.\n", linkMethod, name, l.Spec.Target.Type, l.Metadata.Name)
			fmt.Fprintf(b, "func (s *%s) Traverse%s() *%sSet {\n\treturn &%sSet{o: s.o, set: s.set.Traverse(%q)}\n}\n",
				set, linkMethod, l.Spec.Target.Type, l.Spec.Target.Type, l.Metadata.Name)
		}
		if l.Spec.Target.Type == name {
			fmt.Fprintf(b, "// Traverse%sReverse hops %s → %s against the %s link (search-around).\n", linkMethod, name, l.Spec.Source.Type, l.Metadata.Name)
			fmt.Fprintf(b, "func (s *%s) Traverse%sReverse() *%sSet {\n\treturn &%sSet{o: s.o, set: s.set.Traverse(%q, \"reverse\")}\n}\n",
				set, linkMethod, l.Spec.Source.Type, l.Spec.Source.Type, l.Metadata.Name)
		}
	}
	b.WriteString("\n")

	// Materializers.
	fmt.Fprintf(b, `func (s *%s) All() ([]%s, error) {
	rows, err := s.set.All()
	if err != nil {
		return nil, err
	}
	out := make([]%s, 0, len(rows))
	for _, r := range rows {
		out = append(out, %sFromRow(r))
	}
	return out, nil
}

func (s *%s) First() (%s, error) {
	r, err := s.set.First()
	if err != nil {
		return %s{}, err
	}
	return %sFromRow(r), nil
}

func (s *%s) Count() (int, error) { return s.set.Count() }

// Aggregate runs count/sum/avg/min/max specs over the set.
func (s *%s) Aggregate(specs map[string]string) (map[string]float64, error) { return s.set.Aggregate(specs) }

`, set, name, name, lowerFirst(name), set, name, name, lowerFirst(name), set, set)

	// Get.
	fmt.Fprintf(b, `// Get%s loads one %s by primary key. Absence and denial are the same
// error (elo_ontology.md §17 — not found = access denied).
func (o *OSDK) Get%s(id string) (%s, error) {
	r, err := o.rt.Get(%q, id)
	if err != nil {
		return %s{}, err
	}
	return %sFromRow(r), nil
}

`, name, name, name, name, name, name, lowerFirst(name))

	if !writable {
		return
	}

	// Write surface: patch struct of writable properties only.
	var writableProps []ontology.Property
	for _, p := range props {
		if p.IsVector() || p.Name == t.Spec.PrimaryKey {
			continue
		}
		if p.EditPolicy == "function_wins" {
			continue // function-owned — apps cannot write it
		}
		writableProps = append(writableProps, p)
	}
	fmt.Fprintf(b, "// %sWrite is the typed patch for Update%s. Nil fields are not written.\n", name, name)
	fmt.Fprintf(b, "// function_wins and vector properties are absent — they are function-owned.\n")
	fmt.Fprintf(b, "type %sWrite struct {\n", name)
	for _, p := range writableProps {
		fmt.Fprintf(b, "\t%s *%s\n", goField(p.Name), goType(p))
	}
	fmt.Fprintf(b, "}\n\n")
	fmt.Fprintf(b, "func (w %sWrite) row() runtime.Row {\n\tr := runtime.Row{}\n", name)
	for _, p := range writableProps {
		fmt.Fprintf(b, "\tif w.%s != nil {\n\t\tr[%q] = *w.%s\n\t}\n", goField(p.Name), p.Name, goField(p.Name))
	}
	fmt.Fprintf(b, "\treturn r\n}\n\n")

	fmt.Fprintf(b, `// Update%s writes a patch as a user edit — it survives pipeline re-syncs
// per each property's editPolicy (elo_ontology.md §14).
func (o *OSDK) Update%s(id string, w %sWrite) error {
	return o.rt.Write(%q, id, w.row())
}

// Create%s inserts a new %s as a user write.
func (o *OSDK) Create%s(id string, w %sWrite) error {
	return o.rt.Create(%q, id, w.row())
}

// Delete%s removes one %s honoring link cascade rules (elo_ontology.md §16).
func (o *OSDK) Delete%s(id string) error { return o.rt.Delete(%q, id) }

// %sEditHistory returns the edit log for one property (elo_ontology.md §14).
func (o *OSDK) %sEditHistory(id, property string) ([]runtime.EditEntry, error) {
	return o.rt.EditHistory(%q, id, property)
}

// Revert%sEdit drops user edits for a property, restoring the pipeline value.
func (o *OSDK) Revert%sEdit(id, property string) error {
	return o.rt.RevertEdit(%q, id, property)
}

`, name, name, name, name, name, name, name, name, name, name, name, name, name, name, name, name, name, name, name)
}

func (g Generator) renderActions(b *strings.Builder, scoped *ontology.Snapshot) {
	if len(scoped.ActionTypes) == 0 {
		return
	}
	fmt.Fprintf(b, "// ---- Actions (elo_ontology.md §2) ----\n//\n")
	fmt.Fprintf(b, "// Only the actions declared in app.yaml binds exist here — an undeclared\n")
	fmt.Fprintf(b, "// action cannot be invoked through any code path (elo_apps.md §11).\n\n")
	actions := append([]ontology.ActionType{}, scoped.ActionTypes...)
	sort.Slice(actions, func(i, j int) bool { return actions[i].Metadata.Name < actions[j].Metadata.Name })
	for _, a := range actions {
		typeName := goField(snakeOf(a.Metadata.Name))
		fmt.Fprintf(b, "// %sInput carries the typed parameters of %s.\n", typeName, a.Metadata.Name)
		fmt.Fprintf(b, "type %sInput struct {\n", typeName)
		for _, in := range a.Spec.Inputs {
			fmt.Fprintf(b, "\t%s %s `json:%q`\n", goField(in.Name), goTypeName(in.Type), in.Name)
		}
		fmt.Fprintf(b, "}\n\n")
		fmt.Fprintf(b, "// %s invokes the %s action on a %s: preconditions, hooks, transaction,\n", typeName, a.Metadata.Name, a.Spec.Target)
		fmt.Fprintf(b, "// audit, and side effects all run server-side (elo_ontology.md §15).\n")
		fmt.Fprintf(b, "func (o *OSDK) %s(objectID string, in %sInput) error {\n", typeName, typeName)
		fmt.Fprintf(b, "\tparams := map[string]any{\n")
		for _, in := range a.Spec.Inputs {
			fmt.Fprintf(b, "\t\t%q: in.%s,\n", in.Name, goField(in.Name))
		}
		fmt.Fprintf(b, "\t}\n\treturn o.rt.InvokeAction(%q, objectID, params)\n}\n\n", a.Metadata.Name)
	}
}

func (g Generator) renderQueries(b *strings.Builder, scoped *ontology.Snapshot) {
	if len(scoped.Queries) == 0 {
		return
	}
	fmt.Fprintf(b, "// ---- Pre-compiled queries (elo_osdk.md §4) ----\n\n")
	queries := append([]ontology.Query{}, scoped.Queries...)
	sort.Slice(queries, func(i, j int) bool { return queries[i].Metadata.Name < queries[j].Metadata.Name })
	for _, q := range queries {
		typeName := goField(snakeOf(q.Metadata.Name))
		retType := scoped.FindObjectType(q.Spec.Returns.ObjectType)
		fmt.Fprintf(b, "// %sRow is one typed result row of the %s query.\n", typeName, q.Metadata.Name)
		fmt.Fprintf(b, "type %sRow struct {\n", typeName)
		for _, prop := range q.Spec.Returns.Properties {
			gt := "string"
			if retType != nil {
				for _, p := range compiler.MergedProperties(scoped, *retType) {
					if p.Name == prop {
						gt = goType(p)
					}
				}
			}
			fmt.Fprintf(b, "\t%s %s `json:%q`\n", goField(prop), gt, prop)
		}
		fmt.Fprintf(b, "}\n\n")
		if q.Spec.Description != "" {
			fmt.Fprintf(b, "// %s — %s\n", typeName, q.Spec.Description)
		}
		fmt.Fprintf(b, "// The query was compiled at publish time (A7); only parameters bind here.\n")
		fmt.Fprintf(b, "func (o *OSDK) %s(params map[string]any) ([]%sRow, error) {\n", typeName, typeName)
		fmt.Fprintf(b, "\trows, err := o.rt.ExecQuery(%q, params)\n", compiler.VersionKey(q.Metadata.Name, g.Snapshot.Version))
		fmt.Fprintf(b, `	if err != nil {
		return nil, err
	}
`)
		fmt.Fprintf(b, "\tout := make([]%sRow, 0, len(rows))\n\tfor _, r := range rows {\n\t\tout = append(out, %sRow{\n", typeName, typeName)
		for _, prop := range q.Spec.Returns.Properties {
			coerce := "asString"
			if retType != nil {
				for _, p := range compiler.MergedProperties(scoped, *retType) {
					if p.Name == prop {
						coerce = coerceFunc(p)
					}
				}
			}
			fmt.Fprintf(b, "\t\t\t%s: %s(r[%q]),\n", goField(prop), coerce, prop)
		}
		fmt.Fprintf(b, "\t\t})\n\t}\n\treturn out, nil\n}\n\n")
	}
}

// renderHelpers emits the value-coercion helpers once per package.
func renderHelpers(b *strings.Builder) {
	b.WriteString(`// ---- value coercion helpers (generated once per package) ----

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}

func asInt(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	}
	return 0
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func asStringSlice(v any) []string {
	switch list := v.(type) {
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
`)
}

func (g Generator) readme() string {
	return fmt.Sprintf(`# %s OSDK

Generated by `+"`fab osdk generate`"+` — DO NOT EDIT (A2). Regenerate after any
schema change; `+"`fab osdk status --assert-current`"+` gates CI on staleness.

- Ontology: %s:%s
- Token scope: only the types, actions, and queries declared in app.yaml
  binds exist in this package (elo_osdk.md §3).
- Storage: in-process ELO store; set FAB_STORE_FILE for dev persistence.
  The PostgreSQL backend provisioned by gen/sql/objects.sql slots in behind
  the same runtime (elo_ontology.md §18).
`, g.AppName, g.Snapshot.Name, g.Snapshot.Version)
}

// ---- naming + type helpers ----

func packageName(app string) string {
	return strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(app)) + "_osdk"
}

func goField(s string) string {
	parts := strings.Split(s, "_")
	for i, p := range parts {
		if p == "" {
			continue
		}
		if p == "id" {
			parts[i] = "ID"
			continue
		}
		if p == "url" {
			parts[i] = "URL"
			continue
		}
		parts[i] = strings.ToUpper(p[:1]) + p[1:]
	}
	return strings.Join(parts, "")
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// snakeOf normalizes CamelCase or snake_case to snake_case so goField can
// re-case it consistently.
func snakeOf(name string) string {
	var b strings.Builder
	for i, r := range name {
		if r >= 'A' && r <= 'Z' {
			if i > 0 && name[i-1] != '_' {
				b.WriteByte('_')
			}
			b.WriteRune(r + 32)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func plural(name string) string {
	switch {
	case strings.HasSuffix(name, "s"), strings.HasSuffix(name, "x"):
		return name + "es"
	case strings.HasSuffix(name, "y"):
		return name[:len(name)-1] + "ies"
	}
	return name + "s"
}

func goType(p ontology.Property) string {
	if p.Type == "array" {
		if p.Items == "" || p.Items == "string" {
			return "[]string"
		}
		return "[]any"
	}
	return goTypeName(p.Type)
}

func goTypeName(yamlType string) string {
	switch yamlType {
	case "string", "enum", "uuid", "timestamp", "datetime":
		return "string"
	case "int", "integer":
		return "int64"
	case "float", "number":
		return "float64"
	case "boolean", "bool":
		return "bool"
	}
	return "string"
}

func coerceFunc(p ontology.Property) string {
	switch goType(p) {
	case "string":
		return "asString"
	case "int64":
		return "asInt"
	case "float64":
		return "asFloat"
	case "bool":
		return "asBool"
	case "[]string":
		return "asStringSlice"
	}
	return "asString"
}

// backquote wraps s in backticks, escaping any embedded backtick via string
// concatenation so the generated file always parses.
func backquote(s string) string {
	if !strings.Contains(s, "`") {
		return "`" + s + "`"
	}
	parts := strings.Split(s, "`")
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = "`" + p + "`"
	}
	return strings.Join(quoted, " + \"`\" + ")
}

func unionStrings(a, b []string) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil // one side unscoped → union is unscoped (all properties)
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		if !seen[s] {
			out = append(out, s)
			seen[s] = true
		}
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
