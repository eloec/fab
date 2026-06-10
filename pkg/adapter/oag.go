package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/fab-oss/foundry/pkg/elo/oag"
	"github.com/fab-oss/foundry/pkg/elo/store"
)

// OAG facades (elo_oag.md §6): the embedding model and the vector index sit
// behind facades like every external dependency (P3, A12). `meta-ai` owns
// `embedding`; `meta-elo`/`meta-oag` own `vector-index`. Swapping providers
// is a one-line foundry.yaml change plus a re-embed / re-index.

const (
	// FacadeEmbedding is the embedding-model facade (owner: meta-ai).
	FacadeEmbedding Facade = "embedding"
	// FacadeVectorIndex is the ANN index facade (owner: meta-elo / meta-oag).
	FacadeVectorIndex Facade = "vector-index"
)

// EmbeddingFacade is the contract embedding adapters satisfy. It extends the
// engine-side oag.Embedder with the Adapter marker so the registry can serve
// it.
type EmbeddingFacade interface {
	Adapter
	oag.Embedder
}

// VectorIndexFacade is the contract for ANN index backends (elo_oag.md §10).
// The Index Funnel writes through Upsert/Delete; the ObjectSet query engine
// reads through Nearest. Indexes are derived and rebuildable — never a source
// of truth (§9).
type VectorIndexFacade interface {
	Adapter
	Upsert(ctx context.Context, objType, property, id string, vec []float32) error
	Delete(ctx context.Context, objType, property, id string) error
	Nearest(ctx context.Context, objType, property string, query []float32, candidates map[string]bool, k int) ([]store.Scored, error)
}

// ---- embedding: local (deterministic dev embedder) ----

// LocalEmbedding wraps the deterministic dev embedder ("fab-local-embed",
// 64 dims) — offline, stable, exercises the whole OAG pipeline.
type LocalEmbedding struct {
	inner oag.LocalEmbedder
}

// Facade implements Adapter.
func (LocalEmbedding) Facade() Facade { return FacadeEmbedding }

// Name implements Adapter.
func (LocalEmbedding) Name() string { return "local" }

// Embed implements oag.Embedder.
func (l LocalEmbedding) Embed(ctx context.Context, model string, texts []string) ([][]float32, error) {
	return l.inner.Embed(ctx, model, texts)
}

// ModelVersion implements oag.Embedder.
func (l LocalEmbedding) ModelVersion(model string) string { return l.inner.ModelVersion(model) }

// ---- embedding: openai (real HTTP, stdlib only) ----

// OpenAIEmbedding calls the OpenAI embeddings API
// (POST {base_url}/v1/embeddings) with a bearer key resolved through the
// secrets facade before injection (FC2 — the adapter never sees ssm:// refs).
type OpenAIEmbedding struct {
	apiKey  string
	baseURL string
	client  *http.Client
	batch   int
}

// NewOpenAIEmbedding builds the adapter from foundry.yaml embedding_config.
func NewOpenAIEmbedding(cfg Config) (Adapter, error) {
	key, err := cfg.Require("api_key")
	if err != nil {
		return nil, err
	}
	return &OpenAIEmbedding{
		apiKey:  key,
		baseURL: strings.TrimRight(cfg.Get("base_url", "https://api.openai.com"), "/"),
		client:  http.DefaultClient,
		batch:   cfg.GetInt("batch_size", 256),
	}, nil
}

// Facade implements Adapter.
func (*OpenAIEmbedding) Facade() Facade { return FacadeEmbedding }

// Name implements Adapter.
func (*OpenAIEmbedding) Name() string { return "openai" }

// Embed implements oag.Embedder against the live API, batching per
// embedding_config.batch_size.
func (o *OpenAIEmbedding) Embed(ctx context.Context, model string, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += o.batch {
		end := min(start+o.batch, len(texts))
		body, _ := json.Marshal(map[string]any{"model": model, "input": texts[start:end]})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/v1/embeddings", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+o.apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := o.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("embedding adapter openai: %w", err)
		}
		var parsed struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		err = json.NewDecoder(resp.Body).Decode(&parsed)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("embedding adapter openai: bad response: %w", err)
		}
		if parsed.Error != nil {
			return nil, fmt.Errorf("embedding adapter openai: %s", parsed.Error.Message)
		}
		sort.Slice(parsed.Data, func(i, j int) bool { return parsed.Data[i].Index < parsed.Data[j].Index })
		for _, d := range parsed.Data {
			out = append(out, d.Embedding)
		}
	}
	return out, nil
}

