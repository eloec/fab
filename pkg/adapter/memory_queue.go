package adapter

import (
	"context"
	"fmt"
	"sync"
)

// memMsg is one in-flight message on a MemoryQueue channel.
type memMsg struct {
	body       []byte
	attributes map[string]string
}

// MemoryQueue is a fully working in-process pub/sub queue built on Go
// channels — the stdlib-only "real" queue implementation alongside the
// SDK-backed sqs/kafka stubs (elo_adapters.md §2). Subscribers consume
// asynchronously with bounded concurrency; messages published before any
// subscriber exists wait in the channel buffer.
type MemoryQueue struct {
	mu       sync.Mutex
	queues   map[string]chan memMsg
	capacity int
	seq      int
}

// NewMemoryQueue returns an empty MemoryQueue. capacity is the per-queue
// buffer size (defaults to 1024 when <= 0).
func NewMemoryQueue(capacity int) *MemoryQueue {
	if capacity <= 0 {
		capacity = 1024
	}
	return &MemoryQueue{queues: map[string]chan memMsg{}, capacity: capacity}
}

// Facade returns FacadeQueue.
func (*MemoryQueue) Facade() Facade { return FacadeQueue }

// Name returns "memory".
func (*MemoryQueue) Name() string { return "memory" }

// channel returns the channel for queue, creating it on first use so
// publish-before-create works the way in-process tests expect.
func (m *MemoryQueue) channel(queue string) chan memMsg {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, ok := m.queues[queue]
	if !ok {
		ch = make(chan memMsg, m.capacity)
		m.queues[queue] = ch
	}
	return ch
}

// Publish enqueues message. Returns an error when the buffer is full rather
// than blocking — backpressure surfaces immediately in dev (A10).
func (m *MemoryQueue) Publish(_ context.Context, queue string, message []byte, attributes map[string]string) (string, error) {
	ch := m.channel(queue)
	msg := memMsg{body: append([]byte(nil), message...), attributes: attributes}
	select {
	case ch <- msg:
	default:
		return "", fmt.Errorf("memory-queue: queue %q is full (%d messages)", queue, cap(ch))
	}
	m.mu.Lock()
	m.seq++
	id := fmt.Sprintf("mem-%s-%d", queue, m.seq)
	m.mu.Unlock()
	return id, nil
}

// Subscribe starts opts.MaxConcurrent consumer goroutines (default 1) and
// returns immediately. Consumers stop when ctx is cancelled or the queue is
// deleted (channel closed).
func (m *MemoryQueue) Subscribe(ctx context.Context, queue string, handler QueueHandler, opts SubscribeOptions) error {
	if handler == nil {
		return fmt.Errorf("memory-queue: nil handler")
	}
	n := opts.MaxConcurrent
	if n <= 0 {
		n = 1
	}
	ch := m.channel(queue)
	for i := 0; i < n; i++ {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case msg, ok := <-ch:
					if !ok {
						return
					}
					// Handler errors are swallowed here: the in-process queue
					// has no redelivery; provider adapters retry per their
					// own semantics (elo_adapters.md §4).
					_ = handler(ctx, msg.body, msg.attributes)
				}
			}
		}()
	}
	return nil
}

// CreateQueue provisions the channel. QueueConfig knobs (visibility timeout,
// DLQ) have no in-process equivalent and are accepted for interface parity.
func (m *MemoryQueue) CreateQueue(_ context.Context, name string, _ QueueConfig) error {
	m.channel(name)
	return nil
}

// DeleteQueue closes the channel, stopping consumers and dropping buffered
// messages.
func (m *MemoryQueue) DeleteQueue(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ch, ok := m.queues[name]; ok {
		close(ch)
		delete(m.queues, name)
	}
	return nil
}

func init() {
	Default().Register(FacadeQueue, "memory", func(cfg Config) (Adapter, error) {
		return NewMemoryQueue(cfg.GetInt("capacity", 0)), nil
	})
}
