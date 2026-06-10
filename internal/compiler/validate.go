package compiler

import (
	"fmt"

	"github.com/fab-oss/foundry/internal/function"
	"github.com/fab-oss/foundry/internal/ontology"
)

// Deep schema validation (elo_testing.md §2 — `fab schema validate` checks
// beyond the structural ones in Snapshot.Validate):
//
//   - cascade safety (elo_ontology.md §16)
//   - function_wins exclusive ownership (elo_functions.md §10)
//   - OAG invariants (elo_oag.md §5–§6, §13)
//
// Findings carry a severity so warnings (dangerous-but-legal) are separable
// from errors (invalid schema).

// Finding is one validation result.
type Finding struct {
	Severity string `json:"severity"` // error | warning
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// ValidateDeep runs every cross-entity check and returns the findings.
func ValidateDeep(snap *ontology.Snapshot) []Finding {
	var out []Finding
	out = append(out, validateCascades(snap)...)
	out = append(out, validateFunctionWins(snap)...)
	out = append(out, validateFunctionCycles(snap)...)
	out = append(out, validateHookTargets(snap)...)
	out = append(out, validateOAG(snap)...)
	return out
}

// validateFunctionCycles is the build-time cycle gate (elo_functions.md §8,
// design rule 7: cycles are a build error — runtime depth guards are not the
// safety net).
func validateFunctionCycles(snap *ontology.Snapshot) []Finding {
	if err := function.DetectCycles(snap.Functions); err != nil {
		return []Finding{{Severity: "error", Code: "FUNCTION_CHAIN_CYCLE", Message: err.Error()}}
	}
	return nil
}

// validateHookTargets checks that every hook's target resolves to a declared
// action, object type, or event producer (elo_testing.md §2).
func validateHookTargets(snap *ontology.Snapshot) []Finding {
	var out []Finding
	actions := map[string]bool{}
	for _, a := range snap.ActionTypes {
		actions[a.Metadata.Name] = true
	}
	for _, h := range snap.Hooks {
		switch h.Spec.Type {
		case "pre-action", "post-action":
			if h.Spec.Target.Action == "" || !actions[h.Spec.Target.Action] {
				out = append(out, Finding{
					Severity: "error", Code: "HOOK_UNKNOWN_ACTION",
					Message: fmt.Sprintf("hook %s targets action %q which is not declared", h.Metadata.Name, h.Spec.Target.Action),
				})
			}
		case "on-object-updated":
			if snap.FindObjectType(h.Spec.Target.ObjectType) == nil {
				out = append(out, Finding{
					Severity: "error", Code: "HOOK_UNKNOWN_OBJECT_TYPE",
					Message: fmt.Sprintf("hook %s targets object type %q which is not declared", h.Metadata.Name, h.Spec.Target.ObjectType),
				})
			}
		case "on-event":
			if h.Spec.Target.Event == "" {
				out = append(out, Finding{
					Severity: "error", Code: "HOOK_MISSING_EVENT",
					Message: fmt.Sprintf("hook %s is on-event but names no event", h.Metadata.Name),
				})
			}
		default:
			out = append(out, Finding{
				Severity: "error", Code: "HOOK_UNKNOWN_TYPE",
				Message: fmt.Sprintf("hook %s has unknown type %q", h.Metadata.Name, h.Spec.Type),
			})
		}
	}
	return out
}

// HasErrors reports whether any finding is an error.
func HasErrors(findings []Finding) bool {
	for _, f := range findings {
		if f.Severity == "error" {
			return true
		}
	}
	return false
}

// validateCascades flags the dangerous patterns from elo_ontology.md §16:
// cascade onto user_wins data, and cascade chains longer than 2 hops.
func validateCascades(snap *ontology.Snapshot) []Finding {
	var out []Finding
	cascadeTargets := map[string]string{} // target type → link name (cascade links only)
	for _, l := range snap.LinkTypes {
		if l.Spec.OnSourceDelete != "cascade" {
			continue
		}
		cascadeTargets[l.Spec.Target.Type] = l.Metadata.Name
		if t := snap.FindObjectType(l.Spec.Target.Type); t != nil {
			for _, p := range MergedProperties(snap, *t) {
				if p.EditPolicy == "user_wins" || p.EditPolicy == "user_only" {
					out = append(out, Finding{
						Severity: "warning", Code: "CASCADE_LOSES_USER_EDITS",
						Message: fmt.Sprintf("link %s cascades onto %s which has %s property %q — user edits will be lost on delete (§16)",
							l.Metadata.Name, l.Spec.Target.Type, p.EditPolicy, p.Name),
					})
				}
			}
		}
	}
	// Chain length: cascade link whose target is itself the source of another
	// cascade link, twice over → >2 hops.
	for _, l1 := range snap.LinkTypes {
		if l1.Spec.OnSourceDelete != "cascade" {
			continue
		}
		for _, l2 := range snap.LinkTypes {
			if l2.Spec.OnSourceDelete != "cascade" || l2.Spec.Source.Type != l1.Spec.Target.Type {
				continue
			}
			for _, l3 := range snap.LinkTypes {
				if l3.Spec.OnSourceDelete == "cascade" && l3.Spec.Source.Type == l2.Spec.Target.Type {
					out = append(out, Finding{
						Severity: "warning", Code: "CASCADE_CHAIN_TOO_LONG",
						Message: fmt.Sprintf("cascade chain %s → %s → %s exceeds 2 hops — risk of accidental mass deletion (§16)",
							l1.Metadata.Name, l2.Metadata.Name, l3.Metadata.Name),
					})
				}
			}
		}
	}
	return out
}

// validateFunctionWins enforces exactly-one-owner per function_wins property
// (elo_functions.md §10 rules 2–3).
func validateFunctionWins(snap *ontology.Snapshot) []Finding {
	var out []Finding
	owners := map[string][]string{} // "Type.prop" → function names
	for _, f := range snap.Functions {
		for _, w := range f.Spec.Output.Writes {
			key := w.ObjectType + "." + w.Property
			owners[key] = append(owners[key], f.Metadata.Name)
		}
	}
	for _, t := range snap.ObjectTypes {
		for _, p := range MergedProperties(snap, t) {
			isFW := p.EditPolicy == "function_wins" || p.IsVector()
			if !isFW {
				continue
			}
			key := t.Metadata.Name + "." + p.Name
			switch n := len(owners[key]); {
			case n == 0:
				out = append(out, Finding{
					Severity: "error", Code: "FUNCTION_WINS_UNOWNED",
					Message: fmt.Sprintf("property %s is function_wins but no Function writes it (elo_functions.md §10)", key),
				})
			case n > 1:
				out = append(out, Finding{
					Severity: "error", Code: "FUNCTION_WINS_CONTESTED",
					Message: fmt.Sprintf("property %s has %d owning Functions (%v) — exactly one is allowed", key, n, owners[key]),
				})
			}
		}
	}
	return out
}

// validateOAG checks the OAG invariants:
//   - every vector property has an embedding Function whose model output
//     dimension matches the declared dimensions (when the model is known —
//     elo_oag.md §6, `fab oag doctor` reuses this)
//   - retriever legs reference real properties of real types
//   - retriever hydrate links exist
func validateOAG(snap *ontology.Snapshot) []Finding {
	var out []Finding

	for _, r := range snap.Retrievers {
		for _, obj := range r.Spec.Objects {
			t := snap.FindObjectType(obj.ObjectType)
			if t == nil {
				out = append(out, Finding{
					Severity: "error", Code: "RETRIEVER_UNKNOWN_TYPE",
					Message: fmt.Sprintf("retriever %s references unknown object type %s", r.Metadata.Name, obj.ObjectType),
				})
				continue
			}
			known := map[string]bool{}
			for _, p := range MergedProperties(snap, *t) {
				known[p.Name] = true
			}
			for _, prop := range obj.Properties {
				if !known[prop] {
					out = append(out, Finding{
						Severity: "error", Code: "RETRIEVER_UNKNOWN_PROPERTY",
						Message: fmt.Sprintf("retriever %s projects %s.%s which does not exist", r.Metadata.Name, obj.ObjectType, prop),
					})
				}
			}
		}
		links := map[string]bool{}
		for _, l := range snap.LinkTypes {
			links[l.Metadata.Name] = true
		}
		if r.Spec.Hydrate != nil {
			for _, l := range r.Spec.Hydrate.Traverse {
				if !links[l] {
					out = append(out, Finding{
						Severity: "error", Code: "RETRIEVER_UNKNOWN_LINK",
						Message: fmt.Sprintf("retriever %s hydrates via unknown link %s", r.Metadata.Name, l),
					})
				}
			}
			if r.Spec.Hydrate.Depth > 3 {
				out = append(out, Finding{
					Severity: "warning", Code: "RETRIEVER_DEEP_HYDRATION",
					Message: fmt.Sprintf("retriever %s hydrates %d hops — JOIN chaining degrades past 3 (elo_ontology.md §10)", r.Metadata.Name, r.Spec.Hydrate.Depth),
				})
			}
		}
		if sem := r.Spec.Retrieve.Semantic; sem != nil {
			found := false
			for _, t := range snap.ObjectTypes {
				for _, p := range MergedProperties(snap, t) {
					if p.Name == sem.Property && p.IsVector() {
						found = true
					}
				}
			}
			if !found {
				out = append(out, Finding{
					Severity: "error", Code: "RETRIEVER_NO_VECTOR_PROPERTY",
					Message: fmt.Sprintf("retriever %s semantic leg references %q which is not a declared vector property", r.Metadata.Name, sem.Property),
				})
			}
		}
	}

	// Embedding Functions: dimensions vs known model output sizes.
	for _, f := range snap.Functions {
		if f.Spec.Implementation.Adapter != "embedding" {
			continue
		}
		modelDims := KnownEmbeddingModelDims(f.Spec.Implementation.Model)
		for _, w := range f.Spec.Output.Writes {
			t := snap.FindObjectType(w.ObjectType)
			if t == nil {
				continue
			}
			for _, p := range MergedProperties(snap, *t) {
				if p.Name != w.Property || !p.IsVector() {
					continue
				}
				if modelDims > 0 && p.Dimensions != modelDims {
					out = append(out, Finding{
						Severity: "error", Code: "EMBEDDING_DIMENSION_MISMATCH",
						Message: fmt.Sprintf("function %s embeds with %s (%d dims) but %s.%s declares %d (elo_oag.md §6 — A10)",
							f.Metadata.Name, f.Spec.Implementation.Model, modelDims, w.ObjectType, w.Property, p.Dimensions),
					})
				}
			}
		}
	}
	return out
}

// KnownEmbeddingModelDims maps well-known embedding model names to their
// output dimensions. Zero means unknown — the check is skipped, and the
// runtime mismatch error in the store catches it instead.
func KnownEmbeddingModelDims(model string) int {
	switch model {
	case "text-embedding-3-small":
		return 1536
	case "text-embedding-3-large":
		return 3072
	case "all-MiniLM-L6-v2", "sentence-transformers/all-MiniLM-L6-v2":
		return 384
	case "fab-local-embed":
		return 64 // the deterministic dev embedder shipped with meta-ai
	}
	return 0
}
