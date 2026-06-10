package store

import (
	"math"
	"sort"
	"strings"
)

// Default index implementations. The ObjectSet engine reads indexes through
// these interfaces; the Index Funnel (elo_oag.md §9) maintains real prebuilt
// indexes and installs them via SetIndexes. The defaults here scan exactly —
// correct for small corpora, and the fallback the engine uses when the
// symbolic pre-filter is highly selective (elo_oag.md §12 — exact-search
// fallback).

// Scored is one ranked hit from an index lookup.
type Scored struct {
	ID    string
	Score float64
}

// LexicalIndex answers `match` — relevance of indexed text properties to a
// query string (elo_oag.md §12). candidates restricts the search to the
// permission-scoped, symbolically pre-filtered set; nil means everything.
type LexicalIndex interface {
	Match(objType, property, query string, candidates map[string]bool, k int) []Scored
}

// VectorIndex answers `nearest` — KNN over a vector property (elo_oag.md
// §10). candidates restricts the search like LexicalIndex.
type VectorIndex interface {
	Nearest(objType, property string, queryVec []float32, candidates map[string]bool, k int) []Scored
}

// exactVector is the default VectorIndex: exact cosine KNN over the stored
// vectors. Linear in the candidate set — the engine uses it directly when no
// funnel-maintained index is installed.
type exactVector struct{ s *MemStore }

func (e exactVector) Nearest(objType, property string, queryVec []float32, candidates map[string]bool, k int) []Scored {
	e.s.mu.RLock()
	defer e.s.mu.RUnlock()
	var hits []Scored
	for id, props := range e.s.vectors[objType] {
		if candidates != nil && !candidates[id] {
			continue
		}
		vec, ok := props[property]
		if !ok {
			continue
		}
		hits = append(hits, Scored{ID: id, Score: Cosine(queryVec, vec)})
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

// naiveLexical is the default LexicalIndex: token-overlap scoring with a
// length penalty. The funnel's inverted index replaces it in real use.
type naiveLexical struct{ s *MemStore }

func (n naiveLexical) Match(objType, property, query string, candidates map[string]bool, k int) []Scored {
	terms := Tokenize(query)
	if len(terms) == 0 {
		return nil
	}
	n.s.mu.RLock()
	defer n.s.mu.RUnlock()
	t := n.s.snapshot.FindObjectType(objType)
	if t == nil {
		return nil
	}
	var hits []Scored
	for id := range n.s.tables[objType] {
		if candidates != nil && !candidates[id] {
			continue
		}
		row := n.s.mergedRowLocked(t, objType, id)
		text, _ := row[property].(string)
		if text == "" {
			continue
		}
		docTerms := map[string]bool{}
		for _, tok := range Tokenize(text) {
			docTerms[tok] = true
		}
		matched := 0
		for _, term := range terms {
			if docTerms[term] {
				matched++
			}
		}
		if matched == 0 {
			continue
		}
		score := float64(matched) / float64(len(terms))
		hits = append(hits, Scored{ID: id, Score: score})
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

// Cosine returns the cosine similarity of two vectors. Mismatched lengths
// score zero — `fab oag doctor` catches the misconfiguration at build time
// (elo_oag.md §6); the runtime degrades instead of panicking.
func Cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// Tokenize lowercases and splits text on non-alphanumeric runes. Shared by
// the default lexical index and the funnel's inverted index.
func Tokenize(text string) []string {
	var out []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out = append(out, b.String())
			b.Reset()
		}
	}
	for _, r := range strings.ToLower(text) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}
