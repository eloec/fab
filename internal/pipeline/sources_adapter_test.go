package pipeline_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/internal/pipeline"
)

func TestRESTSourcePaginatesUntilShortPage(t *testing.T) {
	// 5 customers served 2 per page → pages 1,2 full, page 3 short.
	all := make([]map[string]any, 5)
	for i := range all {
		all[i] = map[string]any{"id": fmt.Sprintf("c%d", i+1)}
	}
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.String())
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
		lo := (page - 1) * size
		hi := lo + size
		if lo > len(all) {
			lo = len(all)
		}
		if hi > len(all) {
			hi = len(all)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": all[lo:hi]})
	}))
	defer srv.Close()

	src, err := pipeline.NewSourceRegistry().New("rest-api", pipeline.SourceConfig{
		Source: ontology.PipelineSource{Adapter: "rest-api"},
		Settings: map[string]any{
			"base_url": srv.URL, "path": "/customers",
			"page_param": "page", "page_size_param": "page_size", "page_size": 2,
		},
		HTTP: srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 || rows[0]["id"] != "c1" || rows[4]["id"] != "c5" {
		t.Errorf("rows: %v", rows)
	}
	if len(paths) != 3 {
		t.Errorf("requests: %v", paths)
	}
}

func TestRESTSourceBareArrayAndErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/boom" {
			http.Error(w, "nope", http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, `[{"id":"a"},{"id":"b"}]`)
	}))
	defer srv.Close()

	rows, err := pipeline.RESTSource{Client: srv.Client(), BaseURL: srv.URL, Path: "/ok"}.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Errorf("rows: %v", rows)
	}
	if _, err := (pipeline.RESTSource{Client: srv.Client(), BaseURL: srv.URL, Path: "/boom"}).Fetch(context.Background()); err == nil {
		t.Error("expected error for non-200 status")
	}
}

func TestWebhookSourceBuffersPostedEvents(t *testing.T) {
	src := &pipeline.WebhookSource{}
	srv := httptest.NewServer(src)
	defer srv.Close()

	post := func(body string) *http.Response {
		resp, err := http.Post(srv.URL, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if resp := post(`{"id":"e1","amount":100}`); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	post(`[{"id":"e2"},{"id":"e3"}]`)
	if resp := post(`not json`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad JSON status: %d", resp.StatusCode)
	}
	if got, _ := http.Get(srv.URL); got.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET status: %d", got.StatusCode)
	}

	rows, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0]["id"] != "e1" {
		t.Errorf("rows: %v", rows)
	}
	// Fetch drains the buffer.
	if rows, _ := src.Fetch(context.Background()); len(rows) != 0 {
		t.Errorf("buffer not drained: %v", rows)
	}
}

func TestFileSourceCSV(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "customers.csv")
	if err := os.WriteFile(path, []byte("id,email,tier\nc1,a@x.com,free\nc2,b@x.com,pro\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err := pipeline.FileSource{Path: path}.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0]["id"] != "c1" || rows[1]["tier"] != "pro" {
		t.Errorf("rows: %v", rows)
	}
}

func TestFileSourceJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "customers.json")
	if err := os.WriteFile(path, []byte(`[{"id":"c1","email":"a@x.com"},{"id":"c2"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err := pipeline.FileSource{Path: path}.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0]["email"] != "a@x.com" {
		t.Errorf("rows: %v", rows)
	}
	// Unsupported extension fails.
	if _, err := (pipeline.FileSource{Path: filepath.Join(dir, "x.parquet")}).Fetch(context.Background()); err == nil {
		t.Error("expected unsupported-extension error")
	}
}

func TestFileSourceFactoryResolvesRelativePaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "data.json"), []byte(`[{"id":"c1"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := pipeline.NewSourceRegistry().New("file", pipeline.SourceConfig{
		Source:  ontology.PipelineSource{Adapter: "file", Connection: "data.json"},
		BaseDir: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Errorf("rows: %v", rows)
	}
}

type fakeQuerier struct{ rows []map[string]any }

func (f fakeQuerier) Query(_ string, _ map[string]any) ([]map[string]any, error) {
	return f.rows, nil
}

func TestOntologySourceQueriesObjectType(t *testing.T) {
	reg := pipeline.NewSourceRegistry()
	src, err := reg.New("ontology", pipeline.SourceConfig{
		Source:  ontology.PipelineSource{Adapter: "ontology", Connection: "Customer"},
		Querier: fakeQuerier{rows: []map[string]any{{"id": "c1", "lifetime_value": 12000}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["lifetime_value"] != 12000 {
		t.Errorf("rows: %v", rows)
	}
}

type fakeAI struct{ response string }

func (f fakeAI) Generate(_ context.Context, _, _ string) (string, error) { return f.response, nil }

func TestAISourceParsesJSONRows(t *testing.T) {
	src, err := pipeline.NewSourceRegistry().New("ai", pipeline.SourceConfig{
		Source: ontology.PipelineSource{Adapter: "ai", Model: "claude-haiku-4-5-20251001", Prompt: "rows for {{tenant}}"},
		AI:     fakeAI{response: `[{"id":"r1","score":0.4}]`},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["id"] != "r1" {
		t.Errorf("rows: %v", rows)
	}
	// Bad JSON fails.
	bad := pipeline.AISource{Client: fakeAI{response: "no rows here"}, Prompt: "p"}
	if _, err := bad.Fetch(context.Background()); err == nil {
		t.Error("expected JSON error")
	}
}

func TestStubAdaptersReturnNotInstalled(t *testing.T) {
	reg := pipeline.NewSourceRegistry()
	cases := []struct {
		adapter string
		facade  string
	}{
		{"kafka", "stream"},
		{"sqs", "queue"},
		{"grpc", "stream"},
		{"s3", "storage"},
	}
	for _, c := range cases {
		t.Run(c.adapter, func(t *testing.T) {
			_, err := reg.New(c.adapter, pipeline.SourceConfig{})
			if !pipeline.IsAdapterNotInstalled(err) {
				t.Fatalf("want AdapterNotInstalledError, got %v", err)
			}
			msg := err.Error()
			for _, sub := range []string{c.adapter, c.facade, "not installed"} {
				if !strings.Contains(msg, sub) {
					t.Errorf("error %q missing %q", msg, sub)
				}
			}
		})
	}
	// The s3 stub points at the file source for dev.
	_, err := reg.New("s3", pipeline.SourceConfig{})
	if !strings.Contains(err.Error(), `"file" source`) {
		t.Errorf("s3 hint should name the file source: %v", err)
	}
	// Unbound in-process sources are also the not-installed path.
	for _, adapter := range []string{"database", "ontology", "ai"} {
		if _, err := reg.New(adapter, pipeline.SourceConfig{Source: ontology.PipelineSource{Prompt: "p"}}); !pipeline.IsAdapterNotInstalled(err) {
			t.Errorf("%s without binding: want AdapterNotInstalledError, got %v", adapter, err)
		}
	}
}

func TestRegistryUnknownAdapterListsKnown(t *testing.T) {
	_, err := pipeline.NewSourceRegistry().New("carrier-pigeon", pipeline.SourceConfig{})
	if err == nil || !strings.Contains(err.Error(), "rest-api") {
		t.Errorf("unknown adapter error should list known adapters: %v", err)
	}
}
