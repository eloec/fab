package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/fab-oss/foundry/internal/agentic"
	"github.com/spf13/cobra"
)

// newMCPServeCmd implements `fab mcp serve` — a Model Context Protocol
// server speaking JSON-RPC 2.0 over stdio, or over HTTP with --port
// (elo_agentic.md §2: "the MCP server is always on in dev").
//
// The protocol surface is minimal but real: initialize → capabilities
// {tools}, notifications/initialized accepted, tools/list with JSON schemas,
// tools/call dispatching to the agentic.Server query methods. One tool per
// §2 query: ontology.types, ontology.type, ontology.providers, layers.graph,
// layers.dependents, assemblies.topology, assemblies.contains, build.status,
// build.errors.
func newMCPServeCmd() *cobra.Command {
	var port int
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run an MCP server (JSON-RPC over stdio, or HTTP with --port).",
		Long: "Wire into Claude Code via .mcp.json:\n\n" +
			"  { \"mcpServers\": { \"fab\": { \"command\": \"fab\", \"args\": [\"mcp\", \"serve\"] } } }\n\n" +
			"With --port the server answers JSON-RPC POSTs over HTTP instead\n" +
			"(foundry.yaml mcp.port defaults to 7777).",
		RunE: func(cmd *cobra.Command, args []string) error {
			if port > 0 {
				return runMCPHTTPServer(fmt.Sprintf(":%d", port))
			}
			return runMCPServer(cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, "serve JSON-RPC over HTTP on this port instead of stdio")
	return cmd
}

// mcpServerLoader builds the query server per request. A package var so
// tests can substitute a fixture-backed loader.
var mcpServerLoader = loadAgenticServer

// rpcMessage is the shared JSON-RPC 2.0 envelope. We carry both request and
// response shapes since we never need to distinguish at the wire level —
// the runtime decides based on which fields are populated.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// JSON-RPC 2.0 error codes.
const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
)

// runMCPServer is the stdio transport: newline-delimited JSON-RPC frames in,
// frames out. Tested with an in-memory pipe.
func runMCPServer(in io.Reader, out io.Writer) error {
	dec := json.NewDecoder(bufio.NewReader(in))
	enc := json.NewEncoder(out)

	for {
		var req rpcMessage
		if err := dec.Decode(&req); err != nil {
			if err == io.EOF {
				return nil
			}
			// A malformed frame is unrecoverable on a stream decoder: report
			// the JSON-RPC parse error and stop.
			_ = enc.Encode(rpcMessage{JSONRPC: "2.0", Error: &rpcError{Code: rpcParseError, Message: "parse error: " + err.Error()}})
			fmt.Fprintln(os.Stderr, "fab mcp serve: decode:", err)
			return err
		}
		resp := dispatch(req)
		if resp == nil {
			continue // notification — no response
		}
		if err := enc.Encode(*resp); err != nil {
			fmt.Fprintln(os.Stderr, "fab mcp serve: encode:", err)
			return err
		}
	}
}

// runMCPHTTPServer is the --port transport: one JSON-RPC message per POST.
func runMCPHTTPServer(addr string) error {
	return http.ListenAndServe(addr, mcpHTTPHandler())
}

// mcpHTTPHandler answers JSON-RPC POSTs. Notifications return 202 with no
// body, per the MCP streamable-HTTP convention.
func mcpHTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST JSON-RPC messages to this endpoint", http.StatusMethodNotAllowed)
			return
		}
		var req rpcMessage
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(rpcMessage{JSONRPC: "2.0", Error: &rpcError{Code: rpcParseError, Message: "parse error: " + err.Error()}})
			return
		}
		resp := dispatch(req)
		if resp == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(*resp)
	})
}

func dispatch(req rpcMessage) *rpcMessage {
	// Notifications carry no ID and expect no response
	// (e.g. notifications/initialized — accepted, nothing to do).
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return nil
	}
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		return &rpcMessage{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: rpcInvalidRequest, Message: "jsonrpc must be \"2.0\""}}
	}
	switch req.Method {
	case "initialize":
		return &rpcMessage{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "fab",
					"version": "0.1.0",
				},
			},
		}
	case "ping":
		return &rpcMessage{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &rpcMessage{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": mcpTools()}}
	case "tools/call":
		return handleToolCall(req)
	default:
		return &rpcMessage{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: rpcMethodNotFound, Message: "method not found: " + req.Method},
		}
	}
}

