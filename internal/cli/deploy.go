package cli

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/fab-oss/foundry/internal/app"
	"github.com/fab-oss/foundry/internal/build"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/jsonout"
	"github.com/fab-oss/foundry/internal/logx"
	"github.com/spf13/cobra"
)

// newDeployCmd implements `fab deploy` from elo_apps.md §7–§8 and §10:
//
//	fab deploy <app> --env <env>                  one app
//	fab deploy --deployment deployments/prod.yaml the full image recipe
//	fab deploy promote <app> <from> <to>          promote pinned artifacts
//
// Default behaviour is plan mode: regenerate the infra artifacts, then print
// (or emit as JSON) the files and commands that would be applied. --apply
// runs terraform + kubectl when both are on PATH; when they are missing the
// command falls back to the plan with a warning instead of failing.
func newDeployCmd() *cobra.Command {
	var env, deploymentFile string
	var apply bool
	cmd := &cobra.Command{
		Use:   "deploy [<app>]",
		Short: "Plan or apply infrastructure for an app or a deployment manifest.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			if deploymentFile != "" {
				return deployManifest(cmd, root, deploymentFile, apply)
			}
			if len(args) != 1 {
				return fmt.Errorf("deploy needs an app name or --deployment <file>")
			}
			return deployApp(cmd, root, args[0], env, apply)
		},
	}
	cmd.Flags().StringVar(&env, "env", "dev", "target environment")
	cmd.Flags().StringVar(&deploymentFile, "deployment", "", "deployment manifest (deployments/<env>.yaml)")
	cmd.Flags().BoolVar(&apply, "apply", false, "run terraform/kubectl instead of printing the plan")
	cmd.AddCommand(newPromoteCmd())
	return cmd
}

// planCommand is one command the deploy would run, kept as argv for execution
// and rendered as a string for the plan output.
type planCommand struct {
	dir  string
	argv []string
}

func (c planCommand) String() string { return strings.Join(c.argv, " ") }

// deployPlan is the structured plan-or-apply report.
type deployPlan struct {
	Target   string   `json:"target"`
	Env      string   `json:"env"`
	Files    []string `json:"files"`
	Commands []string `json:"commands"`
	Applied  bool     `json:"applied"`
	Warnings []string `json:"warnings,omitempty"`
}

// deployApp regenerates one app's artifacts for env, pins a copy under
// .fab/deploy/<env>/<app>/ (promote's source material), then plans or applies.
func deployApp(cmd *cobra.Command, root, name, env string, apply bool) error {
	fm, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
	if err != nil {
		return err
	}
	am, err := app.LoadFromAppDir(filepath.Join(root, "apps", name))
	if err != nil {
		return err
	}
	if err := checkAppLayerGate(cmd, fm, am); err != nil {
		return err
	}
	gen := app.Generator{Root: root, BSP: fm.Spec.BSP, Adapters: fm.Spec.Adapters, Env: env}
	if err := gen.Generate(am); err != nil {
		return err
	}

	tfDir := filepath.Join("infra", "apps", name)
	k8sDir := filepath.Join("infra", "k8s", "apps", name)
	// Pin the rendered artifacts so `fab deploy promote` can re-deploy them.
	pin := filepath.Join(root, ".fab", "deploy", env, name)
	if err := copyTree(filepath.Join(root, tfDir), filepath.Join(pin, "terraform")); err != nil {
		return err
	}
	if err := copyTree(filepath.Join(root, k8sDir), filepath.Join(pin, "k8s")); err != nil {
		return err
	}

	plan := &deployPlan{Target: name, Env: env}
	plan.Files = append(plan.Files, listFilesRel(root, tfDir)...)
	plan.Files = append(plan.Files, listFilesRel(root, k8sDir)...)
	cmds := appCommands(tfDir, k8sDir, env)
	plan.Commands = appendCommandStrings(nil, cmds)
	return finishDeploy(cmd, root, plan, cmds, apply)
}

