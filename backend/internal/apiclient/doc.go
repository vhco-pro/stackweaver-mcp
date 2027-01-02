// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

// Package apiclient executes the operations of Stackweaver's client catalogue (#1218).
//
// It is the one place the CLI and the MCP server call the API from. It loads the catalogue the
// configured API serves, sends only GET requests built from an operation's own route template to
// the configured origin, follows no redirect and attaches the token last. It follows pagination
// to the end or reports the result incomplete, maps JSON:API errors once, and applies the field
// projection of operations an AI may call. It imports only the standard library, so a satellite
// copies this directory and builds.
package apiclient