// ModelVersion pins the provider model name itself — OpenAI versions models
// by name.
func (*OpenAIEmbedding) ModelVersion(model string) string { return model }

// ---- embedding: mock (records calls, deterministic output) ----

// MockEmbedding records every Embed call and returns deterministic local
// vectors — design rule 5: every facade has a mock.
type MockEmbedding struct {
	mu    sync.Mutex
	inner oag.LocalEmbedder
	Calls []MockEmbedCall
}

// MockEmbedCall is one recorded Embed invocation.
type MockEmbedCall struct {
	Model string
	Texts []string
}

// Facade implements Adapter.
func (*MockEmbedding) Facade() Facade { return FacadeEmbedding }

// Name implements Adapter.
func (*MockEmbedding) Name() string { return "mock" }

// Embed implements oag.Embedder, recording the call.
func (m *MockEmbedding) Embed(ctx context.Context, model string, texts []string) ([][]float32, error) {
	m.mu.Lock()
	m.Calls = append(m.Calls, MockEmbedCall{Model: model, Texts: append([]string{}, texts...)})
	m.mu.Unlock()
	return m.inner.Embed(ctx, model, texts)
}

// ModelVersion implements oag.Embedder.
func (m *MockEmbedding) ModelVersion(model string) string { return "mock/" + model }

// ---- vector-index: memory (exact, in-process) ----

// MemoryVectorIndex is the in-process exact index — the dev backend and the
// reference implementation of the facade.
type MemoryVectorIndex struct {
	mu   sync.RWMutex
	vecs map[string]map[string][]float32 // objType/property → id → vec
}

func memoryVectorKey(objType, property string) string { return objType + "/" + property }

// Facade implements Adapter.
func (*MemoryVectorIndex) Facade() Facade { return FacadeVectorIndex }

// Name implements Adapter.
func (*MemoryVectorIndex) Name() string { return "memory" }

// Upsert implements VectorIndexFacade.
func (m *MemoryVectorIndex) Upsert(_ context.Context, objType, property, id string, vec []float32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vecs == nil {
		m.vecs = map[string]map[string][]float32{}
	}
	key := memoryVectorKey(objType, property)
	if m.vecs[key] == nil {
		m.vecs[key] = map[string][]float32{}
	}
	m.vecs[key][id] = vec
	return nil
}

// Delete implements VectorIndexFacade.
func (m *MemoryVectorIndex) Delete(_ context.Context, objType, property, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.vecs[memoryVectorKey(objType, property)], id)
	return nil
}

