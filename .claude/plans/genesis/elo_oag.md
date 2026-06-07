# ELO OAG

> Ontology-Augmented Generation. How an LLM retrieves and reasons over the ontology with typed objects as the unit of context.
> Inspired by Palantir's Ontology-Augmented Generation. The retrieval unit is the typed object — not a text chunk.
> OAG is not a RAG system bolted onto ELO. It is the generative read surface of the ontology you already have.

---

## 1. Why OAG Is a First-Class Concern

ELO already has every layer a grounded LLM needs except one. It has a typed ontology
(object types, link types, actions, functions), an object store with one table per type,
pipelines that keep objects current, an edit layer that preserves human corrections,
access control declared in schema, and an OSDK that is the only way to touch any of it.
What it does not have is a way for a language model to retrieve and reason over that
ontology.

Naive RAG fills this gap the wrong way for an ontology-first platform. It chunks
documents, embeds the chunks, stores them in a separate vector database, retrieves text
by similarity, and hands raw text to the model. The model then re-derives structure the
ontology already knows — who the customer is, what tier they are on, which orders link to
them — and it can hallucinate any of it. The vector store is a second source of truth
that drifts from the object store and has its own permission model.

OAG keeps the ontology as the single source of truth and makes the typed object the
retrieval unit: the model is grounded in objects, their properties, and their links —
structured data validated by the schema — not in free text. Retrieval runs through the
same OSDK, the same access policies, and the same edit layer as every app.

OAG is the surface that turns the ontology from something apps query into something an
LLM can query, reason over, and cite.

---

## 2. OAG vs Naive RAG vs Document Search

The difference is the retrieval unit, and everything follows from it.

| | Naive RAG | Document search (Glean-style) | OAG (ELO) |
|-|-----------|-------------------------------|-----------|
| Retrieval unit | Text chunk | Document | Typed object |
| Relationships | None | Inferred from signals | Declared link types, traversed |
| Source of truth | Separate vector DB | Separate index | The object store (no second copy) |
| Permissions | Bolted on, separate | Doc-level ACL, post-filter | Inherited from ontology access policies (`elo_ontology.md §17`) |
| Grounding | Raw text in prompt | Raw text + citations | Structured objects + links in prompt |
| Unstructured content | Chunk + embed | Crawl + index | Chunk objects linked into the graph (§7) |
| Source link-back | Rare | Citations to documents | Every object carries a source reference (§8) |
| Freshness | Re-embed job | Re-crawl | Embedding Function on the same trigger as the data |
| Hallucination surface | High — model re-derives structure | Medium | Low — structure comes from the schema |

The architectural essence: a chunk is opaque, so the model must interpret it; an object
is typed, so the model can rely on it. A document index answers "what text is relevant";
the ontology answers "what is true and what is connected to it." OAG retrieves the second
thing.

---

## 3. The Retrieval Unit Is the Object

OAG retrieves object sets, not passages. A retrieval returns `Customer` objects with their
declared properties and their live links, already permission-scoped, already merged with
the edit layer. The model receives:

```
Customer(id=c_812, name="Acme Corp", tier="enterprise", health_score=42)
  ├─ via customer_orders → [Order(id=o_5, amount=12000, status="open"), ...]
  ├─ via customer_tickets → [Ticket(id=t_9, priority="P1", status="open"), ...]
  └─ via account_owner → User(id=u_3, name="Jordan", role="csm")
```

Not three paragraphs of text that mention Acme. The model does not guess the tier or infer
the owner — those are typed properties and a typed link. When the model needs unstructured
content (a contract, a support thread, a PDF), that content is itself modeled as objects
(chunk objects, §7), so the retrieval unit is still an object with a link back to what it
belongs to.

The rest of this document is how the object becomes retrievable: vectors as a declared
shape (§4) computed by a Function (§5) through a swappable adapter (§6); unstructured text
as chunk objects (§7); how every object carries a reference back to its source (§8); the
query handle retrieval is built on (§9); how object data and embeddings are indexed
(§10–§11); how the model queries the ontology structurally (§12) and semantically (§13);
the declared retrievers that package both (§14); and how permissions are enforced for free
(§15).

---

## 4. Vector Properties

An object type declares that it has an embedding and what shape that embedding is —
nothing about how it is produced.

