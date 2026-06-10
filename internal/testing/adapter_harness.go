package testing

import (
	"context"
	"fmt"
	"time"

	"github.com/fab-oss/foundry/pkg/adapter"
)

// AdapterIntegrationHarness drives one adapter through its lifecycle
// (elo_testing.md §6, elo_adapters.md §9). It constructs the adapter from
// the registry by (facade, name, config) — the same path the runtime uses —
// runs optional Setup/Teardown lifecycle methods, and offers a RoundTrip
// helper for queue-like facades.
//
// Usage:
//
//	h := &AdapterIntegrationHarness{Facade: adapter.FacadeQueue, Name: "memory"}
//	a, err := h.Setup(ctx)
//	defer h.Teardown(ctx)
//	got, err := h.RoundTrip(ctx, "test-q", []byte("hello"), time.Second)
type AdapterIntegrationHarness struct {
	Facade   adapter.Facade
	Name     string
	Config   adapter.Config
	Registry *adapter.Registry // nil → adapter.Default()
	Secrets  adapter.SecretsFacade

	built adapter.Adapter
}

// adapterSetup is the optional lifecycle hook an adapter may implement to
// provision provider-side state before tests run.
type adapterSetup interface {
	Setup(ctx context.Context) error
}

// adapterTeardown is the optional lifecycle hook to release provider-side
// state after tests.
type adapterTeardown interface {
	Teardown(ctx context.Context) error
}

// Setup builds the adapter (resolving any secret references in Config via
// the harness's Secrets facade) and runs its Setup hook if present.
func (h *AdapterIntegrationHarness) Setup(ctx context.Context) (adapter.Adapter, error) {
	reg := h.Registry
	if reg == nil {
		reg = adapter.Default()
	}
	a, err := reg.Load(h.Facade, h.Name, h.Config, h.Secrets)
	if err != nil {
		return nil, err
	}
	if s, ok := a.(adapterSetup); ok {
		if err := s.Setup(ctx); err != nil {
			return nil, fmt.Errorf("adapter %s/%s setup: %w", h.Facade, h.Name, err)
		}
	}
	h.built = a
	return a, nil
}

// Adapter returns the built adapter, or nil before Setup.
func (h *AdapterIntegrationHarness) Adapter() adapter.Adapter { return h.built }

// Teardown runs the adapter's Teardown hook (or Close) if present. Safe to
// call when Setup never ran.
func (h *AdapterIntegrationHarness) Teardown(ctx context.Context) error {
	if h.built == nil {
		return nil
	}
	if t, ok := h.built.(adapterTeardown); ok {
		return t.Teardown(ctx)
	}
	if c, ok := h.built.(interface{ Close() error }); ok {
		return c.Close()
	}
	return nil
}

// RoundTrip is the queue-facade helper from elo_adapters.md §9: create the
// queue, subscribe, publish payload, and wait until it is delivered (or
// timeout elapses). The harness's adapter must satisfy QueueFacade.
func (h *AdapterIntegrationHarness) RoundTrip(ctx context.Context, queue string, payload []byte, timeout time.Duration) ([]byte, error) {
	if h.built == nil {
		return nil, fmt.Errorf("harness: call Setup before RoundTrip")
	}
	q, ok := h.built.(adapter.QueueFacade)
	if !ok {
		return nil, fmt.Errorf("harness: %s/%s is not a QueueFacade — RoundTrip only applies to queue-like adapters", h.Facade, h.Name)
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := q.CreateQueue(subCtx, queue, adapter.QueueConfig{}); err != nil {
		return nil, fmt.Errorf("create queue: %w", err)
	}
	received := make(chan []byte, 1)
	err := q.Subscribe(subCtx, queue, func(_ context.Context, msg []byte, _ map[string]string) error {
		select {
		case received <- msg:
		default:
		}
		return nil
	}, adapter.SubscribeOptions{MaxConcurrent: 1})
	if err != nil {
		return nil, fmt.Errorf("subscribe: %w", err)
	}
	if _, err := q.Publish(subCtx, queue, payload, nil); err != nil {
		return nil, fmt.Errorf("publish: %w", err)
	}
	select {
	case msg := <-received:
		return msg, nil
	case <-time.After(timeout):
		return nil, fmt.Errorf("round-trip on queue %q timed out after %s", queue, timeout)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
