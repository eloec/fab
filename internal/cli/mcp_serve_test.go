package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setupMCPFoundry materializes a minimal but real foundry so the serve path
// exercises loadAgenticServer end to end: manifest, one layer with one
// ObjectType, one assembly.
func setupMCPFoundry(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("foundry.yaml", `apiVersion: fab/v1
kind: Foundry
metadata: { name: testfoundry }
spec:
  layers:
    - { name: meta-elo }
`)
	write("layers/meta-elo/layer.yaml", `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-elo, version: 1.0.0 }
spec: {}
`)
	write("layers/meta-elo/schema/objects/widget.yaml", `apiVersion: fab/v1
kind: ObjectType
metadata: { name: Widget }
spec:
  primaryKey: id
  properties:
    - { name: id, type: string }
    - { name: label, type: string }
`)
	write("assemblies/core.yaml", `apiVersion: fab/v1
kind: Assembly
metadata: { name: core }
spec:
  type: grpc-server
  services:
    - { layer: meta-elo, service: WidgetService }
`)
	t.Setenv("FAB_ROOT", root)
	return root
}

// frame builds one JSON-RPC request line.
func frame(id int, method string, params string) string {
	if params == "" {
		return `{"jsonrpc":"2.0","id":` + jsonInt(id) + `,"method":"` + method + `"}` + "\n"
	}
	return `{"jsonrpc":"2.0","id":` + jsonInt(id) + `,"method":"` + method + `","params":` + params + `}` + "\n"
}

func jsonInt(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

func decodeResponses(t *testing.T, out string) []rpcMessage {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	var msgs []rpcMessage
	for dec.More() {
		var m rpcMessage
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("decode response: %v\n%s", err, out)
		}
		msgs = append(msgs, m)
	}
	return msgs
}

// toolText extracts the text payload from a tools/call result.
func toolText(t *testing.T, m rpcMessage) string {
	t.Helper()
	result, ok := m.Result.(map[string]any)
	if !ok {
		t.Fatalf("result shape: %#v", m.Result)
	}
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("no content: %#v", result)
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	return text
}

