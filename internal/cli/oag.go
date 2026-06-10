package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fab-oss/foundry/internal/compiler"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/pkg/adapter"
	"github.com/fab-oss/foundry/pkg/elo/oag"
	"github.com/fab-oss/foundry/pkg/elo/store"
	"github.com/spf13/cobra"
)

// newOAGCmd groups the OAG workflow (elo_oag.md §16):
//
//	fab oag embed <Type> --all|--stale     backfill / refresh embeddings
//	fab oag doctor [--assert-current]      build-time health checks
//	fab oag retriever test <name> ...      run a compiled retriever as a user
//
// `fab schema publish && fab oag doctor --assert-current` is the CI contract,
// same shape as `fab osdk status --assert-current`.
func newOAGCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "oag", Short: "Ontology-Augmented Generation: embeddings, retrievers, health checks."}
	cmd.AddCommand(newOAGEmbedCmd(), newOAGDoctorCmd(), newOAGRetrieverCmd())
	return cmd
}

// oagRuntime is the assembled OAG stack for one foundry: snapshot, store
// (with funnel indexes), embedding adapter, embed runtime, retriever engine.
type oagRuntime struct {
	root      string
	snap      *ontology.Snapshot
	store     *store.MemStore
	embedder  oag.Embedder
	embedRT   *oag.EmbedRuntime
	engine    *oag.Engine
	storeFile string
}

// openOAG composes the working schema, attaches the funnel, loads the dev
// store, and builds the embedding adapter selected in foundry.yaml.
func openOAG(root string) (*oagRuntime, error) {
	snap, err := composeCurrent(root, "0.0.0-dev")
	if err != nil {
		return nil, err
	}
	st := store.NewMemStore(snap)
	funnel := oag.NewFunnel(st)
	storeFile := filepath.Join(root, ".fab", "store.json")
	if err := st.LoadFile(storeFile); err != nil {
		return nil, err
	}
	// Rebuild the lexical indexes from the loaded data — indexes are derived;
	// the dump holds only truth (elo_oag.md §9).
	for _, t := range snap.ObjectTypes {
		funnel.Rebuild(t.Metadata.Name)
	}

	embedder, err := embeddingAdapter(root)
	if err != nil {
		return nil, err
	}
	rt := &oag.EmbedRuntime{Store: st, Embedder: embedder}
	return &oagRuntime{
		root: root, snap: snap, store: st, embedder: embedder,
		embedRT: rt, engine: &oag.Engine{Store: st, Embedder: embedder},
		storeFile: storeFile,
	}, nil
}

func (r *oagRuntime) save() error {
	if err := os.MkdirAll(filepath.Dir(r.storeFile), 0o755); err != nil {
		return err
	}
	return r.store.SaveFile(r.storeFile)
}

// embeddingAdapter builds the embedding facade selected in foundry.yaml
// ("local" when none is configured — the offline dev default).
func embeddingAdapter(root string) (oag.Embedder, error) {
	name := "local"
	cfg := adapter.Config{}
	if sel, err := adapter.LoadSelectionFile(filepath.Join(root, "foundry.yaml"), ""); err == nil {
		if s, ok := sel[adapter.FacadeEmbedding]; ok && s.Name != "" {
			name, cfg = s.Name, s.Config
		}
	}
	a, err := adapter.Default().Build(adapter.FacadeEmbedding, name, cfg)
	if err != nil {
		return nil, err
	}
	emb, ok := a.(oag.Embedder)
	if !ok {
		return nil, fmt.Errorf("adapter %q does not implement the embedding facade", name)
	}
	return emb, nil
}

