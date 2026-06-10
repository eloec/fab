package adapter

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// JustRunner shells out to the `just` binary — the reference task-runner
// implementation (elo_tasks.md; elo_adapters.md §2 lists just | invoke |
// make). It needs no SDK, only the binary on PATH (or a configured path).
type JustRunner struct {
	binary string
	dir    string // working directory; the layer or foundry root
}

// NewJustRunner returns a JustRunner running in dir using binary (defaults
// to "just" on PATH).
func NewJustRunner(binary, dir string) *JustRunner {
	if binary == "" {
		binary = "just"
	}
	return &JustRunner{binary: binary, dir: dir}
}

// Facade returns FacadeTaskRunner.
func (*JustRunner) Facade() Facade { return FacadeTaskRunner }

// Name returns "just".
func (*JustRunner) Name() string { return "just" }

// Run executes `just <recipe> <args...>` and returns combined output.
func (j *JustRunner) Run(ctx context.Context, recipe string, args []string) (string, error) {
	if recipe == "" {
		return "", fmt.Errorf("just: empty recipe")
	}
	cmd := exec.CommandContext(ctx, j.binary, append([]string{recipe}, args...)...)
	cmd.Dir = j.dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("just %s: %w", recipe, err)
	}
	return out.String(), nil
}

// List runs `just --summary` and splits the recipe names.
func (j *JustRunner) List(ctx context.Context) ([]string, error) {
	cmd := exec.CommandContext(ctx, j.binary, "--summary")
	cmd.Dir = j.dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("just --summary: %w", err)
	}
	return strings.Fields(string(out)), nil
}

func init() {
	Default().Register(FacadeTaskRunner, "just", func(cfg Config) (Adapter, error) {
		return NewJustRunner(cfg.Get("binary", ""), cfg.Get("dir", "")), nil
	})
}
