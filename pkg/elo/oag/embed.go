package oag

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/pkg/elo/store"
)

// Embedding Functions (elo_oag.md §5). The Function owns how a vector is
// produced — model, source properties, chunking — through the standard
// Function blocks. The vector property on the object type owns only shape.

// Embedder is the embedding facade contract (elo_oag.md §6). Adapters
// implement it per provider; meta-ai owns the facade.
type Embedder interface {
	// Embed returns one vector per input text, all with the same dimension.
	Embed(ctx context.Context, model string, texts []string) ([][]float32, error)
	// ModelVersion identifies the exact model build for re-embed detection.
	ModelVersion(model string) string
}

// LocalEmbedder is the deterministic dev embedder ("fab-local-embed",
// 64 dims): a hashed bag-of-words projection. Not semantically deep, but
// stable, offline, and good enough to exercise the whole OAG pipeline —
// similar texts share tokens, so they land near each other.
type LocalEmbedder struct{ Dims int }

// Embed hashes each token into a fixed-size bucket space and L2-normalizes.
func (l LocalEmbedder) Embed(_ context.Context, _ string, texts []string) ([][]float32, error) {
	dims := l.Dims
	if dims == 0 {
		dims = 64
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		vec := make([]float32, dims)
		for _, tok := range store.Tokenize(text) {
			h := sha256.Sum256([]byte(tok))
			bucket := int(binary.BigEndian.Uint32(h[:4])) % dims
			if bucket < 0 {
				bucket += dims
			}
			sign := float32(1)
			if h[4]%2 == 1 {
				sign = -1
			}
			vec[bucket] += sign
		}
		var norm float32
		for _, v := range vec {
			norm += v * v
		}
		if norm > 0 {
			inv := 1 / sqrt32(norm)
			for j := range vec {
				vec[j] *= inv
			}
		}
		out[i] = vec
	}
	return out, nil
}

// ModelVersion pins the dev embedder build.
func (LocalEmbedder) ModelVersion(string) string { return "fab-local-embed/1" }

func sqrt32(f float32) float32 {
	// Newton's method — avoids importing math for one float32 sqrt.
	if f <= 0 {
		return 0
	}
	x := f
	for range 8 {
		x = (x + f/x) / 2
	}
	return x
}

// EmbedRuntime executes embedding Functions: it reads the declared source
// properties, chunks (if configured), calls the embedding adapter, and writes
// the vector + provenance into the store's sidecar.
type EmbedRuntime struct {
	Store    *store.MemStore
	Embedder Embedder
	Clock    func() time.Time
}

// ContentHash is the hash of the source text an embedding was computed from
// (elo_oag.md §4 — staleness is detectable: a retriever can skip or
// down-rank objects whose hash no longer matches).
func ContentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:8])
}

