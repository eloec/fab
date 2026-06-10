package layer

import (
	"fmt"
	"strconv"
	"strings"
)

// SemVer is the minimal MAJOR.MINOR.PATCH triple FAB needs for layer
// resolution. We deliberately avoid an external semver library — the rules
// the doc mentions (>=, <, exact match, range) are simple enough that an
// in-tree implementation keeps the dep surface tight and the behavior
// predictable.
type SemVer struct {
	Major, Minor, Patch int
	Pre                 string
}

// ParseSemVer parses "1.2.3" or "1.2.3-rc1" into a SemVer.
func ParseSemVer(s string) (SemVer, error) {
	pre := ""
	if i := strings.IndexByte(s, '-'); i >= 0 {
		pre = s[i+1:]
		s = s[:i]
	}
	parts := strings.SplitN(s, ".", 3)
	if len(parts) != 3 {
		return SemVer{}, fmt.Errorf("invalid version %q", s)
	}
	out := SemVer{Pre: pre}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return SemVer{}, fmt.Errorf("invalid version segment %q in %q: %w", p, s, err)
		}
		switch i {
		case 0:
			out.Major = n
		case 1:
			out.Minor = n
		case 2:
			out.Patch = n
		}
	}
	return out, nil
}

// Cmp returns -1/0/1 like sort.Compare on (Major, Minor, Patch). Pre-releases
// rank below releases following the SemVer spec, which is the only nuance the
// resolver depends on.
func (v SemVer) Cmp(other SemVer) int {
	if v.Major != other.Major {
		return signum(v.Major - other.Major)
	}
	if v.Minor != other.Minor {
		return signum(v.Minor - other.Minor)
	}
	if v.Patch != other.Patch {
		return signum(v.Patch - other.Patch)
	}
	switch {
	case v.Pre == "" && other.Pre == "":
		return 0
	case v.Pre == "":
		return 1 // releases > pre-releases
	case other.Pre == "":
		return -1
	}
	return strings.Compare(v.Pre, other.Pre)
}

func signum(n int) int {
	switch {
	case n > 0:
		return 1
	case n < 0:
		return -1
	}
	return 0
}

// Range is a parsed version range like ">=1.0.0, <2.0.0".
//
// Constraints are AND-combined. We support only the operators that appear in
// the genesis docs: >=, >, <=, <, =. That covers every version field shown
// across elo_init.md, elo_layers.md, and the example layer.yaml manifests.
type Range struct {
	Constraints []constraint
}

type constraint struct {
	op string
	v  SemVer
}

// ParseRange parses a comma-separated range. An empty string matches anything.
func ParseRange(s string) (Range, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Range{}, nil
	}
	var r Range
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		op, rest := splitOp(part)
		v, err := ParseSemVer(rest)
		if err != nil {
			return Range{}, fmt.Errorf("range %q: %w", s, err)
		}
		r.Constraints = append(r.Constraints, constraint{op: op, v: v})
	}
	return r, nil
}

func splitOp(s string) (op, rest string) {
	for _, candidate := range []string{">=", "<=", ">", "<", "="} {
		if after, ok := strings.CutPrefix(s, candidate); ok {
			return candidate, strings.TrimSpace(after)
		}
	}
	return "=", s
}

// Matches reports whether v satisfies every constraint in r.
func (r Range) Matches(v SemVer) bool {
	for _, c := range r.Constraints {
		cmp := v.Cmp(c.v)
		switch c.op {
		case ">=":
			if cmp < 0 {
				return false
			}
		case ">":
			if cmp <= 0 {
				return false
			}
		case "<=":
			if cmp > 0 {
				return false
			}
		case "<":
			if cmp >= 0 {
				return false
			}
		case "=":
			if cmp != 0 {
				return false
			}
		}
	}
	return true
}
