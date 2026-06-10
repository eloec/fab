package service_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/service"
)

func coreServicesAssembly() *service.Assembly {
	return &service.Assembly{
		APIVersion: "fab/v1", Kind: "Assembly",
		Metadata: service.AssemblyMeta{Name: "core-services"},
		Spec: service.AssemblySpec{
			Type: service.AssemblyGRPCServer,
			Services: []service.AssemblyMember{
				{Layer: "meta-marine", Service: "AISService"},
				{Layer: "meta-billing", Service: "BillingService"},
			},
			Port: 50051,
		},
	}
}

// TestGenerateEntrypointMainShape covers elo_services.md §7 translated to Go:
// blank imports trigger init()-time self-registration; main only serves.
func TestGenerateEntrypointMainShape(t *testing.T) {
	root := t.TempDir()
	a := coreServicesAssembly()
	imports := []service.ServiceImport{
		{Layer: "meta-billing", Name: "BillingService", Import: "github.com/acme/meta-billing/billing"},
		{Layer: "meta-marine", Name: "AISService", Import: "github.com/acme/meta-marine/ais"},
	}
	gen := service.EntrypointGenerator{Root: root}
	if err := gen.Generate(a, imports); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "gen/assemblies/core_services/main.go"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	for _, want := range []string{
		"GENERATED",
		"package main",
		`_ "github.com/acme/meta-marine/ais" // AISService (layer meta-marine)`,
		`_ "github.com/acme/meta-billing/billing" // BillingService (layer meta-billing)`,
		`"github.com/fab-oss/foundry/internal/service"`,
		"port := 50051",
		"service.Serve(service.Default, port)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("main.go missing %q:\n%s", want, body)
		}
	}
	// Imports are sorted by path — billing before marine.
	if strings.Index(body, "meta-billing/billing") > strings.Index(body, "meta-marine/ais") {
		t.Errorf("imports not sorted:\n%s", body)
	}
}

func TestGenerateDockerfileMultiStage(t *testing.T) {
	root := t.TempDir()
	gen := service.EntrypointGenerator{Root: root}
	if err := gen.Generate(coreServicesAssembly(), nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "gen/assemblies/core_services/Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	for _, want := range []string{
		"FROM golang:1.22 AS builder",
		"go build -o /out/core-services ./gen/assemblies/core_services",
		"FROM gcr.io/distroless/static-debian12",
		"COPY --from=builder /out/core-services /core-services",
		"EXPOSE 50051",
		`ENTRYPOINT ["/core-services"]`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Dockerfile missing %q:\n%s", want, body)
		}
	}
}

// TestRoutingConfigMap covers the elo_services.md §10 routing table entry.
func TestRoutingConfigMap(t *testing.T) {
	root := t.TempDir()
	gen := service.EntrypointGenerator{Root: root}
	if err := gen.Generate(coreServicesAssembly(), nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "infra/k8s/assemblies/core-services/routing.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	for _, want := range []string{
		"kind: ConfigMap",
		"name: core-services-routing",
		"ASSEMBLY_CORE_SERVICES_ENDPOINT: core-services.default.svc.cluster.local:50051",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("routing.yaml missing %q:\n%s", want, body)
		}
	}
}

// TestOutputsMatchesGeneratedFiles: the Outputs list (used by sstate) names
// exactly the files Generate writes.
func TestOutputsMatchesGeneratedFiles(t *testing.T) {
	root := t.TempDir()
	a := coreServicesAssembly()
	gen := service.EntrypointGenerator{Root: root}
	if err := gen.Generate(a, nil); err != nil {
		t.Fatal(err)
	}
	for _, rel := range gen.Outputs(a) {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Errorf("declared output %s missing: %v", rel, err)
		}
	}
}

func TestDefaultPortWhenUnset(t *testing.T) {
	a := coreServicesAssembly()
	a.Spec.Port = 0
	if got := service.RoutingConfigMap(a); !strings.Contains(got, ":50051") {
		t.Errorf("expected DefaultPort fallback, got:\n%s", got)
	}
}
