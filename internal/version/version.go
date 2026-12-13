// Package version carries build metadata, injected with -ldflags.
package version

import "fmt"

var (
	// Version is the semantic version of the operator.
	Version = "v0.1.0"
	// Commit is the git SHA the binary was built from.
	Commit = "unknown"
	// BuildDate is the build timestamp.
	BuildDate = "unknown"
)

// String renders a stable one-line identifier for logs and --version.
func String() string {
	return fmt.Sprintf("t-head-gpu-operator %s (commit %s, built %s)", Version, Commit, BuildDate)
}
