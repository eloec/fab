// Package logx is the human-facing output channel for fab commands.
//
// We deliberately avoid the standard log package: command output should not
// carry timestamp or "INFO" prefixes — it is the human equivalent of the
// jsonout response. logx also honors a global --quiet flag.
package logx

import (
	"fmt"
	"io"
	"os"
)

var (
	out   io.Writer = os.Stdout
	errw  io.Writer = os.Stderr
	quiet bool
)

// SetOutput replaces stdout/stderr writers (used in tests).
func SetOutput(o, e io.Writer) { out, errw = o, e }

// SetQuiet suppresses Info and Step output.
func SetQuiet(q bool) { quiet = q }

// Info prints a single user-facing line to stdout.
func Info(format string, args ...any) {
	if quiet {
		return
	}
	fmt.Fprintln(out, fmt.Sprintf(format, args...))
}

// Step prints a "→" prefixed step line to stdout.
func Step(format string, args ...any) {
	if quiet {
		return
	}
	fmt.Fprintln(out, "→ "+fmt.Sprintf(format, args...))
}

// Warn prints a "warning:" prefixed line to stderr.
func Warn(format string, args ...any) {
	fmt.Fprintln(errw, "warning: "+fmt.Sprintf(format, args...))
}

// Errf prints an "error:" prefixed line to stderr.
func Errf(format string, args ...any) {
	fmt.Fprintln(errw, "error: "+fmt.Sprintf(format, args...))
}
