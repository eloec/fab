package store

import (
	"fmt"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/pkg/elo/expr"
)

// Access control enforcement (elo_ontology.md §17). Policies are declared in
// schema, compiled into the snapshot, and enforced here — at the query
// boundary. Apps never write their own permission checks.

// checkWrite gates write operations. Pipelines and functions run as System
// inside the trust boundary; user writes require a rule granting "write".
func (s *MemStore) checkWrite(t *ontology.ObjectType, actor Actor, source WriteSource) error {
	if actor.ID == System.ID || source == SourcePipeline || source == SourceFunction {
		return nil
	}
	policies := s.policiesFor(t.Metadata.Name)
	if len(policies) == 0 {
		if t.Spec.Access != nil && t.Spec.Access.Default == "deny" {
			return NotFound(t.Metadata.Name, "")
		}
		return nil
	}
	for _, pol := range policies {
		for _, rule := range pol.Spec.Rules {
			if !hasRole(actor, rule.Role) || !hasOp(rule.Operations, "write") {
				continue
			}
			return nil // row filter is applied per-row at write call sites via Get
		}
	}
	return fmt.Errorf("store: actor %q has no write grant on %s", actor.ID, t.Metadata.Name)
}

// applyReadPolicy filters rows and strips excluded properties for the actor.
// Returns only the rows the actor may see, each projected to permitted
// properties. Isolation keys (§17 multi-tenant) are applied first.
func (s *MemStore) applyReadPolicy(t *ontology.ObjectType, actor Actor, rows []Row) ([]Row, error) {
	rows, err := s.applyIsolation(t, actor, rows)
	if err != nil {
		return nil, err
	}
	if actor.ID == System.ID {
		return rows, nil
	}
	policies := s.policiesFor(t.Metadata.Name)
	if len(policies) == 0 {
		if t.Spec.Access != nil && t.Spec.Access.Default == "deny" {
			return nil, nil // deny unless explicitly granted
		}
		return s.stripRestricted(t, actor, rows, nil), nil
	}

	var out []Row
	for _, row := range rows {
		visible := false
		exclude := map[string]bool{}
		for _, pol := range policies {
			for _, rule := range pol.Spec.Rules {
				if !hasRole(actor, rule.Role) || !hasOp(rule.Operations, "read") {
					continue
				}
				if rule.RowFilter != "" {
					ok, err := expr.Eval(rule.RowFilter, expr.Env{
						"object": map[string]any(row),
						"actor":  actorEnv(actor),
					})
					if err != nil {
						return nil, fmt.Errorf("access policy %s: %w", pol.Metadata.Name, err)
					}
					if !ok {
						continue
					}
				}
				visible = true
				for _, p := range rule.ExcludeProperties {
					exclude[p] = true
				}
			}
		}
		if !visible {
			continue
		}
		projected := Row{}
		for k, v := range row {
			if !exclude[k] {
				projected[k] = v
			}
		}
		out = append(out, projected)
	}
	return s.stripRestricted(t, actor, out, policies), nil
}

// applyIsolation adds the implicit tenant filter for isolation-keyed types.
// With enforce: strict, a missing actor scope attribute is an error — the
// query is refused rather than silently widened.
func (s *MemStore) applyIsolation(t *ontology.ObjectType, actor Actor, rows []Row) ([]Row, error) {
	iso := t.Spec.Isolation
	if iso == nil || iso.Key == "" || actor.ID == System.ID {
		return rows, nil
	}
	scope, ok := actor.Attrs[iso.Key]
	if !ok {
		if iso.Enforce == "strict" {
			return nil, fmt.Errorf("store: strict isolation on %s requires actor attribute %q", t.Metadata.Name, iso.Key)
		}
		return rows, nil
	}
	var out []Row
	for _, row := range rows {
		if equalValue(row[iso.Key], scope) {
			out = append(out, row)
		}
	}
	return out, nil
}

// stripRestricted removes `visibility: restricted` properties unless a
// matching policy rule grants them (a rule with no ExcludeProperties for the
// actor's role is an explicit grant — §17 compliance_officer example).
func (s *MemStore) stripRestricted(t *ontology.ObjectType, actor Actor, rows []Row, policies []ontology.AccessPolicy) []Row {
	var restricted []string
	for _, p := range s.mergedProperties(t) {
		if p.Visibility == "restricted" {
			restricted = append(restricted, p.Name)
		}
	}
	if len(restricted) == 0 {
		return rows
	}
	granted := false
	for _, pol := range policies {
		for _, rule := range pol.Spec.Rules {
			if hasRole(actor, rule.Role) && len(rule.ExcludeProperties) == 0 && rule.RowFilter == "" {
				granted = true
			}
		}
	}
	if granted {
		return rows
	}
	for _, row := range rows {
		for _, p := range restricted {
			delete(row, p)
		}
	}
	return rows
}

func (s *MemStore) policiesFor(objType string) []ontology.AccessPolicy {
	var out []ontology.AccessPolicy
	for _, p := range s.snapshot.AccessPolicies {
		if p.Spec.ObjectType == objType {
			out = append(out, p)
		}
	}
	return out
}

// CheckActionRule enforces AccessPolicy action_rules for one action call
// (elo_ontology.md §17). Returns nil when no rule restricts the action.
func (s *MemStore) CheckActionRule(objType, action string, actor Actor, object Row) error {
	policies := s.policiesFor(objType)
	restricted := false
	for _, pol := range policies {
		for _, rule := range pol.Spec.ActionRules {
			if rule.Action != action {
				continue
			}
			restricted = true
			if !hasRole(actor, rule.Role) {
				continue
			}
			if rule.Condition == "" {
				return nil
			}
			ok, err := expr.Eval(rule.Condition, expr.Env{
				"object": map[string]any(object),
				"actor":  actorEnv(actor),
			})
			if err != nil {
				return err
			}
			if ok {
				return nil
			}
		}
	}
	if restricted {
		return NotFound(objType, "") // denial is indistinguishable from absence
	}
	return nil
}

func actorEnv(a Actor) map[string]any {
	env := map[string]any{"id": a.ID}
	for k, v := range a.Attrs {
		env[k] = v
	}
	roles := make([]any, len(a.Roles))
	for i, r := range a.Roles {
		roles[i] = r
	}
	env["roles"] = roles
	return env
}

func hasRole(a Actor, role string) bool {
	for _, r := range a.Roles {
		if r == role {
			return true
		}
	}
	return false
}

func hasOp(ops []string, op string) bool {
	if len(ops) == 0 {
		return op == "read" // a rule without operations grants read only
	}
	for _, o := range ops {
		if o == op {
			return true
		}
	}
	return false
}
