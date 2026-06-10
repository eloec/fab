package hook_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fab-oss/foundry/internal/hook"
)

func TestRetryPolicyDelayBacksOffExponentiallyAndCaps(t *testing.T) {
	p := hook.RetryPolicy{MaxAttempts: 5, BaseDelay: 100 * time.Millisecond, MaxDelay: 500 * time.Millisecond}
	cases := []struct {
		retry int
		want  time.Duration
	}{
		{0, 100 * time.Millisecond},
		{1, 200 * time.Millisecond},
		{2, 400 * time.Millisecond},
		{3, 500 * time.Millisecond}, // capped
		{10, 500 * time.Millisecond},
	}
	for _, c := range cases {
		if got := p.Delay(c.retry); got != c.want {
			t.Errorf("Delay(%d) = %v, want %v", c.retry, got, c.want)
		}
	}
}

func TestAsyncDispatchRetriesThenSucceeds(t *testing.T) {
	r := hook.NewRegistry()
	attempts := 0
	r.Register(hook.Registration{
		Type: hook.OnObjectUpdated, Layer: "meta-marine", ObjectType: "Port",
		ObjectUpdated: func(_ context.Context, _ hook.ObjectUpdatedContext) error {
			attempts++
			if attempts < 3 {
				return errors.New("transient")
			}
			return nil
		},
	})
	var slept []time.Duration
	dl := hook.NewMemoryDeadLetters()
	d := &hook.AsyncDispatcher{
		Registry:    r,
		Policy:      hook.RetryPolicy{MaxAttempts: 5, BaseDelay: 10 * time.Millisecond, MaxDelay: time.Second},
		Sleep:       func(d time.Duration) { slept = append(slept, d) },
		DeadLetters: dl,
	}
	err := d.DispatchObjectUpdated(context.Background(), hook.LayerOrder{"meta-marine": 0}, hook.ObjectUpdatedContext{
		ObjectType: "Port", ObjectID: "p1",
		ChangedProperties: map[string]hook.Change{"sanctions_status": {Old: "clean", New: "sanctioned"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 3 {
		t.Errorf("attempts = %d, want 3", attempts)
	}
	want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}
	if len(slept) != len(want) {
		t.Fatalf("slept = %v, want %v", slept, want)
	}
	for i := range want {
		if slept[i] != want[i] {
			t.Errorf("sleep %d = %v, want %v", i, slept[i], want[i])
		}
	}
	if got := dl.Entries(); len(got) != 0 {
		t.Errorf("unexpected dead letters: %v", got)
	}
}

func TestAsyncDispatchExhaustedGoesToDeadLetterAndReturnsNil(t *testing.T) {
	r := hook.NewRegistry()
	attempts := 0
	r.Register(hook.Registration{
		Name: "sync_port_risk", Type: hook.OnObjectUpdated, Layer: "meta-marine", ObjectType: "Port",
		ObjectUpdated: func(_ context.Context, _ hook.ObjectUpdatedContext) error {
			attempts++
			return errors.New("permanently broken")
		},
	})
	dl := hook.NewMemoryDeadLetters()
	now := time.Date(2026, 3, 15, 14, 0, 0, 0, time.UTC)
	d := &hook.AsyncDispatcher{
		Registry:    r,
		Policy:      hook.RetryPolicy{MaxAttempts: 4, BaseDelay: time.Millisecond, MaxDelay: time.Second},
		Sleep:       func(time.Duration) {},
		DeadLetters: dl,
		Now:         func() time.Time { return now },
	}
	hctx := hook.ObjectUpdatedContext{
		ObjectType: "Port", ObjectID: "p1",
		ChangedProperties: map[string]hook.Change{"sanctions_status": {Old: "clean", New: "sanctioned"}},
	}
	if err := d.DispatchObjectUpdated(context.Background(), hook.LayerOrder{"meta-marine": 0}, hctx); err != nil {
		t.Fatalf("async dispatch must absorb handler failure, got %v", err)
	}
	if attempts != 4 {
		t.Errorf("attempts = %d, want 4", attempts)
	}
	entries := dl.Entries()
	if len(entries) != 1 {
		t.Fatalf("dead letters = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.Hook != "sync_port_risk" || e.Attempts != 4 || e.LastError != "permanently broken" || !e.At.Equal(now) {
		t.Errorf("dead letter entry: %+v", e)
	}
	if got, ok := e.Payload.(hook.ObjectUpdatedContext); !ok || got.ObjectID != "p1" {
		t.Errorf("dead letter payload: %#v", e.Payload)
	}
}

func TestAsyncDispatchEventRetriesAndDeadLetters(t *testing.T) {
	r := hook.NewRegistry()
	r.Register(hook.Registration{
		Type: hook.OnEvent, Layer: "meta-marine", Event: "VoyageStarted",
		OnEvent: func(_ context.Context, _ hook.EventContext) error { return errors.New("boom") },
	})
	dl := hook.NewMemoryDeadLetters()
	d := &hook.AsyncDispatcher{
		Registry:    r,
		Policy:      hook.RetryPolicy{MaxAttempts: 2, BaseDelay: time.Millisecond},
		Sleep:       func(time.Duration) {},
		DeadLetters: dl,
	}
	if err := d.DispatchEvent(context.Background(), hook.LayerOrder{"meta-marine": 0}, hook.EventContext{Event: "VoyageStarted"}); err != nil {
		t.Fatal(err)
	}
	entries := dl.Entries()
	if len(entries) != 1 || entries[0].Attempts != 2 {
		t.Fatalf("dead letters: %+v", entries)
	}
	// Unnamed registration falls back to layer/type/target identity.
	if entries[0].Hook != "meta-marine/on-event/VoyageStarted" {
		t.Errorf("hook identity: %q", entries[0].Hook)
	}
}

func TestDefaultRetryPolicyIsFiveAttempts(t *testing.T) {
	r := hook.NewRegistry()
	attempts := 0
	r.Register(hook.Registration{
		Type: hook.OnEvent, Layer: "l", Event: "E",
		OnEvent: func(_ context.Context, _ hook.EventContext) error { attempts++; return errors.New("x") },
	})
	d := &hook.AsyncDispatcher{
		Registry:    r,
		Sleep:       func(time.Duration) {},
		DeadLetters: hook.NewMemoryDeadLetters(),
	}
	if err := d.DispatchEvent(context.Background(), hook.LayerOrder{"l": 0}, hook.EventContext{Event: "E"}); err != nil {
		t.Fatal(err)
	}
	if attempts != 5 {
		t.Errorf("default attempts = %d, want 5", attempts)
	}
}
