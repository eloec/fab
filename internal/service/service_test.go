package service_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fab-oss/foundry/internal/service"
)

type stubService struct{ name, layer string }

func (s stubService) Name() string                   { return s.name }
func (s stubService) Layer() string                  { return s.layer }
func (s stubService) Register(server service.Server) { server.RegisterService(s.name, s) }

func TestRegistryRegistersAndLooksUpServices(t *testing.T) {
	r := service.NewRegistry()
	r.Register(stubService{name: "AISService", layer: "meta-marine"})
	r.Register(stubService{name: "BillingService", layer: "meta-billing"})
	if got := r.Services(); len(got) != 2 || got[0].Name() != "AISService" {
		t.Errorf("services list: %v", got)
	}
	if _, ok := r.Lookup("AISService"); !ok {
		t.Error("Lookup AISService missed")
	}
}

func TestRegistryDuplicateRegistrationPanics(t *testing.T) {
	r := service.NewRegistry()
	r.Register(stubService{name: "X"})
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on duplicate registration")
		}
	}()
	r.Register(stubService{name: "X"})
}

func TestAssemblyServeRegistersDeclaredServices(t *testing.T) {
	r := service.NewRegistry()
	r.Register(stubService{name: "AISService", layer: "meta-marine"})
	r.Register(stubService{name: "BillingService", layer: "meta-billing"})
	r.Register(stubService{name: "EmailService", layer: "meta-comms"}) // not in assembly

	a := &service.Assembly{
		APIVersion: "fab/v1", Kind: "Assembly",
		Metadata: service.AssemblyMeta{Name: "core"},
		Spec: service.AssemblySpec{
			Type: service.AssemblyGRPCServer,
			Services: []service.AssemblyMember{
				{Layer: "meta-marine", Service: "AISService"},
				{Layer: "meta-billing", Service: "BillingService"},
			},
		},
	}
	srv := service.NewMockServer()
	if err := a.Serve(context.Background(), r, srv); err != nil {
		t.Fatal(err)
	}
	got := srv.Names()
	want := []string{"AISService", "BillingService"}
	if len(got) != len(want) {
		t.Fatalf("registered: %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("registered[%d] = %s want %s", i, got[i], want[i])
		}
	}
}

func TestLoadAssembliesReadsAllManifests(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "assemblies", "monolith.yaml")
	if err := writeFile(p, `apiVersion: fab/v1
kind: Assembly
metadata: { name: monolith }
spec:
  type: hybrid
  services: [{ layer: meta-marine, service: AISService }]
`); err != nil {
		t.Fatal(err)
	}
	got, err := service.LoadAssemblies(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Metadata.Name != "monolith" {
		t.Errorf("got %v", got)
	}
}

func TestSBOMBuildIsDeterministic(t *testing.T) {
	in := service.BuildSBOMInput{
		Version: "1.0.0", SignedAt: time.Unix(0, 0),
		Layers: []service.SBOMLayer{
			{Name: "meta-core", Version: "1.0.0", Digest: "sha256:a"},
			{Name: "meta-elo", Version: "1.0.0", Digest: "sha256:b"},
		},
	}
	a := service.Build(in)
	b := service.Build(in)
	if a.Digest() != b.Digest() {
		t.Errorf("Build is not deterministic: %s vs %s", a.Digest(), b.Digest())
	}
}

func writeFile(p, body string) error {
	dir := filepath.Dir(p)
	if err := mkdirAll(dir); err != nil {
		return err
	}
	return writeFileBytes(p, []byte(body))
}

// helpers — wrapping stdlib here keeps test code looking flat
func mkdirAll(d string) error                 { return mkAll(d) }
func writeFileBytes(p string, b []byte) error { return writeAll(p, b) }
