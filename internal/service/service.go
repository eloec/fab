// Package service implements the service-registration and assembly model
// from .claude/plans/genesis/elo_services.md.
//
// A Service is a unit of business logic that exposes a gRPC contract. Layer
// packages register their Service implementations into a process-local
// Registry at init() time — the Go equivalent of the Python entry-point
// mechanism described in §6.
//
// An Assembly is a named, configured grouping of Services packaged into one
// deployable container. Assembly YAML lets the deployment topology change
// (monolith vs grouped vs per-service microservices) without modifying any
// service code (§5).
package service

import (
	"context"
	"fmt"
	"sort"
	"sync"
)

// Server abstracts whatever gRPC server (or test double) a Service registers
// itself onto. We keep the surface tiny — concrete code uses google.golang.org/grpc;
// tests inject a mock that records registrations.
type Server interface {
	RegisterService(name string, impl any)
}

// Service is the contract every layer service implements.
//
// Name is the gRPC service name from the proto contract (e.g. "AISService").
// Layer is the owning layer's name. Register attaches the service to a Server.
type Service interface {
	Name() string
	Layer() string
	Register(server Server)
}

// Worker is the async equivalent of Service — for queue consumers, function
// workers, and pipeline runners (elo_services.md §5 background-workers).
type Worker interface {
	Name() string
	Layer() string
	Run(ctx context.Context) error
}

// Registry tracks which services and workers are registered. The Assembly
// builder reads from it to produce the generic entrypoint (§7). Method
// handlers (serve.go) power the RPC dispatch in Serve and the in-process
// resolver (§9).
type Registry struct {
	mu       sync.RWMutex
	services map[string]Service
	workers  map[string]Worker
	methods  map[string]map[string]Handler
}

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry {
	return &Registry{
		services: map[string]Service{},
		workers:  map[string]Worker{},
		methods:  map[string]map[string]Handler{},
	}
}

// Default is the global registry. Layer packages call Default().Register(...)
// from init().
var Default = NewRegistry()

// Register adds s to the registry. Duplicate names panic — name collisions
// in proto contracts are a build-time bug to surface immediately.
func (r *Registry) Register(s Service) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.services[s.Name()]; exists {
		panic(fmt.Sprintf("service: duplicate registration for %s", s.Name()))
	}
	r.services[s.Name()] = s
}

// RegisterWorker adds w to the registry.
func (r *Registry) RegisterWorker(w Worker) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.workers[w.Name()]; exists {
		panic(fmt.Sprintf("worker: duplicate registration for %s", w.Name()))
	}
	r.workers[w.Name()] = w
}

// Services returns every registered service sorted by name.
func (r *Registry) Services() []Service {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Service, 0, len(r.services))
	for _, s := range r.services {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Workers returns every registered worker sorted by name.
func (r *Registry) Workers() []Worker {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Worker, 0, len(r.workers))
	for _, w := range r.workers {
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Lookup returns the service registered under name, if any.
func (r *Registry) Lookup(name string) (Service, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.services[name]
	return s, ok
}

// MockServer captures RegisterService calls so assembly tests can verify
// which services land in which assembly without spinning up gRPC.
type MockServer struct {
	mu    sync.Mutex
	calls []string
}

// NewMockServer returns an empty MockServer.
func NewMockServer() *MockServer { return &MockServer{} }

// RegisterService records name and discards impl.
func (m *MockServer) RegisterService(name string, _ any) {
	m.mu.Lock()
	m.calls = append(m.calls, name)
	m.mu.Unlock()
}

// Names returns the list of services that called RegisterService.
func (m *MockServer) Names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]string(nil), m.calls...)
	sort.Strings(out)
	return out
}
