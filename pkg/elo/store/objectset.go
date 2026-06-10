package store

import (
	"fmt"
	"sort"
	"strings"
)

// ObjectSet is ELO's query unit (elo_ontology.md §2, elo_oag.md §8): a typed,
// filtered, permission-scoped handle to a set of object instances. It is
// lazy — building one performs no reads — and composable: operators append
// steps and execution happens only on materialization.
//
// Operators: Filter, Sort, Limit, Offset, Traverse, Nearest, Match.
// Materializers: All, Count, Aggregate, First.
//
// Every ObjectSet carries the actor it was created for; there is no way to
// hold an ObjectSet that escapes permission scoping (elo_oag.md §8).
type ObjectSet struct {
	store *MemStore
	typ   string
	actor Actor
	steps []setStep
	err   error
}

type setStep struct {
	kind string // filter | sort | limit | offset | traverse | nearest | match

	// filter
	field string
	op    string
	value any

	// sort
	desc bool

	// limit/offset
	n int

	// traverse
	link      string
	direction string // forward | reverse

	// nearest
	vec []float32
	k   int

	// match
	query string
}

// NewObjectSet starts a lazy set over one object type for an actor.
func (s *MemStore) NewObjectSet(objType string, actor Actor) *ObjectSet {
	return &ObjectSet{store: s, typ: objType, actor: actor}
}

func (o *ObjectSet) clone(extra setStep) *ObjectSet {
	out := &ObjectSet{store: o.store, typ: o.typ, actor: o.actor, err: o.err}
	out.steps = append(append([]setStep{}, o.steps...), extra)
	return out
}

// Filter narrows by one property condition. The field accepts Django-style
// operator suffixes — `risk_score__gte`, `flag_state__in`, `name__contains` —
// matching the OSDK surface in elo_ontology.md §2.
func (o *ObjectSet) Filter(field string, value any) *ObjectSet {
	name, op := splitFieldOp(field)
	return o.clone(setStep{kind: "filter", field: name, op: op, value: value})
}

// Where is Filter with an explicit operator (eq, ne, gt, gte, lt, lte, in, contains).
func (o *ObjectSet) Where(field, op string, value any) *ObjectSet {
	return o.clone(setStep{kind: "filter", field: field, op: op, value: value})
}

// SortBy orders the set. Prefix the field with "-" for descending, matching
// `.order_by("-started_at")` in the plans.
func (o *ObjectSet) SortBy(field string) *ObjectSet {
	desc := false
	if strings.HasPrefix(field, "-") {
		desc, field = true, field[1:]
	}
	return o.clone(setStep{kind: "sort", field: field, desc: desc})
}

// Limit caps the materialized row count.
func (o *ObjectSet) Limit(n int) *ObjectSet { return o.clone(setStep{kind: "limit", n: n}) }

// Offset skips the first n rows.
func (o *ObjectSet) Offset(n int) *ObjectSet { return o.clone(setStep{kind: "offset", n: n}) }

// Traverse follows a typed link to the related set — a graph hop, also called
// a search-around (elo_oag.md §8). direction "reverse" walks target → source.
func (o *ObjectSet) Traverse(link string, direction ...string) *ObjectSet {
	dir := "forward"
	if len(direction) > 0 && direction[0] != "" {
		dir = direction[0]
	}
	next := o.clone(setStep{kind: "traverse", link: link, direction: dir})
	// The set's type changes to the other side of the link.
	for _, l := range o.store.snapshot.LinkTypes {
		if l.Metadata.Name != link {
			continue
		}
		if dir == "forward" {
			next.typ = l.Spec.Target.Type
		} else {
			next.typ = l.Spec.Source.Type
		}
		return next
	}
	next.err = fmt.Errorf("objectset: unknown link type %q", link)
	return next
}

// Nearest is the vector KNN operator (elo_oag.md §12): k nearest objects by
// the vector property, searched within the current candidate set so the
// symbolic pre-filter and permission scope apply before any similarity math.
func (o *ObjectSet) Nearest(property string, queryVec []float32, k int) *ObjectSet {
	return o.clone(setStep{kind: "nearest", field: property, vec: queryVec, k: k})
}

// Match is the lexical relevance operator (elo_oag.md §12) over an indexed
// text property.
func (o *ObjectSet) Match(property, query string) *ObjectSet {
	return o.clone(setStep{kind: "match", field: property, query: query})
}

// All materializes the set: the composed steps run as one pass over the
// store, permission scoping applied at every type boundary.
func (o *ObjectSet) All() ([]Row, error) {
	rows, _, err := o.materialize()
	return rows, err
}

// AllScored materializes the set keeping relevance scores from nearest/match
// steps. Rows without a score carry 0.
func (o *ObjectSet) AllScored() ([]Row, map[string]float64, error) {
	return o.materialize()
}