// deployManifest deploys a full deployment manifest (elo_apps.md §10):
// validate every referenced target exists, regenerate artifacts for each,
// then plan or apply the union.
func deployManifest(cmd *cobra.Command, root, file string, apply bool) error {
	path := file
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, file)
	}
	d, err := app.LoadDeployment(path)
	if err != nil {
		return err
	}
	if errs := d.CheckTargets(existingApps(root), existingAssemblies(root)); len(errs) > 0 {
		if globalJSON {
			details := make([]string, 0, len(errs))
			for _, e := range errs {
				details = append(details, e.Error())
			}
			_ = jsonout.Write(cmd.OutOrStdout(), jsonout.Fail("UNKNOWN_DEPLOYMENT_TARGET",
				"deployment references apps or assemblies that do not exist", &jsonout.Fix{
					Description: fmt.Sprintf("Fix %s: %v", file, details),
				}))
		}
		return errs[0]
	}

	fm, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
	if err != nil {
		return err
	}
	env := d.Metadata.Name
	plan := &deployPlan{Target: file, Env: env}
	var cmds []planCommand
	for _, t := range d.Spec.Apps {
		am, err := app.LoadFromAppDir(filepath.Join(root, "apps", t.Name))
		if err != nil {
			return err
		}
		if err := checkAppLayerGate(cmd, fm, am); err != nil {
			return err
		}
		gen := app.Generator{Root: root, BSP: fm.Spec.BSP, Adapters: fm.Spec.Adapters, Env: env}
		if err := gen.Generate(am); err != nil {
			return err
		}
		tfDir := filepath.Join("infra", "apps", t.Name)
		k8sDir := filepath.Join("infra", "k8s", "apps", t.Name)
		plan.Files = append(plan.Files, listFilesRel(root, tfDir)...)
		plan.Files = append(plan.Files, listFilesRel(root, k8sDir)...)
		cmds = append(cmds, appCommands(tfDir, k8sDir, env)...)
	}
	for _, t := range d.Spec.Assemblies {
		// Regenerate the assembly artifacts (entrypoint, Dockerfile, routing
		// ConfigMap) so the applied routing table matches this topology.
		if _, err := build.BuildAssembly(build.Options{Root: root, Mode: build.ModeDev, Schema: composerSchemaCompiler()}, t.Name); err != nil {
			return writeBuildError(cmd, err)
		}
		routingDir := filepath.Join("infra", "k8s", "assemblies", t.Name)
		plan.Files = append(plan.Files, listFilesRel(root, routingDir)...)
		cmds = append(cmds, planCommand{dir: root, argv: []string{"kubectl", "apply", "-f", routingDir}})
	}
	plan.Commands = appendCommandStrings(nil, cmds)
	return finishDeploy(cmd, root, plan, cmds, apply)
}

// newPromoteCmd implements `fab deploy promote <app> <from-env> <to-env>`
// (elo_apps.md §8 lists it as `fab promote`; it lives under deploy so the
// root command wiring stays the three exported constructors). It re-deploys
// to-env from from-env's pinned artifacts: copy, re-render the env-specific
// values, then the same plan/apply discipline as deploy.
func newPromoteCmd() *cobra.Command {
	var apply bool
	cmd := &cobra.Command{
		Use:   "promote <app> <from-env> <to-env>",
		Short: "Re-deploy an app to <to-env> using <from-env>'s pinned artifacts.",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := findFoundryRoot()
			if err != nil {
				return err
			}
			name, from, to := args[0], args[1], args[2]
			fromDir := filepath.Join(root, ".fab", "deploy", from, name)
			if _, err := os.Stat(fromDir); err != nil {
				if globalJSON {
					_ = jsonout.Write(cmd.OutOrStdout(), jsonout.Fail("NO_PINNED_ARTIFACTS",
						fmt.Sprintf("no pinned artifacts for %s in env %s", name, from), &jsonout.Fix{
							Command:     fmt.Sprintf("fab deploy %s --env %s", name, from),
							Description: "deploy to the source environment first to pin its artifacts",
						}))
				}
				return fmt.Errorf("no pinned artifacts at .fab/deploy/%s/%s — run `fab deploy %s --env %s` first", from, name, name, from)
			}
			toDir := filepath.Join(root, ".fab", "deploy", to, name)
			if err := copyTree(fromDir, toDir); err != nil {
				return err
			}
			// Re-render env-specific values in the copied artifacts: the
			// ingress host (and any other <app>.<env>.example.com reference)
			// must point at the target environment.
			if err := rewriteEnvRefs(toDir, name, from, to); err != nil {
				return err
			}
			rel := filepath.Join(".fab", "deploy", to, name)
			cmds := []planCommand{
				{dir: root, argv: []string{"terraform", "-chdir=" + filepath.Join(rel, "terraform"), "init"}},
				{dir: root, argv: []string{"terraform", "-chdir=" + filepath.Join(rel, "terraform"), "apply", "-auto-approve", "-var=environment=" + to}},
				{dir: root, argv: []string{"kubectl", "apply", "-f", filepath.Join(rel, "k8s")}},
			}
			plan := &deployPlan{Target: name, Env: to, Files: listFilesRel(root, rel)}
			plan.Commands = appendCommandStrings(nil, cmds)
			return finishDeploy(cmd, root, plan, cmds, apply)
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "run terraform/kubectl instead of printing the plan")
	return cmd
}

