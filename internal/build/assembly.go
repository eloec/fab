// BuildAssembly wires the Step/Pipeline + SState pieces from build.go into
// the real `fab build <assembly>` flow from elo_build.md §11:
//
//  1. resolve check               (internal/layer Resolver)
//  2. per-layer content hash      (sstate hit → skip that layer's build)
//  3. schema compile              (injectable SchemaCompiler hook)
//  4. go build of layer packages  (layers/<l>/packages/go, skipped if absent)
//  5. generate assembly artifacts (entrypoint + Dockerfile + routing ConfigMap)
//  6. --push                      (docker buildx, only when docker is on PATH)
//
// Generated outputs are stored under .fab/sstate/<key>/ and restored on hit.
package build

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/service"
)

// Mode selects dev (editable, fast) or prod (release artifacts) per
// elo_build.md §4.
type Mode string

const (
	ModeDev  Mode = "dev"
	ModeProd Mode = "prod"
)

// ParseMode validates a --mode flag value.
func ParseMode(s string) (Mode, error) {
	switch Mode(s) {
	case ModeDev, ModeProd:
		return Mode(s), nil
	case "":
		return ModeDev, nil
	}
	return "", &Error{
		Code:           "INVALID_BUILD_MODE",
		Message:        fmt.Sprintf("unknown build mode %q", s),
		FixDescription: "use --mode dev or --mode prod",
	}
}

// SchemaCompiler is the injectable hook for step 3 (fab schema compile,
// elo_build.md §11). The orchestrator binds it — typically to
// layer.Composer.Compose — so this package never imports the ontology
// pipeline. A nil compiler skips the step with a note.
type SchemaCompiler func(root string) error

// Error is a structured build failure with an agent-actionable fix
// (elo_agentic.md §3). The CLI maps it onto jsonout.Fail.
type Error struct {
	Code           string
	Message        string
	FixCommand     string
	FixDescription string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Options configures BuildAssembly. Exec and LookPath are injectable for
// tests; nil values use os/exec.
type Options struct {
	Root     string
	Mode     Mode
	Push     bool
	Schema   SchemaCompiler
	ImageTag string // tag for --push; default <assembly>:<mode>

	Exec     func(dir, name string, args ...string) error
	LookPath func(file string) (string, error)
}

// StepResult records one pipeline step's outcome.
type StepResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ran | cached | skipped
	Detail string `json:"detail,omitempty"`
}

// Result is BuildAssembly's report.
type Result struct {
	Assembly string       `json:"assembly"`
	Mode     Mode         `json:"mode"`
	CacheKey string       `json:"cache_key"`
	CacheHit bool         `json:"cache_hit"`
	Steps    []StepResult `json:"steps"`
	Outputs  []string     `json:"outputs"` // root-relative generated files
}

