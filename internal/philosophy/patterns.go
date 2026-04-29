package philosophy

// builtinPatterns returns the 10 patterns from elo_philosophy.md §2.
//
// Patterns are the right answers to recurring design questions. They are not
// enforceable like axioms — they are guidance the catalog publishes so agents
// and humans can find them by ID.
func builtinPatterns() []Pattern {
	return []Pattern{
		{ID: "P1", Name: "Declare what, not how",
			Description: "Apps declare type: queue, not type: sqs-queue. The what is stable; the how varies per environment."},
		{ID: "P2", Name: "Convention over configuration",
			Description: "The directory layout is the documentation. New conventions, not exceptions, when something has no obvious home."},
		{ID: "P3", Name: "Facades for all external integrations",
			Description: "Every external service is accessed through a facade. foundry.yaml selects the adapter."},
		{ID: "P4", Name: "Aspects for cross-layer extension",
			Description: "A layer adds behavior to a foreign type via Aspect. The owning layer's type definition is never modified."},
		{ID: "P5", Name: "Hooks for extensibility without ownership",
			Description: "Schema/Action/Deploy/Task hooks. Missing hooks are a framework gap, not a fork-the-layer signal."},
		{ID: "P6", Name: "Lock files for reproducibility",
			Description: "foundry.lock pins every layer version + digest. Updated only by `fab resolve`. Never hand-edited."},
		{ID: "P7", Name: "Atomic commits: schema + gen + migrations together",
			Description: "A schema change, its generated artifacts, and its migration are committed in one commit. CI fails otherwise."},
		{ID: "P8", Name: "The 15-minute company as a design constraint",
			Description: "Every architectural decision is evaluated against: does it make the 15-minute demo harder?"},
		{ID: "P9", Name: "Scaffolds produce working starting points",
			Description: "fab new outputs valid, runnable code — not empty stubs. Scaffolds follow conventions; they are not placeholders."},
		{ID: "P10", Name: "Explicit over implicit at layer boundaries",
			Description: "Schema contributions are declared in layer.yaml. App resources are declared in app.yaml. Nothing is inferred from imports."},
	}
}
