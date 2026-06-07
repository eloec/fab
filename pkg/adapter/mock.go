package adapter

import (
	"context"
	"fmt"
	"sync"
)

// MockQueue is the in-memory queue adapter every test uses.
//
// elo_adapters.md §10 mandates that every facade has a mock adapter and that
// app/service tests use mocks rather than real providers. MockQueue records
// every call so tests can assert on side effects.
type MockQueue struct {
	mu          sync.Mutex
	publishes   map[string][][]byte
	subscribers map[string]QueueHandler
	queues      map[string]QueueConfig
}

// NewMockQueue returns an empty MockQueue.
func NewMockQueue() *MockQueue {
	return &MockQueue{
		publishes:   map[string][][]byte{},
		subscribers: map[string]QueueHandler{},
		queues:      map[string]QueueConfig{},
	}
}

// Facade returns FacadeQueue.
func (*MockQueue) Facade() Facade { return FacadeQueue }

// Name returns "mock".
func (*MockQueue) Name() string { return "mock" }

// Publish records the message. If a subscriber is registered for the queue it
// is invoked synchronously — this matches the in-process behaviour app tests
// rely on.
func (m *MockQueue) Publish(ctx context.Context, queue string, message []byte, _ map[string]string) (string, error) {
	m.mu.Lock()
	m.publishes[queue] = append(m.publishes[queue], append([]byte(nil), message...))
	handler := m.subscribers[queue]
	m.mu.Unlock()
	if handler != nil {
		if err := handler(ctx, message, nil); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("mock-%s-%d", queue, len(m.publishes[queue])), nil
}

// Subscribe registers handler for queue. Synchronous: the next Publish on
// this queue invokes handler before returning.
func (m *MockQueue) Subscribe(_ context.Context, queue string, handler QueueHandler, _ SubscribeOptions) error {
	m.mu.Lock()
	m.subscribers[queue] = handler
	m.mu.Unlock()
	return nil
}

// CreateQueue records the queue's configuration.
func (m *MockQueue) CreateQueue(_ context.Context, name string, cfg QueueConfig) error {
	m.mu.Lock()
	m.queues[name] = cfg
	m.mu.Unlock()
	return nil
}

// DeleteQueue removes the queue from MockQueue's bookkeeping.
func (m *MockQueue) DeleteQueue(_ context.Context, name string) error {
	m.mu.Lock()
	delete(m.queues, name)
	delete(m.publishes, name)
	delete(m.subscribers, name)
	m.mu.Unlock()
	return nil
}

// Published returns the messages published to queue, in order.
func (m *MockQueue) Published(queue string) [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]byte, len(m.publishes[queue]))
	for i, b := range m.publishes[queue] {
		out[i] = append([]byte(nil), b...)
	}
	return out
}

// MockSecrets is the in-memory secrets adapter for dev and tests.
type MockSecrets struct {
	mu    sync.RWMutex
	store map[string]string
}

// NewMockSecrets returns an empty MockSecrets seeded with values.
func NewMockSecrets(seed map[string]string) *MockSecrets {
	cp := map[string]string{}
	for k, v := range seed {
		cp[k] = v
	}
	return &MockSecrets{store: cp}
}

// Facade returns FacadeSecrets.
func (*MockSecrets) Facade() Facade { return FacadeSecrets }

// Name returns "mock".
func (*MockSecrets) Name() string { return "mock" }

// GetSecret returns the seeded value for ref.
func (m *MockSecrets) GetSecret(_ context.Context, ref string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.store[ref]
	if !ok {
		return "", fmt.Errorf("mock-secrets: no value for %q", ref)
	}
	return v, nil
}

// SetSecret writes ref → value.
func (m *MockSecrets) SetSecret(_ context.Context, ref, value string) error {
	m.mu.Lock()
	m.store[ref] = value
	m.mu.Unlock()
	return nil
}

func init() {
	// The mock adapters are always registered — tests need them and the dev
	// environment falls back to them when foundry.yaml selects "mock".
	Default().Register(FacadeQueue, "mock", func(_ Config) (Adapter, error) {
		return NewMockQueue(), nil
	})
	Default().Register(FacadeSecrets, "mock", func(cfg Config) (Adapter, error) {
		return NewMockSecrets(nil), nil
	})
}
