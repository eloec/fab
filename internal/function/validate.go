package function

import (
	"fmt"
	"sort"
	"strings"

	"github.com/fab-oss/foundry/internal/ontology"
)

// ValidateFunctionWins is the build-time check from elo_functions.md §10
// rules 2 and 3, exposed for `fab schema validate`:
//
//   - every property with editPolicy: function_wins has exactly one Function
//     claiming ownership of it, and
//   - two Functions never claim the same (object type, property) output.
//
// fns and objects come from the merged snapshot. Returns nil when the
// snapshot is consistent; otherwise an error listing every violation.
func ValidateFunctionWins(fns []ontology.Function, objects []ontology.ObjectType) error {
	owners := map[string][]string{} // "Type.prop" → owning function names
	for _, f := range fns {
		for _, w := range f.Spec.Output.Writes {
			key := w.ObjectType + "." + w.Property
			owners[key] = append(owners[key], f.Metadata.Name)
		}
	}

	var problems []string
	for key, names := range owners {
		if len(names) > 1 {
			sort.Strings(names)
			problems = append(problems, fmt.Sprintf("property %s is claimed by multiple functions: %s", key, strings.Join(names, ", ")))
		}
	}
	for _, o := range objects {
		for _, p := range o.Spec.Properties {
			if p.EditPolicy != string(ontology.EditPolicyFunctionWins) {
				continue
			}
			key := o.Metadata.Name + "." + p.Name
			if len(owners[key]) == 0 {
				problems = append(problems, fmt.Sprintf("property %s is function_wins but no function declares it in output.writes", key))
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return fmt.Errorf("function_wins validation: %d problem(s):\n  %s", len(problems), strings.Join(problems, "\n  "))
}