```yaml
# schema/objects/customer.yaml
apiVersion: fab/v1
kind: ObjectType
metadata:
  name: Customer
  layer: app
spec:
  primaryKey: id
  properties:
    - name: id
      type: string
    - name: name
      type: string
    - name: description
      type: string
    - name: name_embedding
      type: vector
      dimensions: 1536        # storage and index shape only
```

A `vector` property is a typed column with a shape, the way `type: string` has a
`max_length`. The object type does **not** name an embedding model, does **not** list which
text feeds the vector, and does **not** describe chunking. Those are computation, and
computation lives in a Function (§5). The reason is P1 and A1 of `elo_philosophy.md`: the
schema declares what exists, not how it is built. Changing the embedding model, or which
properties feed it, is a Function edit — not a change to the object type and not a
migration of the type definition.

A `vector` property is **derived state**: never written by a pipeline, never edited by a
user, always produced by an embedding Function. Its `editPolicy` is therefore
`function_wins` by definition — you may declare it explicitly, but a vector property is
function-owned whether or not you write it down.

### Storage — one embedding table per object type, never EAV

A1, A3, and X1 of `elo_philosophy.md` forbid a generic `(object_id, property, value)`
store. Vectors are no exception. The compiler materializes vector properties into a sidecar
embedding table, one per object type, Atlas-managed, 1:1 with the object table:

```sql
-- Generated by the compiler, managed by Atlas migrations — never hand-edited (A2)
CREATE TABLE customer_embeddings (
    object_id      TEXT PRIMARY KEY REFERENCES customer(id) ON DELETE CASCADE,
    name_embedding vector(1536),
    model          TEXT NOT NULL,      -- stamped by the embedding Function at write time
    model_version  TEXT NOT NULL,      -- pinned version, for re-embed detection
    content_hash   TEXT NOT NULL,      -- hash of the source text the Function read
    embedded_at    TIMESTAMPTZ NOT NULL
);
CREATE INDEX ON customer_embeddings USING hnsw (name_embedding vector_cosine_ops);
```

The `model`, `model_version`, and `content_hash` columns are written by the embedding
Function (§5), not declared on the object type. Storage records which model produced a
vector; the type definition stays free of that. It is still one typed table per object
type — typed `vector(1536)` columns, not an EAV bag. A3 holds.

### Vectors are never returned by default

The OSDK never selects a vector property in a normal object read. `osdk.customer.get(id)`
returns `name` and `description`, not the 1536 floats. Vectors are touched only by KNN
operations (§13). This keeps object reads cheap.

---

## 5. Embedding Functions

A vector is computed by a Function — the same primitive that computes `risk_score`
(`elo_ontology.md §13`). The Function is the single owner of **how** the embedding is
produced: which model, which source properties, how the text is chunked. None of that
lives on the object type.

```yaml
# schema/functions/embed_customer.yaml
apiVersion: fab/v1
kind: Function
metadata:
  name: embed_customer
  layer: app
spec:
  trigger:
    on_object_updated:
      - object_type: Customer
        properties: [name, description]   # only re-embed when the source text changes
    schedule: "0 3 * * *"                 # nightly re-embed sweep — catches any drift
  implementation:
    adapter: embedding                    # embedding-model function (cf. adapter: ai for AI functions)
    model: text-embedding-3-small         # the specific model
    chunking: none                        # none | { strategy: sentence, size: 256, overlap: 20 }
  input:
    reads:
      - object_type: Customer
        properties: [name, description]   # the text that feeds the vector
  output:
    writes:
      - object_type: Customer
        property: name_embedding          # shape (type vector, dimensions 1536) is declared on the object type — §4
        editPolicy: function_wins         # this function is the only writer
```

Everything about how the embedding is calculated is here, in the standard Function blocks:

- **`trigger.on_object_updated[].properties`** — scopes the trigger to the source
  properties, so a Customer re-embeds only when `name` or `description` changes, not on
  every write. `schedule` adds a periodic sweep that re-embeds anything that drifted.
- **`input.reads`** — the source properties, structured by object type. Change which text
  feeds the vector by editing this list; the object type does not know or care. A Function
  can also read related objects through a link (`via_link`) when the embedding should draw
  on linked context.
