package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// Handler is one RPC method implementation. Payload is the raw JSON request
// body; the returned value is JSON-encoded into the response. This is the Go
// stand-in for the gRPC method dispatch from elo_services.md §7 — kept
// transport-simple so the generated entrypoint needs zero codegen.
type Handler func(ctx context.Context, payload []byte) (any, error)

// RegisterMethod registers one (service, method) handler. Layer packages
// call this from init() alongside Register — the self-registration contract
// from elo_services.md §6.
func (r *Registry) RegisterMethod(serviceName, method string, h Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.methods[serviceName] == nil {
		r.methods[serviceName] = map[string]Handler{}
	}
	if _, exists := r.methods[serviceName][method]; exists {
		panic(fmt.Sprintf("service: duplicate method registration for %s/%s", serviceName, method))
	}
	r.methods[serviceName][method] = h
}

// Method returns the handler for (service, method), if registered.
func (r *Registry) Method(serviceName, method string) (Handler, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	h, ok := r.methods[serviceName][method]
	return h, ok
}

// HasService reports whether serviceName is known to this registry — either
// via Register or via RegisterMethod. The in-process resolver (§9) uses this
// to choose direct dispatch over the network path.
func (r *Registry) HasService(serviceName string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, ok := r.services[serviceName]; ok {
		return true
	}
	_, ok := r.methods[serviceName]
	return ok
}

// ServiceNames returns the sorted union of service names registered via
// Register and RegisterMethod. Backs the /services listing.
func (r *Registry) ServiceNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := map[string]bool{}
	for name := range r.services {
		seen[name] = true
	}
	for name := range r.methods {
		seen[name] = true
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// NewMux returns the HTTP handler behind Serve. Exposed separately so tests
// drive it through httptest without binding a port.
//
// Routes:
//
//	GET  /healthz                  → "ok"
//	GET  /services                 → JSON list of registered service names
//	POST /rpc/<service>/<method>   → dispatch to the registered Handler
//
// The response body of a successful RPC is the JSON-encoded handler result;
// failures are {"error": "..."} with a non-200 status.
func NewMux(r *Registry) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("/services", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(r.ServiceNames())
	})
	mux.HandleFunc("/rpc/", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			writeRPCError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		rest := strings.TrimPrefix(req.URL.Path, "/rpc/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			writeRPCError(w, http.StatusBadRequest, "path must be /rpc/<service>/<method>")
			return
		}
		serviceName, method := parts[0], parts[1]
		h, ok := r.Method(serviceName, method)
		if !ok {
			writeRPCError(w, http.StatusNotFound, fmt.Sprintf("no handler registered for %s/%s", serviceName, method))
			return
		}
		payload, err := io.ReadAll(req.Body)
		if err != nil {
			writeRPCError(w, http.StatusBadRequest, err.Error())
			return
		}
		result, err := h(req.Context(), payload)
		if err != nil {
			writeRPCError(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	})
	return mux
}

func writeRPCError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// Serve starts the assembly's HTTP server on port and blocks. The generated
// entrypoint (entrypoint.go) calls this after every layer package has
// self-registered into the registry from init() — the Go translation of the
// Python entry-point loop in elo_services.md §7.
func Serve(r *Registry, port int) error {
	return http.ListenAndServe(fmt.Sprintf(":%d", port), NewMux(r))
}
