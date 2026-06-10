// Package oag implements Ontology-Augmented Generation (elo_oag.md): the
// generative read surface of the ontology. The typed object is the retrieval
// unit — never a text chunk. This package provides:
//
//   - the Index Funnel (§9): incremental lexical + vector index maintenance,
//     decoupled from query serving
//   - embedding Functions support (§5): the embedding runtime that fills
//     vector properties through the embedding facade
//   - hybrid retrieval (§12): nearest + match fused with Reciprocal Rank
//     Fusion over a permission-scoped candidate set
//   - compiled Retrievers (§13): declared, version-pinned retrieval packages
package oag

import (
	"sort"
	"sync"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/pkg/elo/store"
)

// Funnel is ELO's Object Data Funnel (elo_oag.md §9). It observes committed
// writes and incrementally maintains two derived index structures: the
// lexical inverted index (backs `match`) and the vector index (backs
// `nearest`). It never holds a source of truth — both indexes are rebuildable
// from the object store.
type Funnel struct {
	store *store.MemStore

	mu sync.RWMutex
	// lexical: type → property → term → object id → term frequency
	postings map[string]map[string]map[string]map[string]int
	// docLen: type → property → object id → token count (for normalization)
	docLen map[string]map[string]map[string]int
}

// NewFunnel attaches a funnel to a store: it subscribes to write events
// (incremental indexing) and installs itself as the store's index provider,
// replacing the exact-scan defaults.
func NewFunnel(st *store.MemStore) *Funnel {
	f := &Funnel{
		store:    st,
		postings: map[string]map[string]map[string]map[string]int{},
		docLen:   map[string]map[string]map[string]int{},
	}
	st.Subscribe(f.observe)
	st.SetIndexes(f, vectorIndex{st})
	return f
}

// observe is the incremental path: when an object's indexed text changes the
// funnel reindexes that object's lexical entry — it does not rebuild the
// world on every write (§9).
func (f *Funnel) observe(ev store.Event) {
	t := f.store.Snapshot().FindObjectType(ev.ObjectType)
	if t == nil {
		return
	}
	if ev.Deleted {
		f.mu.Lock()
		for _, perProp := range f.postings[ev.ObjectType] {
			for _, ids := range perProp {
				delete(ids, ev.ObjectID)
			}
		}
		for _, perProp := range f.docLen[ev.ObjectType] {
			delete(perProp, ev.ObjectID)
		}
		f.mu.Unlock()
		return
	}
	for _, p := range indexedTextProps(f.store.Snapshot(), t) {
		if _, changed := ev.Changed[p]; !changed {
			continue
		}
		text, _ := ev.Changed[p].(string)
		f.reindex(ev.ObjectType, p, ev.ObjectID, text)
	}
}

// Rebuild re-derives the full lexical index for one type from the object
// store — the recovery path when an index is corrupted or a backend is
// swapped (§9).
func (f *Funnel) Rebuild(objType string) {
	t := f.store.Snapshot().FindObjectType(objType)
	if t == nil {
		return
	}
	props := indexedTextProps(f.store.Snapshot(), t)
	f.mu.Lock()
	delete(f.postings, objType)
	delete(f.docLen, objType)
	f.mu.Unlock()
	for _, id := range f.store.IDs(objType) {
		row, err := f.store.Get(objType, id, store.System)
		if err != nil {
			continue
		}
		for _, p := range props {
			if text, ok := row[p].(string); ok {
				f.reindex(objType, p, id, text)
			}
		}
	}
}

func (f *Funnel) reindex(objType, property, id, text string) {
	terms := store.Tokenize(text)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.postings[objType] == nil {
		f.postings[objType] = map[string]map[string]map[string]int{}
		f.docLen[objType] = map[string]map[string]int{}
	}
	if f.postings[objType][property] == nil {
		f.postings[objType][property] = map[string]map[string]int{}
		f.docLen[objType][property] = map[string]int{}
	}
	// Drop the object's previous postings for this property.
	for _, ids := range f.postings[objType][property] {
		delete(ids, id)
	}
	for _, term := range terms {
		if f.postings[objType][property][term] == nil {
			f.postings[objType][property][term] = map[string]int{}
		}
		f.postings[objType][property][term][id]++
	}
	f.docLen[objType][property][id] = len(terms)
}

// Match implements store.LexicalIndex over the inverted index with a
// TF-and-coverage score: term frequency normalized by document length,
// weighted by how many query terms matched. BM25-shaped without corpus IDF
// bookkeeping — deterministic and rebuildable.
func (f *Funnel) Match(objType, property, query string, candidates map[string]bool, k int) []store.Scored {
	terms := store.Tokenize(query)
	if len(terms) == 0 {
		return nil
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	perProp := f.postings[objType][property]
	lens := f.docLen[objType][property]
	if perProp == nil {
		return nil
	}
	scores := map[string]float64{}
	matched := map[string]int{}
	for _, term := range terms {
		for id, tf := range perProp[term] {
			if candidates != nil && !candidates[id] {
				continue
			}
			dl := lens[id]
			if dl == 0 {
				dl = 1
			}
			scores[id] += float64(tf) / float64(dl)
			matched[id]++
		}
	}
	var hits []store.Scored
	for id, s := range scores {
		coverage := float64(matched[id]) / float64(len(terms))
		hits = append(hits, store.Scored{ID: id, Score: s * coverage})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ID < hits[j].ID
	})
	if k > 0 && len(hits) > k {
		hits = hits[:k]
	}
	return hits
}

// vectorIndex adapts the store's stored vectors as the funnel's vector leg.
// The in-process backend is exact KNN; pgvector's HNSW serves the same
// interface against PostgreSQL (elo_oag.md §10 — the backend is behind the
// query engine boundary).
type vectorIndex struct{ st *store.MemStore }

func (v vectorIndex) Nearest(objType, property string, queryVec []float32, candidates map[string]bool, k int) []store.Scored {
	// Delegate to the store's exact scan: vectors live in the embedding
	// sidecar the funnel maintains via PutVector.
	return exactNearest(v.st, objType, property, queryVec, candidates, k)
}

// exactNearest is exposed for the pgvector adapter fallback path (the
// exact-search fallback when the symbolic pre-filter is highly selective,
// §12).
func exactNearest(st *store.MemStore, objType, property string, queryVec []float32, candidates map[string]bool, k int) []store.Scored {
	type scored = store.Scored
	var hits []scored
	for _, id := range st.IDs(objType) {
		if candidates != nil && !candidates[id] {
			continue
		}
		vec, ok := st.Vector(objType, id, property)
		if !ok {
			continue
		}
		hits = append(hits, scored{ID: id, Score: store.Cosine(queryVec, vec)})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ID < hits[j].ID
	})
	if k > 0 && len(hits) > k {
		hits = hits[:k]
	}
	return hits
}

func indexedTextProps(snap *ontology.Snapshot, t *ontology.ObjectType) []string {
	var out []string
	props := append([]ontology.Property{}, t.Spec.Properties...)
	for _, a := range snap.Aspects {
		if a.Spec.Extends.Type == t.Metadata.Name {
			props = append(props, a.Spec.Properties...)
		}
	}
	for _, p := range props {
		if p.Indexed && p.Type == "string" {
			out = append(out, p.Name)
		}
	}
	sort.Strings(out)
	return out
}