- **`implementation`** — the computation. `adapter: embedding` plus `model` and `chunking`
  is the embedding variant of a Function implementation — the same slot where a code
  function declares `language` + `entrypoint` and an AI function declares `adapter: ai`.
  Swap the model here, then re-embed.
- **`output.writes`** — the target vector property and its `editPolicy: function_wins`. Note
  the one difference from a scalar derived property like `risk_score` (whose `output.writes`
  restates `type: float`): a vector's shape — `type: vector` and `dimensions` — lives on the
  object type (§4), so the Function references the property and owns only its computation and
  write policy, never its shape.

Because the model lives on the Function, `fab oag doctor` validates that the model's output
dimension equals the `dimensions` declared on the target vector property (A10 — a build-time
error, not a runtime surprise).

Like all Functions, the embedding Function is **not transactional with its trigger**
(`elo_ontology.md §15`): there is a brief window where `description` is updated but
`name_embedding` is stale. This is acceptable for derived state, and the `content_hash`
makes the staleness detectable — a retriever can skip or down-rank objects whose hash no
longer matches their source text, and a nightly `on_schedule` re-embed sweeps any that
drifted. Freshness is the existing pipeline-and-function model, not a separate re-index.

### Backfill

```bash
fab oag embed Customer --all       # embed all existing objects (first rollout, or model change)
fab oag embed Customer --stale     # re-embed only where content_hash is stale
```

---

## 6. The Embedding Adapter

The embedding model sits behind a facade, like every external dependency (P3, A12). The
`embedding` facade is owned by `meta-ai`; adapters implement it per provider; the Function
(§5) names the specific model; `foundry.yaml` selects the provider.

```yaml
# foundry.yaml
adapters:
  embedding: openai          # or: anthropic | bedrock | nemo | sentence-transformers | local
  embedding_config:
    api_key: ssm://prod/openai/api-key      # resolved by the secrets adapter (FC2)
    default_model: text-embedding-3-small
    dimensions: 1536
    batch_size: 256
```

| Facade | Owner layer | Implementations |
|--------|-------------|-----------------|
| `embedding` | `meta-ai` | openai, anthropic, bedrock, nemo, sentence-transformers, local |
| `vector-index` | `meta-elo` | pgvector, qdrant, lancedb, pinecone (see §11) |

Swapping providers is a one-line change in `foundry.yaml` plus a re-embed — `fab oag embed
<type> --all`. App and retriever code never name a provider; they reference the vector
property. The query side and the index side must agree on the model: a retriever embeds the
query with the same model the property was built with, and `fab oag doctor` fails loudly on a
mismatch (A10). A12 holds: the embedding model is a reversible choice, and it is reversed in
the Function and the adapter, never in the schema.

---

## 7. Chunk Objects

Unstructured content joins the ontology as typed objects, not as rows in a foreign vector
store. The pattern is the chunk object — text split for retrieval, with a vector and a link
back to its parent.

```yaml
# schema/objects/doc_chunk.yaml
apiVersion: fab/v1
kind: ObjectType
metadata:
  name: DocChunk
  layer: app
spec:
  primaryKey: id
  properties:
    - name: id
      type: string
    - name: text
      type: string
      indexed: true            # full-text indexed for lexical retrieval (§13)
    - name: ordinal
      type: int
    - name: text_embedding
      type: vector
      dimensions: 1536         # shape only — an embedding Function owns how it is built (§5)
```

```yaml
# schema/links/contract_chunks.yaml
apiVersion: fab/v1
kind: LinkType
metadata:
  name: ContractChunks
spec:
  source: { layer: app, type: Contract }
  target: { layer: app, type: DocChunk }
  cardinality: one_to_many
  reverseName: contract
  on_source_delete: cascade
```

Chunk objects are populated by an ingestion pipeline (`elo_pipelines.md`) using the `s3`
source for files or the `ai` source for text extraction, chunking the text and emitting one
`DocChunk` per chunk with its link to the parent. An embedding Function embeds each chunk.
Retrieval over chunks returns typed objects that traverse straight back to the business
object they describe — a chunk hit on a contract clause resolves to the `Contract`, which
links to the `Customer`.

A multi-vector document is therefore modeled as many linked single-vector chunk objects —
not a special multi-vector column — which stays inside the one-table-per-type discipline and
reuses link traversal for hydration.

---

## 8. Source References

