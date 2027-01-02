// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"os/exec"
	"strings"
	"testing"
)

// TestImportsOnlyTheStandardLibrary keeps the dispatcher copyable (#1218): the CLI and MCP
// satellites copy backend/internal/apiclient and nothing else of the backend, so a dependency on
// any other package would break their builds.
func TestImportsOnlyTheStandardLibrary(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if !strings.HasPrefix(pkg, "github.com/michielvha/stackweaver/backend/internal/apiclient") {
			t.Errorf("apiclient depends on %s; it may import only the standard library and itself", pkg)
		}
	}
}
