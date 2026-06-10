package agentic

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/fab-oss/foundry/internal/build"
	"github.com/fab-oss/foundry/internal/jsonout"
)

// This file completes the MCP query surface from elo_agentic.md §2:
//
//	mcp: assemblies.topology()  → which services are in which assembly
//	mcp: assemblies.contains(X) → which assembly(s) run X
//	mcp: build.status()         → what needs rebuilding and why
//	mcp: build.errors()         → structured current build errors
//
// Assembly YAML is parsed with a package-local shape rather than
// internal/service — the agentic surface reads declarations directly and
// must not couple to the runtime package.

// AssemblyView is one assembly in the topology response.
type AssemblyView struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Services  []string `json:"services,omitempty"`
	Workers   []string `json:"workers,omitempty"`
	Functions []string `json:"functions,omitempty"`
}

// asmDoc is the minimal local parse of assemblies/<name>.yaml.
type asmDoc struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		Type      string      `yaml:"type"`
		Services  []asmMember `yaml:"services"`
		Handlers  []asmMember `yaml:"handlers"`
		Workers   []asmMember `yaml:"workers"`
		Functions []asmMember `yaml:"functions"`
	} `yaml:"spec"`
}

// asmMember is one service/worker/function reference inside an assembly.
type asmMember struct {
	Layer    string `yaml:"layer"`
	Service  string `yaml:"service"`
	Worker   string `yaml:"worker"`
	Function string `yaml:"function"`
}