// TestMCPServeOverPipe drives the full stdio protocol through an in-memory
// pipe: initialize → notifications/initialized → tools/list → tools/call.
func TestMCPServeOverPipe(t *testing.T) {
	setupMCPFoundry(t)

	in := strings.NewReader(
		frame(1, "initialize", `{"protocolVersion":"2025-06-18","capabilities":{}}`) +
			`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
			frame(2, "tools/list", "") +
			frame(3, "tools/call", `{"name":"ontology.types","arguments":{}}`) +
			frame(4, "tools/call", `{"name":"assemblies.topology","arguments":{}}`) +
			frame(5, "tools/call", `{"name":"build.status","arguments":{}}`) +
			frame(6, "no/such/method", "") +
			frame(7, "tools/call", `{"name":"no.such.tool","arguments":{}}`),
	)
	var out bytes.Buffer
	if err := runMCPServer(in, &out); err != nil {
		t.Fatal(err)
	}
	msgs := decodeResponses(t, out.String())
	// 7 requests with IDs (the notification gets no response).
	if len(msgs) != 7 {
		t.Fatalf("got %d responses, want 7", len(msgs))
	}

	// initialize → capabilities.tools present.
	init0, _ := msgs[0].Result.(map[string]any)
	caps, _ := init0["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Errorf("initialize capabilities: %#v", init0)
	}

	// tools/list → all nine §2 queries by dotted name.
	list, _ := msgs[1].Result.(map[string]any)
	tools, _ := list["tools"].([]any)
	names := map[string]bool{}
	for _, tl := range tools {
		tm, _ := tl.(map[string]any)
		name, _ := tm["name"].(string)
		names[name] = true
		if _, hasSchema := tm["inputSchema"]; !hasSchema {
			t.Errorf("tool %s missing inputSchema", name)
		}
	}
	for _, want := range []string{
		"ontology.types", "ontology.type", "ontology.providers",
		"layers.graph", "layers.dependents",
		"assemblies.topology", "assemblies.contains",
		"build.status", "build.errors",
	} {
		if !names[want] {
			t.Errorf("tools/list missing %q (got %v)", want, names)
		}
	}

	// ontology.types → the Widget from the fixture layer.
	if text := toolText(t, msgs[2]); !strings.Contains(text, "Widget") {
		t.Errorf("ontology.types: %s", text)
	}
	// assemblies.topology → the core assembly with WidgetService.
	if text := toolText(t, msgs[3]); !strings.Contains(text, "core") || !strings.Contains(text, "WidgetService") {
		t.Errorf("assemblies.topology: %s", text)
	}
	// build.status → meta-elo stale (no sstate yet).
	if text := toolText(t, msgs[4]); !strings.Contains(text, "meta-elo") || !strings.Contains(text, "needs-build") {
		t.Errorf("build.status: %s", text)
	}
	// Unknown method → JSON-RPC -32601.
	if msgs[5].Error == nil || msgs[5].Error.Code != rpcMethodNotFound {
		t.Errorf("unknown method: %+v", msgs[5].Error)
	}
	// Unknown tool → -32601 as well (MCP convention).
	if msgs[6].Error == nil || msgs[6].Error.Code != rpcMethodNotFound {
		t.Errorf("unknown tool: %+v", msgs[6].Error)
	}
}

func TestMCPServeToolCallWithArguments(t *testing.T) {
	setupMCPFoundry(t)
	in := strings.NewReader(
		frame(1, "tools/call", `{"name":"ontology.type","arguments":{"name":"Widget"}}`) +
			frame(2, "tools/call", `{"name":"ontology.type","arguments":{"name":"Ghost"}}`) +
			frame(3, "tools/call", `{"name":"assemblies.contains","arguments":{"service":"WidgetService"}}`),
	)
	var out bytes.Buffer
	if err := runMCPServer(in, &out); err != nil {
		t.Fatal(err)
	}
	msgs := decodeResponses(t, out.String())
	if len(msgs) != 3 {
		t.Fatalf("got %d responses", len(msgs))
	}
	if text := toolText(t, msgs[0]); !strings.Contains(text, `"label"`) {
		t.Errorf("ontology.type Widget: %s", text)
	}
	// Missing type → execution error (isError result, not protocol error).
	result, _ := msgs[1].Result.(map[string]any)
	if isErr, _ := result["isError"].(bool); !isErr {
		t.Errorf("ghost type should be a tool error: %#v", msgs[1].Result)
	}
	if text := toolText(t, msgs[2]); !strings.Contains(text, "core") {
		t.Errorf("assemblies.contains: %s", text)
	}
}

// TestMCPHTTPHandler covers the --port transport: one JSON-RPC message per
// POST, 202 for notifications.
func TestMCPHTTPHandler(t *testing.T) {
	setupMCPFoundry(t)
	ts := httptest.NewServer(mcpHTTPHandler())
	defer ts.Close()

	post := func(body string) (*http.Response, rpcMessage) {
		t.Helper()
		resp, err := http.Post(ts.URL, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m rpcMessage
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
				t.Fatal(err)
			}
		}
		return resp, m
	}

	resp, m := post(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	result, _ := m.Result.(map[string]any)
	if tools, _ := result["tools"].([]any); len(tools) != 10 {
		t.Errorf("tools over HTTP: %d", len(result))
	}

	// Notification → 202, no body.
	resp, _ = post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("notification status %d, want 202", resp.StatusCode)
	}

	// Malformed JSON → parse error envelope.
	resp, m = post(`{not json`)
	if resp.StatusCode != http.StatusOK || m.Error == nil || m.Error.Code != rpcParseError {
		t.Errorf("parse error: status=%d err=%+v", resp.StatusCode, m.Error)
	}

	// GET → 405.
	getResp, err := http.Get(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET status %d", getResp.StatusCode)
	}
}