// BuildAssembly runs the §11 pipeline for one assembly.
func BuildAssembly(opts Options, assemblyName string) (*Result, error) {
	if opts.Mode == "" {
		opts.Mode = ModeDev
	}
	if opts.Exec == nil {
		opts.Exec = func(dir, name string, args ...string) error {
			cmd := exec.Command(name, args...)
			cmd.Dir = dir
			cmd.Stdout = os.Stderr
			cmd.Stderr = os.Stderr
			return cmd.Run()
		}
	}
	if opts.LookPath == nil {
		opts.LookPath = exec.LookPath
	}
	res := &Result{Assembly: assemblyName, Mode: opts.Mode}

	// Step 1 — resolve check: the layer graph must be loadable and acyclic.
	plan, err := layer.Resolver{Root: opts.Root}.Resolve()
	if err != nil {
		return nil, &Error{
			Code:           "RESOLVE_FAILED",
			Message:        err.Error(),
			FixCommand:     "fab resolve",
			FixDescription: "fix the layer graph reported by fab resolve, then rebuild",
		}
	}
	res.Steps = append(res.Steps, StepResult{Name: "resolve", Status: "ran"})

	// Load + validate the assembly manifest.
	asmPath := filepath.Join(opts.Root, "assemblies", assemblyName+".yaml")
	a, err := service.LoadAssembly(asmPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &Error{
				Code:           "UNKNOWN_ASSEMBLY",
				Message:        fmt.Sprintf("no assembly manifest at assemblies/%s.yaml", assemblyName),
				FixDescription: "create assemblies/" + assemblyName + ".yaml (kind: Assembly) or check the name",
			}
		}
		return nil, err
	}
	imports, err := serviceImports(a, plan)
	if err != nil {
		return nil, err
	}

	// Assembly-level sstate key: the manifest plus every referenced layer's
	// content. Mode participates so dev and prod artifacts never collide.
	layers := referencedLayers(a)
	inputs := []string{asmPath}
	for _, name := range layers {
		inputs = append(inputs, layerInputs(opts.Root, name)...)
	}
	key := Key(assemblyName, string(opts.Mode), inputs)
	res.CacheKey = key
	sstate := SState{Root: opts.Root}
	gen := service.EntrypointGenerator{Root: opts.Root}
	res.Outputs = gen.Outputs(a)

	if sstate.Hit(key) {
		// Cache hit: restore the generated outputs and skip steps 2–5.
		cached, err := sstate.Restore(key)
		if err != nil {
			return nil, err
		}
		for rel, body := range cached {
			dest := filepath.Join(opts.Root, rel)
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(dest, body, 0o644); err != nil {
				return nil, err
			}
		}
		res.CacheHit = true
		res.Steps = append(res.Steps,
			StepResult{Name: "layers", Status: "cached"},
			StepResult{Name: "schema-compile", Status: "cached"},
			StepResult{Name: "generate", Status: "cached", Detail: fmt.Sprintf("restored %d files from sstate", len(cached))},
		)
	} else {
		// Step 2 + 4 — per-layer content hash gates the per-layer go build.
		for _, name := range layers {
			step, err := buildLayer(opts, sstate, plan, name)
			if err != nil {
				return nil, err
			}
			res.Steps = append(res.Steps, step)
		}

		// Step 3 — schema compile via the injected hook.
		if opts.Schema != nil {
			if err := opts.Schema(opts.Root); err != nil {
				return nil, &Error{
					Code:           "SCHEMA_COMPILE_FAILED",
					Message:        err.Error(),
					FixCommand:     "fab schema validate",
					FixDescription: "fix the schema errors reported by fab schema validate, then rebuild",
				}
			}
			res.Steps = append(res.Steps, StepResult{Name: "schema-compile", Status: "ran"})
		} else {
			res.Steps = append(res.Steps, StepResult{Name: "schema-compile", Status: "skipped", Detail: "no schema compiler bound"})
		}

		// Step 5 — generate entrypoint + Dockerfile + routing ConfigMap.
		if err := gen.Generate(a, imports); err != nil {
			return nil, err
		}
		res.Steps = append(res.Steps, StepResult{Name: "generate", Status: "ran"})

		// Store the generated outputs so the next identical build restores
		// them instead of regenerating.
		store := map[string][]byte{}
		for _, rel := range res.Outputs {
			body, err := os.ReadFile(filepath.Join(opts.Root, rel))
			if err != nil {
				return nil, err
			}
			store[rel] = body
		}
		if err := sstate.Store(key, store); err != nil {
			return nil, err
		}
	}

	// Step 6 — optional --push via docker buildx.
	if opts.Push {
		if _, err := opts.LookPath("docker"); err != nil {
			return nil, &Error{
				Code:           "DOCKER_NOT_FOUND",
				Message:        "docker is not on PATH; --push needs docker buildx",
				FixDescription: "install docker (or run fab build without --push and push from CI)",
			}
		}
		tag := opts.ImageTag
		if tag == "" {
			tag = assemblyName + ":" + string(opts.Mode)
		}
		dockerfile := filepath.Join("gen", "assemblies", service.AssemblyDir(assemblyName), "Dockerfile")
		if err := opts.Exec(opts.Root, "docker", "buildx", "build", "--push", "-f", dockerfile, "-t", tag, "."); err != nil {
			return nil, &Error{
				Code:           "IMAGE_PUSH_FAILED",
				Message:        err.Error(),
				FixDescription: "check docker buildx output and registry credentials",
			}
		}
		res.Steps = append(res.Steps, StepResult{Name: "push", Status: "ran", Detail: tag})
	} else {
		res.Steps = append(res.Steps, StepResult{Name: "push", Status: "skipped", Detail: "--push not set"})
	}
	return res, nil
}