// AssembliesTopology answers `mcp: assemblies.topology()` — every assembly
// under <Root>/assemblies/ with the services, workers, and functions it runs.
func (s *Server) AssembliesTopology() ([]AssemblyView, error) {
	docs, err := s.loadAssemblies()
	if err != nil {
		return nil, err
	}
	out := make([]AssemblyView, 0, len(docs))
	for _, d := range docs {
		v := AssemblyView{Name: d.Metadata.Name, Type: d.Spec.Type}
		for _, m := range d.Spec.Services {
			v.Services = append(v.Services, m.Service)
		}
		for _, m := range d.Spec.Handlers {
			v.Services = append(v.Services, m.Service)
		}
		for _, m := range d.Spec.Workers {
			v.Workers = append(v.Workers, m.Worker)
		}
		for _, m := range d.Spec.Functions {
			v.Functions = append(v.Functions, m.Function)
		}
		sort.Strings(v.Services)
		sort.Strings(v.Workers)
		sort.Strings(v.Functions)
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// AssembliesContains answers `mcp: assemblies.contains("AISService")` —
// every assembly that runs the named service, worker, or function.
func (s *Server) AssembliesContains(name string) ([]string, error) {
	topo, err := s.AssembliesTopology()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, a := range topo {
		if containsString(a.Services, name) || containsString(a.Workers, name) || containsString(a.Functions, name) {
			out = append(out, a.Name)
		}
	}
	return out, nil
}

func (s *Server) loadAssemblies() ([]asmDoc, error) {
	matches, err := filepath.Glob(filepath.Join(s.Root, "assemblies", "*.yaml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	var out []asmDoc
	for _, p := range matches {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var d asmDoc
		if err := yaml.Unmarshal(b, &d); err != nil {
			return nil, fmt.Errorf("parse %s: %w", p, err)
		}
		if d.Kind != "Assembly" {
			continue // tolerate stray YAML in the directory
		}
		out = append(out, d)
	}
	return out, nil
}

func containsString(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}

// LayerBuildStatus is one row in the build.status() response.
type LayerBuildStatus struct {
	Layer  string `json:"layer"`
	Stale  bool   `json:"stale"`
	Reason string `json:"reason"` // needs-build | cached
}

// BuildStatus answers `mcp: build.status()` — for every active layer,
// whether its content hash has a matching sstate entry (elo_layers.md §13).
// When .fab/sstate does not exist yet, every layer reports stale with reason
// "needs-build".
func (s *Server) BuildStatus() []LayerBuildStatus {
	if s.Plan == nil {
		return nil
	}
	sstate := build.SState{Root: s.Root}
	_, sstateErr := os.Stat(filepath.Join(s.Root, ".fab", "sstate"))
	noCache := sstateErr != nil

	out := make([]LayerBuildStatus, 0, len(s.Plan.Order))
	for _, m := range s.Plan.Order {
		st := LayerBuildStatus{Layer: m.Metadata.Name, Stale: true, Reason: "needs-build"}
		if !noCache {
			inputs := layerInputs(filepath.Join(s.Root, "layers", m.Metadata.Name))
			key := build.Key(m.Metadata.Name, m.Metadata.Version, inputs)
			if sstate.Hit(key) {
				st.Stale = false
				st.Reason = "cached"
			}
		}
		out = append(out, st)
	}
	return out
}

// layerInputs collects every file under dir (following the layer symlink the
// same way internal/layer.Composer does).
func layerInputs(dir string) []string {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	var inputs []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil //nolint:nilerr — missing layer dirs report as stale upstream
		}
		inputs = append(inputs, p)
		return nil
	})
	sort.Strings(inputs)
	return inputs
}

// buildErrorsFile is where `fab build --json` persists its last error set so
// agents can query it without re-running the build.
const buildErrorsFile = "last-build-errors.json"

// BuildErrors answers `mcp: build.errors()` — the structured errors from the
// last build, read from .fab/last-build-errors.json. Absent file → no errors.
// Both a bare error array and a full jsonout envelope are accepted.
func (s *Server) BuildErrors() ([]jsonout.Error, error) {
	b, err := os.ReadFile(filepath.Join(s.Root, ".fab", buildErrorsFile))
	if os.IsNotExist(err) {
		return []jsonout.Error{}, nil
	}
	if err != nil {
		return nil, err
	}
	var errs []jsonout.Error
	if jsonErr := json.Unmarshal(b, &errs); jsonErr == nil {
		return errs, nil
	}
	var envelope jsonout.Response
	if jsonErr := json.Unmarshal(b, &envelope); jsonErr != nil {
		return nil, fmt.Errorf("parse .fab/%s: %w", buildErrorsFile, jsonErr)
	}
	if envelope.Errors == nil {
		return []jsonout.Error{}, nil
	}
	return envelope.Errors, nil
}

// RetrieverView is the agent-readable summary of one declared retriever
// (elo_oag.md §14 — `mcp: oag.retrievers()`): what it returns, which
// properties are embedded, and the legs it retrieves with. Navigation from
// declarations — no source reading (FC4).
type RetrieverView struct {
	Name        string   `json:"name"`
	Layer       string   `json:"layer,omitempty"`
	Description string   `json:"description,omitempty"`
	Objects     []string `json:"objects,omitempty"`
	Semantic    string   `json:"semantic_property,omitempty"`
	Lexical     string   `json:"lexical_property,omitempty"`
	Fusion      string   `json:"fusion,omitempty"`
	Hydrates    []string `json:"hydrates,omitempty"`
	Returns     []string `json:"returns,omitempty"`
}

// OAGRetrievers lists every declared retriever in the active ontology.
func (s *Server) OAGRetrievers() []RetrieverView {
	if s.Snapshot == nil {
		return nil
	}
	var out []RetrieverView
	for _, r := range s.Snapshot.Retrievers {
		v := RetrieverView{
			Name: r.Metadata.Name, Layer: r.Metadata.Layer,
			Description: r.Spec.Description, Fusion: r.Spec.Retrieve.Fusion,
		}
		for _, o := range r.Spec.Objects {
			v.Objects = append(v.Objects, o.ObjectType)
		}
		if sem := r.Spec.Retrieve.Semantic; sem != nil {
			v.Semantic = sem.Property
		}
		if lex := r.Spec.Retrieve.Lexical; lex != nil {
			v.Lexical = lex.Property
		}
		if h := r.Spec.Hydrate; h != nil {
			v.Hydrates = h.Traverse
		}
		if ret := r.Spec.Returns; ret != nil {
			v.Returns = ret.Properties
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