// First returns the first row or NotFound.
func (o *ObjectSet) First() (Row, error) {
	rows, _, err := o.materialize()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, NotFound(o.typ, "")
	}
	return rows[0], nil
}

// Count materializes and counts.
func (o *ObjectSet) Count() (int, error) {
	rows, _, err := o.materialize()
	return len(rows), err
}

// Aggregate computes the named aggregations over the materialized set.
// Specs map output name → "func(property)" with funcs: count, sum, avg, min, max.
func (o *ObjectSet) Aggregate(specs map[string]string) (map[string]float64, error) {
	rows, _, err := o.materialize()
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for name, spec := range specs {
		fn, prop := splitAggSpec(spec)
		switch fn {
		case "count":
			out[name] = float64(len(rows))
		case "sum", "avg", "min", "max":
			var vals []float64
			for _, r := range rows {
				if f, ok := toFloat(r[prop]); ok {
					vals = append(vals, f)
				}
			}
			if len(vals) == 0 {
				out[name] = 0
				continue
			}
			agg := vals[0]
			sum := 0.0
			for _, v := range vals {
				sum += v
				if fn == "min" && v < agg {
					agg = v
				}
				if fn == "max" && v > agg {
					agg = v
				}
			}
			switch fn {
			case "sum":
				out[name] = sum
			case "avg":
				out[name] = sum / float64(len(vals))
			default:
				out[name] = agg
			}
		default:
			return nil, fmt.Errorf("objectset: unknown aggregate %q", fn)
		}
	}
	return out, nil
}

// materialize executes the composed steps. The engine compiles the step list
// into one pass — the in-memory analogue of the fixed, plan-cacheable query
// of A7. Permission scoping is applied to the seed set and again after every
// traverse (the type changes, so the policy set changes).
func (o *ObjectSet) materialize() ([]Row, map[string]float64, error) {
	if o.err != nil {
		return nil, nil, o.err
	}
	s := o.store

	// Seed: every visible row of the starting type (traverse steps changed
	// o.typ at build time, so replay them backwards to find the seed).
	curType := o.seedType()

	rows, err := s.visibleRows(curType, o.actor)
	if err != nil {
		return nil, nil, err
	}
	scores := map[string]float64{}

	for _, st := range o.steps {
		switch st.kind {
		case "filter":
			rows = filterRows(rows, st)
		case "sort":
			f, desc := st.field, st.desc
			sort.SliceStable(rows, func(i, j int) bool {
				less := compareValues(rows[i][f], rows[j][f]) < 0
				if desc {
					return !less
				}
				return less
			})
		case "limit":
			if len(rows) > st.n {
				rows = rows[:st.n]
			}
		case "offset":
			if st.n < len(rows) {
				rows = rows[st.n:]
			} else {
				rows = nil
			}
		case "traverse":
			nextType, nextRows, err := s.traverse(curType, rows, st, o.actor)
			if err != nil {
				return nil, nil, err
			}
			curType, rows = nextType, nextRows
			scores = map[string]float64{} // relevance does not survive a hop
		case "nearest", "match":
			t, err := s.objectType(curType)
			if err != nil {
				return nil, nil, err
			}
			pk := t.Spec.PrimaryKey
			candidates := map[string]bool{}
			for _, r := range rows {
				if id, ok := r[pk].(string); ok {
					candidates[id] = true
				}
			}
			var hits []Scored
			if st.kind == "nearest" {
				hits = s.vector.Nearest(curType, st.field, st.vec, candidates, st.k)
			} else {
				hits = s.lexical.Match(curType, st.field, st.query, candidates, st.k)
			}
			byID := map[string]Row{}
			for _, r := range rows {
				if id, ok := r[pk].(string); ok {
					byID[id] = r
				}
			}
			rows = nil
			for _, h := range hits {
				if r, ok := byID[h.ID]; ok {
					rows = append(rows, r)
					scores[h.ID] = h.Score
				}
			}
		}
	}
	return rows, scores, nil
}

// seedType replays traverse steps backwards to find the type the set started
// from (o.typ is the type after all hops).
func (o *ObjectSet) seedType() string {
	typ := o.typ
	for i := len(o.steps) - 1; i >= 0; i-- {
		st := o.steps[i]
		if st.kind != "traverse" {
			continue
		}
		for _, l := range o.store.snapshot.LinkTypes {
			if l.Metadata.Name != st.link {
				continue
			}
			if st.direction == "forward" {
				typ = l.Spec.Source.Type
			} else {
				typ = l.Spec.Target.Type
			}
		}
	}
	return typ
}

