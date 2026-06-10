package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/service"
)

func newTestRegistry(t *testing.T) *service.Registry {
	t.Helper()
	r := service.NewRegistry()
	r.Register(stubService{name: "AISService", layer: "meta-marine"})
	r.RegisterMethod("AISService", "GetVesselPosition", func(_ context.Context, payload []byte) (any, error) {
		var in struct {
			MMSI string `json:"mmsi"`
		}
		if err := json.Unmarshal(payload, &in); err != nil {
			return nil, err
		}
		return map[string]string{"mmsi": in.MMSI, "lat": "37.9"}, nil
	})
	r.RegisterMethod("AISService", "Boom", func(_ context.Context, _ []byte) (any, error) {
		return nil, fmt.Errorf("position service unavailable")
	})
	return r
}

// TestServeMux covers the assembly runtime surface: /healthz, /services, and
// POST /rpc/<service>/<method> dispatch (elo_services.md §7 in Go form).
func TestServeMux(t *testing.T) {
	ts := httptest.NewServer(service.NewMux(newTestRegistry(t)))
	defer ts.Close()

	t.Run("healthz", func(t *testing.T) {
		resp, err := http.Get(ts.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || string(body) != "ok" {
			t.Errorf("healthz: %d %q", resp.StatusCode, body)
		}
	})

	t.Run("services lists registered names", func(t *testing.T) {
		resp, err := http.Get(ts.URL + "/services")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var names []string
		if err := json.NewDecoder(resp.Body).Decode(&names); err != nil {
			t.Fatal(err)
		}
		if len(names) != 1 || names[0] != "AISService" {
			t.Errorf("services: %v", names)
		}
	})

	t.Run("rpc dispatch", func(t *testing.T) {
		resp, err := http.Post(ts.URL+"/rpc/AISService/GetVesselPosition", "application/json",
			strings.NewReader(`{"mmsi":"123456789"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		var out map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		if out["mmsi"] != "123456789" || out["lat"] != "37.9" {
			t.Errorf("result: %v", out)
		}
	})

	t.Run("rpc handler error is 500 with error body", func(t *testing.T) {
		resp, err := http.Post(ts.URL+"/rpc/AISService/Boom", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("status %d", resp.StatusCode)
		}
		var e struct {
			Error string `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&e); err != nil || !strings.Contains(e.Error, "unavailable") {
			t.Errorf("error body: %+v (%v)", e, err)
		}
	})

	t.Run("unknown method is 404", func(t *testing.T) {
		resp, err := http.Post(ts.URL+"/rpc/AISService/Nope", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("status %d", resp.StatusCode)
		}
	})

	t.Run("GET on rpc is 405", func(t *testing.T) {
		resp, err := http.Get(ts.URL + "/rpc/AISService/GetVesselPosition")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("status %d", resp.StatusCode)
		}
	})
}

func TestRegisterMethodDuplicatePanics(t *testing.T) {
	r := service.NewRegistry()
	h := func(_ context.Context, _ []byte) (any, error) { return nil, nil }
	r.RegisterMethod("X", "M", h)
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on duplicate method registration")
		}
	}()
	r.RegisterMethod("X", "M", h)
}
