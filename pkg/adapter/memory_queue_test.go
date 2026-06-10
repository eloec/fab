package adapter_test

import (
	"context"
	"testing"
	"time"

	"github.com/fab-oss/foundry/pkg/adapter"
)

func waitFor(t *testing.T, ch <-chan []byte, want string) {
	t.Helper()
	select {
	case got := <-ch:
		if string(got) != want {
			t.Fatalf("received %q want %q", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %q", want)
	}
}

func TestMemoryQueuePubSubRoundTrip(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := adapter.NewMemoryQueue(0)

	if err := q.CreateQueue(ctx, "orders", adapter.QueueConfig{}); err != nil {
		t.Fatal(err)
	}
	received := make(chan []byte, 4)
	err := q.Subscribe(ctx, "orders", func(_ context.Context, msg []byte, _ map[string]string) error {
		received <- msg
		return nil
	}, adapter.SubscribeOptions{MaxConcurrent: 2})
	if err != nil {
		t.Fatal(err)
	}
	id, err := q.Publish(ctx, "orders", []byte("order-1"), map[string]string{"type": "OrderPlaced"})
	if err != nil || id == "" {
		t.Fatalf("publish: %q %v", id, err)
	}
	waitFor(t, received, "order-1")
}

func TestMemoryQueueBuffersBeforeSubscribe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := adapter.NewMemoryQueue(0)
	if _, err := q.Publish(ctx, "early", []byte("buffered"), nil); err != nil {
		t.Fatal(err)
	}
	received := make(chan []byte, 1)
	_ = q.Subscribe(ctx, "early", func(_ context.Context, msg []byte, _ map[string]string) error {
		received <- msg
		return nil
	}, adapter.SubscribeOptions{})
	waitFor(t, received, "buffered")
}

func TestMemoryQueueFullBufferErrors(t *testing.T) {
	ctx := context.Background()
	q := adapter.NewMemoryQueue(1)
	if _, err := q.Publish(ctx, "tiny", []byte("1"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Publish(ctx, "tiny", []byte("2"), nil); err == nil {
		t.Error("publish past capacity should error, not block")
	}
}

func TestMemoryQueueDeleteStopsDelivery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := adapter.NewMemoryQueue(0)
	if err := q.DeleteQueue(ctx, "gone"); err != nil {
		t.Fatal(err)
	}
	// Deleting then publishing recreates a fresh queue; subscribers from
	// before the delete must not receive anything because their channel closed.
	received := make(chan []byte, 1)
	_ = q.Subscribe(ctx, "x", func(_ context.Context, msg []byte, _ map[string]string) error {
		received <- msg
		return nil
	}, adapter.SubscribeOptions{})
	if err := q.DeleteQueue(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Publish(ctx, "x", []byte("after-delete"), nil); err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-received:
		t.Fatalf("stale subscriber received %q after queue deletion", msg)
	case <-time.After(100 * time.Millisecond):
		// expected: no delivery
	}
}
