// Package philosophy encodes the architecture invariants documented in
// .claude/plans/genesis/elo_philosophy.md as values that the rest of the
// codebase can reference, link to, and enforce.
//
// The point is not to wrap a markdown file in Go literals. Each Axiom carries
// an optional Check — a validator that turns the architectural rule into a
// runtime gate. `fab doctor` walks every Check; new commits attach more Checks
// to the same axiom IDs as the system grows.
//
// The naming follows the doc:
//   - A1..A12 are Axioms (invariants that must hold).
//   - P1..P10 are Patterns (right answers to recurring questions).
//   - X1..X9  are AntiPatterns (recurring mistakes and their fixes).
package philosophy

import "sort"

// Severity classifies how loudly a Check failure should sound.
type Severity string

const (
	SeverityError Severity = "error"
	SeverityWarn  Severity = "warning"
	SeverityInfo  Severity = "info"
)

// Finding is one violation reported by a Check.
type Finding struct {
	AxiomID  string   // e.g. "A4"
	Severity Severity
	Message  string
	Path     string // file path or "" if not file-scoped
}

// Check is a function that inspects a foundry root and reports violations.
//
// Checks are intentionally side-effect-free: they read the filesystem, return
// findings, and do not modify state. `fab doctor` aggregates findings across
// all registered checks.
type Check func(foundryRoot string) []Finding

// Axiom is one of the architectural invariants from elo_philosophy.md §1.
type Axiom struct {
	ID          string // "A1"
	Name        string
	Description string
	Checks      []Check // optional — many axioms are doc-only
}

// Pattern is a right answer to a recurring design question (elo_philosophy.md §2).
type Pattern struct {
	ID          string // "P1"
	Name        string
	Description string
}

// AntiPattern is a recurring mistake (elo_philosophy.md §3).
type AntiPattern struct {
	ID          string // "X1"
	Name        string
	Why         string // why it breaks
	Correct     string // the correct alternative
}

// Catalog is the read-only registry of axioms, patterns, and anti-patterns.
//
// Other packages append Checks to an Axiom by ID via RegisterCheck. The
// canonical IDs and descriptions live here in ground truth.
type Catalog struct {
	axioms       map[string]*Axiom
	patterns     map[string]Pattern
	antiPatterns map[string]AntiPattern
}

var defaultCatalog = NewCatalog()

// Default returns the global catalog populated with the elo_philosophy.md content.
func Default() *Catalog { return defaultCatalog }

// NewCatalog returns the canonical catalog. Tests can construct their own to
// add or replace entries without affecting the global one.
func NewCatalog() *Catalog {
	c := &Catalog{
		axioms:       map[string]*Axiom{},
		patterns:     map[string]Pattern{},
		antiPatterns: map[string]AntiPattern{},
	}
	for _, a := range builtinAxioms() {
		copy := a // avoid the loop-variable alias
		c.axioms[copy.ID] = &copy
	}
	for _, p := range builtinPatterns() {
		c.patterns[p.ID] = p
	}
	for _, x := range builtinAntiPatterns() {
		c.antiPatterns[x.ID] = x
	}
	return c
}

// Axioms returns axioms in stable ID order.
func (c *Catalog) Axioms() []Axiom {
	out := make([]Axiom, 0, len(c.axioms))
	for _, a := range c.axioms {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Patterns returns patterns in stable ID order.
func (c *Catalog) Patterns() []Pattern {
	out := make([]Pattern, 0, len(c.patterns))
	for _, p := range c.patterns {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// AntiPatterns returns anti-patterns in stable ID order.
func (c *Catalog) AntiPatterns() []AntiPattern {
	out := make([]AntiPattern, 0, len(c.antiPatterns))
	for _, x := range c.antiPatterns {
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// RegisterCheck attaches a Check to an existing axiom.
//
// Panics if axiomID is unknown — checks bind to canonical IDs only. This is
// intentional: a typo'd axiom ID at registration time should fail loud.
func (c *Catalog) RegisterCheck(axiomID string, check Check) {
	a, ok := c.axioms[axiomID]
	if !ok {
		panic("philosophy: RegisterCheck for unknown axiom " + axiomID)
	}
	a.Checks = append(a.Checks, check)
}

// RunAll executes every registered Check against foundryRoot and aggregates
// findings. Used by the `fab doctor` command.
func (c *Catalog) RunAll(foundryRoot string) []Finding {
	var all []Finding
	for _, a := range c.Axioms() {
		for _, ck := range a.Checks {
			all = append(all, ck(foundryRoot)...)
		}
	}
	return all
}