// visibleRows returns all merged rows of a type the actor may see.
func (s *MemStore) visibleRows(objType string, actor Actor) ([]Row, error) {
	t, err := s.objectType(objType)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	ids := make([]string, 0, len(s.tables[objType]))
	for id := range s.tables[objType] {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	rows := make([]Row, 0, len(ids))
	for _, id := range ids {
		if r := s.mergedRowLocked(t, objType, id); r != nil {
			rows = append(rows, r)
		}
	}
	s.mu.RUnlock()
	return s.applyReadPolicy(t, actor, rows)
}

// traverse hops the current row set across one link.
func (s *MemStore) traverse(curType string, rows []Row, st setStep, actor Actor) (string, []Row, error) {
	var link *struct {
		name, src, dst string
	}
	for _, l := range s.snapshot.LinkTypes {
		if l.Metadata.Name == st.link {
			link = &struct{ name, src, dst string }{l.Metadata.Name, l.Spec.Source.Type, l.Spec.Target.Type}
		}
	}
	if link == nil {
		return "", nil, fmt.Errorf("objectset: unknown link type %q", st.link)
	}
	srcT, err := s.objectType(curType)
	if err != nil {
		return "", nil, err
	}
	pk := srcT.Spec.PrimaryKey

	var nextType string
	wanted := map[string]bool{}
	s.mu.RLock()
	if st.direction == "forward" {
		if curType != link.src {
			s.mu.RUnlock()
			return "", nil, fmt.Errorf("objectset: link %s starts at %s, set is %s", link.name, link.src, curType)
		}
		nextType = link.dst
		for _, r := range rows {
			if id, ok := r[pk].(string); ok {
				for _, tid := range s.links[link.name][id] {
					wanted[tid] = true
				}
			}
		}
	} else {
		if curType != link.dst {
			s.mu.RUnlock()
			return "", nil, fmt.Errorf("objectset: reverse link %s starts at %s, set is %s", link.name, link.dst, curType)
		}
		nextType = link.src
		current := map[string]bool{}
		for _, r := range rows {
			if id, ok := r[pk].(string); ok {
				current[id] = true
			}
		}
		for srcID, targets := range s.links[link.name] {
			for _, tid := range targets {
				if current[tid] {
					wanted[srcID] = true
				}
			}
		}
	}
	s.mu.RUnlock()

	all, err := s.visibleRows(nextType, actor)
	if err != nil {
		return "", nil, err
	}
	nextT, _ := s.objectType(nextType)
	npk := nextT.Spec.PrimaryKey
	var out []Row
	for _, r := range all {
		if id, ok := r[npk].(string); ok && wanted[id] {
			out = append(out, r)
		}
	}
	return nextType, out, nil
}

func filterRows(rows []Row, st setStep) []Row {
	var out []Row
	for _, r := range rows {
		if matchCond(r[st.field], st.op, st.value) {
			out = append(out, r)
		}
	}
	return out
}

func matchCond(have any, op string, want any) bool {
	switch op {
	case "eq", "":
		return equalValue(have, want)
	case "ne":
		return !equalValue(have, want)
	case "gt", "gte", "lt", "lte":
		hf, hok := toFloat(have)
		wf, wok := toFloat(want)
		if !hok || !wok {
			return false
		}
		switch op {
		case "gt":
			return hf > wf
		case "gte":
			return hf >= wf
		case "lt":
			return hf < wf
		case "lte":
			return hf <= wf
		}
	case "in":
		switch list := want.(type) {
		case []string:
			for _, v := range list {
				if equalValue(have, v) {
					return true
				}
			}
		case []any:
			for _, v := range list {
				if equalValue(have, v) {
					return true
				}
			}
		}
		return false
	case "contains":
		hs, _ := have.(string)
		ws, _ := want.(string)
		return ws != "" && strings.Contains(strings.ToLower(hs), strings.ToLower(ws))
	}
	return false
}

func compareValues(a, b any) int {
	if af, ok := toFloat(a); ok {
		if bf, ok := toFloat(b); ok {
			switch {
			case af < bf:
				return -1
			case af > bf:
				return 1
			}
			return 0
		}
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func splitFieldOp(field string) (string, string) {
	if i := strings.LastIndex(field, "__"); i > 0 {
		suffix := field[i+2:]
		switch suffix {
		case "eq", "ne", "gt", "gte", "lt", "lte", "in", "contains":
			return field[:i], suffix
		}
	}
	return field, "eq"
}

func splitAggSpec(spec string) (fn, prop string) {
	open := strings.Index(spec, "(")
	end := strings.LastIndex(spec, ")")
	if open < 0 || end < open {
		return spec, ""
	}
	return spec[:open], strings.TrimSpace(spec[open+1 : end])
}
