package service_test

import "os"

// Tiny shims so the test file's writeFile helper reads cleanly. Keeping these
// here (in a _test.go) means production code never imports them.
func mkAll(d string) error                  { return os.MkdirAll(d, 0o755) }
func writeAll(p string, b []byte) error     { return os.WriteFile(p, b, 0o644) }
