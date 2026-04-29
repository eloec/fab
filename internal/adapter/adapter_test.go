package adapter_test

import (
	"context"
	"testing"

	"github.com/fab-oss/foundry/internal/adapter"
)

func TestRegistryBuildsRegisteredAdapter(t *testing.T) {
	a, err := adapter.Default().Build(adapter.FacadeQueue, "mock", nil)
	if err != nil {
		t.Fatal(err)
	}
	q, ok := a.(adapter.QueueFacade)
	if !ok {
		t.Fatal("mock queue did not satisfy QueueFacade")
	}
	if _, err := q.Publish(context.Background(), "test", []byte("hi"), nil); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryUnknownAdapterErrors(t *testing.T) {
	if _, err := adapter.Default().Build(adapter.FacadeQueue, "does-not-exist", nil); err == nil {
		t.Fatal("expected error for unknown adapter")
	}
}

func TestConfigRequireFailsForMissingKey(t *testing.T) {
	cfg := adapter.Config{"present": "yes"}
	if _, err := cfg.Require("absent"); err == nil {
		t.Fatal("expected error for missing required key")
	}
	if v, err := cfg.Require("present"); err != nil || v != "yes" {
		t.Fatalf("Require(present)=%q,%v want 'yes',nil", v, err)
	}
}

func TestMockQueueSubscribeReceivesPublish(t *testing.T) {
	q := adapter.NewMockQueue()
	got := [][]byte{}
	if err := q.Subscribe(context.Background(), "orders", func(_ context.Context, msg []byte, _ map[string]string) error {
		got = append(got, msg)
		return nil
	}, adapter.SubscribeOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Publish(context.Background(), "orders", []byte("place"), nil); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || string(got[0]) != "place" {
		t.Errorf("subscriber received %v want [place]", got)
	}
}

func TestRegisterDuplicatePanics(t *testing.T) {
	r := adapter.NewRegistry()
	r.Register(adapter.FacadeQueue, "x", func(_ adapter.Config) (adapter.Adapter, error) { return nil, nil })
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on duplicate registration")
		}
	}()
	r.Register(adapter.FacadeQueue, "x", func(_ adapter.Config) (adapter.Adapter, error) { return nil, nil })
}
