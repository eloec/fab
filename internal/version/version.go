// Package version reports build-time information about the fab CLI binary.
//
// FAB versions the CLI independently from the layer bundle (see
// .claude/plans/genesis/elo_init.md §14). The CLI version reported here
// describes the tool. Bundle and ontology versions live in foundry.lock.
package version

// Set via -ldflags at release; Dev is the default.
var (
	Version = "0.1.0-dev"
	Commit  = "unknown"
	Date    = "unknown"
)

// String returns "<Version> (<Commit> <Date>)" — the format printed by `fab --version`.
func String() string {
	return Version + " (" + Commit + " " + Date + ")"
}