Glean returns answers that link back to the source documents they came from; its
architecture stores the embeddings and the graph in a search index plus a relational store
and cites sources in chat (see the Glean + Amazon Bedrock writeup,
https://aws.amazon.com/blogs/awsmarketplace/transform-enterprise-search-knowledge-discovery-glean-amazon-bedrock/).
OAG needs the same property: every retrieved object must be traceable back to where it came
from, so an answer can cite a record and a user can open it.

Because objects in ELO are populated by pipelines from source systems, the source is known
at ingestion time. A small interface carries it:

```yaml
# schema/interfaces/sourced.yaml
apiVersion: fab/v1
kind: Interface
metadata:
  name: Sourced
  layer: meta-oag
spec:
  properties:
    - name: source_system     # "salesforce" | "zendesk" | "s3" | ...
      type: string
    - name: source_record_id  # the primary key in the source system
      type: string
    - name: source_url        # a deep link back to the original record or document
      type: string
      nullable: true
```

An object type that comes from a source implements `Sourced`, and the pipeline mapping fills
the three properties from the source row (`elo_pipelines.md`):

```yaml
# schema/objects/customer.yaml
spec:
  implements: [Sourced]       # Customer carries a reference back to its CRM record
```

Retrieval includes the source reference in its projection so the model can cite it and a UI
can render a link. For chunk objects the citation is a chain: the `DocChunk` links to its
parent (`Contract`), and the parent implements `Sourced`, so a chunk hit resolves to the
contract and the contract's `source_url`. The chunk's `ordinal` pins the location within the
document. Nothing about citation is special-cased — it is an interface, a pipeline mapping,
and a link traversal the ontology already supports.

This is the difference between citing a passage and citing a record: a document index can
point at the text it returned; OAG points at the typed object, and the object points at its
origin in the system it was ingested from.

---

## 9. ObjectSet

Retrieval is built on the ObjectSet, so it is worth defining precisely. An **ObjectSet** is
ELO's query unit (introduced in `elo_ontology.md §2`): a typed, filtered, permission-scoped
handle to a set of object instances. It is *lazy* — it describes a query, it is not the rows
yet — and *composable* — you build it up with operators and it executes only when you
materialize it (iterate it, count it, take a page).

The operators an ObjectSet supports:

| Operator | What it does |
|----------|--------------|
| `filter` | Narrow by a property condition or a link condition (`tier="enterprise"`, `customer_id=cid`) |
| `sort` | Order by a property |
| `aggregate` | Count, sum, average, group over the set |
| `traverse` | Follow a typed link to the related ObjectSet — a graph hop, also called a search-around |
| `nearest` | (added by OAG, §13) vector KNN over a vector property |
| `match` | (added by OAG, §13) lexical relevance over an indexed text property |

```python
# An ObjectSet describing enterprise customers in a fleet, with their open orders
accounts = (
    osdk.customer
        .filter(tier="enterprise")            # a condition — still no rows fetched
        .filter(fleet_id="f_3")               # composes — narrows further
)
open_orders = accounts.traverse("customer_orders").filter(status="open")  # a graph hop
# nothing has executed yet; it runs when materialized:
for order in open_orders:                     # now it executes, as one compiled query
    ...
```

Two properties matter for everything downstream. First, an ObjectSet is produced and
consumed only through the OSDK, so it always carries the caller's access policies — there is
no way to hold an ObjectSet that escapes permission scoping (§15). Second, an ObjectSet is
compiled, not built as a string at request time: the query engine turns the composed
operators into one fixed, plan-cacheable query (A7, X2 of `elo_philosophy.md`). The
**ObjectSet query engine** is the runtime component that serves these queries; both
structured query (§12) and semantic retrieval (§13) are ObjectSet operations that engine
runs.

---

## 10. The Index Funnel

An ObjectSet operator like `match` or `nearest` cannot scan every row on every query and
stay fast. It reads prebuilt indexes. The component that builds and maintains those indexes
is the **Index Funnel** — ELO's equivalent of Palantir's Object Data Funnel.

Palantir separates two things most systems conflate: the store that holds canonical object
data, and the indexes that make objects searchable. Its Object Data Funnel materializes
object data into specialized search and vector indexes, incrementally, decoupled from the
nodes that serve queries, so indexing and serving scale independently. ELO takes the same
split.

```
WRITES (truth)                  INDEX FUNNEL                    READS (serving)
──────────────                  ────────────                    ───────────────
pipelines ─┐                                          ┌──► lexical index ─┐
Functions ─┼─► object store ───► Index Funnel ────────┤    (full-text)    ├─► ObjectSet
Actions   ─┘   (Atlas tables,    (incremental,        └──► vector index ──┘    query engine
               source of truth)   decoupled)               (HNSW, §11)         .match / .nearest
```

What the Index Funnel does:

- **Inputs.** It observes writes to the object store from the three writers ELO already has —
  pipelines (`elo_pipelines.md`) landing or updating objects, embedding and other Functions
  writing derived properties (`elo_ontology.md §13`), and Actions applying user edits
  (`elo_ontology.md §15`).
- **Outputs.** It maintains two derived index structures over that data: the **lexical
  index** (an inverted full-text index over properties marked `indexed: true`, which backs
  `match`) and the **vector index** (the ANN index over vector properties, which backs
  `nearest`, §11).
- **Incremental.** When an object's indexed text changes, the Funnel reindexes that object's
  lexical entry; when an embedding Function rewrites a vector property, the Funnel updates
  that vector in the ANN index. It does not rebuild the world on every write.
- **Decoupled from serving.** The Funnel writes indexes; the ObjectSet query engine reads
  them. Indexing throughput and query latency are separate concerns, which is the property
  that let Palantir run two object-store generations in parallel for years
  (`elo_ontology.md §18`).

The Funnel is not a source of truth and never holds one. The object tables are canonical
(A1, A3); the lexical and vector indexes are derived and rebuildable from them. If an index
is corrupted or a backend is swapped (§11), the Funnel rebuilds it from the object store —
the same way `fab oag embed --all` rebuilds embeddings. This is the boundary that makes the
indexing substrate replaceable without touching schema or apps.

---

## 11. The Vector Index Backend

`nearest` (§13) finds the objects whose embedding is closest to a query embedding. Doing that
by computing the distance to every vector is linear in the corpus and too slow past a few
thousand objects. A **vector index** is a data structure that answers "which vectors are
nearest to this one" in sublog time by trading exactness for speed — **approximate
nearest-neighbor (ANN)** search. The default backend is **HNSW** (Hierarchical Navigable
Small World), a layered proximity graph that walks from coarse to fine neighbors; it is the
index `pgvector` builds and the one the CREATE TABLE in §4 declares. The query itself is a
**KNN** (k-nearest-neighbor) lookup: return the `k` closest vectors.

Like the object store (`elo_ontology.md §18`), the vector index sits behind the ObjectSet
query engine, which is the abstraction boundary. The default backend is pgvector — HNSW
indexes co-located in the object store database, maintained by the Index Funnel (§10), so
there is no second datastore to provision, secure, or keep in sync.

```
ObjectSet query engine          ← the abstraction boundary (the KNN / `nearest` operator lives here)
   ↓
   ├── pgvector      current default — HNSW, in the object store DB
   ├── qdrant        external vector DB for very large corpora
   ├── lancedb       embedded columnar vector store
   └── <future>      swap without touching apps, schema, or retrievers
```

The index is configured per vector property — this is storage configuration, not
computation, so it stays on the property (the model that fills the property stays on the
Function, §5):

```yaml
# schema/objects/customer.yaml
spec:
  properties:
    - name: name_embedding
      type: vector
      dimensions: 1536
      index:
        kind: hnsw
        m: 16                 # graph connectivity — higher = better recall, more memory
        ef_construction: 200  # build-time search width — higher = better recall, slower build
        metric: cosine        # cosine | inner_product | l2 — must match how the model was trained
```

The three knobs trade recall against cost: `m` and `ef_construction` raise recall at the
price of memory and build time; `metric` must match the embedding model's training geometry
(cosine for most text models). The `index` block is the same kind of declaration as
`indexed: true` on a scalar property.

Keeping vectors in PostgreSQL alongside the object tables is what makes §15 work: a KNN query
and the row and property access filters run in the same query against the same rows, so
permission enforcement is not a separate post-filter. A dedicated vector DB becomes
worthwhile only at corpus sizes where pgvector HNSW recall or latency degrades; because the
backend is behind the query engine, that migration is a `foundry.yaml` change and a re-index
the Funnel performs, never an app rewrite.

---

## 12. Object Query

OAG exposes the ontology to a model through two query surfaces. The first is **object
query**: structured retrieval over a configured set of object types. It is the precise,
navigate-and-fetch surface — the analogue of Palantir's object query tool, which lets you
add multiple object types, specify the accessible properties to keep queries token-efficient,
and then filter, aggregate, inspect, and traverse links over those objects.

An object query is configured, not open-ended. You list the object types it may touch and,
per type, the properties it may read:

```yaml
# an object-query configuration (used standalone, or embedded in a Retriever — §14)
objects:
  - object_type: Customer
    properties: [id, name, tier, health_score]     # accessible properties — projection for token efficiency
  - object_type: Order
    properties: [id, amount, status, created_at]
  - object_type: Ticket
    properties: [id, priority, status]
operations: [filter, aggregate, inspect, traverse]
traverse: [customer_orders, customer_tickets, account_owner]   # the links it may follow
```

The four operations, each an ObjectSet operation (§9):

- **filter** — narrow a type by property or link conditions (`tier="enterprise"`,
  `status="open"`).
- **aggregate** — count, sum, average, or group over a set (open tickets per customer).
- **inspect** — load one specific object's accessible properties (the full, projected record
  for `c_812`).
