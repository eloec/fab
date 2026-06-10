package testing_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fab-oss/foundry/internal/service"
	fabtesting "github.com/fab-oss/foundry/internal/testing"
	"github.com/fab-oss/foundry/pkg/adapter"
)

// TestAdapterIntegrationHarnessMemoryQueue runs the §6 round-trip against
// the in-process "memory" queue adapter — the stdlib stand-in for the
// LocalStack flow in elo_adapters.md §9.
func TestAdapterIntegrationHarnessMemoryQueue(t *testing.T) {
	ctx := context.Background()
	h := &fabtesting.AdapterIntegrationHarness{
		Facade: adapter.FacadeQueue,
		Name:   "memory",
	}
	a, err := h.Setup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := h.Teardown(ctx); err != nil {
			t.Errorf("teardown: %v", err)
		}
	}()
	if _, ok := a.(adapter.QueueFacade); !ok {
		t.Fatal("memory adapter should satisfy QueueFacade")
	}
	got, err := h.RoundTrip(ctx, "test-queue", []byte("test-message"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "test-message" {
		t.Errorf("round-trip returned %q", got)
	}
}

func TestAdapterIntegrationHarnessRejectsNonQueueRoundTrip(t *testing.T) {
	ctx := context.Background()
	h := &fabtesting.AdapterIntegrationHarness{Facade: adapter.FacadeCache, Name: "memory"}
	if _, err := h.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.RoundTrip(ctx, "q", []byte("x"), time.Second); err == nil {
		t.Error("RoundTrip on a cache adapter should error")
	}
}

func TestAdapterIntegrationHarnessUnknownAdapter(t *testing.T) {
	h := &fabtesting.AdapterIntegrationHarness{Facade: adapter.FacadeQueue, Name: "no-such"}
	if _, err := h.Setup(context.Background()); err == nil {
		t.Error("unknown adapter should fail Setup")
	}
}

const fixtureYAML = `- kind: Vessel
  id: vessel-maersk
  mmsi: "636017829"
  flag_state: LR

- kind: Port
  id: port-rotterdam
  country_code: NL
  sanctions_status: clean
`

func TestFixtureLoaderSeedsMockOSDK(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vessels.yaml")
	if err := os.WriteFile(path, []byte(fixtureYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	osdk := fabtesting.NewMockOSDK()
	if err := fabtesting.SeedFromFixtures(osdk, path); err != nil {
		t.Fatal(err)
	}
	row, err := osdk.Get(context.Background(), "Vessel", "vessel-maersk")
	if err != nil {
		t.Fatal(err)
	}
	if row["mmsi"] != "636017829" {
		t.Errorf("seeded row: %v", row)
	}
	port, err := osdk.Get(context.Background(), "Port", "port-rotterdam")
	if err != nil || port["sanctions_status"] != "clean" {
		t.Errorf("port row: %v %v", port, err)
	}
}

func TestFixtureLoaderRejectsMissingKind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.yaml")
	_ = os.WriteFile(path, []byte("- id: x\n"), 0o644)
	if _, err := fabtesting.LoadFixtureFile(path); err == nil {
		t.Error("entry without kind should error")
	}
}

// stubService is a minimal service.Service for harness tests.
type stubService struct{ name string }

func (s stubService) Name() string  { return s.name }
func (s stubService) Layer() string { return "meta-test" }
func (s stubService) Register(server service.Server) {
	server.RegisterService(s.name, s)
}

const assemblyYAML = `apiVersion: fab/v1
kind: Assembly
metadata: { name: test-assembly }
spec:
  type: test
  services:
    - { layer: meta-test, service: VesselService }
`

func TestAssemblyTestHarnessLifecycle(t *testing.T) {
	dir := t.TempDir()
	asmPath := filepath.Join(dir, "test-assembly.yaml")
	if err := os.WriteFile(asmPath, []byte(assemblyYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	fixPath := filepath.Join(dir, "vessels.yaml")
	if err := os.WriteFile(fixPath, []byte(fixtureYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	// Fresh registry — never pollute the global one from tests.
	registry := service.NewRegistry()
	registry.Register(stubService{name: "VesselService"})
	registry.Register(stubService{name: "Unrelated"})

	h, err := fabtesting.NewAssemblyHarness(asmPath, registry, fixPath)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Teardown()

	// Only the assembly's services start — Unrelated is excluded.
	if got := h.Services(); len(got) != 1 || got[0] != "VesselService" {
		t.Fatalf("registered services: %v", got)
	}

	// The httptest server exposes one route per registered service.
	resp, err := http.Get(h.URL() + "/services/VesselService")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d", resp.StatusCode)
	}

	// Fixtures are seeded into the harness OSDK.
	row, err := h.OSDK.Get(context.Background(), "Vessel", "vessel-maersk")
	if err != nil || row["flag_state"] != "LR" {
		t.Errorf("fixture seed: %v %v", row, err)
	}
}

func TestWaitForFunctionNotifierIntegration(t *testing.T) {
	dir := t.TempDir()
	asmPath := filepath.Join(dir, "a.yaml")
	_ = os.WriteFile(asmPath, []byte(assemblyYAML), 0o644)
	h, err := fabtesting.NewAssemblyHarness(asmPath, service.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Teardown()
	h.WaitTimeout = 200 * time.Millisecond

	// Unnotified wait times out with a clear error.
	if err := h.WaitForFunction("calculate_risk_score", "v1"); err == nil {
		t.Error("expected timeout without notification")
	}

	// A worker notifying (even before the wait starts) unblocks the wait.
	go func() {
		time.Sleep(20 * time.Millisecond)
		h.Notifier.Notify("calculate_risk_score", "v2")
	}()
	if err := h.WaitForFunction("calculate_risk_score", "v2"); err != nil {
		t.Errorf("notified wait should succeed: %v", err)
	}
	// Idempotent: notifying again and re-waiting still succeeds.
	h.Notifier.Notify("calculate_risk_score", "v2")
	if err := h.WaitForFunction("calculate_risk_score", "v2"); err != nil {
		t.Errorf("re-wait after duplicate notify: %v", err)
	}
}
