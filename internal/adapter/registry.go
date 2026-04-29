package adapter

import (
	"fmt"
	"sort"
	"sync"
)

// Factory builds an adapter from injected Config.
type Factory func(Config) (Adapter, error)

// Registry tracks which factories implement which (Facade, name) pair.
//
// Adapter packages call Register from their init() functions. Tests construct
// their own Registry to avoid leaking state across cases.
type Registry struct {
	mu    sync.RWMutex
	items map[Facade]map[string]Factory
}

// global is the process-wide registry. Adapters register here at init time.
var global = NewRegistry()

// Default returns the global registry.
func Default() *Registry { return global }

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry {
	return &Registry{items: map[Facade]map[string]Factory{}}
}

// Register adds factory under (facade, name). Calling Register twice for the
// same pair panics — adapter packages should only register once per init().
func (r *Registry) Register(facade Facade, name string, factory Factory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bucket, ok := r.items[facade]
	if !ok {
		bucket = map[string]Factory{}
		r.items[facade] = bucket
	}
	if _, exists := bucket[name]; exists {
		panic(fmt.Sprintf("adapter: duplicate registration for %s/%s", facade, name))
	}
	bucket[name] = factory
}

// Build constructs the adapter for (facade, name) using cfg. Returns a clear
// error when no adapter is registered, so missing-adapter failures surface at
// startup (A10) rather than first call.
func (r *Registry) Build(facade Facade, name string, cfg Config) (Adapter, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	bucket, ok := r.items[facade]
	if !ok {
		return nil, fmt.Errorf("adapter: no implementations registered for facade %q", facade)
	}
	factory, ok := bucket[name]
	if !ok {
		return nil, fmt.Errorf("adapter: no %s adapter named %q (registered: %v)", facade, name, r.namesFor(facade))
	}
	return factory(cfg)
}

// Names returns the registered adapter names for one facade in alphabetical order.
func (r *Registry) Names(facade Facade) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.namesFor(facade)
}

func (r *Registry) namesFor(facade Facade) []string {
	bucket := r.items[facade]
	out := make([]string, 0, len(bucket))
	for k := range bucket {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Facades returns every facade that has at least one registered adapter.
func (r *Registry) Facades() []Facade {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Facade, 0, len(r.items))
	for f := range r.items {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
