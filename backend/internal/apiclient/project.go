// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrNotForAI refuses to project an operation that has no MCP entry: such an operation is never
// offered to an AI, so there is no projection to apply and the unprojected document is never
// returned in its place.
var ErrNotForAI = errors.New("operation is not marked for AI use")

// Project keeps, from each resource in data and included, only the members the operation's MCP
// entry lists, and keeps meta.pagination. Everything else is dropped: links, other meta, and any
// attribute or relationship the entry does not name.
func (c *Client) Project(key string, body []byte) ([]byte, error) {
	op, ok := c.cat.Operation(key)
	if !ok {
		return nil, fmt.Errorf("%s: %w", key, ErrNotOffered)
	}
	if op.MCP == nil || !op.MCP.Allowed || op.Response.MediaType != "application/json" {
		return nil, fmt.Errorf("%s: %w", key, ErrNotForAI)
	}
	var doc struct {
		Data     json.RawMessage   `json:"data"`
		Included []json.RawMessage `json:"included"`
		Meta     struct {
			Pagination json.RawMessage `json:"pagination"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("%s: reading the response: %w", key, err)
	}

	out := map[string]any{}
	switch trimmed := strings.TrimSpace(string(doc.Data)); {
	case trimmed == "" || trimmed == "null":
		out["data"] = nil
	case strings.HasPrefix(trimmed, "["):
		var resources []map[string]json.RawMessage
		if err := json.Unmarshal(doc.Data, &resources); err != nil {
			return nil, fmt.Errorf("%s: reading data: %w", key, err)
		}
		projected := make([]map[string]any, len(resources))
		for i, r := range resources {
			projected[i] = projectResource(r, op.MCP.Projection)
		}
		out["data"] = projected
	default:
		var resource map[string]json.RawMessage
		if err := json.Unmarshal(doc.Data, &resource); err != nil {
			return nil, fmt.Errorf("%s: reading data: %w", key, err)
		}
		out["data"] = projectResource(resource, op.MCP.Projection)
	}
	if doc.Included != nil {
		included := make([]map[string]any, 0, len(doc.Included))
		for _, raw := range doc.Included {
			var r map[string]json.RawMessage
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, fmt.Errorf("%s: reading included: %w", key, err)
			}
			included = append(included, projectResource(r, op.MCP.Projection))
		}
		out["included"] = included
	}
	if len(doc.Meta.Pagination) > 0 {
		out["meta"] = map[string]any{"pagination": doc.Meta.Pagination}
	}
	return json.Marshal(out)
}

func projectResource(r map[string]json.RawMessage, members []string) map[string]any {
	var attrs, rels map[string]json.RawMessage
	_ = json.Unmarshal(r["attributes"], &attrs)
	_ = json.Unmarshal(r["relationships"], &rels)
	out := map[string]any{}
	keptAttrs := map[string]json.RawMessage{}
	keptRels := map[string]any{}
	for _, m := range members {
		parts := strings.Split(m, ".")
		switch {
		case len(parts) == 1 && (m == "id" || m == "type"):
			if v, ok := r[m]; ok {
				out[m] = v
			}
		case len(parts) == 2 && parts[0] == "attributes":
			if v, ok := attrs[parts[1]]; ok {
				keptAttrs[parts[1]] = v
			}
		case len(parts) == 3 && parts[0] == "relationships" && parts[2] == "data":
			var rel struct {
				Data json.RawMessage `json:"data"`
			}
			if json.Unmarshal(rels[parts[1]], &rel) == nil && rel.Data != nil {
				keptRels[parts[1]] = map[string]json.RawMessage{"data": rel.Data}
			}
		}
	}
	if len(keptAttrs) > 0 {
		out["attributes"] = keptAttrs
	}
	if len(keptRels) > 0 {
		out["relationships"] = keptRels
	}
	return out
}
