package testing

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/fab-oss/foundry/internal/service"
)

// FunctionNotifier is the synchronization seam for elo_testing.md §8's
// `harness.wait_for_function(name, object_id)`. The production function
// worker calls Notify when a function run for (name, objectID) completes;
// tests block in WaitForFunction until it does.
type FunctionNotifier interface {
	Notify(function, objectID string)
}

// InMemoryNotifier is the in-process FunctionNotifier the harness uses.
type InMemoryNotifier struct {
	mu   sync.Mutex
	done map[string]chan struct{}
}

// NewInMemoryNotifier returns an empty InMemoryNotifier.
func NewInMemoryNotifier() *InMemoryNotifier {
	return &InMemoryNotifier{done: map[string]chan struct{}{}}
}

func notifyKey(function, objectID string) string { return function + "\x00" + objectID }

// channel returns (creating if needed) the completion channel for the pair.
func (n *InMemoryNotifier) channel(function, objectID string) chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	key := notifyKey(function, objectID)
	ch, ok := n.done[key]
	if !ok {
		ch = make(chan struct{})
		n.done[key] = ch
	}
	return ch
}

// Notify marks the function run for (function, objectID) complete. Idempotent.
func (n *InMemoryNotifier) Notify(function, objectID string) {
	ch := n.channel(function, objectID)
	select {
	case <-ch:
		// already closed
	default:
		close(ch)
	}
}

// Wait blocks until Notify(function, objectID) is called or timeout elapses.
func (n *InMemoryNotifier) Wait(function, objectID string, timeout time.Duration) error {
	select {
	case <-n.channel(function, objectID):
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("function %q never completed for object %q (after %s)", function, objectID, timeout)
	}
}

// Fixture is one row from tests/fixtures/*.yaml (elo_testing.md §9):
//
//   - kind: Vessel
//     id: vessel-1
//     mmsi: "636017829"
type Fixture struct {
	Kind string
	Row  map[string]any
}

// LoadFixtureFile parses one fixture YAML — a list of {kind, id, ...props}.
func LoadFixtureFile(path string) ([]Fixture, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw []map[string]any
	if err := yaml.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("parse fixture %s: %w", path, err)
	}
	out := make([]Fixture, 0, len(raw))
	for i, entry := range raw {
		kind, _ := entry["kind"].(string)
		if kind == "" {
			return nil, fmt.Errorf("%s: fixture entry %d has no kind", path, i)
		}
		row := make(map[string]any, len(entry))
		for k, v := range entry {
			if k == "kind" {
				continue
			}
			row[k] = v
		}
		out = append(out, Fixture{Kind: kind, Row: row})
	}
	return out, nil
}

// SeedFromFixtures loads every fixture file into osdk, grouping rows by kind.
func SeedFromFixtures(osdk *MockOSDK, paths ...string) error {
	byKind := map[string][]map[string]any{}
	for _, p := range paths {
		fixtures, err := LoadFixtureFile(p)
		if err != nil {
			return err
		}
		for _, f := range fixtures {
			byKind[f.Kind] = append(byKind[f.Kind], f.Row)
		}
	}
	for kind, rows := range byKind {
		osdk.Seed(kind, rows)
	}
	return nil
}

// AssemblyTestHarness starts the services an assembly YAML names and exposes
// a seeded MockOSDK plus a function-completion synchronizer
// (elo_testing.md §8). The HTTP surface is an httptest.Server on an
// ephemeral port with one route per registered service.
//
// Limitation: internal/service's Server seam is RegisterService(name, impl) —
// it does not expose typed gRPC dispatch. The harness therefore mounts a
// JSON status endpoint per service (GET /services/<name>) proving the
// assembly's composition and lifecycle; method-level calls go through the
// service implementations directly, which tests can fetch from the registry.
type AssemblyTestHarness struct {
	Assembly *service.Assembly
	OSDK     *MockOSDK
	Notifier *InMemoryNotifier

	// WaitTimeout bounds WaitForFunction. Defaults to 2s.
	WaitTimeout time.Duration

	registered []string
	httpServer *httptest.Server
	cancel     context.CancelFunc
}

// httpRegistrar adapts http.ServeMux to service.Server: every registered
// service gets a status route.
type httpRegistrar struct {
	mu    sync.Mutex
	mux   *http.ServeMux
	names []string
}

func (r *httpRegistrar) RegisterService(name string, _ any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, name)
	pattern := "/services/" + name
	r.mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"service": name, "status": "ok"})
	})
}

// NewAssemblyHarness loads the assembly at path, seeds a MockOSDK from the
// fixture files, starts the assembly's services from registry on an
// ephemeral httptest port, and returns the running harness. Callers must
// Teardown.
func NewAssemblyHarness(path string, registry *service.Registry, fixturePaths ...string) (*AssemblyTestHarness, error) {
	a, err := service.LoadAssembly(path)
	if err != nil {
		return nil, err
	}
	osdk := NewMockOSDK()
	if err := SeedFromFixtures(osdk, fixturePaths...); err != nil {
		return nil, err
	}
	if registry == nil {
		registry = service.Default
	}

	mux := http.NewServeMux()
	registrar := &httpRegistrar{mux: mux}
	ctx, cancel := context.WithCancel(context.Background())
	if err := a.Serve(ctx, registry, registrar); err != nil {
		cancel()
		return nil, fmt.Errorf("serve assembly %s: %w", a.Metadata.Name, err)
	}
	ts := httptest.NewServer(mux)

	registrar.mu.Lock()
	names := append([]string(nil), registrar.names...)
	registrar.mu.Unlock()
	sort.Strings(names)

	return &AssemblyTestHarness{
		Assembly:    a,
		OSDK:        osdk,
		Notifier:    NewInMemoryNotifier(),
		WaitTimeout: 2 * time.Second,
		registered:  names,
		httpServer:  ts,
		cancel:      cancel,
	}, nil
}

// URL returns the harness's base URL (ephemeral port).
func (h *AssemblyTestHarness) URL() string { return h.httpServer.URL }

// Services returns the names of services the assembly actually registered.
func (h *AssemblyTestHarness) Services() []string {
	return append([]string(nil), h.registered...)
}

// WaitForFunction blocks until the named function completes for objectID —
// the `harness.wait_for_function` hook from elo_testing.md §8. Completion is
// signalled via the harness's Notifier (the in-memory FunctionNotifier).
func (h *AssemblyTestHarness) WaitForFunction(name, objectID string) error {
	timeout := h.WaitTimeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	return h.Notifier.Wait(name, objectID, timeout)
}

// Teardown stops the HTTP server and cancels the workers' context. Safe to
// call more than once.
func (h *AssemblyTestHarness) Teardown() {
	if h.httpServer != nil {
		h.httpServer.Close()
		h.httpServer = nil
	}
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
	}
}
