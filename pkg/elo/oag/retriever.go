package oag

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/pkg/elo/store"
)

// Retrievers (elo_oag.md §13): the declared, compiled, version-pinned
// packaging of a retrieval. The shape is fixed at compile time — only the
// query text and k are bound parameters (A7, X2). A retriever runs entirely
// through the engine, so it inherits the caller's access policies and the
// edit-layer merge with no extra code.

// CompiledRetriever is the fixed execution plan for one Retriever
// declaration.
type CompiledRetriever struct {
	Name        string
	Version     string // ontology version the plan was compiled for
	Description string

	objectType string // the type the semantic/lexical legs run over
	spec       ontology.RetrieverSpec
	snap       *ontology.Snapshot
}

// rrfK is the Reciprocal Rank Fusion constant (Cormack, Clarke & Büttcher,
// SIGIR 2009) — elo_oag.md §12 step 5.
const rrfK = 60.0

// HyDE is the optional query-preprocessing hook: generate a hypothetical
// answer with a model and embed that instead of the raw query (§12 step 2).
type HyDE interface {
	HypotheticalAnswer(ctx context.Context, query string) (string, error)
}

// CompileRetriever fixes a Retriever declaration into an executable plan
// against one snapshot. Validation errors here are the publish-time gate.
func CompileRetriever(snap *ontology.Snapshot, r ontology.Retriever) (*CompiledRetriever, error) {
	c := &CompiledRetriever{
		Name: r.Metadata.Name, Version: snap.Version,
		Description: r.Spec.Description, spec: r.Spec, snap: snap,
	}
	// Resolve which object type the semantic leg's vector property lives on.
	if sem := r.Spec.Retrieve.Semantic; sem != nil {
		for _, t := range snap.ObjectTypes {
			for _, p := range t.Spec.Properties {
				if p.Name == sem.Property && p.IsVector() {
					c.objectType = t.Metadata.Name
				}
			}
		}
		if c.objectType == "" {
			return nil, fmt.Errorf("retriever %s: semantic property %q is not a declared vector property (elo_oag.md §4)",
				r.Metadata.Name, sem.Property)
		}
	}
	if c.objectType == "" && len(r.Spec.Objects) > 0 {
		c.objectType = r.Spec.Objects[0].ObjectType
	}
	if c.objectType == "" {
		return nil, fmt.Errorf("retriever %s: no objects and no semantic leg — nothing to retrieve", r.Metadata.Name)
	}
	return c, nil
}

// CompileAll compiles every retriever in a snapshot — what `fab schema
// publish` runs so a broken retriever fails at publish, not at query time.
func CompileAll(snap *ontology.Snapshot) (map[string]*CompiledRetriever, error) {
	out := map[string]*CompiledRetriever{}
	for _, r := range snap.Retrievers {
		c, err := CompileRetriever(snap, r)
		if err != nil {
			return nil, err
		}
		out[r.Metadata.Name] = c
	}
	return out, nil
}

// RetrievedObject is one fused, hydrated, projected hit.
type RetrievedObject struct {
	ObjectType string                       `json:"object_type"`
	ID         string                       `json:"id"`
	Score      float64                      `json:"score"`
	Properties map[string]any               `json:"properties"`
	Linked     map[string][]RetrievedObject `json:"linked,omitempty"` // link name → hydrated objects
}

// Request is one retrieval invocation: the only bound parameters.
type Request struct {
	Query string
	K     int // optional override of the declared k
	Actor store.Actor
}

// Engine executes compiled retrievers against a store.
type Engine struct {
	Store    *store.MemStore
	Embedder Embedder // embeds the query with the property's model (§12 step 3)
	HyDE     HyDE     // optional — only used when query_preprocessing: hyde
}