- **traverse** — follow a configured typed link to the related objects (from a customer to
  its orders).

Two design points carry over directly from the Palantir model. **Accessible-property
projection** is the token-efficiency lever: the model is shown only the properties the
configuration lists, not every column, so context stays small and the model is not handed
fields it should not reason over. **Multiple object types in one configuration** let a single
query surface span the entities a task needs — customers, their orders, their tickets —
without opening the whole ontology. And because every operation is an ObjectSet operation, an
object query is permission-scoped by construction (§15): the configured properties are
further trimmed to what the caller may see.

Object query is for when the model knows what it is looking for and how to navigate to it.
Semantic retrieval (§13) is for when it does not.

---

## 13. Hybrid Retrieval

The second query surface is **semantic retrieval**: finding objects by meaning when there is
no exact filter to write. It adds the two ObjectSet operators introduced in §9 — `nearest`
(vector KNN, §11) and `match` (lexical relevance over the Funnel's full-text index) — and
fuses them.

```python
# Vector KNN over a permission-scoped, type-filtered object set
similar = await (
    osdk.customer
        .filter(tier="enterprise")                 # symbolic pre-filter — narrows the candidate set
        .nearest("name_embedding", query_vec, k=20) # KNN within that set
)

# Lexical relevance over indexed text
keyword = await (
    osdk.doc_chunk
        .filter(contract__customer_id=cid)
        .match("text", "force majeure")
        .limit(20)
)
```

### Order of operations

1. **Symbolic pre-filter.** `filter(...)` narrows to a typed, permission-scoped candidate set
   before any similarity math runs. KNN over a small typed set is faster and more precise than
   KNN over an undifferentiated vector space, and the filter is where access control bites
   (§15).
2. **Optional query preprocessing.** A retriever may rewrite the query (strip stopwords,
   expand synonyms) or use HyDE — generate a hypothetical answer with the model and embed that.
   Optional, declared on the retriever.
3. **Embed the query** with the vector property's model (the model named in the embedding
   Function for that property, §5).
