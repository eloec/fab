package philosophy

// builtinAxioms returns the 12 axioms from elo_philosophy.md §1.
//
// Descriptions are deliberately succinct — the canonical prose lives in the
// markdown. These exist so the runtime can refer to axioms by stable ID when
// reporting violations, generating docs, or running `fab doctor`.
func builtinAxioms() []Axiom {
	return []Axiom{
		{ID: "A1", Name: "Git is the source of truth for schema",
			Description: "The registry DB is derived state. YAML files are canonical. `fab schema apply` flows files → DB."},
		{ID: "A2", Name: "Generated artifacts are never hand-edited",
			Description: "gen/ and migrations/ are outputs of the compiler and Atlas. Fix the schema or generator, not the artifact."},
		{ID: "A3", Name: "The object store is always one table per object type",
			Description: "No EAV. The ontology defines tables; Atlas migrations make it so. Non-negotiable."},
		{ID: "A4", Name: "Apps never import provider SDKs directly",
			Description: "The generated OSDK is the only interface. Apps are portable across providers."},
		{ID: "A5", Name: "A layer cannot modify a type it does not own",
			Description: "Layers may add types, implement interfaces, attach aspects, and link to foreign types. Nothing else."},
		{ID: "A6", Name: "Cross-layer references are validated at publish time",
			Description: "A broken `extends: meta-core/User` when meta-core is inactive is a publish-time error, not a runtime failure."},
		{ID: "A7", Name: "Queries are compiled at publish time, not constructed at request time",
			Description: "Dynamic SQL string building in the hot path is prohibited. The OSDK ships pre-compiled queries."},
		{ID: "A8", Name: "Every default is the secure path",
			Description: "Least-privilege IAM, secrets adapter only, HTTPS everywhere. Less-secure behavior requires a deliberate override."},
		{ID: "A9", Name: "Every abstraction has a documented escape hatch",
			Description: "Override files for Terraform, kustomize patches for k8s, raw client for OSDK, manual SQL marker. Without escape hatches, teams fork."},
		{ID: "A10", Name: "Missing dependencies are build-time errors, not runtime failures",
			Description: "A queue resource without meta-events fails `fab build`, not the running service."},
		{ID: "A11", Name: "FAB is agentic first",
			Description: "Every interface (CLI, YAML, MCP, scaffolds) is as navigable by an agent as by a human."},
		{ID: "A12", Name: "Every technology choice must be reversible",
			Description: "Swapping providers is one line in foundry.yaml. If it requires app-code changes, the abstraction is wrong."},
	}
}
