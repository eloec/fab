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
	// stubs records (facade, name) pairs registered via RegisterNotInstalled.
	// `fab adapter available` uses it to mark which entries are real
	// implementations and which need a provider SDK (elo_adapters.md §2).
	stubs map[Facade]map[string]string // facade → name → install hint
}

// global is the process-wide registry. Adapters register here at init time.
var global = NewRegistry()

// Default returns the global registry.
func Default() *Registry { return global }

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry {
	return &Registry{
		items: map[Facade]map[string]Factory{},
		stubs: map[Facade]map[string]string{},
	}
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

// RegisterNotInstalled registers a placeholder factory for an adapter whose
// provider SDK is not compiled into this binary. The name shows up in
// `fab adapter available` and is a valid foundry.yaml selection (production
// builds link the real implementation); building it at runtime yields a
// structured NotInstalledError carrying the install hint.
func (r *Registry) RegisterNotInstalled(facade Facade, name, hint string) {
	if hint == "" {
		hint = fmt.Sprintf("add the provider package under layers/<owner>/packages/go/adapter_%s and rebuild fab (elo_adapters.md §8)", name)
	}
	r.Register(facade, name, func(Config) (Adapter, error) {
		return nil, &NotInstalledError{Facade: facade, Name: name, Hint: hint}
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	bucket, ok := r.stubs[facade]
	if !ok {
		bucket = map[string]string{}
		r.stubs[facade] = bucket
	}
	bucket[name] = hint
}

// Info is one row in the `fab adapter available` listing.
type Info struct {
	Facade    Facade `json:"facade"`
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Hint      string `json:"hint,omitempty"` // install hint when !Installed
}

// Infos returns every registered adapter across all facades, sorted by
// (facade, name), with installed-vs-stub status.
func (r *Registry) Infos() []Info {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Info
	for facade, bucket := range r.items {
		for name := range bucket {
			hint, isStub := r.stubs[facade][name]
			out = append(out, Info{Facade: facade, Name: name, Installed: !isStub, Hint: hint})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Facade != out[j].Facade {
			return out[i].Facade < out[j].Facade
		}
		return out[i].Name < out[j].Name
	})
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