// embeddingFunctions returns the snapshot's `adapter: embedding` Functions.
func embeddingFunctions(snap *ontology.Snapshot) []ontology.Function {
	var out []ontology.Function
	for _, f := range snap.Functions {
		if f.Spec.Implementation.Adapter == "embedding" {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}

// sourceText concatenates the Function's declared input properties for one
// object — the text that feeds the vector. Changing which text feeds the
// vector is an edit to input.reads, never to the object type (§5).
func sourceText(f ontology.Function, row store.Row) string {
	var parts []string
	for _, read := range f.Spec.Input.Reads {
		for _, p := range read.Properties {
			if v, ok := row[p].(string); ok && v != "" {
				parts = append(parts, v)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// EmbedObject runs one embedding Function against one object.
func (r *EmbedRuntime) EmbedObject(ctx context.Context, f ontology.Function, objType, id string) error {
	row, err := r.Store.Get(objType, id, store.System)
	if err != nil {
		return err
	}
	text := sourceText(f, row)
	chunks := Chunk(text, f.Spec.Implementation.Chunking)
	if len(chunks) == 0 {
		return nil
	}
	// A single-vector property embeds the whole (or first-chunk-joined)
	// text; multi-vector documents are modeled as chunk objects, not a
	// special column (elo_oag.md §7).
	joined := strings.Join(chunks, "\n")
	vecs, err := r.Embedder.Embed(ctx, f.Spec.Implementation.Model, []string{joined})
	if err != nil {
		return fmt.Errorf("embedding function %s: %w", f.Metadata.Name, err)
	}
	now := time.Now().UTC()
	if r.Clock != nil {
		now = r.Clock()
	}
	meta := store.VectorMeta{
		Model:        f.Spec.Implementation.Model,
		ModelVersion: r.Embedder.ModelVersion(f.Spec.Implementation.Model),
		ContentHash:  ContentHash(joined),
		EmbeddedAt:   now,
	}
	for _, w := range f.Spec.Output.Writes {
		if w.ObjectType != objType {
			continue
		}
		if err := r.Store.PutVector(objType, id, w.Property, vecs[0], meta); err != nil {
			return err
		}
	}
	return nil
}

// EmbedAll backfills every object of the Function's target type
// (`fab oag embed <Type> --all`). With staleOnly, objects whose stored
// content hash still matches their source text are skipped
// (`fab oag embed <Type> --stale`).
func (r *EmbedRuntime) EmbedAll(ctx context.Context, f ontology.Function, staleOnly bool) (embedded, skipped int, err error) {
	for _, w := range f.Spec.Output.Writes {
		objType := w.ObjectType
		for _, id := range r.Store.IDs(objType) {
			if staleOnly {
				row, err := r.Store.Get(objType, id, store.System)
				if err != nil {
					continue
				}
				chunks := Chunk(sourceText(f, row), f.Spec.Implementation.Chunking)
				joined := strings.Join(chunks, "\n")
				if meta, ok := r.Store.VectorMetaFor(objType, id, w.Property); ok && meta.ContentHash == ContentHash(joined) {
					skipped++
					continue
				}
			}
			if err := r.EmbedObject(ctx, f, objType, id); err != nil {
				return embedded, skipped, err
			}
			embedded++
		}
		break // writes share the object type; one pass covers them
	}
	return embedded, skipped, nil
}

// Bind wires the embedding runtime into the store's event stream: a write
// that touches a Function's trigger properties re-embeds that object — the
// same trigger model as every Function, async with the write
// (elo_oag.md §5: freshness is the existing pipeline-and-function model).
func (r *EmbedRuntime) Bind(snap *ontology.Snapshot) {
	fns := embeddingFunctions(snap)
	r.Store.Subscribe(func(ev store.Event) {
		if ev.Deleted {
			return
		}
		for _, f := range fns {
			if !triggerMatches(f, ev) {
				continue
			}
			// Async per the Function contract — not transactional with the
			// triggering write (elo_ontology.md §15).
			_ = r.EmbedObject(context.Background(), f, ev.ObjectType, ev.ObjectID)
		}
	})
}

func triggerMatches(f ontology.Function, ev store.Event) bool {
	for _, t := range f.Spec.Trigger.OnObjectUpdated {
		if t.ObjectType != ev.ObjectType {
			continue
		}
		if len(t.Properties) == 0 {
			return true
		}
		for _, p := range t.Properties {
			if _, ok := ev.Changed[p]; ok {
				return true
			}
		}
	}
	return false
}

// Chunk splits text per the Function's chunking spec (elo_oag.md §5):
// "none" returns the whole text; "sentence" splits on sentence boundaries
// packing up to Size tokens with Overlap tokens carried between chunks;
// "fixed" packs raw token windows.
func Chunk(text string, spec *ontology.ChunkingSpec) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if spec.None() {
		return []string{text}
	}
	size := spec.Size
	if size <= 0 {
		size = 256
	}
	overlap := spec.Overlap
	if overlap < 0 || overlap >= size {
		overlap = 0
	}
	var units []string
	if spec.Strategy == "sentence" {
		units = splitSentences(text)
	} else {
		units = strings.Fields(text)
	}
	var chunks []string
	var cur []string
	curTokens := 0
	flush := func() {
		if len(cur) > 0 {
			chunks = append(chunks, strings.Join(cur, " "))
		}
	}
	for _, u := range units {
		n := len(strings.Fields(u))
		if curTokens+n > size && curTokens > 0 {
			flush()
			// carry the overlap tail forward
			if overlap > 0 {
				tail := strings.Fields(strings.Join(cur, " "))
				if len(tail) > overlap {
					tail = tail[len(tail)-overlap:]
				}
				cur = []string{strings.Join(tail, " ")}
				curTokens = len(tail)
			} else {
				cur, curTokens = nil, 0
			}
		}
		cur = append(cur, u)
		curTokens += n
	}
	flush()
	return chunks
}

func splitSentences(text string) []string {
	var out []string
	var b strings.Builder
	for _, r := range text {
		b.WriteRune(r)
		if r == '.' || r == '!' || r == '?' || r == '\n' {
			if s := strings.TrimSpace(b.String()); s != "" {
				out = append(out, s)
			}
			b.Reset()
		}
	}
	if s := strings.TrimSpace(b.String()); s != "" {
		out = append(out, s)
	}
	return out
}