4. **Retrieve** semantically (`nearest`) and lexically (`match`) in parallel.
5. **Fuse** the two ranked lists with Reciprocal Rank Fusion — `RRFscore(o) = Σ 1/(k +
   rank(o))`, default `k=60` (Cormack, Clarke & Büttcher, SIGIR 2009). Lexical catches exact
   names and identifiers; vector catches paraphrase; RRF lets each vote.
6. **Hydrate** by traversing typed links (search-around) to pull related objects into context,
   depth-limited to 3 hops (`elo_ontology.md §10`; beyond that, use the Apache AGE async read
   replica described there).

### Filtered ANN and the exact-search fallback

The KNN operator applies the symbolic and permission predicates as a pre-filter, then runs
approximate nearest-neighbor search within the surviving candidates. When the filter is highly
selective, the engine falls back to exact KNN — approximate search over a handful of rows buys
nothing and costs recall. This threshold is a backend tuning parameter, not something a
retriever author sets.

---

## 14. Retrievers

A retriever is the declared, compiled, version-pinned packaging of a retrieval — object query
(§12), semantic retrieval (§13), or both — that an application or LLM integration invokes by
name. It is to retrieval what a pre-compiled Query (`elo_osdk.md §4`) is to a hand-written one:
the shape is fixed at `fab schema publish`, so there is no dynamic query construction in the
hot path (A7, X2). Only the query text and `k` are bound parameters.