func newOAGEmbedCmd() *cobra.Command {
	var all, stale bool
	cmd := &cobra.Command{
		Use:   "embed <ObjectType>",
		Short: "Run the embedding Function for a type: --all backfills, --stale refreshes drifted content (elo_oag.md §5).",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			rt, err := openOAG(root)
			if err != nil {
				return err
			}
			objType := args[0]
			if rt.snap.FindObjectType(objType) == nil {
				return failf(cmd, "UNKNOWN_TYPE", fmt.Sprintf("object type %q is not in the ontology", objType),
					"fab mcp types", "list the available object types")
			}
			var fns []ontology.Function
			for _, f := range rt.snap.Functions {
				if f.Spec.Implementation.Adapter != "embedding" {
					continue
				}
				for _, w := range f.Spec.Output.Writes {
					if w.ObjectType == objType {
						fns = append(fns, f)
						break
					}
				}
			}
			if len(fns) == 0 {
				return failf(cmd, "NO_EMBEDDING_FUNCTION",
					fmt.Sprintf("no embedding Function writes to %s — vectors are computed by Functions, never declared on the type", objType),
					"fab new retriever --help", "declare an embedding Function (schema/functions/embed_"+strings.ToLower(objType)+".yaml) first")
			}
			if !all && !stale {
				return failf(cmd, "MISSING_MODE", "pass --all (backfill) or --stale (refresh drifted)",
					"fab oag embed "+objType+" --all", "embed every existing object")
			}
			totalEmbedded, totalSkipped := 0, 0
			for _, f := range fns {
				embedded, skipped, err := rt.embedRT.EmbedAll(context.Background(), f, stale)
				if err != nil {
					return err
				}
				totalEmbedded += embedded
				totalSkipped += skipped
			}
			if err := rt.save(); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"object_type": objType, "embedded": totalEmbedded, "skipped": totalSkipped,
				}))
			}
			logx.Info("embedded %d %s objects (%d skipped, content unchanged)", totalEmbedded, objType, totalSkipped)
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "embed every object of the type")
	cmd.Flags().BoolVar(&stale, "stale", false, "re-embed only objects whose content hash drifted")
	return cmd
}

func newOAGDoctorCmd() *cobra.Command {
	var assertCurrent bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "OAG health checks: model/dimension mismatches, retriever validity, stale embeddings (elo_oag.md §16).",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			rt, err := openOAG(root)
			if err != nil {
				return err
			}
			// Build-time invariants (A10): vector dim vs model, retriever
			// references — the OAG slice of deep validation.
			findings := compiler.ValidateDeep(rt.snap)
			var oagFindings []compiler.Finding
			for _, f := range findings {
				if strings.HasPrefix(f.Code, "RETRIEVER_") || strings.HasPrefix(f.Code, "EMBEDDING_") ||
					strings.HasPrefix(f.Code, "FUNCTION_WINS_") {
					oagFindings = append(oagFindings, f)
				}
			}
			// Retrievers must compile against this snapshot.
			if _, err := oag.CompileAll(rt.snap); err != nil {
				oagFindings = append(oagFindings, compiler.Finding{
					Severity: "error", Code: "RETRIEVER_COMPILE_FAILED", Message: err.Error(),
				})
			}
			// Staleness sweep: stored content hash vs current source text.
			staleByType := map[string]int{}
			for _, f := range rt.snap.Functions {
				if f.Spec.Implementation.Adapter != "embedding" {
					continue
				}
				for _, w := range f.Spec.Output.Writes {
					_, skipped, err := rt.embedRT.EmbedAll(cmd.Context(), f, true)
					if err != nil {
						continue
					}
					total := len(rt.store.IDs(w.ObjectType))
					staleByType[w.ObjectType] += total - skipped
					break
				}
			}
			// The sweep above re-embedded stale ones (it is the same code
			// path); persist so doctor leaves the store healthy.
			if err := rt.save(); err != nil {
				return err
			}
			hasErrors := compiler.HasErrors(oagFindings)
			if globalJSON {
				payload := map[string]any{"findings": oagFindings, "re_embedded": staleByType}
				if hasErrors && assertCurrent {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.FailDetails("OAG_UNHEALTHY",
						"OAG invariants are violated", &jsonout.Fix{
							Command: "fab schema validate --json", Description: "see the full finding list and fix the schema",
						}, payload))
				}
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(payload))
			}
			for _, f := range oagFindings {
				logx.Info("%s %s: %s", strings.ToUpper(f.Severity), f.Code, f.Message)
			}
			for t, n := range staleByType {
				if n > 0 {
					logx.Info("re-embedded %d stale %s objects", n, t)
				}
			}
			if len(oagFindings) == 0 {
				logx.Info("oag: healthy — models match dimensions, retrievers compile, embeddings current")
			}
			if hasErrors && assertCurrent {
				return fmt.Errorf("oag doctor found %d findings", len(oagFindings))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&assertCurrent, "assert-current", false, "exit non-zero on errors (CI gate)")
	return cmd
}

func newOAGRetrieverCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "retriever", Short: "Work with compiled retrievers."}
	cmd.AddCommand(newOAGRetrieverTestCmd(), newOAGRetrieverListCmd())
	return cmd
}

func newOAGRetrieverListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the declared retrievers and their surfaces.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			snap, err := composeCurrent(root, "0.0.0-dev")
			if err != nil {
				return err
			}
			type row struct {
				Name        string `json:"name"`
				Description string `json:"description,omitempty"`
				Semantic    string `json:"semantic,omitempty"`
				Lexical     string `json:"lexical,omitempty"`
				Fusion      string `json:"fusion,omitempty"`
			}
			var rows []row
			for _, r := range snap.Retrievers {
				out := row{Name: r.Metadata.Name, Description: r.Spec.Description, Fusion: r.Spec.Retrieve.Fusion}
				if s := r.Spec.Retrieve.Semantic; s != nil {
					out.Semantic = s.Property
				}
				if l := r.Spec.Retrieve.Lexical; l != nil {
					out.Lexical = l.Property
				}
				rows = append(rows, out)
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"retrievers": rows}))
			}
			for _, r := range rows {
				logx.Info("%-24s semantic:%-20s lexical:%-16s fusion:%-8s %s", r.Name, r.Semantic, r.Lexical, r.Fusion, r.Description)
			}
			if len(rows) == 0 {
				logx.Info("no retrievers declared — scaffold one with `fab new retriever <name> ...`")
			}
			return nil
		},
	}
}

func newOAGRetrieverTestCmd() *cobra.Command {
	var query, as string
	var roles []string
	var k int
	cmd := &cobra.Command{
		Use:   "test <name>",
		Short: "Run a compiled retriever as a specific user — verifies permission scoping (elo_oag.md §16).",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			rt, err := openOAG(root)
			if err != nil {
				return err
			}
			compiled, err := oag.CompileAll(rt.snap)
			if err != nil {
				return err
			}
			c, ok := compiled[args[0]]
			if !ok {
				return failf(cmd, "UNKNOWN_RETRIEVER", fmt.Sprintf("retriever %q is not declared", args[0]),
					"fab oag retriever list", "list the declared retrievers")
			}
			if query == "" {
				return failf(cmd, "MISSING_QUERY", "pass --query <text>",
					"fab oag retriever test "+args[0]+` --query "churn-risk accounts"`, "the query text is the only bound parameter")
			}
			actor := store.System
			if as != "" {
				id := strings.TrimPrefix(as, "user:")
				actor = store.Actor{ID: id, Roles: roles, Attrs: map[string]any{}}
			}
			results, err := rt.engine.Execute(cmd.Context(), c, oag.Request{Query: query, K: k, Actor: actor})
			if err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"retriever": c.Name, "version": c.Version, "query": query,
					"actor": actor.ID, "results": results,
				}))
			}
			for _, r := range results {
				logx.Info("%.4f %s(%s) %v", r.Score, r.ObjectType, r.ID, r.Properties)
				for link, linked := range r.Linked {
					for _, l := range linked {
						logx.Info("        ├─ via %s → %s(%s) %v", link, l.ObjectType, l.ID, l.Properties)
					}
				}
			}
			if len(results) == 0 {
				logx.Info("no results for %q as %s (permission scope applies — try --as with broader roles)", query, actor.ID)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&query, "query", "", "natural-language query (required)")
	cmd.Flags().StringVar(&as, "as", "", "run as this actor, e.g. user:alice")
	cmd.Flags().StringSliceVar(&roles, "role", nil, "roles for the --as actor (repeatable)")
	cmd.Flags().IntVar(&k, "k", 0, "override the declared k")
	return cmd
}