// Nearest implements VectorIndexFacade with exact cosine KNN.
func (m *MemoryVectorIndex) Nearest(_ context.Context, objType, property string, query []float32, candidates map[string]bool, k int) ([]store.Scored, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var hits []store.Scored
	for id, vec := range m.vecs[memoryVectorKey(objType, property)] {
		if candidates != nil && !candidates[id] {
			continue
		}
		hits = append(hits, store.Scored{ID: id, Score: store.Cosine(query, vec)})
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
	return hits, nil
}

// ---- vector-index: pgvector (SQL through the database facade) ----

// PgvectorIndex serves the facade against the pgvector extension in the
// object-store database — HNSW indexes co-located with the object tables, so
// permission filters and KNN run in the same query (elo_oag.md §10). The
// embedding sidecar tables are provisioned by gen/sql/objects.sql (A2).
type PgvectorIndex struct {
	db DatabaseFacade
}

// NewPgvectorIndex builds the adapter over an injected database facade.
func NewPgvectorIndex(db DatabaseFacade) *PgvectorIndex { return &PgvectorIndex{db: db} }

// Facade implements Adapter.
func (*PgvectorIndex) Facade() Facade { return FacadeVectorIndex }

// Name implements Adapter.
func (*PgvectorIndex) Name() string { return "pgvector" }

func pgTable(objType string) string {
	var b strings.Builder
	for i, r := range objType {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r + 32)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String() + "_embeddings"
}

func pgVecLiteral(vec []float32) string {
	parts := make([]string, len(vec))
	for i, v := range vec {
		parts[i] = fmt.Sprintf("%g", v)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// Upsert implements VectorIndexFacade.
func (p *PgvectorIndex) Upsert(ctx context.Context, objType, property, id string, vec []float32) error {
	sql := fmt.Sprintf(
		"INSERT INTO %s (object_id, %s, model, model_version, content_hash, embedded_at) VALUES (?, ?::vector, '', '', '', now()) ON CONFLICT (object_id) DO UPDATE SET %s = EXCLUDED.%s",
		pgTable(objType), property, property, property)
	return p.db.Exec(ctx, sql, id, pgVecLiteral(vec))
}

// Delete implements VectorIndexFacade.
func (p *PgvectorIndex) Delete(ctx context.Context, objType, property, id string) error {
	return p.db.Exec(ctx, fmt.Sprintf("DELETE FROM %s WHERE object_id = ?", pgTable(objType)), id)
}

// Nearest implements VectorIndexFacade. The candidate set rides into the
// query as a predicate so filtering happens before the ANN walk; with a
// highly selective filter pgvector falls back to exact scan server-side
// (elo_oag.md §12 — filtered ANN and the exact-search fallback).
func (p *PgvectorIndex) Nearest(ctx context.Context, objType, property string, query []float32, candidates map[string]bool, k int) ([]store.Scored, error) {
	sql := fmt.Sprintf("SELECT object_id, 1 - (%s <=> ?::vector) AS score FROM %s", property, pgTable(objType))
	args := []any{pgVecLiteral(query)}
	if candidates != nil {
		ids := make([]string, 0, len(candidates))
		for id := range candidates {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		sql += " WHERE object_id IN (" + placeholders + ")"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	sql += fmt.Sprintf(" ORDER BY %s <=> ?::vector LIMIT %d", property, k)
	args = append(args, pgVecLiteral(query))
	rows, err := p.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	var hits []store.Scored
	for _, r := range rows {
		id, _ := r["object_id"].(string)
		score, _ := r["score"].(float64)
		hits = append(hits, store.Scored{ID: id, Score: score})
	}
	return hits, nil
}

// ---- registration ----

func init() {
	Default().Register(FacadeEmbedding, "local", func(Config) (Adapter, error) {
		return LocalEmbedding{inner: oag.LocalEmbedder{Dims: 64}}, nil
	})
	Default().Register(FacadeEmbedding, "mock", func(Config) (Adapter, error) {
		return &MockEmbedding{inner: oag.LocalEmbedder{Dims: 64}}, nil
	})
	Default().Register(FacadeEmbedding, "openai", NewOpenAIEmbedding)
	Default().RegisterNotInstalled(FacadeEmbedding, "anthropic", "the anthropic embedding adapter ships with meta-ai's provider pack")
	Default().RegisterNotInstalled(FacadeEmbedding, "bedrock", "the bedrock embedding adapter ships with meta-ai's provider pack")
	Default().RegisterNotInstalled(FacadeEmbedding, "nemo", "the nemo embedding adapter ships with meta-ai's provider pack")
	Default().RegisterNotInstalled(FacadeEmbedding, "sentence-transformers", "run a local sentence-transformers server and use the openai-compatible adapter with base_url")

	Default().Register(FacadeVectorIndex, "memory", func(Config) (Adapter, error) {
		return &MemoryVectorIndex{}, nil
	})
	Default().Register(FacadeVectorIndex, "pgvector", func(cfg Config) (Adapter, error) {
		dsn := cfg.Get("dsn", "")
		if dsn == "" {
			return nil, fmt.Errorf("vector-index adapter pgvector: config key %q is required (the object-store DSN)", "dsn")
		}
		db, err := Default().Build(FacadeDatabase, cfg.Get("database_adapter", "postgres"), Config{"dsn": dsn})
		if err != nil {
			return nil, err
		}
		return NewPgvectorIndex(db.(DatabaseFacade)), nil
	})
	Default().RegisterNotInstalled(FacadeVectorIndex, "qdrant", "the qdrant adapter ships as a separate provider pack")
	Default().RegisterNotInstalled(FacadeVectorIndex, "lancedb", "the lancedb adapter ships as a separate provider pack")
}