```yaml
# schema/retrievers/find_accounts.yaml
apiVersion: fab/v1
kind: Retriever
metadata:
  name: find_accounts
  layer: app
spec:
  description: "Find customer accounts relevant to a natural-language description."
  # object-query surface (§12) — the structured types and accessible properties this retriever exposes
  objects:
    - object_type: Customer
      properties: [id, name, tier, health_score, source_url]   # source_url for citation (§8)
  operations: [filter, aggregate, inspect, traverse]
  # semantic surface (§13)
  query_preprocessing: none          # none | extract | synonyms | hyde
  retrieve:
    semantic:
      property: name_embedding
      k: 20
    lexical:
      property: description
      k: 20
    fusion: rrf                       # rrf | semantic_only | lexical_only
  hydrate:
    traverse: [customer_orders, account_owner]
    depth: 1
  returns:
    properties: [id, name, tier, health_score, source_url]   # projected for token efficiency
```

The compiler emits a version-pinned retriever module the same way it emits query modules. The
retriever runs entirely through the OSDK, so it inherits the caller's access policies and
edit-layer merge with no extra code, and its `returns` projection includes the source
reference so callers can cite results (§8).

```bash
fab oag retriever test find_accounts --query "logistics companies at churn risk" --as user:alice
```

---

## 15. Permission-Scoped Retrieval

This is the property that makes OAG safe by construction, and it is inherited rather than
rebuilt. Retrieval is an ObjectSet operation, ObjectSets go through the OSDK, and the OSDK
enforces the ontology's access policies (`elo_ontology.md §17`). Therefore:

- The KNN candidate set is the **post-access-policy** row set. Vectors of objects the caller
  cannot see are never in the candidate pool.
- **Property-level exclusions apply to the text and the vector.** If a role cannot see
  `internal_risk_notes`, it cannot retrieve over an embedding the Function built from it, and
  that text never enters a prompt. The same trimming applies to an object query's accessible
  properties (§12).
- **Not found = access denied** holds for retrieval too. A denied object is absent from
  results; the model is never told it exists.
- **Multi-tenant isolation** (`isolation_key`) is a compile-time guarantee on retrievers as on
  every other query.

The application or LLM integration that invokes a retriever runs it under the invoking user's
OSDK token, so retrieval can only ever surface what that user could read directly. There is no
second permission model to keep in sync. Every retrieval is written to `ont_audit_log` as a
read by the invoking actor.

---

## 16. The `meta-oag` Layer

OAG ships as an opt-in layer, like every capability above `meta-elo`. It depends on `meta-elo`
(ontology runtime, ObjectSet query engine, Index Funnel, OSDK) and `meta-ai` (the embedding
adapters).

```yaml
# layers/meta-oag/layer.yaml
apiVersion: fab/v1
kind: Layer
metadata:
  name: meta-oag
  version: 1.0.0
  origin: upstream
spec:
  dependsOn:
    - { name: meta-elo, version: ">=1.0.0, <2.0.0" }
    - { name: meta-ai,  version: ">=1.0.0, <2.0.0" }
  provides:
    kinds:        [Retriever]                       # the schema kind OAG registers
    interfaces:   [Sourced]                         # source-reference interface (§8)
    runtimes:     [embedding]                       # the managed embedding Function runtime (§5)
    adapters:
      - { facade: vector-index, implementations: [pgvector, qdrant, lancedb] }
    tasks:
      justfile: justfile
      namespace: oag
```

```yaml
# foundry.yaml
layers:
  - meta-core
  - meta-ai
  - meta-oag           # opt-in — not assumed present
adapters:
  embedding: openai
  vector-index: pgvector
```

Adding `meta-oag` makes `Retriever` a valid schema kind, registers the `embedding` Function
runtime and the `Sourced` interface, and surfaces `fab oag` tasks; removing it makes them
disappear (FC3). Retrievers and vector properties are queryable over the `meta-elo` MCP server
(FC4): a tool can ask `oag.retrievers()` or `ontology.type("Customer")` and learn which
properties are embedded and what the retrievers return — navigation from declarations, no
source reading.

