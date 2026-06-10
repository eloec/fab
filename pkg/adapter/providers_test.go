package adapter_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fab-oss/foundry/pkg/adapter"
)

func TestFSStoragePutGetURLDelete(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := adapter.NewFSStorage(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "reports/2026/q1.json", []byte(`{"ok":true}`), "application/json"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "reports/2026/q1.json")
	if err != nil || string(got) != `{"ok":true}` {
		t.Fatalf("get: %q %v", got, err)
	}
	url, err := s.URL(ctx, "reports/2026/q1.json", 60)
	if err != nil || !strings.HasPrefix(url, "file://") || !strings.Contains(url, "q1.json") {
		t.Fatalf("url: %q %v", url, err)
	}
	if err := s.Delete(ctx, "reports/2026/q1.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "reports/2026/q1.json"); err == nil {
		t.Error("deleted object should be gone")
	}
	// Deleting again is not an error (s3 semantics).
	if err := s.Delete(ctx, "reports/2026/q1.json"); err != nil {
		t.Errorf("double delete: %v", err)
	}
}

func TestFSStorageRejectsTraversal(t *testing.T) {
	ctx := context.Background()
	s, _ := adapter.NewFSStorage(t.TempDir())
	for _, key := range []string{"../escape", "/abs/path", "a/../../b"} {
		if _, err := s.Put(ctx, key, []byte("x"), ""); err == nil {
			t.Errorf("key %q should be rejected", key)
		}
	}
}

func TestFSStorageRegistryRequiresRoot(t *testing.T) {
	if _, err := adapter.Default().Build(adapter.FacadeStorage, "fs", adapter.Config{}); err == nil {
		t.Error("fs storage without root should fail at construction (A10)")
	}
}

func TestMemoryCacheExpiry(t *testing.T) {
	ctx := context.Background()
	c := adapter.NewMemoryCache()
	now := time.Now()
	c.SetClock(func() time.Time { return now })

	if err := c.Set(ctx, "session", []byte("alive"), 30); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := c.Get(ctx, "session"); !ok {
		t.Fatal("fresh entry should hit")
	}
	now = now.Add(31 * time.Second)
	if _, ok, _ := c.Get(ctx, "session"); ok {
		t.Error("expired entry should miss")
	}
	// ttl <= 0 → no expiry.
	_ = c.Set(ctx, "forever", []byte("x"), 0)
	now = now.Add(1000 * time.Hour)
	if _, ok, _ := c.Get(ctx, "forever"); !ok {
		t.Error("no-ttl entry should survive")
	}
	_ = c.Delete(ctx, "forever")
	if _, ok, _ := c.Get(ctx, "forever"); ok {
		t.Error("deleted entry should miss")
	}
}

func TestEnvSecrets(t *testing.T) {
	t.Setenv("PROD_ANTHROPIC_API_KEY", "sk-env")
	e := adapter.NewEnvSecrets("")
	v, err := e.GetSecret(context.Background(), "prod/anthropic/api-key")
	if err != nil || v != "sk-env" {
		t.Fatalf("got %q %v", v, err)
	}
	if _, err := e.GetSecret(context.Background(), "absent/ref"); err == nil {
		t.Error("missing variable should error")
	}
	if err := e.SetSecret(context.Background(), "x", "y"); err == nil {
		t.Error("env secrets are read-only")
	}
}

func TestFileSecretsRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "secrets.json")
	f, err := adapter.NewFileSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.GetSecret(ctx, "missing"); err == nil {
		t.Error("missing ref should error")
	}
	if err := f.SetSecret(ctx, "db/url", "postgres://x"); err != nil {
		t.Fatal(err)
	}
	v, err := f.GetSecret(ctx, "db/url")
	if err != nil || v != "postgres://x" {
		t.Fatalf("got %q %v", v, err)
	}
	// A second instance reads the persisted file.
	f2, _ := adapter.NewFileSecrets(path)
	if v, _ := f2.GetSecret(ctx, "db/url"); v != "postgres://x" {
		t.Errorf("persisted value: %q", v)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("secrets file mode %v, want 0600", info.Mode().Perm())
	}
}

func TestLocalAIDeterministic(t *testing.T) {
	ctx := context.Background()
	ai := adapter.NewLocalAI("")
	a, err := ai.Generate(ctx, "Assess the sanctions risk for vessel X", adapter.AIOptions{Model: "local-template-v1"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := ai.Generate(ctx, "Assess the sanctions risk for vessel X", adapter.AIOptions{Model: "local-template-v1"})
	if a != b {
		t.Errorf("same prompt must produce identical output: %q vs %q", a, b)
	}
	c, _ := ai.Generate(ctx, "A different prompt", adapter.AIOptions{})
	if a == c {
		t.Error("different prompts should produce different output")
	}
	if !strings.Contains(a, "local-template-v1") {
		t.Errorf("output should name the model: %q", a)
	}
	if _, err := ai.Generate(ctx, "  ", adapter.AIOptions{}); err == nil {
		t.Error("empty prompt should error")
	}
}

func TestNotInstalledAdaptersListedAndStructured(t *testing.T) {
	// Stubs are registered (so foundry.yaml can select them)...
	names := adapter.Default().Names(adapter.FacadeQueue)
	found := false
	for _, n := range names {
		if n == "sqs" {
			found = true
		}
	}
	if !found {
		t.Fatalf("sqs should be listed for queue, got %v", names)
	}
	// ...but building them yields the structured error.
	_, err := adapter.Default().Build(adapter.FacadeQueue, "sqs", nil)
	var notInstalled *adapter.NotInstalledError
	if !errors.As(err, &notInstalled) {
		t.Fatalf("want NotInstalledError, got %v", err)
	}
	if notInstalled.Facade != adapter.FacadeQueue || notInstalled.Name != "sqs" {
		t.Errorf("error fields: %+v", notInstalled)
	}
	if !strings.Contains(notInstalled.Hint, "fab new adapter") {
		t.Errorf("hint should explain how to add the adapter: %q", notInstalled.Hint)
	}
}

func TestRegistryInfosMarksInstalled(t *testing.T) {
	infos := adapter.Default().Infos()
	byKey := map[string]adapter.Info{}
	for _, i := range infos {
		byKey[string(i.Facade)+"/"+i.Name] = i
	}
	if i := byKey["queue/memory"]; !i.Installed {
		t.Error("queue/memory should be installed")
	}
	if i := byKey["queue/sqs"]; i.Installed {
		t.Error("queue/sqs should be a stub")
	}
	if i := byKey["ai/local"]; !i.Installed {
		t.Error("ai/local should be installed")
	}
}