// Execute runs the full §12 order of operations: symbolic pre-filter is the
// permission scope itself (every leg runs through the actor's ObjectSet);
// optional preprocessing; embed; retrieve both legs; fuse with RRF; hydrate
// by traversing typed links; project the declared properties.
func (e *Engine) Execute(ctx context.Context, c *CompiledRetriever, req Request) ([]RetrievedObject, error) {
	if req.Query == "" {
		return nil, fmt.Errorf("retriever %s: query text is required", c.Name)
	}

	// Step 2 — optional query preprocessing.
	query := req.Query
	switch c.spec.QueryPreprocessing {
	case "", "none":
	case "extract":
		query = strings.Join(store.Tokenize(query), " ")
	case "synonyms":
		// Conservative built-in expansion: keep the query, the retrieval
		// legs tokenize it anyway. Real synonym maps ride in via HyDE-style
		// adapters without changing the declared contract.
	case "hyde":
		if e.HyDE == nil {
			return nil, fmt.Errorf("retriever %s declares hyde preprocessing but no HyDE model is configured (adapter ai)", c.Name)
		}
		answer, err := e.HyDE.HypotheticalAnswer(ctx, query)
		if err != nil {
			return nil, err
		}
		query = answer
	default:
		return nil, fmt.Errorf("retriever %s: unknown query_preprocessing %q", c.Name, c.spec.QueryPreprocessing)
	}

	fusion := c.spec.Retrieve.Fusion
	if fusion == "" {
		fusion = "rrf"
	}

	// Steps 3–4 — retrieve semantically and lexically.
	var semHits, lexHits []store.Scored
	if sem := c.spec.Retrieve.Semantic; sem != nil && fusion != "lexical_only" {
		if e.Embedder == nil {
			return nil, fmt.Errorf("retriever %s: no embedding adapter configured (fab adapter set embedding <name>)", c.Name)
		}
		model := e.modelFor(c, sem.Property)
		vecs, err := e.Embedder.Embed(ctx, model, []string{query})
		if err != nil {
			return nil, err
		}
		k := sem.K
		if req.K > 0 {
			k = req.K
		}
		_, scores, err := e.Store.NewObjectSet(c.objectType, req.Actor).
			Nearest(sem.Property, vecs[0], k).AllScored()
		if err != nil {
			return nil, err
		}
		semHits = sortedScored(scores)
	}
	if lex := c.spec.Retrieve.Lexical; lex != nil && fusion != "semantic_only" {
		k := lex.K
		if req.K > 0 {
			k = req.K
		}
		_, scores, err := e.Store.NewObjectSet(c.objectType, req.Actor).
			Match(lex.Property, query).Limit(k).AllScored()
		if err != nil {
			return nil, err
		}
		lexHits = sortedScored(scores)
	}

	// Step 5 — fusion. RRFscore(o) = Σ 1/(rrfK + rank(o)).
	fused := map[string]float64{}
	switch fusion {
	case "rrf":
		for rank, h := range semHits {
			fused[h.ID] += 1.0 / (rrfK + float64(rank+1))
		}
		for rank, h := range lexHits {
			fused[h.ID] += 1.0 / (rrfK + float64(rank+1))
		}
	case "semantic_only":
		for rank, h := range semHits {
			fused[h.ID] += 1.0 / (rrfK + float64(rank+1))
		}
	case "lexical_only":
		for rank, h := range lexHits {
			fused[h.ID] += 1.0 / (rrfK + float64(rank+1))
		}
	default:
		return nil, fmt.Errorf("retriever %s: unknown fusion %q", c.Name, fusion)
	}

	ranked := sortedScoredMap(fused)
	k := req.K
	if k <= 0 {
		if sem := c.spec.Retrieve.Semantic; sem != nil && sem.K > 0 {
			k = sem.K
		} else if lex := c.spec.Retrieve.Lexical; lex != nil {
			k = lex.K
		}
	}
	if k > 0 && len(ranked) > k {
		ranked = ranked[:k]
	}

	// Step 6 — hydrate + project.
	var out []RetrievedObject
	for _, h := range ranked {
		obj, err := e.hydrate(c, req.Actor, c.objectType, h.ID, h.Score, hydrateDepth(c))
		if err != nil {
			if _, nf := err.(store.NotFoundError); nf {
				continue // visibility changed between rank and hydrate
			}
			return nil, err
		}
		out = append(out, obj)
	}
	return out, nil
}

