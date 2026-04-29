package ontology

import "time"

// EditPolicy enumerates the per-property merge strategies described in
// elo_ontology.md §14 (Object Edit History).
//
// The OSDK applies these at read time when a row has both base-table values
// (from a pipeline) and edit-store values (from an action or user write).
type EditPolicy string

const (
	EditPolicyUserWins     EditPolicy = "user_wins"
	EditPolicyPipelineWins EditPolicy = "pipeline_wins"
	EditPolicyUserOnly     EditPolicy = "user_only"
	EditPolicyFunctionWins EditPolicy = "function_wins"
)

// EditEntry is one row in the edit store. The edit store is per-ObjectType
// and lives alongside the base table — see elo_ontology.md §14.
//
// EditedBy is "user:<id>" for user/action edits and "function:<name>" for
// Function writes. This is the actor format the audit log expects.
type EditEntry struct {
	ObjectID string
	Property string
	Value    any
	EditedBy string
	EditedAt time.Time
}

// MergeWithEdits applies a per-property editPolicy lookup to combine base
// values (from the pipeline-managed table) with edits (from the edit store).
//
// Returns the merged map. Used by the OSDK runtime; lifted into a pure
// function here so it can be unit-tested without a database.
func MergeWithEdits(base map[string]any, edits []EditEntry, policy func(property string) EditPolicy) map[string]any {
	out := make(map[string]any, len(base))
	for k, v := range base {
		out[k] = v
	}
	for _, e := range edits {
		switch policy(e.Property) {
		case EditPolicyUserWins, EditPolicyUserOnly, EditPolicyFunctionWins:
			out[e.Property] = e.Value
		case EditPolicyPipelineWins:
			// keep base value
		default:
			// Conservative default: keep base. Unknown policies surface in
			// `fab schema validate`; merge stays predictable.
		}
	}
	return out
}
