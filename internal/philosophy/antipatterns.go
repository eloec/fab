package philosophy

// builtinAntiPatterns returns the 9 anti-patterns from elo_philosophy.md §3.
//
// Each entry pairs the anti-pattern with the correct alternative referenced
// from the doc. Surfacing them programmatically lets `fab doctor` report not
// only what is wrong but the canonical fix.
func builtinAntiPatterns() []AntiPattern {
	return []AntiPattern{
		{ID: "X1", Name: "EAV in the object store",
			Why:     "Every object read becomes N JOINs. Query planner is blind. Type enforcement leaks to the application.",
			Correct: "A1 + A3 — one table per object type, managed by Atlas."},
		{ID: "X2", Name: "Dynamic query construction at request time",
			Why:     "Bypasses Postgres' plan cache. Every request pays parse + plan overhead.",
			Correct: "A7 — pre-compile version-pinned query modules at fab schema publish."},
		{ID: "X3", Name: "Provider SDK imports in application code",
			Why:     "Couples the app to one provider; switching becomes a rewrite.",
			Correct: "A4 + P3 — bind to the facade; the OSDK routes to the active adapter."},
		{ID: "X4", Name: "God objects and mutable globals",
			Why:     "Unpredictable state, untestable in isolation, debugging needs the whole call graph.",
			Correct: "P1 + P10 — strict, validated foundry.yaml; layers receive config explicitly."},
		{ID: "X5", Name: "Convention drift",
			Why:     "Once schemas appear in infra/ and apps in packages/, the tooling silently skips files.",
			Correct: "P2 — fab build fails loudly when conventions are violated."},
		{ID: "X6", Name: "Implicit layer dependencies",
			Why:     "Aspects extending foreign types without dependsOn break at runtime when a layer is removed.",
			Correct: "A6 + P10 — every cross-layer reference must be backed by a dependsOn entry."},
		{ID: "X7", Name: "Upgrade hell from undeclared breaking changes",
			Why:     "Renaming a property in a minor release silently breaks every consumer.",
			Correct: "buf breaking + Atlas safety analyzers + schema merger detect breaking changes; major bumps are required."},
		{ID: "X8", Name: "The magic trap",
			Why:     "Implicit callbacks, file-path autoloading, method_missing — every framework that relied on magic produced debugging nightmares.",
			Correct: "P10 — explicit at layer boundaries. Behavior is traceable to its declaration."},
		{ID: "X9", Name: "Security as an afterthought",
			Why:     "register_globals, magic_quotes, $_GET into SQL — once an insecure default lands, removing it breaks the ecosystem.",
			Correct: "A8 — the secure path is the only available default. Scaffolds generate least-privilege IAM."},
	}
}
