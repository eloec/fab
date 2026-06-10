package hook

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// This file implements the async-hook reliability path from elo_hooks.md §5
// and §7: on failure an async hook is retried with exponential backoff, then
// dead-lettered. The original write is never rolled back — async hooks are
// observers, not participants in the causal chain.

// RetryPolicy controls the backoff schedule for async hook delivery.
//
// Zero values fall back to the defaults from elo_hooks.md §5: five attempts,
// 100ms base delay, 30s cap.
type RetryPolicy struct {
	MaxAttempts int
	BaseDelay   time.Duration
	MaxDelay    time.Duration
}

// DefaultRetryPolicy is the schedule used when the caller passes a zero policy.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{MaxAttempts: 5, BaseDelay: 100 * time.Millisecond, MaxDelay: 30 * time.Second}
}

func (p RetryPolicy) withDefaults() RetryPolicy {
	d := DefaultRetryPolicy()
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = d.MaxAttempts
	}
	if p.BaseDelay <= 0 {
		p.BaseDelay = d.BaseDelay
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = d.MaxDelay
	}
	return p
}

// Delay returns the backoff before retry number `retry` (0-based): base·2^retry
// capped at MaxDelay.
func (p RetryPolicy) Delay(retry int) time.Duration {
	p = p.withDefaults()
	d := p.BaseDelay
	for i := 0; i < retry; i++ {
		d *= 2
		if d >= p.MaxDelay || d <= 0 { // <= 0 guards overflow
			return p.MaxDelay
		}
	}
	if d > p.MaxDelay {
		return p.MaxDelay
	}
	return d
}

// DeadLetterEntry records one async hook whose retries were exhausted.
type DeadLetterEntry struct {
	Hook      string // registration name, or "<layer>/<target>" when unnamed
	Payload   any    // the hook context that failed delivery
	Attempts  int
	LastError string
	At        time.Time
}

// DeadLetterStore receives exhausted async hook deliveries (elo_hooks.md §5).
// The production runtime binds a durable store; tests use MemoryDeadLetters.
type DeadLetterStore interface {
	Record(ctx context.Context, e DeadLetterEntry)
}

// MemoryDeadLetters is the in-memory DeadLetterStore.
type MemoryDeadLetters struct {
	mu      sync.Mutex
	entries []DeadLetterEntry
}

// NewMemoryDeadLetters returns an empty store.
func NewMemoryDeadLetters() *MemoryDeadLetters { return &MemoryDeadLetters{} }

// Record implements DeadLetterStore.
func (m *MemoryDeadLetters) Record(_ context.Context, e DeadLetterEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, e)
}

// Entries returns a copy of everything recorded so far.
func (m *MemoryDeadLetters) Entries() []DeadLetterEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]DeadLetterEntry(nil), m.entries...)
}

// AsyncDispatcher delivers on-object-updated and on-event hooks with the
// retry-then-dead-letter semantics from elo_hooks.md §7. Failures never
// propagate to the caller: the triggering write already committed, so the
// dispatcher absorbs handler errors and returns nil.
type AsyncDispatcher struct {
	Registry    *Registry
	Policy      RetryPolicy
	Sleep       func(time.Duration) // nil → time.Sleep; tests inject a recorder
	DeadLetters DeadLetterStore
	Now         func() time.Time // nil → time.Now
}

// DispatchObjectUpdated delivers hctx to every matching on-object-updated
// handler. Each handler is retried independently; exhausted handlers are
// dead-lettered. Always returns nil for handler failures (§7: the original
// write is NOT rolled back).
func (d *AsyncDispatcher) DispatchObjectUpdated(ctx context.Context, order LayerOrder, hctx ObjectUpdatedContext) error {
	if d.Registry == nil {
		return fmt.Errorf("hook: AsyncDispatcher has no Registry")
	}
	for _, h := range sortByLayer(d.Registry.ObjectUpdatedFor(hctx.ObjectType), order) {
		if h.ObjectUpdated == nil || !propertiesMatch(h.Properties, hctx.ChangedProperties) {
			continue
		}
		handler := h.ObjectUpdated
		d.deliver(ctx, h, hctx, func() error { return handler(ctx, hctx) })
	}
	return nil
}

// DispatchEvent delivers hctx to every matching on-event handler with the
// same retry/dead-letter discipline. The event is never un-published (§7).
func (d *AsyncDispatcher) DispatchEvent(ctx context.Context, order LayerOrder, hctx EventContext) error {
	if d.Registry == nil {
		return fmt.Errorf("hook: AsyncDispatcher has no Registry")
	}
	for _, h := range sortByLayer(d.Registry.OnEventFor(hctx.Event), order) {
		if h.OnEvent == nil {
			continue
		}
		handler := h.OnEvent
		d.deliver(ctx, h, hctx, func() error { return handler(ctx, hctx) })
	}
	return nil
}

// deliver runs one handler with backoff. On exhaustion the payload goes to
// the dead-letter store and delivery is considered done.
func (d *AsyncDispatcher) deliver(ctx context.Context, reg Registration, payload any, run func() error) {
	policy := d.Policy.withDefaults()
	sleep := d.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	var lastErr error
	for attempt := 0; attempt < policy.MaxAttempts; attempt++ {
		if attempt > 0 {
			sleep(policy.Delay(attempt - 1))
		}
		if lastErr = run(); lastErr == nil {
			return
		}
	}
	if d.DeadLetters != nil {
		d.DeadLetters.Record(ctx, DeadLetterEntry{
			Hook:      registrationName(reg),
			Payload:   payload,
			Attempts:  policy.MaxAttempts,
			LastError: lastErr.Error(),
			At:        d.now(),
		})
	}
}

func (d *AsyncDispatcher) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// registrationName identifies a hook for dead-letter records.
func registrationName(r Registration) string {
	if r.Name != "" {
		return r.Name
	}
	target := r.Action
	if target == "" {
		target = r.ObjectType
	}
	if target == "" {
		target = r.Event
	}
	return fmt.Sprintf("%s/%s/%s", r.Layer, r.Type, target)
}
