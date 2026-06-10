package function_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/fab-oss/foundry/internal/function"
	"github.com/fab-oss/foundry/internal/ontology"
)

func fnSpec(name string, mut func(*ontology.Function)) *ontology.Function {
	f := &ontology.Function{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindFunction, Metadata: ontology.Metadata{Name: name}},
	}
	if mut != nil {
		mut(f)
	}
	return f
}

func staticHandler(out map[string]any) function.HandlerFunc {
	return func(_ context.Context, _ function.FunctionContext, _ function.ScopedOSDK) (map[string]any, error) {
		return out, nil
	}
}

func TestWorkerChainsFunctionWrites(t *testing.T) {
	r := function.NewRegistry()
	// calc_risk: Vessel.flag_state changed → writes Vessel.risk_score.
	calc := fnSpec("calc_risk", func(f *ontology.Function) {
		f.Spec.Trigger.OnObjectUpdated = []ontology.TriggerObjectUpdate{{ObjectType: "Vessel", Properties: []string{"flag_state"}}}
		f.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "risk_score", EditPolicy: "function_wins"}}
	})
	if err := r.Register(calc, staticHandler(map[string]any{"risk_score": 87})); err != nil {
		t.Fatal(err)
	}
	// notify: Vessel.risk_score changed → writes Vessel.notification_sent.
	notify := fnSpec("notify_high_risk", func(f *ontology.Function) {
		f.Spec.Trigger.OnObjectUpdated = []ontology.TriggerObjectUpdate{{ObjectType: "Vessel", Properties: []string{"risk_score"}}}
		f.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "notification_sent", EditPolicy: "function_wins"}}
	})
	if err := r.Register(notify, staticHandler(map[string]any{"notification_sent": true})); err != nil {
		t.Fatal(err)
	}

	writes := function.NewMemoryWrites()
	failures := function.NewMemoryFailures()
	now := time.Date(2026, 3, 15, 14, 0, 0, 0, time.UTC)
	w := &function.Worker{
		Registry: r,
		Writes:   writes,
		Failures: failures,
		Retry:    function.RetryPolicy{MaxAttempts: 1},
		Sleep:    func(time.Duration) {},
		Now:      func() time.Time { return now },
	}
	if err := w.Enqueue(function.TriggerEvent{
		Kind: function.TriggerObjectUpdated, ObjectType: "Vessel", ObjectID: "v1",
		Changed: map[string]any{"flag_state": "IR"},
	}); err != nil {
		t.Fatal(err)
	}
	w.Drain(context.Background())

	all := writes.All()
	if len(all) != 2 {
		t.Fatalf("writes = %d, want 2 (chained): %+v", len(all), all)
	}
	if all[0].Property != "risk_score" || all[0].EditedBy != "function:calc_risk" || all[0].ObjectID != "v1" || !all[0].At.Equal(now) {
		t.Errorf("first write: %+v", all[0])
	}
	if all[1].Property != "notification_sent" || all[1].EditedBy != "function:notify_high_risk" {
		t.Errorf("chained write: %+v", all[1])
	}
	if got := failures.All(); len(got) != 0 {
		t.Errorf("unexpected failures: %+v", got)
	}
}

func TestWorkerDepthGuardStopsInfiniteChain(t *testing.T) {
	r := function.NewRegistry()
	// ping writes Vessel.a which triggers ping again — a runtime cycle that
	// DetectCycles would catch at build time; the depth guard is the backstop.
	ping := fnSpec("ping", func(f *ontology.Function) {
		f.Spec.Trigger.OnObjectUpdated = []ontology.TriggerObjectUpdate{{ObjectType: "Vessel", Properties: []string{"a"}}}
		f.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "a"}}
	})
	if err := r.Register(ping, staticHandler(map[string]any{"a": 1})); err != nil {
		t.Fatal(err)
	}
	writes := function.NewMemoryWrites()
	failures := function.NewMemoryFailures()
	w := &function.Worker{
		Registry:   r,
		Writes:     writes,
		Failures:   failures,
		Retry:      function.RetryPolicy{MaxAttempts: 1},
		Sleep:      func(time.Duration) {},
		DepthLimit: 4,
	}
	if err := w.Enqueue(function.TriggerEvent{
		Kind: function.TriggerObjectUpdated, ObjectType: "Vessel", ObjectID: "v1",
		Changed: map[string]any{"a": 0},
	}); err != nil {
		t.Fatal(err)
	}
	w.Drain(context.Background())

	// Depths 0..4 execute (the event at depth 5 is never enqueued) → 5 writes.
	if got := len(writes.All()); got != 5 {
		t.Errorf("writes = %d, want 5", got)
	}
	fails := failures.All()
	if len(fails) != 1 {
		t.Fatalf("failures = %d, want 1 depth-guard record: %+v", len(fails), fails)
	}
	if !strings.Contains(fails[0].LastError, "chain depth limit 4 exceeded") {
		t.Errorf("failure: %+v", fails[0])
	}
}

