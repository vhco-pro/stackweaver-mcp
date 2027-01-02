// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

func TestProjectKeepsOnlyListedMembers(t *testing.T) {
	c := loadedClient(t, "http://127.0.0.1:1")
	raw := []byte(`{
		"data": [{"id": "ws-1", "type": "workspaces",
			"attributes": {"name": "web", "variables": {"db_password": "CANARY"}, "vcs-repo": {"oauth-token-id": "ot-1"}},
			"relationships": {"project": {"data": {"id": "prj-1", "type": "projects"}, "links": {"related": "/x"}}, "vars": {"data": []}},
			"links": {"self": "/api/v2/workspaces/ws-1"}}],
		"included": [{"id": "prj-1", "type": "projects", "attributes": {"name": "core", "secret": "CANARY"}}],
		"meta": {"pagination": {"current-page": 1, "next-page": null}, "other": "CANARY"},
		"links": {"next": "/x"}
	}`)
	got, err := c.Project("get-api-v2-organizations-name-workspaces", raw)
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"data": []any{map[string]any{
			"id": "ws-1", "type": "workspaces",
			"attributes":    map[string]any{"name": "web"},
			"relationships": map[string]any{"project": map[string]any{"data": map[string]any{"id": "prj-1", "type": "projects"}}},
		}},
		"included": []any{map[string]any{"id": "prj-1", "type": "projects", "attributes": map[string]any{"name": "core"}}},
		"meta":     map[string]any{"pagination": map[string]any{"current-page": float64(1), "next-page": nil}},
	}
	if !reflect.DeepEqual(doc, want) {
		t.Fatalf("projected = %s", got)
	}

	single, err := c.Project("get-api-v2-organizations-name-workspaces", []byte(`{"data": {"id": "ws-1", "type": "workspaces", "attributes": {"name": "web", "token": "CANARY"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(single) != `{"data":{"attributes":{"name":"web"},"id":"ws-1","type":"workspaces"}}` {
		t.Fatalf("single resource projected = %s", single)
	}
}

func TestProjectRefusesAnOperationWithoutAnMCPEntry(t *testing.T) {
	c := loadedClient(t, "http://127.0.0.1:1")
	out, err := c.Project("get-api-v2-account-details", []byte(`{"data": {"id": "u-1"}}`))
	if !errors.Is(err, ErrNotForAI) || out != nil {
		t.Fatalf("Project = %s, %v; want no output and ErrNotForAI", out, err)
	}
	if _, err := c.Project("get-api-v2-nothing", []byte(`{}`)); !errors.Is(err, ErrNotOffered) {
		t.Fatalf("unknown key: err = %v", err)
	}
}

func TestProjectRefusesTextEvenWhenItContainsJSON(t *testing.T) {
	c := loadedClient(t, "http://127.0.0.1:1")
	const key = "get-api-v2-runs-id-logs-plan"
	for i := range c.cat.Operations {
		if c.cat.Operations[i].Key == key {
			c.cat.Operations[i].MCP = &catalogue.MCP{Allowed: true, Projection: []string{}}
		}
	}
	out, err := c.Project(key, []byte(`{"data":{"id":"from-a-log"}}`))
	if !errors.Is(err, ErrNotForAI) || out != nil {
		t.Fatalf("Project = %s, %v; want no output and ErrNotForAI", out, err)
	}
}