// buildLayer runs the per-layer portion of the pipeline: sstate check, then
// `go build ./...` for each Go module under layers/<name>/packages/go.
func buildLayer(opts Options, sstate SState, plan *layer.Plan, name string) (StepResult, error) {
	step := StepResult{Name: "layer:" + name}
	version := ""
	if m := plan.ByName[name]; m != nil {
		version = m.Metadata.Version
	}
	key := Key(name, version, layerInputs(opts.Root, name))
	if sstate.Hit(key) {
		step.Status = "cached"
		return step, nil
	}
	goDir := filepath.Join(opts.Root, "layers", name, "packages", "go")
	modDirs := goModuleDirs(goDir)
	switch {
	case len(modDirs) == 0:
		step.Status = "skipped"
		step.Detail = "no packages/go"
	default:
		if _, err := opts.LookPath("go"); err != nil {
			step.Status = "skipped"
			step.Detail = "go toolchain not on PATH"
		} else {
			for _, dir := range modDirs {
				if err := opts.Exec(dir, "go", "build", "./..."); err != nil {
					return step, &Error{
						Code:           "LAYER_BUILD_FAILED",
						Message:        fmt.Sprintf("go build failed in %s: %v", dir, err),
						FixDescription: "fix the Go compile errors in layer " + name,
					}
				}
			}
			step.Status = "ran"
			step.Detail = fmt.Sprintf("built %d Go module(s)", len(modDirs))
		}
	}
	marker := fmt.Sprintf("layer %s built (status=%s)\n", name, step.Status)
	if err := sstate.Store(key, map[string][]byte{".fab-layer-built": []byte(marker)}); err != nil {
		return step, err
	}
	return step, nil
}

// serviceImports validates every assembly member against the resolved layer
// plan and collects the Go import paths for the generated entrypoint. A
// missing layer is the build-time MISSING_LAYER_DEPENDENCY gate from
// elo_apps.md §6 applied to assemblies.
func serviceImports(a *service.Assembly, plan *layer.Plan) ([]service.ServiceImport, error) {
	var imports []service.ServiceImport
	members := append(append(append([]service.AssemblyMember(nil), a.Spec.Services...), a.Spec.Handlers...), a.Spec.Workers...)
	members = append(members, a.Spec.Functions...)
	for _, m := range members {
		lm, ok := plan.ByName[m.Layer]
		if !ok {
			return nil, &Error{
				Code:           "MISSING_LAYER_DEPENDENCY",
				Message:        fmt.Sprintf("assembly %s references layer %s which is not active", a.Metadata.Name, m.Layer),
				FixCommand:     "fab layer add " + m.Layer,
				FixDescription: "activate the layer in foundry.yaml, then fab sync",
			}
		}
		if m.Service == "" {
			continue // workers/functions contribute no service import
		}
		found := false
		for _, ps := range lm.Spec.Provides.Services {
			if ps.Name != m.Service {
				continue
			}
			found = true
			// In a Go-first foundry, impl is the Go import path of the
			// package whose init() self-registers the service. Python-style
			// "module:Class" impls are not importable here — skip them.
			if ps.Impl != "" && !strings.Contains(ps.Impl, ":") {
				imports = append(imports, service.ServiceImport{Layer: m.Layer, Name: m.Service, Import: ps.Impl})
			}
			break
		}
		if !found {
			return nil, &Error{
				Code:           "UNKNOWN_SERVICE",
				Message:        fmt.Sprintf("layer %s does not provide service %s (assembly %s)", m.Layer, m.Service, a.Metadata.Name),
				FixDescription: "declare the service under provides.services in layers/" + m.Layer + "/layer.yaml",
			}
		}
	}
	return imports, nil
}

// referencedLayers returns the unique, sorted layer names an assembly pulls in.
func referencedLayers(a *service.Assembly) []string {
	seen := map[string]bool{}
	for _, group := range [][]service.AssemblyMember{a.Spec.Services, a.Spec.Handlers, a.Spec.Workers, a.Spec.Functions} {
		for _, m := range group {
			if m.Layer != "" {
				seen[m.Layer] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// layerInputs lists the files participating in a layer's content hash:
// layer.yaml plus everything under schema/, idl/, and packages/go/.
func layerInputs(root, name string) []string {
	base := filepath.Join(root, "layers", name)
	inputs := []string{filepath.Join(base, layer.ManifestFile)}
	for _, sub := range []string{"schema", "idl", filepath.Join("packages", "go")} {
		dir := filepath.Join(base, sub)
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil //nolint:nilerr — absent dirs simply contribute nothing
			}
			inputs = append(inputs, p)
			return nil
		})
	}
	return inputs
}

// goModuleDirs finds every directory containing a go.mod under dir
// (elo_build.md §6 — each Go service is a proper module).
func goModuleDirs(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && d.Name() == "go.mod" {
			out = append(out, filepath.Dir(p))
		}
		return nil
	})
	sort.Strings(out)
	return out
}
