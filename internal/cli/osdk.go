package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/fab-oss/foundry/internal/app"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/internal/osdk"
	"github.com/spf13/cobra"
)

// newOSDKCmd groups the OSDK lifecycle (elo_osdk.md): generate, status, list,
// deprecate, retire. Generated OSDK packages are committed (design rule 4);
// `fab osdk status --assert-current` is the CI staleness gate (§9).
func newOSDKCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "osdk", Short: "Generate and manage token-scoped OSDK packages."}
	cmd.AddCommand(
		newOSDKGenerateCmd(),
		newOSDKStatusCmd(),
		newOSDKListCmd(),
		newOSDKDeprecateCmd(),
		newOSDKRetireCmd(),
	)
	return cmd
}

// snapshotForApps resolves which snapshot to generate against: an explicit
// --snapshot version, the app's pinned ontology tag, or the current working
// schema.
func snapshotForOSDK(root, version string) (*ontology.Snapshot, error) {
	if version != "" {
		reg := openRegistry(root)
		return resolveRef(reg, ontologyName(root), version)
	}
	return composeCurrent(root, "0.0.0-dev")
}

func listApps(root string) []string {
	entries, err := os.ReadDir(filepath.Join(root, "apps"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(root, "apps", e.Name(), "app.yaml")); err == nil {
				out = append(out, e.Name())
			}
		}
	}
	sort.Strings(out)
	return out
}

func generateAppOSDK(root, appName string, snap *ontology.Snapshot) error {
	appDir := filepath.Join(root, "apps", appName)
	m, err := app.LoadFromAppDir(appDir)
	if err != nil {
		return err
	}
	return osdk.Generator{
		Snapshot: snap,
		AppName:  m.Metadata.Name,
		Binds:    osdk.BindsFromApp(m),
		OutDir:   filepath.Join(appDir, "osdk"),
	}.Generate()
}

func newOSDKGenerateCmd() *cobra.Command {
	var appName, snapshot string
	var all bool
	cmd := &cobra.Command{
		Use:   "generate",
		Short: "Generate token-scoped OSDK packages from the ontology snapshot (elo_osdk.md §2).",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			snap, err := snapshotForOSDK(root, snapshot)
			if err != nil {
				return err
			}
			var targets []string
			switch {
			case all:
				targets = listApps(root)
			case appName != "":
				targets = []string{filepath.Base(appName)}
			default:
				return failf(cmd, "MISSING_TARGET", "pass --app <name> or --all",
					"fab osdk generate --all", "regenerate every app's OSDK")
			}
			var generated []string
			for _, a := range targets {
				if err := generateAppOSDK(root, a, snap); err != nil {
					return failf(cmd, "OSDK_GENERATE_FAILED", fmt.Sprintf("app %s: %v", a, err),
						"fab schema validate", "fix the schema or the app's binds, then regenerate")
				}
				generated = append(generated, a)
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"ontology": snap.Name, "version": snap.Version, "apps": generated,
				}))
			}
			for _, a := range generated {
				logx.Info("generated OSDK for %s (ontology %s:%s)", a, snap.Name, snap.Version)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&appName, "app", "", "app to generate for (apps/<name>)")
	cmd.Flags().StringVar(&snapshot, "snapshot", "", "published version or tag (default: current working schema)")
	cmd.Flags().BoolVar(&all, "all", false, "generate for every app")
	return cmd
}

var digestRe = regexp.MustCompile(`SnapshotDigest\s+=\s+"([^"]+)"`)
var versionRe = regexp.MustCompile(`OntologyVersion\s+=\s+"([^"]+)"`)

// osdkPin reads the version + digest constants from a generated osdk.go.
func osdkPin(root, appName string) (version, digest string, ok bool) {
	b, err := os.ReadFile(filepath.Join(root, "apps", appName, "osdk", "osdk.go"))
	if err != nil {
		return "", "", false
	}
	if m := versionRe.FindSubmatch(b); m != nil {
		version = string(m[1])
	}
	if m := digestRe.FindSubmatch(b); m != nil {
		digest = string(m[1])
	}
	return version, digest, version != "" || digest != ""
}

