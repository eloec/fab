package cli

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/fab-oss/foundry/internal/app"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

// newAppCmd groups the app inspection/editing commands from elo_apps.md §8:
// `fab app show <name>` and `fab app add-resource <app> <type> <name>`.
func newAppCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "Inspect and edit app manifests.",
	}
	cmd.AddCommand(newAppShowCmd(), newAppAddResourceCmd())
	return cmd
}

// newAppShowCmd prints the app's contract — ontology binding, binds,
// resources with their active adapter from foundry.yaml, and compute —
// mirroring the elo_apps.md §8 example output.
func newAppShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Show an app's ontology binding, resources, and compute.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			fm, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
			if err != nil {
				return err
			}
			am, err := app.LoadFromAppDir(filepath.Join(root, "apps", args[0]))
			if err != nil {
				return err
			}

			type resourceLine struct {
				Name    string `json:"name"`
				Type    string `json:"type"`
				Adapter string `json:"adapter"`
			}
			// EnvContract sorts by resource name — reuse its ordering so the
			// listing is deterministic.
			var resources []resourceLine
			seen := map[string]bool{}
			for _, v := range app.EnvContract(am) {
				if seen[v.Resource] {
					continue
				}
				seen[v.Resource] = true
				resources = append(resources, resourceLine{Name: v.Resource, Type: v.Type, Adapter: adapterFor(fm, v.Type)})
			}
			// Resource types outside the env contract (cdn, registry, compute)
			// still show up — walk the manifest for anything EnvContract skipped.
			var rest []string
			for name := range am.Spec.Resources {
				if !seen[name] {
					rest = append(rest, name)
				}
			}
			sort.Strings(rest)
			for _, name := range rest {
				r := am.Spec.Resources[name]
				resources = append(resources, resourceLine{Name: name, Type: r.Type, Adapter: adapterFor(fm, r.Type)})
			}

			if globalJSON {
				data := map[string]any{
					"name":      am.Metadata.Name,
					"ontology":  am.Spec.Ontology,
					"binds":     am.Spec.Binds,
					"resources": resources,
					"compute":   am.Spec.Compute,
				}
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(data))
			}

			if o := am.Spec.Ontology; o != nil {
				ref := o.Version
				if ref == "" {
					ref = o.Tag
				}
				logx.Info("Ontology:  %s:%s", o.Name, ref)
			}
			if b := am.Spec.Binds; b != nil {
				logx.Info("Reads:     %s", strings.Join(b.Reads, ", "))
				logx.Info("Writes:    %s", strings.Join(b.Writes, ", "))
				logx.Info("Actions:   %s", strings.Join(b.Actions, ", "))
			}
			var lines []string
			for _, r := range resources {
				lines = append(lines, fmt.Sprintf("%s (%s→%s)", r.Name, r.Type, r.Adapter))
			}
			logx.Info("Resources: %s", strings.Join(lines, ", "))
			if c := am.Spec.Compute; c != nil {
				compute := adapterFor(fm, "compute")
				if c.Replicas != nil {
					compute += fmt.Sprintf("  %d-%d replicas", c.Replicas.Min, c.Replicas.Max)
				}
				if cpu := c.Resources["cpu"]; cpu != "" {
					compute += "  cpu:" + cpu
				}
				if mem := c.Resources["memory"]; mem != "" {
					compute += "  mem:" + mem
				}
				logx.Info("Compute:   %s", compute)
			}
			return nil
		},
	}
}

// newAppAddResourceCmd appends a resource block to apps/<app>/app.yaml
// (elo_apps.md §8). The required-layer gate (§6) runs before the edit so a
// resource whose backing layer is missing never lands in the manifest.
func newAppAddResourceCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "add-resource <app> <type> <name>",
		Short: "Add a resource declaration to an app manifest.",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			appName, resType, resName := args[0], args[1], args[2]
			req, ok := app.KnownResourceTypes[resType]
			if !ok {
				return fmt.Errorf("unknown resource type %q (known: queue, cache, storage, database, secrets, compute, registry, cdn)", resType)
			}
			fm, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
			if err != nil {
				return err
			}
			active := map[string]bool{}
			for _, l := range fm.Spec.Layers {
				active[l.Name] = true
			}
			for _, e := range fm.Spec.External {
				active[e.Name] = true
			}
			if !active[req.Layer] {
				if globalJSON {
					_ = jsonout.Write(cmd.OutOrStdout(), jsonout.Fail("MISSING_LAYER_DEPENDENCY",
						fmt.Sprintf("resource type %s requires layer %s which is not active", resType, req.Layer), &jsonout.Fix{
							Command:     "fab layer add " + req.Layer,
							Description: "activate the backing layer, then re-run add-resource",
						}))
				}
				return fmt.Errorf("resource type %s requires layer %s to be active in foundry.yaml (fab layer add %s)", resType, req.Layer, req.Layer)
			}
			path := filepath.Join(root, "apps", appName, app.ManifestFile)
			if err := app.AddResource(path, resName, resType); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"app": appName, "resource": resName, "type": resType,
				}))
			}
			logx.Info("Added %s (%s) to apps/%s/app.yaml. Run `fab build %s` to regenerate.", resName, resType, appName, appName)
			return nil
		},
	}
}

// adapterFor maps a resource type to its active adapter from foundry.yaml.
func adapterFor(fm *foundry.Manifest, resourceType string) string {
	req, ok := app.KnownResourceTypes[resourceType]
	if !ok {
		return "?"
	}
	if a := fm.Spec.Adapters[req.Facade]; a != "" {
		return a
	}
	return "unset"
}