// appCommands is the standard apply sequence for one app's artifacts.
func appCommands(tfDir, k8sDir, env string) []planCommand {
	return []planCommand{
		{argv: []string{"terraform", "-chdir=" + tfDir, "init"}},
		{argv: []string{"terraform", "-chdir=" + tfDir, "apply", "-auto-approve", "-var=environment=" + env}},
		{argv: []string{"kubectl", "apply", "-f", k8sDir}},
	}
}

// finishDeploy applies the plan when --apply is set and the binaries exist;
// otherwise it prints/emits the structured plan (the default discipline).
func finishDeploy(cmd *cobra.Command, root string, plan *deployPlan, cmds []planCommand, apply bool) error {
	if apply {
		missing := missingBinaries(cmds)
		if len(missing) == 0 {
			for _, c := range cmds {
				dir := c.dir
				if dir == "" {
					dir = root
				}
				run := exec.Command(c.argv[0], c.argv[1:]...)
				run.Dir = dir
				run.Stdout = os.Stderr
				run.Stderr = os.Stderr
				if err := run.Run(); err != nil {
					return fmt.Errorf("%s: %w", c, err)
				}
			}
			plan.Applied = true
		} else {
			plan.Warnings = append(plan.Warnings,
				fmt.Sprintf("--apply requested but %s not on PATH — emitting the plan instead", strings.Join(missing, ", ")))
		}
	}
	if globalJSON {
		return jsonout.Write(cmd.OutOrStdout(), jsonout.OK(plan))
	}
	for _, w := range plan.Warnings {
		logx.Warn("%s", w)
	}
	if plan.Applied {
		logx.Info("Applied %s to %s (%d files)", plan.Target, plan.Env, len(plan.Files))
		return nil
	}
	logx.Info("Plan for %s (env %s):", plan.Target, plan.Env)
	for _, f := range plan.Files {
		logx.Step("file    %s", f)
	}
	for _, c := range plan.Commands {
		logx.Step("command %s", c)
	}
	logx.Info("Run with --apply to execute.")
	return nil
}

// missingBinaries returns the unique command names from cmds that are not on
// PATH.
func missingBinaries(cmds []planCommand) []string {
	seen := map[string]bool{}
	var missing []string
	for _, c := range cmds {
		bin := c.argv[0]
		if seen[bin] {
			continue
		}
		seen[bin] = true
		if _, err := exec.LookPath(bin); err != nil {
			missing = append(missing, bin)
		}
	}
	return missing
}

func appendCommandStrings(out []string, cmds []planCommand) []string {
	for _, c := range cmds {
		out = append(out, c.String())
	}
	return out
}

// existingApps returns the set of apps/<name>/app.yaml present in the repo.
func existingApps(root string) map[string]bool {
	out := map[string]bool{}
	entries, err := os.ReadDir(filepath.Join(root, "apps"))
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, "apps", e.Name(), app.ManifestFile)); err == nil {
			out[e.Name()] = true
		}
	}
	return out
}

// existingAssemblies returns the set of assemblies/<name>.yaml present.
func existingAssemblies(root string) map[string]bool {
	out := map[string]bool{}
	matches, _ := filepath.Glob(filepath.Join(root, "assemblies", "*.yaml"))
	for _, p := range matches {
		out[strings.TrimSuffix(filepath.Base(p), ".yaml")] = true
	}
	return out
}

// listFilesRel lists every file under <root>/<dir> as root-relative paths,
// sorted by WalkDir's lexical order.
func listFilesRel(root, dir string) []string {
	var out []string
	base := filepath.Join(root, dir)
	_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr == nil {
			out = append(out, rel)
		}
		return nil
	})
	return out
}

// copyTree copies every file under src into dst, preserving structure.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, body, 0o644)
	})
}

// rewriteEnvRefs re-renders env-specific values inside promoted artifacts:
// every <app>.<from>.example.com reference becomes <app>.<to>.example.com.
func rewriteEnvRefs(dir, appName, from, to string) error {
	oldHost := fmt.Sprintf("%s.%s.example.com", appName, from)
	newHost := fmt.Sprintf("%s.%s.example.com", appName, to)
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if !strings.Contains(string(body), oldHost) {
			return nil
		}
		return os.WriteFile(p, []byte(strings.ReplaceAll(string(body), oldHost, newHost)), 0o644)
	})
}