---

## 17. Repository Structure

```
schema/
├── objects/
│   ├── customer.yaml          # vector properties (shape only); implements Sourced (§8)
│   └── doc_chunk.yaml         # chunk object type
├── interfaces/
│   └── sourced.yaml           # source-reference interface (provided by meta-oag)
├── links/
│   └── contract_chunks.yaml
├── functions/
│   └── embed_customer.yaml    # embedding Functions — own the model, source, chunking
├── retrievers/                # declared retrieval (object query + semantic)
│   └── find_accounts.yaml
└── policies/
    └── customer_access.yaml   # access policies retrieval inherits (§15)

pipelines/
└── ingest_contracts.yaml      # lands Contract + DocChunk objects; embedding follows
```

Retrievers are first-class schema citizens, versioned with the ontology and compiled at
`fab schema publish` — not scripts in `tools/`.

---

## 18. FDE Workflow

```bash
# Add OAG to the stack
fab layer add meta-oag
fab adapter set embedding openai
fab adapter set vector-index pgvector

# Add a vector property (shape) + its embedding Function (computation), then embed
# (edit schema/objects/customer.yaml: add name_embedding {type: vector, dimensions: 1536})
# (add schema/functions/embed_customer.yaml: trigger/implementation/input/output)
fab schema generate && fab schema migrate apply
fab oag embed Customer --all

# Scaffold a retriever (agent-driven, A11 / P9)
fab new retriever find_accounts --target Customer --semantic name_embedding --objects "Customer,Order,Ticket"

# Test retrieval as a specific user (verifies permission scoping)
fab oag retriever test find_accounts --query "churn-risk logistics accounts" --as user:alice

# Health checks (build-time)
fab oag doctor               # vector dim vs model mismatch, missing source refs, stale embeddings
fab oag doctor --assert-current
```

`fab schema publish && fab oag doctor --assert-current` runs in CI on every schema change, the
same contract as `fab osdk status --assert-current` (`elo_osdk.md §9`).

---

## 19. Design Rules

1. **The retrieval unit is the object** — OAG retrieves typed object sets with their links,
   never raw text chunks. Unstructured content becomes chunk objects linked into the graph (§7).
2. **A vector property declares shape, not computation** — the object type declares
   `type: vector` and `dimensions`; it never names a model, source properties, or chunking.
3. **Embedding computation lives in a Function** — the embedding Function owns the model, the
   source properties, and chunking, via `implementation`, `input.reads`, and `output.writes`.
   Swapping the model is a Function edit, not an object-type migration (P1, A1).
4. **One embedding table per object type** — typed `vector(n)` columns in an Atlas-managed
   sidecar, never an EAV embeddings store (A3, X1). Vectors are never returned by default.
5. **The embedding model and vector index are behind facades** — one-line swap in
   `foundry.yaml` plus a re-embed (A12); query and index models must match or `fab oag doctor`
   fails (A10).
6. **Every object carries a source reference** — objects implement `Sourced`, filled by the
   pipeline; retrieval projects it so answers cite the record and link back to its origin (§8).
7. **The object store is truth; indexes are derived** — the Index Funnel maintains the lexical
   and vector indexes from the object tables, incrementally and decoupled from serving, and
   rebuilds them on demand. It never holds a source of truth (§10).
8. **An ObjectSet is lazy, composable, and permission-scoped** — it describes a query that
   compiles to fixed SQL; it cannot escape the caller's access policies (§9, A7).
9. **Object query projects only accessible properties** — multiple object types, each with a
   listed property set, supporting filter, aggregate, inspect, and traverse; projection keeps
   context token-efficient and bounds what the model sees (§12).
10. **Retrieval is an ObjectSet operation** — `nearest` and `match` compose with `filter` and
    `traverse`; KNN runs over a symbolic, permission-scoped candidate set, fused with RRF (§13).
11. **Retrievers are compiled and version-pinned** — declared in schema, fixed shape at publish;
    only query text and `k` are bound parameters (A7, X2).
12. **Permissions are inherited, not rebuilt** — retrieval goes through the OSDK, so access
    policies, property exclusions, isolation keys, and not-found-equals-denied apply for free.
    There is no second permission model.
