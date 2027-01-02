// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"encoding/json"
	"testing"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

const testToken = "tfe-testtoken0123456789abcdef"

// testCatalogue is a small catalogue covering each pagination mode, an indexed family, a text
// read and an MCP entry.
func testCatalogue() catalogue.Catalogue {
	ref := func(name string) json.RawMessage { return json.RawMessage(`{"$ref":"#/schemas/` + name + `"}`) }
	return catalogue.Catalogue{
		Format:     catalogue.Format,
		APIVersion: "2.0.0",
		Operations: []catalogue.Operation{
			{
				Key: "get-api-v2-organizations-name-workspaces", Method: "GET", Path: "/api/v2/organizations/{name}/workspaces",
				Inputs: []catalogue.Input{
					{Name: "name", In: "path", Type: "string", Required: true},
					{Name: "filter[tagged][{i}][key]", In: "query", Type: "string", Indexed: true},
					{Name: "filter[tagged][{i}][value]", In: "query", Type: "string", Indexed: true},
					{Name: "page[number]", In: "query", Type: "integer"},
					{Name: "page[size]", In: "query", Type: "integer"},
				},
				Response:   catalogue.Response{Status: 200, MediaType: "application/json", Schema: ref("WorkspaceList")},
				Pagination: []string{catalogue.PagePagination}, Credentials: []string{catalogue.CredentialAPIToken}, Effect: catalogue.EffectRead,
				MCP: &catalogue.MCP{Allowed: true, Scope: catalogue.ScopeTenant, Projection: []string{"id", "type", "attributes.name", "relationships.project.data"}},
			},
			{
				Key: "get-api-v2-ansible-jobs-id-events", Method: "GET", Path: "/api/v2/ansible/jobs/{id}/events",
				Inputs: []catalogue.Input{
					{Name: "id", In: "path", Type: "string", Required: true},
					{Name: "after", In: "query", Type: "string"},
					{Name: "page[number]", In: "query", Type: "integer"},
					{Name: "page[size]", In: "query", Type: "integer"},
				},
				Response:   catalogue.Response{Status: 200, MediaType: "application/json", Schema: ref("Events")},
				Pagination: []string{catalogue.PagePagination, catalogue.CursorPagination}, Credentials: []string{catalogue.CredentialAPIToken}, Effect: catalogue.EffectRead,
			},
			{
				Key: "get-api-v2-runs-id-logs-plan", Method: "GET", Path: "/api/v2/runs/{id}/logs/plan",
				Inputs: []catalogue.Input{
					{Name: "id", In: "path", Type: "string", Required: true},
					{Name: "limit", In: "query", Type: "integer"},
					{Name: "offset", In: "query", Type: "integer"},
				},
				Response:   catalogue.Response{Status: 200, MediaType: "text/plain", Schema: json.RawMessage(`{"type":"string"}`)},
				Pagination: []string{catalogue.OffsetPagination}, Credentials: []string{catalogue.CredentialAPIToken}, Effect: catalogue.EffectRead,
			},
			{
				Key: "get-api-v2-account-details", Method: "GET", Path: "/api/v2/account/details",
				Inputs:     []catalogue.Input{},
				Response:   catalogue.Response{Status: 200, MediaType: "application/json", Schema: ref("Account")},
				Pagination: []string{}, Credentials: []string{catalogue.CredentialAPIToken}, Effect: catalogue.EffectRead,
			},
			{
				// An operation a future format might carry; this client refuses to send it.
				Key: "post-api-v2-widgets", Method: "POST", Path: "/api/v2/widgets",
				Inputs:     []catalogue.Input{},
				Response:   catalogue.Response{Status: 201, MediaType: "application/json", Schema: ref("Account")},
				Pagination: []string{}, Credentials: []string{catalogue.CredentialAPIToken}, Effect: "write",
			},
		},
		Omitted: []catalogue.Omission{},
		Schemas: map[string]json.RawMessage{
			"WorkspaceList": json.RawMessage(`{"type":"object"}`),
			"Events":        json.RawMessage(`{"type":"object"}`),
			"Account":       json.RawMessage(`{"type":"object"}`),
		},
	}
}

func encodedTestCatalogue(t *testing.T) []byte {
	t.Helper()
	raw, err := catalogue.Encode(testCatalogue())
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
