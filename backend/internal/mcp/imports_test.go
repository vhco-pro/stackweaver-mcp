// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package mcp

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestMCPUsesTheReadDispatcher(t *testing.T) {
	for _, dir := range []string{".", "../../cmd/mcp"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range file.Imports {
				p, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					t.Fatal(err)
				}
				if p == "net/http" || strings.HasPrefix(p, "github.com/michielvha/stackweaver/core") {
					t.Errorf("%s directly imports %s", path, p)
				}
			}
			ast.Inspect(file, func(node ast.Node) bool {
				if id, ok := node.(*ast.Ident); ok {
					switch id.Name {
					case "AllowWrites", "NewStreamableHTTPHandler", "StreamableClientTransport",
						"NewSSEHandler", "SSEClientTransport":
						t.Errorf("%s references %s", path, id.Name)
					}
				}
				return true
			})
		}
	}
}