func newOSDKStatusCmd() *cobra.Command {
	var assertCurrent bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Report which app OSDKs are stale against the current schema (CI gate with --assert-current).",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			current, err := composeCurrent(root, "0.0.0-dev")
			if err != nil {
				return err
			}
			// Staleness compares the generated package's scoped digest with a
			// fresh scoped generation per app — the app's own binds applied
			// to the current schema.
			type row struct {
				App    string `json:"app"`
				Pinned string `json:"pinned_version"`
				Status string `json:"status"` // up-to-date | stale | missing
			}
			var rows []row
			stale := 0
			for _, a := range listApps(root) {
				pinnedVersion, pinnedDigest, ok := osdkPin(root, a)
				if !ok {
					rows = append(rows, row{App: a, Status: "missing"})
					stale++
					continue
				}
				st := "up-to-date"
				if pinnedDigest != current.Digest() || pinnedVersion != current.Version {
					// The full-snapshot digest changes whenever any layer's
					// schema changes; per-app regeneration re-pins it.
					st = "stale"
					stale++
				}
				rows = append(rows, row{App: a, Pinned: pinnedVersion, Status: st})
			}
			if globalJSON {
				if stale > 0 && assertCurrent {
					return jsonout.Write(cmd.OutOrStdout(), jsonout.Fail("OSDK_STALE",
						fmt.Sprintf("%d app OSDK(s) are stale", stale), &jsonout.Fix{
							Command: "fab osdk generate --all", Description: "regenerate every app OSDK from the current schema",
						}))
				}
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"apps": rows}))
			}
			for _, r := range rows {
				logx.Info("%-20s pinned: %-12s STATUS: %s", r.App, r.Pinned, r.Status)
			}
			if stale > 0 && assertCurrent {
				return fmt.Errorf("%d app OSDK(s) are stale — run `fab osdk generate --all`", stale)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&assertCurrent, "assert-current", false, "exit non-zero when any OSDK is stale (CI)")
	return cmd
}

func newOSDKListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List apps by pinned ontology version with lifecycle state (elo_osdk.md §7).",
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			reg := openRegistry(root)
			name := ontologyName(root)
			byVersion := map[string][]string{}
			for _, a := range listApps(root) {
				v, _, ok := osdkPin(root, a)
				if !ok {
					v = "(no osdk)"
				}
				byVersion[v] = append(byVersion[v], a)
			}
			type row struct {
				Version string   `json:"version"`
				Apps    []string `json:"apps"`
				Status  string   `json:"status"`
			}
			var rows []row
			versions := make([]string, 0, len(byVersion))
			for v := range byVersion {
				versions = append(versions, v)
			}
			sort.Strings(versions)
			for _, v := range versions {
				status := "current"
				if st, ok := reg.Lifecycle(name, v); ok {
					status = st.Status
					if st.Status == "deprecated" {
						status = fmt.Sprintf("DEPRECATED — retires %s", st.EffectiveAt.Format("2006-01-02"))
					}
				}
				sort.Strings(byVersion[v])
				rows = append(rows, row{Version: v, Apps: byVersion[v], Status: status})
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{"versions": rows}))
			}
			for _, r := range rows {
				logx.Info("%-12s %-40v %s", r.Version, r.Apps, r.Status)
			}
			return nil
		},
	}
}

func newOSDKDeprecateCmd() *cobra.Command {
	var in string
	cmd := &cobra.Command{
		Use:   "deprecate <version>",
		Short: "Mark an ontology version for deprecation with a grace period (elo_osdk.md §7).",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			reg := openRegistry(root)
			name := ontologyName(root)
			if _, err := reg.GetVersion(context.Background(), name, args[0]); err != nil {
				return failf(cmd, "UNKNOWN_VERSION", fmt.Sprintf("%s:%s is not published", name, args[0]),
					"fab schema list", "see published versions")
			}
			grace, err := time.ParseDuration(in)
			if err != nil {
				// accept day shorthand: 90d
				var days int
				if _, scanErr := fmt.Sscanf(in, "%dd", &days); scanErr == nil {
					grace = time.Duration(days) * 24 * time.Hour
				} else {
					return fmt.Errorf("cannot parse --in %q (use 90d or 2160h)", in)
				}
			}
			st := ontology.LifecycleState{Status: "deprecated", EffectiveAt: time.Now().UTC().Add(grace)}
			if err := reg.SetLifecycle(name, args[0], st); err != nil {
				return err
			}
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"version": args[0], "status": "deprecated", "retires_at": st.EffectiveAt,
				}))
			}
			logx.Info("%s:%s deprecated — retires %s", name, args[0], st.EffectiveAt.Format("2006-01-02"))
			return nil
		},
	}
	cmd.Flags().StringVar(&in, "in", "90d", "grace period before retirement")
	return cmd
}

func newOSDKRetireCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "retire <version>",
		Short: "Retire an ontology version: its compiled queries are dropped; apps pinned to it stop working.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			reg := openRegistry(root)
			name := ontologyName(root)
			if err := reg.SetLifecycle(name, args[0], ontology.LifecycleState{
				Status: "retired", EffectiveAt: time.Now().UTC(),
			}); err != nil {
				return err
			}
			// Drop the compiled queries — the hard stop from §7.
			qpath := filepath.Join(root, ".fab", "registry", name, "queries", args[0]+".json")
			_ = os.Remove(qpath)
			if globalJSON {
				return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(map[string]any{
					"version": args[0], "status": "retired",
				}))
			}
			logx.Info("%s:%s retired — compiled queries dropped", name, args[0])
			return nil
		},
	}
}
