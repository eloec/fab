package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/pkg/adapter"
	"github.com/spf13/cobra"
)

// newAdapterCmd groups commands that introspect and modify foundry.yaml's
// adapter selection (elo_adapters.md §7, elo_layers.md §9):
//
//	fab adapter list       — facade → active adapter (+ per-env overrides)
//	fab adapter set        — rewrite adapters.<facade> in foundry.yaml
//	fab adapter available  — registry contents grouped by facade
func newAdapterCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "adapter",
		Short: "List, set, and inspect adapter selections.",
	}
	cmd.AddCommand(newAdapterListCmd(), newAdapterSetCmd(), newAdapterAvailableCmd())
	return cmd
}

// adapterListEntry is one row in `fab adapter list --json`.
type adapterListEntry struct {
	Facade       string            `json:"facade"`
	Active       string            `json:"active"`
	Environments map[string]string `json:"environments,omitempty"` // env → override
}

func newAdapterListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "Show the adapters selected in foundry.yaml, with per-environment overrides.",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			// The raw parse carries what the typed manifest cannot: config
			// blocks and environments.<env>.adapters overrides.
			file, err := adapter.LoadAdaptersFile(filepath.Join(root, foundry.ManifestFile))
			if err != nil {
				return err
			}
			entries := adapterListEntries(file)
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(entries))
			}
			for _, e := range entries {
				line := fmt.Sprintf("%-15s %s", e.Facade, e.Active)
				if len(e.Environments) > 0 {
					var envs []string
					for env, name := range e.Environments {
						envs = append(envs, env+"="+name)
					}
					sort.Strings(envs)
					line += "  (" + strings.Join(envs, ", ") + ")"
				}
				logx.Info("%s", line)
			}
			return nil
		},
	}
}

func adapterListEntries(file *adapter.AdaptersFile) []adapterListEntry {
	byFacade := map[string]*adapterListEntry{}
	for facade, name := range file.Names {
		byFacade[facade] = &adapterListEntry{Facade: facade, Active: name}
	}
	for env, overrides := range file.EnvNames {
		for facade, name := range overrides {
			e, ok := byFacade[facade]
			if !ok {
				e = &adapterListEntry{Facade: facade}
				byFacade[facade] = e
			}
			if e.Environments == nil {
				e.Environments = map[string]string{}
			}
			e.Environments[env] = name
		}
	}
	keys := make([]string, 0, len(byFacade))
	for k := range byFacade {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]adapterListEntry, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byFacade[k])
	}
	return out
}

func newAdapterSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <facade> <implementation>",
		Short: "Select an adapter implementation in foundry.yaml.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			facade, impl := args[0], args[1]
			reg := adapter.Default()

			// Validate against the registry before touching the file (A10:
			// fail at selection time, not first call).
			names := reg.Names(adapter.Facade(facade))
			if len(names) == 0 {
				return failOrJSON(cmd, "UNKNOWN_FACADE",
					fmt.Sprintf("no adapters registered for facade %q (known: %v)", facade, reg.Facades()),
					&jsonout.Fix{Description: "use one of the facades shown by `fab adapter available`"})
			}
			if !containsName(names, impl) {
				return failOrJSON(cmd, "UNKNOWN_ADAPTER",
					fmt.Sprintf("no %s adapter named %q (registered: %v)", facade, impl, names),
					&jsonout.Fix{
						Command:     fmt.Sprintf("fab new adapter <layer> %s --facade %s", impl, facade),
						Description: "scaffold the adapter, or pick a registered name from `fab adapter available`",
					})
			}

			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			path := filepath.Join(root, foundry.ManifestFile)
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			updated, err := setAdapterInYAML(raw, facade, impl)
			if err != nil {
				return err
			}
			if err := os.WriteFile(path, updated, 0o644); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]string{
					"facade": facade, "adapter": impl,
				}))
			}
			logx.Info("Set adapters.%s = %s", facade, impl)
			return nil
		},
	}
}

// setAdapterInYAML rewrites spec.adapters.<facade> in the foundry.yaml bytes
// using yaml.Node surgery — comments and unrelated formatting survive, which
// a struct round-trip would destroy (yaml.v3 preserves comments only through
// Nodes).
func setAdapterInYAML(raw []byte, facade, impl string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse foundry.yaml: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, fmt.Errorf("foundry.yaml: empty document")
	}
	rootMap := doc.Content[0]
	if rootMap.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("foundry.yaml: top level is not a mapping")
	}
	spec := findOrCreateMapEntry(rootMap, "spec")
	adapters := findOrCreateMapEntry(spec, "adapters")
	setMapScalar(adapters, facade, impl)

	var out strings.Builder
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return []byte(out.String()), nil
}

// findOrCreateMapEntry returns the mapping node stored under key in m,
// creating an empty one when absent.
func findOrCreateMapEntry(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			v := m.Content[i+1]
			if v.Kind == yaml.MappingNode {
				return v
			}
			// Replace null/scalar with a mapping in place.
			*v = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			return v
		}
	}
	k := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	v := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	m.Content = append(m.Content, k, v)
	return v
}

// setMapScalar sets m[key] = value (string scalar), updating in place when
// the key exists so comments on the key line survive.
func setMapScalar(m *yaml.Node, key, value string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1].Kind = yaml.ScalarNode
			m.Content[i+1].Tag = "!!str"
			m.Content[i+1].Value = value
			m.Content[i+1].Content = nil
			return
		}
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value},
	)
}

func newAdapterAvailableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "available",
		Short: "List adapters registered with the running CLI, grouped by facade.",
		RunE: func(cmd *cobra.Command, args []string) error {
			infos := adapter.Default().Infos()
			if globalJSON {
				grouped := map[string][]adapter.Info{}
				for _, i := range infos {
					grouped[string(i.Facade)] = append(grouped[string(i.Facade)], i)
				}
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(grouped))
			}
			var lastFacade adapter.Facade
			for _, i := range infos {
				if i.Facade != lastFacade {
					logx.Info("%s:", i.Facade)
					lastFacade = i.Facade
				}
				marker := ""
				if !i.Installed {
					marker = "  (not installed — " + i.Hint + ")"
				}
				logx.Info("  %s%s", i.Name, marker)
			}
			return nil
		},
	}
}

// failOrJSON reports a structured failure: a jsonout envelope under --json,
// a plain error otherwise. The error message carries the fix description so
// the human path is actionable too (elo_agentic.md §3).
func failOrJSON(cmd *cobra.Command, code, message string, fix *jsonout.Fix) error {
	if globalJSON {
		return jsonout.Write(cmd.OutOrStdout(), jsonout.Fail(code, message, fix))
	}
	if fix != nil && fix.Command != "" {
		return fmt.Errorf("%s\n  fix: %s", message, fix.Command)
	}
	if fix != nil && fix.Description != "" {
		return fmt.Errorf("%s\n  fix: %s", message, fix.Description)
	}
	return fmt.Errorf("%s", message)
}

func containsName(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}
