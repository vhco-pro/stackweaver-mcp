// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

// Command stackweaver-mcp is the read-only Stackweaver MCP server (#1387). An MCP host starts it
// over stdio; it reads Stackweaver through /api/v2 with a tfe- token and has no write tools.
//
//	STACKWEAVER_ADDRESS=https://stackweaver.example.com STACKWEAVER_TOKEN=tfe-... stackweaver-mcp
//	stackweaver-mcp --address https://stackweaver.example.com --token-file ~/.stackweaver-token --organization acme
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/michielvha/stackweaver/backend/internal/apiclient"
	"github.com/michielvha/stackweaver/backend/internal/mcp"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// version is stamped at build time with -ldflags "-X main.version=<release>".
var version = "dev"

func main() {
	os.Exit(run())
}

// run serves one MCP session and returns the process exit code.
func run() int {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(version)
		return 0
	}
	home, _ := os.UserHomeDir()
	cfg, err := mcp.LoadConfig(os.Args[1:], os.Getenv, home, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "stackweaver-mcp:", err)
		return 2
	}
	client, err := apiclient.New(apiclient.Config{Origin: cfg.Address, Token: cfg.Token, CAFile: cfg.CAFile})
	if err != nil {
		fmt.Fprintln(os.Stderr, "stackweaver-mcp:", strings.ReplaceAll(err.Error(), cfg.Token, "[token]"))
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	info, err := client.Load(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stackweaver-mcp:", strings.ReplaceAll(err.Error(), cfg.Token, "[token]"))
		return 2
	}
	if info.CacheError != nil {
		fmt.Fprintln(os.Stderr, "stackweaver-mcp: warning:", strings.ReplaceAll(info.CacheError.Error(), cfg.Token, "[token]"))
	}
	if err := mcp.NewCatalogueServer(client, cfg, version).Run(ctx, &sdk.StdioTransport{}); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "stackweaver-mcp: the MCP session ended unexpectedly")
		return 1
	}
	return 0
}
