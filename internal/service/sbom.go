package service

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/fab-oss/foundry/internal/foundry"
)

// SBOM is the System Bill of Materials produced by `fab release`
// (elo_services.md §11). It is the "Yocto image manifest" — the auditable
// record of exactly what is deployed at one release.
//
// Ops, security, and compliance teams consume the SBOM. It is generated
// automatically, never hand-authored.
type SBOM struct {
	APIVersion string         `yaml:"apiVersion" json:"apiVersion"`
	Kind       string         `yaml:"kind" json:"kind"`
	Metadata   SBOMMeta       `yaml:"metadata" json:"metadata"`
	Layers     []SBOMLayer    `yaml:"layers" json:"layers"`
	Assemblies []SBOMAssembly `yaml:"assemblies" json:"assemblies"`
	Ontology   *SBOMOntology  `yaml:"ontology,omitempty" json:"ontology,omitempty"`
}

// SBOMMeta carries the version + git ref + signing timestamp.
type SBOMMeta struct {
	Version  string    `yaml:"version" json:"version"`
	GitRef   string    `yaml:"git_ref,omitempty" json:"git_ref,omitempty"`
	SignedAt time.Time `yaml:"signed_at" json:"signed_at"`
}

// SBOMLayer pins one layer at its content digest.
type SBOMLayer struct {
	Name    string `yaml:"name" json:"name"`
	Version string `yaml:"version" json:"version"`
	Digest  string `yaml:"digest" json:"digest"`
}

// SBOMAssembly pins one assembly's image and lists which (layer, service)
// pairs it contains.
type SBOMAssembly struct {
	Name        string               `yaml:"name" json:"name"`
	Image       string               `yaml:"image" json:"image"`
	ImageDigest string               `yaml:"image_digest,omitempty" json:"image_digest,omitempty"`
	Contains    []SBOMAssemblyMember `yaml:"contains" json:"contains"`
}

// SBOMAssemblyMember is one (layer, service) pair packaged into the assembly image.
type SBOMAssemblyMember struct {
	Layer   string `yaml:"layer" json:"layer"`
	Service string `yaml:"service,omitempty" json:"service,omitempty"`
	Worker  string `yaml:"worker,omitempty" json:"worker,omitempty"`
}

// SBOMOntology pins the ontology snapshot the release runs against.
type SBOMOntology struct {
	Name    string `yaml:"name" json:"name"`
	Version string `yaml:"version" json:"version"`
	Digest  string `yaml:"digest" json:"digest"`
}

// BuildSBOM assembles an SBOM from the inputs collected by the build pipeline.
//
// The input is intentionally a flat struct so the caller (elo_build.md's
// orchestrator) can populate it in one place — and so this function is pure:
// no I/O, no time.Now() ambiguity. SignedAt is provided by the caller, not
// captured from time.Now() — keeps the function deterministic for tests.
type BuildSBOMInput struct {
	Version    string
	GitRef     string
	SignedAt   time.Time
	Layers     []SBOMLayer
	Assemblies []SBOMAssembly
	Ontology   *SBOMOntology
}

// Build returns an SBOM with normalised, sorted contents so its digest is
// deterministic across runs.
func Build(in BuildSBOMInput) SBOM {
	layers := append([]SBOMLayer(nil), in.Layers...)
	sort.Slice(layers, func(i, j int) bool { return layers[i].Name < layers[j].Name })
	assemblies := append([]SBOMAssembly(nil), in.Assemblies...)
	sort.Slice(assemblies, func(i, j int) bool { return assemblies[i].Name < assemblies[j].Name })
	for i := range assemblies {
		sort.Slice(assemblies[i].Contains, func(p, q int) bool {
			return assemblies[i].Contains[p].Layer+assemblies[i].Contains[p].Service <
				assemblies[i].Contains[q].Layer+assemblies[i].Contains[q].Service
		})
	}
	return SBOM{
		APIVersion: "fab/v1",
		Kind:       "SBOM",
		Metadata: SBOMMeta{
			Version:  in.Version,
			GitRef:   in.GitRef,
			SignedAt: in.SignedAt,
		},
		Layers:     layers,
		Assemblies: assemblies,
		Ontology:   in.Ontology,
	}
}

// GenerateInput collects everything `fab release` knows when it emits the
// SBOM (elo_services.md §11): the foundry manifest (registry adapter + name),
// the lock (layer versions + digests), the assembly set, and the ontology
// snapshot meta. Clock supplies signed_at — injectable so tests (and
// reproducible builds) can pin it; nil means time.Now.
type GenerateInput struct {
	Version    string
	GitRef     string
	Foundry    *foundry.Manifest
	Lock       *foundry.Lock
	Assemblies []*Assembly
	Ontology   *SBOMOntology
	Clock      func() time.Time
}

