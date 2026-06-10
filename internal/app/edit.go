package app

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// AddResource appends one resource block to the app.yaml at path, backing
// `fab app add-resource` (elo_apps.md §8). The edit works on the yaml.v3 node
// tree, not a re-marshalled struct, so existing field order and comments are
// preserved as far as yaml.v3 allows.
//
// The resource type must be one of KnownResourceTypes. The required-layer
// gate (§6) is the caller's job — it needs the active layer set from
// foundry.yaml.
func AddResource(path, resourceName, resourceType string) error {
	if resourceName == "" {
		return fmt.Errorf("resource name is required")
	}
	if _, ok := KnownResourceTypes[resourceType]; !ok {
		return fmt.Errorf("unknown resource type %q (known: queue, cache, storage, database, secrets, compute, registry, cdn)", resourceType)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("%s: expected a YAML mapping document", path)
	}
	root := doc.Content[0]
	spec := findOrCreateMapEntry(root, "spec")
	resources := findOrCreateMapEntry(spec, "resources")
	for i := 0; i+1 < len(resources.Content); i += 2 {
		if resources.Content[i].Value == resourceName {
			return fmt.Errorf("resource %q already declared in %s", resourceName, path)
		}
	}
	key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: resourceName}
	val := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "type"},
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: resourceType},
	}}
	resources.Content = append(resources.Content, key, val)

	out, err := yaml.Marshal(&doc)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", path, err)
	}
	return os.WriteFile(path, out, 0o644)
}

// findOrCreateMapEntry returns the mapping value node for key inside the
// mapping node m, appending an empty mapping when the key is absent.
func findOrCreateMapEntry(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			v := m.Content[i+1]
			if v.Kind == 0 || (v.Kind == yaml.ScalarNode && v.Tag == "!!null") {
				// `resources:` with no body parses as a null scalar — promote it.
				*v = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			}
			return v
		}
	}
	k := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	v := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	m.Content = append(m.Content, k, v)
	return v
}
