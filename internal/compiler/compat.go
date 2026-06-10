package compiler

import (
	"fmt"
	"strings"

	"github.com/fab-oss/foundry/internal/ontology"
)

// Compat report formatting (elo_testing.md §7 — `fab schema compat`).
//
// AppBinds maps app name → the object types it binds (reads ∪ writes). The
// caller supplies it from apps/*/app.yaml so the report can say which apps a
// breaking change reaches.
type AppBinds map[string][]string

// CompatReport is the structured `fab schema compat` output.
type CompatReport struct {
	Base     string              `json:"base"`
	Head     string              `json:"head"`
	Changes  []Change            `json:"changes"`
	Breaking bool                `json:"breaking"`
	Affected map[string][]string `json:"affected_apps,omitempty"` // change description → app names
}

// Compat diffs two snapshots and annotates breaking changes with the apps
// they reach.
func Compat(base, head *ontology.Snapshot, binds AppBinds) CompatReport {
	changes := Diff(base, head)
	report := CompatReport{
		Base: base.Version, Head: head.Version,
		Changes: changes, Breaking: HasBreaking(changes),
		Affected: map[string][]string{},
	}
	for _, c := range changes {
		if c.Class != Breaking || c.ObjectType == "" {
			continue
		}
		for app, types := range binds {
			for _, t := range types {
				if t == c.ObjectType {
					report.Affected[c.Description] = append(report.Affected[c.Description], app)
				}
			}
		}
	}
	return report
}

// Format renders the human-readable report, matching the shape in
// elo_testing.md §7.
func (r CompatReport) Format() string {
	if len(r.Changes) == 0 {
		return fmt.Sprintf("no schema changes between %s and %s\n", r.Base, r.Head)
	}
	var b strings.Builder
	for _, c := range r.Changes {
		fmt.Fprintf(&b, "%s: %s\n", c.Class, c.Description)
		if apps := r.Affected[c.Description]; len(apps) > 0 {
			fmt.Fprintf(&b, "  affected apps: %s\n", strings.Join(apps, ", "))
		}
	}
	if r.Breaking {
		b.WriteString("\nBREAKING changes present — the PR is blocked unless affected apps are regenerated and a schema reviewer approves (elo_testing.md §7).\n")
	}
	return b.String()
}
