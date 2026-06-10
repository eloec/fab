package ontology

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// LoadDir parses every YAML file under root recursively and returns a Layer
// (the union of contributions from one schema directory).
//
// The kind is read from the document's `kind` field; the path is recorded for
// error messages and `fab doctor`. Loose files without a `kind` field are
// reported as errors via the returned slice.
func LoadDir(root string) (*Layer, error) {
	l := &Layer{Path: root}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !isYAML(p) {
			return nil
		}
		return l.loadFile(p)
	})
	if err != nil {
		return nil, err
	}
	return l, nil
}

// Layer aggregates all schema documents contributed by one schema directory.
//
// In FAB this is the per-layer schema/ directory; the merger combines layers
// in topological order (elo_layers.md §7). At this stage we keep a flat list
// per kind — the merger lives in internal/layer.
type Layer struct {
	Path           string
	ObjectTypes    []ObjectType
	LinkTypes      []LinkType
	Interfaces     []Interface
	Aspects        []Aspect
	ActionTypes    []ActionType
	AccessPolicies []AccessPolicy
	Functions      []Function
	Pipelines      []Pipeline
	Hooks          []Hook
	Queries        []Query
	Retrievers     []Retriever
}

func (l *Layer) loadFile(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	// Two-pass: peek the kind, then re-decode into the right struct.
	var head Header
	if err := yaml.Unmarshal(b, &head); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if head.APIVersion == "" || head.Kind == "" {
		return fmt.Errorf("%s: missing apiVersion or kind", path)
	}
	if head.APIVersion != "fab/v1" {
		return fmt.Errorf("%s: unsupported apiVersion %q", path, head.APIVersion)
	}
	switch head.Kind {
	case KindObjectType:
		var v ObjectType
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.ObjectTypes = append(l.ObjectTypes, v)
	case KindLinkType:
		var v LinkType
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.LinkTypes = append(l.LinkTypes, v)
	case KindInterface:
		var v Interface
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.Interfaces = append(l.Interfaces, v)
	case KindAspect:
		var v Aspect
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.Aspects = append(l.Aspects, v)
	case KindActionType:
		var v ActionType
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.ActionTypes = append(l.ActionTypes, v)
	case KindAccessPolicy:
		var v AccessPolicy
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.AccessPolicies = append(l.AccessPolicies, v)
	case KindFunction:
		var v Function
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.Functions = append(l.Functions, v)
	case KindPipeline:
		var v Pipeline
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.Pipelines = append(l.Pipelines, v)
	case KindHook:
		var v Hook
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.Hooks = append(l.Hooks, v)
	case KindQuery:
		var v Query
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.Queries = append(l.Queries, v)
	case KindRetriever:
		var v Retriever
		if err := yaml.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		l.Retrievers = append(l.Retrievers, v)
	default:
		return fmt.Errorf("%s: unknown kind %q", path, head.Kind)
	}
	return nil
}

func isYAML(p string) bool {
	switch filepath.Ext(p) {
	case ".yaml", ".yml":
		return true
	}
	return false
}

// ErrEmptyLayer is returned by Validate when a Layer contains no contributions.
var ErrEmptyLayer = errors.New("layer contributes no schema entities")
