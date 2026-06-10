package service_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/service"
)

// TestResolverPrefersLocalRegistration covers the elo_services.md §9
// in-process optimisation: a service registered in the same process is
// dispatched directly, no routing-table entry needed.
func TestResolverPrefersLocalRegistration(t *testing.T) {
	r := newTestRegistry(t)
	res := service.Resolver{
		Registry: r,
		// Lookup must never be consulted for a local service.
		LookupEnv: func(string) string { t.Fatal("env consulted for local service"); return "" },
	}
	client, err := res.Resolve("AISService")
	if err != nil {
		t.Fatal(err)
	}
	out, err := client.Call(context.Background(), "AISService", "GetVesselPosition", []byte(`{"mmsi":"42"}`))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got["mmsi"] != "42" {
		t.Errorf("local call result: %v", got)
	}
}

// TestResolverFallsBackToRoutingTable covers §10: an unregistered service is
// reached via the ASSEMBLY_<NAME>_ENDPOINT env var over HTTP.
func TestResolverFallsBackToRoutingTable(t *testing.T) {
	// The "remote" assembly: a registry served over httptest.
	remote := newTestRegistry(t)
	ts := httptest.NewServer(service.NewMux(remote))
	defer ts.Close()
	endpoint := strings.TrimPrefix(ts.URL, "http://")

	res := service.Resolver{
		Registry:   service.NewRegistry(), // empty — nothing local
		AssemblyOf: map[string]string{"AISService": "core-services"},
		LookupEnv: func(key string) string {
			if key == "ASSEMBLY_CORE_SERVICES_ENDPOINT" {
				return endpoint
			}
			return ""
		},
	}
	client, err := res.Resolve("AISService")
	if err != nil {
		t.Fatal(err)
	}
	out, err := client.Call(context.Background(), "AISService", "GetVesselPosition", []byte(`{"mmsi":"7"}`))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got["mmsi"] != "7" || got["lat"] != "37.9" {
		t.Errorf("remote call result: %v", got)
	}

	// Remote handler errors surface as errors, not payloads.
	if _, err := client.Call(context.Background(), "AISService", "Boom", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Errorf("remote error: %v", err)
	}
}

func TestResolverErrorsWithoutTopologyOrEnv(t *testing.T) {
	res := service.Resolver{Registry: service.NewRegistry()}
	if _, err := res.Resolve("GhostService"); err == nil {
		t.Error("expected error for unknown service with no topology")
	}

	res.AssemblyOf = map[string]string{"GhostService": "ghost-assembly"}
	res.LookupEnv = func(string) string { return "" }
	if _, err := res.Resolve("GhostService"); err == nil || !strings.Contains(err.Error(), "ASSEMBLY_GHOST_ASSEMBLY_ENDPOINT") {
		t.Errorf("expected routing-table error naming the env var, got %v", err)
	}
}

func TestEndpointEnvVar(t *testing.T) {
	cases := map[string]string{
		"core-services":      "ASSEMBLY_CORE_SERVICES_ENDPOINT",
		"background-workers": "ASSEMBLY_BACKGROUND_WORKERS_ENDPOINT",
		"monolith":           "ASSEMBLY_MONOLITH_ENDPOINT",
	}
	for in, want := range cases {
		if got := service.EndpointEnvVar(in); got != want {
			t.Errorf("EndpointEnvVar(%s) = %s want %s", in, got, want)
		}
	}
}