// Generate builds the release SBOM and writes it to
// <root>/dist/sbom-v<version>.yaml, exactly shaped like the elo_services.md
// §11 example. Ordering is deterministic (Build sorts every list), so two
// runs with the same inputs and Clock produce byte-identical files.
func Generate(root string, in GenerateInput) (string, SBOM, error) {
	clock := in.Clock
	if clock == nil {
		clock = time.Now
	}
	sbom := Build(BuildSBOMInput{
		Version:    in.Version,
		GitRef:     in.GitRef,
		SignedAt:   clock().UTC(),
		Layers:     lockLayers(in.Foundry, in.Lock),
		Assemblies: sbomAssemblies(in),
		Ontology:   in.Ontology,
	})
	b, err := yaml.Marshal(sbom)
	if err != nil {
		return "", sbom, fmt.Errorf("marshal sbom: %w", err)
	}
	body := append([]byte("# GENERATED by fab release — never hand-edit (elo_services.md §11).\n"), b...)
	dir := filepath.Join(root, "dist")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", sbom, err
	}
	path := filepath.Join(dir, "sbom-v"+in.Version+".yaml")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		return "", sbom, err
	}
	return path, sbom, nil
}

// lockLayers pins every layer with version + digest. foundry.lock is the
// preferred source (it carries exact pins); without one we fall back to the
// foundry.yaml selections so the SBOM still lists the active set.
func lockLayers(m *foundry.Manifest, lock *foundry.Lock) []SBOMLayer {
	var out []SBOMLayer
	if lock != nil {
		if lock.Bundle != nil {
			for _, l := range lock.Bundle.Layers {
				out = append(out, SBOMLayer{Name: l.Name, Version: l.Version, Digest: l.Digest})
			}
		}
		for _, e := range lock.External {
			out = append(out, SBOMLayer{Name: e.Name, Version: e.GitRef, Digest: e.Digest})
		}
		for _, l := range lock.Local {
			out = append(out, SBOMLayer{Name: l.Name, Version: "local", Digest: l.Digest})
		}
		if len(out) > 0 {
			return out
		}
	}
	if m != nil {
		for _, l := range m.Spec.Layers {
			out = append(out, SBOMLayer{Name: l.Name, Version: l.Version})
		}
	}
	return out
}

// sbomAssemblies maps each assembly to its image tag and contents. The image
// follows <registry>/<foundry>/<assembly>:<version>, where the registry host
// comes from the foundry.yaml registry adapter selection.
func sbomAssemblies(in GenerateInput) []SBOMAssembly {
	registry := "registry.local"
	company := "foundry"
	if in.Foundry != nil {
		if r := in.Foundry.Spec.Adapters["registry"]; r != "" {
			registry = r
		}
		if in.Foundry.Metadata.Name != "" {
			company = in.Foundry.Metadata.Name
		}
	}
	var out []SBOMAssembly
	for _, a := range in.Assemblies {
		entry := SBOMAssembly{
			Name:  a.Metadata.Name,
			Image: fmt.Sprintf("%s/%s/%s:%s", registry, company, a.Metadata.Name, in.Version),
		}
		for _, m := range a.Spec.Services {
			entry.Contains = append(entry.Contains, SBOMAssemblyMember{Layer: m.Layer, Service: m.Service})
		}
		for _, m := range a.Spec.Handlers {
			entry.Contains = append(entry.Contains, SBOMAssemblyMember{Layer: m.Layer, Service: m.Service, Worker: m.Worker})
		}
		for _, m := range a.Spec.Workers {
			entry.Contains = append(entry.Contains, SBOMAssemblyMember{Layer: m.Layer, Worker: m.Worker})
		}
		out = append(out, entry)
	}
	return out
}

// Digest returns the sha256 of the SBOM contents (excluding the SignedAt
// timestamp, which would change every signing). Used to detect content drift.
func (s SBOM) Digest() string {
	h := sha256.New()
	h.Write([]byte(s.Metadata.Version + ":" + s.Metadata.GitRef + ":"))
	for _, l := range s.Layers {
		h.Write([]byte(l.Name + ":" + l.Version + ":" + l.Digest + ";"))
	}
	for _, a := range s.Assemblies {
		h.Write([]byte(a.Name + ":" + a.Image + ":" + a.ImageDigest + ";"))
		for _, c := range a.Contains {
			h.Write([]byte(c.Layer + "/" + c.Service + "/" + c.Worker + ";"))
		}
	}
	if s.Ontology != nil {
		h.Write([]byte("ont:" + s.Ontology.Name + ":" + s.Ontology.Version + ":" + s.Ontology.Digest))
	}
	sum := h.Sum(nil)
	return "sha256:" + hex.EncodeToString(sum)
}
