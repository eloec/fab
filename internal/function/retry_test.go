package function_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fab-oss/foundry/internal/function"
	"github.com/fab-oss/foundry/internal/ontology"
)

func TestFunctionRetryPolicyDelay(t *testing.T) {
	p := function.RetryPolicy{MaxAttempts: 5, BaseDelay: 50 * time.Millisecond, MaxDelay: 300 * time.Millisecond}
	cases := []struct {
		retry int
		want  time.Duration
	}{
		{0, 50 * time.Millisecond},
		{1, 100 * time.Millisecond},
		{2, 200 * time.Millisecond},
		{3, 300 * time.Millisecond},
		{9, 300 * time.Millisecond},
	}
	for _, c := range cases {
		if got := p.Delay(c.retry); got != c.want {
			t.Errorf("Delay(%d) = %v, want %v", c.retry, got, c.want)
		}
	}
}

func TestRunWithRetrySucceedsAfterTransientFailures(t *testing.T) {
	spec := mkFn("calc", "Vessel", nil, []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "score"}})
	attempts := 0
	h := function.HandlerFunc(func(_ context.Context, _ function.FunctionContext, _ function.ScopedOSDK) (map[string]any, error) {
		attempts++
		if attempts < 3 {
			return nil, errors.New("transient")
		}
		return map[string]any{"score": 1}, nil
	})
	var slept []time.Duration
	sink := function.NewMemoryFailures()
	out, err := function.RunWithRetry(context.Background(), &spec, h, function.FunctionContext{}, nil,
		function.RetryPolicy{MaxAttempts: 5, BaseDelay: 10 * time.Millisecond, MaxDelay: time.Second},
		func(d time.Duration) { slept = append(slept, d) }, nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	if out["score"] != 1 {
		t.Errorf("out: %v", out)
	}
	want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}
	if len(slept) != len(want) || slept[0] != want[0] || slept[1] != want[1] {
		t.Errorf("slept = %v, want %v", slept, want)
	}
	if got := sink.All(); len(got) != 0 {
		t.Errorf("no failure expected, got %+v", got)
	}
}

func TestRunWithRetryExhaustionRecordsFailure(t *testing.T) {
	spec := mkFn("calc", "Vessel", nil, []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "score"}})
	h := function.HandlerFunc(func(_ context.Context, _ function.FunctionContext, _ function.ScopedOSDK) (map[string]any, error) {
		return nil, errors.New("permanent")
	})
	sink := function.NewMemoryFailures()
	now := time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)
	_, err := function.RunWithRetry(context.Background(), &spec, h,
		function.FunctionContext{ObjectID: "v1", Trigger: "on_object_updated"}, nil,
		function.RetryPolicy{MaxAttempts: 2, BaseDelay: time.Millisecond},
		func(time.Duration) {}, func() time.Time { return now }, sink)
	if err == nil {
		t.Fatal("expected error after exhaustion")
	}
	fails := sink.All()
	if len(fails) != 1 {
		t.Fatalf("failures: %+v", fails)
	}
	f := fails[0]
	if f.Function != "calc" || f.Attempts != 2 || f.LastError == "" || f.ObjectID != "v1" || !f.At.Equal(now) {
		t.Errorf("failure: %+v", f)
	}
}

func TestRegisterRejectsInvalidSchedule(t *testing.T) {
	spec := mkFn("sched", "Vessel", nil, []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "score"}})
	spec.Spec.Trigger.Schedule = "not a cron"
	r := function.NewRegistry()
	if err := r.Register(&spec, staticHandler(nil)); err == nil {
		t.Fatal("expected invalid schedule error")
	}
}
