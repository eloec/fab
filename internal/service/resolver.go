package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// Client is a handle to one target service, local or remote. Call sends a
// JSON payload to (service, method) and returns the JSON-encoded result.
// Service code talks to Clients only — it never knows whether the target is
// in the same process (elo_services.md §9).
type Client interface {
	Call(ctx context.Context, serviceName, method string, payload []byte) ([]byte, error)
}

// EndpointEnvVar returns the routing-table variable for an assembly
// (elo_services.md §10): ASSEMBLY_<NAME>_ENDPOINT, uppercased with dashes
// turned into underscores.
func EndpointEnvVar(assemblyName string) string {
	return "ASSEMBLY_" + strings.ToUpper(strings.ReplaceAll(assemblyName, "-", "_")) + "_ENDPOINT"
}

// Resolver routes service calls per elo_services.md §9–§10. If the target
// service is registered in the local Registry the returned Client dispatches
// directly (in-process, no network). Otherwise it resolves the owning
// assembly's endpoint from the routing table (ASSEMBLY_<NAME>_ENDPOINT env
// vars, injected by fab deploy as a ConfigMap) and returns an HTTP client.
type Resolver struct {
	Registry   *Registry
	AssemblyOf map[string]string   // service name → assembly name (the deployed topology)
	LookupEnv  func(string) string // injectable for tests; defaults to os.Getenv
	HTTPClient *http.Client        // defaults to http.DefaultClient
}

// Resolve returns a Client for serviceName, or an error when neither a local
// registration nor a routing-table entry exists.
func (r Resolver) Resolve(serviceName string) (Client, error) {
	if r.Registry != nil && r.Registry.HasService(serviceName) {
		return localClient{registry: r.Registry}, nil
	}
	assembly, ok := r.AssemblyOf[serviceName]
	if !ok {
		return nil, fmt.Errorf("service %s: no local registration and no assembly in the routing topology", serviceName)
	}
	lookup := r.LookupEnv
	if lookup == nil {
		lookup = os.Getenv
	}
	envVar := EndpointEnvVar(assembly)
	endpoint := lookup(envVar)
	if endpoint == "" {
		return nil, fmt.Errorf("service %s: routing table entry %s is not set (fab deploy injects it)", serviceName, envVar)
	}
	hc := r.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	return remoteClient{endpoint: endpoint, http: hc}, nil
}

// localClient is the §9 in-process fast path: a direct method call, no
// serialisation round-trip beyond the JSON contract itself.
type localClient struct {
	registry *Registry
}

func (c localClient) Call(ctx context.Context, serviceName, method string, payload []byte) ([]byte, error) {
	h, ok := c.registry.Method(serviceName, method)
	if !ok {
		return nil, fmt.Errorf("no handler registered for %s/%s", serviceName, method)
	}
	result, err := h(ctx, payload)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

// remoteClient POSTs to the target assembly's /rpc/<service>/<method> route —
// the same wire shape NewMux serves, so local and remote results are
// indistinguishable to the caller.
type remoteClient struct {
	endpoint string // host:port from the routing table
	http     *http.Client
}

func (c remoteClient) Call(ctx context.Context, serviceName, method string, payload []byte) ([]byte, error) {
	url := fmt.Sprintf("http://%s/rpc/%s/%s", c.endpoint, serviceName, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			return nil, fmt.Errorf("%s/%s: %s", serviceName, method, e.Error)
		}
		return nil, fmt.Errorf("%s/%s: HTTP %d", serviceName, method, resp.StatusCode)
	}
	return bytes.TrimSpace(body), nil
}
