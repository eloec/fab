package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
)

// newMCPServeCmd implements `fab mcp serve` — a Model Context Protocol
// server speaking JSON-RPC over stdio. It exposes the same queries that
// `fab mcp <subcmd>` does, but in the shape an MCP client (Claude Code,
// Claude Desktop, etc) expects.
//
// Why a separate command: MCP clients launch the server as a long-running
// child process and pipe JSON-RPC frames. The existing `fab mcp <subcmd>`
// shapes are oneshot — fine for shell pipelines, wrong for an MCP client.
//
// We implement the protocol minimally: initialize, tools/list, tools/call.
// That is enough for read-only ontology queries — which is all `fab mcp`
// needs to be useful to an agent.
func newMCPServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Run an MCP server (JSON-RPC over stdio) exposing ontology queries.",
		Long: "Wire into Claude Code via .mcp.json:\n\n" +
			"  { \"mcpServers\": { \"fab\": { \"command\": \"fab\", \"args\": [\"mcp\", \"serve\"] } } }",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runMCPServer(cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
}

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

func runMCPServer(in io.Reader, out io.Writer) error {
	dec := json.NewDecoder(bufio.NewReader(in))
	enc := json.NewEncoder(out)

	for {
		var req rpcMessage
		if err := dec.Decode(&req); err != nil {
			if err == io.EOF {
				return nil
			}
			fmt.Fprintln(os.Stderr, "fab mcp serve: decode:", err)
			return err
		}
		resp := dispatch(req)
		if resp == nil {
			continue
		}
		if err := enc.Encode(*resp); err != nil {
			fmt.Fprintln(os.Stderr, "fab mcp serve: encode:", err)
			return err
		}
	}
}

func dispatch(req rpcMessage) *rpcMessage {
	// Notifications carry no ID and expect no response (e.g. notifications/initialized).
	if len(req.ID) == 0 {
		return nil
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
					"name":    "fab-ontology",
					"version": "0.1.0",
				},
			},
		}
	case "tools/list":
		return &rpcMessage{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": mcpTools()}}
	case "tools/call":
		return handleToolCall(req)
	default:
		return &rpcMessage{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

// mcpTools is the list of read-only ontology queries exposed to clients.
// Each tool delegates to the same Server type used by `fab mcp <subcmd>`.
func mcpTools() []map[string]any {
	return []map[string]any{
		{
			"name":        "ontology_types",
			"description": "List the names of every ObjectType in the foundry's active ontology.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			"name":        "ontology_type",
			"description": "Return the full schema of a single ObjectType: properties, aspects extending it, links it participates in, actions targeting it.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"name"},
				"properties": map[string]any{
					"name": map[string]any{"type": "string", "description": "ObjectType name (e.g. 'User')"},
				},
			},
		},
		{
			"name":        "ontology_providers",
			"description": "List every layer that contributes to one ObjectType (the owning layer plus any layer attaching aspects).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"name"},
				"properties": map[string]any{
					"name": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "layers_graph",
			"description": "Topological list of active layers with their dependencies. Useful to see what must be loaded before a layer is meaningful.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			"name":        "layers_dependents",
			"description": "Transitive list of layers that depend on the given layer. Useful to scope blast radius when changing a base layer.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"name"},
				"properties": map[string]any{
					"name": map[string]any{"type": "string"},
				},
			},
		},
	}
}

func handleToolCall(req rpcMessage) *rpcMessage {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return &rpcMessage{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}}
	}
	server, err := loadAgenticServer()
	if err != nil {
		return toolError(req.ID, "load foundry: "+err.Error())
	}

	var payload any
	switch p.Name {
	case "ontology_types":
		payload = server.OntologyTypes()
	case "ontology_type":
		name, _ := p.Arguments["name"].(string)
		view := server.OntologyType(name)
		if view == nil {
			return toolError(req.ID, fmt.Sprintf("type %q not in active ontology", name))
		}
		payload = view
	case "ontology_providers":
		name, _ := p.Arguments["name"].(string)
		payload = server.OntologyProviders(name)
	case "layers_graph":
		payload = server.LayersGraph()
	case "layers_dependents":
		name, _ := p.Arguments["name"].(string)
		payload = server.LayersDependents(name)
	default:
		return &rpcMessage{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "unknown tool: " + p.Name}}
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
