package function

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
)

// This file is the function worker runtime from elo_functions.md §6–§8: an
// event queue of trigger events, a dispatch loop matching every trigger type,
// scoped-OSDK execution, output writes with "function:<name>" attribution,
// and chaining — a function's write re-enters the queue as a new
// ObjectUpdated event so downstream functions fire. Build-time DetectCycles
// is the primary loop guard; the per-event chain-depth limit is the runtime
// backstop.

// TriggerKind enumerates the five trigger types from elo_functions.md §3.
type TriggerKind string

const (
	TriggerObjectUpdated   TriggerKind = "on_object_updated"
	TriggerActionCompleted TriggerKind = "on_action_completed"
	TriggerDomainEvent     TriggerKind = "on_event"
	TriggerScheduled       TriggerKind = "schedule"
	TriggerOnDemand        TriggerKind = "on_demand"
)

// TriggerEvent is one entry in the worker's queue. Only the fields matching
// Kind are meaningful.
type TriggerEvent struct {
	Kind TriggerKind

	// on_object_updated
	ObjectType string
	ObjectID   string
	Changed    map[string]any // changed property → new value

	// on_action_completed / on_event
	Layer  string
	Action string
	Event  string

	// scheduled tick
	Time time.Time

	// on_demand
	Function string

	// Depth counts chained re-triggers. External events enter at 0; every
	// function write that re-enqueues increments it.
	Depth int
}

// Write is one output property write headed for the edit store.
type Write struct {
	ObjectType string
	ObjectID   string
	Property   string
	Value      any
	EditedBy   string // "function:<name>" — elo_functions.md §7 attribution
	At         time.Time
}

// WriteSink receives function output writes. The orchestrator binds it to the
// edit store; tests use MemoryWrites.
type WriteSink interface {
	Apply(ctx context.Context, w Write) error
}

// MemoryWrites is the in-memory WriteSink.
type MemoryWrites struct {
	mu     sync.Mutex
	writes []Write
}

// NewMemoryWrites returns an empty sink.
func NewMemoryWrites() *MemoryWrites { return &MemoryWrites{} }

// Apply implements WriteSink.
func (m *MemoryWrites) Apply(_ context.Context, w Write) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes = append(m.writes, w)
	return nil
}

// All returns a copy of every write applied so far.
func (m *MemoryWrites) All() []Write {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Write(nil), m.writes...)
}

// DefaultChainDepthLimit caps runaway function chains at runtime.
const DefaultChainDepthLimit = 16

// DefaultQueueSize bounds the in-memory event queue.
const DefaultQueueSize = 1024

// Worker consumes trigger events and dispatches matching functions
// (elo_functions.md §6 — functions share a worker process).
//
// All fields must be set before the first Enqueue/Run call.
type Worker struct {
	Registry *Registry
	// OSDK is the unscoped read surface; the worker wraps it per function via
	// NewScopedOSDK so each function sees only its declared input.reads.
	OSDK     ScopedOSDK
	Writes   WriteSink
	Failures FailureSink
	Retry    RetryPolicy
	Sleep    func(time.Duration) // nil → time.Sleep
	Now      func() time.Time    // nil → time.Now
	// DepthLimit caps chained re-triggers; 0 means DefaultChainDepthLimit.
	DepthLimit int
	// QueueSize bounds the event queue; 0 means DefaultQueueSize.
	QueueSize int

	queueOnce sync.Once
	queue     chan TriggerEvent
}

func (w *Worker) events() chan TriggerEvent {
	w.queueOnce.Do(func() {
		size := w.QueueSize
		if size <= 0 {
			size = DefaultQueueSize
		}
		w.queue = make(chan TriggerEvent, size)
	})
	return w.queue
}

// Enqueue adds an external trigger event to the queue. Returns an error when
// the queue is full — backpressure is the caller's concern for external
// events.
func (w *Worker) Enqueue(ev TriggerEvent) error {
	select {
	case w.events() <- ev:
		return nil
	default:
		return fmt.Errorf("function worker: queue full (%d events)", cap(w.queue))
	}
}

// Tick injects one scheduled tick: every function whose cron schedule matches
// t fires. The caller owns the tick cadence (a time.Ticker in production, a
// hand-rolled list in tests) — the cron-tick source is injectable by design.
func (w *Worker) Tick(t time.Time) error {
	return w.Enqueue(TriggerEvent{Kind: TriggerScheduled, Time: t})
}

// Run processes events until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) error {
	q := w.events()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev := <-q:
			w.handle(ctx, ev)
		}
	}
}

