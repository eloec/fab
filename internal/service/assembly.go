package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// AssemblyKind matches the spec.type values from elo_services.md §5.
type AssemblyKind string

const (
	AssemblyGRPCServer AssemblyKind = "grpc-server"
	AssemblyWorker     AssemblyKind = "worker"
	AssemblyHybrid     AssemblyKind = "hybrid"
	AssemblyRESTAPI    AssemblyKind = "rest-api"
	AssemblyTest       AssemblyKind = "test"
)

// Assembly is the parsed assemblies/<name>.yaml.
type Assembly struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Metadata   AssemblyMeta   `yaml:"metadata"`
	Spec       AssemblySpec   `yaml:"spec"`
}

// AssemblyMeta is the assembly's identity.
type AssemblyMeta struct {
	Name string `yaml:"name"`
}

// AssemblySpec is the body. Services and Handlers list the gRPC services and
// async workers from various layers that should be packaged into one image.
//
// InProcess is the optimisation hint from §9 — services in the same assembly
// can call each other via direct method dispatch instead of localhost gRPC.
type AssemblySpec struct {
	Type      AssemblyKind     `yaml:"type"`
	Services  []AssemblyMember `yaml:"services,omitempty"`
	Handlers  []AssemblyMember `yaml:"handlers,omitempty"`
	Workers   []AssemblyMember `yaml:"workers,omitempty"`
	Functions []AssemblyMember `yaml:"functions,omitempty"`
	Compute   *AssemblyCompute `yaml:"compute,omitempty"`
	Port      int              `yaml:"port,omitempty"`
	InProcess bool             `yaml:"inProcess,omitempty"`
}

// AssemblyMember pulls one service / worker / function from a layer into the
// assembly.
type AssemblyMember struct {
	Layer    string `yaml:"layer"`
	Service  string `yaml:"service,omitempty"`
	Worker   string `yaml:"worker,omitempty"`
	Function string `yaml:"function,omitempty"`
	Language string `yaml:"language,omitempty"`
}

// AssemblyCompute is the runtime sizing block.
type AssemblyCompute struct {
	Replicas  *struct {
		Min int `yaml:"min"`
		Max int `yaml:"max"`
	} `yaml:"replicas,omitempty"`
	Resources map[string]string `yaml:"resources,omitempty"`
}

// LoadAssembly reads and parses an assembly YAML file.
func LoadAssembly(path string) (*Assembly, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var a Assembly
	if err := yaml.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := a.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &a, nil
}

// Validate enforces the apiVersion + kind invariants and that the type is
// recognised. We deliberately don't enforce that all referenced services
// exist here — that's the build pipeline's job, since those checks need the
// layer plan.
func (a *Assembly) Validate() error {
	if a.APIVersion != "fab/v1" {
		return fmt.Errorf("apiVersion must be fab/v1, got %q", a.APIVersion)
	}
	if a.Kind != "Assembly" {
		return fmt.Errorf("kind must be Assembly, got %q", a.Kind)
	}
	if a.Metadata.Name == "" {
		return errors.New("metadata.name required")
	}
	switch a.Spec.Type {
	case AssemblyGRPCServer, AssemblyWorker, AssemblyHybrid, AssemblyRESTAPI, AssemblyTest:
		// ok
	case "":
		return errors.New("spec.type required (grpc-server | worker | hybrid | rest-api | test)")
	default:
		return fmt.Errorf("unknown assembly type %q", a.Spec.Type)
	}
	return nil
}

// LoadAssemblies discovers every assemblies/*.yaml under root.
func LoadAssemblies(root string) ([]*Assembly, error) {
	matches, err := filepath.Glob(filepath.Join(root, "assemblies", "*.yaml"))
	if err != nil {
		return nil, err
	}
	out := make([]*Assembly, 0, len(matches))
	for _, p := range matches {
		a, err := LoadAssembly(p)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// Serve builds an in-process server containing every Service the assembly
// names and starts each Worker concurrently. This is the runtime path used
// by `fab dev` and the generated entrypoint from §7.
func (a *Assembly) Serve(ctx context.Context, registry *Registry, server Server) error {
	wantServices := map[string]bool{}
	for _, m := range a.Spec.Services {
		wantServices[m.Service] = true
	}
	for _, m := range a.Spec.Handlers {
		wantServices[m.Service] = true
	}
	for _, s := range registry.Services() {
		if !wantServices[s.Name()] {
			continue
		}
		s.Register(server)
	}
	// Workers run concurrently; the caller cancels ctx to stop them.
	for _, m := range a.Spec.Workers {
		w, ok := registry.lookupWorker(m.Worker)
		if !ok {
			continue
		}
		go func(w Worker) {
			_ = w.Run(ctx)
		}(w)
	}
	return nil
}

func (r *Registry) lookupWorker(name string) (Worker, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	w, ok := r.workers[name]
	return w, ok
}