// mcpTools lists one tool per elo_agentic.md §2 query, each with a JSON
// schema for its arguments.
func mcpTools() []map[string]any {
	noArgs := map[string]any{"type": "object", "properties": map[string]any{}}
	nameArg := func(desc string) map[string]any {
		return map[string]any{
			"type":     "object",
			"required": []string{"name"},
			"properties": map[string]any{
				"name": map[string]any{"type": "string", "description": desc},
			},
		}
	}
	return []map[string]any{
		{
			"name":        "ontology.types",
			"description": "List the names of every ObjectType in the foundry's active ontology.",
			"inputSchema": noArgs,
		},
		{
			"name":        "ontology.type",
			"description": "Return the full schema of one ObjectType: properties, aspects extending it, links it participates in, actions targeting it.",
			"inputSchema": nameArg("ObjectType name (e.g. 'User')"),
		},
		{
			"name":        "ontology.providers",
			"description": "List every layer that contributes to one ObjectType (the owning layer plus any layer attaching aspects).",
			"inputSchema": nameArg("ObjectType name"),
		},
		{
			"name":        "layers.graph",
			"description": "Topological list of active layers with their dependencies.",
			"inputSchema": noArgs,
		},
		{
			"name":        "layers.dependents",
			"description": "Transitive list of layers depending on the given layer — the blast radius of removing it.",
			"inputSchema": nameArg("layer name (e.g. 'meta-core')"),
		},
		{
			"name":        "assemblies.topology",
			"description": "Which services, workers, and functions run in which assembly.",
			"inputSchema": noArgs,
		},
		{
			"name":        "assemblies.contains",
			"description": "Which assembly(s) run the named service, worker, or function.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"service"},
				"properties": map[string]any{
					"service": map[string]any{"type": "string", "description": "service/worker/function name (e.g. 'AISService')"},
				},
			},
		},
		{
			"name":        "build.status",
			"description": "Which layers need rebuilding and why (content hash vs the .fab/sstate cache).",
			"inputSchema": noArgs,
		},
		{
			"name":        "build.errors",
			"description": "Structured errors from the last build, each with a machine-actionable fix.",
			"inputSchema": noArgs,
		},
		{
			"name":        "oag.retrievers",
			"description": "List the declared OAG retrievers: object surfaces, semantic/lexical legs, fusion, hydration links, and projected returns (elo_oag.md §14).",
			"inputSchema": noArgs,
		},
	}
}

func handleToolCall(req rpcMessage) *rpcMessage {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return &rpcMessage{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: rpcInvalidParams, Message: "invalid params: " + err.Error()}}
	}
	server, err := mcpServerLoader()
	if err != nil {
		return toolError(req.ID, "load foundry: "+err.Error())
	}
	payload, terr := callTool(server, p.Name, p.Arguments)
	if terr != nil {
		if terr.rpc != nil {
			return &rpcMessage{JSONRPC: "2.0", ID: req.ID, Error: terr.rpc}
		}
		return toolError(req.ID, terr.message)
	}

	body, _ := json.MarshalIndent(payload, "", "  ")
	return &rpcMessage{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": string(body)},
			},
		},
	}
}

// toolCallError distinguishes protocol errors (unknown tool → JSON-RPC
// -32601 per MCP) from execution errors (isError tool result).
type toolCallError struct {
	rpc     *rpcError
	message string
}

// callTool dispatches one tools/call to the matching Server query.
func callTool(server *agentic.Server, tool string, args map[string]any) (any, *toolCallError) {
	stringArg := func(key string) string {
		s, _ := args[key].(string)
		return s
	}
	switch tool {
	case "ontology.types":
		return server.OntologyTypes(), nil
	case "ontology.type":
		name := stringArg("name")
		view := server.OntologyType(name)
		if view == nil {
			return nil, &toolCallError{message: fmt.Sprintf("type %q not in active ontology", name)}
		}
		return view, nil
	case "ontology.providers":
		return server.OntologyProviders(stringArg("name")), nil
	case "layers.graph":
		return server.LayersGraph(), nil
	case "layers.dependents":
		return server.LayersDependents(stringArg("name")), nil
	case "assemblies.topology":
		topo, err := server.AssembliesTopology()
		if err != nil {
			return nil, &toolCallError{message: err.Error()}
		}
		return topo, nil
	case "assemblies.contains":
		names, err := server.AssembliesContains(stringArg("service"))
		if err != nil {
			return nil, &toolCallError{message: err.Error()}
		}
		return names, nil
	case "build.status":
		return server.BuildStatus(), nil
	case "build.errors":
		errs, err := server.BuildErrors()
		if err != nil {
			return nil, &toolCallError{message: err.Error()}
		}
		return errs, nil
	case "oag.retrievers":
		return server.OAGRetrievers(), nil
	default:
		return nil, &toolCallError{rpc: &rpcError{Code: rpcMethodNotFound, Message: "unknown tool: " + tool}}
	}
}

// toolError is an MCP execution failure: a successful JSON-RPC response with
// isError set, per the tools/call contract.
func toolError(id json.RawMessage, msg string) *rpcMessage {
	return &rpcMessage{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"isError": true,
			"content": []map[string]any{
				{"type": "text", "text": msg},
			},
		},
	}
}