// Drain processes queued events (including chained re-triggers) until the
// queue is empty, then returns. Used by tests and on_demand CLI runs.
func (w *Worker) Drain(ctx context.Context) {
	q := w.events()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-q:
			w.handle(ctx, ev)
		default:
			return
		}
	}
}

func (w *Worker) handle(ctx context.Context, ev TriggerEvent) {
	var specs []*ontology.Function
	switch ev.Kind {
	case TriggerObjectUpdated:
		specs = w.Registry.LookupOnUpdate(ev.ObjectType, ev.Changed)
	case TriggerActionCompleted:
		specs = w.Registry.LookupOnAction(ev.Layer, ev.Action)
	case TriggerDomainEvent:
		specs = w.Registry.LookupOnEvent(ev.Layer, ev.Event)
	case TriggerScheduled:
		specs = w.Registry.ScheduledAt(ev.Time)
	case TriggerOnDemand:
		spec, _, ok := w.Registry.Lookup(ev.Function)
		if !ok {
			w.recordFailure(ctx, ev.Function, ev, "on_demand trigger: function is not registered")
			return
		}
		if !spec.Spec.Trigger.OnDemand {
			w.recordFailure(ctx, ev.Function, ev, "on_demand trigger: function does not declare trigger.on_demand")
			return
		}
		specs = []*ontology.Function{spec}
	default:
		w.recordFailure(ctx, "", ev, fmt.Sprintf("unknown trigger kind %q", ev.Kind))
		return
	}
	for _, spec := range specs {
		w.dispatch(ctx, spec, ev)
	}
}

// dispatch runs one function with retry, writes its outputs, and enqueues the
// chained ObjectUpdated event.
func (w *Worker) dispatch(ctx context.Context, spec *ontology.Function, ev TriggerEvent) {
	name := spec.Metadata.Name
	_, h, ok := w.Registry.Lookup(name)
	if !ok {
		return
	}
	fctx := FunctionContext{
		ObjectID:          ev.ObjectID,
		ObjectType:        ev.ObjectType,
		ChangedProperties: ev.Changed,
		Trigger:           string(ev.Kind),
	}
	scoped := NewScopedOSDK(spec, w.OSDK)
	out, err := RunWithRetry(ctx, spec, h, fctx, scoped, w.Retry, w.Sleep, w.Now, w.Failures)
	if err != nil {
		return // exhausted; RunWithRetry already recorded the failure
	}

	now := w.now()
	changedByType := map[string]map[string]any{}
	for _, decl := range spec.Spec.Output.Writes {
		v, has := out[decl.Property]
		if !has {
			continue // functions may omit declared outputs
		}
		if w.Writes != nil {
			write := Write{
				ObjectType: decl.ObjectType,
				ObjectID:   ev.ObjectID,
				Property:   decl.Property,
				Value:      v,
				EditedBy:   "function:" + name,
				At:         now,
			}
			if err := w.Writes.Apply(ctx, write); err != nil {
				w.recordFailure(ctx, name, ev, fmt.Sprintf("write %s.%s: %v", decl.ObjectType, decl.Property, err))
				continue
			}
		}
		if changedByType[decl.ObjectType] == nil {
			changedByType[decl.ObjectType] = map[string]any{}
		}
		changedByType[decl.ObjectType][decl.Property] = v
	}

	// Chaining (elo_functions.md §8): each written object type re-enters the
	// queue as an ObjectUpdated event carrying the changed properties.
	for objType, changed := range changedByType {
		next := TriggerEvent{
			Kind:       TriggerObjectUpdated,
			ObjectType: objType,
			ObjectID:   ev.ObjectID,
			Changed:    changed,
			Depth:      ev.Depth + 1,
		}
		if next.Depth > w.depthLimit() {
			w.recordFailure(ctx, name, ev, fmt.Sprintf("chain depth limit %d exceeded — possible function cycle; run DetectCycles", w.depthLimit()))
			continue
		}
		select {
		case w.events() <- next:
		default:
			w.recordFailure(ctx, name, ev, "queue full; chained event dropped")
		}
	}
}

func (w *Worker) depthLimit() int {
	if w.DepthLimit > 0 {
		return w.DepthLimit
	}
	return DefaultChainDepthLimit
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Worker) recordFailure(ctx context.Context, fn string, ev TriggerEvent, msg string) {
	if w.Failures == nil {
		return
	}
	w.Failures.RecordFailure(ctx, Failure{
		Function:  fn,
		Trigger:   string(ev.Kind),
		ObjectID:  ev.ObjectID,
		LastError: msg,
		At:        w.now(),
	})
}
