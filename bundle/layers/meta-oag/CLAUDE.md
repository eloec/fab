# meta-oag

Ontology-Augmented Generation (elo_oag.md): the generative read surface of
the ontology. The retrieval unit is the typed object — never a text chunk.

## What this layer provides
- Schema kind: `Retriever` (schema/retrievers/*.yaml) — declared, compiled,
  version-pinned retrieval. Only query text and k bind at call time.
- Runtime: the `embedding` Function variant (`implementation.adapter:
  embedding`) — the Function owns model, source properties, and chunking.
- Adapters: facade `vector-index` (pgvector default, memory for dev).
- Tasks: `oag::embed`, `oag::embed-stale`, `oag::doctor`, `oag::test-retriever`.

## The contract
- A vector property declares shape only (`type: vector`, `dimensions`,
  optional `index` block). Never a model, source list, or chunking.
- Embedding computation lives in a Function. Swapping the model is a Function
  edit plus `fab oag embed <Type> --all` — never an object-type migration.
- Vectors are derived state: `editPolicy: function_wins` by definition; never
  returned by normal reads; touched only by KNN.
- Unstructured content joins as chunk objects (`DocChunk` with `text`,
  `ordinal`, `text_embedding`) linked to their parent with
  `on_source_delete: cascade`. Retrieval over chunks traverses back to the
  business object.

## Extension points
- New embedding provider: implement the `embedding` facade (owner: meta-ai).
- New index backend: implement the `vector-index` facade — the Index Funnel
  rebuilds it from the object store; it is never a source of truth.

## Do not
- Put a model name or source properties on an object type's vector property.
- Write vectors from pipelines or actions — only embedding Functions write
  them.
- Query the vector index directly — `nearest`/`match` are ObjectSet operators
  and carry the caller's access policies.
