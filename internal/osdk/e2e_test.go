package osdk

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestGeneratedOSDKCompilesAndRuns is the end-to-end proof of elo_osdk.md:
// it generates an OSDK into a fresh consumer module (replace-directed at this
// repo), compiles it with the real Go toolchain, and runs a program that
// exercises the typed surface — create, filtered query, action invocation
// with precondition, edit history.
func TestGeneratedOSDKCompilesAndRuns(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH")
	}
	// Locate the repo root (this file is internal/osdk/e2e_test.go).
	_, thisFile, _, _ := runtime.Caller(0)
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))

	dir := t.TempDir()
	g := Generator{
		Snapshot: testSnapshot(),
		AppName:  "portal",
		Binds: Binds{
			Reads:   []TypeBind{{Name: "Customer"}, {Name: "Order"}},
			Writes:  []TypeBind{{Name: "Customer"}},
			Actions: []string{"upgrade_tier"},
		},
		OutDir: filepath.Join(dir, "osdk"),
	}
	if err := g.Generate(); err != nil {
		t.Fatal(err)
	}

	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write("go.mod", `module example.com/portal

go 1.22

require github.com/fab-oss/foundry v0.0.0

replace github.com/fab-oss/foundry => `+repoRoot+"\n")

	write("main.go", `package main

import (
	"fmt"
	"os"

	osdk "example.com/portal/osdk"
	runtime "github.com/fab-oss/foundry/pkg/osdk/runtime"
)

func main() {
	client, err := osdk.Connect(runtime.System)
	if err != nil {
		fail("connect", err)
	}
	if err := client.CreateCustomer("c1", osdk.CustomerWrite{
		Name:  ptr("Acme Corp"),
		Email: ptr("ops@acme.example"),
		Tier:  ptr("free"),
	}); err != nil {
		fail("create", err)
	}
	got, err := client.Customers().TierEq("free").All()
	if err != nil || len(got) != 1 || got[0].Name != "Acme Corp" {
		fail("query", fmt.Errorf("rows=%v err=%v", got, err))
	}
	if err := client.UpgradeTier("c1", osdk.UpgradeTierInput{Tier: "pro"}); err != nil {
		fail("action", err)
	}
	// precondition: same-tier upgrade must be rejected
	if err := client.UpgradeTier("c1", osdk.UpgradeTierInput{Tier: "pro"}); err == nil {
		fail("precondition", fmt.Errorf("same-tier upgrade succeeded"))
	}
	c, err := client.GetCustomer("c1")
	if err != nil || c.Tier != "pro" {
		fail("get", fmt.Errorf("tier=%q err=%v", c.Tier, err))
	}
	hist, err := client.CustomerEditHistory("c1", "tier")
	if err != nil || len(hist) == 0 {
		fail("history", fmt.Errorf("entries=%d err=%v", len(hist), err))
	}
	fmt.Println("E2E_OK")
}

func ptr(s string) *string { return &s }

func fail(stage string, err error) {
	fmt.Fprintf(os.Stderr, "FAIL %s: %v\n", stage, err)
	os.Exit(1)
}
`)

	// go.sum: copy the parent module's sums so the replace-directed build
	// resolves yaml/cobra offline from the local module cache.
	if sum, err := os.ReadFile(filepath.Join(repoRoot, "go.sum")); err == nil {
		write("go.sum", string(sum))
	}

	cmd := exec.Command(goBin, "run", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("generated OSDK failed to build/run: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "E2E_OK") {
		t.Fatalf("unexpected output: %s", out)
	}
}
