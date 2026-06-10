package function

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// This file implements the schedule trigger from elo_functions.md §3: a
// 5-field cron matcher (minute hour dom month dow). Supported syntax per
// field: "*", "*/n", and plain numbers. The worker's cron-tick source calls
// Matches once per minute tick.
//
// Simplification: all five fields are ANDed. The vixie-cron special case
// (dom OR dow when both are restricted) is intentionally not implemented.

// CronSchedule is one parsed 5-field cron expression.
type CronSchedule struct {
	fields [5]cronField
}

type cronField struct {
	any   bool
	step  int // > 0 for "*/n"
	value int // exact value when step == 0 and !any
	lo    int
}

var cronBounds = [5]struct {
	name   string
	lo, hi int
}{
	{"minute", 0, 59},
	{"hour", 0, 23},
	{"day-of-month", 1, 31},
	{"month", 1, 12},
	{"day-of-week", 0, 7}, // 7 normalizes to 0 (Sunday)
}

// ParseCron parses a 5-field cron expression.
func ParseCron(expr string) (*CronSchedule, error) {
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return nil, fmt.Errorf("cron %q: want 5 fields (minute hour dom month dow), got %d", expr, len(parts))
	}
	var s CronSchedule
	for i, p := range parts {
		b := cronBounds[i]
		f, err := parseCronField(p, b.lo, b.hi)
		if err != nil {
			return nil, fmt.Errorf("cron %q: %s field: %w", expr, b.name, err)
		}
		s.fields[i] = f
	}
	return &s, nil
}

func parseCronField(s string, lo, hi int) (cronField, error) {
	if s == "*" {
		return cronField{any: true, lo: lo}, nil
	}
	if rest, ok := strings.CutPrefix(s, "*/"); ok {
		n, err := strconv.Atoi(rest)
		if err != nil || n <= 0 {
			return cronField{}, fmt.Errorf("invalid step %q", s)
		}
		return cronField{step: n, lo: lo}, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return cronField{}, fmt.Errorf("invalid value %q (supported: *, */n, plain numbers)", s)
	}
	if n < lo || n > hi {
		return cronField{}, fmt.Errorf("value %d out of range [%d,%d]", n, lo, hi)
	}
	return cronField{value: n, lo: lo}, nil
}

// Matches reports whether t (truncated to the minute) satisfies the schedule.
func (s *CronSchedule) Matches(t time.Time) bool {
	dow := int(t.Weekday())
	values := [5]int{t.Minute(), t.Hour(), t.Day(), int(t.Month()), dow}
	for i, f := range s.fields {
		if !f.matches(values[i]) {
			return false
		}
	}
	return true
}

func (f cronField) matches(v int) bool {
	switch {
	case f.any:
		return true
	case f.step > 0:
		return (v-f.lo)%f.step == 0
	default:
		want := f.value
		if want == 7 { // dow: 7 is Sunday, same as 0
			want = 0
		}
		return v == want
	}
}