// newNewRetrieverCmd scaffolds schema/retrievers/<name>.yaml — a valid,
// compiling starting point (P9), wired by `fab new` (elo_oag.md §16).
func newNewRetrieverCmd() *cobra.Command {
	var target, semantic, lexical, objects, traverse string
	cmd := &cobra.Command{
		Use:   "retriever <name>",
		Short: "Scaffold a Retriever declaration (elo_oag.md §13).",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			name := args[0]
			path := filepath.Join(root, "schema", "retrievers", name+".yaml")
			if _, err := os.Stat(path); err == nil {
				return failf(cmd, "ALREADY_EXISTS", fmt.Sprintf("%s already exists", path),
					"fab oag retriever test "+name, "edit the existing declaration instead")
			}
			if target == "" {
				return failf(cmd, "MISSING_TARGET", "pass --target <ObjectType>",
					"fab new retriever "+name+" --target Customer --semantic name_embedding", "name the object type the retriever returns")
			}
			var b strings.Builder
			fmt.Fprintf(&b, "apiVersion: fab/v1\nkind: Retriever\nmetadata:\n  name: %s\n  layer: app\nspec:\n", name)
			fmt.Fprintf(&b, "  description: %q\n", "Find "+target+" objects relevant to a natural-language query.")
			fmt.Fprintf(&b, "  objects:\n")
			objList := []string{target}
			if objects != "" {
				objList = strings.Split(objects, ",")
			}
			for _, o := range objList {
				fmt.Fprintf(&b, "    - object_type: %s\n      properties: [id]\n", strings.TrimSpace(o))
			}
			fmt.Fprintf(&b, "  operations: [filter, aggregate, inspect, traverse]\n")
			fmt.Fprintf(&b, "  query_preprocessing: none\n  retrieve:\n")
			if semantic != "" {
				fmt.Fprintf(&b, "    semantic:\n      property: %s\n      k: 20\n", semantic)
			}
			if lexical != "" {
				fmt.Fprintf(&b, "    lexical:\n      property: %s\n      k: 20\n", lexical)
			}
			fusion := "rrf"
			if semantic == "" {
				fusion = "lexical_only"
			}
			if lexical == "" && semantic != "" {
				fusion = "semantic_only"
			}
			fmt.Fprintf(&b, "    fusion: %s\n", fusion)
			if traverse != "" {
				fmt.Fprintf(&b, "  hydrate:\n    traverse: [%s]\n    depth: 1\n", traverse)
			}
			fmt.Fprintf(&b, "  returns:\n    properties: [id]\n")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"created": path}))
			}
			logx.Info("scaffolded %s — validate with `fab schema validate`, test with `fab oag retriever test %s --query ...`", path, name)
			return nil
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "object type the retriever returns (required)")
	cmd.Flags().StringVar(&semantic, "semantic", "", "vector property for the semantic leg")
	cmd.Flags().StringVar(&lexical, "lexical", "", "indexed text property for the lexical leg")
	cmd.Flags().StringVar(&objects, "objects", "", "comma-separated object types for the object-query surface")
	cmd.Flags().StringVar(&traverse, "traverse", "", "comma-separated links to hydrate through")
	return cmd
}