func TestWorkerDispatchesActionEventScheduleAndOnDemand(t *testing.T) {
	mk := func(name string, mut func(*ontology.Function)) *ontology.Function {
		return fnSpec(name, func(f *ontology.Function) {
			f.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Customer", Property: name + "_done"}}
			mut(f)
		})
	}
	specs := map[string]*ontology.Function{
		"on_action": mk("on_action", func(f *ontology.Function) {
			f.Spec.Trigger.OnActionCompleted = []ontology.TriggerActionRef{{Layer: "meta-billing", Action: "PayInvoice"}}
		}),
		"on_event": mk("on_event", func(f *ontology.Function) {
			f.Spec.Trigger.OnEvent = []ontology.TriggerEventRef{{Layer: "meta-billing", Event: "InvoicePaid"}}
		}),
		"nightly": mk("nightly", func(f *ontology.Function) {
			f.Spec.Trigger.Schedule = "0 0 * * *"
		}),
		"backfill": mk("backfill", func(f *ontology.Function) {
			f.Spec.Trigger.OnDemand = true
		}),
	}
	r := function.NewRegistry()
	for name, spec := range specs {
		if err := r.Register(spec, staticHandler(map[string]any{name + "_done": true})); err != nil {
			t.Fatal(err)
		}
	}
	writes := function.NewMemoryWrites()
	failures := function.NewMemoryFailures()
	w := &function.Worker{Registry: r, Writes: writes, Failures: failures, Retry: function.RetryPolicy{MaxAttempts: 1}, Sleep: func(time.Duration) {}}

	events := []function.TriggerEvent{
		{Kind: function.TriggerActionCompleted, Layer: "meta-billing", Action: "PayInvoice", ObjectID: "c1"},
		{Kind: function.TriggerDomainEvent, Layer: "meta-billing", Event: "InvoicePaid"},
		{Kind: function.TriggerOnDemand, Function: "backfill"},
	}
	for _, ev := range events {
		if err := w.Enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Tick(time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)); err != nil { // matches "0 0 * * *"
		t.Fatal(err)
	}
	if err := w.Tick(time.Date(2026, 3, 15, 0, 30, 0, 0, time.UTC)); err != nil { // matches nothing
		t.Fatal(err)
	}
	w.Drain(context.Background())

	got := map[string]bool{}
	for _, wr := range writes.All() {
		got[wr.Property] = true
	}
	for _, want := range []string{"on_action_done", "on_event_done", "nightly_done", "backfill_done"} {
		if !got[want] {
			t.Errorf("missing write %s; got %v", want, got)
		}
	}
	if len(writes.All()) != 4 {
		t.Errorf("writes = %d, want 4: %+v", len(writes.All()), writes.All())
	}
}

func TestWorkerOnDemandRequiresDeclaredTrigger(t *testing.T) {
	r := function.NewRegistry()
	spec := fnSpec("not_on_demand", func(f *ontology.Function) {
		f.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "X", Property: "y"}}
	})
	if err := r.Register(spec, staticHandler(map[string]any{"y": 1})); err != nil {
		t.Fatal(err)
	}
	failures := function.NewMemoryFailures()
	w := &function.Worker{Registry: r, Failures: failures, Retry: function.RetryPolicy{MaxAttempts: 1}, Sleep: func(time.Duration) {}}
	if err := w.Enqueue(function.TriggerEvent{Kind: function.TriggerOnDemand, Function: "not_on_demand"}); err != nil {
		t.Fatal(err)
	}
	if err := w.Enqueue(function.TriggerEvent{Kind: function.TriggerOnDemand, Function: "missing"}); err != nil {
		t.Fatal(err)
	}
	w.Drain(context.Background())
	if got := len(failures.All()); got != 2 {
		t.Errorf("failures = %d, want 2: %+v", got, failures.All())
	}
}

func TestWorkerRecordsExhaustedFailures(t *testing.T) {
	r := function.NewRegistry()
	spec := fnSpec("flaky", func(f *ontology.Function) {
		f.Spec.Trigger.OnObjectUpdated = []ontology.TriggerObjectUpdate{{ObjectType: "Vessel"}}
		f.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "x"}}
	})
	attempts := 0
	h := function.HandlerFunc(func(_ context.Context, _ function.FunctionContext, _ function.ScopedOSDK) (map[string]any, error) {
		attempts++
		return nil, errors.New("kaput")
	})
	if err := r.Register(spec, h); err != nil {
		t.Fatal(err)
	}
	failures := function.NewMemoryFailures()
	writes := function.NewMemoryWrites()
	var slept []time.Duration
	w := &function.Worker{
		Registry: r, Writes: writes, Failures: failures,
		Retry: function.RetryPolicy{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxDelay: time.Second},
		Sleep: func(d time.Duration) { slept = append(slept, d) },
	}
	if err := w.Enqueue(function.TriggerEvent{Kind: function.TriggerObjectUpdated, ObjectType: "Vessel", ObjectID: "v9", Changed: map[string]any{"x": 1}}); err != nil {
		t.Fatal(err)
	}
	w.Drain(context.Background())
	if attempts != 3 {
		t.Errorf("attempts = %d, want 3", attempts)
	}
	if len(slept) != 2 {
		t.Errorf("sleeps = %v, want 2 backoff sleeps", slept)
	}
	fails := failures.All()
	if len(fails) != 1 || fails[0].Function != "flaky" || fails[0].Attempts != 3 || fails[0].ObjectID != "v9" {
		t.Fatalf("failures: %+v", fails)
	}
	if got := writes.All(); len(got) != 0 {
		t.Errorf("no writes expected after failure, got %+v", got)
	}
}
