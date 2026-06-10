package function_test

import (
	"testing"
	"time"

	"github.com/fab-oss/foundry/internal/function"
)

func mustCron(t *testing.T, expr string) *function.CronSchedule {
	t.Helper()
	c, err := function.ParseCron(expr)
	if err != nil {
		t.Fatalf("ParseCron(%q): %v", expr, err)
	}
	return c
}

func TestCronMatches(t *testing.T) {
	// 2026-03-15 is a Sunday.
	at := func(hour, min int) time.Time {
		return time.Date(2026, 3, 15, hour, min, 0, 0, time.UTC)
	}
	cases := []struct {
		expr string
		t    time.Time
		want bool
	}{
		{"* * * * *", at(14, 37), true},
		{"0 */6 * * *", at(12, 0), true},  // every 6h on the hour
		{"0 */6 * * *", at(13, 0), false}, // 13 % 6 != 0
		{"0 */6 * * *", at(12, 30), false},
		{"*/15 * * * *", at(9, 45), true},
		{"*/15 * * * *", at(9, 50), false},
		{"30 2 * * *", at(2, 30), true},
		{"30 2 * * *", at(3, 30), false},
		{"0 0 15 3 *", at(0, 0), true},                                      // dom + month
		{"0 0 16 3 *", at(0, 0), false},                                     // wrong dom
		{"0 12 * * 0", at(12, 0), true},                                     // Sunday as 0
		{"0 12 * * 7", at(12, 0), true},                                     // Sunday as 7
		{"0 12 * * 1", at(12, 0), false},                                    // Monday
		{"0 12 * * 1", time.Date(2026, 3, 16, 12, 0, 0, 0, time.UTC), true}, // Monday
	}
	for _, c := range cases {
		if got := mustCron(t, c.expr).Matches(c.t); got != c.want {
			t.Errorf("%q at %v = %v, want %v", c.expr, c.t, got, c.want)
		}
	}
}

func TestParseCronErrors(t *testing.T) {
	for _, expr := range []string{
		"",
		"* * * *",        // 4 fields
		"* * * * * *",    // 6 fields
		"60 * * * *",     // minute out of range
		"* 24 * * *",     // hour out of range
		"* * 0 * *",      // dom out of range
		"* * * 13 *",     // month out of range
		"* * * * 8",      // dow out of range
		"*/0 * * * *",    // zero step
		"a * * * *",      // not a number
		"1-5 * * * *",    // ranges unsupported
		"1,2,3 * * * *",  // lists unsupported
		"@hourly",        // macros unsupported
		"*/x * * * *",    // bad step
		"* * * * monday", // names unsupported
	} {
		if _, err := function.ParseCron(expr); err == nil {
			t.Errorf("ParseCron(%q): expected error", expr)
		}
	}
}
