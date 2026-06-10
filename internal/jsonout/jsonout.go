// Package jsonout provides agent-readable structured output for fab commands.
//
// Every fab command supports --json (elo_agentic.md §3). Errors carry a
// machine-actionable Fix so an agent can recover without translating prose.
package jsonout

import (
	"encoding/json"
	"io"
)

// Status is the top-level field in every structured response.
type Status string

const (
	StatusOK    Status = "ok"
	StatusError Status = "error"
	StatusWarn  Status = "warning"
)

// Fix tells an agent how to resolve an Error.
type Fix struct {
	Command     string `json:"command,omitempty"`
	Description string `json:"description,omitempty"`
}

// Error is a structured failure carrying a code and an optional Fix.
type Error struct {
	Code     string         `json:"code"`
	Severity string         `json:"severity,omitempty"`
	Message  string         `json:"message"`
	Fix      *Fix           `json:"fix,omitempty"`
	Details  map[string]any `json:"details,omitempty"`
}

// Response is the envelope returned by --json commands.
type Response struct {
	Status   Status  `json:"status"`
	Errors   []Error `json:"errors,omitempty"`
	Warnings []Error `json:"warnings,omitempty"`
	Data     any     `json:"data,omitempty"`
}

// Write encodes r to w with stable, indented formatting.
func Write(w io.Writer, r Response) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// OK returns a success response carrying data.
func OK(data any) Response {
	return Response{Status: StatusOK, Data: data}
}

// Fail returns an error response with a single error entry.
func Fail(code, message string, fix *Fix) Response {
	return Response{Status: StatusError, Errors: []Error{{Code: code, Message: message, Fix: fix, Severity: "error"}}}
}

// FailDetails is Fail with structured detail payload attached to the error —
// agents get the full finding list, not just prose.
func FailDetails(code, message string, fix *Fix, details map[string]any) Response {
	return Response{Status: StatusError, Errors: []Error{{
		Code: code, Message: message, Fix: fix, Severity: "error", Details: details,
	}}}
}