func hydrateDepth(c *CompiledRetriever) int {
	if c.spec.Hydrate == nil {
		return 0
	}
	d := c.spec.Hydrate.Depth
	if d <= 0 {
		d = 1
	}
	if d > 3 {
		d = 3 // hard depth limit (elo_ontology.md §10)
	}
	return d
}

// hydrate loads one object, projects its accessible properties, and pulls
// linked objects to the declared depth (search-around, §12 step 6).
func (e *Engine) hydrate(c *CompiledRetriever, actor store.Actor, objType, id string, score float64, depth int) (RetrievedObject, error) {
	row, err := e.Store.Get(objType, id, actor)
	if err != nil {
		return RetrievedObject{}, err
	}
	obj := RetrievedObject{
		ObjectType: objType, ID: id, Score: score,
		Properties: e.project(c, objType, row),
	}
	if depth <= 0 || c.spec.Hydrate == nil {
		return obj, nil
	}
	for _, linkName := range c.spec.Hydrate.Traverse {
		var link *ontology.LinkType
		for i := range c.snap.LinkTypes {
			if c.snap.LinkTypes[i].Metadata.Name == linkName {
				link = &c.snap.LinkTypes[i]
			}
		}
		if link == nil {
			continue
		}
		var direction string
		var nextType string
		switch objType {
		case link.Spec.Source.Type:
			direction, nextType = "forward", link.Spec.Target.Type
		case link.Spec.Target.Type:
			direction, nextType = "reverse", link.Spec.Source.Type
		default:
			continue
		}
		pkFilter := e.pkOf(objType)
		rows, err := e.Store.NewObjectSet(objType, actor).
			Filter(pkFilter, id).
			Traverse(linkName, direction).All()
		if err != nil {
			continue
		}
		for _, r := range rows {
			nid, _ := r[e.pkOf(nextType)].(string)
			child, err := e.hydrate(c, actor, nextType, nid, 0, depth-1)
			if err != nil {
				continue
			}
			if obj.Linked == nil {
				obj.Linked = map[string][]RetrievedObject{}
			}
			obj.Linked[linkName] = append(obj.Linked[linkName], child)
		}
	}
	return obj, nil
}

// project applies accessible-property projection (elo_oag.md §11) — the
// token-efficiency lever. The returns block wins for the root type; the
// objects block covers everything the object query exposes.
func (e *Engine) project(c *CompiledRetriever, objType string, row store.Row) map[string]any {
	var keep []string
	if c.spec.Returns != nil && objType == c.objectType {
		keep = c.spec.Returns.Properties
	}
	if keep == nil {
		for _, obj := range c.spec.Objects {
			if obj.ObjectType == objType {
				keep = obj.Properties
			}
		}
	}
	if keep == nil {
		return row // no projection declared — the access policy already trimmed it
	}
	out := map[string]any{}
	for _, p := range keep {
		if v, ok := row[p]; ok {
			out[p] = v
		}
	}
	return out
}

func (e *Engine) pkOf(objType string) string {
	if t := e.Store.Snapshot().FindObjectType(objType); t != nil {
		return t.Spec.PrimaryKey
	}
	return "id"
}

// modelFor finds the embedding model that owns the vector property — the
// query must be embedded with the same model the property was built with
// (elo_oag.md §6).
func (e *Engine) modelFor(c *CompiledRetriever, property string) string {
	for _, f := range c.snap.Functions {
		if f.Spec.Implementation.Adapter != "embedding" {
			continue
		}
		for _, w := range f.Spec.Output.Writes {
			if w.ObjectType == c.objectType && w.Property == property {
				return f.Spec.Implementation.Model
			}
		}
	}
	return ""
}

func sortedScored(scores map[string]float64) []store.Scored {
	out := make([]store.Scored, 0, len(scores))
	for id, s := range scores {
		out = append(out, store.Scored{ID: id, Score: s})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func sortedScoredMap(fused map[string]float64) []store.Scored { return sortedScored(fused) }
